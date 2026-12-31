package admit

import (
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
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	finishedRoot = "LEGION-1"
	planning     = "LEGION-2"
	heldTesting  = "LEGION-3"
	inRetro      = "LEGION-4"
	awaiting     = "LEGION-5"
	inAccepting  = "LEGION-6"
	finished     = "LEGION-7"
	parked       = "LEGION-8"
	unstarted    = "LEGION-9"
	lingerOfRoot = uint64(1)
)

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

	apply(t, pool, admission, "planning-handed-over", intake.DispatchIssue{Key: planning, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", Title: planning, Parent: finishedRoot, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, engine)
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

func TestAHandedOverChildCarriesItsPhaseGateAndPullRequest(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		phase    phase.Phase
		resumes  phase.Phase
		prState  record.PullRequestState
		role     claim.Role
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
					if _, err := tx.Exec(context.Background(), `update retained_runs set record = $7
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

			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, engine)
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
				told, err := records.TreeTold(context.Background(), tx, child)
				want := []record.DesignTold{
					{Issue: child, Audience: record.AudienceArchitect, Versions: map[record.DesignStep]int{record.DesignStepSpec: 2}},
					{Issue: child, Audience: record.AudienceHolder, Versions: map[record.DesignStep]int{record.DesignStepSpec: 1}},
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
			if starts := phaseStarts(t, pool, child, tc.role, startsAt); tc.role == claim.RoleArchitect && starts != 1 {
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

// If this test fails because it is brittle, delete it.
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
					if _, err := tx.Exec(ctx, `update retained_runs set record = $7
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
				Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, engine)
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

func TestAHandedOverChildWithNoGateToCarryIsNotMarkedCarried(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-208", "LEGION-209"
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

	apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, engine)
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
}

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

			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, engine)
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

// If this test fails because it is brittle, delete it.
func TestACarriedRootResumesFromTheApprovedHeadAndTheHold(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		at   phase.Phase
		hold *record.Hold
	}{
		{name: "held from testing", at: phase.Held, hold: &record.Hold{From: phase.Testing, Reason: record.HoldEscalated}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
			engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
			const root, child = "LEGION-208", "LEGION-209"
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

			apply(t, pool, admission, "handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, engine)
			var held []record.Notice
			for _, effect := range effects(t, pool) {
				if effect.issue != child {
					continue
				}
				if notice, ok := effect.payload.(record.Notice); ok && notice.Kind == "held" {
					held = append(held, notice)
				}
			}
			want := record.Notice{Kind: "held", Role: claim.RoleTester, Phase: phase.Testing, Reason: string(record.HoldEscalated)}
			if len(held) != 1 || !reflect.DeepEqual(held[0], want) {
				t.Fatalf("held notices to the carried root = %+v, want %+v once", held, want)
			}
		})
	}
}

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

func TestAStaleHandoverEventAfterTheRootReopensKeepsTheChild(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-208", "LEGION-209"
	parent := root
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
	confirmNeverMerged(t, pool, root)

	apply(t, pool, admission, "root-reopened", intake.DispatchIssue{Key: root, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: root, Rank: "A", HandedOver: true, StatusChanged: true}, engine)
	apply(t, pool, admission, "late-handover", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, engine)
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
	for _, effect := range effects(t, pool) {
		if write, ok := effect.payload.(record.StatusWrite); ok && effect.issue == child {
			t.Fatalf("status write %+v queued for the child after the stale hand-over, want none: Dispatch's status stands", write)
		}
	}
}

