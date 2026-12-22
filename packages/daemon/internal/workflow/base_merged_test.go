package workflow

import (
	"context"
	"fmt"
	"reflect"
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
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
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
				if result, err := intake.ApplyFact(context.Background(), testpg.ForProject(pool), "github", id, merge, engine, admissionStub{}); err != nil || result.Refusal != nil {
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
		name                  string
		retargetFirst         bool
		fixture               baseMergedFixture
		mergeBase             string
		retargetBase          string
		dependentReopens      bool
		secondaryBase         string
		secondaryFirst        bool
		secondaryReleasesWait bool
		secondaryRetargeted   bool
		keepAmbiguousWaits    bool
		wantNone              bool
		reuseBranch           bool
	}{
		{name: "merge first"},
		{name: "retarget first", retargetFirst: true},
		{name: "merge first with stale prerequisite base", fixture: baseMergedFixture{prerequisiteBase: new("release")}},
		{name: "retarget first with stale prerequisite base", retargetFirst: true, fixture: baseMergedFixture{prerequisiteBase: new("release")}},
		{name: "retarget first with no recorded prerequisite base", retargetFirst: true, fixture: baseMergedFixture{prerequisiteBase: new("")}},
		{name: "retarget to a different destination", retargetFirst: true, retargetBase: "release", wantNone: true},
		{name: "retarget first and reopen last", retargetFirst: true, fixture: baseMergedFixture{prerequisiteClosed: true}},
		{name: "dependent retargets on reopen", retargetFirst: true, dependentReopens: true},
		{name: "retarget first with stacked prerequisite", retargetFirst: true, fixture: baseMergedFixture{prerequisiteBase: new("legion/" + bmW)}},
		{name: "merge first and reopen last", fixture: baseMergedFixture{prerequisiteClosed: true}},
		{name: "merge first across repository rename", fixture: baseMergedFixture{renamed: true}},
		{name: "merge first into another issue branch", mergeBase: "legion/" + bmW},
		{name: "retarget first to another issue branch", retargetFirst: true, mergeBase: "legion/" + bmW},
		{name: "retarget first across repository rename", retargetFirst: true, fixture: baseMergedFixture{renamed: true}},
		{name: "scratch merge arrives before prerequisite", retargetFirst: true, secondaryBase: "release/ci", secondaryFirst: true},
		{name: "other candidate later merges into same destination", retargetFirst: true, secondaryBase: "main"},
		{name: "later same-target sibling merge arrives first", retargetFirst: true, secondaryBase: "main", secondaryFirst: true},
		{name: "ambiguous candidates merge into the same target", retargetFirst: true, secondaryBase: "main", secondaryFirst: true,
			fixture: baseMergedFixture{prerequisiteBase: new("release")}, wantNone: true, keepAmbiguousWaits: true},
		{name: "a different-target merge resolves ambiguous candidates", retargetFirst: true, secondaryBase: "release/ci", secondaryFirst: true,
			fixture: baseMergedFixture{prerequisiteBase: new("release")}},
		{name: "a different-target merge resolves ambiguity after the prerequisite merge", retargetFirst: true, secondaryBase: "release/ci",
			fixture: baseMergedFixture{prerequisiteBase: new("release")}, secondaryReleasesWait: true},
		{name: "already retargeted sibling cannot win on the recorded target", retargetFirst: true, secondaryBase: "main", secondaryFirst: true,
			fixture: baseMergedFixture{prerequisiteBase: new("release")}, secondaryRetargeted: true, wantNone: true, keepAmbiguousWaits: true},
		{name: "the real merge is released after a retargeted sibling is disqualified", retargetFirst: true, secondaryBase: "release/ci",
			fixture: baseMergedFixture{prerequisiteBase: new("release")}, secondaryRetargeted: true, secondaryReleasesWait: true},
		{name: "branch reused for a new linked prerequisite", reuseBranch: true},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedBaseMergedRecords(t, pool, phase.Reviewing, false, order.fixture)
			const secondaryNumber, scratchBase = 23, "release/ci"
			if order.secondaryBase != "" {
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: bmY, Repo: bmRepo,
					Number: secondaryNumber, Branch: bmBranch, Base: scratchBase, HeadSHA: bmY + "-head", Failing: []string{}})
				if pr := mergeOf(t, pool, bmY); pr == nil || pr.Number != 12 {
					t.Fatalf("the issue's pull request = %+v, want #12, not scratch PR #%d", pr, secondaryNumber)
				}
			}
			engine := testEngine(config.DesignGateRootIssues, nil)
			if order.fixture.renamed {
				engine.cfg.RepositoryRenames = renamedLegion
			}
			mergedBase := order.mergeBase
			if mergedBase == "" {
				mergedBase = "main"
			}
			base := order.retargetBase
			if base == "" {
				base = mergedBase
			}
			merge := intake.PullRequestMerged{Repo: bmRepo, Number: 12, Base: mergedBase, MergeSHA: "merge-12", MergedAt: engine.now()}
			retarget := intake.PullRequestSynchronized{Repo: order.fixture.dependentRepo(), Number: 34, Branch: "legion/" + bmX,
				HeadSHA: bmX + "-head", Base: base, UpdatedAt: merge.MergedAt}
			apply := func(id string, fact intake.Fact) {
				applyBaseMergedFact(t, pool, engine, id, fact)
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
			mergeSecondary := func() {
				t.Helper()
				apply("secondary merged", intake.PullRequestMerged{Repo: bmRepo, Number: secondaryNumber,
					Base: order.secondaryBase, MergeSHA: "merge-23", MergedAt: merge.MergedAt.Add(time.Minute)})
				if pr := storedPullRequest(t, pool, bmRepo, secondaryNumber); pr == nil || pr.State != record.PullRequestMerged {
					t.Fatalf("pull request #%d after merge = %+v, want merged", secondaryNumber, pr)
				}
			}
			checkNotice := func() {
				t.Helper()
				if order.wantNone {
					assertNoticeCount(t, pool, record.BaseMergedNotice, 0)
					return
				}
				told := noticesOf(t, pool, bmX, record.BaseMergedNotice)
				if len(told) != 1 || told[0].Role != claim.RoleArchitect ||
					!strings.Contains(told[0].Reason, "pull request #12 of "+bmY) ||
					!strings.Contains(told[0].Reason, "pull request #34 of "+bmX) {
					t.Fatalf("base-merged notices of %s = %+v, want exactly one to the architect naming pull requests #12 and #34", bmX, told)
				}
				assertNoticeCount(t, pool, record.BaseMergedNotice, 1)
			}

			if order.secondaryRetargeted {
				apply("sibling retargeted", intake.PullRequestSynchronized{Repo: bmRepo, Number: secondaryNumber, Branch: bmBranch,
					Base: mergedBase, HeadSHA: bmY + "-head", UpdatedAt: merge.MergedAt.Add(time.Second)})
				if pr := storedPullRequest(t, pool, bmRepo, secondaryNumber); pr == nil || pr.Base != mergedBase {
					t.Fatalf("sibling after retarget = %+v, want on %s", pr, mergedBase)
				}
				var observed time.Time
				var fact string
				err := pool.QueryRow(t.Context(), `select base_merge_retargeted_at, base_merge_retarget_fact
					from pull_requests where repo = $1 and number = $2`, bmRepo, secondaryNumber).Scan(&observed, &fact)
				if err != nil || observed.IsZero() || fact != "intake.PullRequestSynchronized" {
					t.Fatalf("sibling retarget provenance = %v, %q, %v; want the recorded synchronize fact", observed, fact, err)
				}
			}
			if order.retargetFirst {
				applyRetarget()
				assertNoticeCount(t, pool, record.BaseMergedNotice, 0)
			}
			if order.secondaryFirst {
				mergeSecondary()
				assertNoticeCount(t, pool, record.BaseMergedNotice, 0)
				if order.keepAmbiguousWaits {
					assertBaseMergeWaitCount(t, pool, 2)
				}
			}
			apply("merged", merge)
			if pr := storedPullRequest(t, pool, bmRepo, 12); pr == nil || pr.State != record.PullRequestMerged || pr.Base != mergedBase {
				t.Fatalf("pull request #12 after merge = %+v, want merged into %s", pr, mergedBase)
			}
			if order.secondaryReleasesWait {
				assertNoticeCount(t, pool, record.BaseMergedNotice, 0)
			} else {
				checkNotice()
			}
			if order.keepAmbiguousWaits {
				assertBaseMergeWaitCount(t, pool, 0)
			}
			if !order.retargetFirst {
				applyRetarget()
			}
			if order.secondaryBase != "" && !order.secondaryFirst {
				mergeSecondary()
				checkNotice()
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
			if order.reuseBranch {
				if pr := storedPullRequest(t, pool, bmRepo, 12); pr == nil || pr.State != record.PullRequestMerged {
					t.Fatalf("the former prerequisite = %+v, want #12 still recorded merged", pr)
				}
				const reusedNumber = 24
				seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: bmW, Repo: bmRepo,
					Number: reusedNumber, Branch: bmBranch, Base: "main", HeadSHA: bmW + "-head", Failing: []string{}})
				seedRecord(t, pool, func(tx pgx.Tx) error {
					return record.NewStore().ReplacePullRequestLinks(t.Context(), tx, bmW, []record.PullRequestLink{{Repo: bmRepo, Number: reusedNumber}})
				})
				back := retarget
				back.Base = bmBranch
				apply("stacked on reused branch", back)
				apply("retarget from reused branch", retarget)
				apply("merged from reused branch", intake.PullRequestMerged{Repo: bmRepo, Number: reusedNumber, Base: "main", MergeSHA: "merge-24"})
				told := noticesOf(t, pool, bmX, record.BaseMergedNotice)
				if len(told) != 2 || !strings.Contains(told[1].Reason, "pull request #24 of "+bmW) {
					t.Fatalf("base-merged notices after reuse = %+v, want a second notice naming #24 of %s", told, bmW)
				}
				assertNoticeCount(t, pool, record.BaseMergedNotice, 2)
			}
		})
	}
}

