package forms

import (
	"encoding/json"
	"fmt"
	"slices"

	"github.com/sjawhar/envoy/internal/catchup/jsonobject"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/internal/catchup/stores"
)

type givenAgain struct {
	MailboxID string `json:"mailbox_id"`
	Next      uint64 `json:"next"`
	To        uint64 `json:"to"`
	Since     int64  `json:"since"`
	GivenAt   int64  `json:"given_at"`
}

type lastGivenAgain struct {
	Result struct {
		GivenAt int64 `json:"given_at"`
	} `json:"result"`
}

type mailboxSeq struct {
	MailboxID string `json:"mailbox_id"`
	Seq       uint64 `json:"seq"`
}

type formerHandled struct {
	LogID  string `json:"log_id"`
	LogSeq uint64 `json:"log_seq"`
}

type unseenCopy struct {
	Seq  uint64 `json:"seq"`
	By   string `json:"by,omitempty"`
	Told bool   `json:"told,omitempty"`
}

// Numbers is what record says of the mailbox of session. Each position names its log, also where the stored one leaves
// it to the record.
func Numbers(session string, record stores.Session) (mailrules.MailboxNumbers, error) {
	numbers := mailrules.MailboxNumbers{MailboxID: record.MailboxID, Place: position(record.Place, record.LogID), MoveLost: record.MoveLost}
	fail := func(name string, err error) (mailrules.MailboxNumbers, error) {
		return mailrules.MailboxNumbers{}, unread(name, err)
	}
	others, err := positionIn(record.OthersPlace, record.LogID)
	if err != nil {
		return fail("others_place", err)
	}
	if others != nil {
		numbers.OthersPlace = *others
	}
	if numbers.PassedUnseen, err = unseenIn(record.PassedUnseen); err != nil {
		return fail("passed_unseen", err)
	}
	if numbers.OthersPassedUnseen, err = unseenIn(record.OthersPassedUnseen); err != nil {
		return fail("others_passed_unseen", err)
	}
	if record.MaybeUpTo != nil {
		var stored mailboxSeq
		if _, err := jsonobject.DecodeInto(record.MaybeUpTo, &stored); err != nil {
			return fail("maybe_up_to", err)
		}
		numbers.MaybeUpTo = mailrules.MailboxSeq(stored)
	}
	if record.CoveredUpTo != nil {
		var stored mailboxSeq
		if _, err := jsonobject.DecodeInto(record.CoveredUpTo, &stored); err != nil {
			return fail("covered_up_to", err)
		}
		numbers.CoveredUpTo = mailrules.MailboxSeq(stored)
	}
	if record.FormerHandled != nil {
		var stored formerHandled
		if _, err := jsonobject.DecodeInto(record.FormerHandled, &stored); err != nil {
			return fail("former_handled", err)
		}
		numbers.FormerHandled = mailrules.LogPosition(stored)
	}
	if record.GivenAgain != nil {
		var stored givenAgain
		if _, err := jsonobject.DecodeInto(record.GivenAgain, &stored); err != nil {
			return fail("given_again", err)
		}
		numbers.GivenAgain = &mailrules.ReplayStretch{Session: session, MailboxID: stored.MailboxID, Next: stored.Next, To: stored.To, Since: stored.Since, GivenAt: stored.GivenAt}
	}
	if record.LastGivenAgain != nil {
		var stored lastGivenAgain
		if _, err := jsonobject.DecodeInto(record.LastGivenAgain, &stored); err != nil {
			return fail("last_given_again", err)
		}
		numbers.LastEndedGivenAt = stored.Result.GivenAt
	}
	gaps, err := stores.DecodeGaps(record.Gaps)
	if err != nil {
		return fail("gaps", err)
	}
	for _, gap := range gaps {
		numbers.Gaps = append(numbers.Gaps, mailrules.Gap{ID: gap.ID, Kind: gap.Kind, Session: gap.Session, MailboxID: gap.MailboxID, LastLost: gap.LastLost, Since: gap.Since, To: gap.To, OpenStart: gap.OpenStart, Reason: gap.Reason})
	}
	refused, err := stores.DecodeNumbered(record.Refused)
	if err != nil {
		return fail("refused", err)
	}
	for _, refusal := range refused {
		numbers.Refused = append(numbers.Refused, mailrules.RefusalReservation{Seq: refusal.Seq, Notice: refusal.Notice, Told: refusal.Told})
	}
	asked, err := stores.DecodeNumbered(record.MustAsk)
	if err != nil {
		return fail("must_ask", err)
	}
	for _, question := range asked {
		numbers.MustAsk = append(numbers.MustAsk, mailrules.CopyQuestion{Seq: question.Seq, Since: question.Since})
	}
	late, err := stores.DecodeNumbered(record.Late)
	if err != nil {
		return fail("late", err)
	}
	for _, given := range late {
		at := position(stores.CopyPosition{Seq: given.Seq, LogSeq: given.LogSeq, LogID: given.LogID}, record.LogID)
		numbers.Late = append(numbers.Late, mailrules.LateCopy{Position: at, GivenAt: given.GivenAt})
	}
	numbers.NotedLost, numbers.Withheld = rangesIn(record.NotedLost), rangesIn(record.Withheld)
	return numbers, nil
}

