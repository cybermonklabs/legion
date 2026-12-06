package record

import (
	"reflect"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/pods"
)

// The record's readers of a held or a stopped task's agent judge the step that agent runs, never
// the phase another task keeps the issue standing in, nor the first step at a phase in task id
// order: task a held or stopped at its retro or its implementer's step, beside task b at its retro,
// and a held at a designer's step beside b at an auditor's.
//
//   - The news of the approved design is owed to the agent of each running step by that step alone
//     (untold over newsRecords, Issue.HoldsStep): b's retro agent is owed it beside a held at its
//     implementer's step while the issue stands held from implementing, and a's held agent is owed
//     nothing beside b at its retro while the issue stands in retro, whose news no holder of a's step
//     takes.
//   - The role that works a task's step at a phase (Issue.WorkerOf) is that task's own step's role
//     there, held or not, whatever other task runs a step of another role at the same phase before
//     it in task id order, and the phase's own role where the task runs no step there; the role that
//     works the issue as a whole (Issue.IssueWorkerAt) is that of its first step there no hold
//     holds, not a's held step of another role.
//
// b's own work goes on in each; and a plan of one task held at its step, whose one step the issue's
// hold holds, is owed no news, and its step and the issue are worked by that step's role.
//
// The fault it catches is each reader judging an agent by the issue's standing or by the first step
// at a phase: untold reading the issue's hold for every agent, under which b's agent beside a's
// hold from implementing is told nothing and a's held agent at its retro is owed the news; and a
// reader of a task's worker that picks the first step at the phase no hold holds, in task id
// order, under which the worker of b's linter's step beside a's checker's step is a's checker.
func TestTheRecordsReadersOfAHeldOrStoppedTaskJudgeTheAgentsOwnStep(t *testing.T) {
	t.Parallel()
	retro := func(task string, held bool, agent string) pods.RunningRow {
		return pods.RunningRow{Task: task, Held: held, Kind: PlaceRetro, Role: string(claim.RoleImplementer), At: 1, Agent: agent}
	}
	step := func(task, role string, held bool, agent string) pods.RunningRow {
		return pods.RunningRow{Task: task, Held: held, Kind: PlaceStep, Position: 1, Role: role, At: 1, Agent: agent}
	}

	t.Run("the news of the approved design", func(t *testing.T) {
		t.Parallel()
		member := func(at phase.Phase, hold *Hold, rows ...pods.RunningRow) Issue {
			issue := newsMember(newsRoot, at)
			issue.Hold = hold
			issue.Running = RunningOf(issue, true, rows)
			return issue
		}
		took := func(agent claim.Agent) DesignTold {
			told := holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4})
			told.Agent = agent
			return told
		}
		owedTo := func(issue Issue, agents ...claim.Agent) TreeNews {
			var news TreeNews
			for _, agent := range agents {
				news.Members = append(news.Members, MemberNews{Issue: newsRoot, Agent: agent, Phase: issue.Phase, Items: []NewsItem{specNews(new(4), 5)}})
			}
			return news
		}
		heldFromImplementing := member(phase.Held, &Hold{From: phase.Implementing}, step("a", string(claim.RoleImplementer), true, "p"), retro("b", false, "q"))
		atRetro := member(phase.Retro, nil, retro("a", true, "p"), retro("b", false, "q"))
		stoppedAtRetro := member(phase.Retro, nil, retro("b", false, "q"))
		oneHeld := member(phase.Held, &Hold{From: phase.Implementing}, step("a", string(claim.RoleImplementer), true, "p"))
		for _, tc := range []struct {
			name   string
			member Issue
			want   TreeNews
		}{
			{"a held at its implementer's step beside b at its retro: b's agent is owed the news", heldFromImplementing, owedTo(heldFromImplementing, "q")},
			{"a held at its retro beside b at its retro: b's agent alone is owed the news", atRetro, owedTo(atRetro, "q")},
			{"b's own: a stopped at its retro beside b at its retro: b's agent is owed the news", stoppedAtRetro, owedTo(stoppedAtRetro, "q")},
			{"a plan of one task held at its implementer's step: nobody is owed the news", oneHeld,
				TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldHeld}}},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				facts := NewsFacts{Steps: []DesignStep{DesignStepSpec}, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)), Members: []Issue{tc.member},
					Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), took("p"), took("q")}}
				if got := OwedNews(facts); !reflect.DeepEqual(got, tc.want) {
					t.Fatalf("OwedNews of %s standing in %s (hold %+v) with the running steps %+v = %+v, want %+v",
						newsRoot, tc.member.Phase, tc.member.Hold, tc.member.Running, got, tc.want)
				}
			})
		}
	})

	t.Run("the worker of a phase", func(t *testing.T) {
		t.Parallel()
		standing := func(at phase.Phase, hold *Hold, rows ...pods.RunningRow) Issue {
			issue := Issue{Key: "LEGION-208", Phase: at, Hold: hold, Generation: 3}
			issue.Running = RunningOf(issue, true, rows)
			return issue
		}
		heldBeside := standing(phase.Step, nil, step("a", "designer", true, ""), step("b", "auditor", false, ""))
		bothRun := standing(phase.Step, nil, step("a", "checker", false, ""), step("b", "linter", false, ""))
		stoppedBeside := standing(phase.Step, nil, step("b", "auditor", false, ""))
		oneHeld := standing(phase.Held, &Hold{From: phase.Step}, step("a", "designer", true, ""))
		for _, tc := range []struct {
			name  string
			issue Issue
			// of is the task Issue.WorkerOf is asked for, "" for Issue.IssueWorkerAt.
			of   string
			at   phase.Phase
			want claim.Role
		}{
			{"a held at a designer's step beside b at an auditor's step: b's step is worked by b's auditor",
				heldBeside, "b", phase.Step, "auditor"},
			{"a held at a designer's step beside b at an auditor's step: a's step is worked by a's designer",
				heldBeside, "a", phase.Step, "designer"},
			{"a held at a designer's step beside b at an auditor's step: the issue is worked by b's auditor",
				heldBeside, "", phase.Step, "auditor"},
			{"a at a checker's step beside b at a linter's step: b's step is worked by b's linter",
				bothRun, "b", phase.Step, "linter"},
			{"a at a checker's step beside b at a linter's step: a's step is worked by a's checker",
				bothRun, "a", phase.Step, "checker"},
			{"a at a checker's step beside b at a linter's step: the issue is worked by a's checker, the first in task id order",
				bothRun, "", phase.Step, "checker"},
			{"a stopped at a designer's step beside b at an auditor's step: a runs no step, so no role works its step at step",
				stoppedBeside, "a", phase.Step, ""},
			{"a stopped at a designer's step beside b at an auditor's step: b's step is worked by b's auditor",
				stoppedBeside, "b", phase.Step, "auditor"},
			{"a plan of one task held at a designer's step: its step is worked by its designer",
				oneHeld, "a", phase.Step, "designer"},
			{"a plan of one task held at a designer's step: the issue is worked by its designer",
				oneHeld, "", phase.Step, "designer"},
			{"a phase b runs no step at: b's step there is worked by the phase's own role",
				stoppedBeside, "b", phase.Testing, claim.RoleTester},
			{"a phase no step runs at: the issue there is worked by the phase's own role",
				stoppedBeside, "", phase.Testing, claim.RoleTester},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				got := tc.issue.IssueWorkerAt(tc.at)
				if task, named := TaskOf(tc.of); named {
					got = tc.issue.WorkerOf(task, tc.at)
				}
				if got != tc.want {
					t.Fatalf("the worker at %s of task %q of the issue with the running steps %+v = %q, want %q",
						tc.at, tc.of, tc.issue.Running, got, tc.want)
				}
			})
		}
	})
}
