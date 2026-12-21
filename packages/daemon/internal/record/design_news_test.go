package record

import (
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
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

func newsApproval(step DesignStep, version int) NewsApproval {
	document := newsSpecDoc
	if step == DesignStepCriteria {
		document = newsCriteriaDoc
	}
	return NewsApproval{Issue: newsRoot, Step: step, Artifact: document, Version: version}
}

func newsRows(approvals ...NewsApproval) map[DesignStep]NewsApproval {
	rows := make(map[DesignStep]NewsApproval, len(approvals))
	for _, approval := range approvals {
		rows[approval.Step] = approval
	}
	return rows
}

var rootCitation = []plan.RequirementRef{{Issue: newsRoot, Block: "outcome"}}

func citingRuns(facts NewsFacts) NewsFacts {
	facts.Scopes = make(map[StepRef][]plan.RequirementRef)
	for _, member := range facts.Members {
		for _, step := range member.Running {
			run, open := RunOfStep(facts.Runs, member.Key, step)
			if !open {
				at := step.At
				if at == (TaskPlace{}) {
					at = step.Place
				}
				run.Ref = StepRef{task: TaskID{issue: member.Key, generation: member.Generation, id: step.Task}, kind: at.Kind, place: at.Position}
				if step.RunsAsAgent != "" {
					run.Claim, _ = claim.AgentToken("legion", member.Key, step.RunsAsAgent)
				}
				facts.Runs = append(facts.Runs, run)
			}
			facts.Scopes[run.Ref] = rootCitation
		}
	}
	return facts
}

func expectNewsScope(owed TreeNews) TreeNews {
	for i := range owed.Members {
		if len(owed.Members[i].Items) > 0 {
			owed.Members[i].Requirements = rootCitation
		}
	}
	return owed
}

// holderTook and architectTook are the told rows of issue's holder and of the root's architect.
func holderTook(issue string, versions map[DesignStep]int) DesignTold {
	return DesignTold{Issue: issue, Audience: AudienceHolder, Versions: versions}
}

func architectTook(versions map[DesignStep]int) DesignTold {
	return DesignTold{Issue: newsRoot, Audience: AudienceArchitect, Versions: versions}
}

// owingTheOpening is told owing the gate's opening (DesignTold.OpeningOwed).
func owingTheOpening(told DesignTold) DesignTold {
	told.OpeningOwed = true
	return told
}

// specNews and criteriaNews are the items of a step's document from a told version to the approved
// one; a nil from is a version the record does not know.
func specNews(from *int, to int) NewsItem {
	return NewsItem{Step: DesignStepSpec, ArtifactID: newsSpecDoc, From: from, To: to}
}

func criteriaNews(from *int, to int) NewsItem {
	return NewsItem{Step: DesignStepCriteria, ArtifactID: newsCriteriaDoc, From: from, To: to}
}

// Status and delivery credits still apply after a draft ceases to hold approved news.
func TestOwedNewsOwesEachHolderTheVersionsItHasNotTaken(t *testing.T) {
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
			name: "a spec change owes each citing task and the owner",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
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
			name: "verification candidates need the changed checks' requirement links before delivery",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 3)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2})}},
			want: TreeNews{
				Members: []MemberNews{
					{Issue: newsRoot, Phase: phase.Implementing, Items: []NewsItem{criteriaNews(new(2), 3)}},
					{Issue: child, Phase: phase.Implementing, Items: []NewsItem{criteriaNews(new(2), 3)}},
				},
				Architect: []NewsItem{criteriaNews(new(2), 3)},
			},
		},
		{
			name: "the absence of trusted approval owes nothing",
			facts: NewsFacts{
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldTaken, child: UntoldTaken}},
		},
		{
			name: "a pending opening is still owed after upgrade",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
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
			name: "a pending opening does not require an independent approval lookup",
			facts: NewsFacts{
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Testing)},
				Told: []DesignTold{owingTheOpening(architectTook(map[DesignStep]int{DesignStepSpec: 5})),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5}),
					owingTheOpening(holderTook(child, map[DesignStep]int{DesignStepSpec: 5}))}},
			want: TreeNews{Members: []MemberNews{{Issue: child, Phase: phase.Testing}}, ArchitectOpening: true,
				Untold: map[string]UntoldReason{newsRoot: UntoldTaken}},
		},
		{
			name: "an approved spec is owed independently of verification",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 2)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2}),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Architect: []NewsItem{specNews(new(4), 5)}, Members: []MemberNews{
				{Issue: newsRoot, Phase: phase.Implementing, Items: []NewsItem{specNews(new(4), 5)}},
				{Issue: child, Phase: phase.Implementing, Items: []NewsItem{criteriaNews(nil, 2), specNews(new(4), 5)}},
			}},
		},
		{
			name: "the owner can take both approved documents together",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 3)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2}),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{
				Members: []MemberNews{
					{Issue: newsRoot, Phase: phase.Implementing, Items: []NewsItem{criteriaNews(new(2), 3), specNews(new(4), 5)}},
					{Issue: child, Phase: phase.Implementing, Items: []NewsItem{criteriaNews(nil, 3), specNews(new(4), 5)}},
				},
				Architect: []NewsItem{criteriaNews(new(2), 3), specNews(new(4), 5)},
			},
		},
		{
			name: "admitted, awaiting_person, done and held owe nothing",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.AwaitingPerson), newsMember(child, phase.Admitted), heldImplementing, done},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4}), holderTook(sibling, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(third, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldAwaitingPerson, child: UntoldAdmitted, sibling: UntoldHeld, third: UntoldDone}},
		},
		{
			name: "a parent in awaiting_children owes nothing, for a reason of its own beside held's",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.AwaitingChildren), heldImplementing},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(sibling, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldAwaitingChildren, sibling: UntoldHeld}},
		},
		{
			name: "a member whose status a person moved out of the workflow owes nothing",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), backlogged},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldTaken, child: UntoldOutOfWorkflow}},
		},
		{
			name: "a merged root in merging, a member held from merging and one still reviewing whose pull request merged owe nothing",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Merging), heldFromMerging, newsMember(sibling, phase.Reviewing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4}), holderTook(sibling, map[DesignStep]int{DesignStepSpec: 4})},
				Merged: map[string]bool{newsRoot: true, child: true, sibling: true}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldMerged, child: UntoldMerged, sibling: UntoldMerged}},
		},
		{
			name: "a merged root's owner still receives verification news",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 3)),
				Members: []Issue{newsMember(newsRoot, phase.Merging), newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}),
					holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 5})},
				Merged: map[string]bool{newsRoot: true}},
			want: TreeNews{Architect: []NewsItem{criteriaNews(new(2), 3)},
				Members: []MemberNews{{Issue: child, Phase: phase.Implementing, Items: []NewsItem{criteriaNews(nil, 3)}}},
				Untold:  map[string]UntoldReason{newsRoot: UntoldMerged}},
		},
		{
			name: "a lingering tree owes nothing, its architect included",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{lingering, newsMember(child, phase.Implementing)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldHeldBack, child: UntoldHeldBack}},
		},
		{
			name: "an unknown baseline owes, with no version to start from",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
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
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 2)),
				Members: []Issue{newsMember(child, phase.Implementing)},
				Told:    []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 2}), holderTook(child, map[DesignStep]int{DesignStepSpec: 0})}},
			want: TreeNews{Members: []MemberNews{{Issue: child, Phase: phase.Implementing, Items: []NewsItem{specNews(new(0), 2)}}}},
		},
		{
			name: "a member released after the approval is not owed it: its baseline is that version",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Admitted), newsMember(child, phase.Planning)},
				Told:    []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(child, map[DesignStep]int{DesignStepSpec: 5})}},
			want: TreeNews{Architect: []NewsItem{specNews(new(4), 5)}, Untold: map[string]UntoldReason{newsRoot: UntoldAdmitted, child: UntoldTaken}},
		},
		{
			name: "accepting is held by the member's owning architect, the root's or a sub-architect's",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Accepting), newsMember(child, phase.Accepting)},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Members: []MemberNews{
				{Issue: newsRoot, Phase: phase.Accepting, Items: []NewsItem{specNews(new(4), 5)}},
				{Issue: child, Phase: phase.Accepting, Items: []NewsItem{specNews(new(4), 5)}},
			}},
		},
		{
			name: "a step of a role the deployment defines is held by the role of the running step, as a phase of Legion's own workers is",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)),
				Members: []Issue{newsMember(newsRoot, phase.Implementing), checking},
				Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 5}),
					holderTook(child, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Members: []MemberNews{{Issue: child, Agent: "checker", Phase: phase.Step, Items: []NewsItem{specNews(new(4), 5)}}},
				Untold: map[string]UntoldReason{newsRoot: UntoldTaken}},
		},
		{
			name: "a task takes no news when no approved document was recorded",
			facts: NewsFacts{
				Members: []Issue{newsMember(newsRoot, phase.Implementing)},
				Told:    []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 4}), holderTook(newsRoot, map[DesignStep]int{DesignStepSpec: 4})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldTaken}},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := OwedNews(citingRuns(tc.facts)); !reflect.DeepEqual(got, expectNewsScope(tc.want)) {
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
	facts := citingRuns(NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)), Members: []Issue{member},
		Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), took("p", 4), took("q", 5)}})

	want := TreeNews{Members: []MemberNews{{Issue: newsRoot, Agent: "p", Phase: phase.Step, Items: []NewsItem{specNews(new(4), 5)}}}}
	if got := OwedNews(facts); !reflect.DeepEqual(got, expectNewsScope(want)) {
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
	facts := NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5)), Members: []Issue{member},
		Told: []DesignTold{architectTook(map[DesignStep]int{DesignStepSpec: 5}), took("", 5), took("p", 5), took("q", 4),
			took("checker", 4), took("critic", 5)},
		Runs: []Run{
			storedReaderRun(t, tx, newsRoot, StepPlace{Task: "a", Kind: PlaceStep, Place: 1}, "checker", checker, 1),
			storedReaderRun(t, tx, newsRoot, StepPlace{Task: "b", Kind: PlaceStep, Place: 1}, "critic", critic, 2),
		}}
	want := TreeNews{Members: []MemberNews{{Issue: newsRoot, Agent: "checker", Phase: phase.Step, Items: []NewsItem{specNews(new(4), 5)}}}}
	if got := OwedNews(citingRuns(facts)); !reflect.DeepEqual(got, expectNewsScope(want)) {
		t.Fatalf("OwedNews = %+v, want %+v: each stored claim keeps its own record despite the plan's names", got, want)
	}
}

