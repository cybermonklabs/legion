package daemon

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

// taskLaunchOf is the launch of the task withTask gives the claim.
func taskLaunchOf(c supervise.Claim) claim.TaskLaunch {
	return claim.TaskLaunch{Issue: podUpdateIssue, Task: "task-" + string(c.Role), Attempt: "1", Launch: 1}
}

// readEnds is the task reconcile's reading of the round's issue: the open launches given, each bound to
// its claim's process.
func readEnds(ends ...taskEnd) *taskEnds {
	return &taskEnds{issues: map[string][]taskEnd{podUpdateIssue: ends}}
}

func launchEnd(c supervise.Claim, launch claim.TaskLaunch, ended bool) taskEnd {
	return taskEnd{launch: launch, claim: c.Token, generation: c.Generation, session: c.Session, ended: ended}
}

func taskEndOf(c supervise.Claim, ended bool) taskEnd {
	return launchEnd(c, taskLaunchOf(c), ended)
}

// startedRun is the launcher's run of the claim, whose agent had the task's launch at the end of its last turn.
func startedRun(c supervise.Claim) *taskwayRuns {
	runs := launcherRuns([]supervise.Claim{c})
	runs.began(c.Token, c.Generation, taskLaunchOf(c))
	return runs
}

// nextLaunchOpen is the reading after Dispatch took the report of the claim's task and bound the next launch to the
// same process.
func nextLaunchOpen(c supervise.Claim) *taskEnds {
	next := taskLaunchOf(c)
	next.Launch = 2
	return readEnds(taskEndOf(c, true), launchEnd(c, next, false))
}

// stoppedByAsk is the claim as a person's or the controller's stop leaves it: its session ended and the
// stop's mark holds (supervise's askedStopEnd).
func stoppedByAsk(c supervise.Claim) supervise.Claim {
	c.State, c.StoppedStartRow = supervise.StateQueued, 41
	return c
}

