package calls

import (
	"context"
	"maps"
	"math/rand/v2"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/chains"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/mailrules"
	"github.com/cybermonklabs/legion/packages/envoy/internal/catchup/stores"
)

const (
	lateEvery = time.Minute
	askedMax  = 1000
	oldAtOnce = 100
)

type fromOld map[uint64]chains.Reading

func (o fromOld) nowhere() (numbers []uint64) {
	for number, read := range o {
		switch read.Found {
		case chains.Nowhere, chains.Unread, chains.Foreign:
			numbers = append(numbers, number)
		}
	}
	return numbers
}

func (o fromOld) late(numbers []uint64) (came []mailrules.Position, gone []uint64) {
	for _, number := range numbers {
		switch read, asked := o[number]; {
		case !asked || read.Found == chains.NoAnswer:
		case read.Found == chains.Here && read.Entry.Gap == nil:
			came = append(came, mailrules.Position{Seq: number, LogID: read.Entry.Header.LogID, LogSeq: read.Entry.Header.LogSeq})
		default:
			gone = append(gone, number)
		}
	}
	return came, gone
}

func (m *mailCall) asksOld(ctx context.Context, mailboxes stores.Identity, boxes []*mailbox, now int64) {
	var wanted, late []chains.Wanted
	of := map[string]*mailbox{}
	for _, box := range boxes {
		session := box.at.Session
		of[session] = box
		for _, number := range lostWithoutAge(box.facts(now, mailboxes.Info)) {
			wanted = append(wanted, chains.Wanted{Session: session, Seq: number})
		}
		for _, number := range box.numbers.MayComeLate(!box.own, now) {
			late = append(late, chains.Wanted{Session: session, Seq: number})
		}
	}
	if len(late) != 0 && !m.reports && (m.asksLate || m.lateIsDue(m.caller.Session)) {
		m.asksLate = true
		rand.Shuffle(len(late), func(i, j int) { late[i], late[j] = late[j], late[i] })
		wanted = append(wanted, late...)
	}
	wanted = wanted[:min(len(wanted), oldAtOnce)]
	for i, read := range m.walker.Entries(ctx, mailboxes, wanted) {
		box := of[wanted[i].Session]
		if box.old == nil {
			box.old = fromOld{}
		}
		box.old[wanted[i].Seq] = read
	}
}

func (c *Calls) lateIsDue(session string) bool {
	now := c.settings.Clock.Now()
	c.mu.Lock()
	defer c.mu.Unlock()
	if at, asked := c.asked[session]; asked && now.Sub(at) < lateEvery {
		return false
	}
	if len(c.asked) >= askedMax {
		maps.DeleteFunc(c.asked, func(_ string, at time.Time) bool { return now.Sub(at) >= lateEvery })
	}
	c.asked[session] = now
	return true
}
