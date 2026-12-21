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

// rankExchange is one answer of the rank route that passed the proxy: its status and body, the
// Dispatch process that answered it (upstream, the base URL the proxy forwarded to) and when the
// proxy took it.
type rankExchange struct {
	status   int
	body     []byte
	upstream string
	at       time.Time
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

// rankProxy forwards Dispatch calls unchanged to its upstream, which route moves from one Dispatch
// process to another, except for a one-shot answer hold or an explicit refusal of the rank route.
// A held answer already contains the server's snapshot.
type rankProxy struct {
	url      string
	mu       sync.Mutex
	upstream *url.URL
	next     *rankGate
	refuse   bool
	rank     []rankExchange
}

// dispatchProxy is newRankProxy in front of the board's Dispatch, which then takes the DPoP proofs
// a daemon on dispatch_token_broker behind it signs for the proxy's URL
// (scratchDispatch.acceptProofsAt).
func (b *rankBoardRig) dispatchProxy(decorate func(*http.Request)) *rankProxy {
	proxy := newRankProxy(b.t, b.server.base, decorate)
	b.server.acceptProofsAt(proxy.url)
	return proxy
}

// rankUpstream is the context key of the upstream the proxy chose for one request.
type rankUpstream struct{}

func newRankProxy(t *testing.T, base string, decorate func(*http.Request)) *rankProxy {
	p := &rankProxy{}
	p.route(t, base)
	proxy := &httputil.ReverseProxy{Rewrite: func(req *httputil.ProxyRequest) {
		req.SetURL(req.In.Context().Value(rankUpstream{}).(*url.URL))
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
		upstream := resp.Request.Context().Value(rankUpstream{}).(*url.URL)
		answer := rankExchange{status: resp.StatusCode, body: body, upstream: upstream.String(), at: time.Now()}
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
			p.rank = append(p.rank, rankExchange{status: http.StatusServiceUnavailable, body: []byte(rankFixtureRefusal), upstream: "the proof", at: time.Now()})
		}
		upstream := p.upstream
		p.mu.Unlock()
		if refused {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = io.WriteString(w, rankFixtureRefusal)
			return
		}
		proxy.ServeHTTP(w, r.WithContext(context.WithValue(r.Context(), rankUpstream{}, upstream)))
	}))
	p.url = server.URL
	t.Cleanup(server.Close)
	return p
}

