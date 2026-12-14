package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
)

// newsRoot is the root of the tree every case of OwedNews's table stands on.
const newsRoot = "LEGION-100"

// newsSpecDoc and newsCriteriaDoc are the root's primary and Verification documents.
const (
	newsSpecDoc     = "doc-spec"
	newsCriteriaDoc = "doc-criteria"
)

// newsMember is a member of newsRoot's tree standing in at, in the workflow, running the step of
// today's line that runs as at, where one does (RunningOf of a run with no plan rows): a role is
// read from a step the issue runs (Issue.RunWorkerAt), never from its phase alone. The step names
// no agent, as a step whose plan names none, so its news is the issue's own record (ToldRow).
func newsMember(key string, at phase.Phase) Issue {
	member := Issue{Key: key, Tree: newsRoot, Phase: at, Status: "in_progress", Generation: 1}
	for _, step := range RunningOf(PhaseCopy{Phase: at}, false, nil) {
		step.Agent, step.RunsAsAgent = "", ""
		member.Running = append(member.Running, step)
	}
	return member
}

// newsApproval is the root's record of step's document, approved at approved (0 for none).
func newsApproval(step DesignStep, approved int) DesignApproval {
	document := newsSpecDoc
	if step == DesignStepCriteria {
		document = newsCriteriaDoc
	}
	approval := DesignApproval{Issue: newsRoot, Step: step, ArtifactID: document}
	if approved > 0 {
		approval.ApprovedVersion = new(approved)
	}
	return approval
}

// newsRows is approvals by step.
func newsRows(approvals ...DesignApproval) map[DesignStep]DesignApproval {
	rows := map[DesignStep]DesignApproval{}
	for _, approval := range approvals {
		rows[approval.Step] = approval
	}
	return rows
}

// holderTook and architectTook are the told rows of issue's holder and of the root's architect.
func holderTook(issue string, versions map[DesignStep]int) DesignTold {
	return DesignTold{Issue: issue, Audience: AudienceHolder, Versions: versions}
}

func architectTook(versions map[DesignStep]int) DesignTold {
	return DesignTold{Issue: newsRoot, Audience: AudienceArchitect, Versions: versions}
}

// specNews and criteriaNews are the items of a step's document from a told version to the approved
// one; a nil from is a version the record does not know.
func specNews(from *int, to int) NewsItem {
	return NewsItem{Step: DesignStepSpec, ArtifactID: newsSpecDoc, From: from, To: to}
}

func criteriaNews(from *int, to int) NewsItem {
	return NewsItem{Step: DesignStepCriteria, ArtifactID: newsCriteriaDoc, From: from, To: to}
}

// owedTo is what a member standing in at is owed on its own record, under the task of the step
// newsMember runs there.
func owedTo(issue string, at phase.Phase, items ...NewsItem) MemberNews {
	return MemberNews{Issue: issue, Phase: at, Tasks: []string{"a"}, Items: items}
}

