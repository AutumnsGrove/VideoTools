# CameraSync

Fast, concurrent media file syncer written in Go. Copies photos and videos from a camera's SD card (DCIM) to an organized date-based folder structure.

Rewritten from the original Python `sync_concurrent.py` for speed and portability — single binary, zero dependencies.

## Install

```bash
cd CameraSync
go build -o camera-sync .

# Install the binary system-wide
sudo cp camera-sync /usr/local/bin/

# Set up your global config so it works from anywhere
mkdir -p ~/.config/camera-sync
cp config_template.json ~/.config/camera-sync/config.json

# Edit with your actual paths
nano ~/.config/camera-sync/config.json
```

After this, just run `camera-sync` from any directory.

## Configuration

CameraSync looks for a config file in this order:

1. Path passed via `-config` flag
2. `./config.json` in the current directory
3. `~/.config/camera-sync/config.json`

If no config is found, built-in defaults are used. CLI flags always override config values.

### config.json

```json
{
  "source": "/Volumes/MicroSD/DCIM",
  "destination": "/Volumes/External",
  "workers": 8
}
```

### Full config with custom extensions

```json
{
  "source": "/Volumes/MicroSD/DCIM",
  "destination": "/Volumes/External",
  "workers": 8,
  "video_extensions": [".mp4", ".mov", ".avi", ".mkv", ".m4v", ".3gp"],
  "photo_extensions": [".jpg", ".jpeg", ".png", ".tiff", ".tif", ".heic", ".heif"]
}
```

Copy `config_template.json` to `config.json` and edit to match your setup.

For global config, place it at `~/.config/camera-sync/config.json` so it works from any directory.

## Usage

```bash
# Use config file (auto-discovered)
camera-sync

# Override source/destination
camera-sync -src /Volumes/SD/DCIM -dst ~/Media

# Explicit config path
camera-sync -config /path/to/config.json

# More workers for fast drives
camera-sync -workers 16
```

## Output Structure

Files are organized by date with ordinal day suffixes:

```
/Volumes/External/
  2026/
    April/
      10th/
        video-001-2026-04-10.mp4
        video-002-2026-04-10.mov
        photos/
          photo-001-2026-04-10.heic
          photo-002-2026-04-10.jpg
      9th/
        video-001-2026-04-09.mp4
```

## How It Works

1. Recursively scans the source DCIM path for media files
2. Groups files by date and type (video/photo)
3. Matches existing destination files by recording time plus size (or compressed tag), never by card position; new files are numbered after the highest existing number in that day's folder
4. Copies concurrently using a goroutine worker pool
5. Skips files already at the destination (identical or compressed)
6. Preserves file modification times

## CLI Flags

| Flag | Default | Description |
|------|---------|-------------|
| `-src` | from config | Source DCIM path |
| `-dst` | from config | Destination base path |
| `-workers` | from config (8) | Concurrent copy workers |
| `-config` | auto-discover | Path to config.json |
| `-verify` | | Audit all source files against the destination (read-only) |
| `-prune` | | Verify, then move every verified source file to the Trash |
| `-dry-run` | | Preview only — with `-prune`, shows the delete queue without moving anything |
| `-yes` | | Skip confirmations; with `-prune`, moves the queue without asking |

### Verification statuses

| Status | Meaning | Fails the run? | Prunable? |
|--------|---------|----------------|-----------|
| `PASS` | Identical size, or a compressed copy we made | no | yes |
| `EMPTY SRC` | Source file itself is 0 bytes (aborted recording) | no | yes (nothing in it) |
| `MISSING` | Destination not on the external drive | yes | no |
| `EMPTY` | Destination is 0 bytes (interrupted copy) | yes | no |
| `CORRUPT` | Size mismatch, not ours, not playable | yes | no |
| `TRUNCATED` | Playable but wrong size | yes | no |

## Pruning the Card

Once everything is on the external drive, `-prune` clears the card:

```bash
# Preview what would be trashed (runs the full verification pipeline)
camera-sync -prune -dry-run

# Verify, then move the verified files to the Trash in one batch
camera-sync -prune

# Unattended
camera-sync -prune -yes
```

The full aftercare verification runs first, and **only** files that verify as
`PASS` (exact size match) or `COMPRESSED` (copy we compressed ourselves)
are queued. `MISSING`, `EMPTY`, `CORRUPT` and `TRUNCATED` files always stay on
the card. Each queued path is re-checked on disk at plan time, so a stale audit
can't queue something that has since changed.

**0-byte recordings** (aborted/unfinalized captures — the camera creates the
filename but never writes data) are queued automatically too, listed under
"Empty recordings" in the queue. There is nothing in them to lose, and they
otherwise fail verification on every run because they can never be copied.

Pruning always asks for confirmation before touching anything (default is *no*).
`-yes` skips the prompt, and a non-interactive stdin also declines, so piping
into the tool never deletes files by surprise.

Safety rails:

- Refuses to run if the source or destination is missing (external drive unmounted)
- Refuses to run if source and destination are on the same volume
- Only ever touches files inside the source tree
- Shows the queue and asks for confirmation (unless `-yes`)
- Verifies each file actually left the card after trashing

On macOS, files are moved through Finder, so card contents land in the card's
own `.Trashes` folder (they don't eat internal disk space) and keep "Put Back"
metadata. Empty the Trash to reclaim the space.
