package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
)

const newsRoot = "LEGION-100"

const (
	newsSpecDoc     = "doc-spec"
	newsCriteriaDoc = "doc-criteria"
)

func newsMember(key string, at phase.Phase) Issue {
	member := Issue{Key: key, Tree: newsRoot, Phase: at, Status: "in_progress", Generation: 1}
	for _, step := range RunningOf(PhaseCopy{Phase: at}, false, nil) {
		step.Agent, step.RunsAsAgent = "", ""
		member.Running = append(member.Running, step)
	}
	return member
}

func newsGate(step DesignStep, latest, approved int) DesignGate {
	document := newsSpecDoc
	if step == DesignStepCriteria {
		document = newsCriteriaDoc
	}
	gate := DesignGate{Issue: newsRoot, Step: step, ArtifactID: document, LatestVersion: latest, EverOpened: true}
	if approved > 0 {
		gate.ApprovedVersion = new(approved)
	}
	return gate
}

func newsRows(gates ...DesignGate) map[DesignStep]DesignGate {
	rows := map[DesignStep]DesignGate{}
	for _, gate := range gates {
		rows[gate.Step] = gate
	}
	return rows
}

func holderTook(issue string, versions map[DesignStep]int) DesignTold {
	return DesignTold{Issue: issue, Audience: AudienceHolder, Versions: versions}
}

func architectTook(versions map[DesignStep]int) DesignTold {
	return DesignTold{Issue: newsRoot, Audience: AudienceArchitect, Versions: versions}
}

func owingTheOpening(told DesignTold) DesignTold {
	told.OpeningOwed = true
	return told
}

func specNews(from *int, to int) NewsItem {
	return NewsItem{Step: DesignStepSpec, ArtifactID: newsSpecDoc, From: from, To: to}
}

func criteriaNews(from *int, to int) NewsItem {
	return NewsItem{Step: DesignStepCriteria, ArtifactID: newsCriteriaDoc, From: from, To: to}
}

func TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken(t *testing.T) {
	t.Parallel()
	specOnly := []DesignStep{DesignStepSpec}
	child, sibling, third := "LEGION-101", "LEGION-102", "LEGION-103"
	until := time.Date(2026, 11, 14, 0, 0, 0, 0, time.UTC)
	lingering := newsMember(newsRoot, phase.Merging)
	lingering.LingerUntil = &until
	heldImplementing := newsMember(sibling, phase.Held)
	heldImplementing.Hold = &Hold{From: phase.Implementing}
	heldFromMerging := newsMember(child, phase.Held)
	heldFromMerging.Hold = &Hold{From: phase.Merging}
	done := newsMember(third, phase.Done)
	done.Status = "done"
	backlogged := newsMember(child, phase.Implementing)
	backlogged.Status = "backlog"
	checking := newsMember(child, phase.Step)
	checking.Running = []RunningStep{{Task: "a", Place: TaskPlace{Kind: PlaceStep, Position: 2}, Role: "checker",
		Phase: phase.Step, Agent: "checker", RunsAsAgent: "checker"}}

	for _, tc := range []struct {
		name  string
		facts NewsFacts
		want  TreeNews
	}{
		{
			name: "a spec change owes every member with a holder, and the root architect",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Testing), newsMember(sibling, phase.Reviewing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4}), holderTook(sibling, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{
				Members: []MemberNews{
					{Issue: newsRoot, Phase: phase.Implementing, Items: []NewsItem{specNews(new(4), 5)}},
					{Issue: child, Phase: phase.Testing, Items: []NewsItem{specNews(new(4), 5)}},
					{Issue: sibling, Phase: phase.Reviewing, Items: []NewsItem{specNews(new(4), 5)}},
				},
				Architect: []NewsItem{specNews(new(4), 5)},
			},
		},
		{
			name: "a criteria change owes the root alone and no child",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5), newsGate(DesignStepCriteria, 3, 3)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2})}},
			want: TreeNews{
				Members:   []MemberNews{{Issue: newsRoot, Phase: phase.Implementing, Items: []NewsItem{criteriaNews(new(2), 3)}}},
				Architect: []NewsItem{criteriaNews(new(2), 3)},
				Untold:    map[string]UntoldReason{child: UntoldNotConcerned},
			},
		},
		{
			name: "the standing gate closed by a new version owes nothing",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 6, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldHeldBack, child: UntoldHeldBack}},
		},
		{
			name: "a row owing the opening alone while the gate stands open is owed that opening",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Testing)},
				Told: []DesignTold{owingTheOpening(architectTook(map[DesignStep]int{DesignStepSpec: 5})),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5}),
					owingTheOpening(holderTook(child, map[DesignStep]int{DesignStepSpec: 5}))}},
			want: TreeNews{
				Members:          []MemberNews{{Issue: child, Phase: phase.Testing}},
				ArchitectOpening: true,
				Untold:           map[string]UntoldReason{newsRoot: UntoldTaken},
			},
		},
		{
			name: "a row owing the opening is owed nothing while the gate stands closed",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 6, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Testing)},
				Told: []DesignTold{owingTheOpening(architectTook(map[DesignStep]int{DesignStepSpec: 5})),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5}),
					owingTheOpening(holderTook(child, map[DesignStep]int{DesignStepSpec: 5}))}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldTaken, child: UntoldTaken}},
		},
		{
			name: "the first of two approvals owes nothing",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5), newsGate(DesignStepCriteria, 3, 2)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2}),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldHeldBack, child: UntoldHeldBack}},
		},
		{
			name: "the second of two approvals owes both, once",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5), newsGate(DesignStepCriteria, 3, 3)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2}),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{
				Members: []MemberNews{
					{Issue: newsRoot, Phase: phase.Implementing, Items: []NewsItem{specNews(new(4), 5), criteriaNews(new(2), 3)}},
					{Issue: child, Phase: phase.Implementing, Items: []NewsItem{specNews(new(4), 5)}},
				},
				Architect: []NewsItem{specNews(new(4), 5), criteriaNews(new(2), 3)},
			},
		},
		{
			name: "admitted, awaiting_person, done and held owe nothing",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{newsMember(newsRoot, phase.AwaitingPerson), newsMember(child, phase.Admitted), heldImplementing, done},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4}), holderTook(sibling, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(third, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldAwaitingPerson, child: UntoldAdmitted, sibling: UntoldHeld, third: UntoldDone}},
		},
		{
			name: "a parent in awaiting_children owes nothing, for a reason of its own beside held's",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{newsMember(newsRoot, phase.AwaitingChildren), heldImplementing},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(sibling, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldAwaitingChildren, sibling: UntoldHeld}},
		},
		{
			name: "a member whose status a person moved out of the workflow owes nothing",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), backlogged},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldTaken, child: UntoldOutOfWorkflow}},
		},
		{
			name: "a merged root in merging, a member held from merging and one still reviewing whose pull request merged owe nothing",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Merging), heldFromMerging, newsMember(sibling, phase.Reviewing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4}), holderTook(sibling, map[DesignStep]int{DesignStepSpec: 4})},
				Merged: map[string]bool{newsRoot: true, child: true, sibling: true}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldMerged, child: UntoldMerged, sibling: UntoldMerged}},
		},
		{
			name: "a change to the checks alone on a merged root reaches its architect and nobody else",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5), newsGate(DesignStepCriteria, 3, 3)),
				Members: []Issue{newsMember(newsRoot, phase.Merging), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 5})},
				Merged: map[string]bool{newsRoot: true}},
			want: TreeNews{Architect: []NewsItem{criteriaNews(new(2), 3)},
				Untold: map[string]UntoldReason{newsRoot: UntoldMerged, child: UntoldNotConcerned}},
		},
		{
			name: "a lingering tree owes nothing, its architect included",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{lingering, newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldHeldBack, child: UntoldHeldBack}},
		},
		{
			name: "an unknown baseline owes, with no version to start from",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Admitted), newsMember(child, phase.Implementing), newsMember(sibling, phase.Testing)},
				Told:    []DesignTold{holderTook(sibling, map[DesignStep]int{})}},
			want: TreeNews{
				Members: []MemberNews{
					{Issue: child, Phase: phase.Implementing, Items: []NewsItem{specNews(nil, 5)}},
					{Issue: sibling, Phase: phase.Testing, Items: []NewsItem{specNews(nil, 5)}},
				},
				Architect: []NewsItem{specNews(nil, 5)},
				Untold:    map[string]UntoldReason{newsRoot: UntoldAdmitted},
			},
		},
		{
			name: "a version taken while none was approved owes from 0",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 2, 2)),
				Members: []Issue{newsMember(child, phase.Implementing)},
				Told:    []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 2}), holderTook(child, map[DesignStep]int{DesignStepSpec: 0})}},
			want: TreeNews{Members: []MemberNews{{Issue: child, Phase: phase.Implementing, Items: []NewsItem{specNews(new(0), 2)}}}},
		},
		{
			name: "a member released after the approval is not owed it: its baseline is that version",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Admitted), newsMember(child, phase.Planning)},
				Told:    []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(child, map[DesignStep]int{DesignStepSpec: 5})}},
			want: TreeNews{Architect: []NewsItem{specNews(new(4), 5)}, Untold: map[string]UntoldReason{newsRoot: UntoldAdmitted, child: UntoldTaken}},
		},
		{
			name: "accepting is held by the member's owning architect, the root's or a sub-architect's",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Accepting), newsMember(child, phase.Accepting)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Members: []MemberNews{
				{Issue: newsRoot, Phase: phase.Accepting, Items: []NewsItem{specNews(new(4), 5)}},
				{Issue: child, Phase: phase.Accepting, Items: []NewsItem{specNews(new(4), 5)}},
			}},
		},
		{
			name: "a step of a role the issue's plan defines is held by the role of the running step, as a phase of Legion's own workers is",
			facts: NewsFacts{Steps: specOnly, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), checking},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Members: []MemberNews{{Issue: child, Agent: "checker", Phase: phase.Step, Items: []NewsItem{specNews(new(4), 5)}}},
				Untold: map[string]UntoldReason{newsRoot: UntoldTaken}},
		},
		{
			name: "a deployment that gates no step owes nothing",
			facts: NewsFacts{Gates: newsRows(newsGate(DesignStepSpec, 5, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing)},
				Told:    []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldTaken}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OwedNews(tc.facts); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("OwedNews = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestOwedNewsOwesEachAgentWhatItHasNotTaken(t *testing.T) {
	t.Parallel()
	member := newsMember(newsRoot, phase.Step)
	member.Running = []RunningStep{
		{Task: "a", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: "checker", Phase: phase.Step, Agent: "p", RunsAsAgent: "p"},
		{Task: "b", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: "critic", Phase: phase.Step, Agent: "q", RunsAsAgent: "q"},
	}
	took := func(agent claim.Agent, version int) DesignTold {
		told := holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: version})
		told.Agent = agent
		return told
	}
	facts := NewsFacts{Steps: []DesignStep{DesignStepSpec}, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)), Members: []Issue{member},
		Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), took("p", 4), took("q", 5)}}

	want := TreeNews{Members: []MemberNews{{Issue: newsRoot, Agent: "p", Phase: phase.Step, Items: []NewsItem{specNews(new(4), 5)}}}}
	if got := OwedNews(facts); !reflect.DeepEqual(got, want) {
		t.Fatalf("OwedNews = %+v, want %+v: p's record lacks version 5 and q's holds it", got, want)
	}
	if got, owed := OwedNews(facts).MemberOf(newsRoot, "q"); owed {
		t.Fatalf("q is owed %+v, want nothing: its own record took version 5", got)
	}
}

