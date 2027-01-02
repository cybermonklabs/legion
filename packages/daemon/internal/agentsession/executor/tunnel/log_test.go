//go:build linux

package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"sync"
	"testing"

	"github.com/google/uuid"
	"golang.org/x/net/http2"

	"github.com/sjawhar/legion/daemon/internal/agentsession/event"
	"github.com/sjawhar/legion/daemon/internal/agentsession/sessionlog"
)

const ownID = "claim-a/3"

var (
	ownSession   = uuid.New()
	otherSession = uuid.New()
	staleAttempt = uuid.New()
)

// fakeLog records the reporter of each call and answers from two sessions: one whose workspace
// is this executor's and one whose workspace is another's.
type fakeLog struct {
	mu        sync.Mutex
	reporters []sessionlog.ExecutorCredential
	appended  []uuid.UUID
	renewed   []string
}

func (f *fakeLog) report(c sessionlog.ExecutorCredential) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reporters = append(f.reporters, c)
}

func (f *fakeLog) Head(_ context.Context, sid uuid.UUID) (sessionlog.Head, error) {
	switch sid {
	case ownSession:
		return sessionlog.Head{ID: sid, Spec: sessionlog.SessionSpec{Workspace: &event.WorkspaceRef{ExecutorID: ownID, Dir: "/w"}}, OpenTurn: 7}, nil
	case otherSession:
		return sessionlog.Head{ID: sid, Spec: sessionlog.SessionSpec{Workspace: &event.WorkspaceRef{ExecutorID: "claim-b/1", Dir: "/w"}}}, nil
	}
	return sessionlog.Head{}, sessionlog.ErrNoSession
}

func (f *fakeLog) Write(_ context.Context, sid uuid.UUID, _ int64, evs ...event.Event) ([]int64, error) {
	return []int64{int64(len(evs))}, nil
}

func (f *fakeLog) AppendResult(_ context.Context, sid uuid.UUID, evs ...event.Event) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.appended = append(f.appended, sid)
	seqs := make([]int64, len(evs))
	for i := range evs {
		seqs[i] = int64(10 + i)
	}
	return seqs, nil
}

func (f *fakeLog) FullChunks(context.Context, uuid.UUID, string, int) (int, error) { return 2, nil }

func (f *fakeLog) CanStopToolSession(context.Context, uuid.UUID, int64) (bool, error) {
	return true, nil
}

func (f *fakeLog) ReserveToolAttempt(_ context.Context, _ uuid.UUID, reporter sessionlog.ExecutorCredential, _ int64, req sessionlog.LaunchRequest) (sessionlog.LaunchTicket, error) {
	f.report(reporter)
	if req.AttemptID == staleAttempt {
		return sessionlog.LaunchTicket{}, fmt.Errorf("reserve: %w", sessionlog.ErrStaleGeneration)
	}
	return sessionlog.LaunchTicket{AttemptID: req.AttemptID, Seq: 5}, nil
}

func (f *fakeLog) ConsumeLaunchTicket(_ context.Context, _ uuid.UUID, reporter sessionlog.ExecutorCredential, _, _ uuid.UUID, fk sessionlog.Forker) (bool, error) {
	f.report(reporter)
	return fk.PID == 42, nil
}

func (f *fakeLog) AbortLaunchTicket(_ context.Context, _ uuid.UUID, reporter sessionlog.ExecutorCredential, _, _ uuid.UUID, _ string) error {
	f.report(reporter)
	return nil
}

func (f *fakeLog) HandoffLaunchTicket(_ context.Context, _ uuid.UUID, reporter sessionlog.ExecutorCredential, _, _ uuid.UUID, _ string, _ sessionlog.Forker) error {
	f.report(reporter)
	return nil
}

func (f *fakeLog) StopStatus(context.Context, uuid.UUID) (sessionlog.StopStatus, error) {
	return sessionlog.StopStatus{OpenTurn: 7}, nil
}