func TestADaemonTodoWithoutTheLabelLeavesTheHandOverFence(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 1, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, child = "LEGION-208", "LEGION-209"
	seedLingeringHandovers(t, pool, root, child)

	apply(t, pool, admission, "plain-echo", intake.DispatchIssue{Key: child, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: child, Parent: root, Rank: "B", DaemonActor: true, StatusChanged: true}, engine)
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

func TestAnOrphanAdmittedByAPersonLeavesItsSiblingsFences(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := newAdmission(t, 2, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	const root, first, second = "LEGION-208", "LEGION-209", "LEGION-210"
	seedLingeringHandovers(t, pool, root, first, second)

	apply(t, pool, admission, "person-labels", intake.DispatchIssue{Key: first, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "todo", Title: first, Parent: root, Rank: "B", HandedOver: true, StatusChanged: true}, engine)
	if got := issue(t, pool, first); got.Tree != first {
		t.Fatalf("labelled child = %#v, want an orphan root of its own", got)
	}
	if fence := handoverOf(t, pool, second); fence == nil || fence.Cancelled {
		t.Fatalf("sibling's fence after an orphan admission = %#v, want it standing", fence)
	}
}

func seedLingeringHandovers(t *testing.T, pool *pgxpool.Pool, root string, children ...string) {
	t.Helper()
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
		Phase: phase.Admitted, Generation: 1, Status: "todo", DispatchStatus: "todo", TodoMoveSeq: 1, Rank: "C", LastDispatchSeq: 1}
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
		if _, err := treelifecycle.Open(testpg.Held(t, ctx), tx, "legion", root.Key, treelifecycle.AuthorityWorkflow); err != nil {
			t.Fatalf("open old tree lifecycle: %v", err)
		}
		lifecycle, err := treelifecycle.ReserveCleanup(testpg.Held(t, ctx), tx, "legion", root.Key, treelifecycle.AuthorityWorkflow)
		if err != nil {
			t.Fatalf("reserve old tree cleanup: %v", err)
		}
		if err := treelifecycle.ConfirmCleanup(testpg.Held(t, ctx), tx, "legion", root.Key, lifecycle.Epoch); err != nil {
			t.Fatalf("confirm old tree cleanup: %v", err)
		}
	})

	apply(t, pool, admission, "person-hands-over", intake.DispatchIssue{Key: child.Key, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "todo", Title: child.Title, Parent: root.Key, Rank: child.Rank, HandedOver: handed, StatusChanged: true}, engine)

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

