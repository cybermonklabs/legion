package admit

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	finishedRoot = "LEGION-1"
	planning     = "LEGION-2" // mid-run in its first phases: handed over
	heldTesting  = "LEGION-3" // held from testing: handed over
	inRetro      = "LEGION-4" // in retro, past an approved review: handed over
	awaiting     = "LEGION-5" // in merging, not merged yet: handed over
	inAccepting  = "LEGION-6" // waiting on its architect's acceptance: handed over
	finished     = "LEGION-7" // done: stays
	parked       = "LEGION-8" // parked by a person: stays
	unstarted    = "LEGION-9" // still admitted: handed over
	lingerOfRoot = uint64(1)
)

// A root whose tree stays done through its linger hands each child it left in the workflow to
// Legion as a root of its own, whatever phase the child stands in: here planning, held from
// testing, retro, merging and accepting. One Dispatch write sets the child todo with the legion
// label, and that write's event admits the child as an orphan with its own architect, as the
// label and the todo do when a person sets them. Before, the child stayed suspended, unlabelled
// and with no architect, and nothing ran it again (LEGION-624). Every phase carries into the new
// generation, since re-planning a child that is past its review would lose completed work. A
// child that is finished or parked stays with the tree.
// The child still at admitted is handed over too. Its closed tree will not offer it a slot.
// The close writes no hand-over itself: a reopen within the linger can still resume the members.
func TestAFinishedRootSettlesItsUnfinishedChildrenWhenItsLingerEnds(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	apply(t, pool, admission, "root-parked", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	if got := handOvers(t, pool); len(got) != 0 {
		t.Fatalf("hand-overs while the tree lingers = %v, want none: the root can still come back", got)
	}

	expireLinger(t, pool, admission, engine)
	if got, want := handOvers(t, pool), []string{planning, heldTesting, inRetro, awaiting, inAccepting, unstarted}; !slices.Equal(got, want) {
		t.Fatalf("hand-overs once the linger ended = %v, want %v", got, want)
	}
	if got := messagedChildren(t, pool); len(got) != 0 {
		t.Fatalf("children told a person finishes them = %v, want none: every phase carries over", got)
	}

	// The write's event carries the todo and label. The hand-over fence identifies it as a
	// state-carrying root promotion, rather than the ordinary child re-entry path.
	apply(t, pool, admission, "planning-handed-over", intake.DispatchIssue{Key: planning, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", Title: planning, Parent: finishedRoot, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
	got := issue(t, pool, planning)
	if got.Tree != planning || got.Phase != phase.Planning || got.Generation != 2 || got.Status != "in_progress" || architectStarts(t, pool, planning) != 1 {
		t.Fatalf("the handed-over child = %#v with %d architect starts, want its own planning root, generation 2, with its architect started once", got, architectStarts(t, pool, planning))
	}
	for _, key := range []string{heldTesting, inRetro, awaiting, inAccepting, finished, parked, unstarted} {
		if got := issue(t, pool, key); got.Tree != finishedRoot || got.Generation != 1 {
			t.Fatalf("%s = %#v, want it left in %s's tree until its own hand-over event", key, got, finishedRoot)
		}
	}
}

// A merged root's close waits in verifying for the rest of its tree, holding no slot, since
// verifying is past the root's own review (record.KeepsSlot). No child is disturbed, and the
// close comes at the read after the last of them leaves — here the architect moving each to icebox — and
// once the production check of the root's generation recorded its pass, which this test seeds as
// the check Legion opens in verifying. That close lingers the tree. Nothing is left mid-run by
// then, so the linger's end hands no child over. A pull request opened from the root's branch
// while it waits is new work and leaves the merge it waits on standing.
//
// The released child that has never started a phase holds the close too.
func TestAMergedRootWaitsForItsChildrenAndClosesWhenTheLastLeaves(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	if result, err := applyRankedFact(t, context.Background(), pool, "github", "merged", intake.PullRequestMerged{Repo: "acme/widgets", Number: 1, MergeSHA: "merge-1"}, engine, admission); err != nil || result.Refusal != nil {
		t.Fatalf("merge %s = %+v, %v", finishedRoot, result.Refusal, err)
	}
	if got := issue(t, pool, finishedRoot); got.Phase != phase.Verifying || got.Lingers() {
		t.Fatalf("the merged root = %#v, want it in verifying, not lingering", got)
	}
	for _, key := range []string{planning, heldTesting, inRetro, awaiting, inAccepting} {
		if got := issue(t, pool, key); got.Generation != 1 || got.Tree != finishedRoot {
			t.Fatalf("%s after its root's merge = %#v, want it untouched in %s's tree", key, got, finishedRoot)
		}
	}
	if result, err := applyRankedFact(t, context.Background(), pool, "github", "follow-up-opened", intake.PullRequestOpened{Repo: "acme/widgets", Number: 2, Branch: "legion/LEGION-1", HeadSHA: "follow-up", UpdatedAt: fixedNow.Add(time.Hour)}, engine, admission); err != nil || result.Refusal != nil {
		t.Fatalf("open a follow-up pull request from %s's branch = %+v, %v", finishedRoot, result.Refusal, err)
	}
	if got := issue(t, pool, finishedRoot); got.Phase != phase.Verifying {
		t.Fatalf("the merged root once a follow-up pull request opened = %#v, want it still in verifying", got)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		pr, err := record.NewStore().PullRequestOnBranch(context.Background(), tx, finishedRoot, claim.IssueBranch(finishedRoot))
		if err != nil || pr == nil || pr.Number != 1 || pr.State != record.PullRequestMerged {
			t.Fatalf("the root's pull request once a follow-up opened = %+v, %v, want #1 merged", pr, err)
		}
	})

	// Every member leaves the root waiting, the unstarted one among them: icebox takes it out of the
	// workflow (a Dispatch backlog would keep it there, stopped).
	park := func(seq int, key string) {
		t.Helper()
		apply(t, pool, admission, "icebox-"+key, intake.DispatchIssue{Key: key, ResolvedRepo: "acme/widgets", Seq: int64(seq) + 4, Type: "issue.updated", Status: "icebox", Title: key, Parent: finishedRoot, Rank: "B"}, engine)
	}
	for seq, key := range []string{planning, heldTesting, inRetro, awaiting, inAccepting, unstarted} {
		park(seq, key)
		if got := issue(t, pool, finishedRoot); got.Phase != phase.Verifying {
			t.Fatalf("the root once %s was parked = %#v, want it still waiting in verifying", key, got)
		}
	}
	inTx(t, pool, func(tx pgx.Tx) {
		opened := fixedNow.Truncate(time.Microsecond)
		if err := record.NewStore().PutProductionCheck(context.Background(), tx, record.ProductionCheck{Issue: finishedRoot, Project: "LEGION", Tree: finishedRoot,
			Repo: "acme/widgets", Number: 1, MergeSHA: "merge-1", OpenedAt: opened, BoundAt: opened.Add(time.Hour), Role: claim.RoleTester, Looks: 1,
			ClosedAt: &opened, Outcome: record.CheckRecorded, Generation: 1}); err != nil {
			t.Fatalf("seed the root's recorded production check: %v", err)
		}
	})
	if result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "outbox", "read", intake.CloseChecksRead{Issue: finishedRoot, Generation: 1, ReadAt: fixedNow.Add(time.Second),
		Answer: &record.CheckReadAnswer{Results: dispatch.IssueResults{Issue: finishedRoot}}}, engine, admission); err != nil || result.Refusal != nil {
		t.Fatalf("read %s's checks = %+v, %v", finishedRoot, result.Refusal, err)
	}
	settleOwedPasses(t, pool, admission)
	if got := issue(t, pool, finishedRoot); got.Phase != phase.Done || !got.Lingers() {
		t.Fatalf("the root at the read after its last child left = %#v, want it done and lingering", got)
	}
	assertSlots(t, pool, nil)

	expireLinger(t, pool, admission, engine)
	if got := handOvers(t, pool); len(got) != 0 {
		t.Fatalf("hand-overs once the linger ended = %v, want none: every member was parked before the close", got)
	}
}

// The end of a closed root's linger hands over every member it left in the workflow but one Dispatch
// stops in backlog. A person moves the planning member to backlog, which keeps it in the workflow
// (R36 of dispatch://INFRA-3570/spec), and then closes the root; when the linger ends, the other
// unfinished members are handed over as TestAFinishedRootSettlesItsUnfinishedChildrenWhenItsLingerEnds
// hands them over, and the backlogged member gets no hand-over write: a person's stop wins, and
// Dispatch refuses the daemon's todo over backlog besides. It keeps its recorded run in the closed
// tree: its tree, its generation and its phase.
func TestALingerEndHandsNoBackloggedMemberOver(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	apply(t, pool, admission, "planning-backlog", intake.DispatchIssue{Key: planning, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "backlog", Title: planning, Parent: finishedRoot, Rank: "B"}, engine)
	if got := issue(t, pool, planning); got.Phase != phase.Planning || got.DispatchStatus != "backlog" {
		t.Fatalf("%s after a person's backlog = %#v, want it kept in planning with Dispatch's backlog: the case's premise", planning, got)
	}
	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	if got := issue(t, pool, finishedRoot); got.Phase != phase.Done || !got.Lingers() {
		t.Fatalf("the root after a person's done = %#v, want it done and lingering: the case's premise", got)
	}

	expireLinger(t, pool, admission, engine)
	if got, want := handOvers(t, pool), []string{heldTesting, inRetro, awaiting, inAccepting, unstarted}; !slices.Equal(got, want) {
		t.Fatalf("hand-overs once the linger ended = %v, want %v: a member in Dispatch backlog is left alone", got, want)
	}
	if got := issue(t, pool, planning); got.Tree != finishedRoot || got.Generation != 1 || got.Phase != phase.Planning || got.DispatchStatus != "backlog" {
		t.Fatalf("the backlogged %s after the linger ended = %#v, want its run kept: in %s's tree at generation 1, planning, in backlog", planning, got, finishedRoot)
	}
}

// Every phase carries across a durable hand-over. The child is a new root generation, but its gate,
// pull request head, phase rows and phase itself stay intact; promotion starts the architect and the
// role that owns a worked phase. A child in accepting waits on its architect, now its own tree's,
// which promotion starts with no phase named, and no phase worker. Every phase resumes as itself
// (workflow.ResumePhase): the merger merges, so a carried merging child's merger is started again
// to merge. A child carried in reviewing keeps the commit its reviewer's newest recorded review
// read (record.PhaseRow.ReviewedHead) on the reviewer's carried row, since readmit's carry returns
// before the generation's clear.
func TestAHandedOverChildCarriesItsPhaseGateAndPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		phase   phase.Phase
		resumes phase.Phase
		prState record.PullRequestState
		role    claim.Role
		// reviewed is the commit the reviewer's carried row holds, "" for a case that seeds no
		// reviewer row.
		reviewed string
	}{
		{name: "planning", phase: phase.Planning, resumes: phase.Planning, prState: record.PullRequestOpen, role: claim.RolePlanner},
		{name: "implementing", phase: phase.Implementing, resumes: phase.Implementing, prState: record.PullRequestOpen, role: claim.RoleImplementer},
		{name: "testing", phase: phase.Testing, resumes: phase.Testing, prState: record.PullRequestOpen, role: claim.RoleTester},
		{name: "reviewing", phase: phase.Reviewing, resumes: phase.Reviewing, prState: record.PullRequestOpen, role: claim.RoleReviewer,
			reviewed: "1111111111111111111111111111111111111111"},
		{name: "retro", phase: phase.Retro, resumes: phase.Retro, prState: record.PullRequestOpen, role: claim.RoleImplementer},
		{name: "merging", phase: phase.Merging, resumes: phase.Merging, prState: record.PullRequestOpen, role: claim.RoleMerger},
		{name: "accepting", phase: phase.Accepting, resumes: phase.Accepting, prState: record.PullRequestOpen, role: claim.RoleArchitect},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			const root, child, artifact = "LEGION-208", "LEGION-209", "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26"
			// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
			until := fixedNow.Add(-time.Hour)
			parent := root
			var reviewedClaim claim.Token
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				puts := []error{
					seedPut(context.Background(), tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
					seedPut(context.Background(), tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: tc.phase, Generation: 1, Status: "retro", Rank: "B", LastDispatchSeq: 1}),
					records.PutGate(context.Background(), tx, record.DesignGate{Issue: root, ArtifactID: artifact, LatestVersion: 2, ApprovedVersion: new(2)}),
					records.PutPullRequest(context.Background(), tx, record.PullRequest{Issue: child, Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head-42", Generation: 1, State: tc.prState}),
					records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
					// What the child's holder took of the old root's gate: version 1, below the
					// version the gate the carry copies stands approved at.
					records.RaiseTold(context.Background(), tx, child, record.AudienceHolder, "", []record.NewsItem{{Step: record.DesignStepSpec, To: 1}}, fixedNow),
				}
				if tc.reviewed != "" {
					at := fixedNow.Add(-time.Hour)
					run, err := recordtest.SeedEntry(context.Background(), tx, records, child, claim.RoleReviewer,
						record.RunEntry{Entry: 1, Task: "Review the previous change."}, at)
					if err != nil {
						t.Fatal(err)
					}
					if _, _, err := records.EndRun(context.Background(), tx, run.Ref, tc.reviewed); err != nil {
						t.Fatal(err)
					}
					kept := run.Kept
					historical := kept
					historical.EndedAt, historical.EndCommit = new(at.Add(time.Second)), new(tc.reviewed)
					historical.Session, historical.Result = new("carried-review-session"), new(string(workflow.ResultFailed))
					body, err := json.Marshal(historical)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := tx.Exec(context.Background(), `update step_starts set record = $7
						where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`,
						run.Ref.Issue(), int64(run.Ref.Generation()), run.Ref.Task().String(), run.Ref.Kind(), run.Ref.Position(), run.Ref.Starts(), body); err != nil {
						t.Fatal(err)
					}
					reviewedClaim = run.Claim
					puts = append(puts, records.PutPhase(context.Background(), tx, record.PhaseRow{Issue: child, Role: claim.RoleReviewer,
						Claim: reviewedClaim, StepTask: run.Ref.Task().String(), StepPlace: run.Ref.Position(), ReviewedHead: tc.reviewed,
						Decision: &record.ReviewDecision{State: "changes_requested", Head: tc.reviewed, Body: "Changes needed."}}))
					at = fixedNow
					_, err = records.StartRun(context.Background(), tx, run.Ref.Task(), run.Ref.Place().TaskPlace(),
						record.RunStart{Claim: reviewedClaim, StartedAt: at, Entry: record.RunEntry{Entry: 2, Task: "Review the change."},
							Record: func(ref record.StepRef) record.StepRecord {
								kept.ID, kept.StartedAt = workflow.StepID(child, 1, ref.Place(), ref.Starts()), &at
								return kept
							}})
					if err != nil {
						t.Fatal(err)
					}
				}
				for _, put := range puts {
					if put != nil {
						t.Fatalf("seed: %v", put)
					}
				}
			})

			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
			got := issue(t, pool, child)
			if got.Tree != child || got.Generation != 2 || got.Phase != tc.resumes || got.Status != "in_progress" {
				t.Fatalf("handed-over child = %#v, want own tree, generation 2, phase %s, in_progress", got, tc.resumes)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				gates, err := records.GatesOf(context.Background(), tx, child)
				gate := record.SpecGate(gates)
				if err != nil || gate == nil || gate.ArtifactID != artifact || gate.LatestVersion != 2 || gate.ApprovedVersion == nil || *gate.ApprovedVersion != 2 {
					t.Fatalf("carried gate = %#v, %v", gate, err)
				}
				pr, err := records.PullRequestOnBranch(context.Background(), tx, child, claim.IssueBranch(child))
				if err != nil || pr == nil || pr.HeadSHA != "head-42" || pr.State != tc.prState || pr.Generation != 1 {
					t.Fatalf("carried pull request = %#v, %v; want it at head-42 with its settlement's generation 1 kept", pr, err)
				}
				handover, err := records.Handover(context.Background(), tx, child)
				if err != nil || handover != nil {
					t.Fatalf("handover fence after admission = %#v, %v, want none", handover, err)
				}
				if handedRoot, err := records.HandedOverRoot(context.Background(), tx, child); err != nil || handedRoot == nil || handedRoot.Generation != 2 || !handedRoot.GateCarried {
					t.Fatalf("handed-over root = %#v, %v; want generation 2 with its gate carried", handedRoot, err)
				}
				// The child's told row stays with it, as the gate copy does: the carry clears no
				// generation, and the phase the promotion starts again inherits what its holder took
				// rather than taking the carried gate's version as a new baseline. A phase worker the
				// promotion starts owns its own record, which its start writes by the fresh agent's
				// rule from the issue's row, its task having run no step in the new generation. The
				// accepting step is the planned key owner's on the default plan the step-run upgrade
				// backfills, whose record is the issue's own (record.PlaceAgents names no
				// agent for it), so it keeps that row and adds none. The new tree's architect takes
				// the carried gate as its own baseline, at its approved version 2.
				told, err := records.TreeTold(context.Background(), tx, child)
				want := []record.DesignTold{
					{Issue: child, Audience: record.AudienceArchitect, Versions: map[record.DesignStep]int{record.DesignStepSpec: 2}},
					{Issue: child, Audience: record.AudienceHolder, Versions: map[record.DesignStep]int{record.DesignStepSpec: 1}},
				}
				if tc.role != claim.RoleArchitect {
					want = append(want, record.DesignTold{Issue: child, Audience: record.AudienceHolder, Agent: claim.Agent(tc.role),
						Versions: map[record.DesignStep]int{record.DesignStepSpec: 1}})
				}
				if err != nil || len(told) != len(want) {
					t.Fatalf("the told rows of the handed-over child = %#v, %v; want its holder's row kept at spec 1, the %s's record started from it at spec 1, and its architect's at spec 2", told, err, tc.role)
				}
				for i := range want {
					if told[i].Issue != want[i].Issue || told[i].Audience != want[i].Audience || told[i].Agent != want[i].Agent ||
						!reflect.DeepEqual(told[i].Versions, want[i].Versions) {
						t.Fatalf("the told rows of the handed-over child = %#v; want its holder's row kept at spec 1, the %s's record started from it at spec 1, and its architect's at spec 2", told, tc.role)
					}
				}
				// So the new tree's architect is owed no summary of versions it never saw, and its
				// member's holder is owed what the carried gate approved since its version 1.
				members, err := records.TreeIssues(context.Background(), tx, child)
				if err != nil {
					t.Fatalf("read the handed-over tree: %v", err)
				}
				news := record.OwedNews(record.NewsFacts{Steps: config.DesignGateRootIssues.Steps(), Gates: gates, Members: members, Told: told})
				if len(news.Architect) != 0 {
					t.Fatalf("the handed-over tree's architect is owed %+v, want nothing: it starts from the carried gate", news.Architect)
				}
				if len(news.Members) != 1 || news.Members[0].Issue != child || !reflect.DeepEqual(news.Members[0].Items,
					[]record.NewsItem{{Step: record.DesignStepSpec, ArtifactID: artifact, From: new(1), To: 2}}) {
					t.Fatalf("the handed-over child is owed %+v, want the spec from 1 to 2", news.Members)
				}
			})
			startsAt := tc.resumes
			if tc.role == claim.RoleArchitect {
				startsAt = ""
			}
			if starts := phaseStarts(t, pool, child, tc.role, startsAt); starts != 1 {
				t.Fatalf("starts of %s at %q = %d, want one", tc.role, startsAt, starts)
			}
			if tc.role == claim.RoleArchitect {
				for _, worker := range []claim.Role{claim.RolePlanner, claim.RoleImplementer, claim.RoleTester, claim.RoleReviewer, claim.RoleMerger} {
					if starts := phaseStarts(t, pool, child, worker, tc.resumes); starts != 0 {
						t.Fatalf("the %s was started %d times for a child carried in accepting, want nobody but the architect", worker, starts)
					}
				}
			}
			if tc.reviewed != "" {
				if row := phaseRow(t, pool, child, claim.RoleReviewer); row.ReviewedHead != tc.reviewed {
					t.Errorf("the carried reviewer's row reads the reviewed commit %q, want %s: the carry keeps the phase rows", row.ReviewedHead, tc.reviewed)
				}
			}
		})
	}
}

