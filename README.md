# Solo

A desktop app for coding with Claude agents, on one screen: your todos and a chat with **Solo** on the
left, and a board of **cards** on the right. Solo turns each task you give it into a card: one Claude
agent in its own git worktree and branch, which you follow on the board and talk to directly. Ask for a
review when you want one, then land it.

![Solo](docs/screenshots/dark-main.png)

Built with Go and [jamb](https://github.com/tyler-builds/jamb). Solo runs your own Claude Code through
`claudesdk`, a small Go port of the Claude Agent SDK for Python, in the same process. See
[docs/ARCHITECTURE.md](docs/ARCHITECTURE.md).

## Run

Needs Go 1.27, git, Claude Code, and a Claude login (Claude Code's, or `ANTHROPIC_API_KEY`).

```
go run ./cmd/solo
```

The first run walks you through a short setup: it checks that Claude Code is installed and signed in, lets you
pick the models and effort for Solo and its threads, adds the folders that hold your repositories (suggesting ones
such as `~/code` when they hold any), checks `gh` or `glab` for pull requests and how they merge, and sets a few
preferences. Every step can be skipped and keeps its defaults; all of it is in Settings later, and Settings ›
General can run the setup again. A project that isn't in git, or has no commits yet, works too: its threads edit the folder directly, without
their own copy, until you click "Put in git" or commit. A board card there still shows what it changed, from
a snapshot Solo keeps of the folder in its own data folder. Data lives in `~/.local/share/solo` (`%LOCALAPPDATA%\Solo` on Windows;
`SOLO_DATA_DIR` picks another folder, such as an empty one to see the setup again); `SOLO_DEBUG=1` also records raw
SDK messages under `logs/` there.

## Package

```
./scripts/appimage.sh                 # dist/Solo-x86_64.AppImage (Linux)
VERSION=0.2.0 ./scripts/windows.sh    # dist/Solo-0.2.0-windows-amd64-setup.exe and .zip (builds from Linux too)
uas add dist/Solo-x86_64.AppImage     # optional: install the AppImage with uas
```

Settings › General shows the build's version: `VERSION` when it is set, as a release sets it, or else
git's description of the commit, such as `0.6.0-3-gcb015ff` for three commits after 0.6.0
(`scripts/version.sh`). The web client shows its own and the machine's.

Both need Go; the AppImage also needs `mksquashfs`, and the Windows installer NSIS (`makensis`;
without it only the zip is built). The app is one program: it needs only Claude Code installed and
signed in, and finds `claude` on PATH or where its installer puts it (Settings shows what it found and
takes a path to use instead).

Releases: push a tag such as `v0.2.0` and `.github/workflows/release.yml` tests, builds both and
publishes them as a GitHub release (a tag with a suffix, such as `v0.2.0-beta.1`, is a pre-release).
Running the workflow by hand builds them as an artifact without releasing.

Updates: a released Solo looks for a newer release whenever its window comes to the front, in the
background and at most every ten minutes (jamb's `update` package). On Windows it downloads the release,
checks it against `SHA256SUMS`, and a "Restart to update" button in the title bar installs it (the
installer, silently, or the zip's `solo.exe`). Elsewhere the title bar only says a newer Solo is out: the
AppImage embeds its update information, so Gear Lever, AppImageUpdate or uas update it. A build between
releases doesn't look.

## Develop

```
go test ./...                                   # unit tests, with a fake claude (internal/agent/agenttest)
go test -tags live -run Live ./claudesdk ./internal/...   # real Claude, small cost
SOLO_SHOTS=/tmp/shots go test ./internal/gui -run 'TestShots|TestSetupShots'   # screenshots for review
go run ./cmd/solo-harness -cwd <repo> "<task>"  # one session in the terminal
```

## License

Solo is licensed under the Apache License, Version 2.0. See [LICENSE](LICENSE) and [NOTICE](NOTICE).
Its release builds also contain third-party software under its own licenses, listed in NOTICE.
`claudesdk` is ported from the Claude Agent SDK for Python (MIT License; see
[claudesdk/LICENSE-claude-agent-sdk-python](claudesdk/LICENSE-claude-agent-sdk-python)).
