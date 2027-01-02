package daemon

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// taskRunPlace is where a task's process runs under a launcher: a pod of the Agent Sandbox runtime
// (runtime.kubernetes), or an Agent Substrate actor (runtime actors). Both runtimes are
// runtime.TaskPodPlacement, so the daemon binds a task's start in either one to the start it
// prepared there (task_start.go).
type taskRunPlace struct {
	name string
	// uid is the pod's or the actor's UID, the pod UID of its launchers (IssuePod).
	uid     string
	runtime func(*fake.Runtime) runtime.Runtime
	at      func(token claim.Token, role claim.Role, generation uint64) runtime.Locator
	// says is how an error names the place.
	says string
}

var sandboxTaskRun = taskRunPlace{
	name: "kubernetes", uid: "recovery-pod", says: "pod recovery-pod",
	runtime: func(rt *fake.Runtime) runtime.Runtime {
		return &assignedTaskPodRuntime{productionPodRuntime{Runtime: rt}}
	},
	at: func(token claim.Token, _ claim.Role, generation uint64) runtime.Locator {
		return runtime.Locator{Claim: token, Runtime: runtime.RuntimeSandbox, Incarnation: runtime.SandboxIncarnation("recovery-pod", generation),
			Sandbox: &runtime.SandboxLocator{Namespace: "test", Name: "issue-sandbox", PodUID: "recovery-pod",
				Container: runtime.IssuePodContainer, Generation: generation}}
	},
}

var actorTaskRun = taskRunPlace{
	name: "actors", uid: "recovery-actor-uid", says: "actor legion/legion-209-actor",
	runtime: func(rt *fake.Runtime) runtime.Runtime {
		return &productionPodRuntime{Runtime: rt}
	},
	at: func(token claim.Token, role claim.Role, generation uint64) runtime.Locator {
		return runtime.Locator{Claim: token, Runtime: runtime.RuntimeActors, Incarnation: runtime.ActorIncarnation("recovery-actor-uid", generation),
			Actor: &runtime.ActorLocator{Atespace: "legion", Name: "legion-209-actor", UID: "recovery-actor-uid",
				Role: role, RoleGeneration: generation}}
	},
}

// runElsewhere is the same run in another pod or actor that has the same UID.
func runElsewhere(loc runtime.Locator) runtime.Locator {
	switch {
	case loc.Sandbox != nil:
		pod := *loc.Sandbox
		pod.Name = "foreign-sandbox"
		loc.Sandbox = &pod
	case loc.Actor != nil:
		actor := *loc.Actor
		actor.Name = "foreign-actor"
		loc.Actor = &actor
	}
	return loc
}

// launcherRunStarts starts a task's process under a launcher at its place, as both runtimes do: it
// runs the start's preparation with the locator of that run before the process starts
// (runtime/actors/spawn.go, runtime/sandbox/relaunch.go).
type launcherRunStarts struct {
	*productionPodRuntime
	place taskRunPlace
}

func (r *launcherRunStarts) Spawn(ctx context.Context, spec runtime.SpawnSpec) (runtime.Locator, error) {
	if spec.PrepareTaskPodStart == nil {
		return runtime.Locator{}, errors.New("the task's start under a launcher asked for no preparation")
	}
	loc := r.place.at(spec.Claim, spec.Role, spec.Generation)
	if err := spec.PrepareTaskPodStart(ctx, loc); err != nil {
		return runtime.Locator{}, errors.Join(runtime.ErrTaskPreparation, err)
	}
	r.Runtime.ScriptSpawn(fake.SpawnResult{Locator: loc})
	return r.Runtime.Spawn(ctx, spec)
}

// A task's start in an actor binds its launch to the start it prepared in the actor, and then to the
// process the claim records there, as a start in a pod does: the actor runtime runs the preparation
// with its actor locator (runtime/actors/spawn.go), and the daemon binds it with BindPreparedTaskPod.
// The pod is the control: the actor case fails where the binding takes only a pod's locator, at the
// start, whose preparation refuses.
func TestATaskStartInAnActorBindsItsLaunchAsOneInAPodDoes(t *testing.T) {
	t.Parallel()
	for _, place := range []taskRunPlace{sandboxTaskRun, actorTaskRun} {
		t.Run(place.name, func(t *testing.T) {
			t.Parallel()
			task := dispatch.WorkflowTask{ID: "check", Role: "reviewer", Type: "review", Repository: pacedLaunchRepo, PullRequest: pacedLaunchPull}
			p := newPacedLaunchRig(t, task, func(s *dispatch.WorkflowSnapshot) {
				s.PullRequests = openPullAt(pacedLaunchHead)
			})
			p.sup.deps.Runtime = &launcherRunStarts{productionPodRuntime: &productionPodRuntime{Runtime: p.rt, startPod: place.uid}, place: place}
			p.sup.deps.Specs = pacedPodSpecs{}
			p.deliverSettled()
			p.started(pacedLaunchHead)
			spec := p.rt.CallsOf("Spawn")[0].Spec
			want := place.at(spec.Claim, spec.Role, spec.Generation)
			launch := p.launch()
			c, found, err := p.st.ReadClaim(t.Context(), launch.Claim)
			if err != nil || !found || c.Generation != launch.ProcessGeneration || !reflect.DeepEqual(c.Locator, &want) ||
				!reflect.DeepEqual(launch.ProcessLocator, &want) || launch.PreparedPod != nil || launch.EndedAt != nil {
				t.Fatalf("the task's start in %s left the launch %+v and its claim at generation %d in %+v (found %t, %v), "+
					"want both bound to the process in %s", want.Label(), launch, c.Generation, c.Locator, found, err, want.Label())
			}
		})
	}
}

