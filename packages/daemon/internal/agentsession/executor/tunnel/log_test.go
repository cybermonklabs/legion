//go:build linux

package tunnel

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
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
	written   int
	// owner is the executor ownSession's workspace names; ownID when empty.
	owner string
	// fail is what FullChunks answers, when set.
	fail error
}

func (f *fakeLog) moveWorkspace(to string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.owner = to
}

func (f *fakeLog) failWith(err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.fail = err
}

func (f *fakeLog) report(c sessionlog.ExecutorCredential) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.reporters = append(f.reporters, c)
}

func (f *fakeLog) Head(_ context.Context, sid uuid.UUID) (sessionlog.Head, error) {
	switch sid {
	case ownSession:
		f.mu.Lock()
		owner := f.owner
		f.mu.Unlock()
		if owner == "" {
			owner = ownID
		}
		return sessionlog.Head{ID: sid, Spec: sessionlog.SessionSpec{Workspace: &event.WorkspaceRef{ExecutorID: owner, Dir: "/w"}}, OpenTurn: 7}, nil
	case otherSession:
		return sessionlog.Head{ID: sid, Spec: sessionlog.SessionSpec{Workspace: &event.WorkspaceRef{ExecutorID: "claim-b/1", Dir: "/w"}}}, nil
	}
	return sessionlog.Head{}, sessionlog.ErrNoSession
}

func (f *fakeLog) Write(_ context.Context, sid uuid.UUID, _ int64, evs ...event.Event) ([]int64, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.written += len(evs)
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

func (f *fakeLog) FullChunks(context.Context, uuid.UUID, string, int) (int, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.fail != nil {
		return 0, f.fail
	}
	return 2, nil
}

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
	mu         sync.Mutex
	credential sessionlog.ExecutorCredential
	registered []sessionlog.Registration
	resumed    []uuid.UUID
}

func (r *fakeRegistrar) Register(_ context.Context, _ Peer, reg sessionlog.Registration) (sessionlog.ExecutorCredential, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.registered = append(r.registered, reg)
	return r.credential, nil
}

func (r *fakeRegistrar) Resume(_ context.Context, _ Peer, incarnation uuid.UUID) (sessionlog.ExecutorCredential, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.resumed = append(r.resumed, incarnation)
	if incarnation != r.credential.Incarnation {
		return sessionlog.ExecutorCredential{}, &Refusal{Code: CodeIncarnation, Reason: "replaced"}
	}
	return r.credential, nil
}

// replace stands for a newer registration of the executor, or the expiry of this one.
func (r *fakeRegistrar) replace() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.credential.Incarnation = uuid.New()
}

var (
	evidence = event.Event{Kind: event.KindProcessesEnded, Author: event.AuthorExecutor}
	result   = event.Event{Kind: event.KindToolResult, Author: event.AuthorExecutor}
)

// toServer sends every request to the test server, whatever host it names.
type toServer struct{ base *url.URL }

func (t toServer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.URL.Scheme, r.URL.Host = t.base.Scheme, t.base.Host
	return http.DefaultTransport.RoundTrip(r)
}

func logLink(t *testing.T, log Log, reg Registrar, peer Peer) *LogClient {
	t.Helper()
	return logLinkWith(t, log, reg, peer, nil)
}