// A member that runs no step is weighed on every record of its agents, folded into one: each
// step's highest version any of them took, and the opening of the record whose opening was written
// last (DesignTold.OpeningMark). A merged child whose accepting start wrote the issue's own record
// at spec 3, and whose implementer took spec 4 in its retro, owes nothing of spec 4, so the
// criteria the root approves then leave it not concerned, not merged. A done root whose own record
// took spec 5 and whose implementer took criteria 2 took both. A done child whose merger's record
// took the opening after its implementer's was settled owed took the opening. A child waiting on a
// person, whose implementer's record was settled owed after its planner's was settled not owed,
// owes it, and so does one whose two records tie at the highest mark, either of them owing it, in
// either order. A child whose tester's record was settled owed at a reopening, and whose
// implementer came back on its own record, not owed since the close before it, owes the opening
// while it waits on a person, and so does a child whose merge GitHub made, which started no merger:
// no record of the merge was written, and the tester's is the last written. A done child none of
// whose records took spec 5 is still owed it, and names its phase.
func TestOwedNewsWeighsAMemberThatRunsNoStepOnEveryRecordOfItsAgents(t *testing.T) {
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
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 4), newsApproval(DesignStepCriteria, 2)),
				Members: []Issue{doneChild}, Merged: map[string]bool{child: true},
				Told: []DesignTold{architect, took(child, "", map[DesignStep]int{DesignStepSpec: 3, DesignStepCriteria: 1}),
					took(child, "implementer", map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 1})}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldMerged}},
		},
		{
			name: "a done root whose records each took one step's approved version",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 2)),
				Members: []Issue{doneRoot},
				Told: []DesignTold{architect, took(newsRoot, "", map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 1}),
					took(newsRoot, "implementer", map[DesignStep]int{DesignStepSpec: 4, DesignStepCriteria: 2})}},
			want: TreeNews{Untold: map[string]UntoldReason{newsRoot: UntoldTaken}},
		},
		{
			name: "a done child whose merger's record took the opening its implementer's still owes",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 2)),
				Members: []Issue{doneChild},
				Told: []DesignTold{architect, written(owingTheOpening(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2})), 1),
					written(took(child, "merger", map[DesignStep]int{DesignStepSpec: 5, DesignStepCriteria: 2}), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldTaken}},
		},
		{
			name: "a child waiting on a person whose implementer's record owes the opening its planner's never owed",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 2), newsApproval(DesignStepCriteria, 2)),
				Members: []Issue{newsMember(child, phase.AwaitingPerson)},
				Told: []DesignTold{architect, written(took(child, "planner", map[DesignStep]int{DesignStepSpec: 1, DesignStepCriteria: 2}), 1),
					written(owingTheOpening(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 2})), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldAwaitingPerson}},
		},
		{
			name: "records tied at the highest mark, the later one owing the opening",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 2), newsApproval(DesignStepCriteria, 2)),
				Members: []Issue{newsMember(child, phase.AwaitingPerson)},
				Told: []DesignTold{architect, written(took(child, "planner", map[DesignStep]int{DesignStepSpec: 1, DesignStepCriteria: 2}), 2),
					written(owingTheOpening(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 2})), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldAwaitingPerson}},
		},
		{
			name: "records tied at the highest mark, the earlier one owing the opening",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 2), newsApproval(DesignStepCriteria, 2)),
				Members: []Issue{newsMember(child, phase.AwaitingPerson)},
				Told: []DesignTold{architect, written(owingTheOpening(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 2})), 2),
					written(took(child, "planner", map[DesignStep]int{DesignStepSpec: 1, DesignStepCriteria: 2}), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldAwaitingPerson}},
		},
		{
			name: "an agent that comes back on its own record after a settlement by another agent",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 2), newsApproval(DesignStepCriteria, 2)),
				Members: []Issue{newsMember(child, phase.AwaitingPerson)},
				Told: []DesignTold{architect, written(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 1, DesignStepCriteria: 2}), 1),
					written(owingTheOpening(took(child, "tester", map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 2})), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldAwaitingPerson}},
		},
		{
			name: "a merge that GitHub already made",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 2), newsApproval(DesignStepCriteria, 2)),
				Members: []Issue{doneChild}, Merged: map[string]bool{child: true},
				Told: []DesignTold{architect, written(took(child, "implementer", map[DesignStep]int{DesignStepSpec: 1, DesignStepCriteria: 2}), 1),
					written(owingTheOpening(took(child, "tester", map[DesignStep]int{DesignStepSpec: 2, DesignStepCriteria: 2})), 2)}},
			want: TreeNews{Untold: map[string]UntoldReason{child: UntoldMerged}},
		},
		{
			name: "a done child none of whose records took the approved spec",
			facts: NewsFacts{Approvals: newsRows(newsApproval(DesignStepSpec, 5), newsApproval(DesignStepCriteria, 2)),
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
