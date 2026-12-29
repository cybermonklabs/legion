//go:build catchupload

package loadrun

import (
	"context"
	"fmt"
	"math/rand/v2"
	"slices"
	"sync"
	"time"
)

const (
	fullWriting     = "collect+writing"
	fullWritingWait = 9 * time.Minute
)

// No time is promised for this form yet; store invariants still apply.
func (r *fullRun) partWriting() {
	r.t.Helper()
	phase, question := r.label+" all come back", r.question("3")
	letOut(r.present)
	r.present = nil
	r.rebase()
	sessions := make([]int, r.c.Present)
	for i := range sessions {
		sessions[i] = i
	}
	owed := rand.Perm(r.c.Present * r.c.Outage)
	for i := range owed {
		owed[i] %= r.c.Present
	}
	r.startPart(phase, true)
	began := time.Now()
	finish := r.beside(phase)
	defer finish()
	dropping, drop := context.WithCancel(r.ctx)
	defer drop()
	go r.keepOutOfMemory(dropping)
	time.Sleep(2 * time.Second)
	looks := r.looksAtConsumers(question, phase)
	let := time.Now()
	r.event("%s: %d sessions come back at once, and fan-out begins to write %d copies for them", phase, len(sessions), len(owed))
	back, stored := r.letInWriting(sessions, owed)
	defer letOut(back)
	r.event("%s: the hour is stored after %s", phase, stored.Sub(let).Round(time.Millisecond))
	// A read has ended once its receipts are answered, and where an answer is lost on purpose that takes plainAskWait.
	time.Sleep(plainAskWait + time.Second)
	late := fullThroughAgain(r.ctx, back, fullWritingWait)
	r.event("%s: every session has read to the end since then, but %d", phase, late)
	r.reported(looks)
	if rest := time.Minute - time.Since(began); rest > 0 {
		time.Sleep(rest)
	}
	drop()
	from, until := finish()
	letOut(back)
	if late != 0 {
		// Hundreds of reads can still be under way, and each request to the mailbox waits behind them.
		r.stopReaders()
	}
	ledger := r.settled("3", phase, false)
	r.judgeFaults("3", phase, ledger)
	r.judgeAlerts("3", phase, began)
	if late != 0 {
		r.startReaders()
	}
	r.rebase()
	seen := r.see(began)
	r.reportWriting(phase, sessions, back, let, stored, ledger, seen)
	r.reported(func() {
		r.judgePublishes("3", phase, seen, from, until)
		r.judgeAppends("3", phase, seen, from, until)
		r.judgeEveryServer("3", phase, from, until, 0, 0.85)
		r.judgeGaps(phase, began, map[int]int{})
		r.judgeOdd("3", phase)
		r.judgeRefusals(phase, "3", from, until)
		r.judgeReader(question, phase, began)
	})
	r.report(question, phase+": largest resident memory of the reader of old copies", float64(r.peak(began, until, "reader"))/(1<<30), "GiB")
	r.report(question, phase+": largest resident memory of a replica", float64(r.peak(began, until, "replica"))/(1<<30), "GiB")
}

func (r *fullRun) reported(judge func()) {
	comparing := r.comparing
	r.comparing = true
	defer func() { r.comparing = comparing }()
	judge()
}

func (r *fullRun) letInWriting(sessions, owed []int) (back map[int]*fullSession, stored time.Time) {
	r.t.Helper()
	var writing sync.WaitGroup
	// Where letIn ends the part, nothing of the next one may meet the rest of this hour.
	defer writing.Wait()
	writing.Go(func() {
		r.writeHour(owed)
		stored = time.Now()
	})
	back = r.letIn(sessions)
	writing.Wait()
	if stored.IsZero() {
		letOut(back)
		r.t.FailNow()
	}
	return back, stored
}

// storeMail waits for moments in which the writer owes no copy at all, and beside a load these can stay away.
func (r *fullRun) writeHour(owed []int) {
	r.t.Helper()
	const recipients, group = 25, 1000
	slots := make(chan struct{}, 64)
	var sending sync.WaitGroup
	var mu sync.Mutex
	newest, before := uint64(0), uint64(0)
	for sent, at := 1, 0; at < len(owed); sent++ {
		var sessions, again []int
		for ; at < len(owed) && len(sessions) < recipients; at++ {
			// A message names a session once, so a second copy waits for the next message.
			if slices.Contains(sessions, owed[at]) {
				again = append(again, owed[at])
			} else {
				sessions = append(sessions, owed[at])
			}
		}
		at -= copy(owed[at-len(again):], again)
		slots <- struct{}{}
		sending.Go(func() {
			defer func() { <-slots }()
			message := r.publish("outage", time.Now(), sessions)
			mu.Lock()
			defer mu.Unlock()
			newest = max(newest, message)
		})
		if sent%group == 0 {
			// The writer has to keep up, or its queue would hold the whole hour. The end of a group shows only with the numbers,
			// about a second later, so the writer has the next group meanwhile.
			sending.Wait()
			r.writtenTo(before, 10*time.Minute)
			before = newest
		}
	}
	sending.Wait()
	if !r.writtenTo(newest, 20*time.Minute) {
		r.t.Fatal("the hour is not stored")
	}
}