func TestOwedNewsUsesTheRecordOfEachStepsStoredClaim(t *testing.T) {
	t.Parallel()
	tx := runFixtureTx(t)
	member := newsMember(newsRoot, phase.Step)
	member.Running = []RunningStep{
		{Task: "a", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: "checker", Phase: phase.Step, Agent: "p", RunsAsAgent: "p"},
		{Task: "b", Place: TaskPlace{Kind: PlaceStep, Position: 1}, Role: "critic", Phase: phase.Step, Agent: "q", RunsAsAgent: "q"},
	}
	took := func(agent claim.Agent, version int) DesignTold {
		told := holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: version})
		told.Agent = agent
		return told
	}
	checker, err := claim.AgentToken("legion", newsRoot, "checker")
	must(t, err)
	critic, err := claim.AgentToken("legion", newsRoot, "critic")
	must(t, err)
	facts := NewsFacts{Steps: []DesignStep{DesignStepSpec}, Gates: newsRows(newsGate(DesignStepSpec, 5, 5)), Members: []Issue{member},
		Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), took("", 5), took("p", 5), took("q", 4),
			took("checker", 4), took("critic", 5)},
		Runs: []Run{
			storedReaderRun(t, tx, newsRoot, StepPlace{Task: "a", Kind: PlaceStep, Place: 1}, "checker", checker, 1),
			storedReaderRun(t, tx, newsRoot, StepPlace{Task: "b", Kind: PlaceStep, Place: 1}, "critic", critic, 2),
		}}
	want := TreeNews{Members: []MemberNews{{Issue: newsRoot, Agent: "checker", Phase: phase.Step, Items: []NewsItem{specNews(new(4), 5)}}}}
	if got := OwedNews(facts); !reflect.DeepEqual(got, want) {
		t.Fatalf("OwedNews = %+v, want %+v: each stored claim keeps its own record despite the plan's names", got, want)
	}
}

