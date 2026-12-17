//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type rankExchange struct {
	status int
	body   []byte
}

type rankGate struct {
	arrived   chan rankExchange
	release   chan struct{}
	completed chan error
	snapshot  rankExchange
	once      sync.Once
	// skip is how many rank answers pass before the one this gate holds.
	skip int
}

func (g *rankGate) open() { g.once.Do(func() { close(g.release) }) }

// rankProxy forwards Dispatch calls unchanged, except for a one-shot answer hold or an explicit
// refusal of the rank route. A held answer already contains the server's snapshot.
type rankProxy struct {
	url    string
	mu     sync.Mutex
	next   *rankGate
	refuse bool
	rank   []rankExchange
}

func newRankProxy(t *testing.T, base string, decorate func(*http.Request)) *rankProxy {
	upstream, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	p := &rankProxy{}
	proxy := &httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) {
		req.SetURL(upstream)
		if decorate != nil {
			decorate(req.Out)
		}
	}}
	proxy.ModifyResponse = func(resp *http.Response) error {
		if !rankRequest(resp.Request) {
			return nil
		}
		body, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if err != nil {
			return err
		}
		answer := rankExchange{resp.StatusCode, body}
		p.mu.Lock()
		gate := p.next
		if gate != nil && gate.skip > 0 {
			gate.skip--
			gate = nil
		} else {
			p.next = nil
		}
		p.mu.Unlock()
		if gate != nil {
			gate.arrived <- answer
			select {
			case <-gate.release:
				if err := resp.Request.Context().Err(); err != nil {
					gate.completed <- err
					return err
				}
				gate.completed <- nil
			case <-resp.Request.Context().Done():
				err := resp.Request.Context().Err()
				gate.completed <- err
				return err
			}
		}
		resp.Body = io.NopCloser(bytes.NewReader(body))
		p.mu.Lock()
		p.rank = append(p.rank, answer)
		p.mu.Unlock()
		return nil
	}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		p.mu.Lock()
		refused := p.refuse && rankRequest(r)
		if refused {
			p.rank = append(p.rank, rankExchange{http.StatusServiceUnavailable, []byte(rankFixtureRefusal)})
		}
		p.mu.Unlock()
		if refused {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, rankFixtureRefusal)
			return
		}
		proxy.ServeHTTP(w, r)
	}))
	p.url = server.URL
	t.Cleanup(server.Close)
	return p
}

const rankFixtureRefusal = `{"code":"RANK_FIXTURE","error":"proof refuses this decision"}`

func rankRequest(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/api/v1/projects/") && strings.HasSuffix(r.URL.Path, "/delivery-rank")
}

func (p *rankProxy) exchanges() []rankExchange {
	p.mu.Lock()
	defer p.mu.Unlock()
	return slices.Clone(p.rank)
}

func (p *rankProxy) refusing(value bool) { p.mu.Lock(); defer p.mu.Unlock(); p.refuse = value }

func (p *rankProxy) hold(t *testing.T) *rankGate {
	t.Helper()
	return p.holdAfter(t, 0)
}

// holdAfter arms a hold that lets skip rank answers pass and holds the next.
func (p *rankProxy) holdAfter(t *testing.T, skip int) *rankGate {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.next != nil {
		t.Fatal("a rank answer hold is already armed")
	}
	g := &rankGate{arrived: make(chan rankExchange, 1), release: make(chan struct{}), completed: make(chan error, 1), skip: skip}
	p.next = g
	t.Cleanup(g.open)
	return g
}

// openLive refuses a proof in which the held request timed out before the answer was released.
func (g *rankGate) openLive(t *testing.T) {
	t.Helper()
	g.open()
	select {
	case err := <-g.completed:
		if err != nil {
			t.Fatalf("held rank request ended before its answer was released: %v", err)
		}
	case <-time.After(testwait.Bounded(t, 5*time.Second, time.Second)):
		t.Fatal("the held rank response did not resume")
	}
}

func (p *deliveryRankProof) snapshot(g *rankGate, expected ...string) rankExchange {
	p.t.Helper()
	var answer rankExchange
	select {
	case answer = <-g.arrived:
	case <-time.After(testwait.Bounded(p.t, 15*time.Second, 5*time.Second)):
		p.t.Fatal("no Dispatch rank answer reached the proxy's hold")
	}
	p.note("proxy holds Dispatch's completed HTTP %d rank answer: %s", answer.status, answer.body)
	if answer.status != http.StatusOK {
		p.t.Fatalf("held rank reply: HTTP %d %s", answer.status, answer.body)
	}
	var wire struct {
		Bands []struct {
			Starting []string `json:"starting"`
			Returned []string `json:"returned"`
		} `json:"bands"`
	}
	if err := json.Unmarshal(answer.body, &wire); err != nil {
		p.t.Fatal(err)
	}
	var actual []string
	for _, band := range wire.Bands {
		actual = append(actual, band.Returned...)
		actual = append(actual, band.Starting...)
	}
	if !slices.Equal(expected, actual) {
		p.t.Fatalf("held snapshot order %v, want %v", actual, expected)
	}
	g.snapshot = answer
	return answer
}