func (f *fakeLog) ConfirmDrained(_ context.Context, _ uuid.UUID, reporter sessionlog.ExecutorCredential, _ sessionlog.DrainRequest) (sessionlog.Drain, error) {
	f.report(reporter)
	return sessionlog.Drain{Cutoff: 3}, nil
}

func (f *fakeLog) AppendEvidence(_ context.Context, _ uuid.UUID, reporter sessionlog.ExecutorCredential, _ event.Event) (int64, error) {
	f.report(reporter)
	return 9, nil
}

func (f *fakeLog) RenewExecutor(_ context.Context, id string, incarnation uuid.UUID) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.renewed = append(f.renewed, id+"@"+incarnation.String())
	return nil
}

func (f *fakeLog) ExecutorStops(context.Context, string, uuid.UUID) ([]sessionlog.ExecutorStop, error) {
	return []sessionlog.ExecutorStop{{Session: ownSession, Call: "call-1", Epoch: 2}}, nil
}

func (f *fakeLog) FinishExecutorStop(_ context.Context, reporter sessionlog.ExecutorCredential, _ sessionlog.ExecutorStop) error {
	f.report(reporter)
	return nil
}

type fakeRegistrar struct {
	credential sessionlog.ExecutorCredential
	registered []sessionlog.Registration
	resumed    []uuid.UUID
}

func (r *fakeRegistrar) Register(_ context.Context, reg sessionlog.Registration) (sessionlog.ExecutorCredential, error) {
	r.registered = append(r.registered, reg)
	return r.credential, nil
}

func (r *fakeRegistrar) Resume(_ context.Context, incarnation uuid.UUID) (sessionlog.ExecutorCredential, error) {
	r.resumed = append(r.resumed, incarnation)
	if incarnation != r.credential.Incarnation {
		return sessionlog.ExecutorCredential{}, &Refusal{Code: CodeIncarnation, Reason: "replaced"}
	}
	return r.credential, nil
}

// toServer sends every request to the test server, whatever host it names.
type toServer struct{ base *url.URL }

func (t toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = t.base.Scheme, t.base.Host
	return http.DefaultTransport.RoundTrip(r)
}

func logLink(t *testing.T, log Log, reg Registrar, peer Peer) *LogClient {
	t.Helper()
	srv := httptest.NewServer(LogHandler(log, reg, peer))
	t.Cleanup(srv.Close)
	base, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return &LogClient{HTTP: &http.Client{Transport: toServer{base}}}
}

