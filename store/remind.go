package store

import (
	"slices"
	"time"

	"courrier/mail"

	"github.com/egoist/mygo/plugins/sqlite"
)

// A reminder brings back a message I sent at due_at, unless someone else
// has answered it by then. Like a snooze it is found by its Message-ID, as
// its UID changes as it moves; its subject says what it was once the
// message has left the cache. answers lists the Message-IDs of the replies
// as they arrive, so a reply still counts after it is archived or deleted,
// and one that turns out to be mine (its copy in Sent came later) doesn't.
const remindSchema = `;
CREATE TABLE IF NOT EXISTS reminders (
  account_id  INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  message_id  TEXT NOT NULL,
  subject     TEXT NOT NULL DEFAULT '',
  due_at      INTEGER NOT NULL,
  answers     TEXT NOT NULL DEFAULT '[]',
  PRIMARY KEY (account_id, message_id)
)`

// Reminder is a sent message to bring back at Due if no one has replied.
type Reminder struct {
	AccountID int64
	MessageID string
	Subject   string
	Due       time.Time
}

// Remind sets m's reminder to due, in place of any it has; a reply it
// has had still counts.
func (s *Store) Remind(m Message, due time.Time) error {
	_, err := s.db.Execute(ctx, `INSERT INTO reminders (account_id, message_id, subject, due_at) VALUES (?, ?, ?, ?)
ON CONFLICT (account_id, message_id) DO UPDATE SET subject = excluded.subject, due_at = excluded.due_at`, m.AccountID, m.MessageID, m.Subject, due.Unix())
	return err
}

// CancelReminder drops the reminder of an account's message.
func (s *Store) CancelReminder(account int64, messageID string) error {
	_, err := s.db.Execute(ctx, "DELETE FROM reminders WHERE account_id = ? AND message_id = ?", account, messageID)
	return err
}

// Reminders returns the reminders pending, soonest first.
func (s *Store) Reminders() ([]Reminder, error) {
	rows, err := s.db.Query(ctx, "SELECT account_id, message_id, subject, due_at FROM reminders ORDER BY due_at")
	if err != nil {
		return nil, err
	}

	out := make([]Reminder, len(rows.Values))
	for i, r := range rows.Values {
		out[i] = Reminder{AccountID: r[0].(int64), MessageID: r[1].(string), Subject: r[2].(string), Due: time.Unix(r[3].(int64), 0)}
	}

	return out, nil
}

// FollowUp ends a due reminder. When someone other than me has answered
// the message, that is all; else it is returned with nudge true, flagged
// if the cache still has it, or with only what the reminder knows if not.
func (s *Store) FollowUp(r Reminder) (m Message, nudge bool, err error) {
	rows, err := s.db.Query(ctx, "SELECT EXISTS (SELECT 1 FROM json_each(answers) j WHERE NOT "+mineCopy("j.value")+`)
FROM reminders WHERE account_id = ? AND message_id = ?`, r.AccountID, r.MessageID)
	if err != nil {
		return m, false, err
	}

	replied := len(rows.Values) > 0 && rows.Values[0][0].(int64) != 0
	if !replied {
		if replied, err = s.replied(r.MessageID); err != nil {
			return m, false, err
		}
	}

	if replied {
		return m, false, s.CancelReminder(r.AccountID, r.MessageID)
	}

	rows, err = s.db.Query(ctx, "SELECT "+messageCols+` FROM messages m JOIN folders f ON f.id = m.folder_id
WHERE f.account_id = ? AND m.message_id = ? ORDER BY f.special = 'sent' DESC, m.id`, r.AccountID, r.MessageID)
	if err != nil {
		return m, false, err
	}

	m = Message{AccountID: r.AccountID, Header: mail.Header{MessageID: r.MessageID, Subject: r.Subject}}
	if len(rows.Values) > 0 {
		var ids []int64
		for _, row := range rows.Values {
			ids = append(ids, row[0].(int64))
		}

		if err := s.SetFlag(ids, "flagged", true); err != nil {
			return m, false, err
		}

		m = scanMessage(rows.Values[0])
		m.Flagged = true
	}

	return m, true, s.CancelReminder(r.AccountID, r.MessageID)
}

// replied tells whether anyone but me has answered the message of
// Message-ID id: whether mail of any account, in its conversation there,
// names it in its references and comes from an address that isn't one of
// my accounts' or identities'. Mail that only shares its subject doesn't
// count, nor does mail a machine sent: an out-of-office reply, a bounce,
// nor mail of mine (in Sent or Drafts, or a copy of it) from an alias.
// It finds the replies cached before the reminder was set; answerStmts
// records those that arrive after.
// shortcut: only mail courrier caches counts, so a reply in a folder never
// opened (filed there by a server rule) or deleted before it synced is
// missed; ask the server (SEARCH HEADER In-Reply-To) if that matters.
func (s *Store) replied(id string) (bool, error) {
	rows, err := s.db.Query(ctx, `SELECT m.from_addr FROM messages m JOIN folders f ON f.id = m.folder_id
WHERE m.thread_id IN (SELECT thread_id FROM thread_refs WHERE account_id IN (SELECT id FROM accounts) AND ref = '<' || ?1 || '>')
  AND m.from_addr != '' AND NOT m.auto AND EXISTS (SELECT 1 FROM json_each(m.refs) WHERE value = ?1)
  AND lower(m.from_addr) NOT IN (SELECT lower(email) FROM accounts UNION SELECT lower(email) FROM identities)
  AND f.special NOT IN ('sent', 'drafts') AND NOT `+mineCopy("m.message_id"), id)
	if err != nil {
		return false, err
	}

	return slices.ContainsFunc(rows.Values, func(r []any) bool { return !mail.IsNoReply(r[0].(string)) }), nil
}

// answerStmts adds h to the answers of the reminders of the messages it
// replies to, as replied would count it: not from me, nor from a machine.
// fargs name the folder h arrives in, as folderID's do.
func answerStmts(fargs []any, h mail.Header) []sqlite.Statement {
	if len(h.Refs) == 0 || h.Auto || h.FromAddr == "" || mail.IsNoReply(h.FromAddr) {
		return nil
	}

	return []sqlite.Statement{{SQL: `UPDATE reminders SET answers = json_insert(answers, '$[#]', ?5) WHERE message_id IN (SELECT value FROM json_each(?1))
  AND NOT EXISTS (SELECT 1 FROM json_each(answers) WHERE value = ?5)
  AND lower(?2) NOT IN (SELECT lower(email) FROM accounts UNION SELECT lower(email) FROM identities)
  AND (SELECT special FROM folders WHERE account_id = ?3 AND path = ?4) NOT IN ('sent', 'drafts') AND NOT ` + mineCopy("?5"),
		Args: append(append([]any{jsonList(h.Refs), h.FromAddr}, fargs...), h.MessageID)}}
}

// mineCopy is the condition that the message of Message-ID id, an SQL
// expression, has a copy in a folder of mine (Sent, Drafts).
func mineCopy(id string) string {
	return `EXISTS (SELECT 1 FROM messages c JOIN folders cf ON cf.id = c.folder_id
  WHERE ` + id + ` != '' AND c.message_id = ` + id + ` AND cf.special IN ('sent', 'drafts'))`
}
