package claudebridge

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// timeoutClock is the rig's window clock whose After fires as its window does, once the row moves
// the clock to its due: a report's call ends at its timeout (requestReportTimeout) on the rig's
// clock.
type timeoutClock struct{ *windowClock }

func (c timeoutClock) After(d time.Duration) <-chan time.Time { return c.window(d) }

// The deep review's long stall, on the bridge: a daemon that takes each report's connection and
// never answers, so each call ends at its timeout (requestReportTimeout) on the rig's clock, while
// the role's session ends a request every tick of 200 ms and a turn's result comes every 30 s, for
// 3 minutes, so the put-back requests (pendingRequest) pile up past several chunks. A window or a
// result flushes: it sends every fresh request, and at most one chunk of put-back ones, none while
// another is on its way, and the put-back requests it leaves wait requestLeftDueAfter
// (modelRequests' doc). So the most calls open at once in the stall's last minute is no more than
// in its first, and every fresh request goes at its window or result, within requestWindow of its
// end. On a bridge whose flush sends a chunk of put-back requests while another is on its way, the
// open calls grow with the backlog. A call's timeout and a window never fall in one tick, so the
// calls a flush makes are the reports on their way it adds, and the calls open at once are the
// reports on their way just after it.
func TestModelRequestsOpenCallsStayBoundedThroughALongStall(t *testing.T) {
	t.Parallel()
	stalled := make(chan struct{})
	r := newModelRequestRig(t, func(http.ResponseWriter, []string, int) { <-stalled })
	t.Cleanup(func() { close(stalled) })
	r.reporter.clock = timeoutClock{r.clock}
	const tick, resultEvery, stall, span = 200 * time.Millisecond, 30 * time.Second, 3 * time.Minute, time.Minute
	start := r.clock.Now()
	at := func(d time.Duration) time.Time { return start.Add(d) }
	posting := func() int {
		r.reporter.mu.Lock()
		defer r.reporter.mu.Unlock()
		return r.reporter.posting
	}
	// Each flush that sent: when, and how many calls it made.
	type flush struct {
		at    time.Time
		calls int
	}
	var flushes []flush
	ended, sent := map[string]time.Time{}, map[string]time.Time{}
	// backlog is how many requests had gone once by the stall's end: each is taken, pending or on
	// its way again, since the daemon keeps none.
	mostEarly, mostLate, backlog := 0, 0, -1
	// flushed reads the made reports a flush put on its way while before others were on theirs, and
	// counts the calls open at once after it.
	flushed := func(before, made int) {
		now := r.clock.Now()
		flushes = append(flushes, flush{now, made})
		for range made {
			for _, request := range testwait.Receive(t, "a report of the flush", r.posts) {
				if _, ok := sent[request.ID]; !ok {
					sent[request.ID] = now
				}
			}
		}
		switch open := before + made; {
		case now.Before(at(span)):
			mostEarly = max(mostEarly, open)
		case !now.Before(at(stall-span)) && now.Before(at(stall)):
			mostLate = max(mostLate, open)
		}
	}
	for n := 0; r.clock.Now().Before(at(stall + requestWindow)); n++ {
		now := r.clock.Now()
		if now.Before(at(stall)) {
			id := fmt.Sprintf("req-%05d", n)
			r.assistant(id, now)
			ended[id] = now
			if now.Sub(start)%resultEvery == 0 {
				before := posting()
				r.result()
				if made := posting() - before; made != 0 {
					flushed(before, made)
				}
			}
		} else if backlog < 0 {
			backlog = len(sent)
		}
		before, ending := posting(), 0
		for _, f := range flushes {
			if timeout := f.at.Add(requestReportTimeout); timeout.After(now) && !timeout.After(now.Add(tick)) {
				ending += f.calls
			}
		}
		acted := r.advance(t, tick)
		if ending != 0 {
			if acted {
				t.Fatalf("test setup: a window at +%s fell in the tick of a call's timeout", r.clock.Now().Sub(start))
			}
			testwait.Eventually(t, "the calls whose timeout passed to end", func() bool { return posting() == before-ending })
			continue
		}
		if made := posting() - before; acted && made != 0 {
			flushed(before, made)
		}
	}
	t.Logf("most calls open at once: %d in the stall's first %s, %d in its last; %d requests taken by its end", mostEarly, span, mostLate, backlog)
	if backlog <= 2*claim.MaxModelRequests {
		t.Fatalf("by the stall's end %d requests had gone once, want more than %d: the taken backlog never passed several chunks", backlog, 2*claim.MaxModelRequests)
	}
	if mostLate > mostEarly {
		t.Errorf("%d calls were open at once in the stall's last %s, more than the %d in its first: the open calls grow with the backlog", mostLate, span, mostEarly)
	}
	for id, end := range ended {
		if went, ok := sent[id]; !ok || went.Sub(end) > requestWindow {
			t.Errorf("%s, ended at +%s, first went at +%s (%t): not at its window or result, within requestWindow of its end", id, end.Sub(start), went.Sub(start), ok)
		}
	}
}