// preparedRunAtBoot is a runtime at the daemon's boot whose launcher reports the run of one generation
// of a task start it prepared, and says whether the process scope of that run has ended.
type preparedRunAtBoot struct {
	*fake.Runtime
	loc        runtime.Locator
	generation uint64
	ended      bool
	at         time.Time
}

func (r *preparedRunAtBoot) FindTaskProcess(_ context.Context, token claim.Token, generation uint64) (runtime.Locator, bool, error) {
	if token != r.loc.Claim || generation != r.generation {
		return runtime.Locator{}, false, nil
	}
	return r.loc, true, nil
}

func (r *preparedRunAtBoot) NativeIssuePod(context.Context, string) (string, error) {
	return r.loc.LauncherID(), nil
}

func (r *preparedRunAtBoot) NativeTaskScopeEnd(_ context.Context, loc runtime.Locator, generation uint64, _ *time.Time) (bool, error) {
	return r.ended && loc.Incarnation == r.loc.Incarnation && generation == r.generation, nil
}

func (r *preparedRunAtBoot) Probe(_ context.Context, loc runtime.Locator) (runtime.Observation, error) {
	return runtime.Observation{Kind: runtime.Gone, Locator: loc, At: r.at}, nil
}

// At its boot the daemon finds a task start that it prepared and bound in an actor and whose process
// the claim never recorded. When the actor's launcher proves that the run ended, the boot records the
// end of that start, also after the release before cleared the launch's generation, as for a start in
// a pod (boot_relaunch.go recoverUnfinishedTaskProcess). When the launcher proves no end, the launch
// stays bound, and the error names the actor. The pod is the control: the actor case fails where the
// boot takes only a pod's prepared start.
func TestABootEndsATaskStartPreparedInAnActorAsOneInAPod(t *testing.T) {
	t.Parallel()
	for _, place := range []taskRunPlace{sandboxTaskRun, actorTaskRun} {
		for _, tc := range []struct {
			name            string
			released, ended bool
		}{
			{"its launcher proves the end", false, true},
			{"the release before cleared its generation", true, true},
			{"its launcher proves no end", false, false},
		} {
			t.Run(place.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				r := newTaskStartRecovery(t, supervise.StateQueued, 1, custodyTestIssue)
				loc := place.at(r.launch.Claim, claim.RoleImplementer, 1)
				if err := r.st.BindPreparedTaskPod(ctx, r.launch, loc); err != nil {
					t.Fatalf("bind the start prepared in %s: %v", loc.Label(), err)
				}
				if tc.released {
					if _, err := r.st.Pool().Exec(ctx, `update task_agent_launches set process_generation = 0 where binding_id = $1::uuid`, r.launch.BindingID); err != nil {
						t.Fatal(err)
					}
				}
				runs := &preparedRunAtBoot{Runtime: r.rt, loc: loc, generation: 1, ended: tc.ended, at: time.Unix(1_800_000_000, 0).UTC()}
				r.boot = &supervision{log: quietLogger(), supervisor: r.sup, runtime: runs}
				m, found := r.sup.Machine(r.launch.Claim)
				if !found {
					t.Fatal("the supervisor holds no machine of the claim")
				}
				_, err := r.boot.recoverUnfinishedTaskProcess(ctx, m, true)
				launch, c := r.saved()
				if !tc.ended {
					if err == nil || !strings.Contains(err.Error(), place.says+" has not proved the end of launch "+loc.Incarnation) ||
						launch.EndedAt != nil || launch.ProcessGeneration != 1 || !reflect.DeepEqual(launch.PreparedPod, &loc) {
						t.Fatalf("a run in %s whose end its launcher did not prove left the launch %+v and the error %v, "+
							"want the launch bound to its prepared start and an error that names %q", loc.Label(), launch, err, place.says)
					}
					return
				}
				if err != nil || launch.EndedAt == nil || !launch.EndedAt.Equal(runs.at) || launch.ProcessGeneration != 1 ||
					!reflect.DeepEqual(launch.ProcessLocator, &loc) || launch.PreparedPod != nil || c.State != supervise.StateQueued {
					t.Fatalf("the boot left the start prepared in %s as the launch %+v with its claim %s (%v), "+
						"want it ended at %s at generation 1 with its process in %s", loc.Label(), launch, c.State, err, runs.at, loc.Label())
				}
			})
		}
	}
}

