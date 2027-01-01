package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/taskway"
)

func roundMember(t *testing.T, role claim.Role, pod string) supervise.Claim {
	t.Helper()
	token := mustClaimToken(t, podUpdateIssue, role)
	opened, answered := podUpdateStart, podUpdateStart
	c := supervise.Claim{
		Token: token, Project: podUpdateProject, Tree: podUpdateIssue, Issue: podUpdateIssue, Role: role,
		Generation: 1, State: supervise.StateIdle, Session: "ses_" + string(role),
		UpdateRound: podUpdateRound, UpdateOpenedAt: &opened, UpdateSignalledAt: &answered,
		LastTurnStart: podUpdateStart,
		ActivityAt:    podUpdateStart.Add(time.Second),
	}
	if pod != "" {
		c.Locator = podUpdateLocator(token, podUpdateIssue, pod)
	}
	return c
}

func runningReport(c supervise.Claim, kinds ...string) supervise.Claim {
	c.ActivityBackground, c.ActivityKinds = true, kinds
	return c
}

func inState(c supervise.Claim, state supervise.ClaimState) supervise.Claim {
	c.State = state
	return c
}

func reportedAt(c supervise.Claim, at time.Time) supervise.Claim {
	c.ActivityAt = at
	return c
}

func holdName(t *testing.T, role claim.Role) string {
	t.Helper()
	return string(role) + " " + string(mustClaimToken(t, podUpdateIssue, role))
}

// withTask gives the claim a task its agent has begun: the agent took it, and it stays the claim's
// delivery between turns and in a declared wait until Dispatch takes its report.
func withTask(c supervise.Claim) supervise.Claim {
	c = withUnbegunTask(c)
	c.Pending.Prompted, c.Pending.DeliveredAt, c.Pending.ConfirmedAt = true, podUpdateStart, podUpdateStart
	return c
}

func withUnbegunTask(c supervise.Claim) supervise.Claim {
	c.Pending = &supervise.Delivery{ID: "delivery-" + string(c.Role),
		TaskLaunch: &claim.TaskLaunch{Issue: podUpdateIssue, Task: "task-" + string(c.Role), Attempt: "1", Launch: 1}}
	return c
}

func stoppedProcess(c supervise.Claim) supervise.Claim {
	c.ProcessEnded = supervise.EndedProcess{At: podUpdateStart.Add(time.Minute), Generation: c.Generation, Incarnation: c.Locator.Incarnation}
	return c
}

// launcherRuns says that the launcher runs the claims given and has said each one's state, and that
// each of the owing ones ended a turn whose end the launcher still holds back.
func launcherRuns(ordered []supervise.Claim, owing ...supervise.Claim) *taskwayRuns {
	runs := unreadLauncherRuns(ordered)
	for _, c := range owing {
		runs.agents.Took(c.Token, taskway.AgentState{Connection: 1, Generation: c.Generation, Turn: "turn-1"})
	}
	for _, c := range ordered {
		runs.agents.Took(c.Token, taskway.AgentState{Connection: 1, Generation: c.Generation})
	}
	return runs
}

// unreadLauncherRuns says that the launcher runs the claims given, and that it has said no state to
// this daemon, as after the daemon's restart.
func unreadLauncherRuns(ordered []supervise.Claim) *taskwayRuns {
	agents, registry := taskway.NewAgents(), taskway.NewRegistry()
	for _, c := range ordered {
		registry.Ordered(c.Token, taskway.Run{Generation: c.Generation})
	}
	return &taskwayRuns{agents: agents, runs: registry}
}

// exitedOwing says that the launcher ran the claim, that the process of its run ended while the run
// owed the end of a turn, and that the claim goes on.
func exitedOwing(c supervise.Claim) *taskwayRuns {
	runs := unreadLauncherRuns(nil)
	runs.recorder, runs.now = recordsRuns{}, time.Now
	runs.runs.Ordered(c.Token, taskway.Run{Generation: c.Generation, PodUID: podOf(c.Locator)})
	runs.agents.Took(c.Token, taskway.AgentState{Connection: 1, Generation: c.Generation, Turn: "turn-1"})
	runs.agents.Took(c.Token, taskway.AgentState{Connection: 1, Generation: c.Generation})
	runs.Forgot(c.Token, true)
	return runs
}