func TestAHandedOverLegacyReviewHistoryKeepsItsProvenTask(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name       string
		aReviewed  bool
		bReviewed  bool
		wantCredit bool
	}{
		{name: "one proven task among several", aReviewed: true, wantCredit: true},
		{name: "two proven scopes are ambiguous", aReviewed: true, bReviewed: true},
		{name: "no proven historical scope"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			ctx := t.Context()
			pool := migratedPool(t)
			records := record.NewStore()
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(records, workflow.Config{Project: testProject, Repositories: testRepositories,
				Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			const root, child = "LEGION-208", "LEGION-209"
			const head = "1111111111111111111111111111111111111111"
			const otherHead = "2222222222222222222222222222222222222222"
			const role claim.Role = "critic"
			ownerA, ownerB := agentToken(t, child, "p"), agentToken(t, child, "q")
			// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
			until, parent := fixedNow.Add(-time.Hour), root
			inTx(t, pool, func(tx pgx.Tx) {
				version := record.PlanVersion{Issue: child, Generation: 1, Version: 1, ArtifactID: "carried-plan",
					Source: record.PlanSourceOwner, GivenBy: architectToken(t, root), GivenAt: fixedNow.Add(-time.Hour)}
				tasks := []record.PlanTask{
					{Issue: child, Generation: 1, Task: "a", PlanVersion: 1, BlockText: "Work a.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
					{Issue: child, Generation: 1, Task: "b", PlanVersion: 1, BlockText: "Work b.", State: record.TaskRunning,
						Place: record.TaskPlace{Kind: record.PlaceStep, Position: 2}},
					{Issue: child, Generation: 1, Task: "m", PlanVersion: 1, BlockText: "Join a and b.", Needs: []string{"a", "b"},
						Merges: true, State: record.TaskWaiting},
				}
				steps := []record.PlanStep{
					{Issue: child, Generation: 1, Task: "a", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-a"},
					{Issue: child, Generation: 1, Task: "a", Position: 2, Role: string(role), Type: "review", Agent: "p"},
					{Issue: child, Generation: 1, Task: "b", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-b"},
					{Issue: child, Generation: 1, Task: "b", Position: 2, Role: string(role), Type: "review", Agent: "q"},
					{Issue: child, Generation: 1, Task: "m", Position: 1, Role: "implementer", Type: "implementation", Agent: "impl-m"},
				}
				for _, err := range []error{
					seedPut(ctx, tx, records, record.Issue{Key: root, Tree: root, Project: testProject, Title: root,
						Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
						Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
					recordtest.WriteIssue(ctx, tx, records, record.Issue{Key: child, Tree: root, Project: testProject, Title: child, Parent: &parent,
						Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1}),

					records.PutPlan(ctx, tx, version, tasks, steps),
					records.PutPlanRoles(ctx, tx, child, 1, 1, []record.PlanRole{{Issue: child, Generation: 1, Role: string(role),
						PlanVersion: 1, Type: "review", Prompt: "Review the task."}}),
					records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "carried-spec", LatestVersion: 2, ApprovedVersion: new(2)}),
					records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
				} {
					if err != nil {
						t.Fatal(err)
					}
				}
				for i, seed := range []struct {
					task     string
					owner    claim.Token
					reviewed bool
				}{{"a", ownerA, tc.aReviewed}, {"b", ownerB, tc.bReviewed}} {
					task := storedTaskID(t, tx, records, child, 1, seed.task)
					place := record.TaskPlace{Kind: record.PlaceStep, Position: 2}
					if _, err := records.AssignTaskBranch(ctx, tx, task); err != nil {
						t.Fatal(err)
					}
					kept := record.StepRecord{Task: seed.task, Step: place.Position, Kind: place.Kind, Role: string(role),
						Type: "review", Agent: string(seed.owner), Generation: 1}
					at := fixedNow.Add(-time.Hour)
					historical, err := records.StartRun(ctx, tx, task, place,
						record.RunStart{Claim: seed.owner, StartedAt: at, Entry: record.RunEntry{Entry: int64(i + 1), Task: "Review " + seed.task + "."},
							Record: func(ref record.StepRef) record.StepRecord {
								kept.ID, kept.StartedAt = workflow.StepID(child, 1, ref.Place(), ref.Starts()), &at
								return kept
							}})
					if err != nil {
						t.Fatal(err)
					}
					readHead := otherHead
					if seed.reviewed {
						readHead = head
					}
					if _, _, err := records.EndRun(ctx, tx, historical.Ref, readHead); err != nil {
						t.Fatal(err)
					}
					ended := historical.Kept
					ended.EndedAt, ended.EndCommit = new(at.Add(time.Second)), new(readHead)
					ended.Session, ended.Result = new("session-"+seed.task), new(string(workflow.ResultPassed))
					body, err := json.Marshal(ended)
					if err != nil {
						t.Fatal(err)
					}
					if _, err := tx.Exec(ctx, `update step_starts set record = $7
						where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5 and starts = $6`,
						historical.Ref.Issue(), int64(historical.Ref.Generation()), seed.task, historical.Ref.Kind(),
						historical.Ref.Position(), historical.Ref.Starts(), body); err != nil {
						t.Fatal(err)
					}
					at = fixedNow
					if _, err := records.StartRun(ctx, tx, task, place,
						record.RunStart{Claim: seed.owner, StartedAt: at, Entry: record.RunEntry{Entry: int64(i + 10), Task: "Continue " + seed.task + "."},
							Record: func(ref record.StepRef) record.StepRecord {
								kept.ID, kept.StartedAt = workflow.StepID(child, 1, ref.Place(), ref.Starts()), &at
								return kept
							}}); err != nil {
						t.Fatal(err)
					}
				}
				standing, err := records.Issue(ctx, tx, child)
				if err != nil || standing == nil {
					t.Fatalf("read the child after seeding its runs: %+v, %v", standing, err)
				}
				if err := seedIssueAt(ctx, tx, records, *standing, phase.Step); err != nil {
					t.Fatal(err)
				}
				alias := record.PhaseRow{Issue: child, Role: role, Claim: ownerB, ReviewedHead: head,
					Pass: 7, HandoffCommit: "current-b", HandoffRecord: "record-b", HandoffVersion: 1, Summary: "task b only"}
				if err := records.PutPhase(ctx, tx, alias); err != nil {
					t.Fatal(err)
				}
				standing, err = records.Issue(ctx, tx, child)
				if err != nil || standing == nil {
					t.Fatalf("read the child before preserving history: %+v, %v", standing, err)
				}
				if err := engine.PrepareCarriedReviewHistory(ctx, tx, *standing); err != nil {
					t.Fatal(err)
				}
				rows, err := records.Phases(ctx, tx, child)
				if err != nil {
					t.Fatal(err)
				}
				aliasKept, credited := false, false
				for _, row := range rows {
					if row.Role != role {
						continue
					}
					if row.StepTask == "" {
						aliasKept = row.Claim == alias.Claim && row.Pass == alias.Pass &&
							row.HandoffCommit == alias.HandoffCommit && row.HandoffRecord == alias.HandoffRecord &&
							row.HandoffVersion == alias.HandoffVersion && row.Summary == alias.Summary && len(row.Reviews) == 0
					} else if len(row.Reviews) != 0 {
						credited = row.StepTask == "a" && row.StepPlace == 2 && len(row.Reviews) == 1 &&
							row.Reviews[ownerA] == (record.ReviewRead{Head: head, Entry: 1})
						if row.Claim != "" || row.Pass != 0 || row.HandoffRecord != "" || row.Summary != "" {
							t.Errorf("filing the historical review moved current alias metadata onto task a: %+v", row)
						}
					}
				}
				if !aliasKept || credited != tc.wantCredit {
					t.Fatalf("history fold kept alias %t, credited %t, want true/%t: %+v", aliasKept, credited, tc.wantCredit, rows)
				}
			})
			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2,
				Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
			if got := issue(t, pool, child); got.Generation != 2 || got.Tree != child {
				t.Fatalf("the legacy alias prevented carry: %+v", got)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				rows, err := records.Phases(ctx, tx, child)
				if err != nil {
					t.Fatal(err)
				}
				credited := false
				for _, row := range rows {
					if row.Role != role {
						continue
					}
					if row.StepTask == "a" {
						credited = row.Reviews[ownerA] == (record.ReviewRead{Head: head, Entry: 1})
					} else if len(row.Reviews) != 0 {
						t.Errorf("another task inherited task a's historical review: %+v", row)
					}
				}
				if credited != tc.wantCredit {
					t.Fatalf("the carried task retained historical credit %t, want %t: %+v", credited, tc.wantCredit, rows)
				}
			})
		})
	}
}

// A child carries its old root's gate when the root has one. A root reopened in its linger has its
// gate cleared with the generation, so a second close hands its children over with none. Such a
// child still carries its phase and pull request, but is not marked carried: its architect's
// catch-up does not forbid register_gate, so it registers its own spec as a fresh root's does, the
// gate its READY needs.
func TestAHandedOverChildWithNoGateToCarryIsNotMarkedCarried(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-208", "LEGION-209"
	// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
	until := fixedNow.Add(-time.Hour)
	parent := root
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		for _, put := range []error{
			seedPut(context.Background(), tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 2, Status: "done", LingerUntil: &until}),
			seedPut(context.Background(), tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Merging, Generation: 1, Status: "retro", Rank: "B", LastDispatchSeq: 1}),
			records.PutPullRequest(context.Background(), tx, record.PullRequest{Issue: child, Repo: "acme/widgets", Number: 42, Branch: "legion/LEGION-209", HeadSHA: "head-42", Generation: 1, State: record.PullRequestOpen}),
			records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 2}),
		} {
			if put != nil {
				t.Fatalf("seed: %v", put)
			}
		}
	})

	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
	got := issue(t, pool, child)
	if got.Tree != child || got.Generation != 2 || got.Phase != phase.Merging {
		t.Fatalf("handed-over child = %#v, want its own tree at generation 2, still merging", got)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if gates, err := records.GatesOf(context.Background(), tx, child); err != nil || len(gates) != 0 {
			t.Fatalf("gates = %#v, %v; want none, since the old root had none", gates, err)
		}
		if pr, err := records.PullRequestOnBranch(context.Background(), tx, child, claim.IssueBranch(child)); err != nil || pr == nil || pr.HeadSHA != "head-42" || pr.Generation != 1 {
			t.Fatalf("pull request = %#v, %v; want it carried with its settlement's generation 1 kept", pr, err)
		}
		if handedRoot, err := records.HandedOverRoot(context.Background(), tx, child); err != nil || handedRoot == nil || handedRoot.Generation != 2 || handedRoot.GateCarried {
			t.Fatalf("handed-over root = %#v, %v; want generation 2 with no gate carried", handedRoot, err)
		}
	})
	if starts := phaseStarts(t, pool, child, claim.RoleMerger, phase.Merging); starts != 1 {
		t.Fatalf("merger starts at merging = %d, want one: the carried phase still resumes", starts)
	}
}