func (r *rankProject) putGates(steps ...string) {
	dispatchCallAs(r.t, r.baseURL, http.MethodPut, "/api/v1/projects/"+r.cfg.Project+"/gated-steps", map[string]any{"steps": append([]string{}, steps...)}, nil, asPerson)
	r.board.note("PUT gated-steps for %s: %v", r.cfg.Project, steps)
}

func (p *deliveryRankProof) ownEvent() {
	board := p.board()
	a, b := board.project("A", rankPriority, 1), board.project("B", rankPriority, 1)
	a.boot()
	b.boot()
	ha, hb := a.putHolder("Alpha occupant"), b.putHolder("Beta occupant")
	n1, n2 := a.file("First Alpha place", 2, nil), a.file("First Alpha priority", 1, nil)
	m1, m2 := b.file("First Beta place", 2, nil), b.file("First Beta priority", 1, nil)
	a.todo(n1, n2)
	b.todo(m1, m2)
	before := a.line(rankPriority, n2, n1)
	reason := before.Issues[n2.Key].WaitingLine.Reason
	if !strings.Contains(reason, "at P1") {
		p.t.Fatalf("priority_first reason %q does not name a priority band", reason)
	}
	p.note("%s's reason before the event: %q", n2.Key, reason)
	b.line(rankPriority, m2, m1)
	a.setOrder(rankBoard)
	a.putGates("criteria")
	after := a.line(rankBoard, n1, n2)
	if !slices.Equal(holders(after), []string{ha.Key}) {
		p.t.Fatalf("A freed a slot before reading the new line: %v", holders(after))
	}
	for _, issue := range []scratchIssue{n1, n2} {
		line := after.Issues[issue.Key].WaitingLine
		if line == nil || line.Priority != nil || slices.ContainsFunc([]string{"at P0", "at P1", "at P2", "at P3", "with no priority", "has no priority"}, func(band string) bool {
			return strings.Contains(line.Reason, band)
		}) {
			p.t.Fatalf("board rank alone reason for %s has a priority band: %+v", issue.Key, line)
		}
		p.note("%s's reason after the event (no restart): %q", issue.Key, line.Reason)
	}
	a.free(ha, "backlog")
	a.newWinner(n1)
	b.free(hb, "backlog")
	b.newWinner(m2)
	b.line(rankPriority, m1)
}

func (p *deliveryRankProof) lenderEvent() {
	board := p.board()
	a, q := board.project("A", rankPriority, 1), board.project("Q", rankPriority, 1)
	a.boot()
	q.boot()
	a.putHolder("Occupied capacity")
	// E is P2: equal P1 ranks from different projects are incomparable and the
	// own-rank tiebreak would then put E first even before the setting changes.
	e, d := a.file("Independent earlier place", 2, nil), a.file("Borrowing later place", 2, nil)
	lender := q.file("Foreign rank lender", 1, map[string]any{"blocked_by": []string{d.Key}})
	q.todo(lender)
	a.todo(d, e)
	before := a.line(rankPriority, d, e)
	if band := before.Issues[d.Key].WaitingLine.Priority; band == nil || record.Priority(*band) != record.P1 {
		p.t.Fatalf("%s did not borrow P1 from %s", d.Key, lender.Key)
	}
	p.waitProjectSubject(workflowJetStream(p.t, p.broker), a, q.cfg.Project)
	q.setOrder(rankBoard)
	q.putGates("criteria")
	after := a.line(rankPriority, e, d)
	for _, candidate := range []scratchIssue{e, d} {
		if band := after.Issues[candidate.Key].WaitingLine.Priority; band == nil || record.Priority(*band) != record.P2 {
			p.t.Fatalf("%s did not stand in P2 after Q stopped lending priority", candidate.Key)
		}
	}
}

