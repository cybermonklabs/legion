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
	"github.com/sjawhar/envoy/listenerwire/native"
)

// Note changes the record in one conditional write. A session without a record gets one with all four identities, so
// that no list stands without them. Where edit changes nothing, nothing is written.
func (k *Keeper) Note(ctx context.Context, store *stores.Store, at State, edit func(*stores.Session) error) (State, error) {
	return k.note(ctx, store, at, nil, edit, false)
}

// NoteAnew is Note that always writes, also where edit changes nothing. A later change that rests on an older version of
// the record is refused then, and the record's 72 hours begin again.
func (k *Keeper) NoteAnew(ctx context.Context, store *stores.Store, at State, edit func(*stores.Session) error) (State, error) {
	return k.note(ctx, store, at, nil, edit, true)
}

// NoteGap is Note with a gap in the same write. It draws the gap's id. It joins a loss with an open one of the same
// mailbox, and a loss goes in also where the record is full. Any other gap needs room there, but for that of NoteWentBack.
func (k *Keeper) NoteGap(ctx context.Context, store *stores.Store, at State, gap mailrules.Gap, edit func(*stores.Session) error) (State, error) {
	return k.note(ctx, store, at, &gap, edit, false)
}

// NoteWentBack notes in at's record that back, whose mail the session has read, is on the old path again since the time
// since. The gap has room also in a full record. The same write takes back out of the unfinished ones, so that the record
// has one of the two for each replaced session and not both. Where a gap of back is still open and back is not among the
// unfinished ones, this is a repeat, and nothing is written. Where back has come and gone once more since that gap, the
// two are joined.
func (k *Keeper) NoteWentBack(ctx context.Context, store *stores.Store, at State, back string, since int64) (State, error) {
	numbers, err := forms.Numbers(at.Session, at.Record)
	if err != nil {
		return State{}, k.failed(at.Session, "the session's record is not readable", err)
	}
	if mailrules.WentBackNoted(numbers.Gaps, at.Record.Unfinished, back) {
		return at, nil
	}
	gap := mailrules.Gap{Kind: native.SessionMailGapKindWentBack, Session: back, MailboxID: at.Mailboxes.Name, Since: since}
	return k.NoteGap(ctx, store, at, gap, func(record *stores.Session) error {
		forms.DropUnfinished(record, []string{back})
		return nil
	})
}

// EndGaps takes the gaps that saved names out of the session's record, by their ids alone, and gives back the record as
// it stands then. It needs no list and no identity, so it makes room in a full record whatever else is wrong with the
// session. Where the record holds none of them, it writes nothing.
func (k *Keeper) EndGaps(ctx context.Context, store *stores.Store, session string, saved []mailrules.GapReceipt) (stores.Session, error) {
	at, record, err := store.ReadSession(ctx, session)
	if err != nil {
		return stores.Session{}, k.failed(session, "the session's record was not read", err)
	}
	numbers, err := forms.Numbers(session, record)
	if err != nil {
		return stores.Session{}, k.failed(session, "the session's record is not readable", err)
	}
	left := mailrules.ConfirmGaps(numbers.Gaps, saved)
	if len(left) == len(numbers.Gaps) {
		return record, nil
	}
	numbers.Gaps = left
	if err := forms.PutNumbers(&record, numbers); err != nil {
		return stores.Session{}, k.failed(session, "the session's record was not changed", err)
	}
	r := &reading{State: State{Session: session, RecordAt: at}}
	return record, k.record(ctx, &call{store: store}, r, record, false)
}

func (k *Keeper) note(ctx context.Context, store *stores.Store, at State, gap *mailrules.Gap, edit func(*stores.Session) error, anew bool) (State, error) {
	c := &call{store: store, ask: at.ask, now: k.settings.Clock.Now().UnixMilli(), gap: at.Gap}
	r := &reading{State: at}
	if err := k.tell(ctx, c, r, gap, edit, anew); err != nil {
		return State{}, err
	}
	r.Gap, r.Wrote = c.gap, c.wrote
	return r.State, nil
}

func (r *reading) lost(since int64, openStart bool) *mailrules.Gap {
	return &mailrules.Gap{Kind: "lost", Session: r.Session, MailboxID: r.Mailboxes.Name, Since: since, OpenStart: openStart}
}

func (r *reading) openLoss() (bool, error) {
	gaps, err := stores.DecodeGaps(r.Record.Gaps)
	return slices.ContainsFunc(gaps, func(gap stores.StoredGap) bool {
		return gap.Kind == "lost" && gap.Session == r.Session && gap.MailboxID == r.Mailboxes.Name
	}), err
}

