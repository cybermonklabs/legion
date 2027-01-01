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
	single
	out *native.SessionGivenCopy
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

func (b *mailbox) shownAgain(at int) (out []*givenCopy) {
	open := b.replay
	if open == nil {
		return nil
	}
	listed := mailrules.MissingAfter(b.index, open.Next-1)
	if !listed.Complete || b.index.Newest < open.To {
		return nil
	}
	numbers := slices.DeleteFunc(listed.Numbers, func(number uint64) bool { return number > open.To })
	if len(numbers) == 0 {
		b.replay = nil
	}
	for i, number := range numbers {
		out = append(out, &givenCopy{box: b, at: at, seq: number, last: i == len(numbers)-1})
	}
	return out
}

func toGive(boxes []*mailbox, behind hiddenLate, now int64) []*givenCopy {
	var late, shown []*givenCopy
	from := 0
	for i, box := range boxes {
		for _, each := range box.lateCopies(i, now) {
			late = append(late, each)
			if box.at.Session == behind.session && each.seq <= behind.seq {
				from = len(late)
			}
		}
		shown = append(shown, box.shownAgain(i)...)
	}
	return slices.Concat(late[from:], shown, late[:from])
}

func (m *mailCall) readAgain(ctx context.Context, now int64, one, late readOne, sees func() (copies.Viewer, error), boxes []*mailbox) (read []*givenCopy, err error) {
	wanted := toGive(boxes, m.hiddenBefore(), now)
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
		found, _ := gather(ctx, next, func(ctx context.Context, each *givenCopy) (single, error) {
			if each.late != nil {
				return late(ctx, each.box.at.Session, each.seq), nil
			}
			return one(ctx, each.box.at.Session, each.seq), nil
		})
		looked := ctx.Err() == nil || behind == nil
		for i, each := range next {
			if stopped(each) {
				continue
			}
			each.single = found[i]
			read = append(read, each)
			if each.late != nil && looked {
				behind = each
			}
			text := 0
			if each.entry.Body != nil {
				text = len(each.entry.Body.Body)
			}
			switch word, _ := each.judged(viewer); {
			case word == "copy":
				given++
				room -= text
			case word != "later":
				each.skips, each.entry.Body = true, nil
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
	switch g.found {
	case chains.Here:
		facts.State = "present"
		if g.entry.Gap != nil {
			facts.State = "absent"
		}
		facts.LogAt, facts.Kind = g.entry.Header.LogTime/int64(time.Millisecond), g.entry.Header.Kind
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
	facts.Daemon = g.entry.IsInput()
	return mailrules.JudgeReplayCopy(*g.box.replay, facts)
}

func (g *givenCopy) judged(v copies.Viewer) (word string, judged copies.Judged) {
	if g.skips {
		return "skip", copies.Judged{}
	}
	v.Move = valueOf(g.box.at.NewestList.CameBy)
	if g.found == chains.Here && g.entry.Gap == nil {
		judged = copies.Judge(v, g.entry)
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
			stops[each.box] = stops[each.box] || each.late == nil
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

func (g *givenCopy) passed(begun bool) {
	switch {
	case g.late != nil && (g.found == chains.Nowhere || g.found == chains.Unread):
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