// A root a hand-over created is told so in its architect's catch-up, whether or not it carried a
// gate: `handed_over`, since its workers already run their phases and the architect must not
// decompose the tree anew (section 2 of its skill). `carried` says the gate came with it, so it
// registers no spec; a root without it registers its own, and still starts nothing on that gate's
// approval.
func TestAHandedOverRootsCatchUpSaysHandedOverAndWhetherItCarriedAGate(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		gate    bool
		carried string
	}{
		{name: "with its old root's gate", gate: true, carried: "true"},
		{name: "with no gate to carry", gate: false, carried: "false"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			const root, child = "LEGION-208", "LEGION-209"
			// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
			until := fixedNow.Add(-time.Hour)
			parent := root
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				puts := []error{
					seedPut(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
					seedPut(ctx, tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Implementing, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1}),
					records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
				}
				if tc.gate {
					puts = append(puts, records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: new(1)}))
				}
				for _, put := range puts {
					if put != nil {
						t.Fatalf("seed: %v", put)
					}
				}
			})

			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
			if _, err := applyRankedFact(t, ctx, pool, "supervise", "supervise:architect-of-"+child+":1:ready",
				intake.ClaimReady{Issue: child, Role: claim.RoleArchitect, Launch: 1}, engine, admission); err != nil {
				t.Fatalf("apply the architect's ready: %v", err)
			}
			var handedOver, carried string
			if err := pool.QueryRow(ctx, `select coalesce(payload->'catch_up'->>'handed_over', 'false'), coalesce(payload->'catch_up'->>'carried', 'false')
				from outbox where kind = 'notice' and issue = $1 and payload->>'kind' = 'catch-up' order by id desc limit 1`, child).Scan(&handedOver, &carried); err != nil {
				t.Fatalf("read the architect's catch-up: %v", err)
			}
			if handedOver != "true" || carried != tc.carried {
				t.Fatalf("catch-up says handed_over %s, carried %s; want handed_over true, carried %s", handedOver, carried, tc.carried)
			}
		})
	}
}

