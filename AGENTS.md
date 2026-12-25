# MonitorBar — Agent Guide

macOS menu-bar app (Go + [mygo](https://mygo.egoist.dev/), single `.app`, `LSUIElement`) that controls external monitors. It handles scene presets, brightness/warmth, volume/mute, input switching, refresh rate, and HiDPI. Target hardware: HyperOS monitors (e.g. REDMI G Pro 27U) via their LAN API, plus any DDC/CI monitor. Apple Silicon, macOS 12+. The README (Chinese first, English section at the end) is the user-facing spec.

## Commands
```bash
go tool mygo dev                                   # dev with auto-restart
go vet ./... && go test -race ./...                # CI gate (macos-15): unit + headless UI tests
go run . --probe                                   # inspect displays, DDC/CI readings, LAN discovery
MONITORBAR_SNAPSHOTS=docs/screenshots go test -run TestSnapshots .   # regenerate panel screenshots (dark + _light)
go tool mygo build -platform darwin/arm64 -o /tmp/mb-release         # package .app + dmg
```
- **External-volume gotcha**: This repo lives on `/Volumes/secondary`, where mygo's DMG step can fail on `hdiutil` mount permissions. Always build with `-o` pointing at a local dir (default output is `build/darwin-arm64/`).
- The version lives in `mygo.json` (`version`, bundle id `com.samuelhu.MonitorBar`). Release builds are Developer ID signed and notarized.

## Architecture
| Path | Responsibility |
| --- | --- |
| `main.go` / `app.go` / `cli.go` / `probe.go` | Entry, CLI flags and headless actions, `--probe` diagnostics, menu-bar icon, panel size and position |
| `store.go` | State and actions. Network and DDC work runs in goroutines; results return to the UI thread via `post`. `controlCatalog` decides which picture controls appear |
| `panel.go` / `content.go` / `widgets.go` / `theme.go` / `icons.go` | One-page panel UI, layout, light/dark `skin`, icons |
| `settings.go` / `i18n.go` | Per-display settings persisted to `~/Library/Application Support/MonitorBar/settings.json`; zh/en strings |
| `internal/mitv` | HyperOS LAN remote (port 6095) and `/24`–`/22` discovery |
| `internal/display` | macOS platform layer: displays, modes, Gamma, DDC/CI over IOAVService I2C (`ddc.go` VCP codes, `InputName`) |

## Invariants
- **Control routing**: Input and volume try LAN first, then DDC/CI. Brightness uses the DDC/CI hardware backlight when available, otherwise software dimming via the Gamma table (re-applied after mode change or wake).
- **Never fake state**: The LAN API has no current-input readback, so highlight an input only when DDC/CI verifies it. Picture controls appear only when the monitor responds.
- **Threading**: Never touch UI state off the main thread; marshal results through `post`.
- **Single app, no extras**: No tabs, webviews, daemons, accounts, telemetry, or external services; LAN requests only when needed.
- **New monitor brands**: Add a channel modeled on `internal/mitv` and wire it into `store.go`. Don't special-case the UI.
- **Bilingual UI**: Every user-visible string is written inline as `tr("中文", "English")` (language state in `i18n.go`; tests run in `zh`); keep the README zh/en sections in sync.