// OwedNews is the one rule for what a tree owes of its approved design, and each row of this table
// is one of its conditions: the step must be one the project requires approved, the approved
// version above what the holder took or a version the record does not know, the step one that
// concerns the member, the member in the workflow with a phase someone holds in a tree that does
// not linger, and its pull request not merged. The root architect's row is weighed on its own rule
// beside the members'. Each member owed nothing is named with the first reason that holds
// (UntoldReason), the linger last.
func TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken(t *testing.T) {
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
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Testing), newsMember(sibling, phase.Reviewing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4}), holderTook(sibling, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{
				Members: []MemberNews{
					owedTo(newsRoot, phase.Implementing, specNews(new(4), 5)),
					owedTo(child, phase.Testing, specNews(new(4), 5)),
					owedTo(sibling, phase.Reviewing, specNews(new(4), 5)),
				},
				Architect: []NewsItem{specNews(new(4), 5)},
			},
		},
		{
			name: "a criteria change owes the root alone and no child",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 3)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2})}},
			want: TreeNews{
				Members:   []MemberNews{owedTo(newsRoot, phase.Implementing, criteriaNews(new(2), 3))},
				Architect: []NewsItem{criteriaNews(new(2), 3)},
				Untold:    map[string]UntoldReason{child: UntoldNotConcerned},
			},
		},
		{
			name: "a change to both documents owes the root both and a child the spec",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 3)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2}),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{
				Members: []MemberNews{
					owedTo(newsRoot, phase.Implementing, specNews(new(4), 5), criteriaNews(new(2), 3)),
					owedTo(child, phase.Implementing, specNews(new(4), 5)),
				},
				Architect: []NewsItem{specNews(new(4), 5), criteriaNews(new(2), 3)},
			},
		},
		{
			name: "admitted, awaiting_person, done and held owe nothing",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.AwaitingPerson), newsMember(child, phase.Admitted), heldImplementing, done},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4}), holderTook(sibling, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(third, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldAwaitingPerson, child: UntoldAdmitted, sibling: UntoldHeld, third: UntoldDone}},
		},
		{
			name: "a parent in awaiting_children owes nothing, for a reason of its own beside held's",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.AwaitingChildren), heldImplementing},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(sibling, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldAwaitingChildren, sibling: UntoldHeld}},
		},
		{
			name: "a member whose status a person moved out of the workflow owes nothing",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), backlogged},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldTaken, child: UntoldOutOfWorkflow}},
		},
		{
			name: "a merged root in merging, a member held from merging and one still reviewing whose pull request merged owe nothing",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Merging), heldFromMerging, newsMember(sibling, phase.Reviewing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4}), holderTook(sibling, map[DesignStep]int{DesignStepSpec: 4})},
				Merged: map[string]bool{newsRoot: true, child: true, sibling: true}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldMerged, child: UntoldMerged, sibling: UntoldMerged}},
		},
		{
			name: "a change to the checks alone on a merged root reaches its architect and nobody else",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 3)),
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
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{lingering, newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldHeldBack, child: UntoldHeldBack}},
		},
		{
			name: "an unknown baseline owes, with no version to start from",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Admitted), newsMember(child, phase.Implementing), newsMember(sibling, phase.Testing)},
				Told:    []DesignTold{holderTook(sibling, map[DesignStep]int{})}},
			want: TreeNews{
				Members: []MemberNews{
					owedTo(child, phase.Implementing, specNews(nil, 5)),
					owedTo(sibling, phase.Testing, specNews(nil, 5)),
				},
				Architect: []NewsItem{specNews(nil, 5)},
				Untold:    map[string]UntoldReason{newsRoot: UntoldAdmitted},
			},
		},
		{
			name: "a version taken while none was approved owes from 0",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 2)),
				Members: []Issue{newsMember(child, phase.Implementing)},
				Told:    []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 2}), holderTook(child, map[DesignStep]int{DesignStepSpec: 0})}},
			want: TreeNews{Members: []MemberNews{owedTo(child, phase.Implementing, specNews(new(0), 2))}},
		},
		{
			name: "a member released after the approval is not owed it: its baseline is that version",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Admitted), newsMember(child, phase.Planning)},
				Told:    []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(child, map[DesignStep]int{DesignStepSpec: 5})}},
			want: TreeNews{Architect: []NewsItem{specNews(new(4), 5)}, Untold: map[string]UntoldReason{newsRoot: UntoldAdmitted, child: UntoldTaken}},
		},
		{
			name: "accepting is held by the member's owning architect, the root's or a sub-architect's",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Accepting), newsMember(child, phase.Accepting)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Members: []MemberNews{
				owedTo(newsRoot, phase.Accepting, specNews(new(4), 5)),
				owedTo(child, phase.Accepting, specNews(new(4), 5)),
			}},
		},
		{
			name: "a step of a role the deployment defines is held by the role of the running step, as a phase of Legion's own workers is",
			facts: NewsFacts{Steps: specOnly, Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), checking},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Members: []MemberNews{{Issue: child, Agent: "checker", Phase: phase.Step, Tasks: []string{"a"},
				Items: []NewsItem{specNews(new(4), 5)}}},
				Untold: map[string]UntoldReason{newsRoot: UntoldTaken}},
		},
		{
			name: "a project that requires no approval owes nothing",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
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

// Each agent that holds a step of a member is owed what its own record lacks: a member whose two
// running tasks are worked by agents p and q, each with a holder record of its own, the spec
// approved at version 5, p's record at version 4 and q's at 5, owes one entry, p's, from 4 to 5,
// and q, which took 5, nothing. Read as one row for each issue and audience, the row the later
// credit wrote stands at 5 and the member owes nothing, so p is never told.
func TestOwedNewsOwesEachAgentWhatItHasNotTaken(t *testing.T) {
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
	facts := NewsFacts{Steps: []DesignStep{DesignStepSpec}, Approvals: newsRows(newsApproval(DesignStepSpec, 5)), Members: []Issue{member},
		Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), took("p", 4), took("q", 5)}}

	want := TreeNews{Members: []MemberNews{{Issue: newsRoot, Agent: "p", Phase: phase.Step, Tasks: []string{"a"}, Items: []NewsItem{specNews(new(4), 5)}}}}
	if got := OwedNews(facts); !reflect.DeepEqual(got, want) {
		t.Fatalf("OwedNews = %+v, want %+v: p's record lacks version 5 and q's holds it", got, want)
	}
	if got, owed := OwedNews(facts).MemberOf(newsRoot, "q"); owed {
		t.Fatalf("q is owed %+v, want nothing: its own record took version 5", got)
	}
}