// The outbox's own consumption of a hand-over (a write Dispatch already took, or a child Dispatch
// already shows todo with the label) is logged as admission's hand-over, marked as the outbox's,
// once the consumption commits, so the live proof can tell it from admission's orphan carry of the
// same child.
func TestTheOutboxsConsumptionOfAHandOverIsLogged(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	var logged bytes.Buffer
	admission := newAdmission(t, 1, slog.New(slog.NewJSONHandler(&logged, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	seedLingeringHandovers(t, pool, "LEGION-208", "LEGION-209")

	if _, err := applyRankedFact(t, context.Background(), pool, "outbox", "handover", intake.Handover{Issue: "LEGION-209", Tree: "LEGION-208", Generation: 1}, engine, admission); err != nil {
		t.Fatalf("consume the hand-over: %v", err)
	}
	lines := 0
	for _, line := range strings.Split(strings.TrimSpace(logged.String()), "\n") {
		var entry map[string]any
		if json.Unmarshal([]byte(line), &entry) == nil && entry["msg"] == "admission hand-over" && entry["issue"] == "LEGION-209" &&
			entry["tree"] == "LEGION-208" && entry["via"] == "outbox" {
			lines++
		}
	}
	if lines != 1 {
		t.Fatalf("admission hand-over lines via the outbox = %d, want one; admission logged:\n%s", lines, logged.String())
	}
	if got := issue(t, pool, "LEGION-209"); got.Tree != "LEGION-209" || got.Generation != 2 {
		t.Fatalf("consumed child = %#v, want its own tree at generation 2", got)
	}
}

// A carried root's workers resume from what the carry kept. A carried merger is resumed into
// merging and told no approved head (below). A carried root held from a phase starts no worker,
// and the only held notice went to the old tree's architect, so its own architect is told of the
// hold at promotion, to retry or escalate it.
func TestACarriedRootResumesFromTheApprovedHeadAndTheHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   phase.Phase
		hold *record.Hold
	}{
		{name: "merging", at: phase.Merging},
		{name: "held from testing", at: phase.Held, hold: &record.Hold{From: phase.Testing, Reason: record.HoldEscalated}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			const root, child = "LEGION-208", "LEGION-209"
			// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
			until := fixedNow.Add(-time.Hour)
			parent := root
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				for _, put := range []error{
					seedPut(context.Background(), tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
					seedPut(context.Background(), tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: tc.at, Hold: tc.hold, Generation: 1, Status: "retro", Rank: "B", LastDispatchSeq: 1}),
					records.PutPhase(context.Background(), tx, record.PhaseRow{Issue: child, Role: claim.RoleReviewer, Claim: "reviewer-claim", Decision: &record.ReviewDecision{State: "approved", Head: "approved-head"}}),
					records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
				} {
					if put != nil {
						t.Fatalf("seed: %v", put)
					}
				}
			})

			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
			var mergerTasks []string
			var held []record.Notice
			for _, effect := range effects(t, pool) {
				if effect.issue != child {
					continue
				}
				if request, ok := effect.payload.(record.SuperviseRequest); ok && request.Op == "start" && request.Role == claim.RoleMerger {
					mergerTasks = append(mergerTasks, request.Task)
				}
				if notice, ok := effect.payload.(record.Notice); ok && notice.Kind == "held" {
					held = append(held, notice)
				}
			}
			if tc.hold == nil {
				// The merger is no longer told an approved head: Legion re-implements none of a
				// repository's rules, so no role compares a head with the one a review approved
				// (dispatch://INFRA-714 R2). A carried root's merger is resumed into the phase it
				// stood in, and the merge it makes is the head it reads for itself.
				want := "Working copy: branch legion/" + child + ".\nContinue " + child + ". Issue: " + child + ". Phase: merging. Resume the existing phase work."
				if len(mergerTasks) != 1 || mergerTasks[0] != want {
					t.Fatalf("carried merger tasks = %q, want one resuming merging: %q", mergerTasks, want)
				}
				return
			}
			want := record.Notice{Kind: "held", Role: claim.RoleTester, Phase: phase.Testing, Reason: string(record.HoldEscalated)}
			if len(held) != 1 || !reflect.DeepEqual(held[0], want) {
				t.Fatalf("held notices to the carried root = %+v, want %+v once", held, want)
			}
		})
	}
}

