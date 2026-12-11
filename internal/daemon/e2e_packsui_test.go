//go:build e2e

// Browser click-through of the paid tabs. It starts the real daemon in a
// sandbox over a seeded local folder, then drives the settings window in a real
// Chrome with scripts/ui-smoke.mjs (Playwright). Opt in with ESL_E2E_UI=1 and
// run it alone, in its own process:
//
//	ESL_E2E_UI=1 go test -tags e2e -run TestE2EPacksUI -v ./internal/daemon
//
// CI runs it on a Windows runner. It never runs on a developer's own machine
// unless asked, because it opens a browser.
package daemon_test

import (
	"bytes"
	"crypto/ed25519"
	"crypto/rand"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	mrand "math/rand"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/blaineam/enter-space-light/internal/client"
	"github.com/blaineam/enter-space-light/internal/daemon"
	"github.com/blaineam/enter-space-light/internal/license"
)

func uiPic(w, h int, seed int64) []byte {
	rng := mrand.New(mrand.NewSource(seed))
	type wave struct{ fx, fy, ph, amp float64 }
	var ws []wave
	for i := 0; i < 24; i++ {
		ws = append(ws, wave{rng.Float64() * 3.5, rng.Float64() * 3.5, rng.Float64() * 6.28, 8 + rng.Float64()*14})
	}
	im := image.NewRGBA(image.Rect(0, 0, w, h))
	for y := 0; y < h; y++ {
		for x := 0; x < w; x++ {
			u, v := float64(x)/float64(w), float64(y)/float64(h)
			l := 128.0
			for _, k := range ws {
				l += k.amp * math.Sin(2*math.Pi*(k.fx*u+k.fy*v)+k.ph)
			}
			c := uint8(math.Max(0, math.Min(255, l)))
			im.Set(x, y, color.RGBA{c, c, c, 255})
		}
	}
	var b bytes.Buffer
	_ = png.Encode(&b, im)
	return b.Bytes()
}

// uiWAV is a quiet tone of the given length in seconds Chrome can really play.
func uiWAV(secs int) []byte {
	const rate = 8000
	var b bytes.Buffer
	n := rate * secs
	b.WriteString("RIFF")
	_ = binary.Write(&b, binary.LittleEndian, uint32(36+n*2))
	b.WriteString("WAVEfmt ")
	for _, v := range []any{uint32(16), uint16(1), uint16(1), uint32(rate), uint32(rate * 2), uint16(2), uint16(16)} {
		_ = binary.Write(&b, binary.LittleEndian, v) // binary.Write takes one fixed-size value, not a list
	}
	b.WriteString("data")
	_ = binary.Write(&b, binary.LittleEndian, uint32(n*2))
	for i := 0; i < n; i++ {
		_ = binary.Write(&b, binary.LittleEndian, int16(800*math.Sin(2*math.Pi*440*float64(i)/rate)))
	}
	return b.Bytes()
}

func TestE2EPacksUI(t *testing.T) {
	if os.Getenv("ESL_E2E_UI") == "" {
		t.Skip("set ESL_E2E_UI=1 to drive the settings window in a browser")
	}
	home, err := os.MkdirTemp("", "esl-ui-")
	must(t, err)
	t.Cleanup(func() { _ = os.RemoveAll(home) })
	t.Setenv("ESL_HOME", home)
	t.Setenv("RCLONE_CONFIG", filepath.Join(home, "decoy", "rclone.conf"))

	root := filepath.Join(home, "media")
	put := func(rel string, data []byte) {
		write(t, filepath.Join(root, filepath.FromSlash(rel)), string(data))
	}
	big := uiPic(480, 320, 11)
	put("Photos/2024/03/IMG_20240315_a.png", big)
	put("Photos/2024/03/IMG_20240316_b.png", uiPic(120, 80, 11)) // same picture, smaller: a look-alike
	put("Photos/2024/03/IMG_20240317_copy.png", big)             // byte-identical copy
	put("Photos/2023/12/IMG_20231225_c.png", uiPic(300, 300, 22))
	put("Music/Test Band/First Album/01 - Tone.wav", uiWAV(2))
	put("Music/Test Band/First Album/02 - Second.wav", uiWAV(3))
	put("Movies/Sample Film (2021)/Sample Film (2021).mkv", []byte("not a real video, only streamed"))
	put("Movies/Sample Film (2021)/Sample Film (2021).nfo", []byte("<movie><title>Sample Film</title><year>2021</year><plot>A film made for the click-through test.</plot></movie>"))
	put("Movies/Sample Film (2021)/poster.png", uiPic(200, 300, 33))
	put("Movies/Show/Season 1/Show S01E01 Pilot.mkv", []byte("episode"))
	put("Junk/big.bin", bytes.Repeat([]byte{7}, 300_000))
	put("Junk/small.bin", []byte("tiny"))
	write(t, filepath.Join(home, "rclone.conf"), fmt.Sprintf("[media]\ntype = alias\nremote = %s\n", root))

	pub, priv, err := ed25519.GenerateKey(rand.Reader)
	must(t, err)
	t.Setenv("ESL_TEST_LICENSE_PUBKEY", license.EncodeKey(pub))
	key, err := license.Sign(priv, license.Claims{ID: "ui-smoke", Features: []license.Feature{license.FeatureAll}})
	must(t, err)

	go func() { _ = daemon.Run(daemon.Options{Tray: false}) }()
	var c *client.Client
	eventually(t, 30*time.Second, "the daemon API", func() bool {
		var err error
		c, err = client.Connect()
		return err == nil
	})
	login, err := c.LoginURL()
	must(t, err)

	shots := os.Getenv("ESL_UI_SHOTS")
	if shots == "" {
		shots = filepath.Join(home, "shots")
	}
	cmd := exec.Command("node", filepath.Join(repoRoot(t), "scripts", "ui-smoke.mjs"))
	cmd.Env = append(os.Environ(), "ESL_LOGIN_URL="+login, "ESL_LICENSE_KEY="+key, "ESL_MEDIA_ROOT="+root, "ESL_UI_SHOTS="+shots)
	out, err := cmd.CombinedOutput()
	t.Logf("%s", out)
	if err != nil {
		t.Fatalf("browser click-through failed: %v", err)
	}
	if !strings.Contains(string(out), "UI SMOKE OK") {
		t.Fatal("script ended without its OK line")
	}
}

func repoRoot(t *testing.T) string {
	t.Helper()
	d, err := os.Getwd()
	must(t, err)
	for i := 0; i < 5; i++ {
		if _, err := os.Stat(filepath.Join(d, "go.mod")); err == nil {
			return d
		}
		d = filepath.Dir(d)
	}
	t.Fatal("no go.mod above the test")
	return ""
}
