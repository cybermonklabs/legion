package calls

import (
	"cmp"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/lists"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	CopyBesideChain lists.Case = "copy_beside_chain"
	CopyDamaged     lists.Case = "copy_damaged"
	// CopyTooYoung names a number that is gone although nothing shows that its copy has ended. One counts as ended after
	// 71 hours, since the mailboxes keep it for 72 by a clock of their own.
	CopyTooYoung   lists.Case = "copy_too_young"
	ServerNotAsked lists.Case = "server_not_asked"
	NewestNotThere lists.Case = "newest_not_there"
)

const (
	waitsAtMost = 10 * time.Minute
	endedAfter  = 71 * time.Hour
)

type standing struct {
	mailrules.StartEntry
	StoredAt int64
}

func standingOf(got chains.Single) *standing {
	switch got.Found {
	case chains.NoAnswer:
		return nil
	case chains.Here:
		return &standing{
			StartEntry: mailrules.StartEntry{Readable: true, SessionMatches: true, Before: got.Entry.Header.MailboxBefore},
			StoredAt:   got.Entry.StoredAt,
		}
	}
	return &standing{}
}

type lossFacts struct {
	Session   string
	MailboxID string
	// Now is one moment for toRead and lossesOf.
	Now   int64
	After uint64
	Index mailrules.MailboxIndex
	Row   native.FanoutRow
	// Store is the reading that closed the page. toRead runs before it, and so it also names what is needed only if that
	// reading shows that a lost number has ended.
	Store   bus.StreamInfo
	MustAsk []mailrules.CopyQuestion
	Run     chains.Run
	// Read has what toRead has named. toRead is asked again until it names no new number, since an entry that was read can
	// lead to another one.
	Read map[uint64]chains.Single
	// Nowhere has the numbers of which one question has shown that no server has a copy to read. None of them waits.
	Nowhere []uint64
}

type lossVerdict struct {
	// Losses lacks the gaps that fan-out wrote, since they stand in the run as entries.
	Losses []mailrules.MailboxLoss
	// EndsBefore is the number before which the page ends with a wait, and 0 if it waits for none. A page that waits tells
	// no loss, since the entry that it waits for can name what seems to stand beside the chain.
	EndsBefore uint64
	// Held is for what the page waits then, and at which number.
	Held holdup
	// MustAsk are the numbers that have to stand in must_ask before the page goes out, last the one at which it waits.
	// Settled are those that leave it, since their copies are known to have ended.
	MustAsk []uint64
	Settled []uint64
	// Expired are the numbers whose copies have ended before this page could read them.
	Expired []uint64
	// Start is what NewStretch takes for the entry at After. It is nil where the page waits for that entry or needs none.
	Start *mailrules.StartEntry
	Found []lists.Case
}

func toRead(f lossFacts) []uint64 {
	f.Store.State.Msgs, f.Store.State.FirstTime = 1, time.UnixMilli(f.Now).Add(-endedAfter)
	return judgeLosses(f).missing
}

func lossesOf(f lossFacts) lossVerdict { return judgeLosses(f).verdict }

func lostWithoutAge(f lossFacts) []uint64 {
	if f.Run.Gone == 0 {
		return nil
	}
	if _, known := hasEnded(f.Now, f.Run.Gone, f.Index, f.Row, f.Store); known && f.Run.Gone < f.Run.First {
		return nil
	}
	return lostNumbers(f.Index, f.After, f.Run)
}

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
		j.verdict.Losses, j.verdict.Expired = nil, nil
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
	numbers := lostNumbers(j.Index, j.After, j.Run)
	unproven := slices.DeleteFunc(slices.Clone(numbers), func(number uint64) bool { return slices.Contains(j.Nowhere, number) })
	goesOn := len(unproven) == 0 || j.waitedEnough(unproven[len(unproven)-1])
	if last >= j.Run.First {
		j.verdict.MustAsk = unproven
		if !goesOn {
			j.verdict.EndsBefore, j.verdict.Held = last, holdup{chains.ForCopy, unproven[len(unproven)-1]}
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
		j.verdict.MustAsk = unproven
		ended = goesOn
	}
	if !ended {
		j.verdict.EndsBefore, j.verdict.Held = last, holdup{forYoung, last}
		j.found(CopyTooYoung)
		return
	}
	if known {
		j.settles(last)
	} else if len(unproven) == 0 {
		j.found(CopyTooYoung)
	}
	j.verdict.Expired = numbers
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
		j.verdict.Held = holdup{cmp.Or(j.Read[j.After].Why, chains.ForCopy), j.After}
		return
	}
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

func (j *lossJudge) settles(through uint64) {
	for _, q := range j.MustAsk {
		if q.Seq <= through {
			j.verdict.Settled = append(j.verdict.Settled, q.Seq)
		}
	}
}

func lostNumbers(index mailrules.MailboxIndex, after uint64, run chains.Run) (lost []uint64) {
	for _, number := range index.Numbers {
		if number > max(after, run.Behind) && number < run.Gone && !slices.Contains(run.Beside, number) {
			lost = append(lost, number)
		}
	}
	return append(lost, run.Gone)
}

func (j *lossJudge) entryAt(number uint64) *standing {
	if at := slices.IndexFunc(j.Run.Entries, func(e copies.Entry) bool { return e.Seq == number }); at >= 0 {
		return standingOf(chains.Single{Entry: j.Run.Entries[at], Found: chains.Here})
	}
	got, asked := j.Read[number]
	if asked {
		return standingOf(got)
	}
	if !slices.Contains(j.missing, number) {
		j.missing = append(j.missing, number)
	}
	return nil
}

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