func TestPodUpdateHoldsOfEachClaimOfTheRound(t *testing.T) {
	t.Parallel()
	before := podUpdateStart.Add(time.Minute)
	// Long after any bound the round once had: no hold of the round ends with time.
	later := podUpdateStart.Add(72 * time.Hour)
	tests := []struct {
		name  string
		group func(t *testing.T) []supervise.Claim
		runs  func(group []supervise.Claim) *taskwayRuns
		now   time.Time
		wait  replacementWait
		holds roundHolds
		named map[string][]string
	}{
		{
			name: "a report read at the instant the last turn started counts, and one that names nothing running holds nothing",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), podUpdateStart),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			now:  before,
			wait: replacementReady,
		},
		{
			name: "a role whose last report, from before its last turn, names nothing running holds nothing, however long no report comes",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					roundMember(t, claim.RoleImplementer, podUpdatePod),
					reportedAt(roundMember(t, claim.RoleTester, podUpdatePod), podUpdateStart.Add(-time.Second)),
				}
			},
			now:  later,
			wait: replacementReady,
		},
		{
			name: "a role that had a turn and never sent a report holds nothing, however long no report comes",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{}),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			now:  later,
			wait: replacementReady,
		},
		{
			name: "background work that a report from before the last turn names still holds the round",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					reportedAt(runningReport(roundMember(t, claim.RoleImplementer, podUpdatePod), "async-job"), podUpdateStart.Add(-time.Second)),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			now:   later,
			wait:  waitsForHolds,
			named: map[string][]string{holdName(t, claim.RoleImplementer): {"async-job"}},
		},
		{
			name: "an agent that has had no turn and sent no report holds nothing",
			group: func(t *testing.T) []supervise.Claim {
				fresh := reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{})
				fresh.LastTurnStart = time.Time{}
				return []supervise.Claim{fresh, roundMember(t, claim.RoleTester, podUpdatePod)}
			},
			now:  later,
			wait: replacementReady,
		},
		{
			name: "a queued claim, whose session ended, holds nothing, whatever its report says",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					roundMember(t, claim.RoleImplementer, podUpdatePod),
					inState(runningReport(roundMember(t, claim.RoleTester, podUpdatePod), "subagent"), supervise.StateQueued),
				}
			},
			now:  before,
			wait: replacementReady,
		},
		{
			name: "a failed claim holds nothing, whatever its report says",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					roundMember(t, claim.RoleImplementer, podUpdatePod),
					inState(runningReport(roundMember(t, claim.RolePlanner, podUpdatePod), "async-job"), supervise.StateFailed),
				}
			},
			now:  before,
			wait: replacementReady,
		},
		{
			name: "a running report holds the round however long it runs",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					runningReport(roundMember(t, claim.RoleImplementer, podUpdatePod), "subagent"),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			now:   later,
			wait:  waitsForHolds,
			named: map[string][]string{holdName(t, claim.RoleImplementer): {"subagent"}},
		},
		{
			name: "a turn and another claim's running report hold the round together",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					runningReport(roundMember(t, claim.RoleImplementer, podUpdatePod), "subagent"),
					inState(roundMember(t, claim.RoleTester, podUpdatePod), supervise.StateWorking),
				}
			},
			now:   before,
			wait:  waitsForHolds,
			holds: roundHolds{working: []string{holdName(t, claim.RoleTester)}},
			named: map[string][]string{holdName(t, claim.RoleImplementer): {"subagent"}},
		},
		{
			name: "a claim whose process is in another pod holds nothing, whatever its report says",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					roundMember(t, claim.RoleImplementer, podUpdatePod),
					runningReport(roundMember(t, claim.RoleTester, podUpdateReplacementPod), "subagent"),
				}
			},
			now:  before,
			wait: waitsForPodInFlight,
		},
		{
			name: "a claim still launching in the round's pod with no session holds the round with its kinds",
			group: func(t *testing.T) []supervise.Claim {
				planner := runningReport(inState(roundMember(t, claim.RolePlanner, podUpdatePod), supervise.StateLaunching), "subagent")
				planner.Session, planner.UpdateRound, planner.UpdateOpenedAt, planner.UpdateSignalledAt = "", "", nil, nil
				planner.LastTurnStart = time.Time{}
				return []supervise.Claim{
					roundMember(t, claim.RoleImplementer, podUpdatePod),
					planner,
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			now:   before,
			wait:  waitsForHolds,
			named: map[string][]string{holdName(t, claim.RolePlanner): {"subagent"}},
		},
		{
			name: "an agent between turns or in a declared wait, its task unfinished, holds the round however long the task takes",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					withTask(roundMember(t, claim.RoleImplementer, podUpdatePod)),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			now:   later,
			wait:  waitsForHolds,
			holds: roundHolds{tasks: []string{holdName(t, claim.RoleImplementer)}},
		},
		{
			name: "a task its agent has not begun holds nothing, because the round keeps it for the new pod",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					withUnbegunTask(roundMember(t, claim.RoleImplementer, podUpdatePod)),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			now:  before,
			wait: replacementReady,
		},
		{
			name: "the task's report taken, the agent holds nothing",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					roundMember(t, claim.RoleImplementer, podUpdatePod),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			now:  before,
			wait: replacementReady,
		},
		{
			name: "a task that left the plan, whose process the daemon stopped, holds nothing",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					stoppedProcess(withTask(roundMember(t, claim.RoleImplementer, podUpdatePod))),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			now:  before,
			wait: replacementReady,
		},
		{
			name: "an agent whose process exited holds nothing with the task it kept",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					inState(withTask(roundMember(t, claim.RoleImplementer, podUpdatePod)), supervise.StateQueued),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			now:  before,
			wait: replacementReady,
		},
		{
			name: "an agent the launcher runs holds the round between turns, with no activity report, while the task it began is unfinished",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{}),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs: func(group []supervise.Claim) *taskwayRuns {
				runs := launcherRuns(group[:1])
				runs.began(group[0].Token, group[0].Generation, taskLaunchOf(group[0]))
				return runs
			},
			now:   later,
			wait:  waitsForHolds,
			holds: roundHolds{tasks: []string{holdName(t, claim.RoleImplementer)}},
		},
		{
			name: "an agent the launcher runs holds the round in its turn",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					inState(reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{}), supervise.StateWorking),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs:  func(group []supervise.Claim) *taskwayRuns { return launcherRuns(group[:1]) },
			now:   later,
			wait:  waitsForHolds,
			holds: roundHolds{working: []string{holdName(t, claim.RoleImplementer)}},
		},
		{
			name: "an agent the launcher runs holds the round until the end of its last turn comes",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{}),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs:  func(group []supervise.Claim) *taskwayRuns { return launcherRuns(group[:1], group[0]) },
			now:   later,
			wait:  waitsForHolds,
			holds: roundHolds{reports: []string{holdName(t, claim.RoleImplementer)}},
		},
		{
			name: "an agent the launcher runs holds the round as a turn until its launcher says its state, as after the daemon's restart",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{}),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs:  func(group []supervise.Claim) *taskwayRuns { return unreadLauncherRuns(group[:1]) },
			now:   later,
			wait:  waitsForHolds,
			holds: roundHolds{unread: []string{holdName(t, claim.RoleImplementer)}},
		},
		{
			name: "an agent the launcher runs whose process ended holds nothing while its launcher says nothing",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					stoppedProcess(reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{})),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs: func(group []supervise.Claim) *taskwayRuns { return unreadLauncherRuns(group[:1]) },
			now:  later,
			wait: replacementReady,
		},
		{
			name: "an agent the launcher runs holds the round while a report it sent has no final answer, as after the daemon's restart, until the end of its turn comes",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{}),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs: func(group []supervise.Claim) *taskwayRuns {
				runs := launcherRuns(group[:1])
				runs.agents.Undelivered(group[0].Token, group[0].Generation)
				return runs
			},
			now:   later,
			wait:  waitsForHolds,
			holds: roundHolds{reports: []string{holdName(t, claim.RoleImplementer)}},
		},
		{
			name: "the end of the turn of an undelivered report ends its hold",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{}),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs: func(group []supervise.Claim) *taskwayRuns {
				runs := launcherRuns(group[:1])
				runs.agents.Undelivered(group[0].Token, group[0].Generation)
				runs.agents.Ended(group[0].Token, group[0].Generation, "turn-before-the-restart")
				return runs
			},
			now:  later,
			wait: replacementReady,
		},
		{
			name: "an agent the launcher runs holds the round after the daemon's restart while its launcher says it holds the end of a turn not sent",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{}),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs: func(group []supervise.Claim) *taskwayRuns {
				runs := unreadLauncherRuns(group[:1])
				runs.agents.Took(group[0].Token, taskway.AgentState{Connection: 1, Generation: group[0].Generation, EndsUnsent: true})
				return runs
			},
			now:   later,
			wait:  waitsForHolds,
			holds: roundHolds{reports: []string{holdName(t, claim.RoleImplementer)}},
		},
		{
			name: "the launcher's state after it sent that end ends the hold",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{}),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs: func(group []supervise.Claim) *taskwayRuns {
				runs := unreadLauncherRuns(group[:1])
				said := taskway.AgentState{Connection: 1, Generation: group[0].Generation, EndsUnsent: true}
				runs.agents.Took(group[0].Token, said)
				runs.agents.Ended(group[0].Token, group[0].Generation, "turn-before-the-restart")
				said.EndsUnsent = false
				runs.agents.Took(group[0].Token, said)
				return runs
			},
			now:  later,
			wait: replacementReady,
		},
		{
			name: "an agent the launcher runs whose process ended while it owed the end of a turn holds the round while its claim goes on",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					stoppedProcess(reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{})),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs:  func(group []supervise.Claim) *taskwayRuns { return exitedOwing(group[0]) },
			now:   later,
			wait:  waitsForHolds,
			holds: roundHolds{reports: []string{holdName(t, claim.RoleImplementer)}},
		},
		{
			name: "the end of that claim ends that hold",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					stoppedProcess(reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{})),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs: func(group []supervise.Claim) *taskwayRuns {
				runs := exitedOwing(group[0])
				runs.Forgot(group[0].Token, false)
				return runs
			},
			now:  later,
			wait: replacementReady,
		},
		{
			name: "the end of that turn, which the launcher sends with no agent running, ends that hold",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					stoppedProcess(reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{})),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs: func(group []supervise.Claim) *taskwayRuns {
				runs := exitedOwing(group[0])
				ended := turnEnd(group[0].Generation, "ses-1", "turn-1", 1)
				if err := runs.TurnEnded(context.Background(), group[0].Token, podUpdatePod, ended); err != nil {
					panic(err)
				}
				return runs
			},
			now:  later,
			wait: replacementReady,
		},
		{
			name: "the next run of that claim ends that hold, and its launcher's state says what it owes",
			group: func(t *testing.T) []supervise.Claim {
				return []supervise.Claim{
					stoppedProcess(reportedAt(roundMember(t, claim.RoleImplementer, podUpdatePod), time.Time{})),
					roundMember(t, claim.RoleTester, podUpdatePod),
				}
			},
			runs: func(group []supervise.Claim) *taskwayRuns {
				runs := exitedOwing(group[0])
				if err := runs.Ordered(context.Background(), group[0].Token, podUpdatePod, group[0].Generation+1, ""); err != nil {
					panic(err)
				}
				return runs
			},
			now:  later,
			wait: replacementReady,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			group := tc.group(t)
			clock := roundClock{now: tc.now}
			if tc.runs != nil {
				clock.runs = tc.runs(group)
			}
			s := &supervision{supervisor: &supervisor{}, log: quietLogger()}

			holds := s.readRoundHolds(group, podUpdateRound, clock)
			if !slices.Equal(holds.tasks, tc.holds.tasks) || !slices.Equal(holds.deciding, tc.holds.deciding) ||
				!slices.Equal(holds.working, tc.holds.working) || !slices.Equal(holds.unread, tc.holds.unread) ||
				!slices.Equal(holds.reports, tc.holds.reports) {
				t.Errorf("the round's holds name tasks %v, deciding %v, working %v, unread %v, reports %v; want %v, %v, %v, %v, %v",
					holds.tasks, holds.deciding, holds.working, holds.unread, holds.reports,
					tc.holds.tasks, tc.holds.deciding, tc.holds.working, tc.holds.unread, tc.holds.reports)
			}
			if got := holds.background.running; !maps.EqualFunc(got, tc.named, slices.Equal[[]string]) {
				t.Errorf("the round's holds name background %v, want %v", got, tc.named)
			}

			reading := s.readReplacement(group, podUpdateRound, clock)
			if reading.wait != tc.wait {
				t.Fatalf("the walk reads wait %d, want %d", reading.wait, tc.wait)
			}
			if (tc.wait == waitsForHolds) != reading.holds.hold() {
				t.Errorf("the walk's reading %d carries the holds %+v, want them set for waitsForHolds alone", reading.wait, reading.holds)
			}
		})
	}
}

