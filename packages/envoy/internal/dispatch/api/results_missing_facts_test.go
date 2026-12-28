package api

import (
	"errors"
	"fmt"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

func coldFactsOf(server *coldServer) *ResultsFacts {
	return NewResultsFacts(server.rig.served.deps)
}

func coldMissing(t *testing.T, server *coldServer, issue string, includeUnread bool) []delivery.MissingFact {
	t.Helper()
	facts, err := coldFactsOf(server).Missing(t.Context(), issue, nil, includeUnread)
	if err != nil {
		t.Fatalf("the missing facts of %s: %v", issue, err)
	}
	return facts
}

func holdsFact(facts []delivery.MissingFact, kind delivery.FactKind, commit, branch string) bool {
	return slices.ContainsFunc(facts, func(fact delivery.MissingFact) bool {
		return fact.Kind == kind && strings.EqualFold(fact.Repo, coldRepo) && fact.Commit == commit && fact.Branch == branch
	})
}

func coldOnMain(g *coldGitHub, repo string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	held := g.repos[repo]
	sha := g.commitLocked(repo, 0xd0, held.tip())
	held.main = append(held.main, sha)
	return sha
}

func coldReadEach(t *testing.T, rig *coldRig, issue string, each func(read coldRead)) {
	t.Helper()
	for _, token := range coldTokens {
		for _, route := range coldRoutes {
			each(rig.read(t, rig.server(t, nil), route.path(issue), token.token,
				fmt.Sprintf("the %s read of %s with %s", route.name, issue, token.name)))
		}
	}
}

// TestAStaleBranchNoReadsNotRecordedWithNoSend: issue B's only merge is #51 at M1 and Dispatch
// holds main as the default branch. A writer stored that main does not hold X, compared at main's
// tip of the time; main has moved since, and the store holds the new tip. k5's pass at X is written
// with no App key. Each read of B, on a fresh server with the App key, answers X unknown for
// not_recorded and asks GitHub nothing, and the store-only reader names whether main holds X as the
// missing fact. It fails where the read takes a stored no compared at an old tip as an answer, or
// asks GitHub again.
func TestAStaleBranchNoReadsNotRecordedWithNoSend(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	ctx, pool := t.Context(), rig.database.Pool
	compared := time.Now().Add(-time.Hour)
	if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, compared, "pull_request"); err != nil {
		t.Fatalf("store the default branch of %s: %v", coldRepo, err)
	}
	if _, _, err := delivery.RecordBranchTip(ctx, pool, coldRepo, coldBranch, c.m2, compared); err != nil {
		t.Fatalf("store main's tip %s: %v", c.m2, err)
	}
	x := rig.github.stray(coldRepo)
	if err := delivery.RecordCommitOnBranch(ctx, pool, coldRepo, coldBranch, x, false, c.m2, compared); err != nil {
		t.Fatalf("store that main at %s does not hold %s: %v", c.m2, x, err)
	}
	moved := rig.land(t, c)
	if _, accepted, err := delivery.RecordBranchTip(ctx, pool, coldRepo, coldBranch, moved, time.Now()); err != nil || !accepted {
		t.Fatalf("store main's new tip %s: accepted=%t, %v", moved, accepted, err)
	}
	atX := rig.recordKeyless(t, c.b, "k5", x)
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atX, x, "unknown", "not_recorded")
	})
	if facts := coldMissing(t, rig.server(t, nil), c.b, false); !holdsFact(facts, delivery.FactOnBranch, x, coldBranch) {
		t.Errorf("the missing facts of %s are %v, want whether main holds %s among them", c.b, facts, x)
	}
}