func TestAnUnfinishedTaskHoldsTheRoundsPodWithNoTimeLimit(t *testing.T) {
	t.Parallel()
	// Long after any bound: no time ends the hold of an unfinished task.
	later := podUpdateStart.Add(72 * time.Hour)
	implementer := func(t *testing.T) supervise.Claim { return roundMember(t, claim.RoleImplementer, podUpdatePod) }
	tests := []struct {
		name  string
		claim func(t *testing.T) supervise.Claim
		runs  func(c supervise.Claim) *taskwayRuns
		ends  func(c supervise.Claim) *taskEnds
		held  bool
	}{
		{
			name:  "a plugin agent idle between turns, or in a declared wait, keeps its begun task's delivery and holds the pod",
			claim: func(t *testing.T) supervise.Claim { return withTask(implementer(t)) },
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
			held:  true,
		},
		{
			name:  "a plugin agent's begun task holds the pod before the task reconcile reads the issue",
			claim: func(t *testing.T) supervise.Claim { return withTask(implementer(t)) },
			ends:  func(supervise.Claim) *taskEnds { return &taskEnds{} },
			held:  true,
		},
		{
			name:  "a plugin agent whose report Dispatch took holds nothing while idle, though its delivery is not yet dropped",
			claim: func(t *testing.T) supervise.Claim { return withTask(implementer(t)) },
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, true)) },
		},
		{
			name:  "a plugin agent whose task launch is no longer open holds nothing",
			claim: func(t *testing.T) supervise.Claim { return withTask(implementer(t)) },
			ends:  func(supervise.Claim) *taskEnds { return readEnds() },
		},
		{
			name:  "a plugin agent whose process exited holds nothing with its unfinished task",
			claim: func(t *testing.T) supervise.Claim { return stoppedProcess(withTask(implementer(t))) },
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
		},
		{
			name:  "a stop that a person or the controller asked for ends a plugin agent's hold",
			claim: func(t *testing.T) supervise.Claim { return stoppedByAsk(withTask(implementer(t))) },
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
		},
		{
			name:  "an agent the launcher runs, idle between turns, holds the pod while the task it began is unfinished",
			claim: implementer,
			runs:  startedRun,
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
			held:  true,
		},
		{
			name:  "an agent the launcher runs holds the pod with the launch bound to its run, after the daemon's restart",
			claim: implementer,
			runs:  func(c supervise.Claim) *taskwayRuns { return unreadLauncherRuns([]supervise.Claim{c}) },
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
			held:  true,
		},
		{
			name:  "an idle agent the launcher runs, whose turns named no task, holds nothing for the launch bound to its run, also after the daemon's restart",
			claim: implementer,
			runs:  func(c supervise.Claim) *taskwayRuns { return launcherRuns([]supervise.Claim{c}) },
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
		},
		{
			name:  "an agent the launcher runs holds the pod after the daemon's restart, before the task reconcile reads the issue",
			claim: implementer,
			runs:  func(c supervise.Claim) *taskwayRuns { return unreadLauncherRuns([]supervise.Claim{c}) },
			ends:  func(supervise.Claim) *taskEnds { return &taskEnds{} },
			held:  true,
		},
		{
			name:  "an agent the launcher runs whose report Dispatch took holds nothing while idle",
			claim: implementer,
			runs:  startedRun,
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, true)) },
		},
		{
			name:  "an idle agent the launcher runs holds nothing for a new launch after the task it began ended",
			claim: implementer,
			runs:  startedRun,
			ends:  nextLaunchOpen,
		},
		{
			name:  "an agent the launcher runs holds the pod for a new launch in the turn after the task it began ended",
			claim: func(t *testing.T) supervise.Claim { return inState(implementer(t), supervise.StateWorking) },
			runs:  startedRun,
			ends:  nextLaunchOpen,
			held:  true,
		},
		{
			name:  "an agent the launcher runs holds the pod for a new launch until the end of the turn that can have begun it comes",
			claim: implementer,
			runs: func(c supervise.Claim) *taskwayRuns {
				runs := launcherRuns([]supervise.Claim{c}, c)
				runs.began(c.Token, c.Generation, taskLaunchOf(c))
				return runs
			},
			ends: nextLaunchOpen,
			held: true,
		},
		{
			name:  "an agent the launcher runs whose process exited holds nothing with its unfinished task",
			claim: func(t *testing.T) supervise.Claim { return stoppedProcess(implementer(t)) },
			runs:  startedRun,
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
		},
		{
			name:  "a stop that a person or the controller asked for ends the hold of an agent the launcher runs",
			claim: func(t *testing.T) supervise.Claim { return stoppedByAsk(implementer(t)) },
			runs:  startedRun,
			ends:  func(c supervise.Claim) *taskEnds { return readEnds(taskEndOf(c, false)) },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			c := tc.claim(t)
			group := []supervise.Claim{c, roundMember(t, claim.RoleTester, podUpdatePod)}
			clock := roundClock{now: later, tasks: tc.ends(c)}
			if tc.runs != nil {
				clock.runs = tc.runs(c)
			}
			s := &supervision{supervisor: &supervisor{}, log: quietLogger()}

			holds := s.readRoundHolds(t.Context(), group, podUpdateRound, clock)
			var want []string
			if tc.held {
				want = []string{holdName(t, claim.RoleImplementer)}
			}
			if !slices.Equal(holds.tasks, want) {
				t.Errorf("the round's holds name the unfinished tasks of %v, want %v", holds.tasks, want)
			}
			wait := s.readReplacement(t.Context(), group, podUpdateRound, clock).wait
			switch {
			case tc.held && wait != waitsForHolds:
				t.Errorf("72 hours on, the walk reads wait %d, want waitsForHolds: no bound ends an unfinished task's hold", wait)
			case !tc.held && wait == waitsForHolds:
				t.Errorf("the walk reads waitsForHolds with holds %+v, want the pod free", holds)
			}
			if tc.held {
				if got := holds.attributes(); len(got) < 2 || got[0] != "unfinishedTask" {
					t.Errorf("the hold line's attributes are %v, want unfinishedTask first", got)
				}
			}
		})
	}
}

