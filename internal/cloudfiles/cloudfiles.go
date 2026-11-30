// Package cloudfiles is Enter Space Light's own Windows drive: a folder of
// placeholders using the Cloud Files API built into Windows, optionally with
// a drive letter. It needs no driver and no third-party software. It
// registers as rclone's "cloudfiles" mount type, so mount/mount, health
// checks and unmounting work as for any other drive.
//
// Unlike a FUSE mount this is a synced folder: files download when first
// opened, changes are made to a local file and uploaded, and the engine
// package holds the rules that keep that from losing anything.
package cloudfiles

// MountType is the value of mount/mount's mountType parameter.
const MountType = "cloudfiles"

// Config is what the drives need from the app.
type Config struct {
	// StateDir keeps each drive's records.
	StateDir string
	// RootDir holds the folders of drives that only have a drive letter.
	RootDir string
	Version string
	// Explorer adds each drive to File Explorer's sidebar.
	Explorer bool
	Logf     func(format string, args ...any)
	// Notify tells the user why something was refused.
	Notify func(title, body string)
	// Changed is called when a drive's status may have.
	Changed func()
}

// Status of one connected drive.
type Status struct {
	// Folder is the real folder behind the drive.
	Folder string
	// Pending counts uploads in progress or waiting.
	Pending int
	// Errors maps paths to why they couldn't be synced.
	Errors map[string]string
}
