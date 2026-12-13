package store

import "errors"

// A muted conversation is kept as the Message-IDs thread_refs had for it
// when it was muted: a reply naming any of them joins that conversation,
// and so is muted too, whatever it merges into since. Message-IDs are the
// same in every account, so a conversation that reaches two is muted in
// both. Each is kept with the account whose mail had it then, as are the
// replies muted since, so that they stay once back in its Inbox; a copy
// that reaches another account later is new there. (account_id 0 is any
// account, as mutes were kept at first.)
const mutedSchema = `;
CREATE TABLE IF NOT EXISTS muted (
  ref         TEXT NOT NULL,
  account_id  INTEGER NOT NULL DEFAULT 0,
  PRIMARY KEY (ref, account_id)
)`

// ErrNoMessageID is Mute's for a conversation without a Message-ID: no
// reply could name it.
var ErrNoMessageID = errors.New("no Message-ID to mute by")

// Mute mutes conversations, by Message.Thread, and returns their
// Message-IDs, for Unmute: unlike a Thread, those outlive a merge. It
// mutes none when one has no Message-ID.
func (s *Store) Mute(threads []int64) ([]string, error) {
	rows, err := s.db.Query(ctx, "SELECT thread_id, ref FROM thread_refs WHERE ref LIKE '<%' AND thread_id IN (SELECT value FROM json_each(?1))", jsonList(threads))
	if err != nil {
		return nil, err
	}

	has := map[int64]bool{}
	var refs []string
	for _, r := range rows.Values {
		has[r[0].(int64)] = true
		refs = append(refs, r[1].(string))
	}

	for _, t := range threads {
		if !has[t] {
			return nil, ErrNoMessageID
		}
	}

	_, err = s.db.Execute(ctx, "INSERT OR IGNORE INTO muted (ref, account_id) SELECT ref, account_id FROM thread_refs WHERE ref LIKE '<%' AND thread_id IN (SELECT value FROM json_each(?1))", jsonList(threads))
	return refs, err
}

// Unmute unmutes conversations: those of threads (Message.Thread), and
// those that hold any of refs, Message-IDs from Mute, whatever they
// merged into since.
func (s *Store) Unmute(threads []int64, refs []string) error {
	_, err := s.db.Execute(ctx, `DELETE FROM muted WHERE ref IN (SELECT value FROM json_each(?2)) OR ref IN (SELECT ref FROM thread_refs
WHERE thread_id IN (SELECT value FROM json_each(?1)) OR thread_id IN (SELECT thread_id FROM thread_refs WHERE ref IN (SELECT value FROM json_each(?2))))`,
		jsonList(threads), jsonList(refs))
	return err
}

// InboxOf returns the messages of conversations, by Message.Thread, in an
// Inbox.
func (s *Store) InboxOf(threads []int64) ([]Message, error) {
	rows, err := s.db.Query(ctx, "SELECT "+messageCols+` FROM messages m JOIN folders f ON f.id = m.folder_id
WHERE f.special = 'inbox' AND m.thread_id IN (SELECT value FROM json_each(?1)) ORDER BY m.date, m.id`, jsonList(threads))
	if err != nil {
		return nil, err
	}

	out := make([]Message, len(rows.Values))
	for i, r := range rows.Values {
		out[i] = scanMessage(r)
	}

	return out, nil
}

// Muted returns which of messages are in a muted conversation.
func (s *Store) Muted(ids []int64) (map[int64]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT m.id FROM messages m WHERE m.id IN (SELECT value FROM json_each(?1)) AND EXISTS (
  SELECT 1 FROM thread_refs t JOIN muted u ON u.ref = t.ref WHERE t.thread_id = m.thread_id)`, jsonList(ids))
	if err != nil {
		return nil, err
	}

	out := map[int64]bool{}
	for _, r := range rows.Values {
		out[r[0].(int64)] = true
	}

	return out, nil
}

// SortMuted reads and archives the replies of muted conversations among
// ms, mail new from a sync, in the Inbox, and returns the rest and how
// many it moved. A reply names a muted message, and isn't one: mail that
// joins the conversation by its subject alone isn't one, nor mail that
// comes back to the Inbox (moved there, not junk, a snooze ending). Only
// new mail: the rules, run on a folder, leave muted mail.
func (s *Store) SortMuted(ms []Message) (rest []Message, n int, err error) {
	var ids []int64
	for _, m := range ms {
		if m.Special == "inbox" {
			ids = append(ids, m.ID)
		}
	}

	rows, err := s.db.Query(ctx, `SELECT m.id FROM messages m JOIN folders f ON f.id = m.folder_id WHERE m.id IN (SELECT value FROM json_each(?1))
AND EXISTS (SELECT 1 FROM muted WHERE ref IN (SELECT '<' || value || '>' FROM json_each(m.refs)))
AND NOT EXISTS (SELECT 1 FROM muted WHERE ref = '<' || m.message_id || '>' AND account_id IN (0, f.account_id))`, jsonList(ids))
	if err != nil {
		return nil, 0, err
	}

	replies := map[int64]bool{}
	for _, r := range rows.Values {
		replies[r[0].(int64)] = true
	}

	var out []int64
	for _, m := range ms {
		if replies[m.ID] {
			out = append(out, m.ID)
		} else {
			rest = append(rest, m)
		}
	}

	if len(out) == 0 {
		return rest, 0, nil
	}

	// Kept before the move takes them from the cache.
	if _, err := s.db.Execute(ctx, `INSERT OR IGNORE INTO muted (ref, account_id)
SELECT '<' || m.message_id || '>', f.account_id FROM messages m JOIN folders f ON f.id = m.folder_id WHERE m.id IN (SELECT value FROM json_each(?1)) AND m.message_id != ''`, jsonList(out)); err != nil {
		return nil, 0, err
	}

	// The flag first: it is queued in the folder the messages leave.
	if err := s.SetFlag(out, "seen", true); err != nil {
		return nil, 0, err
	}

	if _, err := s.Move(out, 0, "archive"); err != nil {
		return nil, 0, err
	}

	return rest, len(out), nil
}