func TestALegacyServedPlanEntryHoldsItsPodBetweenTurns(t *testing.T) {
	t.Parallel()
	const role, entry = claim.RoleImplementer, int64(7)
	rig := newPodUpdateRig(t, readyWorker(role))
	worker := rig.claimOf(role)
	worker.UpdateRound = podUpdateRound
	worker.ServingGeneration, worker.ServedEntry = 1, entry
	worker.Pending = nil
	version := record.PlanVersion{Issue: worker.Issue, Generation: 1, Version: 1, GivenAt: rig.clock.Now(),
		Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, worker.Issue, claim.RoleArchitect)}
	task := record.PlanTask{Issue: worker.Issue, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Finish the implementation.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Branch: claim.IssueBranch(worker.Issue)}
	step := record.PlanStep{Issue: worker.Issue, Generation: 1, Task: task.Task, Position: 1,
		Role: string(role), Type: record.BuiltinDeployment.Roles[string(role)].Type, Agent: claim.RoleAgentName(role)}
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
			return err
		}
		id := storedTaskID(t, tx, rig.records, worker.Issue, 1, task.Task)
		_, err := rig.records.StartRun(ctx, tx, id, task.Place, record.RunStart{
			Claim: worker.Token, StartedAt: version.GivenAt, Entry: record.RunEntry{Entry: entry, Task: task.BlockText},
			Record: func(record.StepRef) record.StepRecord {
				return record.StepRecord{Task: task.Task, Step: 1, Kind: record.PlaceStep, Role: string(role),
					Agent: string(worker.Token), Generation: 1, StartedAt: &version.GivenAt, Session: &worker.Session}
			},
		})
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantHeld := func(c supervise.Claim, held bool) {
		t.Helper()
		reading := rig.s.readReplacement(rig.ctx, []supervise.Claim{c}, podUpdateRound, rig.s.roundClockNow())
		if got := reading.wait == waitsForHolds && len(reading.holds.tasks) == 1; got != held {
			t.Errorf("legacy entry %d on process %d gives hold %v, want %v for the retained unfinished task: wait=%v tasks=%v",
				c.ServedEntry, c.Generation, got, held, reading.wait, reading.holds.tasks)
		}
	}
	wantHeld(worker, true)
	other := worker
	other.ServedEntry = entry + 1
	wantHeld(other, false)
	other = worker
	other.Session = "another-session"
	wantHeld(other, false)
	gone := worker
	gone.ProcessGone = true
	wantHeld(gone, false)
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		run, _, err := rig.records.RunOfEntry(ctx, tx, worker.Issue, 1, worker.Token, role, entry)
		if err != nil {
			return err
		}
		_, _, err = rig.records.EndRun(ctx, tx, run.Ref, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	wantHeld(worker, false)
}