func TestARootReopenedInItsLingerKeepsItsChildren(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	apply(t, pool, admission, "root-parked", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated", Status: "backlog", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	confirmNeverMerged(t, pool, finishedRoot)
	apply(t, pool, admission, "root-reopened", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", Title: finishedRoot, Rank: "A", HandedOver: true, StatusChanged: true}, engine)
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

func seedFinishingTree(t *testing.T) (*pgxpool.Pool, *Admission, intake.Handler) {
	t.Helper()
	pool := migratedPool(t)
	admission := newAdmission(t, 3, slog.New(slog.NewTextHandler(io.Discard, nil)))
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(), Linger: time.Hour, ProductionCheckRole: claim.RoleTester, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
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

func seedFinishedChildUnderLingeringRoot(t *testing.T, pool *pgxpool.Pool, root, child string) {
	t.Helper()
	until := fixedNow.Add(-time.Hour)
	parent := root
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		for _, put := range []error{
			seedPut(ctx, tx, records, record.Issue{Key: root, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: root, Phase: phase.Done, Generation: 1, Status: "done", LingerUntil: &until}),
			seedPut(ctx, tx, records, record.Issue{Key: child, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: root, Project: testProject, Title: child, Parent: &parent, Phase: phase.Done, Generation: 1, Status: "todo", DispatchStatus: "todo", TodoMoveSeq: 1, Rank: "B", LastDispatchSeq: 1}),
			records.PutGate(ctx, tx, record.DesignGate{Issue: root, ArtifactID: "7d1e3a5c-9b2f-4c6e-8a40-3f5d7b9e1c26", LatestVersion: 1, ApprovedVersion: new(1)}),
			records.PutHandover(ctx, tx, record.Handover{Issue: child, Tree: root, Generation: 1}),
		} {
			if put != nil {
				t.Fatalf("seed: %v", put)
			}
		}
	})
}

const (
	ltRoot           = "LEGION-520"
	ltMember         = "LEGION-521"
	ltSibling        = "LEGION-522"
	ltChild          = "LEGION-523"
	ltElsewhere      = "LEGION-530"
	ltElsewhereChild = "LEGION-531"
	ltArtifact       = "artifact-520"
)

func TestAMemberWhoseDispatchParentLeavesItsTreeRunsAsATreeOfItsOwn(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name        string
		parent      string
		known       bool
		ancestors   []string
		noAncestors bool
		drift       bool
		leaves      bool
	}{
		{name: "no parent, or a parent whose whole chain Dispatch hides, which it writes alike as a null with no ancestors", parent: "", known: true, ancestors: []string{}, leaves: true},
		{name: "no parent, while the record holds a status of the daemon's own that Dispatch does not show yet", parent: "", known: true, ancestors: []string{}, drift: true, leaves: true},
		{name: "a parent in another live tree", parent: ltElsewhereChild, known: true, ancestors: []string{ltElsewhereChild, ltElsewhere}, leaves: true},
		{name: "a null on an event that did not move the parent, as Dispatch writes a parent it does not show", parent: "", known: false, ancestors: []string{ltRoot}, leaves: false},
		{name: "a parent the daemon does not record", parent: "LEGION-999", known: true, ancestors: []string{"LEGION-999"}, leaves: false},
		{name: "a parent in the same tree", parent: ltSibling, known: true, ancestors: []string{ltSibling, ltRoot}, leaves: false},
		{name: "a hidden parent beneath the old root, which Dispatch writes as a null with the old root among the ancestors", parent: "", known: true, ancestors: []string{ltRoot}, leaves: false},
		{name: "a hidden parent beneath a member of the old tree, which Dispatch writes as a null with that member among the ancestors", parent: "", known: true, ancestors: []string{ltSibling}, leaves: false},
		{name: "no parent on an event without ancestors, as Dispatch stored before it wrote them", parent: "", known: true, noAncestors: true, leaves: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, admission, engine, worker := seedLeavingTree(t, 3)
			seedMirrorChild(t, pool, ltMember, "in_progress", ltRoot)
			seedMirrorChild(t, pool, ltSibling, "in_progress", ltRoot)
			if row.drift {
				if _, err := pool.Exec(context.Background(), `update issues set status = 'testing' where key = $1`, ltMember); err != nil {
					t.Fatal(err)
				}
			}

			applyMirrored(t, pool, admission, "moved", intake.DispatchIssue{Key: ltMember, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "in_progress", Title: ltMember, Parent: row.parent, ParentKnown: row.known, Ancestors: row.ancestors, AncestorsKnown: !row.noAncestors,
				Rank: "B", HandedOver: true}, engine)
			spPass(t, pool, admission)
			applyMirrored(t, pool, admission, "sibling-edited", intake.DispatchIssue{Key: ltSibling, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
				Status: "in_progress", Title: ltSibling, Parent: ltRoot, ParentKnown: true, Rank: "C", HandedOver: true}, engine)

			beneath, open := oldRootCloseHolds(t, pool, admission)
			if sibling := issue(t, pool, ltSibling); sibling.Tree != ltRoot || sibling.Generation != 1 {
				t.Fatalf("the sibling %s under %s = tree %s, generation %d; want it kept in %s", ltSibling, ltRoot, sibling.Tree, sibling.Generation, ltRoot)
			}
			if !slices.Contains(beneath, ltSibling) || !slices.Contains(open, ltSibling) {
				t.Fatalf("the close of %s waits on the work beneath %v and the open children %v; want the open sibling %s in both", ltRoot, beneath, open, ltSibling)
			}
			if slices.Contains(beneath, ltMember) == row.leaves {
				t.Fatalf("the close of %s under %s waits on the work beneath %v; want %s in it %v", ltRoot, row.name, beneath, ltMember, !row.leaves)
			}
			if row.leaves && slices.Contains(open, ltMember) {
				t.Fatalf("the close of %s waits on the open children %v; want no %s, which left", ltRoot, open, ltMember)
			}

			moved := issue(t, pool, ltMember)
			if root := issue(t, pool, ltRoot); root.Tree != ltRoot || root.Lingers() || root.Status != "in_progress" {
				t.Fatalf("the old root = tree %s, linger %v, status %s; want it live and running", root.Tree, root.LingerUntil, root.Status)
			}
			if !row.leaves {
				if moved.Tree != ltRoot || moved.Generation != 1 || intake.ParentKey(moved.Parent) != row.parent {
					t.Fatalf("%s under %s = tree %s, generation %d, parent %v; want it kept in %s at generation 1 with its parent recorded",
						ltMember, row.name, moved.Tree, moved.Generation, moved.Parent, ltRoot)
				}
				if stops := leftTreeStops(t, pool); len(stops) != 0 {
					t.Fatalf("the stops of %s under %s = %+v, want none", ltMember, row.name, stops)
				}
				if notices := leftTreeNotices(t, pool); len(notices) != 0 {
					t.Fatalf("the notices to %s under %s = %q, want none", ltRoot, row.name, notices)
				}
				return
			}
			if moved.Tree != ltMember || moved.Generation != 2 || moved.Phase != phase.Implementing ||
				intake.ParentKey(moved.Parent) != row.parent || moved.Status != "in_progress" || moved.DispatchStatus != "in_progress" {
				t.Fatalf("%s under %s = tree %s, generation %d, phase %s, parent %v, status %s, shown %s; want its own tree at generation 2, implementing, in_progress",
					ltMember, row.name, moved.Tree, moved.Generation, moved.Phase, moved.Parent, moved.Status, moved.DispatchStatus)
			}
			left := record.SuperviseRequest{Op: "end_session", Tree: ltRoot, Role: claim.RoleImplementer, Generation: 1, Reason: ltMember + " left tree " + ltRoot}
			if stops := leftTreeStops(t, pool); len(stops) != 1 || !reflect.DeepEqual(stops[0], left) {
				t.Fatalf("the stops of the implementer %s = %+v, want one end of its session at a turn boundary in %s, %+v", worker, stops, ltRoot, left)
			}
			starts := roleStarts(t, pool, ltMember, claim.RoleArchitect)
			if len(starts) != 1 || starts[0].Tree != ltMember || !claim.IsTreeArchitect(starts[0].Role, ltMember, starts[0].Tree) ||
				starts[0].Generation != moved.ArchitectGeneration() {
				t.Fatalf("the architect starts of %s = %+v, want one as the architect of its own tree at generation %d", ltMember, starts, moved.ArchitectGeneration())
			}
			inTx(t, pool, func(tx pgx.Tx) {
				records := record.NewStore()
				gates, err := records.GatesOf(context.Background(), tx, ltMember)
				gate := record.SpecGate(gates)
				if err != nil || gate == nil || gate.ArtifactID != ltArtifact || gate.ApprovedVersion == nil || *gate.ApprovedVersion != 1 {
					t.Fatalf("the gate of %s = %#v, %v; want the approved gate of %s carried", ltMember, gate, err, ltRoot)
				}
				handed, err := records.HandedOverRoot(context.Background(), tx, ltMember)
				if err != nil || handed == nil || handed.Generation != 2 || !handed.GateCarried {
					t.Fatalf("the handed-over root %s = %#v, %v; want generation 2 with its gate carried", ltMember, handed, err)
				}
			})
			notices := leftTreeNotices(t, pool)
			if len(notices) != 1 || !strings.Contains(notices[0], ltMember+" left the tree of "+ltRoot) || !strings.Contains(notices[0], "Its run goes with it.") {
				t.Fatalf("the notices to %s = %q, want one saying %s left it with its run", ltRoot, notices, ltMember)
			}
			if where := "no issue of this tree is above it in Dispatch, which shows no parent of it that Legion can see"; row.parent == "" &&
				(!strings.Contains(notices[0], where) || strings.Contains(notices[0], "with no parent")) {
				t.Fatalf("the notice to %s = %q, want it to say %q: Dispatch writes a hidden parent and no parent alike", ltRoot, notices[0], where)
			}
			seeds := pwPayloads[record.ReparentSeed](t, pool, ltMember)
			if row.parent == "" && len(seeds) != 0 {
				t.Fatalf("the re-parent seeds of %s with no parent = %+v, want none", ltMember, seeds)
			}
			want := record.ReparentSeed{Parent: ltElsewhereChild, Tree: ltElsewhere, Ran: "it left the tree of " + ltRoot + " with the run it carries"}
			if row.parent != "" && (len(seeds) != 1 || seeds[0] != want) {
				t.Fatalf("the re-parent seeds of %s = %+v, want %+v", ltMember, seeds, want)
			}
			if bounced := statusRowsOf(t, pool, ltMember, record.HandOverStatusRow); len(bounced) != 0 {
				t.Fatalf("the hand-over writes of %s = %+v, want none: it keeps its status in Dispatch", ltMember, bounced)
			}

			apply(t, pool, admission, "old-root-closed", intake.DispatchIssue{Key: ltRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed",
				Status: record.DoneStatus, Title: ltRoot, Rank: "A", HandedOver: true}, engine)
			if root := issue(t, pool, ltRoot); !root.Lingers() {
				t.Fatalf("the old root after its close = %#v, want it lingering", root)
			}
			if _, err := applyRankedFact(t, context.Background(), pool, "timer", "linger", intake.LingerExpired{Issue: ltRoot, Generation: 1}, engine, admission); err != nil {
				t.Fatalf("expire the linger of %s: %v", ltRoot, err)
			}
			if suspends := pwPayloads[record.IssueSuspend](t, pool, ltSibling); len(suspends) == 0 {
				t.Fatalf("the sibling %s that stayed was not suspended by the linger of %s: the check below cannot see a suspension", ltSibling, ltRoot)
			}
			if handed := statusRowsOf(t, pool, ltSibling, record.HandOverStatusRow); len(handed) != 1 {
				t.Fatalf("the hand-over writes of the sibling %s that stayed = %+v, want one at the linger's end: the check below cannot see a hand-over", ltSibling, handed)
			}
			if stops := leftTreeStops(t, pool); len(stops) != 1 {
				t.Fatalf("the stops of %s after the old root's close and linger = %+v, want the one at its move alone", ltMember, stops)
			}
			if suspends := pwPayloads[record.IssueSuspend](t, pool, ltMember); len(suspends) != 0 {
				t.Fatalf("the suspensions of %s after the old root's close and linger = %+v, want none", ltMember, suspends)
			}
			if bounced := statusRowsOf(t, pool, ltMember, record.HandOverStatusRow); len(bounced) != 0 {
				t.Fatalf("the hand-over writes of %s after the old root's close and linger = %+v, want none", ltMember, bounced)
			}
			if after := issue(t, pool, ltMember); after.Tree != ltMember || after.Generation != 2 {
				t.Fatalf("%s after the old root's close and linger = tree %s, generation %d; want its own tree at generation 2", ltMember, after.Tree, after.Generation)
			}
		})
	}
}