func (r *fullRun) writtenTo(message uint64, within time.Duration) bool {
	r.t.Helper()
	for deadline := time.Now().Add(within); ; time.Sleep(100 * time.Millisecond) {
		for _, writer := range r.writers {
			if said, err := r.tell(writer, fullOrder{Do: "say"}); err == nil && said.Owner && said.Marked >= message {
				return true
			}
		}
		if time.Now().After(deadline) {
			r.event("the writer has not stored the copies up to message %d after %s", message, within)
			return false
		}
	}
}

func fullThroughAgain(ctx context.Context, back map[int]*fullSession, within time.Duration) (late int) {
	ctx, stop := context.WithTimeout(ctx, within)
	defer stop()
	for _, s := range back {
		select {
		case <-s.caught:
		default:
		}
	}
	for _, s := range back {
		select {
		case <-s.caught:
		case <-ctx.Done():
			select {
			case <-s.caught:
			default:
				late++
			}
		}
	}
	return late
}

type fullWritingMoment struct {
	had, caught    time.Time
	missing, twice int
}

func fullWritingMoments(sessions []int, hour int, ledger *fullLedger, seen *fullSeen) []fullWritingMoment {
	received := make([][]fullReceived, len(ledger.got))
	for _, each := range seen.received {
		received[each.session] = append(received[each.session], each)
	}
	moments := make([]fullWritingMoment, len(sessions))
	for i, session := range sessions {
		last, got := uint64(0), map[uint64]bool{}
		for _, copied := range ledger.got[session] {
			if seen.kinds[copied.message] == "outage" {
				last, got[copied.number] = copied.number, false
			}
		}
		var moment fullWritingMoment
		moment.missing = max(hour, len(got))
		for _, each := range received[session] {
			had, ofHour := got[each.number]
			switch {
			case had:
				moment.twice++
			case ofHour:
				got[each.number] = true
				moment.missing--
				if each.got.After(moment.had) {
					moment.had = each.got
				}
			}
			if each.number >= last && !each.confirmed.IsZero() && (moment.caught.IsZero() || each.confirmed.Before(moment.caught)) {
				moment.caught = each.confirmed
			}
		}
		if moment.missing != 0 {
			moment.had, moment.caught = time.Time{}, time.Time{}
		}
		moments[i] = moment
	}
	return moments
}

func (r *fullRun) reportWriting(phase string, sessions []int, back map[int]*fullSession, let, stored time.Time, ledger *fullLedger, seen *fullSeen) {
	r.t.Helper()
	question := r.question("3")
	asked := let
	for _, session := range sessions {
		if at := back[session].returned; at.After(asked) {
			asked = at
		}
	}
	copies, beside := 0, 0
	for _, session := range sessions {
		for _, copied := range ledger.got[session] {
			if seen.kinds[copied.message] == "outage" {
				copies++
				if copied.at > asked.UnixNano() {
					beside++
				}
			}
		}
	}
	r.report(question, fmt.Sprintf("%s: time until fan-out had stored the %d copies of the hour, which it began to write as the sessions came back", phase, copies), between(let, stored), "s")
	r.report(question, phase+": time until the last session had asked for the first time", between(let, asked), "s")
	r.report(question, phase+": copies of the hour that were stored after that", float64(beside), "copies")

	whole, longest, longestCaught, missing, twice := 0, 0.0, 0.0, 0, 0
	for i, moment := range fullWritingMoments(sessions, r.c.Outage, ledger, seen) {
		name := r.c.name(sessions[i])
		r.currentRows().row("complete", phase, name, let, moment.had)
		r.currentRows().row("returns", phase, name, let, moment.caught)
		missing, twice = missing+moment.missing, twice+moment.twice
		if moment.missing == 0 {
			whole++
			longest = max(longest, between(let, moment.had))
			longestCaught = max(longestCaught, between(let, moment.caught))
		}
	}
	r.report(question, phase+": sessions that never had the whole hour", float64(len(sessions)-whole), "sessions")
	r.report(question, fmt.Sprintf("%s: longest time until one of the %d others had it", phase, whole), longest, "s")
	r.report(question, phase+": the same until a receipt for its last copy was answered", longestCaught, "s")
	r.report(question, phase+": copies of the hour that a session never got", float64(missing), "copies")
	r.report(question, phase+": copies of the hour that a session got twice", float64(twice), "copies")

	var waits []float64
	for _, each := range seen.received {
		if seen.kinds[each.message] == "outage" {
			waits = append(waits, between(each.stored, each.got))
		}
	}
	r.report(question, fmt.Sprintf("%s: p99 of the time from the store of a copy of the hour until its session had it, of %d", phase, len(waits)), measure(waits, 0, nil).P99Seconds, "s")
	r.report(question, phase+": longest of them", longestOf(waits), "s")
}