// A chunk of put-back requests does not leave while another chunk of them is on its way, and the
// put-back requests that wait for it make the window due for nothing meanwhile; once that chunk's
// call ends, a chunk of put-back requests whose window fell due meanwhile goes at once, sooner than
// the window armed for a later request (modelRequests' doc). A chunk's call ends by its timeout as
// a rule, before the window is due for the others: here the rig's clock fires no timeout, and the
// stand-in holds the answer to the first chunk until the row lets it go, 29 s after it left, past
// the window of the request whose report failed beside it.
func TestModelRequestsTakenChunkWaitsForTheOneOnItsWay(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	var mu sync.Mutex
	seen := map[string]bool{}
	// A request's first report fails; a report of a request that went before waits for release.
	r := newModelRequestRig(t, func(w http.ResponseWriter, ids []string, attempt int) {
		mu.Lock()
		again := seen[ids[0]]
		for _, id := range ids {
			seen[id] = true
		}
		mu.Unlock()
		if !again {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		<-release
		_ = json.NewEncoder(w).Encode(claim.ModelRequestsResponse{Kept: ids})
	})
	t.Cleanup(free)
	start := r.clock.Now()
	at := func(d time.Duration) time.Time { return start.Add(d) }
	state := func() (posting int, windows uint64) {
		r.reporter.mu.Lock()
		defer r.reporter.mu.Unlock()
		return r.reporter.posting, r.reporter.windows
	}
	reports := func(n int) [][]string {
		var got [][]string
		for range n {
			var ids []string
			for _, request := range testwait.Receive(t, "a report", r.posts) {
				ids = append(ids, request.ID)
			}
			got = append(got, ids)
		}
		slices.SortFunc(got, func(a, b []string) int { return strings.Compare(a[0], b[0]) })
		return got
	}

	// a's report fails at the result at 0 s, and a is put back.
	r.assistant("a", start)
	r.result()
	r.expectBatch(t, []string{"a"})
	r.awaitAnswer(t)
	// At 1 s a result sends b in a report of its own, which fails, and a again, in a chunk of
	// put-back requests the stand-in holds: b, put back, is due at +16 s, and waits for that chunk.
	r.moveTo(t, at(time.Second))
	r.assistant("b", at(time.Second))
	r.result()
	if got, want := reports(2), [][]string{{"a"}, {"b"}}; !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("the result at +1s sent %q, want %q", got, want)
	}
	testwait.Eventually(t, "b's report to fail while a's chunk is held", func() bool {
		posting, _ := state()
		return posting == 1
	})
	_, windowsBefore := state()
	// c, read at 25 s, arms the window for its own moment, requestDueAfter after its end. Through
	// 30 s no window comes and nothing goes: the window c armed is the only one armed in the wait.
	r.moveTo(t, at(25*time.Second))
	r.assistant("c", at(25*time.Second))
	r.moveTo(t, at(30*time.Second))
	r.noBatch(t)
	if _, windows := state(); windows-windowsBefore != 1 {
		t.Fatalf("in the wait the bridge armed %d windows, want the 1 c armed", windows-windowsBefore)
	}
	// The daemon answers a's chunk at 30 s: the window is armed again at once, for b, and b's chunk
	// goes then, beside c's report.
	free()
	r.awaitAnswer(t)
	r.fireWindow(t, at(30*time.Second))
	if got, want := reports(2), [][]string{{"b"}, {"c"}}; !slices.EqualFunc(got, want, slices.Equal) {
		t.Fatalf("the window at +30s sent %q, want %q", got, want)
	}
}

