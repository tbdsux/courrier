# courrier

[![CI](https://github.com/tbdsux/courrier/actions/workflows/ci.yml/badge.svg)](https://github.com/tbdsux/courrier/actions/workflows/ci.yml)

A fast, keyboard-friendly desktop mail client for macOS, Windows and Linux.
It is written in Go with [MyGo](https://mygo.egoist.dev)'s native UI: no
Electron, no bundled browser. The only web view is the system's own, used to
show HTML mail in a sandbox (no scripts, no remote images unless you allow them).

![courrier: the inbox in the dark theme, with each account's folders in the sidebar](docs/app-1.png)

![courrier: the one-line message list in a warm theme, with two accounts' folders](docs/app-2.png)

![courrier: General settings in the Nord theme, with the theme picker open](docs/app-3.png)

## Features

- **Any account**: IMAP or POP3 for incoming mail, SMTP for outgoing, with
  SSL/TLS, STARTTLS or none. Presets for Gmail and Outlook, and
  "Sign in with Google / Microsoft" (OAuth2) when the build has client IDs.
- **Three panes**: folders, message list, message. A unified inbox and a
  flagged view across all accounts. The sidebar lists every account, the
  unified mailboxes, unread or favorite folders, or a single account. HTML mail, and
  attachments to save, or to open in their app when they're documents or media.
- **Works offline**: mail is cached locally. Read, flag, archive, delete and
  move without a connection; actions and sent mail go out once you're back
  online. Drafts survive a crash or a quit.
- **Conversations**: replies grouped into one thread, your own included.
  Mute one to archive it and keep its new replies out of the Inbox.
- **Search**: instant local search, and server search for older mail.
- **Reading**: one-click unsubscribe, calendar invites at a glance, print,
  and text zoom. Mail from no-reply addresses says so, and offers no reply
  that would reach no one. Answer a calendar invite with Accept, Maybe or
  Decline, and change your answer later.
- **Safety**: a warning when a message fails its sender checks (DMARC, SPF,
  DKIM), a prompt before opening a link that shows one site but goes to
  another, and S/MIME signature checks. PGP and S/MIME mail is labeled as
  signed or encrypted (courrier can't decrypt it yet). Images that tell the
  sender you opened a message stay blocked, even when you load the others.
  Block a sender in one click: their mail goes to Junk, now and later.
- **Rules, snooze and send later**: sort new mail automatically, snooze a
  message until a time you pick, schedule a send, templates and saved searches.
- **Follow-ups**: "Remind me if no reply" on a message you sent brings it
  back, flagged and with a notification, if no one has answered by the time
  you pick.
- **Identities and signatures**: send as any of your addresses, each with its
  own name and signature.
- **In the background**: new-mail notifications, unread count on the
  Dock/taskbar and in the menu bar, start at login, default `mailto:` handler.
- **Big mailboxes**: CONDSTORE/QRESYNC sync, a cache size you choose
  (Settings → Storage), and export to mbox.
- **Your language**: English, French, Spanish, Japanese, Korean and
  Simplified Chinese, following the system's language or the one picked in
  Settings → General, switched without a restart.
- **Auto-updates** from GitHub releases, signed.

### Keyboard shortcuts

| Key | Action | Key | Action |
|---|---|---|---|
| `J` / `K` | Next / previous message | `R` | Reply |
| `U` | Mark read / unread | `A` | Reply all |
| `S` | Flag / unflag | `F` | Forward |
| `!` | Junk / not junk | `M` | Mute / unmute |
| `E` | Archive | `Z` | Snooze |
| `#`, `Delete`, `⌫` | Delete | `V` | Move to… |
| `⌘N` / `Ctrl+N` | New message | `⌘F` / `Ctrl+F` | Search |
| `⌘K` / `Ctrl+K` | Command palette | `⌘P` / `Ctrl+P` | Print |
| `⌘=` / `Ctrl+=` | Zoom in | `⌘-` / `Ctrl+-` | Zoom out |
| `⌘0` / `Ctrl+0` | Actual size | | |

## Install

Download the latest build for your system from the
[Releases](https://github.com/tbdsux/courrier/releases) page:

| System | File |
|---|---|
| macOS | `courrier <version> <arch>.dmg` (arm64 for Apple silicon): open it and drag courrier to Applications |
| Windows | `courrier Setup <version> <arch>.exe`: run the installer |
| Linux (Debian/Ubuntu) | `courrier_<version>_<arch>.deb`: `sudo apt install ./courrier_*.deb` |
| Linux (other) | `courrier-<version>-linux-<arch>.tar.gz`: `sh install.sh courrier-*.tar.gz` |

> **macOS builds are not signed or notarized yet.** macOS will say courrier
> "can't be opened". To run it anyway: try to open it once, then go to
> System Settings → Privacy & Security and click **Open Anyway**, or run
> `xattr -dr com.apple.quarantine /Applications/courrier.app`. Because the
> build is unsigned, macOS may also ask again for Keychain access after each update.

HTML mail uses the system web view: on Linux that is WebKitGTK 4.1
(`sudo apt install libwebkit2gtk-4.1-0`, which the `.deb` pulls in), on
Windows 10 the [WebView2 Runtime](https://developer.microsoft.com/microsoft-edge/webview2/)
(Windows 11 has it). macOS needs nothing.

Installed copies update themselves: menu **Check for Updates…**, or
Settings → General → Updates.

Your passwords never sit in plain text: they are sealed in the local
database with a key kept in the system's credential store (Keychain on
macOS, Credential Manager on Windows, Secret Service on Linux). The first
launch may ask once to allow courrier to use it.

## Build from source

You need [Go](https://go.dev/dl/) 1.27.3 or later. Nothing else: no cgo and no
C toolchain (Linux and Windows 10 need the web view above to *run* it). The MyGo CLI is pinned in `go.mod` as a
Go tool, so `go tool mygo` runs the right version.

```sh
git clone https://github.com/tbdsux/courrier.git
cd courrier

go tool mygo dev        # run it, rebuilding as the code changes
go tool mygo build      # a production build for this machine, in build/<os>-<arch>/
```

Cross-compile from any machine:

```sh
go tool mygo build -platform darwin/universal,windows/amd64,linux/amd64
```

Windows installers need [NSIS](https://nsis.sourceforge.io) (`makensis`);
without it the build skips the installer and still writes `courrier.exe`.

### Tests

```sh
CGO_ENABLED=0 go test ./...
go tool mygo vet .
```

### Google and Microsoft sign-in

These need OAuth client IDs, linked in at build time. A build without them
hides the "Sign in with…" buttons and keeps the app-password path, so a
plain source build works fine with password accounts.

```sh
go build -ldflags "-X courrier/mail.GoogleClientID=… -X courrier/mail.GoogleClientSecret=… -X courrier/mail.MicrosoftClientID=…" ./app
MYGO_LDFLAGS="-X courrier/mail.GoogleClientID=… …" go tool mygo build   # same flags
```

The release workflow links them in from the repository secrets
`GOOGLE_CLIENT_ID`, `GOOGLE_CLIENT_SECRET` and `MICROSOFT_CLIENT_ID`.

To register the clients:

- Google: a *Desktop app* OAuth client with the `https://mail.google.com/`
  scope. Its "secret" isn't one (any user can read it from the app), but
  Google's token endpoint asks for it. The scope is restricted: until
  Google verifies the app, it works for up to 100 test users.
- Microsoft: an Entra app registration, *Mobile and desktop applications*
  platform with the redirect URI `http://localhost`, "Allow public client
  flows" on, and the delegated permissions `IMAP.AccessAsUser.All`,
  `SMTP.Send` and `offline_access` (Office 365 Exchange Online). Tenant `common`.

## How it works

- [docs/how-it-works.md](docs/how-it-works.md): the architecture, the
  packages, how sync, the offline action queue and the outbox fit together,
  the database, and where data is stored.
- [docs/design.md](docs/design.md): the design system: layout, typography,
  the color tokens of every theme, spacing, icons and interaction specs.

## License

[MIT](LICENSE). The bundled Figtree font is under the
[SIL Open Font License 1.1](app/fonts/Figtree-OFL.txt).