// roleStarts is each start of role on issue that effects retains, in order.
func roleStarts(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role) []record.SuperviseRequest {
	t.Helper()
	var starts []record.SuperviseRequest
	for _, effect := range effects(t, pool) {
		if request, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == issue && request.Op == "start" && request.Role == role {
			starts = append(starts, request)
		}
	}
	return starts
}

// phaseStarts is how many starts of role on issue at phase at the outbox holds.
func phaseStarts(t *testing.T, pool *pgxpool.Pool, issue string, role claim.Role, at phase.Phase) int {
	t.Helper()
	starts := 0
	for _, start := range roleStarts(t, pool, issue, role) {
		if start.Phase == at {
			starts++
		}
	}
	return starts
}

// A root's reopen can commit after the outbox handed its child to Dispatch but before the daemon
// consumes that event. The durable hand-over fence then rejects the stale daemon todo inside intake:
// the child stays in the reopened root's tree, and the daemon reasserts its phase status instead of
// re-entering it or making it an orphan.
func TestAStaleHandoverEventAfterTheRootReopensKeepsTheChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-208", "LEGION-209"
	parent := root
	// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
	until := fixedNow.Add(-time.Hour)
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		for _, put := range []error{
			seedPut(context.Background(), tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			seedPut(context.Background(), tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1}),
			records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if put != nil {
				t.Fatalf("seed: %v", put)
			}
		}
	})
	// The root closed with no merge in its record: a person confirmed that its work never merged
	// (D17), so its todo re-admits its tree as today.
	confirmNeverMerged(t, pool, root)

	// The reopen is an intake fact serialized before the child PATCH's daemon event, and it cancels
	// the durable hand-over fence instead of deleting it. The next event sees that cancellation.
	apply(t, pool, admission, "root-reopened", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: true}, engine)
	apply(t, pool, admission, "late-handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
	got := issue(t, pool, child)
	if got.Tree != root || got.Phase != phase.Planning || got.Generation != 1 || got.Status != "in_progress" || got.LastDispatchSeq != 2 {
		t.Fatalf("child after a stale hand-over = %#v, want it unchanged in %s's live tree with its event sequence fenced", got, root)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		handover, err := record.NewStore().Handover(context.Background(), tx, child)
		if err != nil || handover != nil {
			t.Fatalf("stale hand-over fence = %#v, %v, want none", handover, err)
		}
	})
	var reasserted int
	for _, effect := range effects(t, pool) {
		if write, ok := effect.payload.(record.StatusWrite); ok && effect.issue == child && write.Status == "in_progress" && write.ObservedStatus == "todo" {
			reasserted++
		}
	}
	if reasserted != 1 {
		t.Fatalf("reasserted child writes = %d, want one", reasserted)
	}
}