// A chunk aborted at its timeout (requestReportTimeout) is put back due requestWindow after its
// call ended, not after the flush that sent it (modelRequests' doc). The stand-in takes the first
// report's connection and never answers, and the rig's clock ends that call at its timeout, 10 s
// after the result sent it: no window comes before that end plus requestWindow, 25 s after the
// result, and the request goes again then.
func TestModelRequestsAChunkAbortedAtItsTimeoutIsDueAWindowAfterItsCallEnded(t *testing.T) {
	t.Parallel()
	stalled := make(chan struct{})
	r := newModelRequestRig(t, func(w http.ResponseWriter, ids []string, attempt int) {
		if attempt == 1 {
			<-stalled
		}
		_ = json.NewEncoder(w).Encode(claim.ModelRequestsResponse{Kept: ids})
	})
	t.Cleanup(func() { close(stalled) })
	r.reporter.clock = timeoutClock{r.clock}
	start := r.clock.Now()
	r.assistant("a", start)
	r.result()
	r.expectBatch(t, []string{"a"})
	ended := start.Add(requestReportTimeout)
	r.moveTo(t, ended)
	r.awaitAnswer(t)
	due := ended.Add(requestWindow)
	r.moveTo(t, due.Add(-time.Millisecond))
	r.noBatch(t)
	r.fireWindow(t, due)
	r.expectBatch(t, []string{"a"})
	r.awaitAnswer(t)
}

// exit makes the reporter's send at Claude Code's end (modelRequests.exit) and then its wait for
// every open call (modelRequests.wait), as Run does, and answers a channel closed once that wait
// returns.
func (r *modelRequestRig) exit() <-chan struct{} {
	exited := make(chan struct{})
	go func() {
		r.reporter.exit()
		r.reporter.wait()
		close(exited)
	}()
	return exited
}

// stillExiting holds that the exit has not returned within a short while, since what is open
// keeps it.
func stillExiting(t *testing.T, exited <-chan struct{}, open string) {
	t.Helper()
	select {
	case <-exited:
		t.Fatalf("the exit returned while %s", open)
	case <-time.After(300 * time.Millisecond):
	}
}

// A request whose report failed at a turn's result is put back, due 15 s after that call, and
// Claude Code ends 5 s later: the exit sends it at once, and returns only once that call has ended
// (modelRequests' doc). The stand-in fails the turn's call and holds the exit's until the row lets
// it go.
func TestModelRequestsExitSendsAPutBackRequestAndWaitsForItsCall(t *testing.T) {
	t.Parallel()
	release := make(chan struct{})
	var once sync.Once
	free := func() { once.Do(func() { close(release) }) }
	r := newModelRequestRig(t, func(w http.ResponseWriter, ids []string, attempt int) {
		if attempt == 1 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		<-release
		_ = json.NewEncoder(w).Encode(claim.ModelRequestsResponse{Kept: ids})
	})
	t.Cleanup(free)
	start := r.clock.Now()
	r.assistant("a", start)
	r.result()
	r.expectBatch(t, []string{"a"})
	r.awaitAnswer(t)
	r.moveTo(t, start.Add(5*time.Second))
	exited := r.exit()
	select {
	case <-exited:
		t.Fatal("the exit returned and sent no report, want a sent at once")
	case batch := <-r.posts:
		if len(batch) != 1 || batch[0].ID != "a" {
			t.Fatalf("the exit sent %+v, want a", batch)
		}
	case <-time.After(deadlineWait(t)):
		t.Fatalf("the exit sent no report, %s before the test binary's deadline", deadlineMargin)
	}
	stillExiting(t, exited, "its call was on its way")
	free()
	testwait.Receive(t, "the exit to return once its call ended", exited)
}

// A report a turn's result sent at +0 s is still on its way when Claude Code ends at +4 s with
// nothing pending, against a daemon that takes each report's connection and never answers: the
// exit sends nothing, and returns only once that call ends at its timeout (requestReportTimeout),
// at +10 s on the rig's clock, within requestReportTimeout of the exit. What that call put back is
// never sent (modelRequests' doc).
func TestModelRequestsExitWaitsForAReportOnItsWay(t *testing.T) {
	t.Parallel()
	stalled := make(chan struct{})
	r := newModelRequestRig(t, func(http.ResponseWriter, []string, int) { <-stalled })
	t.Cleanup(func() { close(stalled) })
	r.reporter.clock = timeoutClock{r.clock}
	start := r.clock.Now()
	r.assistant("a", start)
	r.result()
	r.expectBatch(t, []string{"a"})
	r.moveTo(t, start.Add(4*time.Second))
	exited := r.exit()
	stillExiting(t, exited, "the result's report was on its way")
	r.noBatch(t)
	timeout := start.Add(requestReportTimeout)
	r.moveTo(t, timeout.Add(-time.Millisecond))
	stillExiting(t, exited, "the result's report was on its way")
	r.moveTo(t, timeout)
	testwait.Receive(t, "the exit to return once the result's report ended at its timeout", exited)
	r.moveTo(t, timeout.Add(requestWindow+requestLeftDueAfter))
	r.noBatch(t)
}

