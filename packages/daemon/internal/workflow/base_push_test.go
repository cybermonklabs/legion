package workflow

import (
	"slices"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// basePushPhases is the phase each issue seedBasePushTree records is in, which a push to a base
// leaves exactly as it is.
var basePushPhases = map[string]phase.Phase{
	"LEGION-208": phase.Reviewing, "LEGION-209": phase.Testing, "LEGION-210": phase.Testing, "LEGION-211": phase.Testing,
}

// basesMoved is the commit each recorded pull request's base was last pushed to, by issue.
func basesMoved(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select issue, base_moved from pull_requests order by issue")
	if err != nil {
		t.Fatalf("read the moved bases: %v", err)
	}
	defer rows.Close()
	moved := map[string]string{}
	for rows.Next() {
		var issue, base string
		if err := rows.Scan(&issue, &base); err != nil {
			t.Fatalf("read the moved bases: %v", err)
		}
		moved[issue] = base
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the moved bases: %v", err)
	}
	return moved
}

// assertBasesMoved fails unless each recorded pull request's base was last pushed to the commit
// want names it, by issue.
func assertBasesMoved(t *testing.T, pool *pgxpool.Pool, want map[string]string) {
	t.Helper()
	got := basesMoved(t, pool)
	if len(got) != len(want) {
		t.Fatalf("moved bases = %v, want %v", got, want)
	}
	for issue, moved := range want {
		if got[issue] != moved {
			t.Fatalf("moved bases = %v, want %v", got, want)
		}
	}
}

// assertPhasesLeftAsThey fails unless every issue of the tree is still in the phase it was seeded
// in: a base that moved decides nothing of a phase.
func assertPhasesLeftAsThey(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for issue, want := range basePushPhases {
		var got string
		if err := pool.QueryRow(t.Context(), "select phase from issues where key = $1", issue).Scan(&got); err != nil {
			t.Fatalf("read the phase of %s: %v", issue, err)
		}
		if phase.Phase(got) != want {
			t.Fatalf("%s is in %s after the push to a base, want it left in %s", issue, got, want)
		}
	}
	assertOutboxKinds(t, pool, []string{})
}

// seedBasePushTree records a root and three children, each with a pull request: two open on main,
// one open on a release branch and one closed on main, so a push to main has exactly two open pull
// requests to reach and two rows it must leave alone.
func seedBasePushTree(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	root := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root, Project: "LEGION",
		Title: "root", Phase: basePushPhases[root], Generation: 1, Status: "needs_review", Rank: "U"}, basePushPhases[root])
	for _, child := range []string{"LEGION-209", "LEGION-210", "LEGION-211"} {
		parent := root
		seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root, Project: "LEGION",
			Title: "child", Parent: &parent, Phase: basePushPhases[child], Generation: 1, Status: "testing", Rank: "V", LastDispatchSeq: 1}, basePushPhases[child])
	}
	for _, pr := range []record.PullRequest{
		{Issue: root, Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: "head-208", Failing: []string{}, State: record.PullRequestOpen},
		{Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209", Base: "main", HeadSHA: "head-209", Failing: []string{}, State: record.PullRequestOpen},
		{Issue: "LEGION-210", Repo: "sjawhar/legion", Number: 44, Branch: "legion/LEGION-210", Base: "release/1.0", HeadSHA: "head-210", Failing: []string{}, State: record.PullRequestOpen},
		{Issue: "LEGION-211", Repo: "sjawhar/legion", Number: 45, Branch: "legion/LEGION-211", Base: "main", HeadSHA: "head-211", Failing: []string{}, State: record.PullRequestClosed},
	} {
		seedPR(t, pool, pr)
	}
}

// One push to a base reaches every open pull request recorded on that base, and no other: both open
// on main record the commit the push left main at, while the one on another base and the one closed
// on main are left as they were. The push decides nothing else - every issue stays in the phase it
// was in, and nothing is queued - since what a moved base says is only that the next read of those
// pull requests is needed.
func TestABasePushMarksEveryOpenPullRequestOnThatBase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBasePushTree(t, pool)

	applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil),
		intake.BasePush{Repo: "sjawhar/legion", Branch: "main", After: "main-moved"})

	assertBasesMoved(t, pool, map[string]string{"LEGION-208": "main-moved", "LEGION-209": "main-moved", "LEGION-210": "", "LEGION-211": ""})
	assertPhasesLeftAsThey(t, pool)
}

// A push to a branch no pull request is recorded on - every push of the other automation a heard
// repository carries, and every push to a repository Legion has no open pull request in - changes
// nothing: the handler's one lookup finds no row and the transaction ends there.
func TestAPushToABaseNothingIsRecordedOnChangesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBasePushTree(t, pool)

	applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil),
		intake.BasePush{Repo: "sjawhar/legion", Branch: "bot/nightly-sweep-7", After: "sweep-head"},
		intake.BasePush{Repo: "sjawhar/legion", Branch: "release/2.0", After: "release-head"})

	assertBasesMoved(t, pool, map[string]string{"LEGION-208": "", "LEGION-209": "", "LEGION-210": "", "LEGION-211": ""})
	assertPhasesLeftAsThey(t, pool)
}