func TestOwedNewsWeighsAMemberThatRunsNoStepOnEveryRecordOfItsAgents(t *testing.T) {
	t.Parallel()
	child := "LEGION-101"
	took := func(issue string, agent claim.Agent, versions map[DesignStep]int) DesignTold {
		told := holderTook(issue, versions)
		told.Agent = agent
		return told
	}
	written := func(told DesignTold, mark int64) DesignTold {
		told.OpeningMark = mark
		return told
	}
	steps := []DesignStep{DesignStepSpec, DesignStepCriteria}
	architect := architectTook(map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2})
	doneChild := newsMember(child, phase.Done)
	doneRoot := newsMember(newsRoot, phase.Done)
	for _, tc := range []struct {
		name  string
		facts NewsFacts
		want  TreeNews
	}{
		{
			name: "a merged child whose implementer took the approved spec",
			facts: NewsFacts{Steps: steps, Gates: newsRows(newsGate(DesignStepSpec, 4, 4), newsGate(DesignStepCriteria, 2, 2)),
				Members: []Issue{doneChild}, Merged: map[string]bool{child: true},
				Told: []DesignTold{architect, took(child, "", map[DesignStep]int{DesignStepSpec: 3, DesignStepCriteria: 1}),
					took(child, "implementer", map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 1})}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldNotConcerned}},
		},
		{
			name: "a done root whose records each took one step's approved version",
			facts: NewsFacts{Steps: steps, Gates: newsRows(newsGate(DesignStepSpec, 5, 5), newsGate(DesignStepCriteria, 2, 2)),
				Members: []Issue{doneRoot},
				Told: []DesignTold{architect, took(newsRoot, "", map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 1}),
					took(newsRoot, "implementer", map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldTaken}},
		},
		{
			name: "a done child whose merger's record took the opening its implementer's still owes",
			facts: NewsFacts{Steps: steps, Gates: newsRows(newsGate(DesignStepSpec, 5, 5), newsGate(DesignStepCriteria, 2, 2)),
				Members: []Issue{doneChild},
				Told: []DesignTold{architect, written(owingTheOpening(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2})), 1),
					written(took(child, "merger", map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldTaken}},
		},
		{
			name: "a child waiting on a person whose implementer's record owes the opening its planner's never owed",
			facts: NewsFacts{Steps: steps, Gates: newsRows(newsGate(DesignStepSpec, 2, 2), newsGate(DesignStepCriteria, 2, 2)),
				Members: []Issue{newsMember(child, phase.AwaitingPerson)},
				Told: []DesignTold{architect, written(took(child, "planner", map[DesignStep]int{DesignStepSpec: 1, DesignStepCriteria: 2}), 1),
					written(owingTheOpening(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 2})), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldAwaitingPerson}},
		},
		{
			name: "records tied at the highest mark, the later one owing the opening",
			facts: NewsFacts{Steps: steps, Gates: newsRows(newsGate(DesignStepSpec, 2, 2), newsGate(DesignStepCriteria, 2, 2)),
				Members: []Issue{newsMember(child, phase.AwaitingPerson)},
				Told: []DesignTold{architect, written(took(child, "planner", map[DesignStep]int{DesignStepSpec: 1, DesignStepCriteria: 2}), 2),
					written(owingTheOpening(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 2})), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldAwaitingPerson}},
		},
		{
			name: "records tied at the highest mark, the earlier one owing the opening",
			facts: NewsFacts{Steps: steps, Gates: newsRows(newsGate(DesignStepSpec, 2, 2), newsGate(DesignStepCriteria, 2, 2)),
				Members: []Issue{newsMember(child, phase.AwaitingPerson)},
				Told: []DesignTold{architect, written(owingTheOpening(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 2})), 2),
					written(took(child, "planner", map[DesignStep]int{DesignStepSpec: 1, DesignStepCriteria: 2}), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldAwaitingPerson}},
		},
		{
			name: "an agent that comes back on its own record after a settlement by another agent",
			facts: NewsFacts{Steps: steps, Gates: newsRows(newsGate(DesignStepSpec, 2, 2), newsGate(DesignStepCriteria, 2, 2)),
				Members: []Issue{newsMember(child, phase.AwaitingPerson)},
				Told: []DesignTold{architect, written(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 1, DesignStepCriteria: 2}), 1),
					written(owingTheOpening(took(child, "tester", map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 2})), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldAwaitingPerson}},
		},
		{
			name: "a merge that GitHub already made",
			facts: NewsFacts{Steps: steps, Gates: newsRows(newsGate(DesignStepSpec, 2, 2), newsGate(DesignStepCriteria, 2, 2)),
				Members: []Issue{doneChild}, Merged: map[string]bool{child: true},
				Told: []DesignTold{architect, written(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 1, DesignStepCriteria: 2}), 1),
					written(owingTheOpening(took(child, "tester", map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 2})), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldMerged}},
		},
		{
			name: "a done child none of whose records took the approved spec",
			facts: NewsFacts{Steps: steps, Gates: newsRows(newsGate(DesignStepSpec, 5, 5), newsGate(DesignStepCriteria, 2, 2)),
				Members: []Issue{doneChild},
				Told: []DesignTold{architect, took(child, "", map[DesignStep]int{DesignStepSpec: 3}),
					took(child, "implementer", map[DesignStep]int{DesignStepSpec: 4}), took(child, "tester", map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldDone}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OwedNews(tc.facts); !reflect.DeepEqual(got, tc.want) {
				t.Fatalf("OwedNews = %+v, want %+v", got, tc.want)
			}
		})
	}
}