func TestPodUpdateHoldNamesEveryClaimOfTheSameRole(t *testing.T) {
	t.Parallel()
	for _, sameRole := range []bool{false, true} {
		name := "different roles"
		if sameRole {
			name = "same role"
		}
		t.Run(name, func(t *testing.T) {
			first := runningReport(roundMember(t, claim.RoleImplementer, podUpdatePod), "subagent")
			second := runningReport(roundMember(t, claim.RoleTester, podUpdatePod), "async-job")
			if sameRole {
				second.Role = claim.RoleImplementer
				token, err := claim.AgentToken(podUpdateProject, podUpdateIssue, "implementer-2")
				if err != nil {
					t.Fatal(err)
				}
				second.Token = token
			}
			firstName := string(first.Role) + " " + string(first.Token)
			secondName := string(second.Role) + " " + string(second.Token)
			wantRunning := map[string][]string{firstName: {"subagent"}, secondName: {"async-job"}}
			matches := func(hold backgroundHold) bool {
				return maps.EqualFunc(hold.running, wantRunning, slices.Equal[[]string])
			}
			s := &supervision{supervisor: &supervisor{}, log: quietLogger()}
			holds := s.readRoundHolds([]supervise.Claim{first, second}, podUpdateRound, roundClock{now: podUpdateStart})
			if !matches(holds.background) {
				t.Errorf("hold = %+v, want running %v", holds.background, wantRunning)
			}
			wantAttributes := []any{"background", wantRunning}
			if got := holds.attributes(); !reflect.DeepEqual(got, wantAttributes) {
				t.Errorf("hold attributes = %v, want %v", got, wantAttributes)
			}
			wantRefusal := firstName + " reports background work (subagent); " + secondName + " reports background work (async-job)"
			if secondName < firstName {
				wantRefusal = secondName + " reports background work (async-job); " + firstName + " reports background work (subagent)"
			}
			if got := holds.refusal(); got != wantRefusal {
				t.Errorf("hold refusal = %q, want %q", got, wantRefusal)
			}
			if matches(s.readRoundHolds([]supervise.Claim{second}, podUpdateRound, roundClock{now: podUpdateStart}).background) {
				t.Error("the second-only hold matched both claims")
			}
		})
	}
}