// Only the hand-over's own event consumes its fence: the daemon's todo carrying the legion label.
// A delayed ordinary daemon todo of the child, without the label, neither promotes it nor touches
// the fence; the hand-over still completes on its real event.
func TestADaemonTodoWithoutTheLabelLeavesTheHandOverFence(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-208", "LEGION-209"
	seedLingeringHandovers(t, pool, root, child)

	apply(t, pool, admission, "plain-echo", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", DaemonActor: true}, engine)
	if got := issue(t, pool, child); got.Tree != root || got.Generation != 1 {
		t.Fatalf("child after an unlabelled daemon todo = %#v, want it still in %s's tree", got, root)
	}
	if fence := handoverOf(t, pool, child); fence == nil || fence.Cancelled {
		t.Fatalf("fence after an unlabelled daemon todo = %#v, want it standing", fence)
	}
	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
	if got := issue(t, pool, child); got.Tree != child || got.Phase != phase.Planning {
		t.Fatalf("child after its hand-over event = %#v, want its own planning root", got)
	}
}

// A person labelling todo one child of a tree whose linger has ended admits that child as an
// ordinary orphan; it is not the tree's root coming back, so its siblings' hand-over fences stand.
func TestAnOrphanAdmittedByAPersonLeavesItsSiblingsFences(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, first, second = "LEGION-208", "LEGION-209", "LEGION-210"
	seedLingeringHandovers(t, pool, root, first, second)

	apply(t, pool, admission, "person-labels", intake.DispatchIssue{Key: first, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: first, Parent: root, Rank: "B", HandedOver: true}, engine)
	if got := issue(t, pool, first); got.Tree != first {
		t.Fatalf("labelled child = %#v, want an orphan root of its own", got)
	}
	if fence := handoverOf(t, pool, second); fence == nil || fence.Cancelled {
		t.Fatalf("sibling's fence after an orphan admission = %#v, want it standing", fence)
	}
}

func seedLingeringHandovers(t *testing.T, pool *pgxpool.Pool, root string, children ...string) {
	t.Helper()
	// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
	until := fixedNow.Add(-time.Hour)
	parent := root
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := seedPut(context.Background(), tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}); err != nil {
			t.Fatalf("seed root: %v", err)
		}
		for _, child := range children {
			if err := seedPut(context.Background(), tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", Rank: "B", LastDispatchSeq: 1}); err != nil {
				t.Fatalf("seed child: %v", err)
			}
			if err := records.PutHandover(context.Background(), tx, record.Handover{Issue: child, Tree: root, Generation: 1}); err != nil {
				t.Fatalf("seed fence: %v", err)
			}
		}
	})
}

func handoverOf(t *testing.T, pool *pgxpool.Pool, issue string) *record.Handover {
	t.Helper()
	var got *record.Handover
	inTx(t, pool, func(tx pgx.Tx) {
		var err error
		got, err = record.NewStore().Handover(context.Background(), tx, issue)
		if err != nil {
			t.Fatalf("read fence: %v", err)
		}
	})
	return got
}

// A child left mid-run by a root that closed before hand-overs existed has no fence: its tree's
// cleanup confirmed with it still in retro, its pull request open. A person handing it to Legion
// (todo with the label) admits it as an orphan, and that orphan carries its state as a hand-over
// does: its own tree at a new generation, still in retro with the pull request, its implementer
// started there and its architect told it is carried. A child that never started a phase (still
// admitted under the old root's unopened gate) has nothing to carry: it is admitted fresh, with no
// copied gate and no carried mark, so its architect registers its own spec.
func TestAStrandedMidRunChildHandedToLegionByAPersonCarriesItsState(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	root := record.Issue{Key: "LEGION-208", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "finished root", Tree: "LEGION-208", Phase: phase.Done, Generation: 1, Status: "done", Rank: "A", LastDispatchSeq: 1}
	parent := root.Key
	child := record.Issue{Key: "LEGION-209", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "retro child", Tree: root.Key, Parent: &parent,
		Phase: phase.Retro, Generation: 1, Status: "retro", Rank: "B", LastDispatchSeq: 1}
	unstarted := record.Issue{Key: "LEGION-210", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: "unstarted child", Tree: root.Key, Parent: &parent,
		Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: "C", LastDispatchSeq: 1}
	putIssue(t, pool, root)
	putIssue(t, pool, child)
	putIssue(t, pool, unstarted)
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		if err := records.PutPullRequest(ctx, tx, record.PullRequest{Issue: child.Key, Repo: "acme/widgets", Number: 42,
			Branch: "legion/LEGION-209", HeadSHA: "head-42", State: record.PullRequestOpen}); err != nil {
			t.Fatalf("seed open pull request: %v", err)
		}
		if err := records.PutGate(ctx, tx, record.DesignGate{Issue: root.Key, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1}); err != nil {
			t.Fatalf("seed the old root's unopened gate: %v", err)
		}
		if _, err := treelifecycle.Open(ctx, tx, "legion", root.Key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open old tree lifecycle: %v", err)
		}
		lifecycle, err := treelifecycle.ReserveCleanup(ctx, tx, "legion", root.Key, treelifecycle.AuthorityWorkflow)
		if err != nil {
			t.Fatalf("reserve old tree cleanup: %v", err)
		}
		if err := treelifecycle.ConfirmCleanup(ctx, tx, "legion", root.Key, lifecycle.Epoch); err != nil {
			t.Fatalf("confirm old tree cleanup: %v", err)
		}
	})

	apply(t, pool, admission, "person-hands-over", intake.DispatchIssue{Key: child.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: child.Title, Parent: root.Key, Rank: child.Rank, HandedOver: handed}, engine)

	got := issue(t, pool, child.Key)
	if got.Tree != child.Key || got.Generation != 2 || got.Phase != phase.Retro {
		t.Fatalf("handed-over child = %#v, want its own tree at generation 2 in retro", got)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		pr, err := records.PullRequestOnBranch(ctx, tx, child.Key, claim.IssueBranch(child.Key))
		if err != nil || pr == nil || pr.State != record.PullRequestOpen || pr.HeadSHA != "head-42" {
			t.Fatalf("pull request = %#v, %v; want open at head-42", pr, err)
		}
		handedRoot, err := records.HandedOverRoot(ctx, tx, child.Key)
		if err != nil || handedRoot == nil || handedRoot.Generation != 2 {
			t.Fatalf("handed-over root = %#v, %v; want generation 2", handedRoot, err)
		}
	})
	if starts := architectStarts(t, pool, child.Key); starts != 1 {
		t.Fatalf("architect starts = %d, want one", starts)
	}
	if starts := phaseStarts(t, pool, child.Key, claim.RoleImplementer, phase.Retro); starts != 1 {
		t.Fatalf("retro implementer starts = %d, want one", starts)
	}

	apply(t, pool, admission, "person-hands-over-unstarted", intake.DispatchIssue{Key: unstarted.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: unstarted.Title, Parent: root.Key, Rank: unstarted.Rank, HandedOver: handed}, engine)
	fresh := issue(t, pool, unstarted.Key)
	if fresh.Tree != unstarted.Key || fresh.Generation != 2 || fresh.Phase != phase.Admitted {
		t.Fatalf("unstarted orphan = %#v, want its own admitted root at generation 2", fresh)
	}
	inTx(t, pool, func(tx pgx.Tx) {
		records := record.NewStore()
		handedRoot, err := records.HandedOverRoot(ctx, tx, unstarted.Key)
		if err != nil || handedRoot != nil {
			t.Fatalf("unstarted orphan's handed-over record = %#v, %v; want none: it was admitted fresh", handedRoot, err)
		}
		gates, err := records.GatesOf(ctx, tx, unstarted.Key)
		if err != nil || len(gates) != 0 {
			t.Fatalf("unstarted orphan gates = %#v, %v; want none copied from the old root", gates, err)
		}
	})
	if starts := architectStarts(t, pool, unstarted.Key); starts != 1 {
		t.Fatalf("unstarted orphan architect starts = %d, want one", starts)
	}
}