func TestBaseMergedWaitsEndWhenTheDependentClosesOrMerges(t *testing.T) {
	t.Parallel()
	for _, mergeDependent := range []bool{false, true} {
		t.Run(fmt.Sprintf("merge=%t", mergeDependent), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedBaseMergedRecords(t, pool, phase.Reviewing, false, baseMergedFixture{})
			engine := testEngine(config.DesignGateRootIssues, nil)
			at := engine.now()
			applyBaseMergedFact(t, pool, engine, "retarget", intake.PullRequestSynchronized{Repo: bmRepo, Number: 34,
				Branch: "legion/" + bmX, Base: "main", HeadSHA: bmX + "-head", UpdatedAt: at})
			assertBaseMergeWaitCount(t, pool, 1)
			if mergeDependent {
				applyBaseMergedFact(t, pool, engine, "dependent merged", intake.PullRequestMerged{Repo: bmRepo, Number: 34,
					Base: "main", MergeSHA: "dependent-merge", MergedAt: at})
			} else {
				applyBaseMergedFact(t, pool, engine, "dependent closed", intake.PullRequestClosed{Repo: bmRepo, Number: 34,
					HeadSHA: bmX + "-head", UpdatedAt: at})
				assertBaseMergeWaitCount(t, pool, 1)
				assertBaseMergeClosureRead(t, pool, 34)
				applyBaseMergedFact(t, pool, engine, "read confirmed dependent closed",
					intake.BaseMergeClockReadDone{Repo: bmRepo, Number: 34, VerifiedClosedAt: at.Add(time.Second)})
			}
			assertBaseMergeWaitCount(t, pool, 0)
			assertNoticeCount(t, pool, record.BaseMergedNotice, 0)
		})
	}
}