func TestPodUpdateRoundListsNameEveryClaim(t *testing.T) {
	t.Parallel()
	first := inState(roundMember(t, claim.RoleImplementer, podUpdatePod), supervise.StateWorking)
	second := first
	second.Token = claim.Token(string(first.Token) + "-2")
	claims := []supervise.Claim{first, second}
	wantNames := []string{holdName(t, claim.RoleImplementer), holdName(t, claim.RoleImplementer) + "-2"}
	if got := workingClaims(claims); !slices.Equal(got, wantNames) {
		t.Errorf("working claims = %v, want %v", got, wantNames)
	}
	if got := namesOf(claims); !slices.Equal(got, wantNames) {
		t.Errorf("claim names = %v, want %v", got, wantNames)
	}
	if slices.Equal(workingClaims(claims[1:]), wantNames) ||
		slices.Equal(namesOf(claims[1:]), wantNames) {
		t.Error("the second-only list matched both claims")
	}
}

func TestAnUpdateRoundKeepsItsPodWhileAnOutsideTaskProcessRunsThere(t *testing.T) {
	t.Parallel()
	outside := func(t *testing.T) supervise.Claim {
		c := roundMember(t, claim.RoleTester, podUpdatePod)
		c.Locator.Sandbox.TaskRepository = "acme/other-tree"
		return c
	}
	ended := func(t *testing.T) supervise.Claim {
		c := outside(t)
		c.ProcessEnded = supervise.EndedProcess{At: podUpdateStart, Generation: c.Generation, Incarnation: c.Locator.Incarnation}
		return c
	}
	s := &supervision{supervisor: &supervisor{}, log: quietLogger()}
	clock := roundClock{now: podUpdateBound.Add(time.Hour)}
	running := outside(t)
	name := roundClaimName(running.Role, running.Token)
	held := s.readReplacement([]supervise.Claim{roundMember(t, claim.RoleImplementer, podUpdatePod), running}, podUpdateRound, clock)
	if held.wait != waitsForOutsideTask || !slices.Equal(held.outside, []string{name}) {
		t.Fatalf("an hour past the round's bound, with the outside task process of %s running in pod %s, the round reads wait %d naming %v; "+
			"want the pod kept for that process until it ends", name, podUpdatePod, held.wait, held.outside)
	}
	if after := s.readReplacement([]supervise.Claim{roundMember(t, claim.RoleImplementer, podUpdatePod), ended(t)}, podUpdateRound, clock); after.wait != replacementReady {
		t.Fatalf("once the outside task process has ended, the round reads wait %d naming %v; want the replacement ready", after.wait, after.outside)
	}
}

