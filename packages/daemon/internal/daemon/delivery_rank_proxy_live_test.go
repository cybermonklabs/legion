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
	arrived chan rankExchange
	release chan struct{}
	once    sync.Once
	// kept says, once the gate is opened, whether the held request was still waiting for its
	// answer: false where its caller gave up on it first, so the answer reached no one.
	kept chan bool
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
		p.next = nil
		p.mu.Unlock()
		if gate != nil {
			gate.arrived <- answer
			select {
			case <-gate.release:
				gate.kept <- resp.Request.Context().Err() == nil
			case <-resp.Request.Context().Done():
				gate.kept <- false
				return resp.Request.Context().Err()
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
	p.mu.Lock()
	defer p.mu.Unlock()
	if p.next != nil {
		t.Fatal("a rank answer hold is already armed")
	}
	g := &rankGate{arrived: make(chan rankExchange, 1), release: make(chan struct{}), kept: make(chan bool, 1)}
	p.next = g
	t.Cleanup(g.open)
	return g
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
	return answer
}

func (p *deliveryRankProof) unreadBoards(cap int) (*rankProject, *rankProject, *rankProxy) {
	board := p.board()
	a, b := board.project("A", cap), board.project("B", 1)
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
	a.wait("free slot after refusal, with its worker still slotted and no candidate admitted", func(s api.State) bool {
		return slices.Equal(holders(s), []string{working.Key}) && s.Issues[working.Key].Phase == phase.Planning && s.Admission.Rank != nil && s.Admission.Rank.Unread != nil && slices.Contains(s.Admission.Waiting, n1.Key) && slices.Contains(s.Admission.Waiting, n2.Key)
	})
	proxy.refusing(false)
	p.note("stopped refusing Alpha's rank read")
	a.newWinner(n1, working.Key)
}

func (p *deliveryRankProof) moveDuringRead() {
	a, b, proxy := p.unreadBoards(1)
	a.boot()
	b.boot()
	holder := a.putWorkerHolder("Slot holder")
	b.putHolder("Beta slot holder")
	n1, n2 := a.file("Earlier board place", 2, nil), a.file("Later board place", 2, nil)
	m := b.file("Beta line member", 2, nil)
	a.todo(n1, n2)
	b.todo(m)
	a.line(n1, n2)
	b.line(m)
	held := p.holdAfterFree(a, proxy, holder, n1.Key, n2.Key)
	moved := a.before(n2.Key, n1.Key)
	a.waitIssueApplied(moved)
	held.open()
	p.note("released the pre-move answer after Alpha recorded %s at sequence %d", n2.Key, moved.LastSeq)
	a.newWinner(n2)
}

// waitIssueApplied waits for the daemon to commit the issue fact from Dispatch.
func (r *rankProject) waitIssueApplied(issue scratchIssue) {
	r.t.Helper()
	testwait.WithinPolling(r.t, 10*time.Second, 50*time.Millisecond, "the Dispatch fact for "+issue.Key+" to commit", func() bool {
		seq, err := store.ReadOnly(r.t.Context(), r.pool, "read the applied Dispatch sequence", func(ctx context.Context, tx pgx.Tx) (int64, error) {
			return record.NewStore().DispatchIssueApplied(ctx, tx, issue.Key)
		})
		if err != nil {
			r.t.Fatal(err)
		}
		return seq >= issue.LastSeq
	})
}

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
	a.todo(n1, n2)
	b.todo(m)
	a.line(n1, n2)
	b.line(m)

	held := proxy.hold(p.t)
	a.free(holder, "backlog")
	answer := p.rankDecision(p.snapshot(held, n1.Key, n2.Key))
	if len(answer.Holders) != 1 || answer.Holders[0].Issue != returned.Key {
		p.t.Fatalf("held decision names holders %+v, want only the permitted return %s", answer.Holders, returned.Key)
	}
	a.wait("free capacity with a rank answer still held", func(s api.State) bool {
		return slices.Equal(holders(s), []string{returned.Key}) && s.Admission.Rank != nil && s.Admission.Rank.Unread != nil
	})
	moved := a.before(n2.Key, n1.Key)
	a.waitIssueApplied(moved)
	a.sendBack(returned)
	a.returnedWinner(returned)
	a.sameRun(returned.Key, slot, permit)
	a.noNewStart(n1)
	a.noNewStart(n2)

	// The follow-up read stays unread too. A stale answer cannot start a new run in the
	// free capacity, while the permitted return has already taken its next actual task.
	proxy.refusing(true)
	held.open()
	a.wait("stale answer replaced by the actual unread reason", func(s api.State) bool {
		return s.Admission.Rank != nil && s.Admission.Rank.Unread != nil &&
			strings.Contains(s.Admission.Rank.Unread.Reason, "RANK_FIXTURE")
	})
	a.sameRun(returned.Key, slot, permit)
	a.noNewStart(n1)
	a.noNewStart(n2)
	proxy.refusing(false)
	a.newWinner(n2, returned.Key)
	a.noNewStart(n1)
}

// holdAfterFree holds the answer requested by the pass that frees the slot, not an
// earlier answer that the change of holders would make stale by itself.
func (p *deliveryRankProof) holdAfterFree(a *rankProject, proxy *rankProxy, holder scratchIssue, order ...string) *rankGate {
	p.t.Helper()
	held := proxy.hold(p.t)
	a.free(holder, "backlog")
	answer := p.rankDecision(p.snapshot(held, order...))
	if len(answer.Holders) != 0 {
		p.t.Fatalf("held answer lists holders %+v, want none after freeing %s", answer.Holders, holder.Key)
	}
	a.wait("slot free with the new answer held", func(s api.State) bool { return len(holders(s)) == 0 })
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
