//go:build !race

package api

import (
	"context"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

var cmLogs = slog.New(slog.DiscardHandler)

func newCmRun(v cmVariant, periods int, tracing bool) *cmRun {
	lifetime, stop := context.WithCancel(context.Background())
	r := &cmRun{
		v: v, slots: periods * cmSlots, stop: stop, done: make(chan struct{}), tracing: tracing,
		arrivals: make(chan cmArrival, 2), locks: make(chan cmLockArrival, 2), tries: map[int]*cmTry{},
		sweeps: map[int]*cmSweep{},
	}
	arrive := func(a cmArrival) bool {
		select {
		case r.arrivals <- a:
			return true
		default:
		}
		select {
		case r.arrivals <- a:
			return true
		case <-r.done:
			return false
		}
	}
	r.sender = newMentionSender(lifetime, cmLogs, 1000*time.Hour,
		func(_ context.Context, item mentionSend) (mentionSend, bool) {
			reply := make(chan cmAnswer, 1)
			if arrive(cmArrival{item: item, try: reply}) {
				select {
				case answer := <-reply:
					return answer.item, answer.waits
				case <-r.done:
				}
			}
			return mentionSend{}, false
		},
		func(_ context.Context, queued []mentionClaim) ([]mentionClaim, error) {
			reply := make(chan cmWritten, 1)
			if arrive(cmArrival{refresh: true, queued: slices.Clone(queued), stmt: reply}) {
				select {
				case written := <-reply:
					return written.claims, written.err
				case <-r.done:
				}
			}
			return nil, nil
		},
		func(_ context.Context, named []mentionClaim) ([]mentionClaim, error) {
			reply := make(chan cmReadAnswer, 1)
			if arrive(cmArrival{refresh: cmCaller(1).refresh, named: slices.Clone(named), reread: reply}) {
				select {
				case read := <-reply:
					return read.claims, read.err
				case <-r.done:
				}
			}
			return nil, nil
		},
		func(context.Context, []mentionClaim) error { return nil },
	)
	r.lock = &cmLock{r: r}
	r.sender.mu = r.lock
	r.sender.after = func(_ time.Duration, f func()) {
		r.mu.Lock()
		r.started = append(r.started, f)
		r.mu.Unlock()
	}
	r.commit(0)
	return r
}

func (r *cmRun) shutdown() {
	r.stop()
	close(r.done)
	r.sender.wait()
}

func (r *cmRun) log(format string, args ...any) {
	if r.tracing {
		r.trace = append(r.trace, fmt.Sprintf(format, args...))
	}
}

func (r *cmRun) road(format string, args ...any) string {
	if !r.tracing {
		return ""
	}
	return fmt.Sprintf(format, args...)
}

func (r *cmRun) failModel(format string, args ...any) {
	if r.fault == "" {
		r.fault = "the model: " + fmt.Sprintf(format, args...)
	}
}

func (r *cmRun) now() time.Time {
	r.seq++
	return cmBase.Add(time.Duration(r.slot)*cmSlot + r.seq)
}

func cmSlotOf(claim time.Time) int {
	return int(claim.Sub(cmBase) / cmSlot)
}

func (r *cmRun) age(claim time.Time) int {
	return r.slot - cmSlotOf(claim)
}

func (r *cmRun) lapsed(claim time.Time) bool {
	return !claim.IsZero() && r.age(claim) > cmLapseSlots
}

func (r *cmRun) cmFree(claim time.Time) bool {
	return claim.IsZero() || r.age(claim) >= cmLapseSlots
}

func cmOwns(row, recorded time.Time) bool {
	return !row.IsZero() && !row.Before(recorded) && cmSlotOf(row)-cmSlotOf(recorded) <= cmLapseSlots
}

func (r *cmRun) cmRefreshWrites(row cmRow, named time.Time) bool {
	return row.pending && row.claim.Equal(named) && (r.v.revivesLapsed || !r.lapsed(named))
}

func (r *cmRun) owed(c int) bool {
	row := r.rows[c]
	return row.committed && row.pending && (row.claim.IsZero() || r.lapsed(row.claim)) && r.lapsed(row.created)
}

func (r *cmRun) name(claim time.Time) string {
	switch {
	case !r.tracing:
		return ""
	case claim.IsZero():
		return "none"
	}
	slot := int(claim.Sub(cmBase) / cmSlot)
	return fmt.Sprintf("p%d.%d#%d", slot/cmSlots, slot%cmSlots, claim.Sub(cmBase)%cmSlot)
}

func (r *cmRun) names(claims []mentionClaim) string {
	if !r.tracing {
		return ""
	}
	var names []string
	for _, claim := range claims {
		names = append(names, fmt.Sprintf("%s %s", claim.key.comment, r.name(claim.claimedAt)))
	}
	slices.Sort(names)
	return "[" + strings.Join(names, ", ") + "]"
}

func (r *cmRun) gName(g *cmG) string {
	if !r.tracing {
		return ""
	}
	if g.refresh {
		return "the refresh"
	}
	if g.last < 0 {
		return fmt.Sprintf("lane goroutine %d", slices.Index(r.gs, g))
	}
	return fmt.Sprintf("lane goroutine %d (last %s)", slices.Index(r.gs, g), cmComments[g.last])
}

func cmIndex(comment string) int {
	return slices.Index(cmComments[:], comment)
}

func cmItem(c int) mentionSend {
	session := "s1"
	return mentionSend{
		comment: model.Comment{ID: cmComments[c], IssueKey: new("T-1")},
		mention: ResolvedMention{Target: "session:s1", SessionID: &session}, attempt: 1,
	}
}

var cmItemKeys = [len(cmComments)]mentionKey{cmItem(0).key(), cmItem(1).key()}

func (r *cmRun) commit(c int) {
	now := r.now()
	r.rows[c] = cmRow{committed: true, pending: true, created: now, claim: now}
	item := cmItem(c)
	item.claimed = now
	r.log("%s commits its attempt claimed %s and queues its send", cmComments[c], r.name(now))
	r.sender.enqueue(context.Background(), item)
	r.settle()
}

func (r *cmRun) deliver(c int, road string, bySweep bool) {
	r.log("%s sends %s to s1", road, cmComments[c])
	switch {
	case slices.Contains(r.took, c):
		r.fail("twice", "s1 takes %s a second time", cmComments[c])
	case c == 1 && !slices.Contains(r.took, 0) && bySweep:
		r.fail("lapsed", "the delivery sweep sends A-2, whose claim lapsed, before A-1")
	case c == 1 && !slices.Contains(r.took, 0) && r.sweptFirst:
		r.fail("lapsed", "s1 takes A-2 after the delivery sweep took A-1, whose claim lapsed, and before A-1")
	case c == 1 && !slices.Contains(r.took, 0):
		r.fail("order", "s1 takes A-2 before A-1")
	}
	r.took = append(r.took, c)
	r.rows[c].pending = false
}

func (r *cmRun) fail(kind, format string, args ...any) {
	if slices.Contains(r.broke, kind) {
		return
	}
	r.broke = append(r.broke, kind)
	r.fresh = append(r.fresh, kind)
	r.log("BROKEN (%s): %s", kind, fmt.Sprintf(format, args...))
}

func (r *cmRun) ended() bool {
	return slices.Contains(r.broke, "order") || slices.Contains(r.broke, "twice")
}

func (r *cmRun) runRead(read *cmRead) {
	read.ran = true
	if r.v.blind {
		return
	}
	for _, claim := range read.named {
		row := r.rows[cmIndex(claim.key.comment)]
		if row.pending && cmOwns(row.claim, claim.claimedAt) {
			read.found = append(read.found, mentionClaim{key: claim.key, claimedAt: row.claim})
		}
	}
}

func (r *cmRun) runTry(try *cmTry) {
	try.ran = true
	item := try.item
	c := cmIndex(item.comment.ID)
	if _, waits := r.holder(c); item.heldFor != (mentionCopyRecipient{}) && waits {
		try.answer = cmAnswer{item: item, waits: true}
		r.log("%s's try reads the rule alone: an earlier event still owes s1, so it writes nothing", cmComments[c])
		return
	}
	row := &r.rows[c]
	if !row.pending {
		r.log("%s's try finds its attempt settled and sends nothing", cmComments[c])
		return
	}
	mine := cmOwns(row.claim, item.claimed)
	if r.v.takeNeedsLive {
		mine = !row.claim.Before(item.claimed) && !r.lapsed(item.claimed)
	}
	if !r.cmFree(row.claim) && !mine {
		r.log("%s's try carries claim %s and finds the row's %s: the attempt is another sender's, and the send ends unsent",
			cmComments[c], r.name(item.claimed), r.name(row.claim))
		return
	}
	row.claim = r.now()
	try.took = true
	if by, waits := r.holder(c); waits {
		item.claimed = row.claim
		item.held(&mentionHeldForOrder{target: item.mention, claim: attemptClaim{attempt: 1, claimedAt: row.claim}, by: by}, r.sender.sendClock().Now())
		try.answer = cmAnswer{item: item, waits: true}
		r.log("%s's try claims its attempt %s and waits behind event %d", cmComments[c], r.name(row.claim), by.EventID)
		return
	}
	r.deliver(c, r.road("%s's try claims its attempt %s and", cmComments[c], r.name(row.claim)), false)
}

func (r *cmRun) sweepClaims(c int) {
	row := &r.rows[c]
	row.claim = r.now()
	if c == 0 {
		r.sweptFirst = true
	}
	by, waits := r.holder(c)
	if !waits {
		r.deliver(c, r.road("the delivery sweep claims %s's owed attempt %s and", cmComments[c], r.name(row.claim)), true)
		return
	}
	item := cmItem(c)
	item.claimed = row.claim
	item.held(&mentionHeldForOrder{target: item.mention, claim: attemptClaim{attempt: 1, claimedAt: row.claim}, by: by}, r.sender.sendClock().Now())
	r.sweeps[c] = &cmSweep{item: item}
	r.log("the delivery sweep claims %s's owed attempt %s, which waits behind event %d", cmComments[c], r.name(row.claim),
		by.EventID)
}

func (r *cmRun) start(refresh bool) *cmG {
	g := &cmG{refresh: refresh, born: r.slot, last: -1}
	r.gs = append(r.gs, g)
	if refresh {
		r.refresh = &cmRefresh{}
		return g
	}
	r.lock.Mutex.Lock()
	defer r.lock.Mutex.Unlock()
	var served []laneKey
	for lane := range r.sender.lanes {
		taken := slices.Contains(r.sender.ready, lane)
		for _, other := range r.gs {
			taken = taken || other != g && !other.refresh && (other.lane == lane || other.givenUp && lane.held)
		}
		if !taken && !(r.timer != nil && lane.held) {
			served = append(served, lane)
		}
	}
	if len(served) != 1 {
		r.failModel("a lane goroutine started, on none or several of the lanes %v", served)
		return g
	}
	g.lane = served[0]
	return g
}

func (r *cmRun) settle() {
	synctest.Wait()
	var first cmArrival
	var lock cmLockArrival
	arrived, locked := 0, 0
	for ; len(r.arrivals) > 0; arrived++ {
		if a := <-r.arrivals; arrived == 0 {
			first = a
		}
	}
	for ; len(r.locks) > 0; locked++ {
		if a := <-r.locks; locked == 0 {
			lock = a
		}
	}
	if locked > 0 {
		first.refresh = lock.refresh
	}
	g := r.released
	r.released = nil
	switch {
	case arrived+locked > 1:
		r.failModel("%d of the sender's goroutines came somewhere in one step", arrived+locked)
		return
	case arrived+locked == 1 && g == nil:
		g = r.start(first.refresh)
	case arrived+locked == 1 && g.refresh != first.refresh:
		r.failModel("the goroutine the step let go on came back as another")
		return
	}
	if arrived+locked == 1 {
		a := first
		g.running = false
		switch {
		case locked == 1:
			g.lock, g.site = lock.grant, lock.site
		case a.try != nil:
			c := cmIndex(a.item.comment.ID)
			if r.tries[c] != nil || g.refresh {
				r.failModel("a second try of %s in flight", a.item.comment.ID)
				return
			}
			r.tries[c] = &cmTry{g: g, began: r.slot, item: a.item, reply: a.try}
			g.last, g.carried, g.tried = c, a.item, false
			r.log("%s starts %s's try, carrying claim %s", r.gName(g), a.item.comment.ID, r.name(a.item.claimed))
		case a.reread != nil && g.refresh:
			r.refresh.read = r.newRead(a.named, a.reread)
			r.log("the refresh re-reads the unknown claims %s", r.names(a.named))
		case a.reread != nil:
			c := cmIndex(a.named[0].key.comment)
			if r.tries[c] != nil {
				r.failModel("a second try of %s in flight", a.named[0].key.comment)
				return
			}
			r.tries[c] = &cmTry{g: g, began: r.slot, read: r.newRead(a.named, a.reread)}
			g.last = c
			r.log("%s re-reads %s's unknown claim %s", r.gName(g), cmComments[c], r.names(a.named))
		case a.stmt != nil:
			r.refresh.stmt = &cmStatement{queued: a.queued, reply: a.stmt}
			r.refresh.named = true
			r.log("the refresh's statement names %s", r.names(a.queued))
		}
	}
	r.gs = slices.DeleteFunc(r.gs, func(g *cmG) bool {
		if g.running && g.refresh {
			r.refresh = nil
		}
		return g.running
	})
	r.mu.Lock()
	started := r.started
	r.started = nil
	r.mu.Unlock()
	switch {
	case len(started) > 1 || len(started) == 1 && r.timer != nil:
		r.failModel("a second park timer for the held lane")
	case len(started) == 1:
		r.timer = &cmTimer{run: started[0], began: r.slot}
	}
}

func (r *cmRun) release(g *cmG) {
	if r.released != nil {
		r.failModel("a step let two goroutines go on")
	}
	g.running = true
	r.released = g
}
