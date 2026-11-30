//go:build !(windows && (amd64 || arm64))

package cloudfiles

import "errors"

// Register does nothing: Cloud Files only exist on Windows.
func Register(Config) {}

// Assign does nothing off Windows.
func Assign(mountPoint, driveID, name string) {}

// Remove does nothing off Windows.
func Remove(driveID string) (kept []string, err error) { return nil, nil }

// RemoveAll does nothing off Windows.
func RemoveAll() (kept []string, err error) { return nil, nil }

// DriveStatus reports nothing off Windows.
func DriveStatus(mountPoint string) (Status, bool) { return Status{}, false }

// Supported explains that this isn't Windows.
func Supported(dir string) error { return errors.New("Windows only") }