// TestAMissingDefaultBranchReadsNotRecorded: issue B's only merge is #51 at M1, and no event, write
// or fill stored the default branch of its repository. k5's pass at M2 and k6's are written with no
// App key. Each read of B, on a fresh server with the App key, answers k5 and k6 compared with
// nothing for not_recorded, places M2 unknown for not_recorded, gives k5's pass_stands the reason
// not_recorded, names the repository's default branch on the request's cause line, and asks GitHub
// nothing; the store-only reader names the default branch as the missing fact. It fails where the
// read asks GitHub for the repository, or answers read_failed or repository_unreadable for a fact
// nobody stored.
func TestAMissingDefaultBranchReadsNotRecorded(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	atM2 := rig.recordKeyless(t, c.b, "k5", c.m2)
	rig.recordKeyless(t, c.b, "k6", c.m2)
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atM2, c.m2, "unknown", "not_recorded")
		coldPassStands(t, read, "k5", "unknown", "not_recorded")
		for _, block := range []string{"k5", "k6"} {
			if check, held := coldCheckOf(t, read, block); held && check.ComparedNothing != "not_recorded" {
				t.Errorf("%s: %s compared with nothing for %q, want not_recorded", read.what, block, check.ComparedNothing)
			}
		}
		coldCause(t, read, causeWant{dependency: "the repository's default branch", fields: map[string]any{"repo": coldRepo}})
	})
	facts := coldMissing(t, rig.server(t, nil), c.b, false)
	if !slices.ContainsFunc(facts, func(fact delivery.MissingFact) bool {
		return fact.Kind == delivery.FactDefaultBranch && strings.EqualFold(fact.Repo, coldRepo)
	}) {
		t.Errorf("the missing facts of %s are %v, want the default branch of %s among them", c.b, facts, coldRepo)
	}
}

// TestAnUnreadRowReachesTheGetAsReadFailedWithItsWriter: a writer's read of the default branch of
// issue B's repository failed, and it stored the fact unread with reason read_failed under its own
// log id. Each read of B, on a fresh server with the App key, places k5's pass at M2 unknown for
// read_failed, names on its cause line the default branch with the writer's read as
// earlier_log_id, and asks GitHub nothing. The store-only reader lists the fact with its unread rows
// and not without them. It fails where the read reads the unread fact again at GitHub, answers it
// not_recorded, or drops the writer's id.
func TestAnUnreadRowReachesTheGetAsReadFailedWithItsWriter(t *testing.T) {
	t.Parallel()
	const writer = "a-writers-read-that-failed"
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	unread := delivery.MissingFact{Kind: delivery.FactDefaultBranch, Repo: coldRepo}
	if err := delivery.StoreUnread(t.Context(), rig.database.Pool, unread, delivery.UnreadReadFailed, writer,
		errors.New("GitHub answered 502 Bad Gateway")); err != nil {
		t.Fatalf("store %s unread: %v", unread, err)
	}
	atM2 := rig.recordKeyless(t, c.b, "k5", c.m2)
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atM2, c.m2, "unknown", "read_failed")
		coldCause(t, read, causeWant{dependency: "the repository's default branch",
			fields: map[string]any{"repo": coldRepo, "earlier_log_id": writer}})
	})
	server := rig.server(t, nil)
	if facts := coldMissing(t, server, c.b, true); !slices.Contains(facts, unread) {
		t.Errorf("the missing facts of %s with its unread rows are %v, want %s among them", c.b, facts, unread)
	}
	if facts := coldMissing(t, server, c.b, false); slices.Contains(facts, unread) {
		t.Errorf("the missing facts of %s without its unread rows are %v, want no %s", c.b, facts, unread)
	}
}