func TestBaseMergedNoticeSurvivesADependentCloseWithADeferredReopen(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBaseMergedRecords(t, pool, phase.Reviewing, false, baseMergedFixture{})
	engine := testEngine(config.DesignGateRootIssues, nil)
	at := engine.now()
	apply := func(id string, fact intake.Fact) {
		t.Helper()
		applyBaseMergedFact(t, pool, engine, id, fact)
	}
	apply("dependent retargeted", intake.PullRequestSynchronized{Repo: bmRepo, Number: 34,
		Branch: "legion/" + bmX, Base: "main", HeadSHA: bmX + "-head", UpdatedAt: at})
	apply("dependent closed", intake.PullRequestClosed{Repo: bmRepo, Number: 34,
		HeadSHA: bmX + "-head", UpdatedAt: at.Add(time.Second)})
	apply("prerequisite merged", intake.PullRequestMerged{Repo: bmRepo, Number: 12,
		Base: "main", MergeSHA: "merge-12", MergedAt: at.Add(time.Minute)})
	assertNoticeCount(t, pool, record.BaseMergedNotice, 0)
	apply("stale closure evidence", intake.BaseMergeClockReadDone{Repo: bmRepo, Number: 34, VerifiedClosedAt: at})
	assertNoticeCount(t, pool, record.BaseMergedNotice, 0)
	assertBaseMergeWaitCount(t, pool, 1)
	apply("dependent reopened", intake.PullRequestOpened{Repo: bmRepo, Number: 34, Reopened: true,
		Branch: "legion/" + bmX, Base: "main", HeadSHA: bmX + "-head", UpdatedAt: at.Add(2 * time.Second)})
	told := noticesOf(t, pool, bmX, record.BaseMergedNotice)
	if len(told) != 1 || !strings.Contains(told[0].Reason, "pull request #12 of "+bmY) {
		t.Fatalf("notices after the dependent reopened = %+v, want one naming prerequisite #12", told)
	}
}