// lenderDuringRead is c-event's lender step with Q's setting changed while the first read that
// names Q's setting is out. The answer is held while Q's project.updated goes onto the stream and
// an unrelated issue event moves A's durable past it. A takes the held answer only then,
// so A must read again and put E first, as the lender step does.
func (p *deliveryRankProof) lenderDuringRead() {
	board := p.board()
	a, q := board.project("A", rankPriority, 1), board.project("Q", rankPriority, 1)
	proxy := newRankProxy(p.t, board.server.base, nil)
	a.cfg.DispatchURL = proxy.url
	a.boot()
	q.boot()
	a.putHolder("Occupied capacity")
	e, d := a.file("Independent earlier place", 2, nil), a.file("Borrowing later place", 2, nil)
	a.todo(d, e)
	a.line(rankPriority, e, d)
	held := proxy.hold(p.t)
	// The new link makes A read again, and that read is the first that names Q's setting.
	q.file("Foreign rank lender", 1, map[string]any{"blocked_by": []string{d.Key}})
	p.snapshot(held, d.Key, e.Key)
	q.setOrder(rankBoard)
	q.putGates("criteria")
	q.file("Cursor filler", 3, nil)
	js := workflowJetStream(p.t, p.broker)
	stream, err := js.Stream(p.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		p.t.Fatal(err)
	}
	subject := "notifications.dispatch.project." + q.cfg.Project + ".project.updated"
	event, err := stream.GetLastMsgForSubject(p.t.Context(), subject)
	if err != nil {
		p.t.Fatalf("%s is not on the stream: %v", subject, err)
	}
	info, err := stream.Info(p.t.Context())
	if err != nil {
		p.t.Fatal(err)
	}
	last := info.State.LastSeq
	consumer, err := js.Consumer(p.t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+a.cfg.Project+"-dispatch")
	if err != nil {
		p.t.Fatal(err)
	}
	testwait.WithinPolling(p.t, 15*time.Second, 50*time.Millisecond, "A's durable to acknowledge the stream's last sequence", func() bool {
		ci, err := consumer.Info(p.t.Context())
		return err == nil && ci.AckFloor.Stream >= last
	})
	p.note("Q's project.updated is stream sequence %d; A's durable acknowledged through %d before the held answer went", event.Sequence, last)
	released := time.Now()
	held.open()
	after := a.line(rankPriority, e, d)
	elapsed := time.Since(released)
	if elapsed > 10*time.Second {
		p.t.Fatalf("rank line took %v after release, want at most 10s: %s", elapsed, rankStateText(after))
	}
	p.note("%s first %v after release, %s", e.Key, elapsed, rankStateText(after))
	for _, candidate := range []scratchIssue{e, d} {
		if band := after.Issues[candidate.Key].WaitingLine.Priority; band == nil || record.Priority(*band) != record.P2 {
			p.t.Fatalf("%s did not stand in P2 after Q stopped lending priority", candidate.Key)
		}
	}
}

func (p *deliveryRankProof) unreadBoards(cap int) (*rankProject, *rankProject, *rankProxy) {
	board := p.board()
	a, b := board.project("A", rankBoard, cap), board.project("B", rankBoard, 1)
	proxy := newRankProxy(p.t, board.server.base, nil)
	a.cfg.DispatchURL = proxy.url
	return a, b, proxy
}

func (r *rankProject) putWorkerHolder(title string) scratchIssue {
	working := r.file(title, 2, nil)
	grant := r.admit(working.Key)
	r.registerGate(working.Key, working.PrimaryArtifactID, grant)
	r.approve(working.PrimaryArtifactID)
	r.workerTask(working, claim.RolePlanner, phase.Planning)
	return working
}

