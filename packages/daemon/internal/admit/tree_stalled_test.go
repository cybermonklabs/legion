package admit

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/blockers"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const minimalDeployment = `project: LEGION
state_dir: /var/lib/legion
postgres_dsn: postgres://legion@127.0.0.1:5432/legion
dispatch_url: http://127.0.0.1:8080
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
projects:
  LEGION: {}
gates:
  design: root-issues
github_apps:
  implement:
    app_id: "1"
    private_key: implement-test-key
  review:
    app_id: "2"
    private_key: review-test-key
nats_urls: [nats://127.0.0.1:4222]
`

func deploymentBound(t *testing.T, lines string) time.Duration {
	t.Helper()
	return deployment(t, lines).StalledTreeNotice
}

func deployment(t *testing.T, lines string) config.Config {
	t.Helper()
	path := filepath.Join(t.TempDir(), "legion.yaml")
	if err := os.WriteFile(path, []byte(minimalDeployment+lines), 0o600); err != nil {
		t.Fatalf("write the deployment file: %v", err)
	}
	cfg, err := config.LoadForValidation(path, func(string) string { return "" })
	if err != nil {
		t.Fatalf("load the deployment file: %v", err)
	}
	return cfg
}

func quietRootRecord(key, rank string, standing phase.Phase) record.Issue {
	issue := record.Issue{Key: key, Tree: key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: testProject, Title: key, Phase: standing, Generation: 1, Status: "in_progress",
		DispatchStatus: "in_progress", Rank: rank, HandedOver: true}
	switch standing {
	case phase.Held:
		issue.Hold = &record.Hold{From: phase.Implementing, Reason: record.HoldEscalated}
	case phase.AwaitingPerson:
		issue.Awaiting = &record.Awaiting{Ask: "ask-" + key, Since: record.EventMark{Seq: 9}}
	case phase.AwaitingChildren:
		waited := fixedNow.Add(-time.Hour)
		issue.ChildrenWait = &record.ChildrenWait{Start: phase.Implementing, Task: "Continue " + key + ". Issue: " + key + ". Phase: implementing.",
			Reason: "a review asked for changes, while a Dispatch child of " + key + " was open", Since: waited}
		issue.ChildrenWaitedAt = &waited
	}
	return issue
}

func seedUnslottedRoot(t *testing.T, pool *pgxpool.Pool, key, rank string, standing phase.Phase) record.Issue {
	t.Helper()
	issue := quietRootRecord(key, rank, standing)
	putIssue(t, pool, issue)
	seedLifecycle(t, pool, key)
	return issue
}

func seedQuietRoot(t *testing.T, pool *pgxpool.Pool, key, rank string, standing phase.Phase) record.Issue {
	t.Helper()
	issue := seedUnslottedRoot(t, pool, key, rank, standing)
	if record.KeepsSlot(issue) {
		takeSlot(t, pool, key)
	}
	return issue
}

func seedQuietChild(t *testing.T, pool *pgxpool.Pool, root, key, rank string, standing phase.Phase, status string) record.Issue {
	t.Helper()
	issue := record.Issue{Key: key, Tree: root, Parent: new(root), Repo: "acme/widgets", DefaultBranch: "main",
		GitHubRepo: "acme/widgets", Project: testProject, Title: key, Phase: standing, Generation: 1,
		Status: status, DispatchStatus: status, Rank: rank}
	putIssue(t, pool, issue)
	return issue
}

func passFacts(t *testing.T, pool *pgxpool.Pool) (record.LineFacts, []record.Slot) {
	t.Helper()
	var facts record.LineFacts
	var slots []record.Slot
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx := record.NewStore(), context.Background()
		issues, err := records.LiveIssues(ctx, tx, testProject)
		if err != nil {
			t.Fatalf("list the live issues: %v", err)
		}
		if slots, err = records.Slots(ctx, tx); err != nil {
			t.Fatalf("list the slots: %v", err)
		}
		if facts, err = record.ReadLineFacts(ctx, tx, records, testProject, issues, nil); err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		if _, facts, _, _, err = blockers.JudgeLine(ctx, tx, records, testProject, issues, slots, facts, nil, fixedNow); err != nil {
			t.Fatalf("judge the waiting line: %v", err)
		}
	})
	return facts, slots
}

func passWords(t *testing.T, pool *pgxpool.Pool, facts record.LineFacts, slots []record.Slot) map[string]record.HeldReason {
	t.Helper()
	words := make(map[string]record.HeldReason)
	inTx(t, pool, func(tx pgx.Tx) {
		issues, err := record.NewStore().LiveIssues(context.Background(), tx, testProject)
		if err != nil {
			t.Fatalf("list the live issues: %v", err)
		}
		_, dropped := record.Waiting(issues, slots, facts)
		for _, row := range dropped {
			if _, seen := words[row.Issue]; !seen {
				words[row.Issue] = row.Reason
			}
		}
	})
	return words
}

func seedPullRequest(t *testing.T, pool *pgxpool.Pool, issue string, number int, state record.PullRequestState) {
	t.Helper()
	inTx(t, pool, func(tx pgx.Tx) {
		pr := record.PullRequest{Issue: issue, Repo: "acme/widgets", Number: number, Branch: "legion/" + issue,
			HeadSHA: fmt.Sprintf("head-%d", number), Generation: 1, State: state}
		if err := record.NewStore().PutPullRequest(context.Background(), tx, pr); err != nil {
			t.Fatalf("record the pull request of %s: %v", issue, err)
		}
	})
}

func claimStore(t *testing.T, pool *pgxpool.Pool) *store.Store {
	t.Helper()
	records, err := testpg.OpenStore(context.Background(), pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(func() { records.Close() })
	return records
}

func seedClaim(t *testing.T, records *store.Store, tree, issue string, role claim.Role, state supervise.ClaimState) {
	t.Helper()
	seedClaimForProject(t, records, testProject, tree, issue, role, state)
}

func seedClaimForProject(t *testing.T, records *store.Store, dispatchProject, tree, issue string, role claim.Role,
	state supervise.ClaimState,
) {
	t.Helper()
	project, err := claim.ProjectToken(dispatchProject)
	if err != nil {
		t.Fatalf("project token of %s: %v", dispatchProject, err)
	}
	token, err := claim.NewToken(project, issue, role)
	if err != nil {
		t.Fatalf("%s token of %s: %v", role, issue, err)
	}
	if err := records.PutClaim(context.Background(), supervise.Claim{Token: token, Project: project, Tree: tree,
		Issue: issue, Role: role, TreeEpoch: 1, Generation: 1, State: state}); err != nil {
		t.Fatalf("record the %s claim of %s in state %s: %v", role, issue, state, err)
	}
}

func settleMovements(t *testing.T, pool *pgxpool.Pool, keys ...string) time.Time {
	t.Helper()
	var newest time.Time
	if err := pool.QueryRow(context.Background(), "select max(moved_at) from issues").Scan(&newest); err != nil {
		t.Fatalf("read the newest movement of the fixture: %v", err)
	}
	settled := newest.Add(time.Minute).UTC()
	for _, key := range keys {
		markMoved(t, pool, key, settled)
	}
	return settled
}

type stalledNotice struct {
	issue  string
	reason string
}

func stalledNotices(t *testing.T, pool *pgxpool.Pool) []stalledNotice {
	t.Helper()
	var told []stalledNotice
	for _, row := range effects(t, pool) {
		notice, isNotice := row.payload.(record.ControllerNotice)
		if !isNotice || notice.Kind != record.TreeStalledNotice {
			continue
		}
		told = append(told, stalledNotice{issue: row.issue, reason: notice.Reason})
	}
	return told
}

func stalledRoots(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	var roots []string
	for _, told := range stalledNotices(t, pool) {
		roots = append(roots, told.issue)
	}
	return roots
}

func publishStalledNotices(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), "delete from outbox where kind = $1 and payload->>'kind' = $2",
		string(record.OutboxKindControllerNotice), string(record.TreeStalledNotice)); err != nil {
		t.Fatalf("publish the tree-stalled notices: %v", err)
	}
}

const (
	stalledRootA  = "LEGION-401"
	stalledChildA = "LEGION-402"
	stalledDoneA  = "LEGION-403"
	stalledRootB  = "LEGION-410"
	movingRoot    = "LEGION-420"
)

func TestAQuietTreeIsToldToTheControllerOncePerStall(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	bound := deploymentBound(t, "")
	if bound != 6*time.Hour {
		t.Fatalf("a deployment that sets no bound of its own gives %s, want the six hours the loader defaults to", bound)
	}
	admission := quiet(t, 4)
	admission.UseStalledTreeNotice(bound)
	registerController(t, pool)

	seedQuietRoot(t, pool, stalledRootA, "A", phase.Implementing)
	seedQuietChild(t, pool, stalledRootA, stalledChildA, "A1", phase.Merging, "in_progress")
	seedQuietChild(t, pool, stalledRootA, stalledDoneA, "A2", phase.Done, record.DoneStatus)
	seedPullRequest(t, pool, stalledRootA, 41, record.PullRequestOpen)
	seedPullRequest(t, pool, stalledChildA, 42, record.PullRequestMerged)
	seedQuietRoot(t, pool, stalledRootB, "B", phase.Retro)
	seedPullRequest(t, pool, stalledRootB, 43, record.PullRequestMerged)
	seedQuietRoot(t, pool, movingRoot, "C", phase.Implementing)

	records := claimStore(t, pool)
	seedClaim(t, records, stalledRootA, stalledRootA, claim.RoleArchitect, supervise.StateIdle)
	seedClaim(t, records, stalledRootA, stalledChildA, claim.RoleImplementer, supervise.StateIdle)
	seedClaim(t, records, stalledRootB, stalledRootB, claim.RoleImplementer, supervise.StateIdle)
	seedClaim(t, records, movingRoot, movingRoot, claim.RoleArchitect, supervise.StateIdle)

	settled := settleMovements(t, pool, stalledRootA, stalledChildA, stalledRootB, movingRoot)
	measuredAt := settled.Add(7 * time.Hour)
	admission.now = func() time.Time { return measuredAt }
	markMoved(t, pool, stalledDoneA, measuredAt)
	markMoved(t, pool, movingRoot, measuredAt.Add(-3*time.Hour))

	tick(t, pool, admission, "stall-1")

	told := stalledNotices(t, pool)
	for i, want := range []struct {
		root  string
		names []string
	}{
		{stalledRootA, []string{stalledRootA, "implementing", "acme/widgets#41", stalledChildA, "merging", "acme/widgets#42"}},
		{stalledRootB, []string{stalledRootB, "retro", "acme/widgets#43"}},
	} {
		if len(told) != 2 || told[i].issue != want.root || strings.Contains(told[i].reason, stalledDoneA) ||
			slices.ContainsFunc(want.names, func(name string) bool { return !strings.Contains(told[i].reason, name) }) {
			t.Fatalf("the controller was told %#v, want notice %d of %s naming %q and not %s", told, i+1, want.root, want.names, stalledDoneA)
		}
	}
	if told := issue(t, pool, stalledRootA).TreeStalledToldAt; told == nil || !told.Equal(settled) {
		t.Fatalf("%s carries the stall mark %v, want the tree's own movement %s: the mark is what holds the daemon to one notice per stall",
			stalledRootA, told, settled.Format(time.RFC3339Nano))
	}

	publishStalledNotices(t, pool)
	later := measuredAt.Add(time.Hour)
	admission.now = func() time.Time { return later }
	tick(t, pool, admission, "stall-2")
	if got := stalledRoots(t, pool); got != nil {
		t.Fatalf("a second pass of the same stall told the controller of %v, want nothing: the stall was already told", got)
	}

	restarted := quiet(t, 4)
	restarted.UseStalledTreeNotice(bound)
	restarted.now = func() time.Time { return later }
	tick(t, pool, restarted, "stall-3")
	if got := stalledRoots(t, pool); got != nil {
		t.Fatalf("a pass after a restart told the controller of %v, want nothing: the mark must survive the daemon", got)
	}

	moved := later.Add(7 * time.Hour)
	markMoved(t, pool, stalledRootA, moved)
	stalledAgainAt := moved.Add(7 * time.Hour)
	markMoved(t, pool, movingRoot, stalledAgainAt.Add(-time.Hour))
	admission.now = func() time.Time { return stalledAgainAt }
	tick(t, pool, admission, "stall-4")
	if got, want := stalledRoots(t, pool), []string{stalledRootA}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the tree that moved and stopped again was told as %v, want %v alone", got, want)
	}

	publishStalledNotices(t, pool)
	fourHoursQuiet := stalledAgainAt.Add(3 * time.Hour)
	admission.now = func() time.Time { return fourHoursQuiet }
	tick(t, pool, admission, "stall-5")
	if got := stalledRoots(t, pool); got != nil {
		t.Fatalf("the six-hour deployment told the controller of %v, want nothing: no tree has been quiet for six hours", got)
	}
	impatient := quiet(t, 4)
	impatient.UseStalledTreeNotice(deploymentBound(t, "stalled_tree_notice_hours: 2\n"))
	impatient.now = func() time.Time { return fourHoursQuiet }
	tick(t, pool, impatient, "stall-6")
	toldOf := func(root string, hours float64, lines ...string) stalledNotice {
		reason := fmt.Sprintf("%s has stopped. The tree has been quiet for %.1f hours. No agent of the tree is at work.", root, hours)
		for _, line := range lines {
			reason += "\n" + line
		}
		return stalledNotice{issue: root, reason: reason + "\nRead the tree and decide what it needs." +
			" You can ask a role what it waits on. You can park the tree."}
	}
	want := []stalledNotice{toldOf(movingRoot, 4,
		movingRoot+" is in implementing. The implementer has the turn. The record holds no pull request.")}
	if got := stalledNotices(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the two-hour deployment was told %#v, want %#v: the bound is the deployment's own number", got, want)
	}

	publishStalledNotices(t, pool)
	const promotedRoot = "LEGION-430"
	seedWaiting(t, pool, promotedRoot, "D")
	markMoved(t, pool, promotedRoot, fourHoursQuiet.Add(-9*time.Hour))
	promotedAt := fourHoursQuiet.Add(time.Minute)
	admission.now = func() time.Time { return promotedAt }
	tick(t, pool, admission, "promotion")
	if started := issue(t, pool, promotedRoot); started.Status != "in_progress" {
		t.Fatalf("%s stands at %s/%s after the pass, want the promotion that opens its tree: this case is about a root the daemon has just started",
			promotedRoot, started.Phase, started.Status)
	}
	if got := stalledRoots(t, pool); got != nil {
		t.Fatalf("the pass that promoted %s told the controller of %v, want nothing", promotedRoot, got)
	}
	later = promotedAt.Add(time.Hour)
	admission.now = func() time.Time { return later }
	tick(t, pool, admission, "after-the-promotion")
	if got := stalledRoots(t, pool); got != nil {
		t.Fatalf("the pass after the promotion told the controller of %v, want nothing: a tree the daemon started an hour ago has not stopped", got)
	}
}

func TestAWaitForChecksIsAWaitByDesign(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	bound := deploymentBound(t, "")
	admission := quiet(t, 4)
	admission.UseStalledTreeNotice(bound)
	registerController(t, pool)
	records := claimStore(t, pool)

	const merged, stoppedRoot = "LEGION-900", "LEGION-910"
	waiting := seedQuietRoot(t, pool, merged, "A", phase.Verifying)
	seedPullRequest(t, pool, merged, 90, record.PullRequestMerged)
	seedClaim(t, records, merged, merged, claim.RoleArchitect, supervise.StateIdle)

	seedQuietRoot(t, pool, stoppedRoot, "B", phase.Implementing)
	seedClaim(t, records, stoppedRoot, stoppedRoot, claim.RoleImplementer, supervise.StateIdle)

	if record.KeepsSlot(waiting) {
		t.Fatalf("%s in %s keeps one of the cap's slots: this case is a merged root that holds none", merged, waiting.Phase)
	}
	_, slots := passFacts(t, pool)
	holdsSlot := func(key string) bool {
		return slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == key })
	}
	if holdsSlot(merged) || !holdsSlot(stoppedRoot) {
		t.Fatalf("the slots are %#v, want one of %s and none of %s: the stopped root's slot is what keeps this project's line moving",
			slots, stoppedRoot, merged)
	}

	settled := settleMovements(t, pool, merged, stoppedRoot)
	admission.now = func() time.Time { return settled.Add(bound + time.Hour) }

	tick(t, pool, admission, "verifying")

	if got, want := stalledRoots(t, pool), []string{stoppedRoot}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the controller was told of %v, want %v alone: a root whose close waits in verifying waits by design, and the root in implementing has stopped",
			got, want)
	}
	if got := issue(t, pool, merged); got.Phase != phase.Verifying || !record.InWorkflow(got) {
		t.Fatalf("%s stands at %s/%s after the pass, want it still waiting in verifying: a root the pass took out of the workflow is told to nobody for another reason",
			merged, got.Phase, got.Status)
	}
}

func TestAWaitForChecksIsNeverToldWhateverTheLineDoes(t *testing.T) {
	t.Parallel()
	const root, child = loneRoot, loneChild

	t.Run("verifying", func(t *testing.T) {
		pool, admission := loneTree(t, phase.Verifying, record.PullRequestMerged, "")
		if lineMoves(t, pool, admission) {
			t.Fatalf("the project's line can move, want it stopped: this case is a root in verifying with nothing else in its project")
		}

		tick(t, pool, admission, "verifying-alone")

		if got := stalledRoots(t, pool); got != nil {
			t.Fatalf("the controller was told of %v, want nothing: a root whose close waits in verifying waits by design whether or not its project's line can move",
				got)
		}
		if got := issue(t, pool, root); got.Phase != phase.Verifying || !record.InWorkflow(got) {
			t.Fatalf("%s stands at %s/%s after the pass, want it still waiting in verifying: a root the pass took out of the workflow is told to nobody for another reason",
				root, got.Phase, got.Status)
		}
	})

	t.Run("control-implementing", func(t *testing.T) {
		pool, admission := loneTree(t, phase.Implementing, record.PullRequestOpen, "")

		tick(t, pool, admission, "implementing-alone")

		if got, want := stalledRoots(t, pool), []string{root}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the controller was told of %v, want %v: a root stopped in implementing has stopped, and this pass must see it",
				got, want)
		}
	})

	t.Run("control-stopped-child", func(t *testing.T) {
		pool, admission := loneTree(t, phase.Verifying, record.PullRequestMerged, phase.Implementing)

		tick(t, pool, admission, "stopped-child")

		if got, want := stalledRoots(t, pool), []string{root}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the controller was told of %v, want %v: %s has stopped in implementing beneath the merged root, and the root's wait silences the root alone",
				got, want, child)
		}
	})

	t.Run("unreleased-child", func(t *testing.T) {
		pool, admission := loneTree(t, phase.Verifying, record.PullRequestMerged, "")
		const unreleased = "LEGION-950"
		wait, err := json.Marshal(record.StoredWait{Entered: fixedNow.Add(-72 * time.Hour),
			OpenChildren: []record.WaitIssue{{Key: unreleased, Status: "todo", Since: fixedNow.Add(-72 * time.Hour)}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := pool.Exec(t.Context(), `update issues set close_wait = $2 where key = $1`, root, wait); err != nil {
			t.Fatalf("store %s's wait on %s: %v", root, unreleased, err)
		}

		tick(t, pool, admission, "unreleased-child")

		if got, want := stalledRoots(t, pool), []string{root}; !reflect.DeepEqual(got, want) {
			t.Fatalf("the controller was told of %v, want %v: %s's close waits on %s, which nobody has released",
				got, want, root, unreleased)
		}
	})
}

func TestAQuietTreeWhoseRootWaitsForItsChildIsNoStall(t *testing.T) {
	t.Parallel()
	bound := deploymentBound(t, "")
	pool, admission := loneTree(t, phase.Verifying, record.PullRequestMerged, phase.Verifying)
	if lineMoves(t, pool, admission) {
		t.Fatalf("the project's line can move, want it stopped: this case is a merged root over a merged child with nothing else in its project")
	}
	first := admission.now()
	for pass := range 3 {
		at := first.Add(time.Duration(pass) * bound)
		admission.now = func() time.Time { return at }

		tick(t, pool, admission, fmt.Sprintf("waits-for-its-child-%d", pass))

		if got := stalledRoots(t, pool); got != nil {
			t.Fatalf("pass %d told the controller of %v, want nothing: a root and its child that both wait in verifying wait by design",
				pass, got)
		}
	}
	for _, key := range []string{loneRoot, loneChild} {
		if got := issue(t, pool, key); got.Phase != phase.Verifying || !record.InWorkflow(got) {
			t.Fatalf("%s stands at %s/%s after the passes, want it still waiting in verifying: an issue the pass took out of the workflow is told to nobody for another reason",
				key, got.Phase, got.Status)
		}
	}
}

const loneRoot, loneChild = "LEGION-960", "LEGION-961"

func loneTree(t *testing.T, standing phase.Phase, pr record.PullRequestState, beneath phase.Phase) (*pgxpool.Pool, *Admission) {
	t.Helper()
	bound := deploymentBound(t, "")
	pool := migratedPool(t)
	admission := quiet(t, 4)
	admission.UseStalledTreeNotice(bound)
	registerController(t, pool)
	records := claimStore(t, pool)
	seeded := seedQuietRoot(t, pool, loneRoot, "A", standing)
	seeded.Status, seeded.DispatchStatus = workflow.PhaseStatus(standing), workflow.PhaseStatus(standing)
	putIssue(t, pool, seeded)
	seedPullRequest(t, pool, loneRoot, 96, pr)
	seedClaim(t, records, loneRoot, loneRoot, claim.RoleArchitect, supervise.StateIdle)
	members := []string{loneRoot}
	if beneath != "" {
		under := seedQuietChild(t, pool, loneRoot, loneChild, "A1", beneath, workflow.PhaseStatus(beneath))
		if record.KeepsSlot(under) {
			takeSlot(t, pool, loneChild)
		}
		seedClaim(t, records, loneRoot, loneChild, claim.RoleImplementer, supervise.StateIdle)
		members = append(members, loneChild)
	}
	settled := settleMovements(t, pool, members...)
	admission.now = func() time.Time { return settled.Add(bound + time.Hour) }
	return pool, admission
}

func TestQuietTreeNoticeUsesOnlyTheA1Workflow(t *testing.T) {
	t.Parallel()
	for _, mode := range []string{"a1", "a2"} {
		t.Run(mode, func(t *testing.T) {
			pool, a := loneTree(t, phase.Implementing, record.PullRequestOpen, "")
			inTx(t, pool, func(tx pgx.Tx) {
				if _, err := record.PutEngineIssue(t.Context(), tx, record.EngineIssue{
					IssueKey: loneRoot, Project: testProject, Status: "in_progress",
					Mode: mode, ModeEpoch: 1, RunEpoch: 1, Revision: 4, AppliedEventSeq: 4,
				}); err != nil {
					t.Fatal(err)
				}
			})
			tick(t, pool, a, "quiet-mode-"+mode)
			want := []string(nil)
			if mode == "a1" {
				want = []string{loneRoot}
			}
			if roots := stalledRoots(t, pool); !slices.Equal(roots, want) {
				t.Fatalf("quiet %s tree notified for %q, want %q", mode, roots, want)
			}
		})
	}
}

func lineMoves(t *testing.T, pool *pgxpool.Pool, admission *Admission) bool {
	t.Helper()
	var moves bool
	inTx(t, pool, func(tx pgx.Tx) {
		records, ctx, now := record.NewStore(), context.Background(), admission.now()
		issues, err := records.LiveIssues(ctx, tx, testProject)
		if err != nil {
			t.Fatalf("list the live issues: %v", err)
		}
		slots, err := records.Slots(ctx, tx)
		if err != nil {
			t.Fatalf("list the slots: %v", err)
		}
		facts, err := record.ReadLineFacts(ctx, tx, records, testProject, issues, admission.engine.GatedSteps())
		if err != nil {
			t.Fatalf("read the line facts: %v", err)
		}
		rows, facts, line, dropped, err := blockers.JudgeLine(ctx, tx, records, testProject, issues, record.OwnSlots(issues, slots), facts, nil, now)
		if err != nil {
			t.Fatalf("judge the waiting line: %v", err)
		}
		_, claims, err := admission.quietTrees(ctx, tx, issues, now)
		if err != nil {
			t.Fatalf("read the claims of the project: %v", err)
		}
		working, err := admission.workingTrees(ctx, tx, issues, facts, claims, now)
		if err != nil {
			t.Fatalf("read the trees at work: %v", err)
		}
		moves = admission.lineCanMove(issues, facts, lineHoldsOf(issues, facts, slots, line, dropped), working, rows, passGate{})
	})
	return moves
}

func TestAWaitByDesignIsNeverToldAsAStall(t *testing.T) {
	t.Parallel()
	bound := deploymentBound(t, "")
	if bound != 6*time.Hour {
		t.Fatalf("a deployment that sets no bound of its own gives %s, want the six hours the loader defaults to", bound)
	}

	t.Run("waits", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 0)
		admission.UseStalledTreeNotice(bound)
		registerController(t, pool)
		records := claimStore(t, pool)
		idle := func(tree, issue string) {
			t.Helper()
			seedClaim(t, records, tree, issue, claim.RoleArchitect, supervise.StateIdle)
		}

		const awaiting = "LEGION-501"
		seedQuietRoot(t, pool, awaiting, "A", phase.AwaitingPerson)
		idle(awaiting, awaiting)

		const blockedRoot, blockedChild, blocker = "LEGION-510", "LEGION-511", "LEGION-519"
		seedQuietRoot(t, pool, blockedRoot, "B", phase.Admitted)
		blockedApproved := 1
		seedGate(t, pool, record.DesignGate{Issue: blockedRoot, ArtifactID: "artifact-510", LatestVersion: 1,
			ApprovedVersion: &blockedApproved, EverOpened: true})
		seedQuietChild(t, pool, blockedRoot, blockedChild, "B1", phase.Admitted, "todo")
		seedMirror(t, pool, blockedRoot, "in_progress")
		seedMirrorChild(t, pool, blockedChild, "todo", blockedRoot, blocker)
		seedMirror(t, pool, blocker, "in_progress")
		idle(blockedRoot, blockedRoot)

		const childrenFirst, openChild = "LEGION-520", "LEGION-521"
		seedQuietRoot(t, pool, childrenFirst, "C", phase.Admitted)
		approved := 1
		seedGate(t, pool, record.DesignGate{Issue: childrenFirst, ArtifactID: "artifact-520", LatestVersion: 1,
			ApprovedVersion: &approved, EverOpened: true})
		seedMirror(t, pool, childrenFirst, "in_progress")
		seedMirrorChild(t, pool, openChild, "backlog", childrenFirst)
		idle(childrenFirst, childrenFirst)

		const owedStart = "LEGION-530"
		seedUnslottedRoot(t, pool, owedStart, "D", phase.Implementing)
		inTx(t, pool, func(tx pgx.Tx) {
			row, err := record.NewOutboxRow(owedStart, record.SuperviseRequest{Op: "start", Tree: owedStart,
				Role: claim.RoleImplementer, Generation: 1, Phase: phase.Implementing,
				Task: "Implement the change.", NeedsSlot: true}, fixedNow)
			if err != nil {
				t.Fatalf("build the start %s is owed: %v", owedStart, err)
			}
			if err := record.NewStore().Enqueue(context.Background(), tx, row); err != nil {
				t.Fatalf("enqueue the start %s is owed: %v", owedStart, err)
			}
		})
		idle(owedStart, owedStart)

		const firstSlotRoot, firstSlot = "LEGION-760", "LEGION-761"
		seedQuietRoot(t, pool, firstSlotRoot, "L", phase.Admitted)
		firstSlotApproved := 1
		seedGate(t, pool, record.DesignGate{Issue: firstSlotRoot, ArtifactID: "artifact-760", LatestVersion: 1,
			ApprovedVersion: &firstSlotApproved, EverOpened: true})
		seedQuietChild(t, pool, firstSlotRoot, firstSlot, "L1", phase.Admitted, "todo")
		seedMirror(t, pool, firstSlotRoot, "in_progress")
		seedMirrorChild(t, pool, firstSlot, "todo", firstSlotRoot)
		idle(firstSlotRoot, firstSlotRoot)

		const stopped = "LEGION-540"
		seedQuietRoot(t, pool, stopped, "E", phase.Implementing)
		idle(stopped, stopped)

		const working, workingChild = "LEGION-550", "LEGION-551"
		seedQuietRoot(t, pool, working, "F", phase.AwaitingChildren)
		seedMirror(t, pool, working, "in_progress")
		seedMirrorChild(t, pool, workingChild, "backlog", working)
		idle(working, working)

		const held = "LEGION-560"
		seedQuietRoot(t, pool, held, "G", phase.Held)
		idle(held, held)

		const awaitingMerge = "LEGION-570"
		seedQuietRoot(t, pool, awaitingMerge, "H", phase.Merging)
		idle(awaitingMerge, awaitingMerge)

		const suspended = "LEGION-580"
		seedQuietRoot(t, pool, suspended, "I", phase.Implementing)
		seedClaim(t, records, suspended, suspended, claim.RoleImplementer, supervise.StateSuspended)
		inTx(t, pool, func(tx pgx.Tx) {
			row, err := record.NewOutboxRow(suspended, record.Notice{Kind: "held", Role: claim.RoleImplementer,
				Phase: phase.Implementing, Reason: string(record.HoldEscalated)}, fixedNow)
			if err != nil {
				t.Fatalf("build the notice queued to %s's suspended role: %v", suspended, err)
			}
			if err := record.NewStore().Enqueue(context.Background(), tx, row); err != nil {
				t.Fatalf("enqueue the notice queued to %s's suspended role: %v", suspended, err)
			}
		})

		const mixedAwaiting, mixedAwaitingChild = "LEGION-590", "LEGION-591"
		seedQuietRoot(t, pool, mixedAwaiting, "J", phase.AwaitingPerson)
		seedQuietChild(t, pool, mixedAwaiting, mixedAwaitingChild, "J1", phase.Implementing, "in_progress")
		idle(mixedAwaiting, mixedAwaiting)

		const mixedBlocked, mixedBlockedChild, mixedBlocker = "LEGION-600", "LEGION-601", "LEGION-609"
		seedQuietRoot(t, pool, mixedBlocked, "K", phase.Retro)
		seedQuietChild(t, pool, mixedBlocked, mixedBlockedChild, "K1", phase.Admitted, "todo")
		seedMirror(t, pool, mixedBlocked, "in_progress")
		seedMirrorChild(t, pool, mixedBlockedChild, "todo", mixedBlocked, mixedBlocker)
		seedMirror(t, pool, mixedBlocker, "in_progress")
		idle(mixedBlocked, mixedBlocked)

		const personRoot, personChild = "LEGION-610", "LEGION-611"
		seedQuietRoot(t, pool, personRoot, "M", phase.AwaitingPerson)
		personApproved := 1
		seedGate(t, pool, record.DesignGate{Issue: personRoot, ArtifactID: "artifact-610", LatestVersion: 1,
			ApprovedVersion: &personApproved, EverOpened: true})
		seedQuietChild(t, pool, personRoot, personChild, "M1", phase.Admitted, "todo")
		seedMirror(t, pool, personRoot, "in_progress")
		seedMirrorChild(t, pool, personChild, "todo", personRoot)
		idle(personRoot, personRoot)

		const gatedRoot, gatedChild = "LEGION-620", "LEGION-621"
		seedQuietRoot(t, pool, gatedRoot, "N", phase.Admitted)
		gatedApproved := 1
		seedGate(t, pool, record.DesignGate{Issue: gatedRoot, ArtifactID: "artifact-620", LatestVersion: 2,
			ApprovedVersion: &gatedApproved, EverOpened: true})
		seedQuietChild(t, pool, gatedRoot, gatedChild, "N1", phase.Admitted, "todo")
		seedMirror(t, pool, gatedRoot, "in_progress")
		seedMirrorChild(t, pool, gatedChild, "todo", gatedRoot)
		idle(gatedRoot, gatedRoot)

		facts, slots := passFacts(t, pool)
		if _, blocked := facts.Held[blockedChild]; !blocked {
			t.Fatalf("%s is held by no Dispatch blocker: the pass's own facts hold %v", blockedChild, facts.Held)
		}
		if _, waits := facts.ChildWaits[blockedRoot]; !waits {
			t.Fatalf("%s waits for no child of its own: its tree is silent only while both of its issues wait, the pass's own facts hold %v",
				blockedRoot, facts.ChildWaits)
		}
		if _, waits := facts.ChildWaits[childrenFirst]; !waits {
			t.Fatalf("%s waits for no child of its own: the pass's own facts hold %v", childrenFirst, facts.ChildWaits)
		}
		if _, waits := facts.StartedParentWaits[working]; !waits {
			t.Fatalf("%s in awaiting_children waits for no child of its own: the pass's own facts hold %v", working, facts.StartedParentWaits)
		}
		if _, owes := facts.Owed[owedStart]; !owes {
			t.Fatalf("%s owes its worker no start marked for a slot: the pass's own facts hold %v", owedStart, facts.Owed)
		}
		for _, slot := range slots {
			if slot.Issue == owedStart {
				t.Fatalf("%s holds admission slot %d: the fourth wait is a start marked for a slot its issue does not hold", owedStart, slot.Index)
			}
		}
		if _, owes := facts.Owed[firstSlot]; owes {
			t.Fatalf("%s owes a start row, so this fixture is not an issue waiting for its first phase: %v", firstSlot, facts.Owed)
		}
		for _, slot := range slots {
			if slot.Issue == firstSlot {
				t.Fatalf("%s holds one of the cap's rows, so it is not waiting in the line: %#v", firstSlot, slots)
			}
		}
		if _, waits := facts.ChildWaits[firstSlotRoot]; !waits {
			t.Fatalf("%s waits for no child of its own: its tree is silent only while its root waits for the child and the child waits for the cap, the pass's own facts hold %v",
				firstSlotRoot, facts.ChildWaits)
		}
		if !issue(t, pool, awaiting).AwaitingPerson() {
			t.Fatalf("%s does not wait on a person: the first wait is the root that does", awaiting)
		}
		if _, blocked := facts.Held[mixedBlockedChild]; !blocked {
			t.Fatalf("%s is held by no Dispatch blocker: the mixed tree's premise is that one of its two issues waits by design, the pass's own facts hold %v",
				mixedBlockedChild, facts.Held)
		}
		if !issue(t, pool, mixedAwaiting).AwaitingPerson() {
			t.Fatalf("%s does not wait on a person: the mixed tree's premise is that its root does", mixedAwaiting)
		}
		words := passWords(t, pool, facts, slots)
		line := waitingLine(t, pool, testProject, nil)
		for _, member := range []struct {
			key  string
			word record.HeldReason
		}{{personChild, record.HeldRootAwaitingPerson}, {gatedChild, record.HeldDesignGate}} {
			if slices.Contains(line, member.key) {
				t.Fatalf("%s stands in the waiting line %v: the daemon keeps it out of the line, which is why no entry of the line names what holds it",
					member.key, line)
			}
			for _, slot := range slots {
				if slot.Issue == member.key {
					t.Fatalf("%s holds admission slot %d: a member the daemon keeps out of its line holds none", member.key, slot.Index)
				}
			}
			if got := words[member.key]; got != member.word {
				t.Fatalf("the line leaves %s behind for %q, want %q: this case is driven by that word and by no other", member.key, got, member.word)
			}
		}
		if !issue(t, pool, personRoot).AwaitingPerson() || !slices.ContainsFunc(slots, func(slot record.Slot) bool { return slot.Issue == personRoot }) {
			t.Fatalf("%s is not a slot holder waiting on a person (slots %#v): the tree is silent only while its root waits on the person as well",
				personRoot, slots)
		}
		if got := words[gatedRoot]; got != record.HeldDesignGate {
			t.Fatalf("the line leaves %s behind for %q, want %q: the tree is silent only while the closed gate holds its root as well",
				gatedRoot, got, record.HeldDesignGate)
		}

		tick(t, pool, admission, "settle-before-measuring")
		_, settledSlots := passFacts(t, pool)
		admission.cap = len(settledSlots)
		if admission.cap == 0 {
			t.Fatal("the fixture holds no slots after the initial releases")
		}
		line = waitingLine(t, pool, testProject, nil)
		for _, key := range []string{owedStart, firstSlot} {
			if !slices.Contains(line, key) || holdsSlot(t, pool, key) {
				t.Fatalf("%s is not waiting for the settled cap: line %v, slots %v", key, line, settledSlots)
			}
		}

		settled := settleMovements(t, pool, awaiting, blockedRoot, blockedChild, childrenFirst, owedStart,
			firstSlotRoot, firstSlot, stopped, working, held, awaitingMerge, suspended, mixedAwaiting,
			mixedAwaitingChild, mixedBlocked, mixedBlockedChild, personRoot, personChild, gatedRoot, gatedChild)
		admission.now = func() time.Time { return settled.Add(7 * time.Hour) }

		tick(t, pool, admission, "waits")

		want := []string{stopped, held, awaitingMerge, suspended, mixedAwaiting, mixedBlocked}
		if got := stalledRoots(t, pool); !reflect.DeepEqual(got, want) {
			t.Fatalf("the controller was told of %v, want %v: a tree is silent only where every quiet issue of it waits by design, the two mixed trees are told, %s waits for its children while %s waits in the line for its first slot, which is the cap's own hold, and %s waits in awaiting_children on a child nobody released",
				got, want, firstSlotRoot, firstSlot, working)
		}
	})

	const deadAwaiting, deadParent, deadChild = "LEGION-800", "LEGION-810", "LEGION-811"
	deadlockedProject := func(t *testing.T, architect supervise.ClaimState, opened bool) (*pgxpool.Pool, *Admission) {
		t.Helper()
		deadPool := migratedPool(t)
		registerController(t, deadPool)
		deadAdmission := quiet(t, 2)
		deadAdmission.UseStalledTreeNotice(bound)
		seedQuietRoot(t, deadPool, deadAwaiting, "A", phase.AwaitingPerson)
		seedQuietRoot(t, deadPool, deadParent, "B", phase.Admitted)
		gate := record.DesignGate{Issue: deadParent, ArtifactID: "artifact-810", LatestVersion: 1}
		if opened {
			deadApproved := 1
			gate.ApprovedVersion, gate.EverOpened = &deadApproved, true
		}
		seedGate(t, deadPool, gate)
		seedQuietChild(t, deadPool, deadParent, deadChild, "B1", phase.Admitted, "todo")
		seedMirror(t, deadPool, deadParent, "in_progress")
		seedMirrorChild(t, deadPool, deadChild, "todo", deadParent)
		deadRecords := claimStore(t, deadPool)
		seedClaim(t, deadRecords, deadAwaiting, deadAwaiting, claim.RoleArchitect, supervise.StateIdle)
		seedClaim(t, deadRecords, deadParent, deadParent, claim.RoleArchitect, architect)

		deadFacts, deadSlots := passFacts(t, deadPool)
		if !issue(t, deadPool, deadAwaiting).AwaitingPerson() {
			t.Fatalf("%s does not wait on a person: the premise is that every slot holder of this project waits by design", deadAwaiting)
		}
		for _, slot := range deadSlots {
			if slot.Issue != deadAwaiting && slot.Issue != deadParent {
				t.Fatalf("%s holds admission slot %d: the premise is that every slot of this project is held by an issue one of the five waits silences",
					slot.Issue, slot.Index)
			}
		}
		if len(deadSlots) != 2 {
			t.Fatalf("the project holds %#v, want one slot for each of its two roots: the cap is full", deadSlots)
		}
		if opened {
			if _, waits := deadFacts.ChildWaits[deadParent]; !waits {
				t.Fatalf("%s waits for no child of its own: the pass's own facts hold %v", deadParent, deadFacts.ChildWaits)
			}
			if got, want := waitingLine(t, deadPool, testProject, nil), []string{deadChild}; !reflect.DeepEqual(got, want) {
				t.Fatalf("the waiting line of the project is %v, want %v: the child waits for a slot", got, want)
			}
			return deadPool, deadAdmission
		}
		words := passWords(t, deadPool, deadFacts, deadSlots)
		for _, key := range []string{deadParent, deadChild} {
			if words[key] != record.HeldDesignGate {
				t.Fatalf("the line leaves %s behind for %q, want %q: the closed gate is what holds the parent's tree", key, words[key], record.HeldDesignGate)
			}
		}
		if got := waitingLine(t, deadPool, testProject, nil); len(got) != 0 {
			t.Fatalf("the waiting line of the project is %v, want it empty: a free slot would have an issue to take it", got)
		}
		return deadPool, deadAdmission
	}

	t.Run("deadlocked", func(t *testing.T) {
		deadPool, deadAdmission := deadlockedProject(t, supervise.StateIdle, false)
		deadSettled := settleMovements(t, deadPool, deadAwaiting, deadParent, deadChild)
		deadAdmission.now = func() time.Time { return deadSettled.Add(7 * time.Hour) }

		tick(t, deadPool, deadAdmission, "deadlocked")

		const stillness = "The tree has been quiet for 7.0 hours. No agent of the tree is at work."
		const decide = "\nRead the tree and decide what it needs. You can ask a role what it waits on." +
			" You can park the tree."
		wantDeadlocked := []stalledNotice{
			{issue: deadAwaiting, reason: deadAwaiting + " has stopped. " + stillness + "\n" + deadAwaiting +
				" is in awaiting_person. No role works this phase. The record holds no pull request." + decide},
			{issue: deadParent, reason: deadParent + " has stopped. " + stillness + "\n" + deadParent +
				" is in admitted. No role works this phase. The record holds no pull request.\n" + deadChild +
				" is in admitted. No role works this phase. The record holds no pull request." + decide},
		}
		if got := stalledNotices(t, deadPool); !reflect.DeepEqual(got, wantDeadlocked) {
			t.Fatalf("the deadlocked project was told %#v, want %#v: where no slot holder of a project can finish and no agent of it is at work, every tree of it is named save one that waits on work outside it, and no member here does",
				got, wantDeadlocked)
		}
	})

	t.Run("line-moving", func(t *testing.T) {
		livePool, liveAdmission := deadlockedProject(t, supervise.StateWorking, false)
		liveSettled := settleMovements(t, livePool, deadAwaiting, deadParent, deadChild)
		liveAdmission.now = func() time.Time { return liveSettled.Add(7 * time.Hour) }

		tick(t, livePool, liveAdmission, "line-moving")

		if got := stalledRoots(t, livePool); got != nil {
			t.Fatalf("the project with an agent at work was told of %v, want nothing: every tree of it waits by design and its line can still move", got)
		}
	})

	t.Run("released-slot-moves-the-line", func(t *testing.T) {
		freePool, freeAdmission := deadlockedProject(t, supervise.StateIdle, true)
		freeSettled := settleMovements(t, freePool, deadAwaiting, deadParent, deadChild)
		freeAdmission.now = func() time.Time { return freeSettled.Add(7 * time.Hour) }
		freeAdmission.engine = workflow.New(record.NewStore(), workflow.Config{Project: testProject, Repositories: testRepositories,
			Steps: config.DesignGate("").Steps(), Clock: freeAdmission.now}, nil, workflowtest.Core)

		seedFixtureRank(t, freePool, freeAdmission)
		tick(t, freePool, freeAdmission, "released-slot-moves-the-line")

		if got := issue(t, freePool, deadParent); got.ReleasedForWaitAt == nil || holdsSlot(t, freePool, deadParent) {
			t.Fatalf("%s = %+v holding a slot %t, want it released for the wait on its child: the premise of this case", deadParent,
				got, holdsSlot(t, freePool, deadParent))
		}
		if !holdsSlot(t, freePool, deadChild) {
			t.Fatalf("%s holds no slot after the pass, want the one its parent gave back: the premise is that the line moved on this pass", deadChild)
		}
		if got := stalledRoots(t, freePool); got != nil {
			t.Fatalf("the project was told of %v, want nothing: a slot a wait gave back and an issue of the line to take it is the line moving", got)
		}
	})

	const deadMerging = "LEGION-820"
	silentWorkerProject := func(t *testing.T, silence, background time.Duration) (*pgxpool.Pool, *Admission) {
		t.Helper()
		silentPool, silentAdmission := deadlockedProject(t, supervise.StateIdle, false)
		if silence > 0 {
			silentAdmission.UseWorkerSilence(silence, background)
		}
		merging := seedQuietRoot(t, silentPool, deadMerging, "C", phase.Merging)
		merger := putWorkerClaim(t, silentPool, deadMerging, deadMerging, claim.RoleMerger, merging.Generation,
			supervise.StateReady, "")
		if _, silentSlots := passFacts(t, silentPool); len(silentSlots) != 2 {
			t.Fatalf("the project holds %#v, want the two slots of the deadlocked project alone: the unbound root needs no slot", silentSlots)
		}
		silentSettled := settleMovements(t, silentPool, deadAwaiting, deadParent, deadChild, deadMerging)
		steppedAt(t, silentPool, merger, silentSettled.Add(-2*time.Hour))
		silentAdmission.now = func() time.Time { return silentSettled.Add(7 * time.Hour) }
		return silentPool, silentAdmission
	}

	t.Run("silent-worker-deadlocked", func(t *testing.T) {
		shipped := deployment(t, "")
		silentPool, silentAdmission := silentWorkerProject(t, shipped.WorkerSilence, shipped.WorkerBackground)

		tick(t, silentPool, silentAdmission, "silent-worker-deadlocked")

		want := []string{deadAwaiting, deadParent, deadMerging}
		if got := stalledRoots(t, silentPool); !reflect.DeepEqual(got, want) {
			t.Fatalf("the project whose only claim at work by its state is a silent merger was told of %v, want %v: a phase worker the daemon names silent is no work under way, so it keeps no line moving and every tree of a project no slot holder moves is named",
				got, want)
		}
	})

	t.Run("silent-worker-bound-zero", func(t *testing.T) {
		offPool, offAdmission := silentWorkerProject(t, 0, 0)

		tick(t, offPool, offAdmission, "silent-worker-bound-zero")

		if got := stalledRoots(t, offPool); got != nil {
			t.Fatalf("the project was told of %v with no silence bound registered, want nothing: with the setting off a claim in ready is work under way, its tree is not named and the line it keeps moving silences the waits",
				got)
		}
	})
}

func TestAWorkingTreeIsNeverReportedStalled(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	admission := quiet(t, 9)
	admission.UseStalledTreeNotice(deploymentBound(t, ""))
	registerController(t, pool)
	records := claimStore(t, pool)

	working := []supervise.ClaimState{supervise.StateQueued, supervise.StateLaunchUncertain, supervise.StateLaunching,
		supervise.StateShimConnected, supervise.StateRegistered, supervise.StateReady, supervise.StateWorking}
	keys := make([]string, 0, len(working)+2)
	for i, state := range working {
		root := fmt.Sprintf("LEGION-%d", 601+i)
		seedQuietRoot(t, pool, root, fmt.Sprintf("A%d", i), phase.Implementing)
		seedClaim(t, records, root, root, claim.RoleImplementer, state)
		keys = append(keys, root)
	}

	const stoppedClaims = "LEGION-610"
	seedQuietRoot(t, pool, stoppedClaims, "B", phase.Implementing)
	seedClaim(t, records, stoppedClaims, stoppedClaims, claim.RoleArchitect, supervise.StateSuspended)
	seedClaim(t, records, stoppedClaims, stoppedClaims, claim.RoleImplementer, supervise.StateFailed)
	seedClaim(t, records, stoppedClaims, stoppedClaims, claim.RoleTester, supervise.StateRetired)
	keys = append(keys, stoppedClaims)

	const allIdle = "LEGION-620"
	seedQuietRoot(t, pool, allIdle, "C", phase.Implementing)
	seedClaim(t, records, allIdle, allIdle, claim.RoleArchitect, supervise.StateIdle)
	seedClaim(t, records, allIdle, allIdle, claim.RoleImplementer, supervise.StateIdle)
	keys = append(keys, allIdle)

	settled := settleMovements(t, pool, keys...)
	admission.now = func() time.Time { return settled.Add(7 * time.Hour) }

	tick(t, pool, admission, "states")

	want := []string{stoppedClaims, allIdle}
	if got := stalledRoots(t, pool); !reflect.DeepEqual(got, want) {
		t.Fatalf("the controller was told of %v, want %v: a claim in any state but idle, suspended, failed or retired is work under way",
			got, want)
	}

	t.Run("silent phase worker", func(t *testing.T) {
		silentPool := migratedPool(t)
		cfg := deployment(t, "worker_silence_minutes: 480\nworker_background_hours: 12\n")
		if cfg.WorkerSilence != 8*time.Hour || cfg.StalledTreeNotice != 6*time.Hour {
			t.Fatalf("the deployment gives a silence bound of %s and a quiet bound of %s, want eight hours and six",
				cfg.WorkerSilence, cfg.StalledTreeNotice)
		}
		silentAdmission := quiet(t, 2)
		silentAdmission.UseStalledTreeNotice(cfg.StalledTreeNotice)
		silentAdmission.UseWorkerSilence(cfg.WorkerSilence, cfg.WorkerBackground)
		registerController(t, silentPool)

		const silentReady = "LEGION-630"
		silent := seedQuietRoot(t, silentPool, silentReady, "D", phase.Implementing)
		silentToken := putWorkerClaim(t, silentPool, silentReady, silentReady, claim.RoleImplementer,
			silent.Generation, supervise.StateReady, "")

		const steppedReady = "LEGION-640"
		stepped := seedQuietRoot(t, silentPool, steppedReady, "E", phase.Implementing)
		steppedToken := putWorkerClaim(t, silentPool, steppedReady, steppedReady, claim.RoleImplementer,
			stepped.Generation, supervise.StateReady, "")

		silentSettled := settleMovements(t, silentPool, silentReady, steppedReady)
		steppedAt(t, silentPool, silentToken, silentSettled.Add(-2*time.Hour))
		steppedAt(t, silentPool, steppedToken, silentSettled.Add(-30*time.Minute))
		silentAdmission.now = func() time.Time { return silentSettled.Add(7 * time.Hour) }

		tick(t, silentPool, silentAdmission, "silent-ready")

		wantSilent := []string{silentReady}
		if got := stalledRoots(t, silentPool); !reflect.DeepEqual(got, wantSilent) {
			t.Fatalf("the controller was told of %v, want %v: a phase worker in ready that the daemon names silent is no work under way, and one whose last step is inside worker_silence_minutes is",
				got, wantSilent)
		}
	})
}

func TestAStartedIssueThatGaveItsSlotBackForAWaitIsAWaitByDesign(t *testing.T) {
	t.Parallel()
	const (
		released = "LEGION-701"
		pastRev  = "LEGION-710"
		stopped  = "LEGION-720"
		blocker  = "LEGION-709"
	)
	pool := migratedPool(t)
	bound := deploymentBound(t, "")
	admission := quiet(t, 4)
	admission.UseStalledTreeNotice(bound)
	registerController(t, pool)
	records := claimStore(t, pool)

	seedMirror(t, pool, blocker, "in_progress")
	seedQuietRoot(t, pool, released, "A", phase.Implementing)
	seedMirror(t, pool, released, "in_progress", blocker)
	seedClaim(t, records, released, released, claim.RoleImplementer, supervise.StateIdle)
	seedQuietRoot(t, pool, pastRev, "B", phase.Merging)
	seedMirror(t, pool, pastRev, "in_progress", blocker)
	seedClaim(t, records, pastRev, pastRev, claim.RoleMerger, supervise.StateIdle)
	seedQuietRoot(t, pool, stopped, "C", phase.Implementing)
	seedClaim(t, records, stopped, stopped, claim.RoleImplementer, supervise.StateIdle)

	settled := settleMovements(t, pool, released, pastRev, stopped)
	admission.now = func() time.Time { return settled }
	tick(t, pool, admission, "release")

	if at := issue(t, pool, released).ReleasedForWaitAt; at == nil || !at.Equal(settled) || holdsSlot(t, pool, released) {
		t.Fatalf("%s = %+v holding a slot %t, want it released for its wait at %v and holding none", released,
			issue(t, pool, released), holdsSlot(t, pool, released), settled)
	}
	if marked := issue(t, pool, pastRev).ReleasedForWaitAt; marked != nil || holdsSlot(t, pool, pastRev) {
		t.Fatalf("%s carries a release for a wait at %v and holds a slot %t, want neither: the unbound issue needs no slot",
			pastRev, marked, holdsSlot(t, pool, pastRev))
	}
	facts, slots := passFacts(t, pool)
	kinds := map[string]record.LineKind{}
	inTx(t, pool, func(tx pgx.Tx) {
		issues, err := record.NewStore().LiveIssues(context.Background(), tx, testProject)
		if err != nil {
			t.Fatalf("list the live issues: %v", err)
		}
		line, _ := record.Waiting(issues, slots, facts)
		for _, entry := range line {
			kinds[entry.Issue.Key] = entry.Kind
		}
	})
	if kinds[released] != record.LineWaitingOnIssue {
		t.Fatalf("%s stands in the line as %v, want %v: the started issue that gave its row back waits there for one", released,
			kinds[released], record.LineWaitingOnIssue)
	}
	if kind, stands := kinds[pastRev]; stands {
		t.Fatalf("%s stands in the line as %v, want it in no line: an issue in merging needs no slot", pastRev, kind)
	}

	settled = settleMovements(t, pool, released, pastRev, stopped)
	admission.now = func() time.Time { return settled.Add(7 * time.Hour) }
	tick(t, pool, admission, "measure")

	got := stalledRoots(t, pool)
	slices.Sort(got)
	if want := []string{pastRev, stopped}; !reflect.DeepEqual(got, want) {
		t.Fatalf("the controller was told of %v, want %v: an issue that gave its slot back for a wait waits by design, and the same link on an issue in merging does not",
			got, want)
	}
}

func TestATreeThatWaitsOnABlockedByLinkIsNeverToldAsStopped(t *testing.T) {
	t.Parallel()
	const (
		waiter     = "LEGION-901"
		otherIssue = "OTHER-9"
		stoppedRet = "LEGION-910"
		sameRoot   = "LEGION-920"
	)
	bound := deploymentBound(t, "")
	project := func(t *testing.T, blocker string) (*pgxpool.Pool, *Admission, *store.Store) {
		t.Helper()
		pool := migratedPool(t)
		admission := quiet(t, 4)
		admission.UseStalledTreeNotice(bound)
		registerController(t, pool)
		records := claimStore(t, pool)
		seedQuietRoot(t, pool, waiter, "A", phase.Implementing)
		seedMirror(t, pool, waiter, "in_progress", blocker)
		seedClaim(t, records, waiter, waiter, claim.RoleImplementer, supervise.StateIdle)
		return pool, admission, records
	}
	t.Run("blocker-in-another-project", func(t *testing.T) {
		pool, admission, _ := project(t, otherIssue)
		seedMirrorIn(t, pool, "OTHER", otherIssue, "in_progress")
		for pass, roots := range waitPasses(t, pool, admission, []string{waiter}, waiter) {
			if roots != nil {
				t.Fatalf("pass %d told the controller of %v, want nothing: a started issue that gave its slot back to wait on %s waits by design, whatever project %s is in",
					pass+1, roots, otherIssue, otherIssue)
			}
		}
	})

	t.Run("stopped-tree-beside-it", func(t *testing.T) {
		pool, admission, records := project(t, otherIssue)
		seedQuietRoot(t, pool, stoppedRet, "B", phase.Retro)
		seedClaim(t, records, stoppedRet, stoppedRet, claim.RoleImplementer, supervise.StateIdle)
		for pass, roots := range waitPasses(t, pool, admission, []string{waiter}, waiter, stoppedRet) {
			if want := []string{stoppedRet}; !reflect.DeepEqual(roots, want) {
				t.Fatalf("after pass %d the controller was told of %v, want %v: the tree that has stopped is told, and the tree that waits on another issue is not",
					pass+1, roots, want)
			}
		}
	})

	t.Run("stopped-blocker-in-this-project", func(t *testing.T) {
		pool, admission, records := project(t, sameRoot)
		seedQuietRoot(t, pool, sameRoot, "B", phase.Merging)
		seedMirror(t, pool, sameRoot, "in_progress")
		seedClaim(t, records, sameRoot, sameRoot, claim.RoleMerger, supervise.StateIdle)
		for pass, roots := range waitPasses(t, pool, admission, []string{waiter}, waiter, sameRoot) {
			if want := []string{sameRoot}; !reflect.DeepEqual(roots, want) {
				t.Fatalf("after pass %d the controller was told of %v, want %v: the notice goes on the tree of the issue that stopped and not on the tree that waits on it",
					pass+1, roots, want)
			}
		}
	})

	t.Run("held-waiter", func(t *testing.T) {
		pool := migratedPool(t)
		admission := quiet(t, 4)
		admission.UseStalledTreeNotice(bound)
		registerController(t, pool)
		records := claimStore(t, pool)
		seedQuietRoot(t, pool, waiter, "A", phase.Held)
		seedMirror(t, pool, waiter, "in_progress", otherIssue)
		seedClaim(t, records, waiter, waiter, claim.RoleImplementer, supervise.StateIdle)
		seedMirrorIn(t, pool, "OTHER", otherIssue, "in_progress")
		for pass, roots := range waitPasses(t, pool, admission, []string{waiter}, waiter) {
			if roots != nil {
				t.Fatalf("pass %d told the controller of %v, want nothing: a held issue that gave its slot back to wait on %s waits on work outside its tree",
					pass+1, roots, otherIssue)
			}
		}
	})
}

func waitPasses(t *testing.T, pool *pgxpool.Pool, admission *Admission, waiters []string, keys ...string) [][]string {
	t.Helper()
	settled := settleMovements(t, pool, keys...)
	admission.now = func() time.Time { return settled }
	tick(t, pool, admission, "release")
	for _, waiter := range waiters {
		if at := issue(t, pool, waiter).ReleasedForWaitAt; at == nil || holdsSlot(t, pool, waiter) {
			t.Fatalf("%s = %+v holding a slot %t, want it released for its wait: the premise of this case", waiter,
				issue(t, pool, waiter), holdsSlot(t, pool, waiter))
		}
	}
	var told [][]string
	for pass := 1; pass <= 3; pass++ {
		at := settled.Add(time.Duration(pass) * 7 * time.Hour)
		admission.now = func() time.Time { return at }
		tick(t, pool, admission, fmt.Sprintf("measure-%d", pass))
		roots := stalledRoots(t, pool)
		slices.Sort(roots)
		told = append(told, roots)
	}
	return told
}

func TestAWaitOnAChildIsAWaitByDesignOnlyOnceTheChildIsReleased(t *testing.T) {
	t.Parallel()
	const (
		root  = "LEGION-950"
		child = "LEGION-951"
		other = "OTHER-9"
	)
	bound := deploymentBound(t, "")
	project := func(t *testing.T) (*pgxpool.Pool, *Admission, *store.Store) {
		t.Helper()
		pool := migratedPool(t)
		admission := quiet(t, 4)
		admission.UseStalledTreeNotice(bound)
		registerController(t, pool)
		records := claimStore(t, pool)
		seedQuietRoot(t, pool, root, "A", phase.Admitted)
		seedGate(t, pool, record.DesignGate{Issue: root, ArtifactID: "artifact-950", LatestVersion: 1,
			ApprovedVersion: new(1), EverOpened: true})
		seedMirror(t, pool, root, "in_progress")
		seedClaim(t, records, root, root, claim.RoleArchitect, supervise.StateIdle)
		return pool, admission, records
	}

	t.Run("unreleased-child", func(t *testing.T) {
		pool, admission, _ := project(t)
		seedMirrorChild(t, pool, child, "backlog", root)
		for pass, roots := range waitPasses(t, pool, admission, []string{root}, root) {
			if want := []string{root}; !reflect.DeepEqual(roots, want) {
				t.Fatalf("after pass %d the controller was told of %v, want %v: a wait on a child nobody released is the tree's own work, which its architect can do",
					pass+1, roots, want)
			}
		}
	})

	t.Run("released-child", func(t *testing.T) {
		pool, admission, records := project(t)
		seedQuietChild(t, pool, root, child, "A1", phase.Implementing, "in_progress")
		takeSlot(t, pool, child)
		seedMirrorChild(t, pool, child, "in_progress", root, other)
		seedMirrorIn(t, pool, "OTHER", other, "in_progress")
		seedClaim(t, records, root, child, claim.RoleImplementer, supervise.StateIdle)
		for pass, roots := range waitPasses(t, pool, admission, []string{root, child}, root, child) {
			if roots != nil {
				t.Fatalf("pass %d told the controller of %v, want nothing: %s waits on a child the daemon released, and that child waits on %s",
					pass+1, roots, root, other)
			}
		}
	})
}

func TestAParentWaitingOnlyOnAChildOfAnotherProjectIsNoStall(t *testing.T) {
	t.Parallel()
	const parent = "LEGION-950"
	other := record.OpenChild{Key: "OTHR-9", Status: "todo"}
	own := record.OpenChild{Key: "LEGION-951", Status: "backlog"}
	for _, tc := range []struct {
		name    string
		open    []record.OpenChild
		outside bool
	}{
		{name: "only an unreleased child of another project", open: []record.OpenChild{other}, outside: true},
		{name: "an unreleased child of its own project", open: []record.OpenChild{own}},
		{name: "both", open: []record.OpenChild{other, own}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			wait := record.ChildWait{Parent: parent, Open: tc.open}
			awaiting := lineHolds{startedWaits: map[string]record.ChildWait{parent: wait}}
			if got := awaiting.waitsOnWorkOutsideItsTree(record.Issue{Key: parent, Tree: parent, Phase: phase.AwaitingChildren}); got != tc.outside {
				t.Errorf("a parent in awaiting_children on %+v waits on work outside its tree = %v, want %v", tc.open, got, tc.outside)
			}
			keys := make([]string, len(tc.open))
			for i, child := range tc.open {
				keys[i] = child.Key
			}
			first := lineHolds{line: map[string]record.LineEntry{parent: {Kind: record.LineWaitingOnIssue, Waits: keys}},
				childWaits: map[string]record.ChildWait{parent: wait}}
			if got := first.waitsOnWorkOutsideItsTree(record.Issue{Key: parent, Tree: parent, Phase: phase.Admitted}); got != tc.outside {
				t.Errorf("a parent whose first phase waits on %+v waits on work outside its tree = %v, want %v", tc.open, got, tc.outside)
			}
		})
	}
}

func TestAFullCapWithAHandedOverRootPastItsReviewStillMoves(t *testing.T) {
	t.Parallel()
	const (
		awaiting = "LEGION-930"
		carried  = "LEGION-940"
	)
	pool := migratedPool(t)
	admission := quiet(t, 1)
	admission.UseStalledTreeNotice(deploymentBound(t, ""))
	registerController(t, pool)
	records := claimStore(t, pool)
	seedQuietRoot(t, pool, awaiting, "A", phase.AwaitingPerson)
	seedClaim(t, records, awaiting, awaiting, claim.RoleArchitect, supervise.StateIdle)
	carriedRoot(t, pool, carried, phase.Accepting, "B")

	if !holdsSlot(t, pool, awaiting) {
		t.Fatalf("%s holds no slot: the premise is that it fills the cap of one", awaiting)
	}
	assertWaiting(t, pool, []string{carried})

	settled := settleMovements(t, pool, awaiting)
	admission.now = func() time.Time { return settled.Add(7 * time.Hour) }
	tick(t, pool, admission, "measure")

	if !treeOpen(t, pool, carried) {
		t.Fatalf("the tree of %s is closed after the pass: the premise is that its promotion opens it under the full cap", carried)
	}
	if got := stalledRoots(t, pool); got != nil {
		t.Fatalf("the controller was told of %v, want nothing: the promotion of this pass starts %s under the full cap, so the line moves",
			got, carried)
	}
}
