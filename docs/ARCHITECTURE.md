# Architecture

One Go binary, `esl`, with no cgo on any platform. It embeds rclone as a library and calls rclone's own rc functions in-process (`internal/rcl`), with no subprocess and no HTTP hop. That's the same code path `rclone rcd` uses, so mounts, syncs, config and stats behave exactly as rclone documents them.

```
cmd/esl            CLI entry: run | open | status | connect | sync | … | rclone <args>
internal/daemon    lifecycle, local HTTP API + UI server, event hub, tray model
internal/mounts    reconcile loop: desired state → mounted, watchdog, backoff, resume
internal/jobs      sync runner (retries, progress, history) + scheduler
internal/tune      rclone parameters per backend; option names tested against rclone
internal/volumes   drive arrival detection (Windows drive letters, Linux mountinfo)
internal/settings  settings.json model, validation, atomic writes
internal/desktop   open folders / app window, autostart, bookmarks, notifications
internal/tray      tray icon and menu (fyne.io/systray, pure Go on Windows and Linux)
internal/ui/web    the settings window (vanilla JS, no build step), embedded
internal/rclonecli the full rclone CLI as `esl rclone`, minus selfupdate
internal/backup    versioned backups: wizard skip lists, manifests, delete guard,
                   retention, health, point-in-time resolver (Time Portal), restore
```

## Backups and Time Portal

A backup is an ordinary sync or copy job with `backup` options. The runner hands it to `backup.Engine`:

- **Before the run:**
  - The dated versions folder becomes `--backup-dir`. It sits at the top of the remote (or inside the bucket, or at the drive root) as `.previous-versions/<namespace>/<yyyy-MM-dd_HH-mm-ss>`.
  - `- .enterspace/**` (unanchored, any depth) is the first filter rule of every job, backup or not, so run records and app caches are never touched. `delete_excluded` still deletes excluded files (rclone has no protect rule), so after each run any records displaced into the versions folder are copied back.
  - The wizard's skip-list rules are added, plus our own mount points inside the source. On Linux, local sources also get `one_file_system` and `links`.
  - The **delete guard** counts source and destination. It refuses to run when the source is empty, or when more than 25% of 100+ files would go. Otherwise it sets `max_delete`.
- **After the run:** the engine writes a run record (a **manifest**) to `<dest>/.enterspace/manifests/<SYNC-UUID>/<RUN-UUID>.json.deflate`, and keeps a local copy for offline browsing. The record holds:
  - this run's displaced files (a listing of the versions folder);
  - the live tree, listed fresh when the run changed anything or the last full look is over 24 hours old, otherwise carried forward. It is capped at 400k entries or 15 minutes, past which it counts as `partial`.

  Retention then removes expired version folders newest-first, but only those whose files all still exist elsewhere (`PlanRetention`).

The format is byte-compatible with Enter Space for Apple platforms (`BackupManifest.swift`): raw DEFLATE JSON, ISO-8601 dates with whole seconds, uppercase UUIDs. Windows local paths are written `/C:/…` so the Apple app reads them as local. `scripts/check-apple-compat.sh` compiles the Apple app's real codec and checks both directions.

`backup.Index` is a rule-for-rule port of the Apple app's `PointInTimeResolver`:

- The earliest version displaced **after** T is the content at T.
- Otherwise the live copy is, if it existed at T.
- Otherwise the item is reported as unknown or unavailable, never dropped.
- Partial listings never count as evidence of deletion.

The index is always rebuilt from the destination's manifests. Which version folders retention removed is learned by listing them, so pruned versions show as "no longer kept" rather than failing on restore.

## Mounting