// A refused read keeps the decision read before it, which still orders the line: the slot that
// frees during the refusal goes to that decision's first issue, the refusal stays the unread
// reason, and the next issue waits. Once Dispatch answers again, the daemon takes the fresh read.
func (p *deliveryRankProof) refusal() {
	a, b, proxy := p.unreadBoards(2)
	a.boot()
	b.boot()
	working := a.putWorkerHolder("Continuing worker")
	other := a.file("Slot about to free", 2, nil)
	a.todo(other)
	a.newWinner(other, working.Key)
	bh := b.putHolder("Beta holder")
	n1, n2 := a.file("First Alpha candidate", 2, nil), a.file("Second Alpha candidate", 2, nil)
	m := b.file("Only Beta candidate", 2, nil)
	a.todo(n1, n2)
	b.todo(m)
	a.line(rankBoard, n1, n2)
	b.line(rankBoard, m)
	proxy.refusing(true)
	a.before(n1.Key, other.Key)
	a.wait("rank read refused with HTTP 503", func(s api.State) bool {
		return s.Admission.Rank != nil && s.Admission.Rank.Unread != nil && strings.Contains(s.Admission.Rank.Unread.Reason, "RANK_FIXTURE")
	})
	if !slices.ContainsFunc(proxy.exchanges(), func(answer rankExchange) bool {
		return answer.status == http.StatusServiceUnavailable
	}) {
		p.t.Fatal("the proxy did not answer a rank read with HTTP 503")
	}
	p.checkUncountedSlots(a)
	a.free(other, "backlog")
	b.free(bh, "backlog")
	b.newWinner(m)
	started := []string{working.Key, n1.Key}
	slices.Sort(started)
	a.wait("free slot after refusal taken by the kept decision's first issue, the refusal still unread", func(s api.State) bool {
		return slices.Equal(holders(s), started) && s.Issues[working.Key].Phase == phase.Planning &&
			s.Admission.Rank != nil && s.Admission.Rank.Unread != nil && strings.Contains(s.Admission.Rank.Unread.Reason, "RANK_FIXTURE") &&
			slices.Contains(s.Admission.Waiting, n2.Key)
	})
	proxy.refusing(false)
	p.note("stopped refusing Alpha's rank read")
	a.wait("the fresh read taken after the refusal, the slots unchanged", func(s api.State) bool {
		return slices.Equal(holders(s), started) && s.Admission.Rank != nil && s.Admission.Rank.Unread == nil &&
			slices.Contains(s.Admission.Waiting, n2.Key)
	})
	a.newWinner(n1, working.Key)
}

// The returned decision must survive a title-only event while its response is in flight: the
// daemon takes it with no unread state and starts the issue it ranks first.
// A second response is held so a retry cannot conceal a rejected first decision.
func (p *deliveryRankProof) unrelatedDuringRead() {
	a, _, proxy := p.unreadBoards(1)
	a.boot()
	holder := a.putWorkerHolder("Slot holder")
	first, second := a.file("First waiting issue", 2, nil), a.file("Second waiting issue", 2, nil)
	held := p.holdForNewLine(a, proxy, holder, func() { a.todo(first, second) }, 0, first.Key, second.Key)
	retry := proxy.hold(p.t)
	original := p.rankDecision(held.snapshot).ReadAt
	changed := a.patch(first.Key, asPerson, map[string]any{"title": "First waiting issue renamed"})
	a.waitIssueAppliedWithin(changed, 5*time.Second)
	held.openLive(p.t)
	if !testwait.Holds(5*time.Second, 25*time.Millisecond, func() bool {
		state := a.d.state()
		return state.Admission.Rank != nil && state.Admission.Rank.Unread == nil &&
			state.Admission.Rank.ReadAt != nil && state.Admission.Rank.ReadAt.Equal(original) &&
			slices.Contains(holders(state), first.Key)
	}) {
		p.t.Fatalf("unrelated invalidation assertion: the original answer did not admit the issue: %s", rankStateText(a.d.state()))
	}
	retry.open()
	a.newWinner(first)
}

// dispatchWithoutRankRevisions is main at 7a913c8d (#8570), the last main this change merged whose
// Dispatch writes no rank_revision: legacyDuringRead's older Dispatch. It must hold #8570's edit
// of migration 20261105121325_text_trees, since a Dispatch built before that edit refuses the
// database this change's Dispatch created ("migrations refused, none applied").
const dispatchWithoutRankRevisions = "7a913c8d36643612665aa5bfd7969b87892a30bb"