func (k *Keeper) lossSince(c *call, r *reading, before stores.Session) (*mailrules.Gap, error) {
	known, err := stores.DecodeGaps(before.Gaps)
	if err != nil {
		return nil, k.failed(r.Session, "the session's record is not readable", err)
	}
	now, err := forms.Numbers(r.Session, r.Record)
	if err != nil {
		return nil, k.failed(r.Session, "the session's record is not readable", err)
	}
	for _, gap := range slices.Backward(now.Gaps) {
		if gap.Kind == native.SessionMailGapKindLost && gap.Session == r.Session && gap.MailboxID == r.Mailboxes.Name &&
			!slices.ContainsFunc(known, func(old stores.StoredGap) bool { return old.ID == gap.ID }) {
			return &gap, nil
		}
	}
	return c.gap, nil
}

func (r *reading) begun() stores.Session {
	if !stands(r.RecordAt) {
		return stores.Session{MailboxID: r.Mailboxes.Name, LogID: r.Log.Name, RecordsID: r.RecordAt.StoreID, FanoutID: r.FanoutID}
	}
	record := r.Record
	if record.RecordsID != r.RecordAt.StoreID {
		record.Leaving = nil
	}
	return record
}

func (k *Keeper) tell(ctx context.Context, c *call, r *reading, gap *mailrules.Gap, edit func(*stores.Session) error, anew bool) error {
	record := r.begun()
	if edit != nil {
		if err := edit(&record); err != nil {
			return k.failed(r.Session, "the session's record was not changed", err)
		}
	}
	noted := c.gap
	if gap != nil {
		var err error
		if record, noted, err = k.withGap(r, record, *gap); err != nil {
			return err
		}
	}
	if err := k.record(ctx, c, r, record, anew); err != nil {
		return err
	}
	c.gap = noted
	return nil
}

func (k *Keeper) withGap(r *reading, record stores.Session, gap mailrules.Gap) (stores.Session, *mailrules.Gap, error) {
	numbers, err := forms.Numbers(r.Session, record)
	if err != nil {
		return record, nil, k.failed(r.Session, "the session's record is not readable", err)
	}
	next, joined := gap, newID()
	next.ID = newID()
	switch next.Kind {
	case native.SessionMailGapKindLost:
		numbers.Gaps = mailrules.AddListBaseGap(numbers.Gaps, next, joined)
	case native.SessionMailGapKindWentBack:
		numbers.Gaps = mailrules.AddWentBack(numbers.Gaps, next, joined)
	default:
		added := mailrules.AddGap(numbers.Gaps, next, joined)
		if !added.Write {
			return record, nil, &TryAgain{Why: "the session's record has no room for a gap", GapsFull: added.GapsFull}
		}
		numbers.Gaps = added.Gaps
	}
	numbers = mailrules.NoteOpenStart(numbers, next, r.Mailboxes.Info.State.LastSeq)
	if err := forms.PutNumbers(&record, numbers); err != nil {
		return record, nil, k.failed(r.Session, "the session's record was not changed", err)
	}
	record.NotedListLost, record.NotedListAgain = max(record.NotedListLost, r.notedListLost), max(record.NotedListAgain, r.notedListAgain)
	return record, named(numbers.Gaps, next.ID, joined), nil
}

func named(gaps []mailrules.Gap, id, joined string) *mailrules.Gap {
	for _, name := range []string{id, joined} {
		if at := slices.IndexFunc(gaps, func(gap mailrules.Gap) bool { return gap.ID == name }); at >= 0 {
			return &gaps[at]
		}
	}
	return nil
}

func (k *Keeper) record(ctx context.Context, c *call, r *reading, next stores.Session, anew bool) error {
	body, err := stores.EncodeSession(next)
	if err != nil {
		return k.failed(r.Session, "the session's record was not written", err)
	}
	if !anew && stands(r.RecordAt) && bytes.Equal(body, r.RecordAt.Value.Data) {
		return nil
	}
	if r.recordMayBeNewer {
		if err := k.copyStands(ctx, c.store, r.Session, r.CopyAt); err != nil {
			return err
		}
	}
	at, err := k.put(ctx, c, r.Session, r.RecordAt, body)
	if err != nil {
		return err
	}
	r.RecordAt, r.Record, r.recordMayBeNewer = at, next, !c.wrote
	return nil
}

func (k *Keeper) copyStands(ctx context.Context, store *stores.Store, session string, read stores.Record) error {
	now, _, err := store.ReadListCopyAgain(ctx, session)
	if err != nil {
		return k.failed(session, "the copy of the list was not read again", err)
	}
	if now.StoreID != read.StoreID || now.Value.Seq != read.Value.Seq {
		return ErrChanged
	}
	return nil
}