// Claude Code ends at +20 s while the chunk of put-back requests a window sent at +15 s is on its
// way, with more than a chunk of put-back requests behind it and a fresh request pending, against
// a daemon that fails the turn's send and then takes each report's connection and never answers.
// The exit sends every pending request at once, whatever is on its way, the fresh one and the
// put-back ones each in chunks of at most claim.MaxModelRequests, and returns once every open call
// has ended at its timeout (requestReportTimeout) on the rig's clock, the chunk on its way at +25 s
// and the exit's own at +30 s; nothing is sent after it (modelRequests' doc). An exit whose calls
// waited for one another sends one report and fails the row on the test binary's deadline.
func TestModelRequestsExitSendsEveryPendingRequestAtOnceAndReturnsByItsTimeout(t *testing.T) {
	t.Parallel()
	stalled := make(chan struct{})
	r := newModelRequestRig(t, func(w http.ResponseWriter, _ []string, attempt int) {
		// The turn's three chunks fail; no later report is answered.
		if attempt <= 3 {
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		}
		<-stalled
	})
	t.Cleanup(func() { close(stalled) })
	r.reporter.clock = timeoutClock{r.clock}
	start := r.clock.Now()
	at := func(d time.Duration) time.Time { return start.Add(d) }
	// Each request ends a millisecond after the one before, so the oldest are the first.
	ids := make([]string, 2*claim.MaxModelRequests+50)
	for i := range ids {
		ids[i] = fmt.Sprintf("req-%03d", i)
		r.assistant(ids[i], at(time.Duration(i)*time.Millisecond))
	}
	r.result()
	r.expectChunks(t, ids)
	r.awaitAnswer(t)
	// The window 15 s after those calls ended sends their oldest chunk, which the daemon holds.
	r.fireWindow(t, at(requestWindow))
	r.expectBatch(t, ids[:claim.MaxModelRequests])
	end := at(20 * time.Second)
	r.moveTo(t, end)
	r.assistant("fresh", end)
	exited := r.exit()
	// The fresh request's report, and two of the 250 put-back requests behind the chunk on its way.
	const reports = 3
	var got []string
	for n := range reports {
		select {
		case <-exited:
			t.Fatalf("the exit returned after %d reports, want it to send %d and wait for their calls", n, reports)
		case batch := <-r.posts:
			if len(batch) > claim.MaxModelRequests {
				t.Fatalf("a report has %d IDs, want at most %d", len(batch), claim.MaxModelRequests)
			}
			if len(batch) > 1 && slices.ContainsFunc(batch, func(request claim.ModelRequest) bool { return request.ID == "fresh" }) {
				t.Fatalf("a report has the fresh request among %d put-back ones, want it in a report of its own", len(batch)-1)
			}
			for _, request := range batch {
				got = append(got, request.ID)
			}
		case <-time.After(deadlineWait(t)):
			t.Fatalf("the exit sent %d of %d reports, %s before the test binary's deadline", n, reports, deadlineMargin)
		}
	}
	want := append([]string{"fresh"}, ids[claim.MaxModelRequests:]...)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("the exit's reports have %d IDs, want %d; got %q, want %q", len(got), len(want), got, want)
	}
	// The chunk on its way ends at +25 s and the exit's calls at their timeout, 10 s after it: the
	// exit returns then and no sooner.
	r.moveTo(t, end.Add(requestReportTimeout-time.Millisecond))
	stillExiting(t, exited, "its calls were on their way")
	r.moveTo(t, end.Add(requestReportTimeout))
	testwait.Receive(t, "the exit to return once its calls ended at their timeout", exited)
	// What those calls put back is never sent: no window comes after the exit.
	r.moveTo(t, end.Add(requestReportTimeout+requestLeftDueAfter))
	r.noBatch(t)
}

// Claude Code's end sends once (modelRequests' doc), though Run makes the exit on each turn of its
// loop until it returns: a request whose call made at the first exit failed is put back, and a
// second exit sends nothing again. The stand-in fails every report.
func TestModelRequestsASecondExitSendsNothingAgain(t *testing.T) {
	t.Parallel()
	r := newModelRequestRig(t, func(w http.ResponseWriter, _ []string, _ int) {
		w.WriteHeader(http.StatusServiceUnavailable)
	})
	r.assistant("a", r.clock.Now())
	testwait.Receive(t, "the first exit to return once its call failed", r.exit())
	r.expectBatch(t, []string{"a"})
	r.reporter.mu.Lock()
	pending := slices.Clone(r.reporter.pending)
	r.reporter.mu.Unlock()
	if len(pending) != 1 || pending[0].ID != "a" || !pending[0].taken {
		t.Fatalf("after the first exit the bridge holds %+v, want a put back", pending)
	}
	testwait.Receive(t, "the second exit to return", r.exit())
	r.noBatch(t)
}