func TestBaseMergedNoticeReadsAClosedRivalAfterTheRecordedMerge(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name          string
		closeFirst    bool
		alreadyClosed bool
	}{
		{name: "merge recorded first"},
		{name: "close recorded first", closeFirst: true},
		{name: "rival was closed before the retarget", alreadyClosed: true},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			fixture := baseMergedFixture{prerequisiteBase: new("legion/" + bmW)}
			state, target := record.PullRequestOpen, "release/ci"
			if order.alreadyClosed {
				fixture = baseMergedFixture{}
				state, target = record.PullRequestClosed, "main"
			}
			seedBaseMergedRecords(t, pool, phase.Reviewing, false, fixture)
			const sibling = 23
			seedPR(t, pool, record.PullRequest{State: state, Issue: bmY, Repo: bmRepo,
				Number: sibling, Branch: bmBranch, Base: target, HeadSHA: bmY + "-head", Failing: []string{}})
			engine := testEngine(config.DesignGateRootIssues, nil)
			at := engine.now()
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				applyBaseMergedFact(t, pool, engine, id, fact)
			}
			apply("dependent retargeted", intake.PullRequestSynchronized{Repo: bmRepo, Number: 34,
				Branch: "legion/" + bmX, Base: "main", HeadSHA: bmX + "-head", UpdatedAt: at})
			closeRival := func() {
				apply("rival closed", intake.PullRequestClosed{Repo: bmRepo, Number: sibling,
					HeadSHA: bmY + "-head", UpdatedAt: at.Add(time.Minute)})
			}
			if order.closeFirst {
				closeRival()
				assertOutboxCount(t, pool, string(record.OutboxKindBaseMergeClockRead), 0)
			}
			apply("prerequisite merged", intake.PullRequestMerged{Repo: bmRepo, Number: 12,
				Base: "main", MergeSHA: "merge-12", MergedAt: at})
			if !order.closeFirst && !order.alreadyClosed {
				closeRival()
			}
			assertNoticeCount(t, pool, record.BaseMergedNotice, 0)
			assertBaseMergeWaitCount(t, pool, 2)
			assertBaseMergeClosureRead(t, pool, sibling)
			apply("read confirmed rival closed", intake.BaseMergeClockReadDone{Repo: bmRepo, Number: sibling, VerifiedClosedAt: at.Add(2 * time.Minute)})
			told := noticesOf(t, pool, bmX, record.BaseMergedNotice)
			if len(told) != 1 || !strings.Contains(told[0].Reason, "pull request #12 of "+bmY) ||
				!strings.Contains(told[0].Reason, "pull request #34 of "+bmX) {
				t.Fatalf("notices after a confirmed rival closure = %+v, want one naming #12 and #34", told)
			}
			assertBaseMergeWaitCount(t, pool, 0)
		})
	}
}