func TestAChildOfAMemberThatLeftItsTreeLeavesOnItsOwnNextEvent(t *testing.T) {
	t.Parallel()
	pool, admission, engine, _ := seedLeavingTree(t, 4)
	parent := ltMember
	putIssue(t, pool, record.Issue{Key: ltChild, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: ltRoot, Project: testProject,
		Title: ltChild, Parent: &parent, Phase: phase.Planning, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "C",
		LastDispatchSeq: 1, HandedOver: true})

	applyMirrored(t, pool, admission, "member-moved", intake.DispatchIssue{Key: ltMember, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: ltMember, ParentKnown: true, Ancestors: []string{}, AncestorsKnown: true, Rank: "B", HandedOver: true}, engine)
	if moved := issue(t, pool, ltMember); moved.Tree != ltMember {
		t.Fatalf("%s after its move = tree %s, want its own", ltMember, moved.Tree)
	}
	if child := issue(t, pool, ltChild); child.Tree != ltRoot || child.Generation != 1 {
		t.Fatalf("the child %s after its parent's move = tree %s, generation %d; want it left in %s until its own event", ltChild, child.Tree, child.Generation, ltRoot)
	}

	applyMirrored(t, pool, admission, "child-edited", intake.DispatchIssue{Key: ltChild, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.updated",
		Status: "in_progress", Title: ltChild, Parent: ltMember, ParentKnown: true, Ancestors: []string{ltMember}, AncestorsKnown: true, Rank: "C", HandedOver: true}, engine)
	child := issue(t, pool, ltChild)
	if child.Tree != ltChild || child.Generation != 2 || child.Phase != phase.Planning {
		t.Fatalf("the child %s after its own event = tree %s, generation %d, phase %s; want its own tree at generation 2 in planning",
			ltChild, child.Tree, child.Generation, child.Phase)
	}
}

