package store

import (
	"context"
	"log/slog"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workerevent"
)

type stillClock struct{}

func (stillClock) Now() time.Time { return at(5) }

func (stillClock) AfterFunc(time.Duration, func()) supervise.Cancel { return stillTimer{} }

func (stillClock) At(time.Time, func()) supervise.Cancel { return stillTimer{} }

func (stillClock) Sleep(ctx context.Context, _ time.Duration) error { return ctx.Err() }

type stillTimer struct{}

func (stillTimer) Stop() bool { return true }

type bareSpecs struct{}

func (bareSpecs) SpawnSpec(context.Context, supervise.Claim) (runtime.SpawnSpec, error) {
	return runtime.SpawnSpec{Prompt: runtime.PromptParts{RolePromptPaths: []string{"/dev/null"}}}, nil
}

func TestATaskProcessStoppedWithItsLocatorKeptEndsItsSessionOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		stop    func(context.Context, *supervise.Machine) error
		role    claim.Role
		session string
		next    string
		launch  string
	}{
		{
			name: "the next launch resumes the session",
			stop: func(ctx context.Context, m *supervise.Machine) error {
				return m.StopReadyTaskProcess(ctx, m.Claim())
			},
			role: claim.RoleImplementer, session: "ses-1",
			next: "ses-1", launch: "launch implementer ses-1 resume",
		},
		{
			name: "the next launch has another role and a fresh session",
			stop: func(ctx context.Context, m *supervise.Machine) error {
				return m.EndIncompatibleTaskSession(ctx, m.Claim(), claim.RoleReviewer, "the next task has another role")
			},
			role: claim.RoleReviewer, session: "",
			next: "ses-2", launch: "launch reviewer ses-2 fresh",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s := migratedStore(t)
			workers := publishWorkers(s)
			recordIssue(t, s, taskClaimIssue, stateProject)
			openTree(t, s, taskClaimIssue)
			queued := stateClaim(t, taskClaimIssue, claim.RoleImplementer, supervise.StateQueued)
			launchTask(t, s, queued)
			if err := s.AdmitTaskClaim(ctx, queued); err != nil {
				t.Fatalf("admit the task's claim: %v", err)
			}
			conns := fake.NewConns()
			conns.Register(queued.Token, fake.NewConn())
			m, err := supervise.NewMachine(ctx, supervise.Deps{
				Runtime: fake.NewRuntime(), Conns: conns, Store: s, Specs: bareSpecs{}, Clock: stillClock{},
				Log:    slog.New(slog.DiscardHandler),
				Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2},
				Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 3, RPC: 5 * time.Second,
					Probe: 30 * time.Second, Stop: 10 * time.Second, LaunchBackoff: time.Millisecond},
				PluginContract: 1,
				RefreshGate:    supervise.NewRefreshGate(0),
				WorkerRelease:  "v1",
				WorkerEvent:    func(context.Context, workerevent.Event) error { return nil },
			}, queued)
			if err != nil {
				t.Fatalf("new machine: %v", err)
			}
			wantEvents := func(step string, want ...string) {
				t.Helper()
				if got := workers.sent(); !slices.Equal(got, want) {
					t.Fatalf("%s queued the worker events %q, want %q", step, got, want)
				}
			}
			runOn := func(session, launch string) {
				t.Helper()
				if err := m.StartTaskProcess(ctx, "", nil); err != nil {
					t.Fatalf("start the task's process for %s: %v", session, err)
				}
				generation := m.Claim().Generation
				for _, ev := range []supervise.Event{
					supervise.StreamHello{Claim: queued.Token, Generation: generation},
					supervise.RequestRegister{Claim: queued.Token, Generation: generation, Session: session,
						SessionFile: "/state/sessions/" + session + ".jsonl", CapabilityHash: []byte("capability"), PluginContract: 1},
					supervise.RequestReady{Claim: queued.Token, Generation: generation, Session: session},
				} {
					if err := m.Handle(ctx, ev); err != nil {
						t.Fatalf("%T of %s: %v", ev, session, err)
					}
					testwait.Returns(t, "the decisions in flight of the machine that took the event to end", m.Wait)
				}
				wantEvents("the launch of "+session, launch)
			}

			runOn("ses-1", "launch implementer ses-1 fresh")
			running := m.Claim()
			if err := tc.stop(ctx, m); err != nil {
				t.Fatalf("stop the ready process: %v", err)
			}
			stopped, found, err := s.ReadClaim(ctx, queued.Token)
			if err != nil || !found {
				t.Fatalf("read the stopped claim: found %t, %v", found, err)
			}
			if stopped.State != supervise.StateQueued || stopped.Role != tc.role || stopped.Session != tc.session ||
				stopped.Generation != running.Generation || stopped.Locator == nil ||
				stopped.Locator.Incarnation != running.Locator.Incarnation || stopped.ProcessEndedAt().IsZero() {
				t.Fatalf("the stop stored %+v, want %s queued on session %q with the locator and the end of the process %+v",
					stopped, tc.role, tc.session, running.Locator)
			}
			wantEvents("the stop", "end implementer ses-1 ")

			writeStopAgain := func(step string) {
				t.Helper()
				if _, err := s.PutClaim(ctx, supervise.StoredClaim(stopped)); err != nil {
					t.Fatalf("%s: %v", step, err)
				}
				wantEvents(step)
			}
			writeStopAgain("the stop written again")
			runOn(tc.next, tc.launch)
			writeStopAgain("the stop written again over the next process")
		})
	}
}