func TestALegacyJoinedStepHoldsItsPodAfterTheLeadReports(t *testing.T) {
	t.Parallel()
	roles := []claim.Role{claim.RoleTester, claim.RoleReviewer, claim.RoleImplementer}
	rig := newPodUpdateRig(t, readyWorker(roles[0]), readyWorker(roles[1]), readyWorker(roles[2]))
	const generation, entry = 1, int64(7)
	workers := make([]supervise.Claim, len(roles))
	steps := make([]record.PlanStep, len(roles))
	runs := make([]record.Run, len(roles))
	now := rig.clock.Now()
	version := record.PlanVersion{Issue: podUpdateIssue, Generation: generation, Version: 1, GivenAt: now,
		Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, podUpdateIssue, claim.RoleArchitect)}
	task := record.PlanTask{Issue: podUpdateIssue, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Finish the task.",
		State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Branch: claim.IssueBranch(podUpdateIssue)}
	for i, role := range roles {
		worker := rig.claimOf(role)
		worker.UpdateRound = podUpdateRound
		worker.ServingGeneration, worker.ServedEntry, worker.Pending = generation, entry, nil
		workers[i] = worker
		steps[i] = record.PlanStep{Issue: podUpdateIssue, Generation: generation, Task: task.Task, Position: i + 1,
			Role: string(role), Type: record.BuiltinDeployment.Roles[string(role)].Type, Agent: claim.RoleAgentName(role), Together: i == 1}
	}
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := rig.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, steps); err != nil {
			return err
		}
		id := storedTaskID(t, tx, rig.records, podUpdateIssue, generation, task.Task)
		for i, worker := range workers {
			place := record.TaskPlace{Kind: record.PlaceStep, Position: i + 1}
			run, err := rig.records.StartRun(ctx, tx, id, place, record.RunStart{
				Claim: worker.Token, StartedAt: now, Entry: record.RunEntry{Entry: entry, Task: task.BlockText},
				Record: func(record.StepRef) record.StepRecord {
					return record.StepRecord{Task: task.Task, Step: place.Position, Kind: place.Kind, Role: string(worker.Role),
						Agent: string(worker.Token), Generation: generation, StartedAt: &now, Session: &worker.Session}
				},
			})
			if err != nil {
				return err
			}
			runs[i] = run
		}
		if err := rig.records.ReportJoinedStep(ctx, tx, podUpdateIssue, generation, task.Task, 1, 0); err != nil {
			return err
		}
		_, _, err := rig.records.EndRun(ctx, tx, runs[0].Ref, "")
		return err
	}); err != nil {
		t.Fatal(err)
	}
	check := func(worker supervise.Claim, want bool) {
		t.Helper()
		reading := rig.s.readReplacement(rig.ctx, []supervise.Claim{worker}, podUpdateRound, rig.s.roundClockNow())
		if got := reading.wait == waitsForHolds && len(reading.holds.tasks) == 1; got != want {
			t.Errorf("%s's retained entry holds the pod = %t, want %t (wait=%v, tasks=%v)", worker.Role, got, want, reading.wait, reading.holds.tasks)
		}
	}
	check(workers[0], false)
	check(workers[1], true)
	check(workers[2], false)
	if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
		return rig.records.ReportJoinedStep(ctx, tx, podUpdateIssue, generation, task.Task, 2, 0)
	}); err != nil {
		t.Fatal(err)
	}
	check(workers[1], false)
}

