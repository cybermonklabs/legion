package api

import (
	"errors"
	"maps"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/githubtest"
)

// TestAnUnreadMergeStateReachesTheGetAsReadFailedWithItsWriter: a writer could not read the merge
// state of issue B's merged pull request, so the head row carries no merge commit and the writer
// stored the fact unread with reason read_failed under its own log id (pull_request_merge_unread).
// Each read of B, on a fresh server with the App key, answers k5's pass at M1 unknown for
// read_failed, names a merged pull request on its cause line with the writer's read as
// earlier_log_id, and asks GitHub nothing. It fails where the read answers not_recorded for a fact
// a writer tried and failed to read, or drops the writer's id: a row stored unread with
// read_failed answers read_failed with the writer's read as earlier_log_id, whatever home holds it.
func TestAnUnreadMergeStateReachesTheGetAsReadFailedWithItsWriter(t *testing.T) {
	t.Parallel()
	const writer = "a-writers-merge-state-read-that-failed"
	const number = 51
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	ctx, pool := t.Context(), rig.database.Pool
	if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, time.Now(), "pull_request"); err != nil {
		t.Fatalf("store the default branch of %s: %v", coldRepo, err)
	}
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set merge_commit_sha = '' where repo = lower($1) and number = $2
	`, coldRepo, number); err != nil {
		t.Fatalf("leave %s#%d without the merge commit its writer could not read: %v", coldRepo, number, err)
	}
	unread := delivery.MissingFact{Kind: delivery.FactPullRequest, Repo: coldRepo, Number: number}
	if err := delivery.StoreUnread(ctx, pool, unread, delivery.UnreadReadFailed, writer,
		errors.New("GitHub answered 502 Bad Gateway")); err != nil {
		t.Fatalf("store %s unread: %v", unread, err)
	}
	atM1 := rig.recordKeyless(t, c.b, "k5", c.m1)
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atM1, c.m1, "unknown", "read_failed")
		coldCause(t, read, causeWant{dependency: "a merged pull request",
			fields: map[string]any{"repo": coldRepo, "earlier_log_id": writer}})
	})
}

func TestARefusedMergeStateReachesTheGetWithItsRefusal(t *testing.T) {
	t.Parallel()
	const repair = "the-repair-that-read-the-refused-pull-request"
	const number = 51
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	ctx, pool := t.Context(), rig.database.Pool
	if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, time.Now(), "pull_request"); err != nil {
		t.Fatal(err)
	}
	if _, err := pool.Exec(ctx, `
		update pull_request_heads set merge_commit_sha = '' where repo = lower($1) and number = $2
	`, coldRepo, number); err != nil {
		t.Fatal(err)
	}
	atM1 := rig.recordKeyless(t, c.b, "k5", c.m1)
	rig.github.mu.Lock()
	repo := rig.github.repos[coldRepo]
	repo.pulls = slices.DeleteFunc(repo.pulls, func(pull coldPull) bool { return pull.number == number })
	rig.github.mu.Unlock()
	fact := delivery.MissingFact{Kind: delivery.FactPullRequest, Repo: coldRepo, Number: number}
	if err := delivery.StoreUnread(ctx, pool, fact, delivery.UnreadReadBound, "the-writer", nil); err != nil {
		t.Fatal(err)
	}
	writer := server{deps: rig.server(t, nil).rig.deps}
	if err := writer.factReads().Resolve(delivery.WithReadID(ctx, repair), fact); !errors.Is(err, delivery.ErrFactRefused) {
		t.Fatalf("resolve %s: %v, want a refusal", fact, err)
	}
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atM1, c.m1, "unknown", "pull_request_or_branch_not_found")
		coldCause(t, read, causeWant{dependency: "a merged pull request", errorPart: "GitHub refused",
			fields: map[string]any{"repo": coldRepo, "number": float64(number), "earlier_log_id": repair}})
	})
}

// TestARefusedCompareNamesTheCommitGitHubDoesNotHave: issue B's only merge is #51 at M1, and the
// store holds that main holds X, a commit GitHub does not have, so k5's pass at X rests on whether X
// holds M1. A writer's read sends the compare of X with M1 once; GitHub answers 404, and the read
// places X unknown for commit_not_found. A writer's settle that GitHub refuses the same way stores
// the refusal, and each later read places X unknown for commit_not_found, names the pair with the
// settle's read as earlier_log_id, and sends nothing. It fails where a compare's 404, which GitHub
// also answers for a repository the App can read, is named repository_unreadable.
func TestARefusedCompareNamesTheCommitGitHubDoesNotHave(t *testing.T) {
	t.Parallel()
	const (
		x      = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
		settle = "the-settle-that-github-refused"
	)
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	ctx, pool := t.Context(), rig.database.Pool
	before := time.Now().Add(-time.Hour)
	if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, before, "pull_request"); err != nil {
		t.Fatal(err)
	}
	if err := delivery.RecordCommitOnBranch(ctx, pool, coldRepo, coldBranch, x, true, "", before); err != nil {
		t.Fatal(err)
	}
	atX := rig.recordKeyless(t, c.b, "k5", x)
	read := rig.read(t, rig.server(t, nil), coldRoutes[0].path(c.b), coldWriter, "the writer's read of "+c.b+" before any settle")
	if compares := coldCompares(read.sent); len(compares) != 1 || compares[0].Path != coldComparePath(coldRepo, x, c.m1) {
		t.Errorf("%s sent the compares %s, want the one compare of %s with %s", read.what, coldRequestsText(compares), x, c.m1)
	}
	coldStands(t, read, "k5", atX, x, "unknown", "commit_not_found")
	pair := delivery.MissingFact{Kind: delivery.FactHolds, Repo: coldRepo, Commit: x, Merge: c.m1}
	writer := server{deps: rig.server(t, nil).rig.deps}
	if err := writer.factReads().Resolve(delivery.WithReadID(ctx, settle), pair); !errors.Is(err, delivery.ErrFactRefused) {
		t.Fatalf("resolve %s: %v, want a refusal", pair, err)
	}
	coldReadEach(t, rig, c.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atX, x, "unknown", "commit_not_found")
		coldCause(t, read, causeWant{dependency: "a merge a commit holds", errorPart: "GitHub refused",
			fields: map[string]any{"repo": coldRepo, "commit": x, "merge": c.m1, "earlier_log_id": settle}})
	})
}

// A merge-hold compare GitHub refuses (a 403, a 404 or a 422 "No commit found") reaches the writer
// GET as its refusal, the writer's read stores it, and both GETs then name it and send nothing
// until the default branch moves. GitHub answers that 404 both for a commit it does not have and
// for a repository the App cannot see, so after the 404 alone the GET reads the repository once,
// and its access-log line counts that read as github_repository_probes and not as
// github_comparison_calls: the two add up to its github_calls.
func TestAHoldRefusalOverHTTPIsStoredAndNamedByBothGETs(t *testing.T) {
	const x = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
	const moved = "c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9c9"
	const writerID = "hold-http-refusal"
	for _, tc := range []struct {
		name, want string
		status     int
		probes     int
	}{
		{"403", "repository_unreadable", http.StatusForbidden, 0},
		{"404", "commit_not_found", http.StatusNotFound, 1},
		{"422 no commit", "commit_not_found", http.StatusUnprocessableEntity, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newColdRig(t)
			c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
			ctx, pool := t.Context(), rig.database.Pool
			before := databaseNow(t, pool).Add(-time.Hour)
			if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, before, "pull_request"); err != nil {
				t.Fatal(err)
			}
			if _, _, err := delivery.RecordBranchTip(ctx, pool, coldRepo, coldBranch, c.m1, before); err != nil {
				t.Fatal(err)
			}
			if err := delivery.RecordCommitOnBranch(ctx, pool, coldRepo, coldBranch, x, true, "", before); err != nil {
				t.Fatal(err)
			}
			result := rig.recordKeyless(t, c.b, "k5", x)
			path := coldComparePath(coldRepo, x, c.m1)
			rig.github.mu.Lock()
			rig.github.probePath, rig.github.probeStatus = path, tc.status
			rig.github.mu.Unlock()
			first := rig.read(t, rig.server(t, nil), coldRoutes[0].path(c.b), coldWriter, "writer GET on the hold miss")
			if got := coldCompares(first.sent); len(got) != 1 || got[0].Path != path {
				t.Fatalf("writer GET sent %v, want a single compare of %s", got, path)
			}
			coldStands(t, first, "k5", result, x, "unknown", tc.want)
			if got := coldRepositoryReads(first.sent); got != tc.probes {
				t.Errorf("writer GET read the repository %d times, want %d: %s", got, tc.probes, coldRequestsText(first.sent))
			}
			calls, compared, probes := coldGitHubCalls(t, first)
			if probes != tc.probes || compared+probes != calls {
				t.Errorf("writer GET's access-log line counts github_calls=%d, github_comparison_calls=%d and github_repository_probes=%d; want %d probes, and the comparison calls and the probes adding up to github_calls",
					calls, compared, probes, tc.probes)
			}
			pair := delivery.MissingFact{Kind: delivery.FactHolds, Repo: coldRepo, Commit: x, Merge: c.m1}
			writer := server{deps: rig.server(t, nil).rig.deps}
			mark := rig.github.mark()
			if err := writer.factReads().Resolve(delivery.WithReadID(ctx, writerID), pair); !errors.Is(err, delivery.ErrFactRefused) {
				t.Fatalf("resolve %s: %v, want a refusal", pair, err)
			}
			if got := coldCompares(rig.github.since(mark)); len(got) != 1 || got[0].Path != path {
				t.Fatalf("resolve sent %v, want a single compare of %s", got, path)
			}
			var why, refusal string
			if err := pool.QueryRow(ctx, `select unread_reason, refusal from commit_holds_unread where repo = $1 and commit_sha = $2 and merge_sha = $3`, coldRepo, x, c.m1).Scan(&why, &refusal); err != nil {
				t.Fatal(err)
			}
			if why != "read_refused" || refusal != tc.want {
				t.Fatalf("stored (%q, %q), want (read_refused, %q)", why, refusal, tc.want)
			}
			coldReadEach(t, rig, c.b, func(read coldRead) {
				coldNoSends(t, read)
				coldStands(t, read, "k5", result, x, "unknown", tc.want)
				coldCause(t, read, causeWant{dependency: "a merge a commit holds", fields: map[string]any{"earlier_log_id": writerID, "commit": x, "merge": c.m1}})
			})
			if _, _, err := delivery.RecordBranchTip(ctx, pool, coldRepo, coldBranch, moved, databaseNow(t, pool)); err != nil {
				t.Fatal(err)
			}
			coldReadEach(t, rig, c.b, func(read coldRead) {
				coldNoSends(t, read)
				coldStands(t, read, "k5", result, x, "unknown", "not_recorded")
			})
		})
	}
}

// The GET's own read of a refused merge-hold pair stores the refusal, so a second GET with no event
// or write between them names it and sends no compare.
func TestASecondUnchangedGETDoesNotRepeatARefusedHoldCompare(t *testing.T) {
	const x = "c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8c8"
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	ctx, pool := t.Context(), rig.database.Pool
	before := databaseNow(t, pool).Add(-time.Hour)
	if err := delivery.RecordDefaultBranch(ctx, pool, coldRepo, coldBranch, before, "pull_request"); err != nil {
		t.Fatal(err)
	}
	if err := delivery.RecordCommitOnBranch(ctx, pool, coldRepo, coldBranch, x, true, "", before); err != nil {
		t.Fatal(err)
	}
	result := rig.recordKeyless(t, c.b, "k5", x)
	route, compare := coldRoutes[0].path(c.b), coldComparePath(coldRepo, x, c.m1)
	first := rig.read(t, rig.server(t, nil), route, coldWriter, "first results GET")
	if got := coldCompares(first.sent); len(got) != 1 || got[0].Path != compare {
		t.Fatalf("first GET sent %v, want one compare of %s", got, compare)
	}
	coldStands(t, first, "k5", result, x, "unknown", "commit_not_found")
	second := rig.read(t, rig.server(t, nil), route, coldWriter, "second results GET without any intervening event or write")
	coldStands(t, second, "k5", result, x, "unknown", "commit_not_found")
	coldNoSends(t, second)
	var rows int
	if err := pool.QueryRow(ctx, `select count(*) from commit_holds_unread where repo = $1 and commit_sha = $2 and merge_sha = $3 and unread_reason = 'read_refused'`, coldRepo, x, c.m1).Scan(&rows); err != nil {
		t.Fatal(err)
	}
	if rows != 1 {
		t.Errorf("refused comparison rows after two GETs = %d, want 1", rows)
	}
}

// coldRepositoryReads counts the reads of coldRepo itself (GET /repos/{owner}/{repo}) in requests.
func coldRepositoryReads(requests []githubtest.Request) int {
	return len(slices.DeleteFunc(slices.Clone(requests), func(request githubtest.Request) bool {
		return request.Method != http.MethodGet || request.Path != "/repos/"+coldRepo
	}))
}

// coldGitHubCalls reads the access-log line of read's own request: its github_calls,
// github_comparison_calls and github_repository_probes, each 0 where the line leaves it out.
func coldGitHubCalls(t *testing.T, read coldRead) (calls, compared, probes int) {
	t.Helper()
	for _, line := range read.lines {
		if line["msg"] != accesslog.Message || read.logID == "" || line["log_id"] != read.logID {
			continue
		}
		count := func(field string) int {
			value, _ := line[field].(float64)
			return int(value)
		}
		return count("github_calls"), count("github_comparison_calls"), count("github_repository_probes")
	}
	t.Fatalf("%s: the log holds no request line of the read", read.what)
	return 0, 0, 0
}

// Both results routes' descriptions name each non-CI GitHub read a GET can send: the compare of a
// missing merge-hold pair and, after GitHub's 404 for it, the read of the repository that tells a
// commit GitHub does not have from a repository the App cannot see, with the access-log field that
// counts that read. It fails where a description still calls the compare the only non-CI read.
func TestBothResultsRoutesDescribeTheRepositoryReadAfterACompare404(t *testing.T) {
	t.Parallel()
	descriptions := map[string]string{}
	if route, found := declaredRoute("GET /api/v1/issues/{key}/results"); found {
		descriptions["GET /api/v1/issues/{key}/results"] = route.Description
	}
	for _, row := range (&server{}).routeRows() {
		if row.Method == http.MethodGet && row.Pattern == "/issues/{key}/checks" && row.Versions == onlyV2 {
			descriptions["GET /api/v2/issues/{key}/checks"] = row.Description
		}
	}
	if len(descriptions) != 2 {
		t.Fatalf("found the descriptions of %d results routes, want 2: %v", len(descriptions), slices.Collect(maps.Keys(descriptions)))
	}
	for route, description := range descriptions {
		for _, part := range []string{"GET /repos/{owner}/{repo}", "github_repository_probes", "comparison_budget_spent"} {
			if !strings.Contains(description, part) {
				t.Errorf("the description of %s does not name %q", route, part)
			}
		}
		if strings.Contains(description, "the only non-CI GitHub read:") {
			t.Errorf("the description of %s calls the compare the only non-CI GitHub read", route)
		}
	}
}

// A refusal GitHub gave, of the repository, a pull request or branch, or a commit, leaves a check's
// pass_stands unknown for read_failed on every path that reaches it, as main answers every refusal:
// the live deploy's merge hold, the merge state and comparison of an after_merge or default_branch
// check, and the comparison a before_merge check's subjects rest on. pass_stands' reason is the
// daemon's contract (its ReadsAsReadFailed waits on read_failed and on no empty reason); the
// results read names the refusal itself in the comparison's reason. A before_merge check with no
// head whose discovery GitHub refused carries the refusal as both reason and unread (noHeadBases).
// It fails where a path answers a refusal with no reason or with the refusal's own name. A
// repository the store names unreadable with no writer's read of it (reason alone, a deployment
// with no App key) keeps main's empty reason: no read to wait on.
func TestARefusalAnswersPassStandsReadFailedAsMainDoes(t *testing.T) {
	t.Parallel()
	pass := placedDerived(displaymodel.CheckResult{ID: "pass", CommitSHA: headCommit, Verdict: "pass"})
	subject := []headSubject{{basis: model.CheckBasis{Kind: model.CheckBasisPullRequest, Repo: "acme/widgets", Commit: headCommit}, repo: "acme/widgets"}}
	for _, refusal := range []string{model.ReasonRepositoryUnreadable, model.ReasonPullRequestOrBranchNotFound, model.ReasonCommitNotFound} {
		for name, at := range map[string]struct {
			when     string
			compared comparison
		}{
			"a live deploy whose merge hold GitHub refused":                    {"after_merge", comparison{live: true, deployHolds: model.ResultCommitStands{Answer: model.CommitUnknown, Reason: refusal}}},
			"a live deploy whose merge state GitHub refused":                   {"after_merge", comparison{live: true, mergeUnread: refusal}},
			"a live deploy whose comparison GitHub refused":                    {"after_merge", comparison{live: true, reason: refusal}},
			"an after_merge check whose merge state GitHub refused":            {"after_merge", comparison{mergeUnread: refusal}},
			"a default_branch check whose comparison GitHub refused":           {"default_branch", comparison{reason: refusal}},
			"a before_merge check with no subject whose read GitHub refused":   {"before_merge", comparison{unread: refusal}},
			"a before_merge check with no head whose discovery GitHub refused": {"before_merge", comparison{reason: refusal, unread: refusal}},
			"a before_merge check whose subjects' read GitHub refused":         {"before_merge", comparison{unread: refusal, subjects: subject}},
		} {
			check := displaymodel.CheckBlock{BlockID: "k1", When: at.when, Results: []displaymodel.CheckResult{pass}}
			got := passStandsOf(check, at.compared)
			if got.Answer != model.PassStandsUnknown || got.Reason != model.PassStandsReasonReadFailed {
				t.Errorf("%s (%s): pass_stands %s with reason %q, want unknown for read_failed", name, refusal, got.Answer, got.Reason)
			}
		}
	}
	keyless := displaymodel.CheckBlock{BlockID: "k1", When: "before_merge", Results: []displaymodel.CheckResult{pass}}
	if got := passStandsOf(keyless, comparison{reason: model.ReasonRepositoryUnreadable}); got.Answer != model.PassStandsUnknown || got.Reason != "" {
		t.Errorf("a before_merge check of a repository no writer read: pass_stands %s with reason %q, want unknown with no reason, as main answers it", got.Answer, got.Reason)
	}
}