// Each push basePush applies is told, once its fact commits, to Config.BasePushed: the repository
// GitHub sent it in, its branch and the commits it moved the branch from and to, for a branch pull
// requests sit on and a branch no pull request is recorded on alike, since the daemon learns from
// it the commit a repository's default branch stands at, which no pull request decides.
func TestEachBasePushIsToldWithTheCommitsItMovedItsBranchBetween(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBasePushTree(t, pool)
	engine := testEngine(config.DesignGateRootIssues, nil)
	var told []string
	engine.cfg.BasePushed = func(repo, branch, before, after string) {
		told = append(told, repo+" "+branch+" "+before+".."+after)
	}

	applyRefusingNothing(t, pool, engine,
		intake.BasePush{Repo: "sjawhar/legion", Branch: "main", Before: "main-before", After: "main-moved"},
		intake.BasePush{Repo: "sjawhar/legion", Branch: "bot/nightly-sweep-7", Before: "sweep-before", After: "sweep-head"})

	if want := []string{"sjawhar/legion main main-before..main-moved", "sjawhar/legion bot/nightly-sweep-7 sweep-before..sweep-head"}; !slices.Equal(told, want) {
		t.Fatalf("the base pushes told %q, want %q", told, want)
	}
}

func TestBasePushReceiptSurvivesTheAnswer(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBasePushTree(t, pool)
	first := recordedPR(t, pool, "LEGION-208")
	engine := testEngine(config.DesignGateRootIssues, nil)
	var batches [][]BaseRead
	engine.cfg.ReadBaseMergeStates = func(_, _ string, owed []BaseRead) { batches = append(batches, owed) }
	apply := applyFacts(t, pool, engine)
	push := intake.BasePush{Repo: first.Repo, Branch: first.Base, Before: "before", After: "after"}
	mustTake(t, "the first push", apply("github.first-base-push", push))
	if len(batches) != 1 || len(batches[0]) != 2 {
		t.Fatalf("first push asked for batches %v, want one batch of two pull requests", batches)
	}
	for _, key := range []string{"LEGION-208", "LEGION-209"} {
		pr := recordedPR(t, pool, key)
		mustTake(t, "GitHub's answer for "+key, apply("answer-"+key, intake.PullRequestMergeability{
			Repo: pr.Repo, Number: pr.Number, HeadSHA: pr.HeadSHA, Base: pr.Base, BaseSHA: push.After,
			MergeState: record.MergeStateBlocked, Mergeable: record.MergeabilityMergeable}))
		if got := recordedPR(t, pool, key); got.BaseMoved != "" {
			t.Fatalf("%s still has pending base %q after the answer", key, got.BaseMoved)
		}
	}
	// A webhook redelivery keeps its original GitHub delivery key, even after its answer
	// clears the pending read. The same commit can later be pushed again under a fresh key.
	if result := apply("github.first-base-push", push); !result.Duplicate || len(batches) != 1 {
		t.Fatalf("the same delivery after its answer returned %+v and batches %v; want a duplicate and no new batch", result, batches)
	}
	mustTake(t, "a later push", apply("github.later-base-push",
		intake.BasePush{Repo: push.Repo, Branch: push.Branch, Before: push.After, After: "later"}))
	if len(batches) != 2 || len(batches[1]) != 2 {
		t.Fatalf("later push asked for batches %v, want a second batch of two pull requests", batches)
	}
}

