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

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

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
	once      sync.Once
}

func (g *rankGate) open() { g.once.Do(func() { close(g.release) }) }

type rankProxy struct {
	url      string
	mu       sync.Mutex
	upstream *url.URL
	next     *rankGate
	refuse   bool
	rank     []rankExchange
}

func (b *rankBoardRig) dispatchProxy(decorate func(*http.Request)) *rankProxy {
	proxy := newRankProxy(b.t, b.server.base, decorate)
	b.server.acceptProofsAt(proxy.url)
	return proxy
}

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
	g := &rankGate{arrived: make(chan rankExchange, 1), release: make(chan struct{}), completed: make(chan error, 1)}
	p.next = g
	t.Cleanup(g.open)
	return g
}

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
	return answer
}

func (r *rankProject) putWorkerHolder(title string) scratchIssue {
	working := r.file(title, 2, nil)
	grant := r.admit(working.Key)
	r.registerGate(working.Key, working.PrimaryArtifactID, grant)
	r.approve(working.PrimaryArtifactID)
	r.workerTask(working, claim.RolePlanner, phase.Planning)
	return working
}

const dispatchWithoutRankRevisions = "7a913c8d36643612665aa5bfd7969b87892a30bb"

func (p *deliveryRankProof) legacyDuringRead() {
	p.buildBaseAt(dispatchWithoutRankRevisions)
	board := p.board()
	a := board.project("A", 1)
	proxy := board.dispatchProxy(nil)
	a.cfg.DispatchURL = proxy.url
	a.boot()
	holder := a.putWorkerHolder("Slot holder")
	first := a.file("Waiting issue", 2, nil)
	key, err := os.ReadFile(filepath.Join(board.server.home, ".local", "share", "dispatch", "signing-key"))
	if err != nil {
		p.t.Fatalf("read the first Dispatch process's signing key: %v", err)
	}
	old := newScratchDispatch(p.t, p.baseRoot, p.baseDispatch, board.server.database, p.t.TempDir())
	old.natsURL, old.log = p.broker, p.dispatchLog
	old.env = append(old.env, "DISPATCH_SIGNING_KEY="+strings.TrimSpace(string(key)))
	old.start()
	p.t.Cleanup(func() { old.stop() })
	held := p.holdForNewLine(a, proxy, holder, func() { a.todo(first) }, first.Key)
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

func (p *deliveryRankProof) holdForNewLine(a *rankProject, proxy *rankProxy, holder scratchIssue, join func(), order ...string) *rankGate {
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
	held := proxy.hold(p.t)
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

func rankRequestBody(issues ...string) map[string][]string {
	return map[string][]string{"returned": {}, "starting": append([]string{}, issues...)}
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