// The plan's name does not replace the claim an existing run recorded. Each worker's news is
// weighed on that claim's own record, as its holder lookup and every later send weigh it.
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
	facts := NewsFacts{Steps: []DesignStep{DesignStepSpec}, Approvals: newsRows(newsApproval(DesignStepSpec, 5)), Members: []Issue{member},
		Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), took("", 5), took("p", 5), took("q", 4),
			took("checker", 4), took("critic", 5)},
		Runs: []Run{
			storedReaderRun(t, tx, newsRoot, StepPlace{Task: "a", Kind: PlaceStep, Place: 1}, "checker", checker, 1),
			storedReaderRun(t, tx, newsRoot, StepPlace{Task: "b", Kind: PlaceStep, Place: 1}, "critic", critic, 2),
		}}
	want := TreeNews{Members: []MemberNews{{Issue: newsRoot, Agent: "checker", Phase: phase.Step, Tasks: []string{"a"},
		Items: []NewsItem{specNews(new(4), 5)}}}}
	if got := OwedNews(facts); !reflect.DeepEqual(got, want) {
		t.Fatalf("OwedNews = %+v, want %+v: each stored claim keeps its own record despite the plan's names", got, want)
	}
}

// A member that runs no step is weighed on every record of its agents, folded into one: each
// step's highest version any of them took. A merged child whose accepting start wrote the issue's
// own record at spec 3, and whose implementer took spec 4 in its retro, owes nothing of spec 4, so
// the criteria the root approves then leave it not concerned, not merged. A done root whose own
// record took spec 5 and whose implementer took criteria 2 took both. A done child none of whose
// records took spec 5 is still owed it, and names its phase.
func TestOwedNewsWeighsAMemberThatRunsNoStepOnEveryRecordOfItsAgents(t *testing.T) {
	child := "LEGION-101"
	took := func(issue string, agent claim.Agent, versions map[DesignStep]int) DesignTold {
		told := holderTook(issue, versions)
		told.Agent = agent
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
			facts: NewsFacts{Steps: steps, Approvals: newsRows(newsApproval(DesignStepSpec, 4), newsApproval(DesignStepCriteria, 2)),
				Members: []Issue{doneChild}, Merged: map[string]bool{child: true},
				Told: []DesignTold{architect, took(child, "", map[DesignStep]int{DesignStepSpec: 3, DesignStepCriteria: 1}),
					took(child, "implementer", map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 1})}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldNotConcerned}},
		},
		{
			name: "a done root whose records each took one step's approved version",
			facts: NewsFacts{Steps: steps, Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 2)),
				Members: []Issue{doneRoot},
				Told: []DesignTold{architect, took(newsRoot, "", map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 1}),
					took(newsRoot, "implementer", map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldTaken}},
		},
		{
			name: "a done child none of whose records took the approved spec",
			facts: NewsFacts{Steps: steps, Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 2)),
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