func TestALegacyNamedStepHoldsThePodOfTheClaimThatServedIt(t *testing.T) {
	t.Parallel()
	for _, role := range []claim.Role{stepChecker, claim.RoleTester} {
		t.Run(string(role), func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(role))
			worker := rig.claimOf(role)
			const generation, entry = 1, int64(7)
			worker.UpdateRound = podUpdateRound
			worker.ServingGeneration, worker.ServedEntry, worker.Pending = generation, entry, nil
			if role != stepChecker {
				worker.RoleEntries = supervise.RoleEntries{stepChecker: {Given: entry, Served: entry}}
			}
			now := rig.clock.Now()
			version := record.PlanVersion{Issue: worker.Issue, Generation: generation, Version: 1, GivenAt: now,
				Source: record.PlanSourceOwner, GivenBy: mustClaimToken(t, worker.Issue, claim.RoleArchitect)}
			task := record.PlanTask{Issue: worker.Issue, Generation: generation, Task: "a", PlanVersion: 1, BlockText: "Check the task.",
				State: record.TaskRunning, Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Branch: claim.IssueBranch(worker.Issue)}
			step := record.PlanStep{Issue: worker.Issue, Generation: generation, Task: task.Task, Position: 1,
				Role: string(stepChecker), Type: "testing", Agent: claim.RoleAgentName(role)}
			if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
				if err := rig.records.PutPlan(ctx, tx, version, []record.PlanTask{task}, []record.PlanStep{step}); err != nil {
					return err
				}
				id := storedTaskID(t, tx, rig.records, worker.Issue, generation, task.Task)
				_, err := rig.records.StartRun(ctx, tx, id, task.Place, record.RunStart{
					Claim: worker.Token, StartedAt: now, Entry: record.RunEntry{Entry: entry, Task: task.BlockText},
					Record: func(record.StepRef) record.StepRecord {
						return record.StepRecord{Task: task.Task, Step: 1, Kind: record.PlaceStep, Role: string(stepChecker),
							Agent: string(worker.Token), Generation: generation, StartedAt: &now, Session: &worker.Session}
					},
				})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			check := func(c supervise.Claim, want bool) {
				t.Helper()
				reading := rig.s.readReplacement(rig.ctx, []supervise.Claim{c}, podUpdateRound, rig.s.roundClockNow())
				if got := reading.wait == waitsForHolds && len(reading.holds.tasks) == 1; got != want {
					t.Errorf("%s's served checker entry holds the pod = %t, want %t (wait=%v, tasks=%v)", c.Role, got, want, reading.wait, reading.holds.tasks)
				}
			}
			check(worker, true)
			worker.RoleEntries = supervise.RoleEntries{stepChecker: {Given: entry}}
			if role == stepChecker {
				worker.GivenEntry, worker.ServedEntry = entry, 0
			}
			check(worker, false)
		})
	}
}

func TestPodUpdateWaitsForTheCurrentLauncherTurnState(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	rig := newPodUpdateRig(t, readyWorker(role))
	c := rig.claimOf(role)
	runs := newTaskwayRuns()
	runs.serve(taskway.NewAgents(), taskway.NewRegistry(), rig.sup.post, rig.st, rig.clock.Now, quietLogger())
	if err := runs.Ordered(rig.ctx, c.Token, podUpdatePod, c.Generation, c.Session); err != nil {
		t.Fatal(err)
	}
	ends := &taskEnds{}
	ends.read(dispatch.WorkflowSnapshot{Issue: c.Issue}, nil)
	rig.s.plan.agentRuns, rig.s.plan.taskEnds = runs, ends
	rig.openRoundAnsweredBy(role)
	rig.clockAt(podUpdateStart.Add(72 * time.Hour))
	logStart := len(rig.logs.String())
	rig.sweepsSettled(1)
	held := rig.claimOf(role)
	if calls := rig.replacements(); len(calls) != 0 || held.UpdateRound != podUpdateRound || podOf(held.Locator) != podUpdatePod {
		t.Fatalf("the round did not keep its original pod before the launcher state arrived: round %q, pod %q, replacements %+v",
			held.UpdateRound, podOf(held.Locator), calls)
	}
	unread := loggedLines(t, rig.logs.String()[logStart:], `"turnUnread"`)
	want := []any{holdName(t, role)}
	if !slices.ContainsFunc(unread, func(line map[string]any) bool {
		workers, _ := line["turnUnread"].([]any)
		return line["round"] == podUpdateRound && line["pod"] == podUpdatePod && slices.Equal(workers, want)
	}) {
		t.Fatalf("the sweep did not hold pod %s for its unread launcher %v: %+v", podUpdatePod, want, unread)
	}

	host := agentChild(c.Generation, "")
	host.Agent.Session = c.Session
	runs.AgentStateTold(c.Token, podUpdatePod, 1, host)
	rig.sweepsSettled(1)
	if calls := rig.replacements(); len(calls) != 1 || podOf(calls[0].Pod.Locator) != podUpdatePod {
		t.Fatalf("the first sweep after the launcher said no turn runs made replacements %+v, want one for %s", calls, podUpdatePod)
	}
}