func TestLogLinkReportsWithTheRegistrationsCredential(t *testing.T) {
	log := &fakeLog{}
	credential := sessionlog.ExecutorCredential{ExecutorID: ownID, Incarnation: uuid.New(), Token: "token-1"}
	reg := &fakeRegistrar{credential: credential}
	c := logLink(t, log, reg, Peer{Link: LinkLog, ExecutorID: ownID, PodUID: "pod-1"})
	ctx := context.Background()

	if _, err := c.Head(ctx, ownSession); !errors.Is(err, ErrUnregistered) {
		t.Fatalf("Head before the registration = %v, want ErrUnregistered", err)
	}
	got, err := c.Register(ctx, sessionlog.Registration{Executor: sessionlog.Executor{ID: ownID}, HostRef: "pod:forged", Evidence: "cgroup"})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got != credential {
		t.Fatalf("Register = %+v, want %+v", got, credential)
	}
	if len(reg.registered) != 1 || reg.registered[0].Evidence != "cgroup" {
		t.Fatalf("the registrar got %+v", reg.registered)
	}
	forged := sessionlog.ExecutorCredential{ExecutorID: "claim-b/1", Incarnation: uuid.New(), Token: "forged"}
	if _, err := c.ReserveToolAttempt(ctx, ownSession, forged, 4, sessionlog.LaunchRequest{AttemptID: uuid.New()}); err != nil {
		t.Fatalf("ReserveToolAttempt: %v", err)
	}
	granted, err := c.ConsumeLaunchTicket(ctx, ownSession, forged, uuid.New(), uuid.New(), sessionlog.Forker{PID: 42})
	if err != nil || !granted {
		t.Fatalf("ConsumeLaunchTicket = %v, %v", granted, err)
	}
	if _, err := c.AppendEvidence(ctx, ownSession, forged, event.Event{}); err != nil {
		t.Fatalf("AppendEvidence: %v", err)
	}
	if err := c.FinishExecutorStop(ctx, forged, sessionlog.ExecutorStop{Session: ownSession, Call: "call-1", Epoch: 2}); err != nil {
		t.Fatalf("FinishExecutorStop: %v", err)
	}
	for i, r := range log.reporters {
		if r != credential {
			t.Fatalf("call %d reported as %+v, want the registration's %+v", i, r, credential)
		}
	}
	if len(log.reporters) != 4 {
		t.Fatalf("reporters = %d, want 4", len(log.reporters))
	}
	if err := c.RenewExecutor(ctx, "claim-b/1", forged.Incarnation); err != nil {
		t.Fatalf("RenewExecutor: %v", err)
	}
	if want := ownID + "@" + credential.Incarnation.String(); len(log.renewed) != 1 || log.renewed[0] != want {
		t.Fatalf("renewed %v, want %s", log.renewed, want)
	}
	head, err := c.Head(ctx, ownSession)
	if err != nil || head.OpenTurn != 7 || head.Spec.Workspace.ExecutorID != ownID {
		t.Fatalf("Head = %+v, %v", head, err)
	}
	if _, err := c.Register(ctx, sessionlog.Registration{Executor: sessionlog.Executor{ID: ownID}}); err == nil {
		t.Fatal("a second registration on one link")
	} else {
		var refusal *Refusal
		if !errors.As(err, &refusal) || refusal.Code != CodeIncarnation {
			t.Fatalf("second Register = %v, want an incarnation refusal", err)
		}
	}
}