func assertBaseMergeClosureRead(t *testing.T, pool *pgxpool.Pool, number int) {
	t.Helper()
	assertBaseMergeClockRead(t, pool, number)
	if read := outboxOf(t, pool, string(record.OutboxKindBaseMergeClockRead))[0]; read.payload["check_closed"] != true {
		t.Fatalf("base merge read = %+v, want a fresh closure check", read)
	}
}

func assertBaseMergeWaitCount(t *testing.T, pool *pgxpool.Pool, want int) {
	t.Helper()
	var got int
	err := pool.QueryRow(t.Context(), `select count(*) from pull_request_base_merge_waits
		where dependent_repo = $1 and dependent_number = 34 and not notified`, bmRepo).Scan(&got)
	if err != nil || got != want {
		t.Fatalf("pending base merge waits = %d, %v; want %d", got, err, want)
	}
}

func TestBaseMergedNoticeAfterManualRetargetAndSiblingMerge(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name     string
		lateOpen bool
		moveBack bool
		toCI     bool
	}{
		{name: "sibling already recorded"},
		{name: "delayed sibling open", lateOpen: true},
		{name: "dependent moves away and back", moveBack: true},
		{name: "dependent manually moves to the older sibling's CI target", toCI: true},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedBaseMergedRecords(t, pool, phase.Reviewing, false, baseMergedFixture{})
			const sibling = 23
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				applyBaseMergedFact(t, pool, engine, id, fact)
			}
			at := engine.now()
			target := "main"
			if order.toCI {
				target = "release/ci"
			}
			retarget := intake.PullRequestSynchronized{Repo: bmRepo, Number: 34,
				Branch: "legion/" + bmX, Base: target, HeadSHA: bmX + "-head", UpdatedAt: at}
			openSibling := func() {
				apply("sibling opened", intake.PullRequestOpened{Repo: bmRepo, Number: sibling, Branch: bmBranch,
					Base: "release/ci", HeadSHA: bmY + "-head", UpdatedAt: at.Add(-time.Minute)})
				if pr := storedPullRequest(t, pool, bmRepo, sibling); pr == nil || pr.Base != "release/ci" || pr.State != record.PullRequestOpen {
					t.Fatalf("sibling after opening = %+v, want open on release/ci", pr)
				}
			}
			if !order.lateOpen {
				openSibling()
			}
			if order.moveBack {
				away := retarget
				away.UpdatedAt = at.Add(-time.Minute)
				apply("initial move away", away)
				away.Base = bmBranch
				apply("return to the old base", away)
			}
			apply("prerequisite merged", intake.PullRequestMerged{Repo: bmRepo, Number: 12, Base: "main", MergeSHA: "merge-12", MergedAt: at})
			told := noticesOf(t, pool, bmX, record.BaseMergedNotice)
			if len(told) != 1 || !strings.Contains(told[0].Reason, "pull request #12 of "+bmY) {
				t.Fatalf("notices after prerequisite merged = %+v, want one naming #12 of %s", told, bmY)
			}
			if order.lateOpen {
				openSibling()
			}
			apply("dependent retargeted", retarget)
			if !order.toCI {
				assertBaseMergeClockRead(t, pool, sibling)
			}
			apply("sibling creation clock read", intake.BaseMergeClockReadDone{Repo: bmRepo, Number: sibling, CreatedAt: at.Add(-time.Minute)})
			if !order.toCI {
				apply("sibling retargeted", intake.PullRequestSynchronized{Repo: bmRepo, Number: sibling,
					Branch: bmBranch, Base: target, HeadSHA: bmY + "-head", UpdatedAt: at})
			}
			for _, number := range []int{34, sibling} {
				if pr := storedPullRequest(t, pool, bmRepo, number); pr == nil || pr.Base != target || pr.State != record.PullRequestOpen {
					t.Fatalf("pull request #%d after retarget = %+v, want open on %s", number, pr, target)
				}
			}
			apply("sibling merged", intake.PullRequestMerged{Repo: bmRepo, Number: sibling, Base: target, MergeSHA: "merge-23"})
			if pr := storedPullRequest(t, pool, bmRepo, sibling); pr == nil || pr.State != record.PullRequestMerged {
				t.Fatalf("sibling pull request after merge = %+v, want merged", pr)
			}
			assertNoticeCount(t, pool, record.BaseMergedNotice, 1)
		})
	}
}