// An old Dispatch event lacks a revision. It must fence the answer by the legacy sequence: the
// daemon keeps that answer with the change as its unread reason, starts the issue it ranks, and
// reads again.
func (p *deliveryRankProof) legacyDuringRead() {
	p.buildBaseAt(dispatchWithoutRankRevisions)
	board := p.board()
	a := board.project("A", rankBoard, 1)
	proxy := newRankProxy(p.t, board.server.base, nil)
	a.cfg.DispatchURL = proxy.url
	a.boot()
	holder := a.putWorkerHolder("Slot holder")
	first := a.file("Waiting issue", 2, nil)
	// The old process starts before the answer is held, so its boot does not outlast the
	// daemon's request deadline. It shares the first server's signing key, as a rollout does.
	key, err := os.ReadFile(filepath.Join(board.server.home, ".local", "share", "dispatch", "signing-key"))
	if err != nil {
		p.t.Fatalf("read the first Dispatch process's signing key: %v", err)
	}
	old := newScratchDispatch(p.t, p.baseRoot, p.baseDispatch, board.server.database, p.t.TempDir())
	old.natsURL, old.log = p.broker, p.dispatchLog
	old.env = append(old.env, "DISPATCH_SIGNING_KEY="+strings.TrimSpace(string(key)))
	old.start()
	p.t.Cleanup(func() { old.stop() })
	held := p.holdForNewLine(a, proxy, holder, func() { a.todo(first) }, 0, first.Key)
	retry := proxy.hold(p.t)
	currentURL := a.baseURL
	a.baseURL = old.base
	changed := a.patch(first.Key, asPerson, map[string]any{"title": "Renamed by old Dispatch"})
	a.baseURL = currentURL
	a.waitIssueApplied(changed)
	var payload []byte
	if err := board.pool.QueryRow(p.t.Context(), `select payload from events where issue_key = $1 and seq = $2`, first.Key, changed.LastSeq).Scan(&payload); err != nil {
		p.t.Fatal(err)
	}
	var event map[string]json.RawMessage
	if err := json.Unmarshal(payload, &event); err != nil {
		p.t.Fatal(err)
	}
	if _, found := event["rank_revision"]; found {
		p.t.Fatalf("old Dispatch's event unexpectedly carries a rank revision: %s", payload)
	}
	held.openLive(p.t)
	testwait.WithinPolling(p.t, 5*time.Second, 25*time.Millisecond, "the fenced answer to reach the rank state", func() bool {
		state := a.d.state()
		return state.Admission.Rank != nil && state.Admission.Rank.Unread != nil &&
			strings.Contains(state.Admission.Rank.Unread.Reason, first.Key)
	})
	fenced := a.wait("the fenced answer kept, its issue started and another read asked", func(s api.State) bool {
		return slices.Equal(holders(s), []string{first.Key}) && s.Admission.Rank != nil && s.Admission.Rank.Unread != nil
	})
	p.note("the answer read before the old process's event is kept, unread %q, and started %s",
		fenced.Admission.Rank.Unread.Reason, first.Key)
	select {
	case <-retry.arrived:
	case <-time.After(testwait.Bounded(p.t, 5*time.Second, time.Second)):
		p.t.Fatal("legacy invalidation assertion: the fenced answer asked for no further read")
	}
	retry.open()
	a.newWinner(first)
}

// The priority source and the intermediate ancestor of a foreign lender are part of the read, so
// the grandparent's priority fences the answer: the daemon keeps it with that change as its
// unread reason, starts the issue it ranks first, and reads again for the new order.
func (p *deliveryRankProof) ancestorDuringRead() {
	board := p.board()
	a, foreign := board.project("A", rankPriority, 1), board.project("Q", rankPriority, 1)
	proxy := newRankProxy(p.t, board.server.base, nil)
	a.cfg.DispatchURL = proxy.url
	a.boot()
	holder := a.putWorkerHolder("Slot holder")
	first, second := a.file("Earlier waiting issue", 2, nil), a.file("Later waiting issue", 2, nil)
	grand := foreign.file("Priority grandparent", 3, nil)
	parent := foreign.create(asSession, "Priority parent", map[string]any{"parent": grand.Key, "force": true})
	foreign.create(asSession, "Priority lender", map[string]any{"parent": parent.Key, "blocked_by": []string{second.Key}, "force": true})
	// The line's first answered read names Q, which the reader does not hear yet, so the reader
	// drops it and reads again once it hears Q (fetchWatchedDeliveryRank); the hold takes that read.
	held := p.holdForNewLine(a, proxy, holder, func() { a.todo(first, second) }, 1, first.Key, second.Key)
	retry := proxy.hold(p.t)
	changed := foreign.patch(grand.Key, asPerson, map[string]any{"priority": 0})
	var eventID string
	if err := board.pool.QueryRow(p.t.Context(), `select id::text from events where issue_key = $1 and seq = $2`, grand.Key, changed.LastSeq).Scan(&eventID); err != nil {
		p.t.Fatalf("read the grandparent event at sequence %d: %v", changed.LastSeq, err)
	}
	js := workflowJetStream(p.t, p.broker)
	stream, err := js.Stream(p.t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		p.t.Fatal(err)
	}
	subject := "notifications.dispatch.issue." + grand.Key + ".issue.updated"
	var streamSequence uint64
	testwait.WithinPolling(p.t, 5*time.Second, 25*time.Millisecond, "the specific grandparent event to reach the stream", func() bool {
		message, err := stream.GetLastMsgForSubject(p.t.Context(), subject)
		if err != nil {
			return false
		}
		var envelope struct {
			SourceEventID string `json:"source_event_id"`
		}
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			p.t.Fatalf("decode the grandparent event: %v", err)
		}
		if envelope.SourceEventID != eventID {
			return false
		}
		streamSequence = message.Sequence
		return true
	})
	consumer, err := js.Consumer(p.t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+a.cfg.Project+"-dispatch")
	if err != nil {
		p.t.Fatal(err)
	}
	testwait.WithinPolling(p.t, 5*time.Second, 25*time.Millisecond, "the specific grandparent event to be acknowledged", func() bool {
		info, err := consumer.Info(p.t.Context())
		return err == nil && info.AckFloor.Stream >= streamSequence
	})
	held.openLive(p.t)
	testwait.WithinPolling(p.t, 5*time.Second, 25*time.Millisecond, "the fenced answer to reach the rank state", func() bool {
		state := a.d.state()
		return state.Admission.Rank != nil && state.Admission.Rank.Unread != nil &&
			strings.Contains(state.Admission.Rank.Unread.Reason, grand.Key)
	})
	fenced := a.wait("the fenced answer kept and its first issue started", func(s api.State) bool {
		return slices.Equal(holders(s), []string{first.Key}) && s.Admission.Rank != nil && s.Admission.Rank.Unread != nil
	})
	p.note("the answer read before %s changed priority is kept, unread %q, and started %s",
		grand.Key, fenced.Admission.Rank.Unread.Reason, first.Key)
	select {
	case <-retry.arrived:
	case <-time.After(testwait.Bounded(p.t, 5*time.Second, time.Second)):
		p.t.Fatal("grandparent invalidation assertion: the fenced answer asked for no further read")
	}
	retry.open()
	// The reread ranks what still waits by the grandparent's new priority, and the slot the first
	// issue holds goes to it next.
	a.line(rankPriority, second)
	a.free(first, "backlog")
	a.newWinner(second)
}