// TestTheGateReadsTheNewReasonsAsUnread: the merge bot's gate reads a before_merge check at a known
// head whose pass_stands is unknown for not_recorded, or for comparison_budget_spent, as a read
// that did not answer: the issue's results are not read, the check fails, and the gate's cause
// names the result whose place is not known. It fails where the gate counts only read_failed as
// unread, and so reads a not-known answer as a known fail.
func TestTheGateReadsTheNewReasonsAsUnread(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{"not_recorded", "comparison_budget_spent"} {
		check := displaymodel.CheckBlock{
			BlockID: "k1", When: docs.CheckWhenBeforeMerge,
			PassStands: displaymodel.CheckPassStands{Answer: "unknown", Reason: reason},
			Results: []displaymodel.CheckResult{{ID: "r1", Verdict: "pass", CommitSHA: strings.Repeat("ab", 20),
				CommitStands: &model.ResultCommitStands{Answer: "unknown", Reason: reason}}},
		}
		results, unread := gateResultsOf([]displaymodel.CheckBlock{check}, []string{"k1"}, true, nil)
		if results.Read || !slices.Equal(results.Failing, []string{"k1"}) {
			t.Errorf("%s: the gate read the results read=%t failing=%v, want them not read with k1 failing", reason, results.Read, results.Failing)
		}
		if len(unread) != 1 || unread[0].check != "k1" || !strings.Contains(unread[0].cause(), "result r1") {
			var causes []string
			for _, u := range unread {
				causes = append(causes, u.check+": "+u.cause())
			}
			t.Errorf("%s: the gate's unread checks are %v, want k1 with its result r1 named", reason, causes)
		}
	}
}

type coldSettle struct {
	rig    *coldRig
	server *coldServer
	c      coldCase
}

func newColdSettle(t *testing.T, fixture coldFixture, configure func(*testServerOptions)) coldSettle {
	t.Helper()
	rig := newColdRig(t)
	fixture.rig, fixture.repo = rig, coldRepo
	c := seedColdCase(t, fixture)
	return coldSettle{rig: rig, server: rig.server(t, configure), c: c}
}

func (s coldSettle) settle(t *testing.T, issue string, policy delivery.SettlePolicy, reads *delivery.ReadCap) (delivery.SettleOutcome, []githubtest.Request, error) {
	t.Helper()
	mark := s.rig.github.mark()
	outcome, err := coldFactsOf(s.server).Settle(t.Context(), issue, policy, reads)
	return outcome, s.rig.github.since(mark), err
}

func coldRequestsOf(requests []githubtest.Request, part string) []githubtest.Request {
	var of []githubtest.Request
	for _, request := range requests {
		if strings.Contains(request.Path, part) {
			of = append(of, request)
		}
	}
	return of
}

// TestSettleReadsTheMergeHoldThatAnOnBranchYesExposes: issue B's only merge is #51 at M1, Dispatch
// holds main as the default branch, and k5's pass at X, a later commit of main, is written with no
// App key, so nothing says whether main holds X. Round one of a settle of B reads main's tip and
// finds X there, a yes; that answer exposes the next fact, whether X holds M1, which round two
// reads with one compare. The settle then reports B complete, B misses no fact, and a fresh read
// places X at_basis with no request. It fails at a settle that stops after one round, or that never
// reads the merge hold an on-branch answer exposes.
func TestSettleReadsTheMergeHoldThatAnOnBranchYesExposes(t *testing.T) {
	t.Parallel()
	s := newColdSettle(t, coldFixture{afterMerge: true}, nil)
	if err := delivery.RecordDefaultBranch(t.Context(), s.rig.database.Pool, coldRepo, coldBranch, time.Now(), "pull_request"); err != nil {
		t.Fatalf("store the default branch of %s: %v", coldRepo, err)
	}
	x := coldOnMain(s.rig.github, coldRepo)
	atX := s.rig.recordKeyless(t, s.c.b, "k5", x)
	outcome, sent, err := s.settle(t, s.c.b, delivery.SettlePolicy{FailedBy: "a-settle-of-b", Writer: "test"}, delivery.NewReadCap(0))
	if err != nil {
		t.Fatalf("settle %s: %v", s.c.b, err)
	}
	if outcome.Resolved != 2 || outcome.Unread != 0 || !outcome.Complete {
		t.Errorf("the settle of %s answered %+v, want 2 facts resolved, none unread, complete; it sent %s",
			s.c.b, outcome, coldRequestsText(sent))
	}
	tip, compares := coldRequestsOf(sent, "/git/ref/heads/"+coldBranch), coldCompares(sent)
	want := coldComparePath(coldRepo, x, s.c.m1)
	if len(tip) != 1 || len(compares) != 1 || compares[0].Path != want {
		t.Errorf("the settle sent %s, want one read of main's tip (git/ref/heads/%s) and the one compare %s", coldRequestsText(sent), coldBranch, want)
	}
	if facts := coldMissing(t, s.server, s.c.b, true); len(facts) != 0 {
		t.Errorf("after the settle %s misses %v, want no fact", s.c.b, facts)
	}
	read := s.rig.read(t, s.rig.server(t, nil), coldRoutes[0].path(s.c.b), coldReader, "the read of "+s.c.b+" after its settle")
	coldNoSends(t, read)
	coldStands(t, read, "k5", atX, x, "at_basis", "")
}