func TestAFinishedRootHandsOverAtItsCloseAMemberWhoseDispatchParentLeftTheTree(t *testing.T) {
	t.Parallel()
	pool, admission, engine := seedFinishingTree(t)
	const elsewhere = "LEGION-40"
	putIssue(t, pool, record.Issue{Key: elsewhere, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: elsewhere, Project: testProject,
		Title: elsewhere, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "Z", LastDispatchSeq: 1})
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		member, err := records.Issue(ctx, tx, planning)
		if err != nil || member == nil {
			t.Fatalf("read %s: %v", planning, err)
		}
		parent := elsewhere
		member.Parent = &parent
		if err := seedPut(ctx, tx, records, *member); err != nil {
			t.Fatalf("seed %s under %s: %v", planning, elsewhere, err)
		}
	})

	apply(t, pool, admission, "root-closed", intake.DispatchIssue{Key: finishedRoot, ResolvedRepo: "acme/widgets", Seq: 2, Type: "issue.closed", Status: "done", Title: finishedRoot, Rank: "A", HandedOver: true}, engine)
	if got := handOvers(t, pool); !slices.Equal(got, []string{planning}) {
		t.Fatalf("hand-overs at the root's close = %v, want %s alone: its Dispatch parent is outside the tree", got, planning)
	}
	if suspends := pwPayloads[record.IssueSuspend](t, pool, inRetro); len(suspends) == 0 {
		t.Fatalf("the member %s whose parent is the root was not suspended at the root's close: the check below cannot see a suspension", inRetro)
	}
	if suspends := pwPayloads[record.IssueSuspend](t, pool, planning); len(suspends) != 0 {
		t.Fatalf("the suspensions of %s at the root's close = %+v, want none", planning, suspends)
	}

	apply(t, pool, admission, "planning-handed-over", intake.DispatchIssue{Key: planning, ResolvedRepo: "acme/widgets", Seq: 4, Type: "issue.updated", Status: "todo", Title: planning, Parent: elsewhere, ParentKnown: true, Rank: "B", HandedOver: true, DaemonActor: true, StatusChanged: true}, engine)
	if got := issue(t, pool, planning); got.Tree != planning || got.Phase != phase.Planning || got.Generation != 2 || got.Status != "in_progress" || architectStarts(t, pool, planning) != 1 {
		t.Fatalf("the handed-over member = %#v with %d architect starts, want its own planning root, generation 2, with its architect started once", got, architectStarts(t, pool, planning))
	}

	expireLinger(t, pool, admission, engine)
	if got, want := handOvers(t, pool), []string{planning, heldTesting, inRetro, awaiting, inAccepting, unstarted}; !slices.Equal(got, want) {
		t.Fatalf("hand-overs once the linger ended = %v, want %v: %s once, at the close", got, want, planning)
	}
}

