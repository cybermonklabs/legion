package store

import (
	"context"
	"errors"
	"log/slog"
	"reflect"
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

func machineOn(t *testing.T, s *Store, c supervise.Claim, processes *fake.Runtime) *supervise.Machine {
	t.Helper()
	conns := fake.NewConns()
	conns.Register(c.Token, fake.NewConn())
	m, err := supervise.NewMachine(t.Context(), supervise.Deps{
		Runtime: processes, Conns: conns, Store: s, Specs: bareSpecs{}, Clock: stillClock{},
		Log:    slog.New(slog.DiscardHandler),
		Limits: supervise.Limits{LaunchFailures: 3, PromptFailures: 3, PromptRetires: 2},
		Timeouts: supervise.Timeouts{Boot: time.Minute, RegistrationIntervals: 3, RPC: 5 * time.Second,
			Probe: 30 * time.Second, Stop: 10 * time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: 1,
		RefreshGate:    supervise.NewRefreshGate(0),
		WorkerRelease:  "v1",
		WorkerEvent:    func(context.Context, workerevent.Event) error { return nil },
	}, c)
	if err != nil {
		t.Fatalf("new machine: %v", err)
	}
	return m
}

func TestAMachineThatMissedItsClaimsMoveLaunchesNothingInItsFormerTree(t *testing.T) {
	t.Parallel()
	s := migratedStore(t)
	before, after := launchedClaimMovedToAnotherTree(t, s)
	processes := fake.NewRuntime()
	m := machineOn(t, s, before, processes)
	if err := m.StartTaskProcess(t.Context(), "", false, supervise.EndsWithIssue, nil); !errors.Is(err, ErrStaleWriter) {
		t.Errorf("a launch written from the former tree = %v, want ErrStaleWriter", err)
	}
	if calls := processes.Calls(); len(calls) != 0 {
		t.Errorf("the refused launch called the runtime: %+v", calls)
	}
	if got := m.Claim(); got.Tree != after.Tree || got.Generation != after.Generation {
		t.Fatalf("after the refusal the machine holds tree %s at generation %d, want its row's tree %s at generation %d",
			got.Tree, got.Generation, after.Tree, after.Generation)
	}
}

func TestAMachineBehindItsRowTakesOverNoRecoveredProcessAndReadsTheRow(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		rows func(before, after supervise.Claim) (held, row supervise.Claim)
	}{
		{"it holds the former tree", func(before, after supervise.Claim) (held, row supervise.Claim) { return before, after }},
		{"it holds an earlier launch", func(_, after supervise.Claim) (held, row supervise.Claim) {
			row = after
			row.Generation++
			return after, row
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			s := migratedStore(t)
			held, row := tc.rows(launchedClaimMovedToAnotherTree(t, s))
			held.State, row.State = supervise.StateLaunching, supervise.StateLaunching
			launchTask(t, s, held)
			launches, err := s.TaskClaimLaunches(ctx, held.Token)
			if err != nil || len(launches) != 1 {
				t.Fatalf("read the task launch of %s: %+v, %v", held.Token, launches, err)
			}
			bound := launches[0]
			if err := s.BindTaskProcess(ctx, bound, held.Generation); err != nil {
				t.Fatalf("bind the task launch to generation %d: %v", held.Generation, err)
			}
			if _, err := putOwnerChange(ctx, s, held, &row); err != nil {
				t.Fatalf("write the row in tree %s at generation %d: %v", row.Tree, row.Generation, err)
			}
			m := machineOn(t, s, held, fake.NewRuntime())
			recovered := *tmuxClaim(held.Token).Locator
			bindings := supervise.WithTaskProcessAdoption(ctx, map[string]*runtime.Locator{bound.BindingID: nil})
			wantStaleWriter(t, s, held.Token, func() error { return m.AdoptTaskProcess(bindings, held.Generation, recovered) })
			if got := m.Claim(); got.Tree != row.Tree || got.Generation != row.Generation || got.Locator != nil {
				t.Errorf("after the refusal the machine holds tree %s at generation %d with the process %+v, want its row's tree %s at generation %d and none",
					got.Tree, got.Generation, got.Locator, row.Tree, row.Generation)
			}
			if saved, err := s.ReadTaskLaunch(ctx, bound.TaskLaunch, bound.TeamRun); err != nil || saved.ProcessLocator != nil {
				t.Errorf("after the refusal the task launch holds the process %+v, %v, want none", saved.ProcessLocator, err)
			}
		})
	}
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
		end     string
	}{
		{
			name: "the next launch resumes the session",
			stop: func(ctx context.Context, m *supervise.Machine) error {
				return m.StopReadyTaskProcess(ctx, m.Claim())
			},
			role: claim.RoleImplementer, session: "ses-1",
			next: "ses-1", launch: "launch implementer ses-1 resume", end: "end implementer ses-1 ",
		},
		{
			name: "the next launch has another role and a fresh session",
			stop: func(ctx context.Context, m *supervise.Machine) error {
				return m.EndIncompatibleTaskSession(ctx, m.Claim(), supervise.EndsWithIssue, claim.RoleReviewer, "the next task has another role")
			},
			role: claim.RoleReviewer, session: "",
			next: "ses-2", launch: "launch reviewer ses-2 fresh", end: "end reviewer ses-2 ",
		},
	} {
		for _, admission := range []struct {
			name string
			task bool
		}{
			{"task launch", true},
			{"older keyed claim", false},
		} {
			t.Run(tc.name+"/"+admission.name, func(t *testing.T) {
				ctx := t.Context()
				s := migratedStore(t)
				workers := publishWorkers(s)
				recordIssue(t, s, taskClaimIssue, stateProject)
				openTree(t, s, taskClaimIssue)
				queued := stateClaim(t, taskClaimIssue, claim.RoleImplementer, supervise.StateQueued)
				if admission.task {
					launchTask(t, s, queued)
					if err := s.AdmitTaskClaim(ctx, queued); err != nil {
						t.Fatalf("admit the task's claim: %v", err)
					}
				} else if _, err := s.AdmitClaim(ctx, queued); err != nil {
					t.Fatalf("admit the older keyed claim: %v", err)
				}
				m := machineOn(t, s, queued, fake.NewRuntime())
				readClaim := func() supervise.Claim {
					t.Helper()
					c, found, err := s.ReadClaim(ctx, queued.Token)
					if err != nil || !found {
						t.Fatalf("read the claim: found %t, %v", found, err)
					}
					return c
				}
				wantEvents := func(step string, want ...string) {
					t.Helper()
					if got := workers.sent(); !slices.Equal(got, want) {
						t.Fatalf("%s queued the worker events %q, want %q", step, got, want)
					}
				}
				runOn := func(session, launch string) {
					t.Helper()
					if err := m.StartTaskProcess(ctx, "", false, supervise.EndsWithIssue, nil); err != nil {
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
				stopped := readClaim()
				if stopped.State != supervise.StateQueued || stopped.Role != tc.role || stopped.Session != tc.session ||
					stopped.Generation != running.Generation || stopped.Locator == nil ||
					stopped.Locator.Incarnation != running.Locator.Incarnation || stopped.ProcessEndedAt().IsZero() {
					t.Fatalf("the stop stored %+v, want %s queued on session %q with the locator and the end of the process %+v",
						stopped, tc.role, tc.session, running.Locator)
				}
				wantEvents("the stop", "end implementer ses-1 ")

				writeStopAgain := func(step string, replay, want supervise.Claim) {
					t.Helper()
					over, err := s.PutClaim(ctx, supervise.StoredClaim(replay))
					if err != nil || over != want.Over {
						t.Fatalf("%s: over %t, %v, want over %t and no error", step, over, err, want.Over)
					}
					if got := readClaim(); !reflect.DeepEqual(got, want) {
						t.Fatalf("%s stored %+v, want the current claim unchanged: %+v", step, got, want)
					}
					wantEvents(step)
				}
				writeStopAgain("the stop written again", stopped, stopped)
				runOn(tc.next, tc.launch)
				replacement := readClaim()
				if replacement.State != supervise.StateReady || replacement.Role != tc.role || replacement.Session != tc.next ||
					replacement.Generation <= running.Generation || replacement.Locator == nil ||
					replacement.Locator.Incarnation == running.Locator.Incarnation || replacement.ProcessEnded != (supervise.EndedProcess{}) {
					t.Fatalf("the replacement stored %+v, want %s ready on session %q with a new process and no end",
						replacement, tc.role, tc.next)
				}
				for range 2 {
					writeStopAgain("the old stop over the replacement", stopped, replacement)
				}
				workerPublication := s.workerEvents.Load()
				s.workerEvents.Store(nil)
				writeStopAgain("the old stop without publication callbacks", stopped, replacement)
				s.workerEvents.Store(workerPublication)

				sameGeneration := stopped
				sameGeneration.Generation, sameGeneration.ProcessEnded.Generation = replacement.Generation, replacement.Generation
				writeStopAgain("the earlier incarnation at the current generation", sameGeneration, replacement)

				earlierGeneration := stopped
				earlierGeneration.Locator = replacement.Locator
				earlierGeneration.ProcessEnded.Incarnation = replacement.Locator.Incarnation
				writeStopAgain("the earlier generation with the current incarnation", earlierGeneration, replacement)

				withoutLocator := stopped
				withoutLocator.Locator, withoutLocator.ProcessEnded = nil, supervise.EndedProcess{}
				writeStopAgain("the earlier stop without a locator", withoutLocator, replacement)

				if err := m.StopReadyTaskProcess(ctx, m.Claim()); err != nil {
					t.Fatalf("stop the replacement process: %v", err)
				}
				replacementStopped := readClaim()
				if replacementStopped.State != supervise.StateQueued || replacementStopped.Role != tc.role ||
					replacementStopped.Session != tc.next || replacementStopped.Generation != replacement.Generation ||
					!reflect.DeepEqual(replacementStopped.Locator, replacement.Locator) || replacementStopped.ProcessEndedAt().IsZero() {
					t.Fatalf("the replacement stop stored %+v, want its session, generation, locator and process end",
						replacementStopped)
				}
				wantEvents("the replacement's real stop", tc.end)
				if err := m.StopReadyTaskProcess(ctx, m.Claim()); err != nil {
					t.Fatalf("repeat the replacement stop: %v", err)
				}
				wantEvents("the replacement stopped again")
				writeStopAgain("the replacement stop written again", replacementStopped, replacementStopped)
				writeStopAgain("the old stop after the replacement ended", stopped, replacementStopped)

				freshEnd := replacementStopped
				freshEnd.Generation++
				locator := *freshEnd.Locator
				locator.Incarnation = "a-new-process-that-ended-before-its-locator-was-saved"
				freshEnd.Locator = &locator
				freshEnd.ProcessEnded.Generation = freshEnd.Generation
				freshEnd.ProcessEnded.Incarnation = locator.Incarnation
				if _, err := putOwnerChange(ctx, s, replacementStopped, &freshEnd); err != nil {
					t.Fatalf("save a fresh generation's process end: %v", err)
				}
				if got := readClaim(); got.Generation != freshEnd.Generation || !reflect.DeepEqual(got.Locator, freshEnd.Locator) ||
					got.ProcessEndedAt().IsZero() {
					t.Fatalf("the fresh process end stored %+v, want generation %d and incarnation %q ended",
						got, freshEnd.Generation, locator.Incarnation)
				}
				wantEvents("a fresh process end before its launch was registered")
			})
		}
	}
}