// PutNumbers writes numbers into record, and leaves record as it was on an error. A gap that stays, by its id, keeps
// its noted and its unknown fields, and so does a copy that stays, by its number, and an unseen copy.
//
// A number of the log that does not count under record.LogID gets a log_id of its own. So a new LogID goes into record
// first, or the older numbers would count under it. CoveredUpTo goes in only while Place lies below it.
func PutNumbers(record *stores.Session, numbers mailrules.MailboxNumbers) error {
	out := *record
	out.MailboxID, out.MoveLost = numbers.MailboxID, numbers.MoveLost
	out.Place = placed(record.Place, numbers.Place, record.LogID)
	var others *mailrules.Position
	if numbers.OthersPlace != (mailrules.Position{}) {
		others = &numbers.OthersPlace
	}
	var err error
	if out.OthersPlace, err = putPosition(record.OthersPlace, others, record.LogID); err != nil {
		return unwritten("others_place", err)
	}
	if out.PassedUnseen, err = putUnseen(record.PassedUnseen, numbers.PassedUnseen); err != nil {
		return unwritten("passed_unseen", err)
	}
	if out.OthersPassedUnseen, err = putUnseen(record.OthersPassedUnseen, numbers.OthersPassedUnseen); err != nil {
		return unwritten("others_passed_unseen", err)
	}
	out.MaybeUpTo = nil
	if numbers.MaybeUpTo != (mailrules.MailboxSeq{}) {
		if out.MaybeUpTo, err = putObject(record.MaybeUpTo, mailboxSeq(numbers.MaybeUpTo)); err != nil {
			return unwritten("maybe_up_to", err)
		}
	}
	out.CoveredUpTo = nil
	if covered := numbers.CoveredUpTo; covered.MailboxID == numbers.MailboxID && covered.Seq > numbers.Place.Seq {
		if out.CoveredUpTo, err = putObject(record.CoveredUpTo, mailboxSeq(covered)); err != nil {
			return unwritten("covered_up_to", err)
		}
	}
	out.FormerHandled = nil
	if numbers.FormerHandled != (mailrules.LogPosition{}) {
		if out.FormerHandled, err = putObject(record.FormerHandled, formerHandled(numbers.FormerHandled)); err != nil {
			return unwritten("former_handled", err)
		}
	}
	out.GivenAgain = nil
	if again := numbers.GivenAgain; again != nil {
		if out.GivenAgain, err = putObject(record.GivenAgain, givenAgain{MailboxID: again.MailboxID, Next: again.Next, To: again.To, Since: again.Since, GivenAt: again.GivenAt}); err != nil {
			return unwritten("given_again", err)
		}
	}
	if out.Gaps, err = putGaps(record.Gaps, numbers.Gaps); err != nil {
		return unwritten("gaps", err)
	}
	if out.Refused, err = putNumbered(record.Refused, numbers.Refused, func(stored *stores.Numbered, refusal mailrules.RefusalReservation) {
		stored.Seq, stored.Notice, stored.Told = refusal.Seq, refusal.Notice, refusal.Told
	}); err != nil {
		return unwritten("refused", err)
	}
	if out.MustAsk, err = putNumbered(record.MustAsk, numbers.MustAsk, func(stored *stores.Numbered, question mailrules.CopyQuestion) {
		stored.Seq, stored.Since = question.Seq, question.Since
	}); err != nil {
		return unwritten("must_ask", err)
	}
	if out.Late, err = putNumbered(record.Late, numbers.Late, func(stored *stores.Numbered, late mailrules.LateCopy) {
		at := placed(stores.CopyPosition{}, late.Position, record.LogID)
		stored.Seq, stored.LogSeq, stored.LogID, stored.GivenAt = at.Seq, at.LogSeq, at.LogID, late.GivenAt
	}); err != nil {
		return unwritten("late", err)
	}
	out.NotedLost, out.Withheld = putRanges(numbers.NotedLost), putRanges(numbers.Withheld)
	*record = out
	return nil
}

// PutUnfinished puts names into record.Unfinished by mailrules.PutUnfinished. Its caller writes the record also where
// that changes nothing.
func PutUnfinished(record *stores.Session, names []string) {
	unfinished, group := mailrules.PutUnfinished(record.Unfinished, leaving(record), names)
	putLeaving(record, unfinished, group)
}

// DropUnfinished takes names that their session no longer names out of record.Unfinished. The group of a first look goes
// too, since its places shift.
func DropUnfinished(record *stores.Session, names []string) {
	left := slices.DeleteFunc(slices.Clone(record.Unfinished), func(name string) bool { return slices.Contains(names, name) })
	if len(left) != len(record.Unfinished) {
		putLeaving(record, left, nil)
	}
}

// LeaveUnfinished takes names out of record.Unfinished by mailrules.LeaveUnfinished, and says whether it has changed
// record.
func LeaveUnfinished(record *stores.Session, look map[string]bool, now int64) bool {
	next := mailrules.LeaveUnfinished(record.Unfinished, leaving(record), look, now)
	if next.Write {
		putLeaving(record, next.Names, next.Leaving)
	}
	return next.Write
}

