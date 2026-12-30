package calls

import (
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/lists"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/listenerwire/native"
)

// The findings that a page makes of a mailbox.
const (
	CopyBesideChain lists.Case = "copy_beside_chain"
	CopyDamaged     lists.Case = "copy_damaged"
	CopyTooYoung    lists.Case = "copy_too_young"
	ServerNotAsked  lists.Case = "server_not_asked"
	NewestNotThere  lists.Case = "newest_not_there"
)

const (
	waitsAtMost = 10 * time.Minute
	// The mailboxes keep a copy for 72 hours by a clock of their own.
	endedAfter = 71 * time.Hour
)

// standing is what a single get found. The zero value is an entry that has ended, cannot be read or is another session's.
type standing struct {
	mailrules.StartEntry
	StoredAt int64
	LogSeq   uint64
}

// standingOf is nil for a get without an answer.
func standingOf(entry copies.Entry, found chains.Found) *standing {
	switch found {
	case chains.NoAnswer:
		return nil
	case chains.Here:
		return &standing{
			StartEntry: mailrules.StartEntry{Readable: true, SessionMatches: true, Before: entry.Header.MailboxBefore},
			StoredAt:   entry.StoredAt, LogSeq: entry.Header.LogSeq,
		}
	}
	return &standing{}
}

// lossFacts is one mailbox of a page. Times without a unit are in milliseconds since 1970.
type lossFacts struct {
	Session   string
	MailboxID string
	// Now is one moment for toRead and lossesOf.
	Now   int64
	After uint64
	Index mailrules.MailboxIndex
	Row   native.FanoutRow
	// Store is the reading that closed the page. toRead does not need it.
	Store   bus.StreamInfo
	MustAsk []mailrules.CopyQuestion
	Run     chains.Run
	// Read has what toRead has named, and nil for a read without an answer.
	Read map[uint64]*standing
}

// lossVerdict is what the page makes of a run besides its copies. The gaps that fan-out wrote are not among Losses: they
// stand in the run as entries.
type lossVerdict struct {
	Losses []mailrules.MailboxLoss
	// EndsBefore is the number before which the page ends with a wait, and 0 if it waits for none. A page that waits tells
	// no loss, since the entry that it waits for can name what seems to stand beside the chain.
	EndsBefore uint64
	// MustAsk are the numbers that have to stand in must_ask before the page goes out, and Settled those that leave it.
	MustAsk []uint64
	Settled []uint64
	// Start is what NewStretch takes for the entry at After. It is nil where the page waits for that entry or needs none.
	Start *mailrules.StartEntry
	Found []lists.Case
}

// toRead names the numbers whose entries lossesOf needs and Run does not hold. It is asked again until it names no new
// one.
func toRead(f lossFacts) []uint64 {
	// The reading that closes the page can show that all below its first number has ended. Then the page goes on.
	f.Store.State.Msgs, f.Store.State.FirstTime = 1, time.UnixMilli(f.Now).Add(-endedAfter)
	return judgeLosses(f).missing
}

func lossesOf(f lossFacts) lossVerdict { return judgeLosses(f).verdict }

type lossJudge struct {
	lossFacts
	verdict lossVerdict
	missing []uint64
}

func judgeLosses(f lossFacts) *lossJudge {
	j := &lossJudge{lossFacts: f}
	if f.Run.Why == chains.ForNewest {
		j.found(NewestNotThere)
	}
	if j.gone(); j.verdict.EndsBefore == 0 {
		j.splitChain()
	}
	if j.verdict.EndsBefore != 0 {
		j.verdict.Losses = nil
		return j
	}
	for _, number := range f.Run.Beside {
		since, open := j.beginOf(number)
		j.loses(number-1, number, since, open)
		j.found(CopyBesideChain)
	}
	return j
}

func (j *lossJudge) gone() {
	last := j.Run.Gone
	if last == 0 {
		return
	}
	numbers := j.lostNumbers()
	if last >= j.Run.First {
		j.verdict.MustAsk = numbers
		if !j.waitedEnough(last) {
			j.verdict.EndsBefore = last
			j.found(ServerNotAsked)
			return
		}
		since, open := j.beginOf(last)
		j.loses(j.Run.Behind, last, since, open)
		j.found(CopyDamaged)
		return
	}
	ended, known := hasEnded(j.Now, last, j.Index, j.Row, j.Store)
	if !known {
		j.verdict.MustAsk = numbers
		ended = j.waitedEnough(last)
	}
	if !ended {
		j.verdict.EndsBefore = last
		j.found(CopyTooYoung)
		return
	}
	if known {
		j.settles(0, last)
	}
	since, open := mailrules.LostGapStart(j.Now, nil)
	j.loses(j.Run.Behind, last, since, open)
}

