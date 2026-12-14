# How courrier works

courrier is one Go program in three layers:

```
app/ (UI)           app.go, mailview.go, compose.go, settings.go, ...
        │  reads and writes
        ▼
store/              SQLite: accounts, sealed passwords, the mail cache,
        ▲           drafts, outbox, queued actions, rules, snoozes
        │  writes what it fetches (mail.Cache)
mail/               IMAP, POP3, SMTP, OAuth2, MIME parsing, one Syncer per account
```

The UI never talks to a server. It reads the cache, and every change it
makes goes into the cache first; the syncers carry it to the server.

## Packages

| Package | What it does |
|---|---|
| `app/` (package `main`) | The window and its views, built with MyGo's native UI (`ui.View`). `main.go` wires up the app: single-instance lock, `mailto:` links, notification clicks, dialogs, the updater. `mailview.go` is the three panes and the message list, `folders.go` the folder tree, `reader.go` the message shown, `sync.go` starts each account's syncer, `compose.go` the compose window, `settings.go` / `servers.go` / `form.go` the account and settings screens, `rules.go` / `later.go` rules, snooze and send later, `notify.go` / `tray.go` notifications, badge and menu bar. |
| `mail/` | Protocols. `imap.go` (go-imap v2, IDLE, CONDSTORE/QRESYNC), `pop3.go`, `smtp.go`, `oauth.go` (PKCE + loopback redirect, XOAUTH2), `parse.go` (go-message), `compose.go` (building MIME), `markdown.go`, `mbox.go` (export), `search.go` (server search query parsing), `check.go` (the "Test connection" check), and `sync.go`, the `Syncer`. |
| `store/` | All persistent state, in one SQLite database (MyGo's sqlite plugin). |

## Sync

Each account has one `mail.Syncer`, running in its own goroutine:

- **IMAP**: IDLE on the Inbox for push; the Inbox is polled every 5 minutes
  anyway, which also finds a connection dead without a word (one that
  doesn't answer the end of IDLE in 30 seconds is redialed), other
  folders every 15. With CONDSTORE/QRESYNC only changed
  flags and vanished UIDs are fetched; without them it compares UIDs.
  A first sync fetches headers newest first, in pages, then fills in older
  mail between syncs (not a folder of all mail, like Gmail's All Mail).
- What the user waits for (opening a message, its header or source, a
  page of older mail) goes over a second IMAP connection, opened on demand,
  so it doesn't wait behind a sync. Opening fetches only the text and
  inline images; attachments are fetched when saved or opened. Between requests,
  that connection fetches the bodies of the newest unread Inbox mail ahead.
- **POP3**: polled every 5 minutes; mail is kept locally, optionally left on
  the server. POP3 mail lives only in the cache, so the cache sweep never drops it.
- Errors back off from 5 seconds to 5 minutes. When the network comes back,
  queued work is retried.
- After any change the syncer calls `OnChange`; the UI then reloads from the
  cache on the UI thread (`Window.Update`).

Changing one account restarts only that account's syncer.

## Offline-safe actions

Mark read, flag, archive, delete and move are applied to the cache at once
and written to the `actions` table. The syncer replays them on the server
and removes them once done; a failed action keeps its attempt count and the
server's error. A sync never drops a change still waiting in `actions`.
Moves the server finished stay undoable for 10 minutes, using the UIDs the
server reported (UIDPLUS).

## Sending

The message is edited as attributed text with MyGo's `ui/richtext`. A draft
keeps it as JSON (`rich`), and builds its HTML part from it, and a plain-text
part with lists and quotes marked. A reply or forward loads the original's HTML
into the editor, which keeps its structure and inline formats, not its colors
or table layout. Compose saves the draft to the database as you type (it survives a crash),
and syncs it to the server's Drafts folder. Send moves it to the outbox;
the syncer sends it over SMTP when online, or at its `send_after` time for
send later, then stores a copy in Sent unless the server does that itself.
An answer to an invite (Accept, Maybe, Decline) is an iTIP reply (RFC 5546)
to its organizer, queued in the outbox the same way; the answer sent is kept
in `prefs`, by the event's UID and SEQUENCE, to show. Only the newest
request of an event in its conversation takes an answer, and none once a
cancel of it is there.

## Rules and snooze

Rules run in the app, on mail a sync reports as new, so only while courrier
runs. They match header fields and the snippet, and their effects are
ordinary queued actions. Before them, new replies in the Inbox to a muted
conversation are marked read, archived and not notified: mail that names
one of the Message-IDs the conversation had when muted (`muted`), in any
account, and isn't one of them, so mail that comes back to the Inbox
stays. Snooze moves a message to a "Snoozed" folder on the server and
keeps the wake time locally; when it's due, the message moves back to
where it was, unread.

Blocking a sender makes a rule for its account, "Block <address>", that
matches `from:<address>` (that address alone) and moves its mail to Junk,
without a notification. It runs first, so no other rule moves that mail
elsewhere. Unblocking deletes it.

A reminder ("Remind me if no reply") keeps a sent message's Message-ID,
subject and due time locally. Once it's due, and the account has synced
since then and isn't failing to, every account's cache is checked for a
message that names it in its References or In-Reply-To (sharing the
subject isn't enough), from an address that isn't one of yours, not in
your Sent or Drafts (as mail you sent from an alias is), and not sent by a
machine (an out-of-office reply, a bounce). If there is none, a
notification says so, unless the account's notifications are off, and the
message, if still cached, is flagged with the usual queued action. Only
the cache is checked: a reply in a folder courrier hasn't synced is
missed.

## Storage and secrets

- The database is `courrier.db` in the app's user-data folder
  (`mygo.PathUserData`, e.g. `~/Library/Application Support/…` on macOS).
- Passwords and OAuth refresh tokens are stored in the `secrets` table,
  sealed with AES-GCM. The key is the app's single item in the system
  credential store (`courrier:key`), so the system asks at most once per run.
- Message bodies older than the limit in Settings → Storage are swept daily;
  headers stay, and an opened message keeps its body for 30 days.

## Database

One SQLite file, `courrier.db`; each `store/*.go` file creates its own tables.

| Tables | What they hold |
|---|---|
| `servers`, `accounts`, `groups`, `identities` | server profiles, accounts, sidebar groups, send-as addresses |
| `secrets` | sealed passwords and refresh tokens, one row per account |
| `folders`, `messages`, `attachments` | the mail cache; `messages.meta` is JSON of what the reader notes (unsubscribe, invite, sender checks, signature) |
| `messages_fts` | full-text index (FTS5) for local search |
| `thread_refs` | Message-ID / References links that group conversations |
| `actions` | changes waiting for the server |
| `drafts`, `draft_files`, `outbox` | mail being written and waiting to send |
| `contacts` | addresses for suggestions in To / Cc |
| `rules`, `snoozes` | mail rules and snoozed messages' wake times |
| `muted` | Message-IDs of muted conversations |
| `reminders` | sent messages to bring back if no one replies |
| `pop3_seen` | UIDLs already downloaded, per POP3 account |
| `prefs` | settings and window layout |

## Showing mail

Plain-text mail is drawn natively. HTML mail is shown in the system web view
under a strict Content-Security-Policy: no scripts at all, and images only
from the message itself (`cid:`/`data:`) unless you choose to load remote
images.

Opening a message also reads its header for List-Unsubscribe and the
topmost Authentication-Results, its calendar part for an invite, the
links of its HTML whose text shows another site than they go to, and its
tracking images: remote images (an img, its srcset and picture, an SVG
image, an image input or a video poster) a pixel at most, or from a known
open tracker (`IsTracker` in `mail/trust.go`). The page leaves those
out even when remote images load, so loading them doesn't report the open.
Signed and encrypted mail is fetched whole: an S/MIME signature covers the
raw parts, and is checked against the system's authorities and the sender's
address. What they find shows as notes above the message (`app/notes.go`):
the sender checks in native UI, outside the web view, where a message's HTML
can't hide or imitate them. A mailing list's unsubscribe shows as a banner
above the conversation. If
Settings allows it, mail without the header gets a banner too, from a link
guessed out of its HTML, which only ever opens in the browser.

## Languages

Every string the UI shows comes from the catalogs in `app/locales/`, MyGo's
i18n: a JSON file of ICU messages per language, `en.json` the source. MyGo
writes `catalog_gen.go` from them (`go tool mygo generate`, also run by
`mygo dev` and `mygo build`), a typed function per key, which says the
message in the language the app shows: `locales.SettingsUpdateTo(v)`.
Plurals (`{count, plural, one {…} other {…}}`) follow CLDR's rules for each
language, and dates are written with `localDate` and a CLDR skeleton
(`"MMMd"`), in the language's order.

The language is the system's first one courrier has, else English, or the
one picked in Settings → General (`mygo.App.SetLocale`, which MyGo keeps,
on macOS where the system's own texts read it too). Views follow a change
on their next frame; the menus and the tray are made again
(`OnLocaleChanged`). Values kept in settings ("Dark", "One line") stay
English and are named for the UI (`selectLabeled`).

To add a language:

1. Copy `app/locales/en.json` to `app/locales/<tag>.json`, named by its
   BCP 47 tag (`de`, `pt-BR`, `zh-Hant`), set `@@locale` to the tag and
   translate every message. Keep the `{placeholders}`, and give the plural
   cases the language has (`one`, `few`, `many`, `other`…).
2. If MyGo has no translation of its own strings for the language (it has
   `ja`, `zh-Hans` and `zh-Hant`), add its menus as `mygo.menu…` keys, as
   `fr.json` does.
3. Run `go tool mygo generate` and commit `catalog_gen.go` with the
   catalog, then `go tool mygo i18n check` and
   `CGO_ENABLED=0 go test ./app/...`, which fails on a key missing from
   either side. `go tool mygo dev -lang <tag>` runs the app in it.

To add a string, add its key to `en.json` and every other catalog, and
call its function; never build a sentence from pieces, which a language
may need in another order.

## Building and releasing

`go tool mygo build` compiles, bundles and packages the app as `mygo.json`
says (name, bundle identifier, version, the `mailto` URL scheme). The
GitHub Actions workflow in `.github/workflows/release.yml` builds every
platform for each `v*` tag and uploads to a release, published at once,
which installed copies update from.

For the look and feel (layout, themes, typography) see [design.md](design.md).