func TestBaseMergedNoticeWhenBranchIsReusedBeforeRetarget(t *testing.T) {
	t.Parallel()
	for _, order := range []struct {
		name       string
		openFirst  bool
		readFails  bool
		clockTie   bool
		clockKnown bool
		cleanup    bool
	}{
		{name: "old merge recorded first"},
		{name: "new open recorded first", openFirst: true},
		{name: "creation clock read fails", openFirst: true, readFails: true},
		{name: "creation and merge clocks tie", openFirst: true, clockTie: true},
		{name: "creation clock was already read", clockKnown: true},
		{name: "prerequisite row disappears before the clock answer", openFirst: true, cleanup: true},
	} {
		t.Run(order.name, func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			seedBaseMergedRecords(t, pool, phase.Reviewing, false, baseMergedFixture{})
			engine := testEngine(config.DesignGateRootIssues, nil)
			apply := func(id string, fact intake.Fact) {
				t.Helper()
				applyBaseMergedFact(t, pool, engine, id, fact)
			}
			at := engine.now()
			openNewPrerequisite := func() {
				open := intake.PullRequestOpened{Repo: bmRepo, Number: 24, Branch: bmBranch,
					Base: "main", HeadSHA: "new-base-head", UpdatedAt: at.Add(time.Minute)}
				if order.clockKnown {
					open.CreatedAt = at.Add(time.Minute)
				}
				apply("new prerequisite opened", open)
				if pr := storedPullRequest(t, pool, bmRepo, 24); pr == nil || pr.State != record.PullRequestOpen || pr.Branch != bmBranch {
					t.Fatalf("new prerequisite = %+v, want #24 open on %s", pr, bmBranch)
				}
			}
			if order.openFirst {
				openNewPrerequisite()
			}
			apply("old prerequisite merged", intake.PullRequestMerged{Repo: bmRepo, Number: 12, Base: "main", MergeSHA: "merge-12", MergedAt: at})
			assertNoticeCount(t, pool, record.BaseMergedNotice, 1)
			if !order.openFirst {
				openNewPrerequisite()
			}
			if pr := storedPullRequest(t, pool, bmRepo, 34); pr == nil || pr.Base != bmBranch {
				t.Fatalf("dependent after the branch was reused = %+v, want #34 still on %s", pr, bmBranch)
			}
			apply("dependent retargeted", intake.PullRequestSynchronized{Repo: bmRepo, Number: 34,
				Branch: "legion/" + bmX, Base: "main", HeadSHA: bmX + "-head", UpdatedAt: at.Add(2 * time.Minute)})
			assertNoticeCount(t, pool, record.BaseMergedNotice, 1)
			clock := intake.BaseMergeClockReadDone{Repo: bmRepo, Number: 24, CreatedAt: at.Add(time.Minute)}
			created := baseMergeStoredClock(t, pool, 24)
			if order.clockKnown {
				assertOutboxCount(t, pool, string(record.OutboxKindBaseMergeClockRead), 0)
				if created == nil || !created.Equal(clock.CreatedAt) {
					t.Fatalf("prerequisite #24's observed creation clock = %v, want %s", created, clock.CreatedAt)
				}
			} else {
				assertBaseMergeClockRead(t, pool, 24)
				if created != nil {
					t.Fatalf("prerequisite #24 before REST read has creation clock %s, want unknown", created)
				}
				if !order.openFirst {
					apply("creation clock read before merge", clock)
					assertNoticeCount(t, pool, record.BaseMergedNotice, 1)
				}
			}
			apply("new prerequisite merged", intake.PullRequestMerged{Repo: bmRepo, Number: 24, Base: "main", MergeSHA: "merge-24", MergedAt: at.Add(2 * time.Minute)})
			if pr := storedPullRequest(t, pool, bmRepo, 24); pr == nil || pr.State != record.PullRequestMerged {
				t.Fatalf("new prerequisite after merge = %+v, want #24 merged", pr)
			}
			if order.openFirst {
				assertNoticeCount(t, pool, record.BaseMergedNotice, 1)
				var pending int
				if err := pool.QueryRow(t.Context(), `select count(*) from pull_request_base_merge_waits
					where base_repo = $1 and base_number = 24 and dependent_number = 34 and not notified`, bmRepo).Scan(&pending); err != nil || pending != 1 {
					t.Fatalf("pending waits after the merge with no clock = %d, %v; want one", pending, err)
				}
				if order.readFails {
					return
				}
				if order.clockTie {
					clock.CreatedAt = at
					apply("read of the tied creation clock", clock)
					assertNoticeCount(t, pool, record.BaseMergedNotice, 1)
					return
				}
				if order.cleanup {
					seedRecord(t, pool, func(tx pgx.Tx) error {
						return record.NewStore().ClearChangeGeneration(t.Context(), tx, bmY, 3)
					})
					if pr := storedPullRequest(t, pool, bmRepo, 24); pr != nil {
						t.Fatalf("prerequisite after next-change cleanup = %+v, want no row", pr)
					}
				}
				apply("creation clock read after merge", clock)
			}
			later := clock
			later.CreatedAt = at.Add(-time.Hour)
			apply("later answer cannot overwrite the clock", later)
			if !order.cleanup {
				if created := baseMergeStoredClock(t, pool, 24); created == nil || !created.Equal(clock.CreatedAt) {
					t.Fatalf("prerequisite #24 after both reads has creation clock %v, want %s", created, clock.CreatedAt)
				}
			}
			told := noticesOf(t, pool, bmX, record.BaseMergedNotice)
			if len(told) != 2 || !strings.Contains(told[0].Reason, "pull request #12 of "+bmY) ||
				!strings.Contains(told[1].Reason, "pull request #24 of "+bmY) {
				t.Fatalf("base-merged notices after reuse = %+v, want one for #12 and another for #24", told)
			}
		})
	}
}

