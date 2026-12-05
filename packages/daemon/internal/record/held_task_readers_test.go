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
//   - The role that works a phase (Issue.WorkerAt) is that of the copy's own task's step there, else
//     of the first step there no hold holds, not a's held step of another role.
//
// b's own work goes on in each, and a plan of one task goes as it did.
//
// The fault it catches is each reader judging an agent by the issue's standing or by the first step
// at a phase (its controls: untold and Issue.WorkerAt at 7dbe43ec, under which b's agent beside a's
// hold from implementing is told nothing, a's held agent at its retro is owed the news, and the
// worker at step is a's held designer).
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
			{"a plan of one task held at its implementer's step: nobody is owed the news, as before", oneHeld,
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
		standing := func(at phase.Phase, hold *Hold, view string, rows ...pods.RunningRow) Issue {
			issue := Issue{Key: "LEGION-208", Phase: at, Hold: hold, Generation: 3}
			issue.Running = RunningOf(issue, true, rows)
			issue.ViewTask = view
			return issue
		}
		for _, tc := range []struct {
			name  string
			issue Issue
			at    phase.Phase
			want  claim.Role
		}{
			{"a held at a designer's step beside b at an auditor's step: the issue itself is worked by b's auditor",
				standing(phase.Step, nil, "", step("a", "designer", true, ""), step("b", "auditor", false, "")), phase.Step, "auditor"},
			{"a held at a designer's step beside b at an auditor's step: b's copy is worked by b's auditor",
				standing(phase.Step, nil, "b", step("a", "designer", true, ""), step("b", "auditor", false, "")), phase.Step, "auditor"},
			{"a held at a designer's step beside b at an auditor's step: a's own copy is worked by a's designer",
				standing(phase.Step, nil, "a", step("a", "designer", true, ""), step("b", "auditor", false, "")), phase.Step, "designer"},
			{"b's own: a stopped at a designer's step beside b at an auditor's step: b's auditor",
				standing(phase.Step, nil, "", step("b", "auditor", false, "")), phase.Step, "auditor"},
			{"a plan of one task held at a designer's step: its designer, as before",
				standing(phase.Held, &Hold{From: phase.Step}, "", step("a", "designer", true, "")), phase.Step, "designer"},
			{"a phase no step runs at: its own role, as before",
				standing(phase.Step, nil, "", step("b", "auditor", false, "")), phase.Testing, claim.RoleTester},
		} {
			t.Run(tc.name, func(t *testing.T) {
				t.Parallel()
				if got := tc.issue.WorkerAt(tc.at); got != tc.want {
					t.Fatalf("WorkerAt(%s) of the issue (view of %q) with the running steps %+v = %q, want %q",
						tc.at, tc.issue.ViewTask, tc.issue.Running, got, tc.want)
				}
			})
		}
	})
}