func TestPodUpdateAReportWithNoFinalAnswerHoldsItsRunUntilTheEndOfItsTurn(t *testing.T) {
	t.Parallel()
	token := mustClaimToken(t, podUpdateIssue, claim.RoleImplementer)
	agents, registry := taskway.NewAgents(), taskway.NewRegistry()
	registry.Ordered(token, taskway.Run{Generation: 3})
	runs := &taskwayRuns{agents: agents, runs: registry}
	// A restarted daemon: the launcher says no turn runs, and the end of its last turn is still owed.
	agents.Took(token, taskway.AgentState{Connection: 1, Generation: 3})
	if runs.owesTurnEnd(token, 3) {
		t.Fatal("the run owes a turn end before any report came")
	}
	if _, _, err := runs.SendReport(t.Context(), token, json.RawMessage(`{}`)); !errors.Is(err, errReportsUnwired) {
		t.Fatalf("the report got the error %v, want errReportsUnwired, which is no final answer", err)
	}
	if !runs.owesTurnEnd(token, 3) {
		t.Fatal("a report with no final answer holds nothing; the launcher keeps it on the pod's disk")
	}
	agents.Ended(token, 3, "turn-1")
	if runs.owesTurnEnd(token, 3) {
		t.Fatal("the end of the report's turn left the run holding its pod")
	}
}
