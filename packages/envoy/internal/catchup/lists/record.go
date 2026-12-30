package lists

import (
	"bytes"
	"context"
	"slices"
	"strconv"
	"strings"

	"github.com/sjawhar/envoy/internal/catchup/forms"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

// Note changes the record in one conditional write.
func (k *Keeper) Note(ctx context.Context, store *stores.Store, at State, edit func(*stores.Session) error) (State, error) {
	return k.note(ctx, store, at, nil, edit)
}

// NoteGap is Note with a gap in the same write. It joins a loss with an open one of the same mailbox, and draws the
// gap's id.
func (k *Keeper) NoteGap(ctx context.Context, store *stores.Store, at State, gap mailrules.Gap, edit func(*stores.Session) error) (State, error) {
	return k.note(ctx, store, at, &gap, edit)
}

func (k *Keeper) note(ctx context.Context, store *stores.Store, at State, gap *mailrules.Gap, edit func(*stores.Session) error) (State, error) {
	c := &call{store: store, ask: at.ask, now: k.settings.Clock.Now().UnixMilli(), gap: at.Gap}
	r := &reading{State: at}
	if err := k.tell(ctx, c, r, gap, edit); err != nil {
		return State{}, err
	}
	r.Gap = c.gap
	return r.State, nil
}

// lost is a gap of the session's own mailbox. Its id is drawn when it is noted.
func (r *reading) lost(since int64, openStart bool) *mailrules.Gap {
	return &mailrules.Gap{Kind: "lost", Session: r.Session, MailboxID: r.Mailboxes.Name, Since: since, OpenStart: openStart}
}

// openLoss reports whether the record holds an open gap for lost mail of the session's own mailbox.
func (r *reading) openLoss() (bool, error) {
	gaps, err := stores.DecodeGaps(r.Record.Gaps)
	return slices.ContainsFunc(gaps, func(gap stores.StoredGap) bool {
		return gap.Kind == "lost" && gap.Session == r.Session && gap.MailboxID == r.Mailboxes.Name
	}), err
}

// tell writes what edit changes and the gap into the record, in one write. A session without a record gets one with
// all four identities, so the first list never stands without them. Where nothing changes, nothing is written.
func (k *Keeper) tell(ctx context.Context, c *call, r *reading, gap *mailrules.Gap, edit func(*stores.Session) error) error {
	record := r.Record
	if !stands(r.RecordAt) {
		record = stores.Session{MailboxID: r.Mailboxes.Name, LogID: r.Log.Name, RecordsID: r.RecordAt.StoreID, FanoutID: r.FanoutID}
	}
	if edit != nil {
		if err := edit(&record); err != nil {
			return k.failed(r.Session, "the session's record was not changed", err)
		}
	}
	noted := c.gap
	if gap != nil {
		numbers, err := forms.Numbers(r.Session, record)
		if err != nil {
			return k.failed(r.Session, "the session's record is not readable", err)
		}
		next, joined := *gap, newID()
		next.ID = newID()
		add := mailrules.AddGap
		if next.Kind == "lost" {
			add = mailrules.AddListBaseGap
		}
		added := add(numbers.Gaps, next, joined)
		if !added.Write {
			return &TryAgain{Why: "the session's record has no room for a gap", GapsFull: added.GapsFull}
		}
		numbers.Gaps = added.Gaps
		if err := forms.PutNumbers(&record, numbers); err != nil {
			return k.failed(r.Session, "the session's record was not changed", err)
		}
		noted = named(added.Gaps, next.ID, joined)
	}
	if err := k.record(ctx, c, r, record); err != nil {
		return err
	}
	c.gap = noted
	return nil
}

// named is the gap just noted: under its own id, or under that of the gap into which it was joined.
func named(gaps []mailrules.Gap, id, joined string) *mailrules.Gap {
	for _, name := range []string{id, joined} {
		if at := slices.IndexFunc(gaps, func(gap mailrules.Gap) bool { return gap.ID == name }); at >= 0 {
			return &gaps[at]
		}
	}
	return nil
}

func (k *Keeper) record(ctx context.Context, c *call, r *reading, next stores.Session) error {
	body, err := stores.EncodeSession(next)
	if err != nil {
		return k.failed(r.Session, "the session's record was not written", err)
	}
	if stands(r.RecordAt) && bytes.Equal(body, r.RecordAt.Value.Data) {
		return nil
	}
	at, err := k.put(ctx, c, r.Session, r.RecordAt, body)
	if err != nil {
		return err
	}
	r.RecordAt, r.Record = at, next
	return nil
}

// put writes body over the version in at, and returns the version that stands then.
func (k *Keeper) put(ctx context.Context, c *call, session string, at stores.Record, body []byte) (stores.Record, error) {
	got, err := c.store.WriteRecord(ctx, writeTimeout(ctx), at, body, false)
	switch {
	case err != nil:
		return at, k.failed(session, "the session's "+at.Key+" was not written", err)
	case got.Operation == stores.Stored:
		at.Value.Seq, at.Value.Data, at.Value.Marker = got.Revision, body, false
		return at, nil
	case got.Current.Value.Seq != at.Value.Seq:
		return at, ErrChanged
	}
	return at, k.failed(session, "the session's "+at.Key+" was not written", got.WriteError)
}

// identities brings the record under the stores as they are now. A number means nothing in another store, so the gap,
// what the loss has cut and the new names go into one write. It reports whether it has written.
func (k *Keeper) identities(ctx context.Context, c *call, r *reading) (bool, error) {
	old := r.Record
	mailboxes, records := old.MailboxID != r.Mailboxes.Name, old.RecordsID != r.RecordAt.StoreID
	log, fanout := old.LogID != r.Log.Name, old.FanoutID != r.FanoutID
	if !stands(r.RecordAt) || !mailboxes && !records && !log && !fanout {
		return false, nil
	}
	parts := lostParts(old.MailboxID, r.Mailboxes)
	var finds []mailrules.Gap
	if mailboxes {
		known := !slices.ContainsFunc(parts, func(part mailrules.MailboxRecoveryPart) bool { return part.Before != part.PreviousPart })
		finds = append(finds, *r.lost(c.start(known, r.Mailboxes)))
	}
	if log {
		previous, _, named := r.Log.Previous()
		finds = append(finds, *r.lost(c.start(named && previous == old.LogID, r.Log)))
	}
	if records || fanout {
		finds = append(finds, *r.lost(mailrules.LostGapStart(c.now, nil)))
	}
	numbers, err := forms.Numbers(r.Session, old)
	if err != nil {
		return false, k.failed(r.Session, "the session's record is not readable", err)
	}
	gap, joined := mailrules.CombineGapDiscoveries(finds, newID()), newID()
	var full bool
	if mailboxes || records {
		d := mailrules.RecoverMailbox(numbers, mailrules.MailboxRecoveryFacts{
			MailboxID: r.Mailboxes.Name, Parts: parts, RecordsRestored: records, Gap: gap, JoinedID: joined, Newest: r.Mailboxes.Info.State.LastSeq,
		})
		numbers, full = d.Record, d.GapsFull
	} else {
		d := mailrules.AddGap(numbers.Gaps, gap, joined)
		numbers.Gaps, full = d.Gaps, d.GapsFull
	}
	if full {
		return false, &TryAgain{Why: "the session's record has no room for a gap", GapsFull: true}
	}
	next := old
	next.LogID, next.RecordsID, next.FanoutID = r.Log.Name, r.RecordAt.StoreID, r.FanoutID
	if err := forms.PutNumbers(&next, numbers); err != nil {
		return false, k.failed(r.Session, "the session's record was not changed", err)
	}
	if err := k.record(ctx, c, r, next); err != nil {
		return false, err
	}
	c.gap = named(numbers.Gaps, gap.ID, joined)
	return true, nil
}

// start is when a loss of a store began. Only the loss right after the identity that the record names has a sure one.
func (c *call) start(known bool, now stores.Identity) (since int64, openStart bool) {
	if known {
		return int64(now.Loss.At), false
	}
	return mailrules.LostGapStart(c.now, nil)
}

// lostParts names each part of the mailboxes' identity that is not the record's any more, with what was right before
// it. A bound that is not readable names no part before, and then no number of the record stays.
func lostParts(old string, now stores.Identity) []mailrules.MailboxRecoveryPart {
	store, value := old, ""
	if at := strings.LastIndexByte(old, '.'); at >= 0 {
		store, value = old[:at], old[at+1:]
	}
	var parts []mailrules.MailboxRecoveryPart
	if store != now.Info.ID {
		part := mailrules.MailboxRecoveryPart{PreviousPart: store}
		if through, err := strconv.ParseUint(now.Info.Config.Metadata["envoy_recovery.through"], 10, 64); err == nil {
			part.Before, part.Through = now.Info.Config.Metadata["envoy_recovery.before"], through
		}
		parts = append(parts, part)
	}
	if value != now.Loss.Value {
		parts = append(parts, mailrules.MailboxRecoveryPart{PreviousPart: value, Before: now.Loss.Before, Through: now.Loss.Through})
	}
	return parts
}

// behind names the sessions that session has replaced. While its list is missing in the log, fan-out can put mail for
// them into their old mailboxes, also into one that had been finished.
func behind(ctx context.Context, store *stores.Store, session string) ([]string, error) {
	_, replaced, err := store.ReadReplaced(ctx, session)
	if err != nil {
		return nil, err
	}
	names := make([]string, len(replaced.Sessions))
	for i, name := range replaced.Sessions {
		names[i] = name.Session
	}
	return names, nil
}

// reopen adds each of names that unfinished does not hold yet.
func reopen(record *stores.Session, names []string) {
	unfinished := slices.Clone(record.Unfinished)
	for _, name := range names {
		if !slices.Contains(unfinished, name) {
			unfinished = append(unfinished, name)
		}
	}
	record.Unfinished = unfinished
}