// TestAHoldsRefusalIsMissingAgainOnceTheDefaultBranchMoves: issue B's only merge is #51 at M1, and
// the store holds that main holds X, a commit GitHub does not have, so the answer rests on whether
// X holds M1. GitHub refuses that compare (404) and the refusal is stored, so the store-only reader
// does not name the pair missing, also after a new tip of another branch. Once main records a tip
// observed after the refusal, the pair is missing again, so a writer's settle reads it; a second
// refusal is stored and the pair is not missing until main moves again. It fails where a refusal
// of two fixed commits is final, or where any branch's move reopens it.
func TestAHoldsRefusalIsMissingAgainOnceTheDefaultBranchMoves(t *testing.T) {
	t.Parallel()
	const (
		x       = "c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5c5"
		moved   = "c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6c6"
		feature = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"
	)
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	ctx, pool := t.Context(), rig.database.Pool
	before := time.Now().Add(-time.Hour)
	if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, before, "pull_request"); err != nil {
		t.Fatalf("store the default branch of %s: %v", coldRepo, err)
	}
	if _, _, err := delivery.RecordBranchTip(ctx, pool, coldRepo, coldBranch, c.m1, before); err != nil {
		t.Fatalf("store main's tip %s: %v", c.m1, err)
	}
	if err := delivery.RecordCommitOnBranch(ctx, pool, coldRepo, coldBranch, x, true, "", before); err != nil {
		t.Fatalf("store that main holds %s: %v", x, err)
	}
	rig.recordKeyless(t, c.b, "k5", x)
	pair := delivery.MissingFact{Kind: delivery.FactHolds, Repo: coldRepo, Commit: x, Merge: c.m1}
	missesPair := func(includeUnread bool) bool {
		return slices.ContainsFunc(coldMissing(t, rig.server(t, nil), c.b, includeUnread), func(fact delivery.MissingFact) bool {
			return fact.Kind == pair.Kind && strings.EqualFold(fact.Repo, pair.Repo) && fact.Commit == pair.Commit && fact.Merge == pair.Merge
		})
	}
	if !missesPair(false) {
		t.Fatalf("before any read %s does not miss %s", c.b, pair)
	}
	writer := server{deps: rig.server(t, nil).rig.deps}
	refuse := func(what string) {
		t.Helper()
		if err := writer.factReads().Resolve(delivery.WithReadID(ctx, what), pair); !errors.Is(err, delivery.ErrFactRefused) {
			t.Fatalf("%s of %s: %v, want a refusal", what, pair, err)
		}
	}
	refuse("the first read")
	if missesPair(true) {
		t.Fatalf("after GitHub refused it, %s misses %s, want a stored refusal", c.b, pair)
	}
	if _, _, err := delivery.RecordBranchTip(ctx, pool, coldRepo, "feature", feature, databaseNow(t, pool)); err != nil {
		t.Fatalf("store a new tip of another branch: %v", err)
	}
	if missesPair(true) {
		t.Fatalf("after another branch moved, %s misses %s, want the refusal to stand", c.b, pair)
	}
	if _, _, err := delivery.RecordBranchTip(ctx, pool, coldRepo, coldBranch, moved, databaseNow(t, pool)); err != nil {
		t.Fatalf("store main's new tip: %v", err)
	}
	if !missesPair(false) {
		t.Fatalf("after main moved, %s does not miss %s, want it read again", c.b, pair)
	}
	refuse("the read after main moved")
	if missesPair(true) {
		t.Errorf("after GitHub refused it again, %s misses %s, want the new refusal to stand", c.b, pair)
	}
}