// A board move while the answer is in flight fences it: the daemon keeps it with the move as its
// unread reason, starts the issue it ranks first, and the reread ranks the line the move left.
func (p *deliveryRankProof) moveDuringRead() {
	a, b, proxy := p.unreadBoards(1)
	a.boot()
	b.boot()
	holder := a.putWorkerHolder("Slot holder")
	b.putHolder("Beta slot holder")
	n1, n2 := a.file("Earlier board place", 2, nil), a.file("Later board place", 2, nil)
	m := b.file("Beta line member", 2, nil)
	b.todo(m)
	b.line(rankBoard, m)
	held := p.holdForNewLine(a, proxy, holder, func() { a.todo(n1, n2) }, 0, n1.Key, n2.Key)
	retry := proxy.hold(p.t)
	moved := a.before(n2.Key, n1.Key)
	a.waitIssueApplied(moved)
	held.open()
	p.note("released the pre-move answer after Alpha recorded %s at sequence %d", n2.Key, moved.LastSeq)
	fenced := a.wait("the pre-move answer kept and its first issue started", func(s api.State) bool {
		return slices.Equal(holders(s), []string{n1.Key}) && s.Admission.Rank != nil && s.Admission.Rank.Unread != nil
	})
	p.note("the pre-move answer is kept, unread %q, and started %s", fenced.Admission.Rank.Unread.Reason, n1.Key)
	select {
	case <-retry.arrived:
	case <-time.After(testwait.Bounded(p.t, 5*time.Second, time.Second)):
		p.t.Fatal("move assertion: the fenced answer asked for no further read")
	}
	retry.open()
	a.line(rankBoard, n2)
	a.free(n1, "backlog")
	a.newWinner(n2)
}

// waitIssueApplied waits for the daemon to commit the issue fact from Dispatch.
func (r *rankProject) waitIssueApplied(issue scratchIssue) {
	r.t.Helper()
	r.waitIssueAppliedWithin(issue, 10*time.Second)
}

func (r *rankProject) waitIssueAppliedWithin(issue scratchIssue, bound time.Duration) {
	r.t.Helper()
	testwait.WithinPolling(r.t, bound, 50*time.Millisecond, "the Dispatch fact for "+issue.Key+" to commit", func() bool {
		seq, err := store.ReadOnly(r.t.Context(), r.pool, "read the applied Dispatch sequence", func(ctx context.Context, tx pgx.Tx) (int64, error) {
			return record.NewStore().DispatchIssueApplied(ctx, tx, issue.Key)
		})
		if err != nil {
			r.t.Fatal(err)
		}
		return seq >= issue.LastSeq
	})
}

