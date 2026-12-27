<div align="center">
  <img src="android/app/src/main/res/drawable-nodpi/tms_splash_logo.png" width="180" alt="TMS Music Server Logo" />
  <h1>TMS — Telegram Music Server</h1>
  <p><b>Fast, zero-storage, on-device Telegram music server written in Go and packaged for Android.</b></p>
  <p>Streams lossless audio (FLAC, ALAC, DSF, Dolby Atmos, MP3, Opus) and ZIP64 archives straight from Telegram to <b>OpenSubsonic</b> and <b>BitChord</b> clients — hosted directly on your phone with SQLite (WAL + FTS5).</p>
</div>

---

## Features

- **On-Device Native Engine:** Compiles the entire Go backend into a compact `arm64-v8a` Android `.aar` via `gomobile` — no VPS, cloud DB, or Python runtime required.
- **OpenSubsonic & BitChord Ready:** Connects directly over `http://127.0.0.1:8080` to apps like Resonada, Symfonium, Feishin, Tempo, Amperfy, and BitChord.
- **Zero-Disk Byte-Range Streaming:** Serves HTTP `206` partial content straight from Telegram via 4 KB-aligned `upload.getFile` chunk pulls (`512 KB` chunks) with seamless split-file (`.001`/`.002`) and **ZIP64** (`STORED` & `DEFLATE`) support.
- **Instant Restart Persistence:** Channel peers (`channel_id` + `access_hash`) and track metadata are stored in SQLite so previously indexed tracks stream immediately after restarting the app — no re-scan required.
- **Fast Search & Low Memory:** SQLite **WAL + FTS5** prefix search paired with thread-safe byte-bounded LRU caches (`24 MB` default mobile budget across head, tail, fast-start, and artwork caches).
- **Embedded Cover Art:** Extracts FLAC `PICTURE` and ID3v2 `APIC` artwork directly from the track header without downloading full files.
- **Realtime Channel Sync:** Automatically indexes newly posted audio files in monitored channels while the server is running.
- **Android Foreground Service:** Persistent notification with Stop action, `WifiLock`, dark Material 3 Compose UI, splash screen, adaptive launcher icon, and battery optimization shortcut.

---

## Architecture

```text
┌──────────────────────────────────────────────────────────────────────┐
│                   Android App (Kotlin + Compose)                     │
│  • Animated Splash & Dark Dashboard UI                               │
│  • Foreground Service (persistent notif + WifiLock)                  │
│  • Telegram Auth Flow (Phone → OTP → 2FA) & Channel Scanner          │
└───────────────────────────────┬──────────────────────────────────────┘
                                │ gomobile bridge (mobile/bridge.go)
                                ▼
┌──────────────────────────────────────────────────────────────────────┐
│                   Native Go Engine (tms.aar)                         │
│                                                                      │
│  ┌────────────────────────────────────────────────────────────────┐  │
│  │  Local HTTP Server (127.0.0.1:8080)                            │  │
│  │  • OpenSubsonic REST API (/rest/*, JSON + XML, salted MD5)     │  │
│  │  • BitChord Addon API (/music/{secret}/*, ISRC, quality tiers) │  │
│  │  • CORS, per-IP auth rate limiter, HTTP 206 byte-range engine  │  │
│  └──────────────┬────────────────────────────────┬────────────────┘  │
│                 │                                │                   │
│                 ▼                                ▼                   │
│  ┌──────────────────────────────┐  ┌──────────────────────────────┐  │
│  │  Byte-Bounded LRU Caches     │  │  SQLite (WAL + FTS5)         │  │
│  │  • Head slice (128 KB tags)  │  │  • sources (channel peers)   │  │
│  │  • Tail slice (512 KB moov)  │  │  • tracks & split byte-maps  │  │
│  │  • Fast-start prefix (2 MB)  │  │  • tracks_fts (BM25 search)  │  │
│  │  • Embedded cover art cache  │  │  • Pure Go (zero CGO)        │  │
│  └──────────────────────────────┘  └──────────────────────────────┘  │
│                 │                                ▲                   │
│                 ▼                                │                   │
│  ┌────────────────────────────────────────────────────────────────┐  │
│  │  MTProto Streaming & Indexing Layer (gotd/td)                  │  │
│  │  • DC-aware InputDocumentFileLocation cache + auto-refresh     │  │
│  │  • Channel peer persistence & history backfill (batches of 100)│  │
│  │  • Realtime OnNewChannelMessage listener                       │  │
│  │  • Remote ZIP64 parser (STORED / DEFLATE)                      │  │
│  │  • Header tag & cover art sniffer (FLAC / DSF / MP4 / ID3v2)   │  │
│  └────────────────────────────────────────────────────────────────┘  │
└───────────────────────────────┬──────────────────────────────────────┘
                                │ MTProto (TLS)
                                ▼
                    Telegram Channels & Groups
                                │
                                ▼ (loopback HTTP 206)
          Resonada • Symfonium • Feishin • Tempo • BitChord
```