type coldChainStep struct {
	number      int
	head, merge string
	headRef     string
	baseRef     string
	at          time.Time
}

func coldLandingChain(t *testing.T, rig *coldRig, issue, credited string, landings int) []coldChainStep {
	t.Helper()
	g := rig.github
	g.mu.Lock()
	held := g.repos[coldRepo]
	root := held.tip()
	steps := make([]coldChainStep, 0, landings+1)
	head := g.commitLocked(coldRepo, 0xa1, root)
	steps = append(steps, coldChainStep{number: 61, head: head, merge: g.commitLocked(coldRepo, 0xb0, root, head),
		headRef: "legion/" + issue, baseRef: "b1", at: coldMergedAt.Add(10 * time.Minute)})
	for step := 1; step <= landings; step++ {
		head := g.commitLocked(coldRepo, 0xa2, steps[step-1].merge)
		base, parent := fmt.Sprintf("b%d", step+1), root
		if step == landings {
			base, parent = coldBranch, held.tip()
		}
		merge := g.commitLocked(coldRepo, 0xb1, parent, head)
		if step == landings {
			held.main = append(held.main, merge)
		}
		steps = append(steps, coldChainStep{number: 70 + step, head: head, merge: merge, headRef: fmt.Sprintf("b%d", step),
			baseRef: base, at: coldMergedAt.Add(time.Duration(10+step) * time.Minute)})
	}
	g.mu.Unlock()
	read := time.Now()
	for index, step := range steps {
		owner := credited
		if index == 0 {
			owner = issue
		}
		at := step.at
		row := delivery.PullRequestHead{
			Repo: coldRepo, Number: step.number, HeadSHA: step.head, HeadRef: step.headRef, BaseRef: step.baseRef,
			State: "merged", IssueKey: &owner, AttributionSource: "branch", AttributionComplete: true,
			Title: owner + ": a landing", URL: fmt.Sprintf("https://github.com/%s/pull/%d", coldRepo, step.number),
			EventAt: &at, CheckedAt: &read, MergeCommitSHA: step.merge, MergedAt: &at,
		}
		if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, row); err != nil {
			t.Fatalf("store %s#%d into %s: %v", coldRepo, step.number, step.baseRef, err)
		}
	}
	return steps
}