// A pull request an issue links can have its head on a branch other pull requests sit on:
// LEGION-208 links sjawhar/legion#7000, from main onto release/1.0, and its own #42 is open onto
// main. A push to main is then the head push of #7000 and a move of #42's base at once: it records
// the push on #7000, records the commit it left main at on #42 and asks for #42's merge state in
// main's batch (basePush), and leaves #7000's own base, release/1.0, as it was. Its base push tells
// Config.BasePushed the two commits the push moved main between.
//
// The fault it catches is the push of a linked head applied as that head's push alone (workflow's
// push with no base push), which left #42's base unmoved and its recorded merge state standing
// after main moved under it.
func TestAPushOfALinkedHeadMovesTheBaseOfEachPullRequestOnIt(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), stepEngine(nil)
	var reads []string
	engine.cfg.ReadBaseMergeStates = func(_, base string, owed []BaseRead) {
		for _, read := range owed {
			reads = append(reads, base+": "+prName(read.Repo, read.Number))
		}
	}
	var told []string
	engine.cfg.BasePushed = func(repo, branch, before, after string) {
		told = append(told, repo+" "+branch+" "+before+".."+after)
	}
	root := stepRoot(t, pool, phase.Implementing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), Base: "main", HeadSHA: "head", Failing: []string{}})
	release := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 7000}
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of sjawhar/legion#7000", apply("linked", linkEvent(t, pool, root.Key, "", 2, release)))
	read := linkRead(root.Key, release.Repo, release.Number, record.PullRequestOpen, "main")
	read.Base = "release/1.0"
	mustSpend(t, "the read of sjawhar/legion#7000", apply("read", read))
	if linked := storedPullRequest(t, pool, release.Repo, release.Number); linked == nil || !linked.Linked || linked.Branch != "main" {
		t.Fatalf("premise: sjawhar/legion#7000 is %+v, want it recorded as linked with its head on main", linked)
	}

	mustSpend(t, "the push onto main", apply("push", intake.Push{Repo: "sjawhar/legion", Branch: "main", Before: read.HeadSHA, After: "main-2",
		Pusher: "someone", Sender: "someone"}))

	if linked := storedPullRequest(t, pool, release.Repo, release.Number); !holdsPush(*linked, read.HeadSHA, "main-2") || linked.BaseMoved != "" {
		t.Fatalf("after the push onto main sjawhar/legion#7000 holds the pushes %+v and its base moved to %q, want the push %s..main-2 held and its base, release/1.0, unmoved",
			linked.Pushes, linked.BaseMoved, read.HeadSHA)
	}
	if own := storedPullRequest(t, pool, "sjawhar/legion", 42); own.BaseMoved != "main-2" {
		t.Fatalf("after the push onto main #42 records its base moved to %q, want main-2: main is #42's base as well as #7000's head", own.BaseMoved)
	}
	if want := []string{"main: sjawhar/legion#42"}; !slices.Equal(reads, want) {
		t.Fatalf("the push onto main asked for the base reads %q, want %q", reads, want)
	}
	pushed := "sjawhar/legion main " + read.HeadSHA + "..main-2"
	if len(told) == 0 || slices.ContainsFunc(told, func(base string) bool { return base != pushed }) {
		t.Fatalf("the push onto main told the base pushes %q, want each told as %q", told, pushed)
	}
}

// A link can name a pull request under a repository's name GitHub renamed with no configured
// rename: LEGION-208 links sjawhar/legion-legacy#7000, from main onto release/1.0, which GitHub
// answers in sjawhar/legion, where LEGION-208's own #42 is open onto main. GitHub sends the push to
// main under sjawhar/legion, and the decoder names it by the link's name with sjawhar/legion as its
// BaseRepo (intake's decodePush). It records the push on sjawhar/legion-legacy#7000, records the
// commit it left main at on #42, which the record holds under the name GitHub pushed to, and asks
// for #42's merge state in the batch of main of sjawhar/legion.
//
// The fault it catches is the base push run under the link's name, under which no pull request on
// main of sjawhar/legion is found, so #42's base stays unmoved and its recorded merge state stands
// after main moved under it.
func TestAPushOfARenamedLinksHeadMovesTheBaseUnderTheRepositoryGitHubPushedTo(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), stepEngine(nil)
	var reads []string
	engine.cfg.ReadBaseMergeStates = func(repo, base string, owed []BaseRead) {
		for _, read := range owed {
			reads = append(reads, repo+" "+base+": "+prName(read.Repo, read.Number))
		}
	}
	root := stepRoot(t, pool, phase.Implementing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), Base: "main", HeadSHA: "head", Failing: []string{}})
	legacy := intake.PullRequestLink{Repo: "sjawhar/legion-legacy", Number: 7000}
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of sjawhar/legion-legacy#7000", apply("linked", linkEvent(t, pool, root.Key, "", 2, legacy)))
	read := linkRead(root.Key, legacy.Repo, legacy.Number, record.PullRequestOpen, "main")
	read.HeadRepo, read.BaseRepo, read.Base = "sjawhar/legion", "sjawhar/legion", "release/1.0"
	mustSpend(t, "the read of sjawhar/legion-legacy#7000", apply("read", read))
	if linked := storedPullRequest(t, pool, legacy.Repo, legacy.Number); linked == nil || !linked.Linked || linked.Branch != "main" {
		t.Fatalf("premise: sjawhar/legion-legacy#7000 is %+v, want it recorded as linked with its head on main", linked)
	}

	mustSpend(t, "the push onto main", apply("push", intake.Push{Repo: legacy.Repo, Branch: "main", BaseRepo: "sjawhar/legion", Before: read.HeadSHA,
		After: "main-2", Pusher: "someone", Sender: "someone"}))

	if linked := storedPullRequest(t, pool, legacy.Repo, legacy.Number); !holdsPush(*linked, read.HeadSHA, "main-2") || linked.BaseMoved != "" {
		t.Fatalf("after the push onto main sjawhar/legion-legacy#7000 holds the pushes %+v and its base moved to %q, want the push %s..main-2 held and its base, release/1.0, unmoved",
			linked.Pushes, linked.BaseMoved, read.HeadSHA)
	}
	if own := storedPullRequest(t, pool, "sjawhar/legion", 42); own.BaseMoved != "main-2" {
		t.Fatalf("after the push onto main #42 records its base moved to %q, want main-2: GitHub pushed main of sjawhar/legion, the repository #42 is recorded in", own.BaseMoved)
	}
	if want := []string{"sjawhar/legion main: sjawhar/legion#42"}; !slices.Equal(reads, want) {
		t.Fatalf("the push onto main asked for the base reads %q, want %q", reads, want)
	}
}
