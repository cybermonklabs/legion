package calls

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/copies"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

const (
	againAtOnce    = 8
	silentMax      = 8
	hiddenMaxBytes = 8 * mailrules.AnswerMaxBytes
	hiddenMax      = 1000
)

type givenCopy struct {
	box   *mailbox
	at    int
	late  *mailrules.LateCopy
	seq   uint64
	last  bool
	skips bool
	chains.Single
	out *native.SessionGivenCopy
}

type readOlder func(ctx context.Context, box *mailbox, after uint64) chains.Run

type againReads struct {
	one   readOne
	late  readOne
	older readOlder
}

type hiddenLate struct {
	session string
	seq     uint64
}

func (b *mailbox) lateCopies(at int, now int64) (out []*givenCopy) {
	late := mailrules.StillLate(b.numbers.Late, nil, now)
	for i := range late {
		out = append(out, &givenCopy{box: b, at: at, late: &late[i], seq: late[i].Position.Seq})
	}
	slices.SortStableFunc(out, func(a, b *givenCopy) int { return cmp.Compare(a.seq, b.seq) })
	return out
}

func (b *mailbox) stretchListed() (numbers []uint64, whole, reached bool) {
	if b.replay == nil || b.index.Newest < b.replay.To {
		return nil, false, false
	}
	listed := mailrules.MissingAfter(b.index, b.replay.Next-1)
	return listed.Numbers, listed.Complete, true
}

func (b *mailbox) shownAgain(at int, run chains.Run) (out []*givenCopy) {
	numbers, last, reached := b.stretchListed()
	if !reached {
		return nil
	}
	if last {
		for _, number := range numbers {
			out = append(out, &givenCopy{box: b, at: at, seq: number})
		}
	} else {
		out, last = b.olderCopies(at, run), run.Stop == chains.Complete
	}
	to := b.replay.To
	if end := slices.IndexFunc(out, func(given *givenCopy) bool { return given.seq > to }); end >= 0 {
		out, last = out[:end], true
	}
	n := len(out)
	switch last = last || n != 0 && out[n-1].seq == to; {
	case last && n == 0:
		b.replay = nil
	case n == 0 && run.Why != "":
		b.replayHeld = holdup{run.Why, min(run.At, to)}
	case last:
		out[n-1].last = true
	}
	return out
}

func (b *mailbox) olderCopies(at int, run chains.Run) (out []*givenCopy) {
	for _, entry := range run.Entries {
		out = append(out, &givenCopy{box: b, at: at, seq: entry.Seq, Single: chains.Single{Entry: entry, Found: chains.Here}})
	}
	ended := run.Gone < run.First
	if run.Gone = min(run.Gone, b.replay.To); run.Gone < b.replay.Next {
		return out
	}
	if ended {
		out = append(out, &givenCopy{box: b, at: at, seq: run.Gone, Single: chains.Single{Found: chains.Below}})
	} else {
		for _, number := range lostNumbers(b.index, b.replay.Next-1, run) {
			out = append(out, &givenCopy{box: b, at: at, seq: number})
		}
	}
	slices.SortStableFunc(out, func(a, b *givenCopy) int { return cmp.Compare(a.seq, b.seq) })
	return out
}

func toGive(boxes []*mailbox, runs []chains.Run, behind hiddenLate, now int64) []*givenCopy {
	var late, shown []*givenCopy
	from := 0
	for i, box := range boxes {
		for _, each := range box.lateCopies(i, now) {
			late = append(late, each)
			if box.at.Session == behind.session && each.seq <= behind.seq {
				from = len(late)
			}
		}
		shown = append(shown, box.shownAgain(i, runs[i])...)
	}
	return slices.Concat(late[from:], shown, late[:from])
}

func (m *mailCall) olderRuns(ctx context.Context, older readOlder, boxes []*mailbox) []chains.Run {
	runs, _ := gather(ctx, boxes, func(ctx context.Context, box *mailbox) (chains.Run, error) {
		if _, whole, reached := box.stretchListed(); whole || !reached || m.bytes <= 0 {
			return chains.Run{Stop: chains.Waits}, nil
		}
		return older(ctx, box, box.replay.Next-1), nil
	})
	return runs
}

func (m *mailCall) readAgain(ctx context.Context, now int64, reads againReads, sees func() (copies.Viewer, error), boxes []*mailbox) (read []*givenCopy, err error) {
	for _, box := range boxes {
		if box.replay != nil && box.replay.EndedBy(now) {
			box.replay = nil
		}
	}
	wanted := toGive(boxes, m.olderRuns(ctx, reads.older, boxes), m.hiddenBefore(), now)
	if len(wanted) == 0 {
		return nil, nil
	}
	viewer, err := sees()
	if err != nil {
		return nil, err
	}
	given, room, hidden, silent := 0, m.bytes, hiddenMaxBytes, 0
	var behind *givenCopy
	stops := map[*mailbox]bool{}
	stopped := func(each *givenCopy) bool { return each.late == nil && stops[each.box] }
	for len(wanted) != 0 && ctx.Err() == nil && given < native.SessionMailPageMaxGivenAgain && room > 0 && hidden > 0 && silent < silentMax {
		next := wanted[:min(len(wanted), againAtOnce)]
		wanted = wanted[len(next):]
		found, _ := gather(ctx, next, func(ctx context.Context, each *givenCopy) (chains.Single, error) {
			switch {
			case each.Found != "":
				return each.Single, nil
			case each.late != nil:
				return reads.late(ctx, each.box.at.Session, each.seq), nil
			}
			return reads.one(ctx, each.box.at.Session, each.seq), nil
		})
		looked := ctx.Err() == nil || behind == nil
		for i, each := range next {
			if stopped(each) {
				continue
			}
			each.Single = found[i]
			read = append(read, each)
			if each.late != nil && looked {
				behind = each
			}
			text := 0
			if each.Entry.Body != nil {
				text = len(each.Entry.Body.Body)
			}
			switch word, _ := each.judged(viewer); {
			case word == "copy":
				given++
				room -= text
			case word != "later":
				each.skips, each.Entry.Body = true, nil
				hidden -= text
			case each.late != nil:
				silent++
			default:
				stops[each.box] = true
			}
		}
		wanted = slices.DeleteFunc(wanted, stopped)
	}
	m.goesOnBehind(behind, given == 0 && (len(wanted) != 0 || ctx.Err() != nil))
	return read, nil
}