// Work that comes back while the answer is in flight continues: a run the daemon started takes
// its row back with no rank read, while the new runs wait for a decision that ranks them. The
// pre-move answer, once released, still ranks them, so it starts the first it ranks in the
// capacity the return left, and the reread ranks the line the move left.
func (p *deliveryRankProof) returnDuringRead() {
	a, b, proxy := p.unreadBoards(2)
	returned := a.file("Returned work", 2, nil)
	a.seedTree(returned, phase.Accepting)
	a.boot()
	b.boot()
	holder := a.putWorkerHolder("Occupied slot")
	b.putHolder("Beta occupant")
	before := a.slot(returned, holder.Key)
	slot, permit := *before.Issues[returned.Key].Slot, a.runPermit(returned.Key)
	n1, n2 := a.file("Earlier new work", 2, nil), a.file("Later new work", 2, nil)
	m := b.file("Beta pending start", 2, nil)
	a.before(n2.Key, returned.Key)
	a.before(n1.Key, n2.Key)
	b.todo(m)
	b.line(rankBoard, m)

	// As holdForNewLine does, the holder's row is freed while the line is empty, and the answer
	// held is the one the new runs ask for; here the permitted return keeps its row throughout.
	a.free(holder, "backlog")
	a.wait("the freed slot with an empty line", func(s api.State) bool {
		return slices.Equal(holders(s), []string{returned.Key}) && len(s.Admission.Waiting) == 0 &&
			s.Admission.Rank != nil && s.Admission.Rank.Unread == nil
	})
	proxy.refusing(true)
	a.todo(n1, n2)
	a.wait("the new runs waiting, their reads refused, beside the permitted return", func(s api.State) bool {
		return slices.Equal(holders(s), []string{returned.Key}) && s.Admission.Rank != nil && s.Admission.Rank.Unread != nil &&
			strings.Contains(s.Admission.Rank.Unread.Reason, "RANK_FIXTURE") &&
			slices.Contains(s.Admission.Waiting, n1.Key) && slices.Contains(s.Admission.Waiting, n2.Key)
	})
	held := proxy.holdAfter(p.t, 0)
	proxy.refusing(false)
	answer := p.rankDecision(p.snapshot(held, n1.Key, n2.Key))
	if len(answer.Holders) != 1 || answer.Holders[0].Issue != returned.Key {
		p.t.Fatalf("held decision names holders %+v, want only the permitted return %s", answer.Holders, returned.Key)
	}
	retry := proxy.hold(p.t)
	moved := a.before(n2.Key, n1.Key)
	a.waitIssueApplied(moved)
	a.sendBack(returned)
	a.returnedWinner(returned)
	a.sameRun(returned.Key, slot, permit)
	a.noNewStart(n1)
	a.noNewStart(n2)

	held.open()
	p.note("released the pre-move answer after %s took its row back", returned.Key)
	started := []string{returned.Key, n1.Key}
	slices.Sort(started)
	a.wait("the pre-move answer kept and its first issue started beside the permitted return", func(s api.State) bool {
		return slices.Equal(holders(s), started) && s.Admission.Rank != nil && s.Admission.Rank.Unread != nil
	})
	a.sameRun(returned.Key, slot, permit)
	a.noNewStart(n2)
	select {
	case <-retry.arrived:
	case <-time.After(testwait.Bounded(p.t, 5*time.Second, time.Second)):
		p.t.Fatal("return assertion: the fenced answer asked for no further read")
	}
	retry.open()
	a.line(rankBoard, n2)
	a.free(n1, "backlog")
	a.newWinner(n2, returned.Key)
}

// holdForNewLine frees the holder's slot while the line is empty, then holds the answer to the
// read that the issues joining the line ask for, after skip answered reads pass. Each issue joins
// with a Dispatch write of its own, and a read that answered for the first alone would start it,
// so the proxy refuses every read until all of them wait; the stored decision ranks none of them
// (record.LineFacts.RankRanked), so none starts while the reads are refused or the answer is held,
// and the slot stands free. The held answer lists no holder, so the freeing is no part of what
// makes it stale.
func (p *deliveryRankProof) holdForNewLine(a *rankProject, proxy *rankProxy, holder scratchIssue, join func(), skip int, order ...string) *rankGate {
	p.t.Helper()
	a.free(holder, "backlog")
	a.wait("the freed slot with an empty line", func(s api.State) bool {
		return len(holders(s)) == 0 && len(s.Admission.Waiting) == 0 && s.Admission.Rank != nil && s.Admission.Rank.Unread == nil
	})
	proxy.refusing(true)
	join()
	a.wait("the issues new to the line waiting, their reads refused, with the slot free", func(s api.State) bool {
		if len(holders(s)) != 0 || s.Admission.Rank == nil || s.Admission.Rank.Unread == nil ||
			!strings.Contains(s.Admission.Rank.Unread.Reason, "RANK_FIXTURE") {
			return false
		}
		for _, key := range order {
			if !slices.Contains(s.Admission.Waiting, key) {
				return false
			}
		}
		return true
	})
	held := proxy.holdAfter(p.t, skip)
	proxy.refusing(false)
	answer := p.rankDecision(p.snapshot(held, order...))
	if len(answer.Holders) != 0 {
		p.t.Fatalf("held answer lists holders %+v, want none after freeing %s", answer.Holders, holder.Key)
	}
	if answer.Revisions == nil {
		p.t.Fatal("held answer carries no rank revisions")
	}
	a.wait("the issues new to the line waiting for the held answer with the slot free", func(s api.State) bool {
		if len(holders(s)) != 0 || s.Admission.Rank == nil || s.Admission.Rank.Unread == nil {
			return false
		}
		for _, key := range order {
			if !slices.Contains(s.Admission.Waiting, key) {
				return false
			}
		}
		return true
	})
	return held
}