func TestConvertedWorkerHoldsTheDuePodUntilItsOwnHoldEnds(t *testing.T) {
	t.Parallel()
	const role = claim.RoleImplementer
	for _, tc := range []struct {
		hold, endsBy string
	}{
		{"running turn", "turn end"},
		{"unknown state after restart", "launcher state"},
		{"unsent turn end", "launcher state"},
		{"between turns", "accepted report"},
		{"between turns", "attempt replaced"},
		{"between turns", "task removed"},
		{"between turns", "process exit"},
		{"wait for checks", "accepted report"},
		{"wait for own job", "accepted report"},
	} {
		t.Run(tc.hold+" ends by "+tc.endsBy, func(t *testing.T) {
			t.Parallel()
			rig := newPodUpdateRig(t, readyWorker(role), readyWorker(claim.RoleTester))
			c := rig.claimOf(role)
			runs := newTaskwayRuns()
			registry := taskway.NewRegistry()
			runs.serve(taskway.NewAgents(), registry, rig.sup.post, rig.st, rig.clock.Now, quietLogger())
			if err := runs.Ordered(rig.ctx, c.Token, podUpdatePod, c.Generation, c.Session); err != nil {
				t.Fatal(err)
			}
			if tc.hold == "unknown state after restart" {
				restarted := newTaskwayRuns()
				registry = taskway.NewRegistry()
				restarted.serve(taskway.NewAgents(), registry, rig.sup.post, rig.st, rig.clock.Now, quietLogger())
				if err := restoreAgentRuns(rig.ctx, rig.st, []supervise.Claim{c}, registry, restarted); err != nil {
					t.Fatal(err)
				}
				runs = restarted
			}
			ends := &taskEnds{}
			rig.s.plan.agentRuns, rig.s.plan.taskEnds = runs, ends
			host := agentChild(c.Generation, "")
			host.Agent.Session = c.Session
			host.Agent.EndsUnsent = tc.hold == "unsent turn end"
			if tc.hold != "unknown state after restart" {
				runs.AgentStateTold(c.Token, podUpdatePod, 1, host)
			}
			launch := store.SavedTaskLaunch{Claim: c.Token, Session: c.Session, ProcessGeneration: c.Generation}
			launch.TaskLaunch = taskLaunchOf(c)
			launch.TeamRun = "team"
			snapshot := dispatch.WorkflowSnapshot{Issue: c.Issue}
			var launches []store.SavedTaskLaunch
			if tc.hold == "running turn" {
				rig.handle(role, supervise.StreamTurnStart{Claim: c.Token})
			}
			switch tc.hold {
			case "between turns", "wait for checks", "wait for own job":
				launches = []store.SavedTaskLaunch{launch}
				snapshot.Attempts = []dispatch.WorkflowAttempt{{ID: launch.Attempt, TaskKey: launch.Task, Current: true}}
				if tc.hold == "between turns" {
					end := turnEnd(c.Generation, c.Session, "worked", 1)
					end.End.Launches = []shimwire.LauncherTaskLaunch{{TaskLaunch: launch.TaskLaunch}}
					if err := runs.TurnEnded(rig.ctx, c.Token, podUpdatePod, end); err != nil {
						t.Fatal(err)
					}
				} else {
					wait := report.TaskWait{Task: launch.Task, Attempt: launch.Attempt, Launch: launch.Launch, Session: c.Session,
						Current: true, WaitingOn: tc.hold, OwnJob: new(tc.hold == "wait for own job"), WakeAt: podUpdateStart.Add(7 * 24 * time.Hour)}
					snapshot.People = &dispatch.WorkflowPeople{Waits: []dispatch.WorkflowWait{{TaskWait: &wait}}}
				}
			}
			ends.read(snapshot, launches)
			rig.drifts(podUpdateDrift)
			rig.tick()
			rig.awaitRound(role, podUpdateRound)
			rig.clockAt(podUpdateStart.Add(72 * time.Hour))
			rig.sweepsSettled(1)
			if calls := rig.replacements(); len(calls) != 0 || podOf(rig.claimOf(role).Locator) != podUpdatePod {
				t.Fatalf("after 72 hours, %s did not keep the original pod, eviction calls = %+v", tc.hold, calls)
			}

			switch tc.endsBy {
			case "turn end":
				rig.handle(role, supervise.StreamTurnEnd{Claim: c.Token})
			case "launcher state":
				host.Agent.EndsUnsent = false
				runs.AgentStateTold(c.Token, podUpdatePod, 1, host)
			case "accepted report":
				snapshot.Attempts[0].Report = &report.Receipt{ID: "report", Issue: c.Issue, Run: launch.Attempt, Launch: launch.Launch,
					Session: c.Session, Status: report.Accepted}
			case "attempt replaced":
				snapshot.Attempts[0].Current = false
			case "task removed":
				snapshot.Tasks = []dispatch.WorkflowTaskSlot{{Key: launch.Task, TeamRun: launch.TeamRun, Cancelled: true}}
			case "process exit":
				rig.handle(role, supervise.RuntimeObservation{Observation: runtime.Observation{
					Locator: *c.Locator, Kind: runtime.Gone, At: rig.clock.Now(),
				}})
			}
			ends.read(snapshot, launches)
			rig.sweepsSettled(1)
			calls := rig.replacements()
			if len(calls) != 1 || podOf(calls[0].Pod.Locator) != podUpdatePod {
				t.Fatalf("first sweep after %s: eviction calls = %+v, want one for %s", tc.endsBy, calls, podUpdatePod)
			}
		})
	}
}