func seedLeavingTree(t *testing.T, cap int) (*pgxpool.Pool, *Admission, intake.Handler, claim.Token) {
	t.Helper()
	pool := migratedPool(t)
	engine := workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
		Linger: time.Hour, Clock: func() time.Time { return fixedNow }}, nil, workflowtest.Core)
	admission := New(record.NewStore(), engine, cap, testProject, slog.New(slog.NewTextHandler(io.Discard, nil)))
	admission.now = func() time.Time { return fixedNow }
	seedSlottedInPhase(t, pool, testProject, ltRoot, "A", phase.Planning, nil)
	seedGate(t, pool, record.DesignGate{Issue: ltRoot, ArtifactID: ltArtifact, LatestVersion: 1, ApprovedVersion: new(1), EverOpened: true})
	seedSlottedInPhase(t, pool, testProject, ltElsewhere, "D", phase.Planning, nil)
	rootParent, elsewhere := ltRoot, ltElsewhere
	member := func(key, tree string, parent *string, at phase.Phase, rank string) record.Issue {
		return record.Issue{Key: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Tree: tree, Project: testProject, Title: key,
			Parent: parent, Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: rank, LastDispatchSeq: 1, HandedOver: true}
	}
	putIssue(t, pool, member(ltElsewhereChild, ltElsewhere, &elsewhere, phase.Planning, "E"))
	putIssue(t, pool, member(ltSibling, ltRoot, &rootParent, phase.Planning, "C"))
	putIssue(t, pool, member(ltMember, ltRoot, &rootParent, phase.Implementing, "B"))
	worker := putWorkerClaim(t, pool, ltRoot, ltMember, claim.RoleImplementer, 1, supervise.StateWorking)
	markGivenEntry(t, pool, worker, 1)
	spSeedPhase(t, pool, record.PhaseRow{Issue: ltMember, Role: claim.RoleImplementer, Claim: worker})
	seedEntryRun(t, pool, ltMember, claim.RoleImplementer, record.RunEntry{Entry: 1, Task: pwTask(ltMember, phase.Implementing)}, fixedNow.Add(-time.Hour))
	return pool, admission, engine, worker
}