func leaving(record *stores.Session) *mailrules.Leaving {
	if record.Leaving == nil {
		return nil
	}
	return &mailrules.Leaving{Since: record.Leaving.Since, At: record.Leaving.At}
}

func putLeaving(record *stores.Session, unfinished []string, group *mailrules.Leaving) {
	before := record.Leaving
	record.Unfinished, record.Leaving = unfinished, nil
	if group == nil {
		return
	}
	var next stores.Leaving
	if before != nil && before.Since == group.Since {
		next = *before
	}
	next.Since, next.At = group.Since, group.At
	record.Leaving = &next
}

func unread(name string, err error) error {
	return fmt.Errorf("forms: read %s of the session record: %w", name, err)
}

func unwritten(name string, err error) error {
	return fmt.Errorf("forms: write %s of the session record: %w", name, err)
}

func position(stored stores.CopyPosition, logID string) mailrules.Position {
	if stored.LogID != "" {
		logID = stored.LogID
	}
	return mailrules.Position{Seq: stored.Seq, LogID: logID, LogSeq: stored.LogSeq}
}

func positionIn(raw json.RawMessage, logID string) (*mailrules.Position, error) {
	if raw == nil {
		return nil, nil
	}
	var stored stores.CopyPosition
	if err := stored.UnmarshalJSON(raw); err != nil {
		return nil, err
	}
	at := position(stored, logID)
	return &at, nil
}

func placed(stored stores.CopyPosition, at mailrules.Position, logID string) stores.CopyPosition {
	stored.Seq, stored.LogSeq, stored.LogID = at.Seq, at.LogSeq, ""
	if at.LogSeq != 0 && at.LogID != logID {
		stored.LogID = at.LogID
	}
	return stored
}

func putPosition(raw json.RawMessage, at *mailrules.Position, logID string) (json.RawMessage, error) {
	if at == nil {
		return nil, nil
	}
	var stored stores.CopyPosition
	if raw != nil {
		if err := stored.UnmarshalJSON(raw); err != nil {
			return nil, err
		}
	}
	return placed(stored, *at, logID).MarshalJSON()
}

func unseenIn(raw json.RawMessage) (*mailrules.UnseenCopy, error) {
	if raw == nil {
		return nil, nil
	}
	var stored unseenCopy
	if _, err := jsonobject.DecodeInto(raw, &stored); err != nil {
		return nil, err
	}
	at := mailrules.UnseenCopy(stored)
	return &at, nil
}

func putUnseen(raw json.RawMessage, at *mailrules.UnseenCopy) (json.RawMessage, error) {
	stored, err := unseenIn(raw)
	if err != nil || at == nil {
		return nil, err
	}
	if stored != nil && stored.Seq != at.Seq {
		raw = nil
	}
	return putObject(raw, unseenCopy(*at))
}

func rangesIn(stored [][2]uint64) (ranges []mailrules.NumberRange) {
	for _, each := range stored {
		ranges = append(ranges, mailrules.NumberRange{From: each[0], To: each[1]})
	}
	return ranges
}

func putRanges(ranges []mailrules.NumberRange) (stored [][2]uint64) {
	for _, each := range ranges {
		stored = append(stored, [2]uint64{each.From, each.To})
	}
	return stored
}

func putObject(raw json.RawMessage, value any) (json.RawMessage, error) {
	var stored map[string]json.RawMessage
	if raw != nil {
		var err error
		if stored, err = jsonobject.Decode(raw); err != nil {
			return nil, err
		}
	}
	return jsonobject.EncodeFrom(stored, value)
}

func putGaps(raw json.RawMessage, gaps []mailrules.Gap) (json.RawMessage, error) {
	stored, err := stores.DecodeGaps(raw)
	if err != nil {
		return nil, err
	}
	out := make([]stores.StoredGap, len(gaps))
	for i, gap := range gaps {
		out[i].Noted = true
		if at := slices.IndexFunc(stored, func(old stores.StoredGap) bool { return old.ID == gap.ID }); at >= 0 {
			out[i] = stored[at]
		}
		out[i].ID, out[i].Kind, out[i].Session, out[i].MailboxID = gap.ID, gap.Kind, gap.Session, gap.MailboxID
		out[i].LastLost, out[i].Since, out[i].To = gap.LastLost, gap.Since, gap.To
		out[i].OpenStart, out[i].Reason = gap.OpenStart, gap.Reason
	}
	return stores.EncodeGaps(out)
}

func putNumbered[T any](raw json.RawMessage, values []T, put func(*stores.Numbered, T)) (json.RawMessage, error) {
	stored, err := stores.DecodeNumbered(raw)
	if err != nil {
		return nil, err
	}
	out := make([]stores.Numbered, len(values))
	for i, value := range values {
		put(&out[i], value)
		if at := slices.IndexFunc(stored, func(old stores.Numbered) bool { return old.Seq == out[i].Seq }); at >= 0 {
			out[i] = stored[at]
			put(&out[i], value)
		}
	}
	return stores.EncodeNumbered(out)
}
