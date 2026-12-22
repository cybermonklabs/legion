package workflow

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// The issues of TestBaseMergedNotice: the root whose pull request merges (Y), a child of it (Z),
// the root of another tree (X), and a root of a third tree (W).
const (
	bmY = "LEGION-300"
	bmZ = "LEGION-301"
	bmX = "LEGION-410"
	bmW = "LEGION-420"
)

// bmBranch is the branch of Y's pull request, which the pull requests of X and Z are based on.
const bmBranch = "legion/" + bmY

// The merge of a pull request tells the architect of each open pull request the record holds on
// the merged pull request's branch, whose issue it records on that repository, that its base
// merged, once for that merge, in whatever phase the merged issue stands (merged, tellBaseMerged,
// ownPullRequest). Each case records a root Y with its open pull request #12 on branch
// legion/LEGION-300 (base main); X, the root of another tree, whose open pull request #34 is based
// on legion/LEGION-300; and W, the root of a third tree, whose open pull request #56 is based on
// main. The merge of #12 is applied twice, under two delivery ids, as GitHub's redelivery of a
// webhook does:
//
//   - Y in merging with no other issue of its tree in the workflow: the merge moves Y to verifying,
//     where its close waits for the checks of its goal.
//   - Y in merging with its child Z still in the workflow, Z's architect claim working and Z's open
//     pull request #13 based on legion/LEGION-300: the merge moves Y to verifying, where its close
//     waits for Z and for the checks of its goal. No pr-merged notice follows the awaitsMerge path.
//   - the same tree with Y in reviewing: the merge leaves Y in reviewing with its pr-merged notice.
//
// After the first merge the outbox holds exactly one base-merged notice on X's issue, and in the
// two cases with Z exactly one on Z's issue, each to the architect and naming both pull requests;
// W's pull request sits on another branch and Y's is the one that merged, so neither has one.
// The redelivery writes no base-merged notice anywhere, since the merge's guard finds the pull
// request recorded merged. The notice moves nothing: X, Z and W keep the phase, the hold and the
// admission slot they were seeded with. Y's own outcome is what merged gives it in each case: it
// waits in verifying with no pr-merged notice where the merge takes the awaitsMerge path, or it
// stays in reviewing with its pr-merged notice, which names its pull request.
//
// The notice goes to the architect the walk of every notice of its issue reaches: the walk of a
// base-merged notice starts at the issue itself, not at its parent
// (record.NoticeStartsAtParent(record.BaseMergedNotice, claim.RoleArchitect) is false). The walk
// read from the record (record.ReadOwnerWalk) over the tree the issue's stored record names gives
// X's notice to X, since every walk from a tree root ends at the root, and Z's to Z: with Z's own
// architect claim working, the walk from Z (not from its parent Y, the tree root, where it would
// end at Y) stops at Z (record.OwningIssue).
func TestBaseMergedNotice(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		// at is the phase Y stands in when its pull request merges.
		at phase.Phase
		// child seeds Z, Y's child, still in the workflow with its open pull request on Y's branch.
		child bool
	}{
		{name: "case 1: Y in merging alone waits in verifying", at: phase.Merging},
		{name: "case 2: Y in merging with its child Z waits in verifying", at: phase.Merging, child: true},
		{name: "case 3: Y in reviewing with its child Z", at: phase.Reviewing, child: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedBaseMergedRecords(t, pool, tc.at, tc.child, baseMergedFixture{})
			bystanders := []string{bmX, bmW}
			if tc.child {
				bystanders = append(bystanders, bmZ)
			}
			before := map[string]bystanderState{}
			for _, key := range bystanders {
				before[key] = bystanderOf(t, pool, key)
			}

			engine := testEngine(config.DesignGateRootIssues, nil)
			merge := intake.PullRequestMerged{Repo: "sjawhar/legion", Number: 12, MergeSHA: "merge-12"}
			applyMerge := func(id string) {
				t.Helper()
				if result, err := intake.ApplyFact(context.Background(), countedFixturePool(pool), "github", id, merge, engine, admissionStub{}); err != nil || result.Refusal != nil {
					t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
				}
			}

			applyMerge("merged")
			want := map[string]string{bmX: "pull request #34 of " + bmX}
			if tc.child {
				want[bmZ] = "pull request #13 of " + bmZ
			}
			for key, names := range want {
				told := noticesOf(t, pool, key, record.BaseMergedNotice)
				if len(told) != 1 || told[0].Role != claim.RoleArchitect ||
					!strings.Contains(told[0].Reason, "pull request #12 of "+bmY) || !strings.Contains(told[0].Reason, names) {
					t.Fatalf("the base-merged notices of %s = %+v, want one to the architect naming pull request #12 of %s and %s", key, told, bmY, names)
				}
			}
			for _, key := range []string{bmW, bmY} {
				if told := noticesOf(t, pool, key, record.BaseMergedNotice); len(told) != 0 {
					t.Fatalf("the base-merged notices of %s = %+v, want none", key, told)
				}
			}
			assertNoticeCount(t, pool, record.BaseMergedNotice, len(want))

			if record.NoticeStartsAtParent(record.BaseMergedNotice, claim.RoleArchitect) {
				t.Fatal("the walk of a base-merged notice starts at the issue's parent, want at the issue")
			}
			project, err := claim.ProjectToken("LEGION")
			if err != nil {
				t.Fatal(err)
			}
			// routes is, for each issue told, the issue whose architect owns its notice.
			type route struct{ issue, owner string }
			routes := []route{{issue: bmX, owner: bmX}}
			if tc.child {
				routes = append(routes, route{issue: bmZ, owner: bmZ})
			}
			told := make([]record.Issue, len(routes))
			for i, r := range routes {
				told[i] = storedIssue(t, pool, r.issue)
			}
			owners := make([]string, len(routes))
			seedRecord(t, pool, func(tx pgx.Tx) error {
				for i := range routes {
					walk, err := record.ReadOwnerWalk(t.Context(), record.NewStore(), tx, project, told[i].Tree)
					if err != nil {
						return err
					}
					owners[i] = walk.Owner(told[i], record.NoticeStartsAtParent(record.BaseMergedNotice, claim.RoleArchitect))
				}
				return nil
			})
			for i, r := range routes {
				if owners[i] != r.owner {
					t.Fatalf("the base-merged notice of %s is owned by %s, want %s", r.issue, owners[i], r.owner)
				}
			}

			applyMerge("merged-again")
			assertNoticeCount(t, pool, record.BaseMergedNotice, len(want))

			for _, key := range bystanders {
				if after := bystanderOf(t, pool, key); !reflect.DeepEqual(after, before[key]) {
					t.Fatalf("%s after the merges = %+v, want it as seeded, %+v", key, after, before[key])
				}
			}

			merged := noticesOf(t, pool, bmY, "pr-merged")
			switch {
			case tc.at == phase.Reviewing:
				if got := issueAt(t, pool, bmY); got != phase.Reviewing {
					t.Fatalf("Y stands in %s after its merge, want reviewing", got)
				}
				if len(merged) != 1 || !strings.Contains(merged[0].Reason, "sjawhar/legion#12") {
					t.Fatalf("Y's pr-merged notices = %+v, want one naming sjawhar/legion#12", merged)
				}
			default:
				if got := issueAt(t, pool, bmY); got != phase.Verifying {
					t.Fatalf("Y stands in %s after its merge, want verifying", got)
				}
				if len(merged) != 0 {
					t.Fatalf("Y's pr-merged notices = %+v, want none: the merge takes the awaitsMerge path", merged)
				}
			}
		})
	}
}

