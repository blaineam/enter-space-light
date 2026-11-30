//go:build windows && (amd64 || arm64)

package cloudfiles

import (
	"crypto/sha256"
	"fmt"
	"os"
	"strings"

	"golang.org/x/sys/windows"
	"golang.org/x/sys/windows/registry"

	"github.com/blaineam/enter-space-light/internal/cloudfiles/cfapi"
)

var (
	shell32            = windows.NewLazySystemDLL("shell32.dll")
	procSHChangeNotify = shell32.NewProc("SHChangeNotify")
)

const (
	clsidKeys     = `Software\Classes\CLSID\`
	namespaceKeys = `Software\Microsoft\Windows\CurrentVersion\Explorer\Desktop\NameSpace\`
	hideIcons     = `Software\Microsoft\Windows\CurrentVersion\Explorer\HideDesktopIcons\NewStartPanel`
	mountPoints   = `Software\Microsoft\Windows\CurrentVersion\Explorer\MountPoints2\`
)

func guidFor(s string) windows.GUID {
	sum := sha256.Sum256([]byte("enter-space-light:" + strings.ToLower(s)))
	g := windows.GUID{
		Data1: uint32(sum[0])<<24 | uint32(sum[1])<<16 | uint32(sum[2])<<8 | uint32(sum[3]),
		Data2: uint16(sum[4])<<8 | uint16(sum[5]),
		Data3: uint16(sum[6])<<8 | uint16(sum[7])&0x0fff | 0x4000,
	}
	copy(g.Data4[:], sum[8:16])
	g.Data4[0] = g.Data4[0]&0x3f | 0x80
	return g
}

func guidString(g windows.GUID) string {
	return fmt.Sprintf("{%08X-%04X-%04X-%02X%02X-%02X%02X%02X%02X%02X%02X}", g.Data1, g.Data2, g.Data3,
		g.Data4[0], g.Data4[1], g.Data4[2], g.Data4[3], g.Data4[4], g.Data4[5], g.Data4[6], g.Data4[7])
}

// shellID names a sync root to Explorer, in the form Windows requires:
// provider!user's SID!something unique to this folder.
func shellID(root string) (string, error) {
	u, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return "", err
	}
	g := guidFor(strings.ToLower(root))
	return "EnterSpaceLight!" + u.User.Sid.String() + "!" + strings.Trim(guidString(g), "{}"), nil
}

// registerShell tells Explorer about a drive's folder. It adds the sidebar
// entry, the status column and the cloud commands.
func registerShell(cfg Config, root, name string) error {
	id, err := shellID(root)
	if err != nil {
		return err
	}
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	return cfapi.RegisterShell(cfapi.ShellRoot{ID: id, Path: root, Name: name, Icon: exe + ",0", Version: cfg.Version})
}

func unregisterShell(cfg Config, root string) {
	id, err := shellID(root)
	if err == nil {
		err = cfapi.UnregisterShell(id)
	}
	if err != nil {
		cfg.Logf("removing %s from Explorer: %v", root, err)
	}
}

// removeLegacySidebarEntry takes away the hand-made sidebar entry that test
// builds of 0.3.0 wrote.
func removeLegacySidebarEntry(root string) {
	id := guidString(guidFor(root))
	base := clsidKeys + id
	found := false
	for _, k := range []string{
		namespaceKeys + id,
		base + `\DefaultIcon`, base + `\InProcServer32`, base + `\Instance\InitPropertyBag`, base + `\Instance`, base + `\ShellFolder`, base,
	} {
		found = registry.DeleteKey(registry.CURRENT_USER, k) == nil || found
	}
	if k, err := registry.OpenKey(registry.CURRENT_USER, hideIcons, registry.SET_VALUE); err == nil {
		_ = k.DeleteValue(id)
		_ = k.Close()
	}
	if found {
		shellChanged()
	}
}

// A letter made with DefineDosDevice shows the name of the disk the folder is
// on ("Windows (Y:)"). This per-user value replaces it; on Windows 11 the
// DriveIcons\…\DefaultLabel keys are ignored for such a letter.
const labelValue = "_LabelFromReg"

func setLetterLabel(letter, name string) {
	k, _, err := registry.CreateKey(registry.CURRENT_USER, mountPoints+letter[:1], registry.SET_VALUE)
	if err != nil {
		return
	}
	_ = k.SetStringValue(labelValue, name)
	_ = k.Close()
	shellChanged()
}

// clearLetterLabel removes the label only if it is still the one we set.
func clearLetterLabel(letter, name string) {
	k, err := registry.OpenKey(registry.CURRENT_USER, mountPoints+letter[:1], registry.QUERY_VALUE|registry.SET_VALUE)
	if err != nil {
		return
	}
	defer func() { _ = k.Close() }()
	if v, _, err := k.GetStringValue(labelValue); err != nil || v != name {
		return
	}
	_ = k.DeleteValue(labelValue)
	shellChanged()
}

func shellChanged() {
	if procSHChangeNotify.Find() == nil {
		_, _, _ = procSHChangeNotify.Call(0x08000000 /* SHCNE_ASSOCCHANGED */, 0, 0, 0)
	}
}

// ---- drive letters ----

const (
	dddRemoveDefinition   = 0x2
	dddExactMatchOnRemove = 0x4
)

// substitute gives root a drive letter ("X:"), for this user's session only.
func substitute(letter, root string) error {
	l, err := windows.UTF16PtrFromString(letter)
	if err != nil {
		return err
	}
	t, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return err
	}
	return windows.DefineDosDevice(0, l, t)
}

func unsubstitute(letter, root string) {
	l, err := windows.UTF16PtrFromString(letter)
	if err != nil {
		return
	}
	t, err := windows.UTF16PtrFromString(root)
	if err != nil {
		return
	}
	_ = windows.DefineDosDevice(dddRemoveDefinition|dddExactMatchOnRemove, l, t)
}