func TestTheEndOfATurnSaysWhichTaskTheLaunchersAgentBegan(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, startTaskIssue, claim.RoleImplementer)
	first := startTaskLaunchRow(token, startTaskSession, startTaskGeneration)
	next := first
	next.Attempt, next.BindingID = "attempt-2", "binding-2"
	rows := []store.SavedTaskLaunch{first, next}
	runs := silentRuns(token, rows...)
	runs.AgentStateTold(token, "pod-8", 1, shimwire.LauncherChild{Generation: startTaskGeneration,
		Agent: &shimwire.LauncherAgent{Session: startTaskSession, Conversation: startTaskSession}})
	c := supervise.Claim{Token: token, Issue: startTaskIssue, Role: claim.RoleImplementer, Generation: startTaskGeneration,
		Session: startTaskSession, State: supervise.StateIdle, Locator: podUpdateLocator(token, startTaskIssue, "pod-8")}
	ends := &taskEnds{}
	working := dispatch.WorkflowAttempt{ID: next.Attempt, TaskKey: "build", TeamRun: "team-1", Current: true}
	reported := dispatch.WorkflowAttempt{ID: first.Attempt, TaskKey: "build", TeamRun: "team-1", Current: true, Report: &report.Receipt{
		ID: "report-1", Issue: first.Issue, Run: first.Attempt, Launch: first.Launch, Session: first.Session, Status: report.Accepted}}
	ends.read(dispatch.WorkflowSnapshot{Issue: startTaskIssue, Attempts: []dispatch.WorkflowAttempt{reported, working}}, rows)
	for _, step := range []struct {
		turn       string
		generation uint64
		worked     []store.SavedTaskLaunch
		state      supervise.ClaimState
		holds      bool
	}{
		{"turn-1", startTaskGeneration, []store.SavedTaskLaunch{first}, supervise.StateIdle, false},
		{"turn-1", startTaskGeneration, []store.SavedTaskLaunch{first}, supervise.StateWorking, true},
		{"turn-2, which reported one task and began the next", startTaskGeneration, []store.SavedTaskLaunch{next, first}, supervise.StateIdle, true},
		{"a late turn of the run before", startTaskGeneration - 1, []store.SavedTaskLaunch{first}, supervise.StateIdle, true},
	} {
		ended := silentEnd(nil)
		ended.Generation, ended.End.Turn = step.generation, step.turn
		for _, launch := range step.worked {
			ended.End.Launches = append(ended.End.Launches, shimwire.LauncherTaskLaunch{TaskLaunch: launch.TaskLaunch, BindingID: launch.BindingID})
		}
		if err := runs.TurnEnded(t.Context(), token, "pod-8", ended); err != nil {
			t.Fatal(err)
		}
		c.State = step.state
		if got := unfinishedTask(c, runs, ends); got != step.holds {
			t.Fatalf("%s after %s the agent holds its pod: %t, want %t", step.state, step.turn, got, step.holds)
		}
	}
}