func (j *lossJudge) splitChain() {
	if len(j.Run.Entries) == 0 {
		return
	}
	first := j.Run.Entries[0]
	named := first.Header.MailboxBefore
	if named == 0 || named >= j.After {
		return
	}
	if at := j.entryAt(j.After); at != nil {
		j.verdict.Start = &at.StartEntry
	} else if j.waitedEnough(j.After) {
		j.verdict.Start = &mailrules.StartEntry{}
	}
	passed, known := mailrules.CopyPassedBy(j.After, named, j.verdict.Start)
	if !known {
		j.verdict.MustAsk = append(j.verdict.MustAsk, j.After)
		j.verdict.EndsBefore = first.Seq
		return
	}
	j.settles(j.After, j.After)
	if passed {
		since, open := mailrules.LostGapStart(j.Now, nil)
		j.loses(named-1, named, since, open)
		j.found(CopyBesideChain)
	}
}

func (j *lossJudge) found(c lists.Case) { j.verdict.Found = append(j.verdict.Found, c) }

func (j *lossJudge) loses(previous, last uint64, since int64, open bool) {
	j.verdict.Losses = append(j.verdict.Losses, mailrules.MailboxLoss{
		Gap: mailrules.Gap{
			Kind: native.SessionMailGapKindLost, Session: j.Session, MailboxID: j.MailboxID, LastLost: last, Since: since, OpenStart: open,
		},
		Previous: previous, LostThrough: last,
	})
}

func (j *lossJudge) waitedEnough(number uint64) bool {
	return slices.ContainsFunc(j.MustAsk, func(q mailrules.CopyQuestion) bool {
		return q.Seq == number && j.Now-q.Since >= waitsAtMost.Milliseconds()
	})
}

func (j *lossJudge) settles(from, to uint64) {
	for _, q := range j.MustAsk {
		if q.Seq >= from && q.Seq <= to {
			j.verdict.Settled = append(j.verdict.Settled, q.Seq)
		}
	}
}

func (j *lossJudge) lostNumbers() (lost []uint64) {
	for _, number := range j.Index.Numbers {
		if number > max(j.After, j.Run.Behind) && number < j.Run.Gone && !slices.Contains(j.Run.Beside, number) {
			lost = append(lost, number)
		}
	}
	return append(lost, j.Run.Gone)
}

func (j *lossJudge) entryAt(number uint64) *standing {
	if at := slices.IndexFunc(j.Run.Entries, func(e copies.Entry) bool { return e.Seq == number }); at >= 0 {
		return standingOf(j.Run.Entries[at], chains.Here)
	}
	at, asked := j.Read[number]
	if !asked && !slices.Contains(j.missing, number) {
		j.missing = append(j.missing, number)
	}
	return at
}

// An entry that no later one names can stand beside the chain, and only the lost one could have told. So a loss begins
// at the newest entry below it that a later one names.
func (j *lossJudge) beginOf(number uint64) (since int64, open bool) {
	if begin := j.namedBelow(number); begin != 0 && !j.rowLacks(begin) {
		if at := j.entryAt(begin); at != nil && at.Readable && at.SessionMatches {
			return mailrules.LostGapStart(j.Now, &at.StoredAt)
		}
	}
	return mailrules.LostGapStart(j.Now, nil)
}

func (j *lossJudge) namedBelow(number uint64) uint64 {
	entries := j.Run.Entries
	for i := len(entries) - 2; i >= 0; i-- {
		if seq := entries[i].Seq; seq < number && entries[i+1].Header.MailboxBefore == seq && !j.rowLacks(seq) {
			return seq
		}
	}
	switch {
	case j.Run.Behind != 0 && j.Run.Behind < number:
		return j.Run.Behind
	case j.After == 0:
		return 0
	case j.After < number && len(entries) != 0 && entries[0].Header.MailboxBefore == j.After:
		return j.After
	}
	if at := j.entryAt(j.After); at != nil && at.Readable && at.SessionMatches && at.Before < number {
		return at.Before
	}
	return 0
}

func (j *lossJudge) rowLacks(number uint64) bool {
	return len(j.Index.Numbers) != 0 && number > j.Index.Before && number < j.Index.Newest && !slices.Contains(j.Index.Numbers, number)
}

// hasEnded says whether the copy at seq, which lies below the first number of the store, has ended by its age. known is
// false while nothing shows its age.
func hasEnded(now int64, seq uint64, index mailrules.MailboxIndex, row native.FanoutRow, store bus.StreamInfo) (ended, known bool) {
	old := func(at time.Time) bool { return now-at.UnixMilli() >= endedAfter.Milliseconds() }
	if first := store.State.FirstTime; store.State.Msgs != 0 && !first.IsZero() && old(first) {
		return true, true
	}
	if seq == row.Copy && seq == index.Newest {
		return old(time.Unix(0, row.StoredAt)), true
	}
	return false, false
}