func TestLogLinkRefusesAnotherExecutorsSession(t *testing.T) {
	log := &fakeLog{}
	reg := &fakeRegistrar{credential: sessionlog.ExecutorCredential{ExecutorID: ownID, Incarnation: uuid.New(), Token: "token-1"}}
	c := logLink(t, log, reg, Peer{Link: LinkLog, ExecutorID: ownID})
	ctx := context.Background()
	if _, err := c.Register(ctx, sessionlog.Registration{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AppendResult(ctx, otherSession, event.Event{}); !errors.Is(err, ErrOtherSession) {
		t.Fatalf("AppendResult of another executor's session = %v, want ErrOtherSession", err)
	}
	if _, err := c.AppendEvidence(ctx, otherSession, sessionlog.ExecutorCredential{}, event.Event{}); !errors.Is(err, ErrOtherSession) {
		t.Fatalf("AppendEvidence of another executor's session = %v, want ErrOtherSession", err)
	}
	if _, err := c.AppendResult(ctx, uuid.New(), event.Event{}); !errors.Is(err, sessionlog.ErrNoSession) {
		t.Fatalf("AppendResult of an unknown session = %v, want ErrNoSession", err)
	}
	seqs, err := c.AppendResult(ctx, ownSession, event.Event{}, event.Event{})
	if err != nil || len(seqs) != 2 || seqs[1] != 11 {
		t.Fatalf("AppendResult of its own session = %v, %v", seqs, err)
	}
	if len(log.appended) != 1 || log.appended[0] != ownSession {
		t.Fatalf("appended to %v, want only its own session", log.appended)
	}
}

func TestLogLinkKeepsTheLogsErrors(t *testing.T) {
	log := &fakeLog{}
	reg := &fakeRegistrar{credential: sessionlog.ExecutorCredential{ExecutorID: ownID, Incarnation: uuid.New(), Token: "token-1"}}
	c := logLink(t, log, reg, Peer{Link: LinkLog, ExecutorID: ownID})
	ctx := context.Background()
	if _, err := c.Register(ctx, sessionlog.Registration{}); err != nil {
		t.Fatal(err)
	}
	_, err := c.ReserveToolAttempt(ctx, ownSession, sessionlog.ExecutorCredential{}, 4, sessionlog.LaunchRequest{AttemptID: staleAttempt})
	if !errors.Is(err, sessionlog.ErrStaleGeneration) {
		t.Fatalf("ReserveToolAttempt = %v, want ErrStaleGeneration", err)
	}
	for _, known := range logErrors {
		status, failure := failureOf(fmt.Errorf("wrapped: %w", known.err))
		if back := errorOf(status, failure); !errors.Is(back, known.err) {
			t.Fatalf("%s crossed the link as %v", known.code, back)
		}
	}
}

func TestLogLinkResumesItsIncarnation(t *testing.T) {
	log := &fakeLog{}
	credential := sessionlog.ExecutorCredential{ExecutorID: ownID, Incarnation: uuid.New(), Token: "token-1"}
	reg := &fakeRegistrar{credential: credential}
	ctx := context.Background()

	c := logLink(t, log, reg, Peer{Link: LinkLog, ExecutorID: ownID, Incarnation: credential.Incarnation})
	if _, err := c.AppendEvidence(ctx, ownSession, sessionlog.ExecutorCredential{}, event.Event{}); err != nil {
		t.Fatalf("AppendEvidence on a resumed link: %v", err)
	}
	if len(reg.resumed) != 1 || log.reporters[0] != credential {
		t.Fatalf("resumed %v, reported as %+v", reg.resumed, log.reporters)
	}
	if _, err := c.Register(ctx, sessionlog.Registration{}); err == nil {
		t.Fatal("a resumed link registered again")
	}

	stale := logLink(t, log, reg, Peer{Link: LinkLog, ExecutorID: ownID, Incarnation: uuid.New()})
	_, err := stale.Head(ctx, ownSession)
	var refusal *Refusal
	if !errors.As(err, &refusal) || refusal.Code != CodeIncarnation {
		t.Fatalf("a replaced incarnation's call = %v, want an incarnation refusal", err)
	}
}

func TestLogLinkOverTheHandshake(t *testing.T) {
	serverTLS, clientTLS := testTLS(t)
	v := &fakeVerifier{podUID: "pod-1"}
	addr, results := harness(t, serverTLS, v)
	log := &fakeLog{}
	credential := sessionlog.ExecutorCredential{ExecutorID: ownID, Incarnation: uuid.New(), Token: "token-1"}
	reg := &fakeRegistrar{credential: credential}
	go func() {
		r := <-results
		if r.err != nil {
			return
		}
		(&http2.Server{}).ServeConn(r.peer.Conn, &http2.ServeConnOpts{Handler: LogHandler(log, reg, r.peer)})
	}()
	conn, err := client(addr, clientTLS, &bindingProver{}, nil).Open(context.Background(), LinkLog, uuid.Nil)
	if err != nil {
		t.Fatalf("Open: %v", err)
	}
	t.Cleanup(func() { _ = conn.Close() })
	cc, err := (&http2.Transport{}).NewClientConn(conn)
	if err != nil {
		t.Fatal(err)
	}
	c := &LogClient{HTTP: &http.Client{Transport: cc}}
	got, err := c.Register(context.Background(), sessionlog.Registration{Executor: sessionlog.Executor{ID: ownID}})
	if err != nil || got != credential {
		t.Fatalf("Register over the link = %+v, %v", got, err)
	}
	n, err := c.FullChunks(context.Background(), ownSession, "call-1", 4096)
	if err != nil || n != 2 {
		t.Fatalf("FullChunks over the link = %d, %v", n, err)
	}
}