// TestSettleStopsAtEightRounds: issue B's only merge, #61, went into branch b1, and b1 reached main
// through eight landings, b1 into b2 and so on, b8 into main. Whether each landing holds the merge
// before it is stored nowhere, and each answer exposes the next landing's, so each round of a
// settle of B learns exactly one: one compare a round. Round one also reads main's tip, which is X,
// the commit of k5's pass, so whether main holds X is settled there with no compare. The settle
// stops after eight rounds with facts still missing and reports B incomplete, nine facts resolved,
// having sent exactly the eight compares. It fails at a settle with no bound on its rounds, or one
// that stops before eight.
func TestSettleStopsAtEightRounds(t *testing.T) {
	t.Parallel()
	s := newColdSettle(t, coldFixture{}, nil)
	b := s.rig.issue(t, coldRepo, "Work that reaches main through eight landings", afterMergeChecks)
	credited := s.rig.issue(t, coldRepo, "The landings' own work", coldCreditedChecks)
	if err := delivery.RecordDefaultBranch(t.Context(), s.rig.database.Pool, coldRepo, coldBranch, time.Now(), "pull_request"); err != nil {
		t.Fatalf("store the default branch of %s: %v", coldRepo, err)
	}
	const landings = 8
	steps := coldLandingChain(t, s.rig, b, credited, landings)
	s.rig.recordKeyless(t, b, "k5", coldOnMain(s.rig.github, coldRepo))
	outcome, sent, err := s.settle(t, b, delivery.SettlePolicy{FailedBy: "a-settle-of-the-chain", Writer: "test"}, delivery.NewReadCap(0))
	if err != nil {
		t.Fatalf("settle %s: %v", b, err)
	}
	if outcome.Resolved != landings+1 || outcome.Complete {
		t.Errorf("the settle of %s answered %+v, want %d facts resolved and not complete", b, outcome, landings+1)
	}
	compares := coldCompares(sent)
	var want []string
	for step := 1; step <= landings; step++ {
		want = append(want, coldComparePath(coldRepo, steps[step].head, steps[step-1].merge))
	}
	var got []string
	for _, compare := range compares {
		got = append(got, compare.Path)
	}
	if !slices.Equal(got, want) {
		t.Errorf("the settle sent the compares %v, want one a round, in order: %v", got, want)
	}
	if facts := coldMissing(t, s.server, b, true); len(facts) == 0 {
		t.Errorf("after eight rounds %s misses no fact, want facts still missing past the bound", b)
	}
}

// TestSettleStoresTheFactsPastItsReadsUnread: issue A's k1 holds passes at five commits no stored
// pull request heads and no write covered, written with no App key, so a settle of A finds five
// commits' pull requests missing in one round. With a cap of two reads it reads two, at one
// request each, and stores the other three unread with reason read_bound under the settle's id,
// answers 2 resolved, 3 unread and not complete. The store then holds two commits read and three
// unread past the bound; a fresh read, with no request, places each of the five unknown for
// not_recorded, since an unread commit's pull requests could add a head of A, and names each of the
// three on its cause line with the settle's id. It fails at a settle that reads past its cap, stores
// nothing for the facts past it, or stores them read_failed.
func TestSettleStoresTheFactsPastItsReadsUnread(t *testing.T) {
	t.Parallel()
	const settler = "a-settle-capped-at-two"
	s := newColdSettle(t, coldFixture{openHead: true}, nil)
	ids := map[string]string{}
	for range 5 {
		commit := s.rig.github.stray(coldRepo)
		ids[commit] = s.rig.recordKeyless(t, s.c.a, "k1", commit)
	}
	outcome, sent, err := s.settle(t, s.c.a, delivery.SettlePolicy{FailedBy: settler, Writer: "test"}, delivery.NewReadCap(2))
	if err != nil {
		t.Fatalf("settle %s: %v", s.c.a, err)
	}
	if outcome.Resolved != 2 || outcome.Unread != 3 || outcome.Complete {
		t.Errorf("the settle of %s answered %+v, want 2 resolved, 3 unread, not complete", s.c.a, outcome)
	}
	if pulls := coldRequestsOf(sent, "/pulls"); len(pulls) != 2 {
		t.Errorf("the settle asked GitHub for %d commits' pull requests, want 2: %s", len(pulls), coldRequestsText(sent))
	}
	var read, bound int
	if err := s.rig.database.Pool.QueryRow(t.Context(), `
		select count(*) filter (where read_at is not null),
			count(*) filter (where unread_reason = 'read_bound' and failed_by = $1 and failure is null)
		from commit_pull_coverage where sha = any($2)
	`, settler, slices.Collect(maps.Keys(ids))).Scan(&read, &bound); err != nil {
		t.Fatalf("count the commits read and stored past the bound: %v", err)
	}
	if read != 2 || bound != 3 {
		t.Errorf("the store holds %d of the five commits' pull requests read and %d stored read_bound by %s, want 2 and 3", read, bound, settler)
	}
	after := s.rig.read(t, s.rig.server(t, nil), coldRoutes[0].path(s.c.a), coldReader, "the read of "+s.c.a+" after its capped settle")
	coldNoSends(t, after)
	named := 0
	for commit, id := range ids {
		coldStands(t, after, "k1", id, commit, "unknown", "not_recorded")
		if len(causeLines(after.lines, after.logID, causeWant{dependency: "a commit's pull requests",
			fields: map[string]any{"repo": coldRepo, "commit": commit, "earlier_log_id": settler}})) > 0 {
			named++
		}
	}
	if named != 3 {
		t.Errorf("%s names %d of the five commits with the settle's id on its cause line, want the 3 stored past the bound", after.what, named)
	}
}