- **Windows (default):** `internal/cloudfiles`, our own drive on Microsoft's Cloud Files API (`cldapi.dll`, part of Windows). It registers as rclone's `cloudfiles` mount type. See [below](#the-built-in-windows-drive).
- **Windows (optional):** rclone `cmount` → cgofuse → WinFsp, with the DLL loaded at runtime (needs `-tags cmount`). Drives use network mode and the volume name `\\enterspace\<name>`. WinFsp isn't shipped; see [why](#why-not-only-winfsp). Automatic letters are chosen by `internal/mounts/driveletter.go` for both types.
- **Linux:** rclone `mount` (pure-Go FUSE) through `fusermount3`. The default mount folder is `~/Cloud/<name>`, added to GTK file-manager bookmarks.
  - The daemon's own syncs may use these folders. Without care that freezes the process beyond even `kill -9`, so `internal/linuxmount` and a two-change copy of `bazil.org/fuse` stop the kernel sending POLL requests. Why: [third_party/bazil-fuse/ENTER-SPACE-LIGHT.md](../third_party/bazil-fuse/ENTER-SPACE-LIGHT.md).
- `mounts.Manager` keeps desired state (wanted or not wanted). A reconcile pass every 5 seconds mounts what is wanted, runs health checks (rclone's mount list plus a timed directory read), and remounts after two failures with backoff. A wall-clock gap much longer than the tick means the machine slept, and triggers immediate health checks.

## The built-in Windows drive

```
internal/cloudfiles/cfapi    cldapi.dll bindings (pure Go, 64-bit)
internal/cloudfiles/engine   two-way sync between a Local interface and an rclone fs.Fs; no Windows code
internal/cloudfiles          sync root, callbacks, the local folder, watcher, drive letter, Explorer sidebar
```

A drive is a **sync root**: an ordinary NTFS folder of placeholder files. A drive letter is a `subst` of that folder (per user, no administrator rights); the folder then lives under `%LOCALAPPDATA%\EnterSpaceLight\drive-files`.

- Windows calls the app to list a folder the first time it is opened, to download a file's content, and **before** any delete or rename, which the app can refuse. See rule 16 about deletes.
- Local edits are found by watching the folder. A file is uploaded after 3 quiet seconds, opened so nothing can write to it meanwhile, and marked in sync only if it still hasn't changed. Remotes that show half-written files get a temporary name first.
- Server changes are found by re-listing the folders that have been opened (immediately for remotes with change notification).
- The engine keeps a **record** of each item as the server had it when both sides agreed (`drives/<hash>/items.json`). That record is what tells a local edit from a server one.

The rules, each with a test in `engine_test.go`:

1. The server is deleted from only after Windows has asked to delete an item **and** the item has gone from the folder (or in a move out of the drive). An item merely missing from the folder is put back. With `KeepDeleted`, rule 18 applies to that delete.
2. A folder is never deleted recursively on the server: Explorer deletes the contents one by one, and anything it didn't see stops the folder's delete.
3. A local item with unsent changes is never overwritten or removed. The check and the change happen under one exclusive handle.
4. Changed on both sides → both kept.
5. A failed listing changes nothing; an item must be absent from two good listings before the local copy goes.
6. Without a record nothing is deleted. A damaged records file is set aside.
7. A drive refuses a folder that already has files in it unless it made that folder for the same remote.
8. Uploads never hold a global lock: Windows gives a delete or a folder listing about a minute. Server-side moves **do** hold it (renames, and moving a file to or from the trash). On a server that moves by copying, a very large file can hold up other renames and deletes, which are then refused or retried; replacing a file by rename takes two such moves.
9. Between approving a delete or rename and Windows finishing it, the paths are held, so a sync pass can't send the old name back.
10. A rename or download only applies to the server version this computer has seen.
11. Uploads never delete their destination, even when the server's result differs from what was sent. Replacing or case-renaming sets the old file aside under a visible name, and only puts it back onto a name confirmed free: a failed reply doesn't mean nothing happened.
12. Only placeholders actually created are given the server's history, and a downloaded copy without a record is never released.
13. Versions are compared with `samePrint`: a checksum decides when both sides have one; times less than a second apart only match if one is a whole second (S3 lists milliseconds and answers whole seconds; `s3_test.go` runs rclone's real S3 backend).
14. A listing taken before the engine changed the server is thrown away.
15. A rename to `.tmp` in the same folder may be an editor's save; if nothing takes the original's place in 30 seconds it is renamed back.
16. **A delete request isn't a delete.** To recycle, the shell asks to delete, sends the same callback with `IS_UNDELETE`, then renames into `$Recycle.Bin` (for a folder: files are asked and taken back, folders only asked). Acting on the first request lost never-downloaded files, and whole folders, when the move was then refused. `deletes.go` only approves; it commits after 3 s if the item is really gone, and an undelete or a new item of the same kind under the name cancels. Even `DELETE_COMPLETION` proves nothing.
17. A queued delete names one version, and the folder and server are checked again while the path is claimed and the lock held. A rename first sends the deletes that have happened under its source and destination, and forgets the rest. Committing never waits for a transfer; temporary failures are retried for 10 minutes. Moving out of the drive queues its deletes the same way. The queue is in memory: if the app stops first, the item reappears.

18. **With `KeepDeleted`, a user's file is moved, never destroyed** (`trash.go`): to `.enterspace/trash/<day>_<drive mark>[~n]/<path>`, per bucket where the drive is a whole account. A move that fails leaves the file where it was; there is no fallback to deleting. The same applies to a file replaced by a rename. Within the drive engine only emptying and expiry destroy them, one listed file at a time, and never recursively (other tools, and a `delete_excluded` sync that started before there was anything to find, are not stopped). Expiry takes only this drive's mark, because other computers share the folder. Restoring claims the name first (an upload to it may be in flight) and never replaces anything. Clutter (`desktop.ini`, `Thumbs.db`, `.DS_Store`) is still deleted outright when its folder goes.

**Explorer registration** (`cfapi/shell_windows.go`, the Windows Runtime's `StorageProviderSyncRootManager`) gives the status column, “Free up space”, “Always keep on this device” and a sidebar entry. It changes how deletes arrive. Measured on Windows 11 26H2: recycling a never-downloaded file reports success, nothing reaches the Recycle Bin, and the app sees ordinary delete requests, which it can't tell from a permanent delete. So **a folder is only registered while a delete can't destroy a server copy**, which for an online-only file is the only copy (keeping, or read-only):

- Whether it is registered is read from Windows' own record (`HKLM\…\SyncRootManager`); anything but a clear “no” counts as yes.
- If it should no longer be and can't be unregistered, keeping stays on (without expiry); if the server can't keep, the drive doesn't connect.
- One drive per folder, reserved before Explorer is told anything.
- Registration must come before `CfRegisterSyncRoot`.

Content that hasn't uploaded is never in the trash. Measured with it registered, on a folder drive: recycling an edited or brand-new file that hadn't uploaded left it in the Recycle Bin (a drive letter has none); and unsent changes made while disconnected survived unregistering and registering again.

Known limits of the trash: expiry trusts this computer's clock, so a clock set far ahead removes this drive's deleted files early; after a reinstall its older ones never expire; a junction can still give two drives one folder.

A drive letter is named through `MountPoints2\\<letter>\\_LabelFromReg`; the `DriveIcons` keys are ignored for a `subst`.

Streaming: hydration is progressive, but Defender’s real-time scan can hold a program’s first read until the whole file has arrived. Measured on the NAS Windows 11 26H2 VM (2 MB/s, 120 MB): Windows sent one fetch for the whole file for a 4 KB read, the read returned after 59 s, and `New-MpPerformanceRecording` showed a 58.1 s scan of the file in the reading process. Same result with a file starting like an MP4. GitHub’s runners got the first bytes in 0.1–0.2 s; their image script (`actions/runner-images`, `Configure-WindowsDefender.ps1`) turns real-time monitoring off and excludes `C:\` and `D:\`, so nothing about Defender is proven there, including the Defender scan check. WinFsp with Defender on is unmeasured.

Known limits: a modified, partly downloaded file whose server copy changes stays unsent with an error; moving one file over another while the app is closed can leave records describing the wrong file (the content remains on the server under its old name); with the records lost, a downloaded file deleted on the server is uploaded again.

`cfapi`'s structure layouts are checked against the Windows SDK header: `testdata/layout.c` prints them in CI, which compares the output with `testdata/layout.txt`, and `layout_test.go` compares the Go definitions with that file on every platform.

Two behaviours of Windows worth knowing:

- Callback paths use whatever form the calling program used, including 8.3 short names (`RUNNER~1`), so they are expanded before matching.
- A placeholder folder can only be read while a provider is connected, so removing a drive connects a temporary one.

### Why not only WinFsp

WinFsp is GPLv3 with an exception for free software: it may be linked and its installer redistributed only by software under a free licence that is never distributed with proprietary software. Anything else needs a commercial licence. The alternatives considered:

| Option | Why not the default |
|---|---|
| Cloud Files API | **Chosen.** Part of Windows 10 1709+, per user, no driver. Cost: it is a synced folder, so we own the sync logic, and opened files take disk space. |
| WebDAV on loopback + Windows' WebClient | Deprecated by Microsoft (November 2023) and not started by default; small default file size limit. |
| NFS on loopback | The Windows NFS client isn't in Home editions and needs administrator rights. |
| SMB on loopback, alternate port | Needs Windows 11 24H2, and an SMB server we would have to write or trust. |
| Dokany | LGPL, so freer, but still a third-party kernel driver to install, and rclone has no support for it. |
| Our own driver | Kernel code, an EV certificate and Microsoft attestation signing. |

## Syncs

`jobs.Runner` starts rclone `sync/*` calls with `_async`, polls `job/status` and `core/stats` (per-job stats group), and retries after rclone's own retries give up, unless the error is permanent. Bisync remembers per source and destination pair whether it has completed the required first `--resync`.

`jobs.Scheduler` is a pure function of the clock, the settings and the runner's bookkeeping, evaluated every 15 seconds. That's why intervals and daily slots catch up correctly after sleep. Drive triggers match by volume serial or filesystem UUID, never by letter or path. `{volume}` in a path expands to wherever the drive appeared.

## Local API

Served on `127.0.0.1:<random>`. The CLI reads the address and bearer token from `api.json`. The app window signs in with a one-time code and gets a session cookie. See `SECURITY.md`. `/api/events` is a Server-Sent Events stream of "changed" pings, coalesced to at most one every 400 ms, and the UI re-reads `/api/status`.

## Sandbox

`ESL_HOME=<dir>` moves settings, state, cache, logs, `rclone.conf` and default mount folders inside `<dir>`. It also disables autostart and bookmarks and uses a separate keychain entry. It wins over `RCLONE_CONFIG`. The end-to-end test runs this way and checks that a decoy `RCLONE_CONFIG` is never touched.

## Tests

- `scripts/windows-vm-test.sh`: the built-in drive and real-app tests in a Windows 11 desktop VM with Defender on (set `NAS_VM` to the script that drives the VM). Run it before a Windows release: GitHub’s runners turn Defender off.
- `go test -race ./...`: settings validation, tuning (including that every option name exists in rclone), mount reconcile and watchdog, runner retries, scheduler catch-up, volume diffing.
- `go test -tags e2e -run TestE2E ./internal/daemon`: the real daemon in a sandbox, covering the API security checks, a filtered copy, a two-way sync and validation. With `ESL_E2E_MOUNT=1` (CI installs FUSE or WinFsp) it also mounts and does reads, seeks, writes and renames through the drive.
- `go test -tags e2e ./internal/linuxmount` (Linux with FUSE): a child process mounts a drive, limits itself to one processor and uses the drive. Without the fix it freezes every time; the test then aborts the FUSE connection.

## Android

The same daemon, bound with gomobile (`mobile/`) inside a small Kotlin app
(`android/`, no third-party Java code). The settings screens are the same web
UI in a WebView, signed in with a one-time code.

- **Drives:** `internal/androidfs` registers as rclone's mount implementation,
  so `mount/mount`, tuning, health checks and remounting are unchanged. It
  keeps the live VFS; `DrivesProvider` (a `DocumentsProvider`) serves it with
  proxy file descriptors. Android passes append mode to those descriptors but
  doesn't apply it, so the provider offsets appended writes itself.
- **Host:** `internal/android.Host` is what the engine asks of the app
  (browser, notifications, Keystore, permissions). rclone's browser sign-in
  goes through it.
- **Background:** a `specialUse` foreground service (Android 15 limits
  data-sync services to six hours a day), a boot receiver, and a 15-minute
  alarm because timers stop while the phone dozes.
- **Holds:** the app reports network and charger state; the scheduler holds
  due runs and owes exactly one when the reason clears.
- **Platform traps:** `GOOS=android` also satisfies the `linux` build tag; Go
  can't find the phone's time zone (the app passes it in); `/data/local/tmp`
  isn't writable (`TMPDIR` is set).
- **Tests:** `go test ./internal/androidfs ./internal/android` run anywhere;
  `scripts/android-qa.sh` runs the app on an emulator.