func (k *Keeper) put(ctx context.Context, c *call, session string, at stores.Record, body []byte) (stores.Record, error) {
	got, err := c.store.WriteRecord(ctx, stores.WriteTimeout(ctx), at, body, false)
	c.wrote = err == nil && got.Attempt == stores.Stored
	switch {
	case err != nil:
		return at, k.failed(session, "the session's "+at.Key+" was not written", err)
	case got.Operation == stores.Stored:
		at.Value.Seq, at.Value.Data, at.Value.Marker = got.Revision, body, false
		return at, nil
	case got.Current.Value.Seq != at.Value.Seq:
		return at, ErrChanged
	case stores.NumberRefused(got.WriteError) && c.refusals < refusalsAtMost:
		c.refusals++
		return k.put(ctx, c, session, at, body)
	}
	return at, k.failed(session, "the session's "+at.Key+" was not written", got.WriteError)
}

func (k *Keeper) identities(ctx context.Context, c *call, r *reading) (bool, error) {
	if !stands(r.RecordAt) || r.stated() {
		return false, nil
	}
	next, gap, err := k.present(c, r, r.begun())
	if err != nil {
		return false, err
	}
	if err := k.record(ctx, c, r, next, false); err != nil {
		return false, err
	}
	c.gap = gap
	return true, nil
}

func (r *reading) stated() bool {
	return [4]string{r.Record.MailboxID, r.Record.RecordsID, r.Record.LogID, r.Record.FanoutID} ==
		[4]string{r.Mailboxes.Name, r.RecordAt.StoreID, r.Log.Name, r.FanoutID}
}

func (k *Keeper) counting(c *call, r *reading, record stores.Session) (stores.Session, *mailrules.Gap, error) {
	if record.MailboxID == r.Mailboxes.Name {
		return record, c.gap, nil
	}
	return k.present(c, r, record)
}

func (k *Keeper) present(c *call, r *reading, old stores.Session) (stores.Session, *mailrules.Gap, error) {
	mailboxes, records := old.MailboxID != r.Mailboxes.Name, old.RecordsID != r.RecordAt.StoreID
	log, fanout := old.LogID != r.Log.Name, old.FanoutID != r.FanoutID
	parts := lostParts(old.MailboxID, r.Mailboxes)
	var finds []mailrules.Gap
	if mailboxes {
		known := !slices.ContainsFunc(parts, func(part mailrules.MailboxRecoveryPart) bool { return part.Before != part.PreviousPart })
		finds = append(finds, *r.lost(c.start(known, r.Mailboxes)))
	}
	if log {
		previous, through, named := r.Log.Previous()
		since, open := c.start(named && previous == old.LogID, r.Log)
		finds = append(finds, *r.lost(since, open || mailrules.LostNewest(r.Newest, previous, through)))
	}
	if records {
		finds = append(finds, *r.lost(c.recovered(old.RecordsID, r.RecordAt.Recovery)))
	}
	if fanout {
		finds = append(finds, *r.lost(c.recovered(old.FanoutID, r.FanoutRecovery)))
	}
	numbers, err := forms.Numbers(r.Session, old)
	if err != nil {
		return old, nil, k.failed(r.Session, "the session's record is not readable", err)
	}
	gap, joined := mailrules.CombineGapDiscoveries(finds, newID()), newID()
	if mailboxes || records {
		numbers = mailrules.RecoverMailbox(numbers, mailrules.MailboxRecoveryFacts{
			MailboxID: r.Mailboxes.Name, Parts: parts, RecordsRestored: records, Gap: gap, JoinedID: joined, Newest: r.Mailboxes.Info.State.LastSeq,
		}).Record
	} else {
		numbers.Gaps = mailrules.AddLoss(numbers.Gaps, gap, joined)
	}
	numbers = mailrules.NoteOpenStart(numbers, gap, r.Mailboxes.Info.State.LastSeq)
	next := old
	next.LogID, next.RecordsID, next.FanoutID = r.Log.Name, r.RecordAt.StoreID, r.FanoutID
	if log {
		next.NotedListLost, next.NotedListAgain = 0, 0
	}
	if err := forms.PutNumbers(&next, numbers); err != nil {
		return old, nil, k.failed(r.Session, "the session's record was not changed", err)
	}
	return next, named(numbers.Gaps, gap.ID, joined), nil
}

func (c *call) start(known bool, now stores.Identity) (since int64, openStart bool) {
	if known {
		return int64(now.Loss.At), false
	}
	return mailrules.LostGapStart(c.now, nil)
}

func (c *call) recovered(before string, now stores.Recovery) (since int64, openStart bool) {
	if before != "" && before == now.Before {
		return now.At.UnixMilli(), false
	}
	return mailrules.LostGapStart(c.now, nil)
}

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