// route forwards every request the proxy takes from now on to the Dispatch process at base.
func (p *rankProxy) route(t *testing.T, base string) {
	t.Helper()
	upstream, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	p.upstream = upstream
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

func (p *deliveryRankProof) unreadBoards(cap int) (*rankProject, *rankProject, *rankProxy) {
	board := p.board()
	a, b := board.project("A", cap), board.project("B", 1)
	proxy := board.dispatchProxy(nil)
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
	a.line(n1, n2)
	b.line(m)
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
	a := board.project("A", 1)
	proxy := board.dispatchProxy(nil)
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

// ancestorDuringRead is c-event's ancestor step on the one board order: the priority of a foreign
// lender's grandparent changes while A's answer is held. The lender, of Q, waits on A's second
// issue, so the answer reads it and its project; an ancestor's priority is no rank input of the
// one board order, so the answer reads neither the lender's parent nor its grandparent and carries
// no revision of either. Dispatch still advances the grandparent's revision, for the release
// before the one board order, and A's durable acknowledges the grandparent's event before the
// answer goes. The daemon takes the answer as current, with no unread reason, and starts the issue
// it ranks first. A second hold keeps the next read back, so a reread cannot stand in for the held
// answer.
func (p *deliveryRankProof) ancestorDuringRead() {
	board := p.board()
	a, foreign := board.project("A", 1), board.project("Q", 1)
	proxy := board.dispatchProxy(nil)
	a.cfg.DispatchURL = proxy.url
	a.boot()
	holder := a.putWorkerHolder("Slot holder")
	first, second := a.file("Earlier waiting issue", 2, nil), a.file("Later waiting issue", 2, nil)
	grand := foreign.file("Priority grandparent", 3, nil)
	parent := foreign.create(asSession, "Priority parent", map[string]any{"parent": grand.Key, "force": true})
	lender := foreign.create(asSession, "Priority lender", map[string]any{"parent": parent.Key, "blocked_by": []string{second.Key}, "force": true})
	board.order(first, second, lender)
	// The line's first answered read names Q, which the reader does not hear yet, so the reader
	// drops it and reads again once it hears Q (fetchWatchedDeliveryRank); the hold takes that read.
	held := p.holdForNewLine(a, proxy, holder, func() { a.todo(first, second) }, 1, first.Key, second.Key)
	retry := proxy.hold(p.t)
	answer := p.rankDecision(held.snapshot)
	if _, read := answer.Revisions.Issues[lender.Key]; !read {
		p.t.Fatalf("the held answer carries no revision of the lender %s: read set %+v, revisions %+v", lender.Key, answer.ReadSet, *answer.Revisions)
	}
	for _, ancestor := range []scratchIssue{parent, grand} {
		_, read := answer.ReadSet.Issues[ancestor.Key]
		_, revised := answer.Revisions.Issues[ancestor.Key]
		if read || revised {
			p.t.Fatalf("the held answer reads the lender's ancestor %s: read set %+v, revisions %+v", ancestor.Key, answer.ReadSet, *answer.Revisions)
		}
	}
	p.note("the held answer read at %s carries the revisions %v: the lender %s, neither its parent %s nor its grandparent %s",
		answer.ReadAt.Format(time.RFC3339Nano), answer.Revisions.Issues, lender.Key, parent.Key, grand.Key)
	revision := func() int64 {
		var at int64
		if err := board.pool.QueryRow(p.t.Context(), `select coalesce((select revision from delivery_rank_issue_revisions where issue_key = $1), 0)`, grand.Key).Scan(&at); err != nil {
			p.t.Fatalf("read the rank revision of %s: %v", grand.Key, err)
		}
		return at
	}
	before := revision()
	changed := foreign.patch(grand.Key, asPerson, map[string]any{"priority": 0})
	if after := revision(); after <= before {
		p.t.Fatalf("the rank revision of %s is %d after its priority change, was %d: want it advanced, for the release before the one board order", grand.Key, after, before)
	}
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
	if !testwait.Holds(5*time.Second, 25*time.Millisecond, func() bool {
		state := a.d.state()
		return state.Admission.Rank != nil && state.Admission.Rank.Unread == nil &&
			state.Admission.Rank.ReadAt != nil && state.Admission.Rank.ReadAt.Equal(answer.ReadAt) &&
			slices.Contains(holders(state), first.Key)
	}) {
		p.t.Fatalf("ancestor assertion: the answer read before %s changed priority did not stand as current and start %s: %s",
			grand.Key, first.Key, rankStateText(a.d.state()))
	}
	p.note("the answer read before %s changed priority stands as current, with no unread reason, and started %s", grand.Key, first.Key)
	retry.open()
	a.newWinner(first)
	// The read the start asks for ranks what still waits by the one board order, and the slot the
	// first issue holds goes to it next.
	a.line(second)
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
	b.line(m)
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
	a.line(n2)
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

// A permitted run continues while the rank answer is in flight. The held answer still
// ranks the new runs and starts its first one in the capacity the continuation leaves.
// The reread ranks the line the move left.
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
	b.line(m)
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
	a.workerTask(returned, claim.RoleImplementer, phase.Implementing)
	a.sameRun(returned.Key, slot, permit)
	a.noNewStart(n1)
	a.noNewStart(n2)

	held.open()
	p.note("released the pre-move answer after %s continued on its counted row", returned.Key)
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
	a.line(n2)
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
	a := board.project("A", 1)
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

// projectWrite is c-compat's write step: a project PATCH that names rank_order beside gated_steps
// writes the steps and changes nothing by rank_order. It answers no rank_order member, and the
// project's row of project_rank_orders does not take the value the PATCH named.
func (p *deliveryRankProof) projectWrite() {
	board := p.board()
	r := board.project("A", 1)
	var answer map[string]json.RawMessage
	written := string(record.BoardRankAlone)
	dispatchCallAs(p.t, r.baseURL, http.MethodPatch, "/api/v2/projects/"+r.cfg.Project, map[string]any{"gated_steps": []string{"criteria"}, "rank_order": written}, &answer, asPerson)
	var steps []string
	if err := json.Unmarshal(answer["gated_steps"], &steps); err != nil || !slices.Equal(steps, []string{"criteria"}) {
		p.t.Fatalf("project write answered gated_steps %s (%v), want [criteria]", answer["gated_steps"], err)
	}
	if got, carried := answer["rank_order"]; carried {
		p.t.Fatalf("project write answered rank_order %s, want no such member", got)
	}
	var stored *string
	if err := board.pool.QueryRow(p.t.Context(), `select rank_order from project_rank_orders where project_key = $1`, r.cfg.Project).Scan(&stored); err != nil {
		p.t.Fatal(err)
	}
	if stored != nil && *stored == written {
		p.t.Fatalf("project write stored rank_order %q", *stored)
	}
	shown := "null"
	if stored != nil {
		shown = *stored
	}
	p.note("PATCH named rank_order %s and changed gated_steps; it answered no rank_order, and the project's row of project_rank_orders holds %s", written, shown)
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