// A root a person sets todo again while its tree lingers is re-admitted, and its mid-run children
// resume in its new run where they stood (startMidPhaseMembers). The end of the closed generation's
// linger hands none of them over: the reopen wins, and the two never both act on one child. The
// close that lingers the tree over running children is a person's — a merged root's waits for the
// rest of its tree (the workflow's closeMerged).
func TestARootReopenedInItsLingerKeepsItsChildren(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	apply(t, pool, admission, "root-parked", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	// The root closed with no merge in its record: a person confirmed that its work never merged
	// (D17), so its todo re-admits its tree as today.
	confirmNeverMerged(t, pool, finishedRoot)
	apply(t, pool, admission, "root-reopened", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	if root := issue(t, pool, finishedRoot); root.Generation != 2 || root.Lingers() {
		t.Fatalf("the reopened root = %#v, want generation 2, no longer lingering", root)
	}
	expireLinger(t, pool, admission, engine)
	if got := handOvers(t, pool); len(got) != 0 {
		t.Fatalf("hand-overs after the reopened root's old linger ended = %v, want none", got)
	}
	if got := issue(t, pool, planning); got.Tree != finishedRoot || got.Phase != phase.Planning {
		t.Fatalf("the reopened root's child = %#v, want it still in %s's tree, in planning", got, finishedRoot)
	}
}

// A member a person stopped in backlog stays in its tree's record when the tree's linger ends, and
// a closed tree offers it nothing. A person's todo of it after that close asks for its work (R14 of
// dispatch://INFRA-3570/spec): it is handed over as a tree of its own, by the linger end's own
// fenced hand-over, and the hand-over admits it as a root at a new generation carrying its run,
// with its own architect started once, whether the write's event arrives or the outbox consumes
// the hand-over directly. Dispatch showed the person's todo before the hand-over's write, so its
// event is no edit of a status Dispatch already showed (the workflow's dispatchIssue). The closed
// root stays closed: it is not reopened and nothing writes it todo.
func TestAPersonsTodoOfABackloggedMemberOfAClosedTreeAdmitsItAsATreeOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		consume func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler)
	}{
		{name: "its hand-over event", consume: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
			apply(t, pool, admission, "planning-handed-over", intake.DispatchIssue{Key: planning, ResolvedRepo: "acme/widgets", Seq: 6, Type: "issue.updated", Status: "todo", Title: planning, Parent: finishedRoot, Rank: "B", HandedOver: true, DaemonActor: true}, engine)
		}},
		{name: "the outbox's direct consumption", consume: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
			if _, err := applyRankedFact(t, context.Background(), pool, "outbox", "handover", intake.Handover{Issue: planning, Tree: finishedRoot, Generation: lingerOfRoot}, engine, admission); err != nil {
				t.Fatalf("consume the hand-over of %s: %v", planning, err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool, admission, engine := seedFinishingTree(t)
			apply(t, pool, admission, "root-parked", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
			apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
			apply(t, pool, admission, "planning-backlog", intake.DispatchIssue{Key: planning, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "backlog", Title: planning, Parent: finishedRoot, Rank: "B"}, engine)
			finishBacklogStop(t, pool, admission, engine, planning)
			expireLinger(t, pool, admission, engine)
			if got, want := handOvers(t, pool), []string{heldTesting, inRetro, awaiting, inAccepting, unstarted}; !slices.Equal(got, want) {
				t.Fatalf("hand-overs once the linger ended = %v, want %v: the member in backlog stays in the tree", got, want)
			}
			// The admission pass reads the linger at its own clock; the fixture's clock stands still,
			// so the deadline the close armed is moved behind it, as time passing it would.
			inTx(t, pool, func(tx pgx.Tx) {
				if _, err := tx.Exec(context.Background(), `update issues set linger_until = $2 where key = $1`, finishedRoot, fixedNow.Add(-time.Minute)); err != nil {
					t.Fatalf("end the linger of %s: %v", finishedRoot, err)
				}
			})

			apply(t, pool, admission, "planning-todo", intake.DispatchIssue{Key: planning, ResolvedRepo: "acme/widgets", Seq: 5, Type: "issue.updated", Status: "todo", Title: planning, Parent: finishedRoot, Rank: "B", AncestorInBacklog: new(false)}, engine)
			settleOwedPasses(t, pool, admission)
			if got, want := handOvers(t, pool), []string{heldTesting, inRetro, awaiting, inAccepting, unstarted, planning}; !slices.Equal(got, want) {
				t.Fatalf("hand-overs after a person's todo of %s = %v, want %v", planning, got, want)
			}

			tc.consume(t, pool, admission, engine)
			got := issue(t, pool, planning)
			if got.Tree != planning || got.Phase != phase.Planning || got.Generation != 2 || got.Status != "in_progress" || got.BacklogAt != nil || architectStarts(t, pool, planning) != 1 {
				t.Fatalf("the member after its todo = %#v with %d architect starts, want its own planning root at generation 2, its backlog episode ended, its architect started once",
					got, architectStarts(t, pool, planning))
			}
			if fence := handoverOf(t, pool, planning); fence != nil {
				t.Fatalf("the fence of %s after its hand-over = %#v, want none", planning, fence)
			}
			if root := issue(t, pool, finishedRoot); root.Status != "done" || root.Phase != phase.Done || root.Generation != 1 {
				t.Fatalf("the closed root = %#v, want it still done at generation 1", root)
			}
			for _, effect := range effects(t, pool) {
				if write, ok := effect.payload.(record.StatusWrite); ok && effect.issue == finishedRoot && write.Status == "todo" {
					t.Fatalf("a todo of the closed root was queued: %+v", write)
				}
			}
		})
	}
}