func TestBaseMergedNoticeAcrossRetarget(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name             string
		retargetFirst    bool
		fixture          baseMergedFixture
		retargetBase     string
		dependentReopens bool
	}{
		{name: "merge first"},
		{name: "retarget first", retargetFirst: true},
		{name: "merge first with stale prerequisite base", fixture: baseMergedFixture{prerequisiteBase: new("release")}},
		{name: "retarget first with stale prerequisite base", retargetFirst: true, fixture: baseMergedFixture{prerequisiteBase: new("release")}},
		{name: "retarget first with no recorded prerequisite base", retargetFirst: true, fixture: baseMergedFixture{prerequisiteBase: new("")}},
		{name: "retarget to a different destination", retargetFirst: true, retargetBase: "release"},
		{name: "retarget first and reopen last", retargetFirst: true, fixture: baseMergedFixture{prerequisiteClosed: true}},
		{name: "dependent retargets on reopen", retargetFirst: true, dependentReopens: true},
		{name: "retarget first with stacked prerequisite", retargetFirst: true, fixture: baseMergedFixture{prerequisiteBase: new("legion/" + bmW)}},
		{name: "merge first and reopen last", fixture: baseMergedFixture{prerequisiteClosed: true}},
		{name: "merge first across repository rename", fixture: baseMergedFixture{renamed: true}},
		{name: "retarget first across repository rename", retargetFirst: true, fixture: baseMergedFixture{renamed: true}},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedBaseMergedRecords(t, pool, phase.Reviewing, false, order.fixture)
			engine := testEngine(config.DesignGateRootIssues, nil)
			if order.fixture.renamed {
				engine.cfg.RepositoryRenames = renamedLegion
			}
			base := order.retargetBase
			if base == "" {
				base = "main"
			}
			merge := intake.PullRequestMerged{Repo: bmRepo, Number: 12, Base: "main", MergeSHA: "merge-12", MergedAt: engine.now()}
			retarget := intake.PullRequestSynchronized{Repo: order.fixture.dependentRepo(), Number: 34, Branch: "legion/" + bmX,
				HeadSHA: bmX + "-head", Base: base, UpdatedAt: merge.MergedAt}
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				if result, err := intake.ApplyFact(t.Context(), countedFixturePool(pool), "github", id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
					t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
				}
			}
			applyRetarget := func() {
				t.Helper()
				if order.dependentReopens {
					apply("dependent closed", intake.PullRequestClosed{Repo: retarget.Repo, Number: retarget.Number, HeadSHA: retarget.HeadSHA})
					if pr := storedPullRequest(t, pool, retarget.Repo, retarget.Number); pr == nil || pr.State != record.PullRequestClosed {
						t.Fatalf("pull request #34 after close = %+v, want closed", pr)
					}
					apply("dependent reopened", intake.PullRequestOpened{Repo: retarget.Repo, Number: retarget.Number,
						Branch: retarget.Branch, HeadSHA: retarget.HeadSHA, Base: base, UpdatedAt: retarget.UpdatedAt, Reopened: true})
				} else {
					apply("retarget", retarget)
				}
				if pr := storedPullRequest(t, pool, retarget.Repo, retarget.Number); pr == nil || pr.State != record.PullRequestOpen || pr.Base != base {
					t.Fatalf("pull request #34 after retarget = %+v, want open on %s", pr, base)
				}
			}
			checkNotice := func() {
				t.Helper()
				told := noticesOf(t, pool, bmX, record.BaseMergedNotice)
				if len(told) != 1 || told[0].Role != claim.RoleArchitect ||
					!strings.Contains(told[0].Reason, "pull request #12 of "+bmY) ||
					!strings.Contains(told[0].Reason, "pull request #34 of "+bmX) {
					t.Fatalf("base-merged notices of %s = %+v, want exactly one to the architect naming pull requests #12 and #34", bmX, told)
				}
				assertNoticeCount(t, pool, record.BaseMergedNotice, 1)
			}

			if order.retargetFirst {
				applyRetarget()
				assertNoticeCount(t, pool, record.BaseMergedNotice, 0)
			}
			apply("merged", merge)
			if pr := storedPullRequest(t, pool, bmRepo, 12); pr == nil || pr.State != record.PullRequestMerged || pr.Base != "main" {
				t.Fatalf("pull request #12 after merge = %+v, want merged into main", pr)
			}
			checkNotice()
			if !order.retargetFirst {
				applyRetarget()
			}
			apply("retarget again", retarget)
			apply("merged again", merge)
			if order.fixture.prerequisiteClosed {
				apply("reopened late", intake.PullRequestOpened{Repo: bmRepo, Number: 12, Branch: bmBranch,
					Base: "main", HeadSHA: bmY + "-head", Reopened: true, UpdatedAt: merge.MergedAt})
				if pr := storedPullRequest(t, pool, bmRepo, 12); pr == nil || pr.State != record.PullRequestMerged {
					t.Fatalf("pull request #12 after its late reopen = %+v, want still merged", pr)
				}
			}
			checkNotice()
		})
	}
}

