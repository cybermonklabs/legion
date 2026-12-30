package calls

import (
	"cmp"
	"context"
	"slices"
	"time"

	"github.com/sjawhar/envoy/internal/catchup/chains"
	"github.com/sjawhar/envoy/internal/catchup/copies"
	"github.com/sjawhar/envoy/internal/catchup/mailrules"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const againAtOnce = 8

type givenCopy struct {
	box  *mailbox
	late *mailrules.LateCopy
	seq  uint64
	last bool
	single
	out *native.SessionGivenCopy
}

func (b *mailbox) toGive() []*givenCopy {
	var out []*givenCopy
	for i := range b.numbers.Late {
		late := &b.numbers.Late[i]
		out = append(out, &givenCopy{box: b, late: late, seq: late.Position.Seq})
	}
	if open := b.replay; open != nil {
		listed := mailrules.MissingAfter(b.index, open.Next-1)
		numbers := slices.DeleteFunc(listed.Numbers, func(number uint64) bool { return number > open.To })
		if listed.Complete && b.index.Newest >= open.To {
			if len(numbers) == 0 {
				b.replay = nil
			}
			for i, number := range numbers {
				out = append(out, &givenCopy{box: b, seq: number, last: i == len(numbers)-1})
			}
		}
	}
	slices.SortStableFunc(out, func(a, b *givenCopy) int { return cmp.Compare(a.seq, b.seq) })
	return out
}

func readAgain(ctx context.Context, one readOne, boxes []*mailbox, room int) (read []*givenCopy) {
	var wanted []*givenCopy
	for _, box := range boxes {
		wanted = append(wanted, box.toGive()...)
	}
	ready := 0
	for len(wanted) != 0 && ready < native.SessionMailPageMaxGivenAgain && room > 0 {
		next := wanted[:min(len(wanted), againAtOnce)]
		wanted = wanted[len(next):]
		found, _ := gather(ctx, next, func(ctx context.Context, given *givenCopy) (single, error) {
			return one(ctx, given.box.at.Session, given.seq), nil
		})
		for i, given := range next {
			given.single = found[i]
			read = append(read, given)
			switch given.word("allow") {
			case "later":
				return read
			case "copy":
				ready++
				if given.entry.Body != nil {
					room -= len(given.entry.Body.Body)
				}
			}
		}
	}
	return read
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
		facts.State = "ended"
	case chains.Foreign, chains.Unread:
		facts.State = "absent"
	}
	if g.late != nil {
		facts.Kind = ""
		return mailrules.JudgeReplayCopy(mailrules.ReplayStretch{Next: g.seq, To: g.seq}, facts)
	}
	facts.Daemon = isInput(g.entry)
	return mailrules.JudgeReplayCopy(*g.box.replay, facts)
}

func judgeAgain(v copies.Viewer, again []*givenCopy) {
	given := 0
	begun := map[*mailbox]bool{}
	for _, each := range again {
		v.Move = valueOf(each.box.at.NewestList.CameBy)
		var judged copies.Judged
		if each.found == chains.Here && each.entry.Gap == nil {
			judged = copies.Judge(v, each.entry)
		}
		switch each.word(accessOf(judged)) {
		case "later":
			return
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
	case g.late != nil && g.found == chains.Below:
		g.box.ended = append(g.box.ended, *g.late)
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
	for _, each := range again {
		if each.out == nil {
			continue
		}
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
