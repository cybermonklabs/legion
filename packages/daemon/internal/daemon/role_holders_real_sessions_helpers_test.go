//go:build e2e

package daemon

import (
	"context"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/workflow"
)

func TestRHRGateHoldsEachHashedTaskClaimAlone(t *testing.T) {
	g := newRHRGatedRuntime(nil)
	prefix := "legion-p-p-1-task-"
	g.holdHashedTasks(prefix)
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	named := claim.Token(prefix + "helper")
	if err := g.wait(ctx, named); err != nil {
		t.Fatalf("the start of the named task claim %s was held: %v", named, err)
	}
	first := claim.Token(prefix + "7f569b224f5a3668621f69bf")
	second := claim.Token(prefix + "0123456789abcdef01234567")
	if g.waitingAt(first) || g.waitingAt(second) {
		t.Fatalf("a start of %s or %s reads as held before either start began", first, second)
	}
	done := map[claim.Token]chan error{}
	for _, token := range []claim.Token{first, second} {
		ended := make(chan error, 1)
		done[token] = ended
		go func() { ended <- g.wait(ctx, token) }()
	}
	if !testwait.Holds(2*time.Second, 10*time.Millisecond, func() bool { return g.waitingAt(first) && g.waitingAt(second) }) {
		t.Fatalf("the starts of %s and %s are not both held", first, second)
	}
	g.let(first)
	if err := <-done[first]; err != nil {
		t.Fatalf("let %s: %v", first, err)
	}
	select {
	case err := <-done[second]:
		t.Fatalf("letting %s go let %s go too (%v)", first, second, err)
	case <-time.After(200 * time.Millisecond):
	}
	if !g.waitingAt(second) {
		t.Fatalf("the start of %s is no longer held", second)
	}
	g.openHashedTasks(prefix)
	if err := <-done[second]; err != nil {
		t.Fatalf("open %s: %v", second, err)
	}
}

func TestRHRReadOfTheSetNeedsItsHoldersList(t *testing.T) {
	for _, body := range []string{`{}`, `{"holders":null}`, `{"holder":[]}`, `[]`} {
		if got, err := rhrDecodeHolders(body); err == nil {
			t.Errorf("%s decoded to %v, want a refusal", body, got)
		}
	}
	got, err := rhrDecodeHolders(`{"holders":[]}`)
	if err != nil || got == nil || len(got) != 0 {
		t.Errorf(`{"holders":[]} decoded to %v (%v), want the empty set`, got, err)
	}
}

func TestRHRReadEndsAtItsBound(t *testing.T) {
	release := make(chan struct{})
	server := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { <-release }))
	defer server.Close()
	defer close(release)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()
	start := time.Now()
	status, body := rhrGet(ctx, &http.Client{}, server.URL, "token")
	if took := time.Since(start); status != 0 || took > 2*time.Second {
		t.Fatalf("a read of a server that never answers returned %d (%s) after %s, want no status within 2s", status, body, took)
	}
}

func TestRHRNoTaskDecisionIsOfTheReadyLaunch(t *testing.T) {
	line := func(launch float64) loggedRecord {
		return loggedRecord{Message: workflow.ReadyNoTaskLine, Attrs: map[string]any{
			"issue": "RR-1", "role": string(claim.RolePlanner), "reason": workflow.ReadyNoTaskTaskSynchronized, "launch": launch,
		}}
	}
	if !rhrNoTaskDecision(line(3), "RR-1", 3) {
		t.Error("launch 3's own no-task decision is not credited to it")
	}
	if rhrNoTaskDecision(line(2), "RR-1", 3) {
		t.Error("launch 2's no-task decision is credited to launch 3")
	}
}

func TestRHRReadyQueuedNeedsTheQueueInsideTheReady(t *testing.T) {
	const token = claim.Token("legion-p-p-1-task-7f569b224f5a3668621f69bf")
	starting := rhrWrite{what: "claim", token: string(token), state: "starting", session: "s"}
	ready := rhrWrite{what: "claim", token: string(token), state: "ready", session: "s"}
	queue := rhrWrite{what: "queue"}
	other := rhrWrite{what: "claim", token: "legion-p-p-1-planner", state: "ready", session: "p"}
	rewrite := rhrWrite{what: "write", token: "legion-p-p-1-planner", state: "ready", session: "p"}
	for _, c := range []struct {
		name   string
		events []rhrWrite
		want   bool
	}{
		{"the ready queues before it is written", []rhrWrite{starting, queue, ready}, true},
		{"the queue comes after the ready", []rhrWrite{starting, ready, queue}, false},
		{"the queue comes before the claim's last write before its ready", []rhrWrite{queue, starting, ready}, false},
		{"another claim of the issue writes inside the ready", []rhrWrite{starting, queue, other, ready}, false},
		{"another claim of the issue writes after the ready", []rhrWrite{starting, queue, ready, other}, false},
		{"another claim of the issue is written with no move inside the ready, after its queue", []rhrWrite{starting, queue, rewrite, ready}, false},
		{"another claim of the issue is written with no move inside the ready, before its queue", []rhrWrite{starting, rewrite, queue, ready}, true},
		{"another claim of the issue is written with no move after the ready", []rhrWrite{starting, queue, ready, rewrite}, true},
		{"the claim never readies", []rhrWrite{starting, queue}, false},
	} {
		queued, window, later := rhrReadyQueued(c.events, token)
		if got := queued && len(later) == 0; got != c.want {
			t.Errorf("%s: %v reads as %t (window %v, other writes %v), want %t", c.name, c.events, got, window, later, c.want)
		}
	}
}

func TestRHRTwoReadsMatchOnEachField(t *testing.T) {
	at := time.Date(2026, 12, 30, 2, 0, 0, 0, time.UTC)
	read := rhrHolder{Role: "planner", Session: "s", Claim: "legion-p-p-1-planner", WorksStep: true, RecordedAt: at}
	if !rhrSameRead([]rhrHolder{read}, []rhrHolder{read}) {
		t.Fatalf("a read is not the same as itself: %v", read)
	}
	for name, change := range map[string]func(*rhrHolder){
		"role":        func(h *rhrHolder) { h.Role = "tester" },
		"session":     func(h *rhrHolder) { h.Session = "t" },
		"claim":       func(h *rhrHolder) { h.Claim = "legion-p-p-1-task-7f569b224f5a3668621f69bf" },
		"works_step":  func(h *rhrHolder) { h.WorksStep = false },
		"recorded_at": func(h *rhrHolder) { h.RecordedAt = at.Add(time.Second) },
	} {
		again := read
		change(&again)
		if rhrSameRead([]rhrHolder{read}, []rhrHolder{again}) {
			t.Errorf("two reads that differ in %s read as the same: %v and %v", name, read, again)
		}
	}
}

func TestRHRWaitEndsAtItsBound(t *testing.T) {
	if !rhrHoldsBy(time.Second, 10*time.Millisecond, func() bool { return true }) {
		t.Fatal("a condition met at once is not met within its bound")
	}
	if rhrHoldsBy(100*time.Millisecond, 10*time.Millisecond, func() bool {
		time.Sleep(300 * time.Millisecond)
		return true
	}) {
		t.Error("a condition whose read ends after the bound reads as met within it")
	}
}