func leftTreeStops(t *testing.T, pool *pgxpool.Pool) []record.SuperviseRequest {
	t.Helper()
	var stops []record.SuperviseRequest
	for _, request := range pwPayloads[record.SuperviseRequest](t, pool, ltMember) {
		if request.Op != "start" && request.Tree == ltRoot && request.Role == claim.RoleImplementer {
			request.Claim = ""
			stops = append(stops, request)
		}
	}
	return stops
}

func oldRootCloseHolds(t *testing.T, pool *pgxpool.Pool, admission *Admission) (beneath, open []string) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		ctx, records := context.Background(), record.NewStore()
		root, err := records.Issue(ctx, tx, ltRoot)
		if err != nil || root == nil {
			t.Fatalf("read %s: %+v, %v", ltRoot, root, err)
		}
		members, err := records.TreeIssues(ctx, tx, ltRoot)
		if err != nil {
			t.Fatalf("read the tree of %s: %v", ltRoot, err)
		}
		beneath = record.WorkBeneath(*root, members)
		children, err := admission.engine.ChildrenOpen(ctx, tx, *root)
		if err != nil {
			t.Fatalf("read the open children of %s: %v", ltRoot, err)
		}
		for _, child := range children {
			open = append(open, child.Key)
		}
	})
	return beneath, open
}

func leftTreeNotices(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var reasons []string
	for _, notice := range pwPayloads[record.Notice](t, pool, ltRoot) {
		if strings.Contains(notice.Reason, " left the tree of ") {
			reasons = append(reasons, notice.Reason)
		}
	}
	return reasons
}

func statusRowsOf(t *testing.T, pool *pgxpool.Pool, key string, kind record.StatusRowKind) []record.StatusWrite {
	t.Helper()
	var rows []record.StatusWrite
	for _, write := range pwPayloads[record.StatusWrite](t, pool, key) {
		if write.Kind == kind {
			rows = append(rows, write)
		}
	}
	return rows
}