// TestSettleStoresNothingOnASpentPermit: issue A's k1 holds a pass at a commit nobody covered. A
// settle of A whose permit is a send allowance of one send an hour, already spent, gets the
// allowance's refusal from its first read: the error wraps ErrSendAllowanceSpent, GitHub takes no
// request, and no unread row is stored. It fails at a settle that stores a refused permit unread, or
// sends past it.
func TestSettleStoresNothingOnASpentPermit(t *testing.T) {
	t.Parallel()
	s := newColdSettle(t, coldFixture{openHead: true}, nil)
	s.rig.recordKeyless(t, s.c.a, "k1", s.rig.github.stray(coldRepo))
	spent := &delivery.SendAllowance{Pool: s.rig.database.Pool, Name: "a_spent_settle_share", PerHour: 1}
	if err := spent.Permit(t.Context()); err != nil {
		t.Fatalf("spend the share's one send: %v", err)
	}
	_, sent, err := s.settle(t, s.c.a, delivery.SettlePolicy{Permit: spent.Permit, FailedBy: "a-paced-settle", Writer: "test"}, delivery.NewReadCap(0))
	if !errors.Is(err, delivery.ErrSendAllowanceSpent) {
		t.Errorf("the settle of %s on a spent share answered %v, want ErrSendAllowanceSpent", s.c.a, err)
	}
	if len(sent) != 0 {
		t.Errorf("the settle on a spent share sent %s, want nothing", coldRequestsText(sent))
	}
	unread, err := delivery.ListUnreadResultsFacts(t.Context(), s.rig.database.Pool, 100)
	if err != nil {
		t.Fatalf("list the unread facts: %v", err)
	}
	if len(unread) != 0 {
		t.Errorf("the settle on a spent share left %v unread, want nothing stored", unread)
	}
}

func coldFailingGitHub(t *testing.T, g *coldGitHub, failing string) *githubtest.Counter {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", g.installation)
	mux.HandleFunc("GET /app/installations/{id}", g.grant)
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", g.token)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
		if r.PathValue("sha") == failing {
			w.WriteHeader(http.StatusBadGateway)
			fmt.Fprint(w, `{"message":"Bad Gateway"}`)
			return
		}
		g.commitPulls(w, r)
	})
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { coldNotFound(w) })
	return githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
}