// oldDispatch runs this daemon against the real Dispatch before the reader release.
// Its missing route is an unread shared rank, never permission to use a local ordering.
func (p *deliveryRankProof) oldDispatch() {
	board := p.oldBoard()
	a := board.project("A", rankPriority, 1)
	a.boot()
	newRoot := a.file("Old server cannot rank", 2, nil)
	a.todo(newRoot)
	status, body := dispatchAnswerWith(p.t, a.baseURL, http.MethodPost, "/api/v1/projects/"+a.cfg.Project+"/delivery-rank", rankRequestBody(newRoot.Key), bearing(board.server.token))
	p.note("base Dispatch's rank endpoint: HTTP %d %s", status, body)
	if status != http.StatusNotFound {
		p.t.Fatalf("base Dispatch has a delivery-rank route: HTTP %d", status)
	}
	a.wait("the missing shared rank holds a new run despite free capacity", func(s api.State) bool {
		_, recorded := s.Issues[newRoot.Key]
		return recorded && slices.Contains(s.Admission.Waiting, newRoot.Key) &&
			len(holders(s)) == 0 && s.Admission.Rank != nil && s.Admission.Rank.Unread != nil &&
			s.Admission.Rank.Unread.Reason == record.RankReasonNoRoute
	})
	a.noNewStart(newRoot)
}

func rankRequestBody(issues ...string) map[string][]string {
	return map[string][]string{"returned": {}, "starting": append([]string{}, issues...)}
}

func (p *deliveryRankProof) projectWrite() {
	r := p.board().project("A", rankPriority, 1)
	var answer struct {
		RankOrder string `json:"rank_order"`
	}
	dispatchCallAs(p.t, r.baseURL, http.MethodPatch, "/api/v2/projects/"+r.cfg.Project, map[string]any{"gated_steps": []string{"criteria"}, "rank_order": rankBoard}, &answer, asPerson)
	if answer.RankOrder != rankPriority {
		p.t.Fatalf("project write changed rank_order to %q", answer.RankOrder)
	}
	r.projectMode(rankPriority)
	p.note("PATCH requested %s and changed gated_steps; project still reads %s", rankBoard, answer.RankOrder)
}

func (r *rankProject) projectMode(want string) {
	var projects []struct {
		Key   string `json:"key"`
		Order string `json:"rank_order"`
	}
	dispatchCall(r.t, r.baseURL, http.MethodGet, "/api/v1/projects", nil, &projects)
	for _, project := range projects {
		if project.Key != r.cfg.Project {
			continue
		}
		if project.Order != want {
			r.t.Fatalf("project %s rank_order=%q, want %q", project.Key, project.Order, want)
		}
		r.board.note("Dispatch project %s rank_order=%s", project.Key, project.Order)
		return
	}
	r.t.Fatalf("missing project %s in Dispatch", r.cfg.Project)
}

func (p *deliveryRankProof) requireUnreadBoot(r *rankProject) api.State {
	return r.wait("first rank read outstanding", func(s api.State) bool {
		rank := s.Admission.Rank
		return rank != nil && rank.Setting == "" && rank.Order != nil && len(rank.Order) == 0 && rank.ReadAt == nil && rank.Unread != nil
	})
}

func (p *deliveryRankProof) waitProjectSubject(js jetstream.JetStream, a *rankProject, project string) {
	name := "legion-go-" + a.cfg.Project + "-dispatch"
	subject := "notifications.dispatch.project." + project + ".project.updated"
	testwait.WithinPolling(p.t, 15*time.Second, 50*time.Millisecond, "durable "+name+" to hear "+subject, func() bool {
		consumer, err := js.Consumer(p.t.Context(), "ENVOY_NOTIFICATIONS", name)
		if err != nil {
			return false
		}
		return slices.Contains(consumer.CachedInfo().Config.FilterSubjects, subject)
	})
	p.note("%s listens to %s", name, subject)
}