func baseMergeStoredClock(t *testing.T, pool *pgxpool.Pool, number int) *time.Time {
	t.Helper()
	var created *time.Time
	if err := pool.QueryRow(t.Context(), "select created_at from pull_requests where repo = $1 and number = $2", bmRepo, number).Scan(&created); err != nil {
		t.Fatal(err)
	}
	return created
}

func assertBaseMergeClockRead(t *testing.T, pool *pgxpool.Pool, number int) {
	t.Helper()
	entries := outboxOf(t, pool, string(record.OutboxKindBaseMergeClockRead))
	if len(entries) != 1 || entries[0].issue != bmX ||
		entries[0].payload["repo"] != bmRepo || entries[0].payload["number"] != float64(number) {
		t.Fatalf("base merge clock reads = %+v, want one for %s#%d on %s", entries, bmRepo, number, bmX)
	}
}

func applyBaseMergedFact(t *testing.T, pool *pgxpool.Pool, engine *Engine, id string, fact intake.Fact) {
	t.Helper()
	if result, err := intake.ApplyFact(t.Context(), testpg.ForProject(pool), "github", id, fact, engine, admissionStub{}); err != nil || result.Refusal != nil {
		t.Fatalf("ApplyFact %s = %+v, %v", id, result.Refusal, err)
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