func TestTheTaskReconcileReadsWhetherEachOpenLaunchsTaskEnded(t *testing.T) {
	t.Parallel()
	launch := func(attempt, task string) store.SavedTaskLaunch {
		row := store.SavedTaskLaunch{Claim: "legion-legion-legion-208-implementer", Session: "ses-1", ProcessGeneration: 3}
		row.Issue, row.Task, row.Attempt, row.Launch, row.TeamRun = "LEGION-208", task, attempt, 1, "team-1"
		return row
	}
	receipt := func(row store.SavedTaskLaunch, status string) *report.Receipt {
		return &report.Receipt{ID: "report-" + row.Attempt, Issue: row.Issue, Run: row.Attempt, Launch: row.Launch, Session: row.Session, Status: status}
	}
	working, reported, returned, replaced, cancelled, unread :=
		launch("a-working", "build"), launch("a-reported", "test"), launch("a-returned", "review"),
		launch("a-replaced", "plan"), launch("a-cancelled", "docs"), launch("a-unread", "lint")
	snapshot := dispatch.WorkflowSnapshot{Issue: "LEGION-208",
		Tasks: []dispatch.WorkflowTaskSlot{{Key: "docs", TeamRun: "team-1", Cancelled: true}},
		Attempts: []dispatch.WorkflowAttempt{
			{ID: working.Attempt, Current: true},
			{ID: reported.Attempt, Current: true, Report: receipt(reported, report.Accepted)},
			{ID: returned.Attempt, Current: true, Report: receipt(returned, report.Returned)},
			{ID: replaced.Attempt},
			{ID: cancelled.Attempt, Current: true},
		}}
	ends := &taskEnds{}
	for _, row := range []store.SavedTaskLaunch{working, reported} {
		if ends.ended(row.TaskLaunch) {
			t.Fatalf("the launch of %s reads ended before the reconcile read its issue", row.Attempt)
		}
	}
	ends.read(snapshot, []store.SavedTaskLaunch{working, reported, returned, replaced, cancelled, unread})
	for _, tc := range []struct {
		row   store.SavedTaskLaunch
		ended bool
		why   string
	}{
		{row: working, why: "its attempt is current and Dispatch holds no report of it"},
		{row: reported, ended: true, why: "Dispatch took its report"},
		{row: returned, why: "Dispatch returned its report, so the task goes on"},
		{row: replaced, ended: true, why: "another attempt replaced its attempt"},
		{row: cancelled, ended: true, why: "its task left the plan"},
		{row: unread, why: "the snapshot holds no attempt of it"},
	} {
		if got := ends.ended(tc.row.TaskLaunch); got != tc.ended {
			t.Errorf("the launch of %s reads ended %t, want %t: %s", tc.row.Attempt, got, tc.ended, tc.why)
		}
	}
	ends.read(snapshot, []store.SavedTaskLaunch{reported})
	if !ends.ended(working.TaskLaunch) {
		t.Error("a launch the reconcile no longer reads as open, whose process ended, still reads as unfinished")
	}
}