func seedFinishingTree(t *testing.T) (*pgxpool.Pool, *Admission, intake.Handler) {
	t.Helper()
	pool := migratedPool(t)
	// Both engines define the checker, whose steps the tests of a deployment's role seed here.
	admission := quietChecker(t, 3)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester, Deployment: checkerDeployment(), Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	seedSlotted(t, pool, finishedRoot, "A")
	parent := finishedRoot
	child := func(key string, at phase.Phase, status string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: finishedRoot, Project: testProject, Title: key, Parent: &parent, Phase: at, Generation: 1, Status: status, DispatchStatus: status, Rank: "B", LastDispatchSeq: 3}
	}
	held := child(heldTesting, phase.Held, "testing")
	held.Hold = &record.Hold{From: phase.Testing}
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		root, err := records.Issue(ctx, tx, finishedRoot)
		if err != nil {
			t.Fatalf("read root: %v", err)
		}
		root.Phase = phase.Merging
		for _, put := range []error{
			seedPut(ctx, tx, records, *root),
			records.PutPhase(ctx, tx, record.PhaseRow{Issue: finishedRoot, Role: claim.RoleMerger, Claim: "root-merger", HandoffCommit: "head-1", Summary: "READY #1 at head-1"}),
			records.PutPullRequest(ctx, tx, record.PullRequest{Issue: finishedRoot, Repo: "acme/widgets", Number: 1, Branch: "legion/LEGION-1", HeadSHA: "head-1", Generation: 1, State: record.PullRequestOpen}),
			seedPut(ctx, tx, records, child(planning, phase.Planning, "in_progress")),
			seedPut(ctx, tx, records, held),
			seedPut(ctx, tx, records, child(inRetro, phase.Retro, "retro")),
			seedPut(ctx, tx, records, child(awaiting, phase.Merging, "retro")),
			seedPut(ctx, tx, records, child(inAccepting, phase.Accepting, "needs_review")),
			seedPut(ctx, tx, records, child(finished, phase.Done, "done")),
			seedPut(ctx, tx, records, child(parked, phase.Done, "backlog")),
			seedPut(ctx, tx, records, child(unstarted, phase.Admitted, "todo")),
		} {
			if put != nil {
				t.Fatalf("seed: %v", put)
			}
		}
	})
	return pool, admission, engine
}

func expireLinger(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
	t.Helper()
	if _, err := applyRankedFact(t, context.Background(), pool, "timer", "linger", intake.LingerExpired{Issue: finishedRoot, Generation: lingerOfRoot}, engine, admission); err != nil {
		t.Fatalf("expire the linger: %v", err)
	}
}

// handOvers is the issues of every hand-over write queued, in order, each checked to name the
// closed tree and the generation whose linger ended.
func handOvers(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var got []string
	for _, effect := range effects(t, pool) {
		write, ok := effect.payload.(record.StatusWrite)
		if !ok || write.Kind != record.HandOverStatusRow {
			continue
		}
		if write.Status != "todo" || write.HandOverTree != finishedRoot || write.HandOverLinger != lingerOfRoot {
			t.Fatalf("hand-over of %s = %+v, want todo fenced on %s's linger %d", effect.issue, write, finishedRoot, lingerOfRoot)
		}
		got = append(got, effect.issue)
	}
	return got
}

func messagedChildren(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var got []string
	for _, effect := range effects(t, pool) {
		if _, ok := effect.payload.(record.MessagePost); ok && effect.issue != finishedRoot {
			got = append(got, effect.issue)
		}
	}
	return got
}

func architectStarts(t *testing.T, pool *pgxpool.Pool, key string) int {
	t.Helper()
	starts := 0
	for _, effect := range effects(t, pool) {
		if request, ok := effect.payload.(record.SuperviseRequest); ok && effect.issue == key && request.Op == "start" && request.Role == claim.RoleArchitect {
			starts++
		}
	}
	return starts
}

// A hand-over carries a child's run only when the child started one. A child its tree finished,
// which a person set back to todo while the tree lingered, is handed over at phase done; carried
// there, its new root would take a slot, show in_progress, start an architect, and lose the slot to
// releaseDoneSlots with nothing running. It is admitted fresh instead, whether its hand-over event
// arrives or the outbox consumes the hand-over directly: no carried mark, no copied gate, and its
// fence gone.
func TestAHandedOverChildThatFinishedIsAdmittedFresh(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		consume func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler)
	}{
		{name: "its hand-over event", consume: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "LEGION-209", Parent: "LEGION-208", Rank: "B", HandedOver: true, DaemonActor: true}, engine)
		}},
		{name: "the outbox's direct consumption", consume: func(t *testing.T, pool *pgxpool.Pool, admission *Admission, engine intake.Handler) {
			if _, err := applyRankedFact(t, context.Background(), pool, "outbox", "handover", intake.Handover{Issue: "LEGION-209", Tree: "LEGION-208", Generation: 1}, engine, admission); err != nil {
				t.Fatalf("consume the hand-over: %v", err)
			}
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			seedFinishedChildUnderLingeringRoot(t, pool, "LEGION-208", "LEGION-209")

			tc.consume(t, pool, admission, engine)
			got := issue(t, pool, "LEGION-209")
			if got.Tree != "LEGION-209" || got.Generation != 2 || got.Phase != phase.Admitted {
				t.Fatalf("handed-over finished child = %#v, want its own admitted root at generation 2", got)
			}
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				handedRoot, err := records.HandedOverRoot(ctx, tx, "LEGION-209")
				if err != nil || handedRoot != nil {
					t.Fatalf("handed-over record = %#v, %v; want none: it was admitted fresh", handedRoot, err)
				}
				gates, err := records.GatesOf(ctx, tx, "LEGION-209")
				if err != nil || len(gates) != 0 {
					t.Fatalf("gates = %#v, %v; want none copied", gates, err)
				}
			})
			if fence := handoverOf(t, pool, "LEGION-209"); fence != nil {
				t.Fatalf("fence after the fresh admission = %#v, want none", fence)
			}
		})
	}
}

// A fence whose child leaves its old tree some other way goes with it. A person who labels the
// finished child todo before the daemon's hand-over event arrives admits it fresh as an orphan; its
// fence is deleted then, so no later daemon todo of that root (a controller's reopen of it) is
// mistaken for the stale hand-over and swallowed.
func TestAFreshOrphanAdmissionDeletesTheChildsFence(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	seedFinishedChildUnderLingeringRoot(t, pool, "LEGION-208", "LEGION-209")

	apply(t, pool, admission, "person-labels", intake.DispatchIssue{Key: "LEGION-209", ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: "LEGION-209", Parent: "LEGION-208", Rank: "B", HandedOver: true}, engine)
	if got := issue(t, pool, "LEGION-209"); got.Tree != "LEGION-209" || got.Phase != phase.Admitted {
		t.Fatalf("labelled finished child = %#v, want its own admitted root", got)
	}
	if fence := handoverOf(t, pool, "LEGION-209"); fence != nil {
		t.Fatalf("fence after the fresh orphan admission = %#v, want none", fence)
	}
}

// seedFinishedChildUnderLingeringRoot is a done root whose linger has ended, with an approved gate,
// and a child it finished that a person set back to todo during the linger, with the hand-over
// fence the linger's expiry wrote for it.
func seedFinishedChildUnderLingeringRoot(t *testing.T, pool *pgxpool.Pool, root, child string) {
	t.Helper()
	// The linger has ended: the hand-over row stands only once it has (workflow's lingerExpired).
	until := fixedNow.Add(-time.Hour)
	parent := root
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		for _, put := range []error{
			seedPut(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			seedPut(ctx, tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Done, Generation: 1, Status: "todo", DispatchStatus: "todo", Rank: "B", LastDispatchSeq: 1}),
			records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: new(1)}),
			records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if put != nil {
				t.Fatalf("seed: %v", put)
			}
		}
	})
}