const bmRepo = "sjawhar/legion"

type baseMergedFixture struct {
	prerequisiteBase   *string
	prerequisiteClosed bool
	renamed            bool
}

func (f baseMergedFixture) dependentRepo() string {
	if f.renamed {
		return "cybermonklabs/legion"
	}
	return bmRepo
}

// seedBaseMergedRecords records the issues and pull requests of TestBaseMergedNotice: Y, a running
// root in at, with its open pull request #12 on bmBranch; X and W, running roots of
// trees of their own in implementing, each holding an admission slot, X's open pull request #34
// based on bmBranch and W's #56 on main; and, where child is set, Z, a child of Y in implementing
// holding a slot, its architect claim working, its open pull request #13 based on bmBranch.
func seedBaseMergedRecords(t *testing.T, pool *pgxpool.Pool, at phase.Phase, child bool, fixture baseMergedFixture) {
	t.Helper()
	issue := func(key, tree, repo string, parent *string, stands phase.Phase, rank string) record.Issue {
		return record.Issue{Key: key, Repo: repo, DefaultBranch: "main", GitHubRepo: repo, Tree: tree, Parent: parent,
			Project: "LEGION", Title: key, Phase: stands, Generation: 3, Status: PhaseStatus(stands), Rank: rank, LastDispatchSeq: 1}
	}
	pullRequest := func(key, repo string, number int, base string) record.PullRequest {
		return record.PullRequest{State: record.PullRequestOpen, Issue: key, Repo: repo, Number: number, Branch: "legion/" + key, Base: base,
			HeadSHA: key + "-head", Failing: []string{}}
	}
	seedAt(t, pool, issue(bmY, bmY, bmRepo, nil, at, "U"), at)
	seedTreeLifecycle(t, pool, bmY)
	base := "main"
	if fixture.prerequisiteBase != nil {
		base = *fixture.prerequisiteBase
	}
	prerequisite := pullRequest(bmY, bmRepo, 12, base)
	if fixture.prerequisiteClosed {
		prerequisite.State = record.PullRequestClosed
	}
	seedPR(t, pool, prerequisite)
	dependentRepo := fixture.dependentRepo()
	seedAt(t, pool, issue(bmX, bmX, dependentRepo, nil, phase.Implementing, "W"), phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: bmX, Index: 0})
	seedPR(t, pool, pullRequest(bmX, dependentRepo, 34, bmBranch))
	seedAt(t, pool, issue(bmW, bmW, bmRepo, nil, phase.Implementing, "X"), phase.Implementing)
	seedSlot(t, pool, record.Slot{Issue: bmW, Index: 1})
	seedPR(t, pool, pullRequest(bmW, bmRepo, 56, "main"))
	if child {
		seedAt(t, pool, issue(bmZ, bmY, bmRepo, new(bmY), phase.Implementing, "V"), phase.Implementing)
		seedRecord(t, pool, func(tx pgx.Tx) error {
			return record.NewStore().PutSlot(t.Context(), tx, record.Slot{Issue: bmZ, Index: 2})
		})
		seedArchitectClaimIn(t, pool, bmY, bmZ, 3, supervise.StateWorking, "")
		seedPR(t, pool, pullRequest(bmZ, bmRepo, 13, bmBranch))
	}
}

// bystanderState is what a base-merged notice must leave of an issue it is written on, or of one
// it passes over: its phase, its hold and how many admission slots it holds.
type bystanderState struct {
	Phase phase.Phase
	Hold  *record.Hold
	Slots int
}

// bystanderOf is key's bystanderState as the record holds it now.
func bystanderOf(t *testing.T, pool *pgxpool.Pool, key string) bystanderState {
	t.Helper()
	issue := storedIssue(t, pool, key)
	return bystanderState{Phase: issue.Phase, Hold: issue.Hold, Slots: slotCount(t, pool, key)}
}
