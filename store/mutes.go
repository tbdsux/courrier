package store

// A muted conversation is kept as the Message-IDs thread_refs had for it
// when it was muted: a reply naming any of them joins that conversation,
// and so is muted too, whatever it merges into since.
const mutesSchema = `;
CREATE TABLE IF NOT EXISTS mutes (
  account_id  INTEGER NOT NULL REFERENCES accounts(id) ON DELETE CASCADE,
  ref         TEXT NOT NULL,
  PRIMARY KEY (account_id, ref)
)`

// conversationRefs selects the Message-IDs of the conversations in the
// JSON list ?1 (Message.Thread).
const conversationRefs = `SELECT account_id, ref FROM thread_refs WHERE ref LIKE '<%' AND thread_id IN (SELECT value FROM json_each(?1))`

// Mute mutes conversations, by Message.Thread: by that, unlike a message,
// they outlive a move.
func (s *Store) Mute(threads []int64) error {
	_, err := s.db.Execute(ctx, "INSERT OR IGNORE INTO mutes (account_id, ref) "+conversationRefs, jsonList(threads))
	return err
}

// Unmute unmutes conversations, by Message.Thread.
func (s *Store) Unmute(threads []int64) error {
	_, err := s.db.Execute(ctx, "DELETE FROM mutes WHERE (account_id, ref) IN ("+conversationRefs+")", jsonList(threads))
	return err
}

// Muted returns which of messages are in a muted conversation.
func (s *Store) Muted(ids []int64) (map[int64]bool, error) {
	rows, err := s.db.Query(ctx, `SELECT m.id FROM messages m WHERE m.id IN (SELECT value FROM json_each(?1)) AND EXISTS (
  SELECT 1 FROM thread_refs t JOIN mutes u ON u.account_id = t.account_id AND u.ref = t.ref WHERE t.thread_id = m.thread_id)`, jsonList(ids))
	if err != nil {
		return nil, err
	}

	out := map[int64]bool{}
	for _, r := range rows.Values {
		out[r[0].(int64)] = true
	}

	return out, nil
}

// SortMuted reads and archives the mail of ms, new from a sync, that is in
// the Inbox in a muted conversation, and returns the rest and how many it
// moved. Only new mail: the rules, run on a folder, leave muted mail.
func (s *Store) SortMuted(ms []Message) (rest []Message, n int, err error) {
	var ids []int64
	for _, m := range ms {
		ids = append(ids, m.ID)
	}

	muted, err := s.Muted(ids)
	if err != nil {
		return nil, 0, err
	}

	var out []int64
	for _, m := range ms {
		if muted[m.ID] && m.Special == "inbox" {
			out = append(out, m.ID)
		} else {
			rest = append(rest, m)
		}
	}

	if len(out) == 0 {
		return rest, 0, nil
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