// TestSettleIsNotCompleteWhenAReadFailed: issue A's k1 holds a pass at a commit nobody covered, and
// GitHub answers its pull requests 502. A settle of A stores the fact unread with reason
// read_failed under the settle's id and answers 1 unread and not complete; a fresh read places the
// commit unknown for read_failed with the settle's read as earlier_log_id. It fails at a settle that
// reports an issue complete with a read that failed, or stores nothing for it.
func TestSettleIsNotCompleteWhenAReadFailed(t *testing.T) {
	t.Parallel()
	const settler = "a-settle-whose-read-failed"
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, openHead: true})
	commit := rig.github.stray(coldRepo)
	result := rig.recordKeyless(t, c.a, "k1", commit)
	failing := coldFailingGitHub(t, rig.github, commit)
	server := rig.server(t, func(options *testServerOptions) { options.githubAPIBase = failing.URL() })
	outcome, err := coldFactsOf(server).Settle(t.Context(), c.a, delivery.SettlePolicy{FailedBy: settler, Writer: "test"}, delivery.NewReadCap(0))
	if err != nil {
		t.Fatalf("settle %s: %v", c.a, err)
	}
	if outcome.Unread != 1 || outcome.Resolved != 0 || outcome.Complete {
		t.Errorf("the settle of %s answered %+v, want 1 unread, none resolved, not complete", c.a, outcome)
	}
	if pulls := coldRequestsOf(failing.Requests(), "/commits/"+commit+"/pulls"); len(pulls) == 0 {
		t.Errorf("the settle never asked for the pull requests of %s: %s", commit, coldRequestsText(failing.Requests()))
	}
	var reason, by string
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(unread_reason, ''), coalesce(failed_by, '') from commit_pull_coverage where repo = lower($1) and sha = $2
	`, coldRepo, commit).Scan(&reason, &by); err != nil {
		t.Fatalf("read the coverage of %s: %v", commit, err)
	}
	if reason != "read_failed" || by != settler {
		t.Errorf("the coverage of %s is unread for %q by %q, want read_failed by %s", commit, reason, by, settler)
	}
	read := rig.read(t, rig.server(t, nil), coldRoutes[0].path(c.a), coldReader, "the read of "+c.a+" after its failed settle")
	coldNoSends(t, read)
	coldStands(t, read, "k1", result, commit, "unknown", "read_failed")
	coldCause(t, read, causeWant{dependency: "a commit's pull requests",
		fields: map[string]any{"repo": coldRepo, "commit": commit, "earlier_log_id": settler}})
}

// A branch GitHub says it does not have, of a repository with no stored tip of it, is read once:
// a second settle with no event or tip between them holds the refusal and sends no read.
func TestASecondSettleDoesNotRepeatABranchRefusalWithNoStoredTip(t *testing.T) {
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	ctx, pool := t.Context(), rig.database.Pool
	if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, databaseNow(t, pool), "pull_request"); err != nil {
		t.Fatal(err)
	}
	x := rig.github.stray(coldRepo)
	rig.recordKeyless(t, c.b, "k5", x)
	var tips int
	if err := pool.QueryRow(ctx, `select count(*) from branch_tips where repo = $1 and branch = $2`, coldRepo, coldBranch).Scan(&tips); err != nil {
		t.Fatal(err)
	}
	if tips != 0 {
		t.Fatalf("fixture already recorded %d tips of %s; this case needs no tip", tips, coldBranch)
	}
	path := "/repos/" + coldRepo + "/git/ref/heads/" + coldBranch
	rig.github.mu.Lock()
	rig.github.probePath = path
	rig.github.mu.Unlock()
	facts := coldFactsOf(rig.server(t, nil))
	settle := func(want int) {
		t.Helper()
		mark := rig.github.mark()
		if _, err := facts.Settle(ctx, c.b, delivery.SettlePolicy{FailedBy: "settle-no-tip"}, delivery.NewReadCap(20)); err != nil {
			t.Fatal(err)
		}
		got := 0
		for _, request := range rig.github.since(mark) {
			if request.Method == http.MethodGet && request.Path == path {
				got++
			}
		}
		if got != want {
			t.Errorf("GET %s sent %d times in one settle, want %d", path, got, want)
		}
	}
	settle(1)
	var unread, reason string
	if err := pool.QueryRow(ctx, `select unread_reason, refusal from branch_commit_reads where repo = $1 and branch = $2 and sha = $3`, coldRepo, coldBranch, x).Scan(&unread, &reason); err != nil {
		t.Fatal(err)
	}
	if unread != "read_refused" || reason != "pull_request_or_branch_not_found" {
		t.Fatalf("stored (%q, %q), want a refused branch read", unread, reason)
	}
	settle(0)
}
