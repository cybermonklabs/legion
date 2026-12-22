package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/admit"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/metrics"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type observedFactContext struct {
	registry *metrics.Registry
	deadline bool
}

type contextFactHandler struct{ seen chan observedFactContext }

func (h contextFactHandler) Apply(ctx context.Context, _ pgx.Tx, _ intake.Fact) (intake.Result, error) {
	_, deadline := ctx.Deadline()
	h.seen <- observedFactContext{registry: metrics.From(ctx), deadline: deadline}
	return intake.Result{}, nil
}

func TestWorkflowBackgroundFactsCarryRegistry(t *testing.T) {
	t.Parallel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	seen := make(chan observedFactContext, 3)
	w := &workflowRuntime{pool: isolatedOutboxPool(t), registry: reg, handlers: []intake.Handler{contextFactHandler{seen}}, log: quietLogger(), failed: make(chan error, 1)}
	c := supervise.Claim{Token: "claim-test", Issue: "LEGION-208", Role: claim.RoleImplementer, Generation: 1}
	for _, tc := range []struct {
		name     string
		deadline bool
		run      func()
	}{
		{"terminal", false, func() { w.terminal(c, supervise.StateReady) }},
		{"task confirmed", true, func() { w.taskConfirmed(c) }},
		{"session fact", true, func() {
			w.applySessionFact(c, "session-fact-test", intake.TaskConfirmed{Issue: c.Issue, Role: c.Role, Generation: c.Generation}, "test", false)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.run()
			got := testwait.Receive(t, tc.name+" fact", seen)
			if got.registry != reg || got.deadline != tc.deadline {
				t.Fatalf("registry=%p deadline=%t, want %p %t", got.registry, got.deadline, reg, tc.deadline)
			}
		})
	}
}

func captureContext(ctx context.Context) observedFactContext {
	_, deadline := ctx.Deadline()
	return observedFactContext{registry: metrics.From(ctx), deadline: deadline}
}

func requireBackgroundRegistry(t *testing.T, reg *metrics.Registry, got observedFactContext) {
	t.Helper()
	if got.registry != reg || !got.deadline {
		t.Fatalf("registry=%p deadline=%t, want %p with a deadline", got.registry, got.deadline, reg)
	}
}

type contextEnqueueStore struct {
	record.Store
	seen chan observedFactContext
}

func (s contextEnqueueStore) Enqueue(ctx context.Context, _ pgx.Tx, _ record.OutboxRow) error {
	s.seen <- captureContext(ctx)
	return errors.New("stop after observing the context")
}

func TestProviderNoticeBackgroundCarriesRegistry(t *testing.T) {
	t.Parallel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	seen := make(chan observedFactContext, 1)
	records := contextEnqueueStore{Store: record.NewStore(), seen: seen}
	w := &workflowRuntime{pool: isolatedOutboxPool(t), registry: reg, records: records, admission: admit.New(records, nil, 1, "TEST", quietLogger()), log: quietLogger()}
	c := supervise.Claim{Token: "claim-test", Issue: "LEGION-208", Tree: "LEGION-209", Role: claim.RoleImplementer, Generation: 1}
	w.providerErrorRunReached(c, "test")
	requireBackgroundRegistry(t, reg, testwait.Receive(t, "provider notice", seen))
}

type resumeContextTracer struct{ seen chan observedFactContext }

func (t resumeContextTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if strings.Contains(data.SQL, "from pod_resumes") {
		t.seen <- captureContext(ctx)
	}
	return ctx
}
func (resumeContextTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestPodResumeBackgroundCarriesRegistry(t *testing.T) {
	t.Parallel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	seen := make(chan observedFactContext, 1)
	pool := isolatedOutboxPool(t)
	st, err := store.Open(context.Background(), pool.Config().ConnString(), pg.WithTracer(resumeContextTracer{seen}))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	w := &workflowRuntime{registry: reg, idleStore: st, projectID: "legion", log: quietLogger()}
	c := supervise.Claim{Token: "claim-test", Issue: "LEGION-208", Role: claim.RoleImplementer}
	w.podResume(c, supervise.StateWorking)
	requireBackgroundRegistry(t, reg, testwait.Receive(t, "pod resume lookup", seen))
}

func TestStallNoticeBackgroundCarriesRegistry(t *testing.T) {
	t.Parallel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	seen := make(chan observedFactContext, 1)
	s := &supervision{registry: reg, log: quietLogger(), plan: plan{clock: stillClock{}, enqueue: func(ctx context.Context, _ string, _ ...record.OutboxPayload) (bool, error) {
		seen <- captureContext(ctx)
		return true, nil
	}}}
	c := supervise.Claim{Token: "claim-test", Issue: "LEGION-208", Role: claim.RoleImplementer}
	s.stallBackstopped(c, supervise.StallBackstopStop{LastStep: time.Now()})
	requireBackgroundRegistry(t, reg, testwait.Receive(t, "stall notice", seen))
}

type contextRoundTripper struct{ seen chan observedFactContext }

func (t contextRoundTripper) RoundTrip(req *http.Request) (*http.Response, error) {
	t.seen <- captureContext(req.Context())
	return &http.Response{StatusCode: http.StatusNotFound, Status: "404 Not Found", Header: make(http.Header), Body: io.NopCloser(strings.NewReader("")), Request: req}, nil
}

func TestSessionStopBackgroundCarriesRegistry(t *testing.T) {
	t.Parallel()
	reg := metrics.New("TEST", metrics.BuildInfo{}, metrics.Sets{})
	seen := make(chan observedFactContext, 1)
	stop := sessionStop{registry: reg, sessions: notify.NewWithTransport("http://listener.invalid", contextRoundTripper{seen}), log: quietLogger()}
	stop.send("session-test", time.Now())
	requireBackgroundRegistry(t, reg, testwait.Receive(t, "session stop lookup", seen))
}