func (c *mailCall) hiddenBefore() hiddenLate {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.hidden[c.caller.Session]
}

func (c *mailCall) goesOnBehind(last *givenCopy, unfinished bool) {
	if c.reports {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	switch {
	case !unfinished:
		delete(c.hidden, c.caller.Session)
	case last != nil:
		if len(c.hidden) == hiddenMax {
			clear(c.hidden)
		}
		c.hidden[c.caller.Session] = hiddenLate{last.box.at.Session, last.seq}
	}
}

func (g *givenCopy) word(visibility string) string {
	facts := mailrules.ReplayCopyFacts{Seq: g.seq, Visibility: visibility}
	switch g.Found {
	case chains.Here:
		facts.State = "present"
		if g.Entry.Gap != nil {
			facts.State = "absent"
		}
		facts.LogAt, facts.Kind = g.Entry.Header.LogTime/int64(time.Millisecond), g.Entry.Header.Kind
	case chains.Below:
		if g.late == nil {
			facts.State = "ended"
		}
	case chains.Foreign, chains.Unread, chains.Nowhere:
		facts.State = "absent"
	}
	if g.late != nil {
		facts.Kind = ""
		return mailrules.JudgeReplayCopy(mailrules.ReplayStretch{Next: g.seq, To: g.seq}, facts)
	}
	facts.Daemon = g.Entry.IsInput()
	return mailrules.JudgeReplayCopy(*g.box.replay, facts)
}

func (g *givenCopy) judged(v copies.Viewer) (word string, judged copies.Judged) {
	if g.skips {
		return "skip", copies.Judged{}
	}
	v.Move = valueOf(g.box.at.NewestList.CameBy)
	if g.Found == chains.Here && g.Entry.Gap == nil {
		judged = copies.Judge(v, g.Entry)
	}
	return g.word(accessOf(judged)), judged
}

func judgeAgain(v copies.Viewer, again []*givenCopy) {
	given := 0
	begun, stops := map[*mailbox]bool{}, map[*mailbox]bool{}
	for _, each := range again {
		if each.late == nil && stops[each.box] {
			continue
		}
		switch word, judged := each.judged(v); word {
		case "later":
			if each.late != nil {
				continue
			}
			stops[each.box] = true
			if !begun[each.box] {
				each.box.replayHeld = holdup{each.waitsFor(), each.seq}
			}
		case "copy":
			judged.Copy.HandledElsewhere = native.SessionHandledElsewhereNo
			each.out = &native.SessionGivenCopy{GivenAt: each.givenAt(), SessionMailCopy: judged.Copy}
			begun[each.box] = begun[each.box] || each.late == nil
			if given++; given == native.SessionMailPageMaxGivenAgain {
				return
			}
		case "skip":
			each.passed(begun[each.box])
		}
	}
}

func (g *givenCopy) waitsFor() chains.Why {
	if g.Found == chains.Here {
		return forRight
	}
	return g.Why
}

func (g *givenCopy) passed(begun bool) {
	switch {
	case g.late != nil && (g.Found == chains.Nowhere || g.Found == chains.Unread):
		g.box.nowhere = append(g.box.nowhere, g.seq)
	case g.late != nil || begun:
	case g.last:
		g.box.replay = nil
	default:
		next := *g.box.replay
		next.Next = g.seq + 1
		g.box.replay = &next
	}
}

func (g *givenCopy) givenAt() uint64 {
	if g.late != nil {
		return uint64(g.late.GivenAt)
	}
	return uint64(g.box.replay.GivenAt)
}

func addAgain(page mailrules.PageDecision, again []*givenCopy) ([]native.SessionGivenCopy, error) {
	var out []native.SessionGivenCopy
	var sizes []mailrules.ReplayPageCopy
	given := slices.DeleteFunc(slices.Clone(again), func(each *givenCopy) bool { return each.out == nil })
	slices.SortFunc(given, func(a, b *givenCopy) int { return cmp.Or(cmp.Compare(a.at, b.at), cmp.Compare(a.seq, b.seq)) })
	for _, each := range given {
		out = append(out, *each.out)
		sizes = append(sizes, mailrules.ReplayPageCopy{
			Receipt:     mailrules.ReplayReceipt{GivenAt: int64(each.out.GivenAt), Session: each.out.Session, Seq: each.out.Seq},
			Position:    mailrules.Position{Seq: each.out.Seq, LogID: each.out.LogID, LogSeq: each.out.LogSeq},
			AnswerBytes: each.out.PageSize(each.box.at.Log.Name),
		})
	}
	fit, err := mailrules.AddReplayCopies(page, sizes)
	return out[:len(fit)], err
}