func logLinkWith(t *testing.T, log Log, reg Registrar, peer Peer, logf func(string, ...any)) *LogClient {
	t.Helper()
	srv := httptest.NewServer(LogHandler(log, reg, peer, logf))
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
	got, err := c.Register(ctx, sessionlog.Registration{
		Executor: sessionlog.Executor{ID: ownID}, HostRef: "pod:forged", Evidence: "cgroup",
		Pod: &sessionlog.PodPlacement{Namespace: "ns", Name: "another-pod", Container: "legion"},
	})
	if err != nil {
		t.Fatalf("Register: %v", err)
	}
	if got != credential {
		t.Fatalf("Register = %+v, want %+v", got, credential)
	}
	if len(reg.registered) != 1 || reg.registered[0].Evidence != "cgroup" || reg.registered[0].HostRef != "pod:pod-1" || reg.registered[0].Pod != nil {
		t.Fatalf("the registrar got %+v, want the pod's own reference and no placement from the request", reg.registered)
	}
	forged := sessionlog.ExecutorCredential{ExecutorID: "claim-b/1", Incarnation: uuid.New(), Token: "forged"}
	if _, err := c.ReserveToolAttempt(ctx, ownSession, forged, 4, sessionlog.LaunchRequest{AttemptID: uuid.New()}); err != nil {
		t.Fatalf("ReserveToolAttempt: %v", err)
	}
	granted, err := c.ConsumeLaunchTicket(ctx, ownSession, forged, uuid.New(), uuid.New(), sessionlog.Forker{PID: 42})
	if err != nil || !granted {
		t.Fatalf("ConsumeLaunchTicket = %v, %v", granted, err)
	}
	if _, err := c.AppendEvidence(ctx, ownSession, forged, evidence); err != nil {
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
	if _, err := c.AppendResult(ctx, otherSession, result); !errors.Is(err, ErrOtherSession) {
		t.Fatalf("AppendResult of another executor's session = %v, want ErrOtherSession", err)
	}
	if _, err := c.AppendEvidence(ctx, otherSession, sessionlog.ExecutorCredential{}, evidence); !errors.Is(err, ErrOtherSession) {
		t.Fatalf("AppendEvidence of another executor's session = %v, want ErrOtherSession", err)
	}
	if _, err := c.AppendResult(ctx, uuid.New(), result); !errors.Is(err, sessionlog.ErrNoSession) {
		t.Fatalf("AppendResult of an unknown session = %v, want ErrNoSession", err)
	}
	seqs, err := c.AppendResult(ctx, ownSession, result, result)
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
	// The executor tells these apart by errors.Is. The list is written out, not read from
	// logErrors, so an error missing from the table, or one a wider error shadows, fails here.
	for _, want := range []error{
		sessionlog.ErrStopping, sessionlog.ErrCancelled, sessionlog.ErrStaleGeneration, sessionlog.ErrNoSession,
		sessionlog.ErrStarted, sessionlog.ErrAttemptConflict, sessionlog.ErrLaunchConflict, sessionlog.ErrFenced,
		sessionlog.ErrHeld, sessionlog.ErrNotPlanned, sessionlog.ErrResultExists, sessionlog.ErrForbidden,
		sessionlog.ErrCgroupRetired, sessionlog.ErrWriter, sessionlog.ErrNoExecutor, sessionlog.ErrNoTicket,
		sessionlog.ErrNoDrain, sessionlog.ErrNotDrained, sessionlog.ErrStaleReport, sessionlog.ErrDirectoryRetiring,
		sessionlog.ErrIncarnationTaken, sessionlog.ErrBadRegistration, sessionlog.ErrCommitOutcomeUnknown,
	} {
		log.failWith(fmt.Errorf("wrapped: %w", want))
		_, err := c.FullChunks(ctx, ownSession, "call-1", 4096)
		if !errors.Is(err, want) {
			t.Fatalf("%v crossed the link as %v", want, err)
		}
	}
	log.failWith(fmt.Errorf("wrapped: %w", sessionlog.ErrCancelled))
	if _, err := c.FullChunks(ctx, ownSession, "call-1", 4096); errors.Is(err, sessionlog.ErrStopping) {
		t.Fatalf("a plain cancellation crossed the link as a pending stop: %v", err)
	}
}

func TestLogLinkTellsThePodNothingOfTheHarnessesInternals(t *testing.T) {
	log := &fakeLog{}
	reg := &fakeRegistrar{credential: sessionlog.ExecutorCredential{ExecutorID: ownID, Incarnation: uuid.New(), Token: "token-1"}}
	var said []string
	var mu sync.Mutex
	c := logLinkWith(t, log, reg, Peer{Link: LinkLog, ExecutorID: ownID}, func(format string, args ...any) {
		mu.Lock()
		defer mu.Unlock()
		said = append(said, fmt.Sprintf(format, args...))
	})
	ctx := context.Background()
	if _, err := c.Register(ctx, sessionlog.Registration{}); err != nil {
		t.Fatal(err)
	}
	const internal = "dial tcp db.internal.example:5432: password authentication failed for user harness"
	log.failWith(errors.New(internal))
	_, err := c.FullChunks(ctx, ownSession, "call-1", 4096)
	var logErr *LogError
	if !errors.As(err, &logErr) || logErr.Code != codeInternal || logErr.Status != http.StatusInternalServerError {
		t.Fatalf("FullChunks = %v, want an internal failure", err)
	}
	if strings.Contains(err.Error(), "db.internal") || strings.Contains(err.Error(), "password") {
		t.Fatalf("the pod was told %q", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(said) != 1 || !strings.Contains(said[0], internal) {
		t.Fatalf("the harness's own log got %q, want the cause", said)
	}
}

func TestLogLinkResumesItsIncarnation(t *testing.T) {
	log := &fakeLog{}
	credential := sessionlog.ExecutorCredential{ExecutorID: ownID, Incarnation: uuid.New(), Token: "token-1"}
	reg := &fakeRegistrar{credential: credential}
	ctx := context.Background()

	c := logLink(t, log, reg, Peer{Link: LinkLog, ExecutorID: ownID, Incarnation: credential.Incarnation})
	if _, err := c.AppendEvidence(ctx, ownSession, sessionlog.ExecutorCredential{}, evidence); err != nil {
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
		(&http2.Server{}).ServeConn(r.peer.Conn, &http2.ServeConnOpts{Handler: LogHandler(log, reg, r.peer, nil)})
	}()
	conn, err := client(addr, clientTLS, &recordingProver{}, nil).Open(context.Background(), LinkLog, uuid.Nil)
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

func TestLogLinkWritesOnlyTheExecutorsOwnToolStarted(t *testing.T) {
	log := &fakeLog{}
	credential := sessionlog.ExecutorCredential{ExecutorID: ownID, Incarnation: uuid.New(), Token: "token-1"}
	reg := &fakeRegistrar{credential: credential}
	c := logLink(t, log, reg, Peer{Link: LinkLog, ExecutorID: ownID})
	ctx := context.Background()
	if _, err := c.Register(ctx, sessionlog.Registration{}); err != nil {
		t.Fatal(err)
	}
	started := func(author event.Author, id, incarnation string) event.Event {
		t.Helper()
		ev, err := event.New(event.KindToolStarted, author, event.ToolStarted{CallID: "call-1", ExecutorID: id, ExecutorIncarnation: incarnation, Generation: 1})
		if err != nil {
			t.Fatal(err)
		}
		return ev
	}
	reply, err := event.New(event.KindModelReply, event.AuthorDriver, map[string]string{"text": "forged"})
	if err != nil {
		t.Fatal(err)
	}
	own := started(event.AuthorExecutor, ownID, credential.Incarnation.String())
	for _, tc := range []struct {
		name string
		evs  []event.Event
	}{
		{"a driver's model reply", []event.Event{reply}},
		{"a driver's tool_started", []event.Event{started(event.AuthorDriver, ownID, credential.Incarnation.String())}},
		{"another executor's tool_started", []event.Event{started(event.AuthorExecutor, "claim-b/1", credential.Incarnation.String())}},
		{"another incarnation's tool_started", []event.Event{started(event.AuthorExecutor, ownID, uuid.New().String())}},
		{"its own tool_started with a driver event", []event.Event{own, reply}},
		{"no event", nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := c.Write(ctx, ownSession, 4, tc.evs...)
			var logErr *LogError
			if !errors.As(err, &logErr) || logErr.Code != codeNotExecutorEvent || logErr.Status != http.StatusForbidden {
				t.Fatalf("Write = %v, want a refusal of the events", err)
			}
		})
	}
	if _, err := c.AppendResult(ctx, ownSession, result, reply); err == nil {
		t.Fatal("AppendResult carried a driver's model reply")
	}
	if _, err := c.AppendEvidence(ctx, ownSession, sessionlog.ExecutorCredential{}, reply); err == nil {
		t.Fatal("AppendEvidence carried a driver's model reply")
	}
	if log.written != 0 {
		t.Fatalf("the log got %d refused events", log.written)
	}
	if _, err := c.Write(ctx, ownSession, 4, own); err != nil {
		t.Fatalf("Write of its own tool_started: %v", err)
	}
	if log.written != 1 {
		t.Fatalf("the log got %d events, want its own tool_started", log.written)
	}
}

func TestLogLinkStopsWritingWhenTheWorkspaceMoves(t *testing.T) {
	log := &fakeLog{}
	credential := sessionlog.ExecutorCredential{ExecutorID: ownID, Incarnation: uuid.New(), Token: "token-1"}
	reg := &fakeRegistrar{credential: credential}
	c := logLink(t, log, reg, Peer{Link: LinkLog, ExecutorID: ownID})
	ctx := context.Background()
	if _, err := c.Register(ctx, sessionlog.Registration{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.AppendResult(ctx, ownSession, result); err != nil {
		t.Fatalf("AppendResult while the workspace is its own: %v", err)
	}
	log.moveWorkspace("claim-a/4")
	if _, err := c.AppendResult(ctx, ownSession, result); !errors.Is(err, ErrOtherSession) {
		t.Fatalf("AppendResult after the workspace moved = %v, want ErrOtherSession", err)
	}
	if _, err := c.Head(ctx, ownSession); !errors.Is(err, ErrOtherSession) {
		t.Fatalf("Head after the workspace moved = %v, want ErrOtherSession", err)
	}
	// The call it started is still its own to acknowledge a stop for.
	if err := c.FinishExecutorStop(ctx, sessionlog.ExecutorCredential{}, sessionlog.ExecutorStop{Session: ownSession, Call: "call-1", Epoch: 2}); err != nil {
		t.Fatalf("FinishExecutorStop after the workspace moved: %v", err)
	}
	if n := len(log.reporters); n != 1 || log.reporters[0] != credential {
		t.Fatalf("reporters = %+v, want the registration's", log.reporters)
	}
}

func TestLogLinkStopsWhenItsRegistrationIsReplaced(t *testing.T) {
	log := &fakeLog{}
	reg := &fakeRegistrar{credential: sessionlog.ExecutorCredential{ExecutorID: ownID, Incarnation: uuid.New(), Token: "token-1"}}
	c := logLink(t, log, reg, Peer{Link: LinkLog, ExecutorID: ownID})
	ctx := context.Background()
	if _, err := c.Register(ctx, sessionlog.Registration{}); err != nil {
		t.Fatal(err)
	}
	if _, err := c.Head(ctx, ownSession); err != nil {
		t.Fatalf("Head while registered: %v", err)
	}
	reg.replace()
	for name, call := range map[string]func() error{
		"Head":          func() error { _, err := c.Head(ctx, ownSession); return err },
		"AppendResult":  func() error { _, err := c.AppendResult(ctx, ownSession, result); return err },
		"FullChunks":    func() error { _, err := c.FullChunks(ctx, ownSession, "call-1", 4096); return err },
		"RenewExecutor": func() error { return c.RenewExecutor(ctx, ownID, uuid.Nil) },
	} {
		var refusal *Refusal
		if err := call(); !errors.As(err, &refusal) || refusal.Code != CodeIncarnation {
			t.Fatalf("%s after the registration was replaced = %v, want an incarnation refusal", name, err)
		}
	}
	if len(log.appended) != 0 || len(log.renewed) != 0 {
		t.Fatalf("a replaced registration appended %v and renewed %v", log.appended, log.renewed)
	}
}