// preparedAbsenceAtBoot is a runtime at the daemon's boot whose launcher reports no run of the
// generation of a task start it prepared (a clean miss), and which reads that prepared start as the
// runtime of a pod or an actor does (runtime.PreparedTaskPodReader): absent when its launcher, on a
// later connection, proved that nothing of it was left.
type preparedAbsenceAtBoot struct {
	*fake.Runtime
	loc    runtime.Locator
	absent bool
	read   []runtime.Locator
}

func (r *preparedAbsenceAtBoot) FindTaskProcess(context.Context, claim.Token, uint64) (runtime.Locator, bool, error) {
	return runtime.Locator{}, false, nil
}

func (r *preparedAbsenceAtBoot) ReadPreparedTaskStart(_ context.Context, loc runtime.Locator) (found, absent bool, err error) {
	r.read = append(r.read, loc)
	return false, r.absent && reflect.DeepEqual(loc, r.loc), nil
}

func (r *preparedAbsenceAtBoot) ReadLegacyTaskStart(context.Context, claim.Token) (bool, error) {
	return false, nil
}

// At its boot the daemon finds a task start that it prepared and bound in an actor, on a connection of
// the role's launcher, and whose launcher now reports no run of that generation. When the runtime
// reads the prepared start absent (actors.Runtime.ReadPreparedTaskStart), the boot clears the launch,
// so that the task can start again, as for a start in a pod. When the runtime proves nothing, the
// launch stays bound to its prepared start, and the error says that the launcher has not accounted
// for it. The pod is the control.
func TestABootClearsATaskStartPreparedInAnActorThatTheRuntimeReadsAbsent(t *testing.T) {
	t.Parallel()
	for _, place := range []taskRunPlace{sandboxTaskRun, actorTaskRun} {
		for _, tc := range []struct {
			name   string
			absent bool
		}{{"the runtime reads it absent", true}, {"the runtime proves nothing", false}} {
			t.Run(place.name+"/"+tc.name, func(t *testing.T) {
				t.Parallel()
				ctx := t.Context()
				r := newTaskStartRecovery(t, supervise.StateQueued, 1, custodyTestIssue)
				loc := place.at(r.launch.Claim, claim.RoleImplementer, 1)
				loc.PreparedOn = &runtime.LauncherConnection{LauncherID: "role-implementer-" + place.uid, ConnectionID: "connection-1",
					PreparedAt: time.Unix(1_800_000_000, 0).UTC()}
				if err := r.st.BindPreparedTaskPod(ctx, r.launch, loc); err != nil {
					t.Fatalf("bind the start prepared in %s: %v", loc.Label(), err)
				}
				runs := &preparedAbsenceAtBoot{Runtime: r.rt, loc: loc, absent: tc.absent}
				r.boot = &supervision{log: quietLogger(), supervisor: r.sup, runtime: runs}
				m, found := r.sup.Machine(r.launch.Claim)
				if !found {
					t.Fatal("the supervisor holds no machine of the claim")
				}
				_, err := r.boot.recoverUnfinishedTaskProcess(ctx, m, true)
				launch, _ := r.saved()
				if len(runs.read) != 1 || !reflect.DeepEqual(runs.read[0], loc) {
					t.Fatalf("the boot read the prepared starts %+v, want the one prepared in %s", runs.read, loc.Label())
				}
				if tc.absent {
					if err != nil || launch.ProcessGeneration != 0 || launch.PreparedPod != nil || launch.EndedAt != nil {
						t.Fatalf("the boot left the start prepared in %s, which the runtime read absent, as the launch %+v (%v), "+
							"want it cleared with no end, so that the task starts again", loc.Label(), launch, err)
					}
					return
				}
				if err == nil || !strings.Contains(err.Error(), "has not accounted for bound task launch") ||
					launch.ProcessGeneration != 1 || !reflect.DeepEqual(launch.PreparedPod, &loc) || launch.EndedAt != nil {
					t.Fatalf("the boot left the start prepared in %s, of which the runtime proved nothing, as the launch %+v and the error %v, "+
						"want the launch bound to its prepared start and an error that it is not accounted for", loc.Label(), launch, err)
				}
			})
		}
	}
}

// An actor task's process that could not prepare its checkout passes its recovery notice on to the
// next launch, as one in a pod does: see testTaskRecoversItsNoticeAfterAnObservedCheckoutMismatch.
func TestActorTaskRecoversItsNoticeAfterAnObservedCheckoutMismatch(t *testing.T) {
	testTaskRecoversItsNoticeAfterAnObservedCheckoutMismatch(t, actorTaskRun)
}