### Module Breakdown

| Path | Responsibility |
| :--- | :--- |
| `cmd/tms/` | Standalone desktop CLI entrypoint for fast local testing on Windows/Linux/macOS. |
| `mobile/` | `gomobile`-compatible `Engine` bridge exposing lifecycle, Telegram auth, and scan APIs to Kotlin. |
| `internal/config/` | JSON config manager stored inside the app's private data directory (auto-generates addon secret and mobile cache budgets). |
| `internal/model/` | Core data models (`Source`, `Track`, `SplitPart`, `ArtistSummary`, `AlbumSummary`), quality tiers, and deterministic entity IDs. |
| `internal/cache/` | Thread-safe byte-bounded LRU cache tuned to prevent OOM on mobile devices. |
| `internal/db/` | Zero-CGO SQLite (`modernc.org/sqlite`) schema with WAL journaling, FTS5 full-text triggers, additive migrations, and artist/album aggregations. |
| `internal/zip/` | Zero-disk ZIP64 central directory and local header parser supporting `STORED` (0) and `DEFLATE` (8) entries. |
| `internal/sniffer/` | Remote header metadata sniffer (FLAC, DSF, ID3v2/MP3, MP4/ALAC/Dolby Atmos/360RA) and embedded artwork extractor (`PICTURE` / `APIC`). |
| `internal/tg/` | `ByteSource` interface + `gotd/td` implementation with persistent session storage, OTP/2FA `AuthPrompt`, cached channel peers, file-reference auto-refresh, and aligned range streaming. |
| `internal/indexer/` | Channel resolver (`@username`, `t.me` links, or numeric IDs), history backfill scanner, and single-document/ZIP64 indexer. |
| `internal/server/` | Local HTTP server implementing OpenSubsonic REST, BitChord addon manifest/search/ISRC/stream endpoints, 3-tier cache lookups, and HTTP `206` range delivery. |
| `android/` | Minimal Kotlin + Jetpack Compose Android app wrapping `tms.aar` in a Foreground Service with adaptive icons, splash screen, and battery optimization shortcut. |

---

## How It Works

1. **Startup & Persistence:** On launch, `MusicHostService` starts the Go engine with the app's private `filesDir`. SQLite opens in WAL mode and loads saved Telegram channel peers when the MTProto session reconnects.
2. **Indexing Without Downloading:** During a scan, TMS reads only the first `128 KB` (or the ZIP64 tail directory) over MTProto to extract format, sample rate, bit depth, duration, ISRC, and tags — zero audio files are stored on disk.
3. **Fast Playback & Seeking:** When a player requests a song, small header/tail tag probes hit the LRU RAM cache directly, while playback streams in 4 KB-aligned `512 KB` chunks over MTProto. Stale `file_reference` tokens are refreshed automatically using the persisted channel `access_hash`.
4. **Live Updates:** While connected, new audio uploads posted to monitored channels are detected via `OnNewChannelMessage` and indexed into SQLite automatically.

---

## Supported Protocols

| Protocol | Endpoint | Auth |
| :--- | :--- | :--- |
| **OpenSubsonic / Subsonic** | `http://127.0.0.1:8080` (`/rest/*`) | Salted MD5 token (`t` + `s`) or password (`p`, plain / `enc:` hex). Default: `music` / `music`. |
| **BitChord Addon** | `http://127.0.0.1:8080/music/{secret}/manifest.json` | Random secret generated on first boot (copyable from the Android dashboard). |

---

## Local Build & Development

### Requirements
- **Go 1.26+**
- **Android SDK + NDK** (for building `tms.aar` and the APK)
- **Android Studio** (to run/debug the Android app)

### 1. Run the Go Core on Desktop
```powershell
go mod tidy
go test -v ./...
go run ./cmd/tms
```

### 2. Build the Android Native Library (`tms.aar`)
```powershell
go install golang.org/x/mobile/cmd/gomobile@latest
go get -tool golang.org/x/mobile/cmd/gobind
$env:ANDROID_NDK_HOME = "$env:ANDROID_HOME\ndk\<ndk-version>"
gomobile bind -target=android/arm64 -androidapi=24 -o android/app/libs/tms.aar ./mobile
```

### 3. Run the Android App
1. Open `android/` in **Android Studio** and sync Gradle.
2. Run on an `arm64-v8a` Android device (Android 7.0+).
3. Tap **Start Server**, sign in with your Telegram account (`API ID`/`API Hash` from [my.telegram.org](https://my.telegram.org/apps) + phone/OTP), and scan your music channel.
4. Copy the OpenSubsonic or BitChord URL into your player app.

---

## Roadmap

We are planning to add support for **M3U** and **WebDAV** also, along with many other enhancements.
