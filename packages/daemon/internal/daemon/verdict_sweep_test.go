package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"math"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/verdict"
)

// sweptPull is one open pull request of acme/widgets as GitHub's GraphQL API lists it to the
// writers' sweep: its number, head branch and head commit, whether its head is a fork's
// (isCrossRepository), and every review of it, oldest first.
type sweptPull struct {
	number  int
	ref     string
	head    string
	fork    bool
	reviews []sweptReview
}

// sweptReview is one review of a pull request: GitHub's id, which orders an author's reviews, the
// author's login as REST spells it (a bot's ends in [bot], which GraphQL leaves off and marks by
// its type), GraphQL's state (APPROVED, CHANGES_REQUESTED, COMMENTED, or DISMISSED for an approval
// or a request for changes GitHub dismissed) and the body.
type sweptReview struct {
	id     int64
	author string
	state  string
	body   string
}

// latestOpinionated is each author's last approval or request for changes of reviews, as GitHub's
// latestOpinionatedReviews lists them: an author whose last such review GitHub dismissed is not
// listed at all (grafana/grafana#139020 read 2026-11-30: an author's approval and its dismissal
// after it, and no row of that author's).
func latestOpinionated(reviews []sweptReview) []sweptReview {
	var latest []sweptReview
	for _, review := range reviews {
		if review.state != "APPROVED" && review.state != "CHANGES_REQUESTED" && review.state != "DISMISSED" {
			continue
		}
		if at := slices.IndexFunc(latest, func(kept sweptReview) bool { return kept.author == review.author }); at >= 0 {
			latest[at] = review
		} else {
			latest = append(latest, review)
		}
	}
	return slices.DeleteFunc(latest, func(review sweptReview) bool { return review.state == "DISMISSED" })
}

// dismissedOf is the id of each review of reviews GitHub dismissed, as the sweep's query lists
// them (reviews(states:DISMISSED)).
func dismissedOf(reviews []sweptReview) []map[string]any {
	dismissed := []map[string]any{}
	for _, review := range reviews {
		if review.state == "DISMISSED" {
			dismissed = append(dismissed, map[string]any{"fullDatabaseId": strconv.FormatInt(review.id, 10)})
		}
	}
	return dismissed
}

// sweepGitHub is verdictGitHub with what the writers' sweep reads besides: the open pull requests of
// acme/widgets through the GraphQL API, perPage pull requests to a page (one where it is 0, so the
// sweep must follow the pages), with each author's last opinionated review where the query asks for
// them and each head's legion-verdict runs of the App and its newest legion-verdict status, from the
// runs and statuses verdictGitHub holds; the open pull requests at a commit, from the same list (GET
// /commits/{sha}/pulls); the entries of acme/widgets' merge queue through the GraphQL API,
// queuePerPage to a page (all of them where it is 0), each with its group commit, "" for an entry
// not grouped yet, and its pull request; and the repository's gh-readonly-queue/ branches, each
// naming a commit (refs). lists counts the GraphQL pages of open pull requests read. refuse names a
// field of each head commit, checkSuites or status, that GitHub answers null, with an error naming
// each, as GitHub answers a field a token may not read; refuseNumber, where it is not 0, is the one
// pull request whose head it refuses. morePages names, for a head, the connection of its checks,
// checkSuites or checkRuns, that GitHub answers with another page after it. nullNumber, where it is
// not 0, is the one pull request GitHub answers as a null node, and nullNodes has GitHub answer the
// nodes of each page null, each with an error naming it, as GitHub nulls a node or a list when a
// field in it that may not be null fails. gadgets is the open pull requests of beta/gadgets, a
// repository of another owner, listed the same way, whose merge queue holds no entry.
type sweepGitHub struct {
	*verdictGitHub
	open         []sweptPull
	gadgets      []sweptPull
	queue        []fakeEntry
	queuePerPage int
	refs         map[string]string
	lists        int
	perPage      int
	refuse       string
	refuseNumber int
	morePages    map[string]string
	nullNumber   int
	nullNodes    bool
}

// fakeEntry is one entry of a fake merge queue: its pull request and its group's commit, "" for an
// entry the queue has not grouped yet.
type fakeEntry struct {
	number int
	group  string
}

// serve answers what the sweep reads, and hands every other request to verdicts, the rig's own
// handler.
func (g *sweepGitHub) serve(t *testing.T, verdicts http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			body, err := io.ReadAll(r.Body)
			if err != nil {
				t.Errorf("read the GraphQL query: %v", err)
			}
			r.Body = io.NopCloser(bytes.NewReader(body))
			if bytes.Contains(body, []byte("mergeQueue")) {
				g.listQueue(t, w, r)
			} else {
				g.listOpen(t, w, r)
			}
		case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/repos/acme/widgets/commits/") && strings.HasSuffix(r.URL.Path, "/pulls"):
			commit := strings.TrimSuffix(strings.TrimPrefix(r.URL.Path, "/repos/acme/widgets/commits/"), "/pulls")
			g.mu.Lock()
			defer g.mu.Unlock()
			g.served1(r)
			if g.limited(w, r) {
				return
			}
			var pulls []fakePull
			for _, pull := range g.open {
				pulls = append(pulls, fakePull{number: pull.number, ref: pull.ref, head: pull.head, fork: pull.fork})
			}
			if err := json.NewEncoder(w).Encode(pullsAtCommit(commit, pulls)); err != nil {
				t.Errorf("encode the pull requests at %s: %v", commit, err)
			}
		case r.Method == http.MethodGet && (r.URL.Path == "/repos/acme/widgets/git/matching-refs/heads/gh-readonly-queue/" ||
			r.URL.Path == "/repos/beta/gadgets/git/matching-refs/heads/gh-readonly-queue/"):
			owner, _, _ := strings.Cut(strings.TrimPrefix(r.URL.Path, "/repos/"), "/")
			if r.Header.Get("Authorization") != "Bearer "+readToken(owner) {
				t.Errorf("the gh-readonly-queue/ branches were listed with %q, want the read token", r.Header.Get("Authorization"))
			}
			g.mu.Lock()
			defer g.mu.Unlock()
			g.served1(r)
			if g.limited(w, r) {
				return
			}
			refs := []map[string]any{}
			for ref, commit := range g.refs {
				if owner == "acme" {
					refs = append(refs, map[string]any{"ref": ref, "object": map[string]any{"sha": commit, "type": "commit"}})
				}
			}
			if err := json.NewEncoder(w).Encode(refs); err != nil {
				t.Errorf("encode the refs: %v", err)
			}
		default:
			verdicts(w, r)
		}
	}
}

// listOpen answers the sweep's GraphQL read of the open pull requests of acme/widgets, or of
// beta/gadgets, perPage to a page from the cursor after, as GitHub answers it: a bot's login
// without its [bot], each author's last opinionated review only where the query's reviews variable
// asks for them, and the head commit's checks (headChecks), with the points GitHub charges the
// query (sweepCost).
func (g *sweepGitHub) listOpen(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var sent struct {
		Query     string         `json:"query"`
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
		t.Errorf("decode the GraphQL query: %v", err)
	}
	owner, _ := sent.Variables["owner"].(string)
	open := g.open
	if owner == "beta" && sent.Variables["name"] == "gadgets" {
		open = g.gadgets
	} else if owner != "acme" || sent.Variables["name"] != "widgets" {
		t.Errorf("the GraphQL read names %v, want acme/widgets or beta/gadgets", sent.Variables)
	}
	if r.Header.Get("Authorization") != "Bearer "+readToken(owner) || !strings.Contains(sent.Query, "states:OPEN") {
		t.Errorf("the GraphQL read = %q with %v under %q, want the open pull requests with the read token",
			sent.Query, sent.Variables, r.Header.Get("Authorization"))
	}
	if sent.Variables["app"] != float64(verdictAppNumber) || sent.Variables["check"] != verdict.CheckName {
		t.Errorf("the GraphQL read asks for the runs of App %v named %v, want the implement App's %d named %s",
			sent.Variables["app"], sent.Variables["check"], verdictAppNumber, verdict.CheckName)
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.served1(r)
	if g.limited(w, r) || g.refusedToken(w, r) {
		return
	}
	g.lists++
	perPage := max(g.perPage, 1)
	at := 0
	if after, _ := sent.Variables["after"].(string); after != "" {
		at, _ = strconv.Atoi(after)
	}
	nodes := []any{}
	var refusals []map[string]any
	for i, pull := range open[min(at, len(open)):min(at+perPage, len(open))] {
		commit := g.headChecks(pull.head)
		if g.refuse != "" && (g.refuseNumber == 0 || g.refuseNumber == pull.number) {
			commit[g.refuse] = nil
			refusals = append(refusals, map[string]any{"type": "FORBIDDEN", "message": "Resource not accessible by integration",
				"path": []any{"repository", "pullRequests", "nodes", i, "commits", "nodes", 0, "commit", g.refuse}})
		}
		node := map[string]any{"number": pull.number, "headRefName": pull.ref, "headRefOid": pull.head, "isCrossRepository": pull.fork,
			"updatedAt":        time.Date(2026, 11, 21, 7, 0, 0, 0, time.UTC),
			"dismissedReviews": map[string]any{"nodes": dismissedOf(pull.reviews)},
			"commits":          map[string]any{"nodes": []any{map[string]any{"commit": commit}}}}
		if sent.Variables["reviews"] == true {
			reviews := []map[string]any{}
			for _, review := range latestOpinionated(pull.reviews) {
				author := map[string]any{"__typename": "User", "login": review.author}
				if login, bot := strings.CutSuffix(review.author, "[bot]"); bot {
					author = map[string]any{"__typename": "Bot", "login": login}
				}
				reviews = append(reviews, map[string]any{"fullDatabaseId": strconv.FormatInt(review.id, 10), "author": author, "state": review.state,
					"body": review.body, "submittedAt": time.Date(2026, 11, 21, 7, 0, int(review.id%60), 0, time.UTC)})
			}
			node["latestOpinionatedReviews"] = map[string]any{"nodes": reviews}
		}
		if pull.number == g.nullNumber {
			node = nil
			refusals = append(refusals, map[string]any{"type": "INTERNAL", "message": "Something went wrong while executing your query.",
				"path": []any{"repository", "pullRequests", "nodes", i, "headRefOid"}})
		}
		nodes = append(nodes, node)
	}
	next := at + perPage
	listed := map[string]any{"pageInfo": map[string]any{"hasNextPage": next < len(open), "endCursor": strconv.Itoa(next)}, "nodes": nodes}
	if g.nullNodes {
		listed["nodes"] = nil
		refusals = append(refusals, map[string]any{"type": "INTERNAL", "message": "Something went wrong while executing your query.",
			"path": []any{"repository", "pullRequests", "nodes"}})
	}
	answer := map[string]any{"data": map[string]any{"rateLimit": map[string]any{"cost": sweepCost(sent.Variables["reviews"] == true)},
		"repository": map[string]any{"pullRequests": listed}}}
	if len(refusals) > 0 {
		answer["errors"] = refusals
	}
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		t.Errorf("encode the GraphQL answer: %v", err)
	}
}

// headChecks is head's commit as the sweep's query asks GitHub for it, from what the fake holds:
// its one check suite of the implement App, holding the App's legion-verdict runs there (GitHub
// answers none where the App made no run), and its combined status's legion-verdict context, the
// newest status of that name, with the id of its creator where a bot created it (the query asks for
// a Bot's databaseId alone). A commit no status was posted to has no status at all. g.mu is held.
func (g *sweepGitHub) headChecks(head string) map[string]any {
	runs := []map[string]any{}
	for _, run := range g.runs {
		if run.Head == head && run.Name == verdict.CheckName && run.appID() == verdictAppNumber {
			runs = append(runs, map[string]any{"databaseId": run.ID, "conclusion": strings.ToUpper(run.Conclusion), "title": run.Title, "summary": run.Summary})
		}
	}
	suites := []map[string]any{}
	if len(runs) > 0 {
		suites = append(suites, map[string]any{"checkRuns": map[string]any{"pageInfo": map[string]any{"hasNextPage": g.morePages[head] == "checkRuns"}, "nodes": runs}})
	}
	commit := map[string]any{"oid": head, "checkSuites": map[string]any{"pageInfo": map[string]any{"hasNextPage": g.morePages[head] == "checkSuites"}, "nodes": suites},
		"status": nil}
	var newest *fakeStatus
	for i := range g.statuses {
		if status := g.statuses[i]; status.Head == head {
			commit["status"] = map[string]any{"context": nil}
			if status.Context == verdict.CheckName {
				newest = &g.statuses[i]
			}
		}
	}
	if newest != nil {
		creator := map[string]any{}
		if newest.creatorID() != 0 {
			creator["databaseId"] = newest.creatorID()
		}
		commit["status"] = map[string]any{"context": map[string]any{"id": newest.nodeID(), "state": strings.ToUpper(newest.State), "creator": creator}}
	}
	return commit
}

// sweepCost is the points GitHub charges one query of openPullRequestsQuery, by its documented
// rule ("Calculating a rate limit score", https://docs.github.com/en/graphql/overview/rate-limits-and-query-limits-for-the-graphql-api):
// each connection counts one request for each node its parents' first or last arguments could
// answer, and the sum, divided by 100 and rounded, is the cost, one at least. The pull requests are
// one request; each of them asks for its last commit, its dismissed reviews, and its reviews where
// reviews is set; each commit for its check suites; and each suite for its runs.
func sweepCost(reviews bool) int {
	requests := 1 + sweptPullsPerPage + sweptPullsPerPage + sweptPullsPerPage + sweptPullsPerPage*sweptSuitesPerHead
	if reviews {
		requests += sweptPullsPerPage
	}
	return max(1, int(math.Round(float64(requests)/100)))
}

// sweepRig is a verdictRig whose runtime reads and writes through a sweepGitHub listing open.
type sweepRig struct {
	*verdictRig
	sweep *sweepGitHub
}

// newSweepRig is newVerdictRig with its fake answering what the sweep reads (sweepGitHub), listing
// open as acme/widgets' open pull requests, each of which GitHub also answers by its number (GET
// /pulls/{number}), with the repository its head lives in: a fork's, stranger/widgets, or acme's.
func newSweepRig(t *testing.T, tokens appauth.Tokens, entries []config.VerdictRepository, seed func(*testing.T, *store.Pool), open ...sweptPull) *sweepRig {
	t.Helper()
	var sweep *sweepGitHub
	rig := newVerdictRig(t, tokens, entries, seed, func(github *verdictGitHub, verdicts http.HandlerFunc) http.HandlerFunc {
		sweep = &sweepGitHub{verdictGitHub: github, open: open, refs: map[string]string{}}
		return sweep.serve(t, verdicts)
	})
	rig.github.mu.Lock()
	for _, pull := range open {
		home := "acme/widgets"
		if pull.fork {
			home = "stranger/widgets"
		}
		rig.github.pulls[pull.number] = fmt.Sprintf(`{"number":%d,"state":"open","base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"head":{"ref":%q,"sha":%q,"repo":{"full_name":%q}}}`,
			pull.number, pull.ref, pull.head, home)
	}
	rig.github.mu.Unlock()
	return &sweepRig{verdictRig: rig, sweep: sweep}
}

// swept runs one of the writers' sweep's passes, and waits for every write it queued.
func (rig *sweepRig) swept(t *testing.T) {
	t.Helper()
	rig.w.sweepVerdicts(context.Background())
	rig.written(t)
}

// booted starts the sweep's ticker as the runtime's run starts it, until the test ends.
func (rig *sweepRig) booted(t *testing.T) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	t.Cleanup(cancel)
	go rig.w.tickVerdictSweep(ctx)
}

// foreign adds runs and statuses to what GitHub holds, as another writer of the App left them.
func (rig *sweepRig) foreign(runs []fakeRun, statuses []fakeStatus) {
	rig.github.mu.Lock()
	defer rig.github.mu.Unlock()
	rig.github.runs = append(rig.github.runs, runs...)
	rig.github.statuses = append(rig.github.statuses, statuses...)
}

// queued puts pull request number in the merge queue, in a group whose commit is group ("" for an
// entry not grouped yet), and makes the branch GitHub names a group by:
// gh-readonly-queue/main/pr-<number>-<base sha>.
func (g *sweepGitHub) queued(number int, group string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.queue = append(g.queue, fakeEntry{number: number, group: group})
	if group != "" {
		g.refs["refs/heads/gh-readonly-queue/main/pr-"+strconv.Itoa(number)+"-7f60bbfb57cb2a1d0e9f8a7b6c5d4e3f2a1b0c9d"] = group
	}
}

// listQueue answers the sweep's GraphQL read of acme/widgets' merge queue, queuePerPage entries to
// a page from the cursor after, as GitHub answers it to the read token: each entry's group commit
// (null for an entry not grouped yet) and pull request, with the point GitHub charges the query.
// beta/gadgets' queue holds no entry.
func (g *sweepGitHub) listQueue(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var sent struct {
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&sent); err != nil {
		t.Errorf("decode the GraphQL query: %v", err)
	}
	owner, _ := sent.Variables["owner"].(string)
	if r.Header.Get("Authorization") != "Bearer "+readToken(owner) {
		t.Errorf("the merge queue was read with %q, want the read token", r.Header.Get("Authorization"))
	}
	g.mu.Lock()
	defer g.mu.Unlock()
	g.served1(r)
	if g.limited(w, r) {
		return
	}
	var queue []fakeEntry
	if owner == "acme" {
		queue = g.queue
	}
	perPage := g.queuePerPage
	if perPage == 0 {
		perPage = max(len(queue), 1)
	}
	at := 0
	if after, _ := sent.Variables["after"].(string); after != "" {
		at, _ = strconv.Atoi(after)
	}
	nodes := []map[string]any{}
	for _, entry := range queue[min(at, len(queue)):min(at+perPage, len(queue))] {
		node := map[string]any{"headCommit": nil, "pullRequest": map[string]any{"number": entry.number}}
		if entry.group != "" {
			node["headCommit"] = map[string]any{"oid": entry.group}
		}
		nodes = append(nodes, node)
	}
	next := at + perPage
	answer := map[string]any{"data": map[string]any{"rateLimit": map[string]any{"cost": 1}, "repository": map[string]any{"mergeQueue": map[string]any{
		"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": next < len(queue), "endCursor": strconv.Itoa(next)}, "nodes": nodes}}}}}
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		t.Errorf("encode the merge queue: %v", err)
	}
}

// pages is how many GraphQL pages of open pull requests GitHub answered.
func (g *sweepGitHub) pages() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.lists
}

// recordedAt is the time the seeded rows carry.
var recordedAt = time.Date(2026, 11, 21, 6, 30, 0, 0, time.UTC)

// seedOutside records the outside pull request 90 at out-1, with the CI reviewer's approval at
// out-1 when approved, as webhooks recorded them before the daemon stopped.
func seedOutside(approved bool) func(*testing.T, *store.Pool) {
	return func(t *testing.T, pool *store.Pool) {
		t.Helper()
		inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			if _, err := store.RecordOutsidePullRequestTx(ctx, tx, store.OutsidePullRequest{Repository: widgets, Number: 90, Head: "out-1", RecordedAt: recordedAt}); err != nil || !approved {
				return err
			}
			_, err := store.RecordVerdictReviewTx(ctx, tx, store.VerdictReview{Repository: widgets, Number: 90, GitHubID: 1, Head: "out-1",
				Author: ciReviewer, State: verdict.StateApproved, SubmittedAt: recordedAt, RecordedAt: recordedAt})
			return err
		})
	}
}

// The open pull requests the sweep's rigs list: CAPTURE-1's pull request 86 at code, and the
// outside pull request 90 at out-1.
var (
	openCapture = sweptPull{number: 86, ref: "legion/CAPTURE-1", head: "code"}
	openOutside = sweptPull{number: 90, ref: "feature/faster-builds", head: "out-1"}
)

// ciReviewBody is a CI reviewer's review body, ending with the line that names the head it read.
func ciReviewBody(head string) string {
	return "No blocking findings.\n\n<!-- ci-review-head " + head + " -->\n"
}

// groupConcluded fails the test unless the fake GitHub holds exactly one legion-verdict run on
// group, made by the implement App and concluding want, and the store records that run as the
// daemon's own write.
func groupConcluded(t *testing.T, github *verdictGitHub, pool *store.Pool, group, want string) {
	t.Helper()
	runs := github.legionRuns(group)
	if len(runs) != 1 || runs[0].Conclusion != want || runs[0].App != verdictAppSlug {
		t.Fatalf("legion-verdict runs on %s = %+v, want one of the App's concluding %s", group, runs, want)
	}
	if recorded := verdictWrites(t, pool, group); len(recorded) != 1 || recorded[0].GitHubID != runs[0].ID || string(recorded[0].Conclusion) != want {
		t.Fatalf("the store records %+v on %s, want the run %d concluding %s", recorded, group, runs[0].ID, want)
	}
}

// At boot and every 10 minutes the sweep lists the open pull requests of a verdict
// repository whose entry names a ci_reviewer, with each author's last approval or request for
// changes, and counts the CI reviewer's listed review only where its body's ci-review-head line
// names the pull request's current head: an approval there writes success and a request for
// changes failure, and a comment the CI reviewer left after it hides neither. A listed review
// naming another commit or none writes nothing, and so does a person's listed approval, which
// GitHub lists at the current head whatever head it read. A comment decides nothing.
func TestLegionVerdictSweepCountsTheCIReviewersListedReviewOfTheCurrentHeadAlone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name    string
		reviews []sweptReview
		want    []string
	}{
		{"the CI reviewer's approval naming the current head", []sweptReview{{1, ciReviewer, "APPROVED", ciReviewBody("out-1")}}, []string{"success"}},
		{"the CI reviewer's request for changes naming the current head", []sweptReview{{1, ciReviewer, "CHANGES_REQUESTED", ciReviewBody("out-1")}}, []string{"failure"}},
		{"the CI reviewer's approval, then its comment", []sweptReview{{1, ciReviewer, "APPROVED", ciReviewBody("out-1")}, {3, ciReviewer, "COMMENTED", "One question."}}, []string{"success"}},
		{"the CI reviewer's approval naming another commit", []sweptReview{{1, ciReviewer, "APPROVED", ciReviewBody("out-0")}}, nil},
		{"the CI reviewer's approval naming no commit", []sweptReview{{1, ciReviewer, "APPROVED", "No blocking findings."}}, nil},
		{"the CI reviewer's comment naming the current head", []sweptReview{{1, ciReviewer, "COMMENTED", ciReviewBody("out-1")}}, nil},
		{"a person's listed approval", []sweptReview{{2, "a-writer", "APPROVED", ciReviewBody("out-1")}}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pull := openOutside
			pull.reviews = tc.reviews
			rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded, pull)
			rig.swept(t)
			rig.swept(t)
			var concluded []string
			for _, run := range rig.github.legionRuns("out-1") {
				concluded = append(concluded, run.Conclusion)
			}
			if !slices.Equal(concluded, tc.want) {
				t.Fatalf("legion-verdict on out-1 concluded %v after two sweeps, want %v", concluded, tc.want)
			}
			reviews := verdictReviews(t, rig.pool, 90)
			if tc.want == nil {
				if len(reviews) != 0 {
					t.Fatalf("the reviews recorded of pull request 90 = %+v, want none", reviews)
				}
				return
			}
			if len(reviews) != 1 || reviews[0].Head != "out-1" || reviews[0].Author != ciReviewer || reviews[0].GitHubID != 1 || reviews[0].AuthorCanWrite {
				t.Fatalf("the reviews recorded of pull request 90 after two sweeps = %+v, want the CI reviewer's once, at out-1", reviews)
			}
		})
	}
}

// The sweep reads the open pull requests a page at a time, following GitHub's cursor, and records an
// open pull request no record holds, on a branch that is no issue's, at the head GitHub lists, so
// its write reads nothing more of GitHub; a head that moved since the record's is recorded again.
func TestLegionVerdictSweepRecordsEachOpenOutsidePullRequestAtTheHeadGitHubLists(t *testing.T) {
	t.Parallel()
	moved := sweptPull{number: 92, ref: "feature/faster-tests", head: "out-9"}
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, func(t *testing.T, pool *store.Pool) {
		inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.RecordOutsidePullRequestTx(ctx, tx, store.OutsidePullRequest{Repository: widgets, Number: 92, Head: "out-8", RecordedAt: recordedAt})
			return err
		})
	}, openOutside, moved)
	rig.swept(t)
	if pages := rig.sweep.pages(); pages != 2 {
		t.Fatalf("the sweep read %d pages of open pull requests, want 2: one to a page, following the cursor", pages)
	}
	for number, head := range map[int]string{90: "out-1", 92: "out-9"} {
		var sighted store.OutsidePullRequest
		var found bool
		inStore(t, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			sighted, found, err = store.OutsidePullRequestTx(ctx, tx, widgets, number)
			return err
		})
		if !found || sighted.Head != head {
			t.Fatalf("the outside pull request %d reads %+v (found %v), want it at %s", number, sighted, found, head)
		}
	}
}

// A write that failed - here GitHub's 502 to the create after the CI reviewer's approval - leaves
// the head with a verdict the record holds and no run of this daemon's. The sweep writes it.
func TestLegionVerdictSweepWritesAVerdictAFailedWriteLeftUnwritten(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded, openOutside)
	rig.github.mu.Lock()
	rig.github.failCreates = 1
	rig.github.mu.Unlock()
	rig.apply(t, outsideOpened)
	rig.review(t, outsideReview(1, ciReviewer, "approved"))
	rig.written(t)
	if runs := rig.github.legionRuns("out-1"); len(runs) != 0 {
		t.Fatalf("legion-verdict runs on out-1 = %+v, want none after GitHub failed the create", runs)
	}
	rig.swept(t)
	runs := rig.github.legionRuns("out-1")
	if len(runs) != 1 || runs[0].Conclusion != "success" || runs[0].App != verdictAppSlug {
		t.Fatalf("legion-verdict runs on out-1 after the sweep = %+v, want the daemon's success", runs)
	}
	if recorded := verdictWrites(t, rig.pool, "out-1"); len(recorded) != 1 || recorded[0].GitHubID != runs[0].ID || recorded[0].ForeignID != 0 {
		t.Fatalf("the store records %+v, want the sweep's run %d as the daemon's own", recorded, runs[0].ID)
	}
}

// A sweep queues a write on every open head, and a fact's write queued behind a long batch of them
// is made first: the fact's issue holds its merge-state reads on that write (verdictWriter.await),
// so a write behind the sweep's would hold them for the writer's whole bound. The sweep's writes
// then go on in the order they were queued, and a fact queued while they run goes before the rest.
func TestLegionVerdictAFactsWriteGoesBeforeTheSweepsWrites(t *testing.T) {
	t.Parallel()
	writer := newVerdictWriter([]config.VerdictRepository{widgetsEntry}, verdictAppID, nil, slog.New(slog.DiscardHandler))
	for n := 1; n <= 50; n++ {
		writer.add(verdictTarget{repository: widgets, number: 100 + n, head: fmt.Sprintf("swept-%d", n), overForeign: true})
	}
	writer.add(verdictTarget{issue: "CAPTURE-1", repository: widgets, number: 86, head: "code"})
	var order []string
	take := func() {
		t.Helper()
		target, ok, _ := writer.next(ghrepo.Repository.Owner)
		if !ok {
			t.Fatalf("the writer took nothing after %v", order)
		}
		order = append(order, target.head)
		writer.done(target)
	}
	take()
	take()
	writer.add(verdictTarget{issue: "CAPTURE-2", repository: widgets, number: 87, head: "code-87"})
	take()
	take()
	if want := []string{"code", "swept-1", "code-87", "swept-2"}; !slices.Equal(order, want) {
		t.Fatalf("the writer made its writes in the order %v, want %v: each fact's before the sweep's that wait", order, want)
	}
}

// The sweep writes the daemon's own conclusion over each legion-verdict run and status of the
// implement App at an open head that its record does not hold: a run is updated to failure where no
// verdict stands and to success where the head's verdict stands, with no run of its own beside it; a
// status the App's bot created gets a newer status of the daemon's own with that state. Each such
// write is in the record and in a legion_verdict_write line naming the foreign id. A run the record
// holds is left as it is where it shows the head's conclusion and output, and gets the head's
// output again where it does not; a run or a status another account made is left as it is. The
// same holds on a merge group's commit, and on a legion/<KEY> head of another project's issue,
// where this daemon holds no step of that issue, so no verdict stands.
func TestTheSweepWritesOverAForeignLegionVerdict(t *testing.T) {
	t.Parallel()
	foreignWrite := func(t *testing.T, rig *sweepRig, head string, kind store.VerdictWriteKind, foreign int64, conclusion string) {
		t.Helper()
		recorded := verdictWrites(t, rig.pool, head)
		if len(recorded) != 1 || recorded[0].Kind != kind || recorded[0].ForeignID != foreign || string(recorded[0].Conclusion) != conclusion {
			t.Fatalf("the store records %+v on %s, want one %s written over %d, concluding %s", recorded, head, kind, foreign, conclusion)
		}
		lines := rig.writeLines(t)
		if len(lines) != 1 || lines[0]["head"] != head || lines[0]["foreign_id"] != float64(foreign) || lines[0]["kind"] != string(kind) ||
			lines[0]["conclusion"] != conclusion {
			t.Fatalf("legion_verdict_write lines = %v, want one naming %s and the foreign id %d", lines, head, foreign)
		}
	}
	t.Run("a run at a head no verdict stands at turns to failure", func(t *testing.T) {
		rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(false), openOutside)
		rig.foreign([]fakeRun{
			{ID: 500, Head: "out-1", Name: verdict.CheckName, Conclusion: "success", App: verdictAppSlug},
			{ID: 501, Head: "out-1", Name: verdict.CheckName, Conclusion: "success", App: "github-actions"},
		}, nil)
		rig.swept(t)
		runs := rig.github.legionRuns("out-1")
		if len(runs) != 2 || runs[0].ID != 500 || runs[0].Conclusion != "failure" || runs[1].ID != 501 || runs[1].Conclusion != "success" {
			t.Fatalf("legion-verdict runs on out-1 = %+v, want the App's run 500 at failure, another App's left alone, and no new run", runs)
		}
		foreignWrite(t, rig, "out-1", store.VerdictWriteCheckRun, 500, "failure")
	})
	t.Run("a run at a head the verdict stands at turns to success", func(t *testing.T) {
		rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(true), openOutside)
		rig.foreign([]fakeRun{{ID: 500, Head: "out-1", Name: verdict.CheckName, Conclusion: "failure", App: verdictAppSlug}}, nil)
		rig.swept(t)
		if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].ID != 500 || runs[0].Conclusion != "success" {
			t.Fatalf("legion-verdict runs on out-1 = %+v, want the App's run 500 at success and no run beside it", runs)
		}
		foreignWrite(t, rig, "out-1", store.VerdictWriteCheckRun, 500, "success")
	})
	t.Run("a status of the App's bot gets a newer status of the daemon's own", func(t *testing.T) {
		rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(false), openOutside)
		rig.foreign(nil, []fakeStatus{
			{ID: 600, Head: "out-1", Context: verdict.CheckName, State: "success", Creator: verdictAppLogin},
			{ID: 601, Head: "out-1", Context: verdict.CheckName, State: "success", Creator: "a-writer"},
		})
		rig.swept(t)
		rig.github.mu.Lock()
		statuses := slices.Clone(rig.github.statuses)
		rig.github.mu.Unlock()
		if len(statuses) != 3 || statuses[2].State != "failure" || statuses[2].Creator != verdictAppLogin || statuses[2].Context != verdict.CheckName {
			t.Fatalf("statuses on out-1 = %+v, want a newer legion-verdict status of the daemon's own at failure over the App's, and the person's left alone", statuses)
		}
		foreignWrite(t, rig, "out-1", store.VerdictWriteStatus, 600, "failure")
	})
	ownRun := func(t *testing.T, pool *store.Pool) {
		t.Helper()
		seedOutside(true)(t, pool)
		inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.RecordVerdictWriteTx(ctx, tx, store.VerdictWrite{Repository: widgets, Head: "out-1", Kind: store.VerdictWriteCheckRun,
				GitHubID: 700, Conclusion: store.VerdictConclusionSuccess, WrittenAt: recordedAt})
			return err
		})
	}
	t.Run("a run the record holds is left as it is", func(t *testing.T) {
		rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, ownRun, openOutside)
		rig.foreign([]fakeRun{{ID: 700, Head: "out-1", Name: verdict.CheckName, Conclusion: "success", App: verdictAppSlug,
			Title: "legion-verdict: success", Summary: "The Legion daemon wrote this from the verdicts it records at this outside head."}}, nil)
		rig.swept(t)
		if writes := rig.github.recorded(); len(writes) != 0 {
			t.Fatalf("writes = %+v, want none over the run the record holds", writes)
		}
	})
	t.Run("a run the record holds with another output gets the head's output again", func(t *testing.T) {
		rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, ownRun, openOutside)
		rig.foreign([]fakeRun{{ID: 700, Head: "out-1", Name: verdict.CheckName, Conclusion: "success", App: verdictAppSlug,
			Title: "legion-verdict: success", Summary: "Something else."}}, nil)
		rig.swept(t)
		runs := rig.github.legionRuns("out-1")
		if len(runs) != 1 || runs[0].Conclusion != "success" || runs[0].Title != "legion-verdict: success" ||
			runs[0].Summary != "The Legion daemon wrote this from the verdicts it records at this outside head." {
			t.Fatalf("legion-verdict runs on out-1 = %+v, want run 700 at success with the output of a success", runs)
		}
	})
	t.Run("a run on a merge group's commit turns to the group's conclusion", func(t *testing.T) {
		rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(false), openOutside)
		rig.sweep.queued(90, "group-90")
		rig.foreign([]fakeRun{{ID: 800, Head: "group-90", Name: verdict.CheckName, Conclusion: "success", App: verdictAppSlug}}, nil)
		rig.swept(t)
		if runs := rig.github.legionRuns("group-90"); len(runs) != 1 || runs[0].ID != 800 || runs[0].Conclusion != "failure" {
			t.Fatalf("legion-verdict runs on group-90 = %+v, want the App's run 800 at failure, since no verdict stands at pull request 90's head", runs)
		}
		foreignWrite(t, rig, "group-90", store.VerdictWriteCheckRun, 800, "failure")
	})
	t.Run("a run on another project's issue head turns to failure", func(t *testing.T) {
		rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded,
			sweptPull{number: 91, ref: "legion/OTHER-1", head: "other-1"})
		rig.foreign([]fakeRun{{ID: 900, Head: "other-1", Name: verdict.CheckName, Conclusion: "success", App: verdictAppSlug}}, nil)
		rig.swept(t)
		if runs := rig.github.legionRuns("other-1"); len(runs) != 1 || runs[0].ID != 900 || runs[0].Conclusion != "failure" {
			t.Fatalf("legion-verdict runs on other-1 = %+v, want the App's run 900 at failure, since no verdict stands on another project's issue head", runs)
		}
		foreignWrite(t, rig, "other-1", store.VerdictWriteCheckRun, 900, "failure")
	})
}

// The sweep compares each run of the App, as GitHub shows it now, with what the head should
// show, the runs its record holds included, and updates the run where the two differ. A token of
// the App that turns a run back to success, on a head where no verdict stands, sees it turned to
// failure again at the next sweep: a run the sweep once wrote failure over, at an outside head, and
// the daemon's own run, which it wrote success on and then failure, at a Legion head. Once GitHub
// shows the run at failure, the next sweep writes nothing more.
func TestTheSweepWritesOverARecordedRunAnotherTokenTurnedBack(t *testing.T) {
	t.Parallel()
	recorded := func(id int64, foreign int64, conclusions ...store.VerdictConclusion) func(string) func(*testing.T, *store.Pool) {
		return func(head string) func(*testing.T, *store.Pool) {
			return func(t *testing.T, pool *store.Pool) {
				t.Helper()
				inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
					for _, conclusion := range conclusions {
						if _, err := store.RecordVerdictWriteTx(ctx, tx, store.VerdictWrite{Repository: widgets, Head: head, Kind: store.VerdictWriteCheckRun,
							GitHubID: id, Conclusion: conclusion, ForeignID: foreign, WrittenAt: recordedAt}); err != nil {
							return err
						}
					}
					return nil
				})
			}
		}
	}
	for _, tc := range []struct {
		name   string
		seed   func(*testing.T, *store.Pool)
		writes func(string) func(*testing.T, *store.Pool)
		open   sweptPull
		id     int64
	}{
		{"a run the sweep wrote failure over, at an outside head", seedOutside(false), recorded(500, 500, store.VerdictConclusionFailure), openOutside, 500},
		{"the daemon's own run, at a Legion head", captureInReview,
			recorded(900, 0, store.VerdictConclusionSuccess, store.VerdictConclusionFailure), openCapture, 900},
	} {
		t.Run(tc.name, func(t *testing.T) {
			head := tc.open.head
			rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, func(t *testing.T, pool *store.Pool) {
				tc.seed(t, pool)
				tc.writes(head)(t, pool)
			}, tc.open)
			rig.foreign([]fakeRun{{ID: tc.id, Head: head, Name: verdict.CheckName, Conclusion: "success", App: verdictAppSlug}}, nil)
			rig.swept(t)
			if runs := rig.github.legionRuns(head); len(runs) != 1 || runs[0].ID != tc.id || runs[0].Conclusion != "failure" {
				t.Fatalf("legion-verdict runs on %s = %+v, want run %d turned back to failure, and no run beside it", head, runs, tc.id)
			}
			writes := verdictWrites(t, rig.pool, head)
			if last := writes[len(writes)-1]; last.GitHubID != tc.id || last.Conclusion != store.VerdictConclusionFailure || last.ForeignID != 0 {
				t.Fatalf("the store records %+v on %s, want run %d written at failure last, as a run of its own", writes, head, tc.id)
			}
			if lines := rig.writeLines(t); len(lines) != 1 || lines[0]["id"] != float64(tc.id) || lines[0]["conclusion"] != "failure" {
				t.Fatalf("legion_verdict_write lines = %v, want one naming run %d at failure", lines, tc.id)
			}
			made := rig.github.recorded()
			rig.swept(t)
			if again := rig.github.recorded(); len(again) != len(made) {
				t.Fatalf("the next sweep wrote %+v, want nothing: GitHub shows run %d at failure", again[len(made):], tc.id)
			}
		})
	}
}

// The sweep reads a listed review's id from fullDatabaseId, the string GitHub's schema gives in
// place of the deprecated databaseId, parsed whole: the CI reviewer's approval whose id is past
// 2^32 is recorded under that id, and writes success.
func TestLegionVerdictSweepReadsAReviewsFullDatabaseID(t *testing.T) {
	t.Parallel()
	pull := openOutside
	pull.reviews = []sweptReview{{6009805204, ciReviewer, "APPROVED", ciReviewBody("out-1")}}
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded, pull)
	rig.swept(t)
	if reviews := verdictReviews(t, rig.pool, 90); len(reviews) != 1 || reviews[0].GitHubID != 6009805204 {
		t.Fatalf("the reviews recorded of pull request 90 = %+v, want the CI reviewer's under GitHub's id 6009805204", reviews)
	}
	if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
		t.Fatalf("legion-verdict runs on out-1 = %+v, want one concluding success", runs)
	}
}

// The sweep reads acme/widgets' merge queue from GitHub and writes
// legion-verdict on each entry's group commit, for that entry's pull request, and on nothing else.
//
// The merge_group event of pull request 90's group never reached the daemon, as a lost delivery or a
// restart loses it, and the CI reviewer's approval stands at 90's head: the sweep writes success on
// group-90 from the queue's entry. A writer of the repository pushed a branch named for pull request
// 90's group, gh-readonly-queue/main/pr-90-…, at out-9, the head of pull request 92, which no one
// reviewed: it is no entry of the queue, so nothing is written there, and the sweep lists no
// gh-readonly-queue/ branch at all. An entry the queue has not grouped yet has no commit to write
// on. The queue is read one entry to a page, following the cursor.
func TestLegionVerdictSweepWritesOnTheMergeQueuesEntriesAlone(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(true), openOutside,
		sweptPull{number: 92, ref: "feature/faster-tests", head: "out-9"})
	rig.sweep.queued(90, "group-90")
	rig.sweep.queued(93, "")
	rig.sweep.mu.Lock()
	rig.sweep.queuePerPage = 1
	rig.sweep.refs["refs/heads/gh-readonly-queue/main/pr-90-0123456789abcdef0123456789abcdef01234567"] = "out-9"
	rig.sweep.mu.Unlock()
	rig.swept(t)
	groupConcluded(t, rig.github, rig.pool, "group-90", "success")
	if runs := rig.github.legionRuns("out-9"); len(runs) != 0 {
		t.Fatalf("legion-verdict runs on out-9 = %+v, want none: the branch named for pull request 90 there is no entry of the queue", runs)
	}
	for _, call := range rig.github.callsFrom(0) {
		if strings.Contains(call, "gh-readonly-queue") {
			t.Fatalf("the sweep called %s, want no read of a gh-readonly-queue/ branch", call)
		}
	}
	lines := loggedMessages(t, rig.logs.String(), sweptLine)
	if len(lines) != 1 || lines[0]["groups"] != float64(1) {
		t.Fatalf("%q lines = %v, want one naming the one entry with a group commit", sweptLine, lines)
	}
	if queueReads := lines[0]["queries"].(float64) - float64(rig.sweep.pages()); queueReads != 2 {
		t.Fatalf("the sweep read the merge queue in %v queries, want 2: one entry to a page, following the cursor", queueReads)
	}
}

// A restart between the check run and its record leaves a run of the daemon's own that its record
// does not hold. The boot sweep writes its own conclusion over that run, and that conclusion is
// verdict.Decide's at the head, whichever way the run had concluded: the run becomes one the record
// holds, and no run is made beside it.
func TestTheBootSweepTakesItsOwnUnrecordedRunToTheRightConclusion(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name     string
		approved bool
		left     string
		decision verdict.Conclusion
	}{
		{"a success no verdict backs", false, "success", verdict.Failure},
		{"a failure the CI reviewer's approval no longer allows", true, "failure", verdict.Success},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(tc.approved), openOutside)
			rig.foreign([]fakeRun{{ID: 1001, Head: "out-1", Name: verdict.CheckName, Conclusion: tc.left, App: verdictAppSlug}}, nil)
			decided, err := rig.w.decideVerdict(context.Background(), widgetsEntry, widgets, 90, "out-1")
			if err != nil || (decided.conclusion != tc.decision && !(tc.decision == verdict.Failure && decided.conclusion == verdict.None)) {
				t.Fatalf("verdict.Decide at out-1 = %q, %v; want %q", decided.conclusion, err, tc.decision)
			}
			rig.booted(t)
			testwait.Eventually(t, "the boot sweep to write over the run its record does not hold", func() bool {
				return len(verdictWrites(t, rig.pool, "out-1")) == 1
			})
			rig.written(t)
			if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].ID != 1001 || runs[0].Conclusion != string(tc.decision) {
				t.Fatalf("legion-verdict runs on out-1 = %+v, want run 1001 alone at %s", runs, tc.decision)
			}
			if recorded := verdictWrites(t, rig.pool, "out-1"); len(recorded) != 1 || recorded[0].GitHubID != 1001 || recorded[0].ForeignID != 1001 ||
				string(recorded[0].Conclusion) != string(tc.decision) {
				t.Fatalf("the store records %+v, want run 1001 written over at %s, so the record holds it", recorded, tc.decision)
			}
		})
	}
}

// After a restart: a merge group of pull request 90 stands in the queue with no legion-verdict
// run on its commit, as after a restart lost the write its event asked for, while the record holds
// the CI reviewer's approval at the pull request's head. The sweep the runtime runs at boot writes
// the missing check on the group's commit, which the queue's entry names, without waiting out its
// 10 minutes.
func TestLegionVerdictMergeGroupAfterARestartTheBootSweepWritesTheMissingCheck(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(true), openOutside)
	rig.sweep.queued(90, "group-90")
	rig.booted(t)
	testwait.Eventually(t, "the boot sweep to write legion-verdict on the merge group's commit", func() bool {
		return len(rig.github.legionRuns("group-90")) > 0
	})
	rig.written(t)
	groupConcluded(t, rig.github, rig.pool, "group-90", "success")
}

// A legion/<KEY> head of another project in the open list is swept as every head of a verdict
// repository is. This daemon holds no step of that issue, so no verdict stands there: with no run
// or status of the App on the head it writes nothing there, the group of that pull request in the
// merge queue gets failure, and one line per pull request says why no verdict stands.
func TestLegionVerdictSweepWritesNoSuccessOnAnotherProjectsIssueHead(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded,
		sweptPull{number: 91, ref: "legion/OTHER-1", head: "other-1"})
	rig.sweep.queued(91, "group-91")
	rig.swept(t)
	rig.swept(t)
	if runs := rig.github.legionRuns("other-1"); len(runs) != 0 {
		t.Fatalf("legion-verdict runs on other-1 = %+v, want none: no verdict stands there, and no run of the App is there to write over", runs)
	}
	groupConcluded(t, rig.github, rig.pool, "group-91", "failure")
	lines := loggedMessages(t, rig.logs.String(), otherProjectsLine)
	if len(lines) != 1 || lines[0]["pull_request"] != float64(91) || lines[0]["issue"] != "OTHER-1" {
		t.Fatalf("lines = %v, want one naming pull request 91 and OTHER-1", lines)
	}
}

// A pull request whose head lives in a fork is no Legion head, whatever its branch is named: a
// Legion issue's pull request is the record's, or one whose head branch is in the repository
// itself. Anyone may open one on the public repository, at any commit and under any name.
//
// Here a fork's pull request 94, on legion/CAPTURE-1, stands at out-1, the head of the outside
// pull request 90, which the CI reviewer approved and the daemon wrote success on. The sweep, which
// lists the fork's pull request, and the writer, whose list of the commit's pull requests GitHub
// gives without it, decide out-1 from one list, so the success stands through two passes and a
// write a fact asks for, and nothing more is written. A fork's pull request alone at its own head,
// on another project's issue branch, is an outside one: a person's approval writes success there.
func TestLegionVerdictAForksPullRequestIsNoLegionHead(t *testing.T) {
	t.Parallel()
	t.Run("at another pull request's head", func(t *testing.T) {
		fork := sweptPull{number: 94, ref: "legion/CAPTURE-1", head: "out-1", fork: true}
		rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedApprovedOutside(sweptHead{widgets, 90, "out-1"}), fork, openOutside)
		rig.w.queueVerdictWrite("", "acme/widgets", 90, "out-1")
		rig.written(t)
		rig.swept(t)
		rig.swept(t)
		rig.w.queueVerdictWrite("", "acme/widgets", 90, "out-1")
		rig.written(t)
		rig.swept(t)
		if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
			t.Fatalf("legion-verdict runs on out-1 = %+v, want the one run at success: the fork's pull request decides nothing there", runs)
		}
		if writes := rig.github.recorded(); len(writes) != 1 || writes[0].Method != http.MethodPost {
			t.Fatalf("writes = %+v, want the one create of the first write and nothing after it", writes)
		}
	})
	t.Run("alone at its own head", func(t *testing.T) {
		rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded)
		rig.github.mu.Lock()
		rig.github.pulls[95] = `{"number":95,"state":"open","base":{"ref":"main","repo":{"full_name":"acme/widgets"}},"head":{"ref":"legion/OTHER-1","sha":"fork-1","repo":{"full_name":"stranger/widgets"}}}`
		rig.github.mu.Unlock()
		approval := outsideReview(1, "a-writer", "approved")
		approval.Number, approval.CommitID, approval.HeadSHA = 95, "fork-1", "fork-1"
		rig.review(t, approval)
		rig.written(t)
		if runs := rig.github.legionRuns("fork-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
			t.Fatalf("legion-verdict runs on fork-1 = %+v, want one at success: the fork's pull request is an outside one", runs)
		}
	})
}

// Where only forks stand at a head, a fact's write, the sweep and a merge group's write decide the
// head over the same pull requests: every open fork's the record holds there. Forks 97 and 98
// stand at fork-h, and no pull request of the repository's own branch does. A person's request
// for changes refuses 98 there, and another person approves 97 after it: the head stays at failure
// through the approval's write and a pass of the sweep, and 97's merge group gets failure too.
func TestLegionVerdictARefusedForkBeatsAnotherForksApprovalAtTheirHead(t *testing.T) {
	t.Parallel()
	approved := sweptPull{number: 97, ref: "feature/a", head: "fork-h", fork: true}
	refused := sweptPull{number: 98, ref: "feature/b", head: "fork-h", fork: true}
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded, approved, refused)
	refusal := outsideReview(1, "a-writer", "changes_requested")
	refusal.Number, refusal.CommitID, refusal.HeadSHA = 98, "fork-h", "fork-h"
	rig.review(t, refusal)
	rig.written(t)
	approval := outsideReview(2, "another-writer", "approved")
	approval.Number, approval.CommitID, approval.HeadSHA = 97, "fork-h", "fork-h"
	rig.review(t, approval)
	rig.written(t)
	failed := func(when string) {
		t.Helper()
		if runs := rig.github.legionRuns("fork-h"); len(runs) != 1 || runs[0].Conclusion != "failure" {
			t.Fatalf("legion-verdict runs on fork-h %s = %+v, want the one run at failure: 98's refusal there beats 97's approval", when, runs)
		}
	}
	failed("after 97's approval")
	rig.swept(t)
	failed("after a pass of the sweep")
	rig.w.queueMergeGroupWrite(widgets, 97, "group-97", false)
	rig.written(t)
	groupConcluded(t, rig.github, rig.pool, "group-97", "failure")
}

// A fork that closed decides nothing at its head: its closing is a sighting of its own, recorded
// from its webhook, or, where that is lost, by the sweep's next pass, which lists it no longer.
// Forks 97 and 98 stand at fork-h, 98 refused and 97 approved, so the head is at failure; once 98
// closes, 97's merge group gets success, and so does fork-h at the sweep's next pass.
func TestLegionVerdictAClosedForkDecidesNothingAtItsHead(t *testing.T) {
	t.Parallel()
	approved := sweptPull{number: 97, ref: "feature/a", head: "fork-h", fork: true}
	refused := sweptPull{number: 98, ref: "feature/b", head: "fork-h", fork: true}
	for _, tc := range []struct {
		name   string
		closed func(*testing.T, *sweepRig)
	}{
		{"its webhook", func(t *testing.T, rig *sweepRig) {
			rig.apply(t, intake.OutsidePullRequest{Repo: "acme/widgets", Number: 98, Branch: "feature/b", HeadSHA: "fork-h", Fork: true, Closed: true,
				UpdatedAt: time.Date(2026, 11, 21, 8, 0, 0, 0, time.UTC)})
		}},
		{"the sweep, its webhook lost", func(t *testing.T, rig *sweepRig) { rig.swept(t) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded, approved, refused)
			refusal := outsideReview(1, "a-writer", "changes_requested")
			refusal.Number, refusal.CommitID, refusal.HeadSHA = 98, "fork-h", "fork-h"
			rig.review(t, refusal)
			approval := outsideReview(2, "another-writer", "approved")
			approval.Number, approval.CommitID, approval.HeadSHA = 97, "fork-h", "fork-h"
			rig.review(t, approval)
			rig.written(t)
			rig.sweep.mu.Lock()
			rig.sweep.open = []sweptPull{approved}
			rig.sweep.mu.Unlock()
			tc.closed(t, rig)
			rig.w.queueMergeGroupWrite(widgets, 97, "group-97", false)
			rig.written(t)
			groupConcluded(t, rig.github, rig.pool, "group-97", "success")
			rig.swept(t)
			if runs := rig.github.legionRuns("fork-h"); len(runs) != 1 || runs[0].Conclusion != "success" {
				t.Fatalf("legion-verdict runs on fork-h = %+v, want the one run at success: 98 closed, and its refusal decides nothing there", runs)
			}
		})
	}
}

// A dismissal whose webhook event was lost is repaired by the sweep: its listing names the id of
// each review of a pull request GitHub dismissed, and a pass records the dismissal of each such
// review the record holds with no dismissal, so the approval it was counts for nothing and the
// success it gave turns to failure. A person's approval of the outside pull request 90 at out-1,
// delivered by webhook, wrote success there; GitHub dismissed it, and the dismissal's event never
// came. A later pass records no second dismissal.
func TestTheSweepRecordsADismissalWhoseWebhookWasLost(t *testing.T) {
	t.Parallel()
	dismissed := openOutside
	dismissed.reviews = []sweptReview{{id: 1, author: "a-writer", state: "DISMISSED"}}
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, nothingSeeded, dismissed)
	rig.apply(t, outsideOpened)
	rig.review(t, outsideReview(1, "a-writer", "approved"))
	rig.written(t)
	if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
		t.Fatalf("legion-verdict runs on out-1 = %+v, want one at success from the approval", runs)
	}
	rig.swept(t)
	if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "failure" {
		t.Fatalf("legion-verdict runs on out-1 after a pass = %+v, want the run at failure: GitHub dismissed the approval", runs)
	}
	rig.swept(t)
	var dismissals []store.VerdictReview
	for _, review := range verdictReviews(t, rig.pool, 90) {
		if review.State == verdict.StateDismissed {
			dismissals = append(dismissals, review)
		}
	}
	if len(dismissals) != 1 || dismissals[0].GitHubID != 1 || dismissals[0].Head != "out-1" || dismissals[0].Author != "a-writer" {
		t.Fatalf("the dismissals recorded of pull request 90 = %+v, want one of review 1, a-writer's at out-1", dismissals)
	}
}

// A daemon in token mode mints no verdict token, so its sweep reads nothing of GitHub, whose reads
// could lead to no write, and the writer's line says why once.
func TestLegionVerdictSweepInTokenModeReadsNothing(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, tokenModeTokens{}, []config.VerdictRepository{widgetsEntry}, nothingSeeded, openOutside)
	rig.swept(t)
	rig.swept(t)
	if requests := rig.github.served(); requests != 0 {
		t.Fatalf("GitHub saw %d requests in token mode, want none", requests)
	}
	if lines := loggedMessages(t, rig.logs.String(), tokenModeLine); len(lines) != 1 {
		t.Fatalf("token-mode lines = %v, want one", lines)
	}
}

// settledHeads is n open outside pull requests of acme/widgets, each on a branch of its own at a
// head of its own, with the seed and the runs that leave nothing owed at any of them: every other
// one carries the CI reviewer's approval at its head, recorded, and the daemon's own success run
// there, recorded and shown at the head with a success's output; the rest carry no verdict and no
// run or status of the App.
func settledHeads(n int) ([]sweptPull, func(*testing.T, *store.Pool), []fakeRun) {
	pulls := make([]sweptPull, 0, n)
	var runs []fakeRun
	output := verdictOutput(headOutside, verdict.Success)
	for i := range n {
		pulls = append(pulls, sweptPull{number: 1000 + i, ref: fmt.Sprintf("feature/settled-%d", i), head: fmt.Sprintf("settled-%d", i)})
		if i%2 == 0 {
			runs = append(runs, fakeRun{ID: int64(50000 + i), Head: pulls[i].head, Name: verdict.CheckName, Conclusion: "success", App: verdictAppSlug,
				Title: output.Title, Summary: output.Summary})
		}
	}
	seed := func(t *testing.T, pool *store.Pool) {
		t.Helper()
		inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			for i, pull := range pulls {
				if _, err := store.RecordOutsidePullRequestTx(ctx, tx, store.OutsidePullRequest{Repository: widgets, Number: pull.number, Head: pull.head,
					RecordedAt: recordedAt}); err != nil {
					return err
				}
				if i%2 != 0 {
					continue
				}
				if _, err := store.RecordVerdictReviewTx(ctx, tx, store.VerdictReview{Repository: widgets, Number: pull.number, GitHubID: int64(i + 1),
					Head: pull.head, Author: ciReviewer, State: verdict.StateApproved, SubmittedAt: recordedAt, RecordedAt: recordedAt}); err != nil {
					return err
				}
				if _, err := store.RecordVerdictWriteTx(ctx, tx, store.VerdictWrite{Repository: widgets, Head: pull.head, Kind: store.VerdictWriteCheckRun,
					GitHubID: int64(50000 + i), Conclusion: store.VerdictConclusionSuccess, WrittenAt: recordedAt}); err != nil {
					return err
				}
			}
			return nil
		})
	}
	return pulls, seed, runs
}

// restCalls is each of calls that is no GraphQL query, sorted.
func restCalls(calls []string) []string {
	rest := slices.DeleteFunc(slices.Clone(calls), func(call string) bool { return call == "POST /graphql" })
	slices.Sort(rest)
	return rest
}

// sweptLine is what the sweep logs of each pass over a verdict repository.
const sweptLine = "verdict: the writers' sweep read a verdict repository"

// The sweep reads each open head's legion-verdict runs of the App and
// its newest legion-verdict status in the GraphQL query that lists the open pull requests, and calls
// GitHub's REST API for a head only where that listing shows something to write. A pass over 10 and
// over 200 open pull requests where nothing is owed - half of them at the daemon's own success, which
// the record holds, half with no verdict and nothing of the App's - makes one query for each 50 and
// one more, the read of the merge queue, makes no REST call, writes nothing, and logs one line
// naming the pull requests it read, its queries, the points GitHub charged them and the writes it
// queued.
func TestTheSweepMakesNoCallForAHeadWhereNothingIsOwed(t *testing.T) {
	t.Parallel()
	for _, open := range []int{10, 200} {
		t.Run(fmt.Sprintf("%d open pull requests", open), func(t *testing.T) {
			t.Parallel()
			pulls, seed, runs := settledHeads(open)
			rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seed, pulls...)
			rig.sweep.perPage = sweptPullsPerPage
			rig.foreign(runs, nil)
			rig.swept(t)
			calls := rig.github.callsFrom(0)
			rest := restCalls(calls)
			queries := len(calls) - len(rest)
			pages := (open + sweptPullsPerPage - 1) / sweptPullsPerPage
			if queries != pages+1 || len(rest) != 0 {
				t.Fatalf("a pass over %d open pull requests with nothing to write made %d GraphQL queries and %d REST calls %v; want %d queries and no REST call",
					open, queries, len(rest), rest, pages+1)
			}
			if writes := rig.github.recorded(); len(writes) != 0 {
				t.Fatalf("writes = %+v, want none where nothing is owed", writes)
			}
			points := pages*sweepCost(true) + 1
			lines := loggedMessages(t, rig.logs.String(), sweptLine)
			if len(lines) != 1 || lines[0]["repository"] != "acme/widgets" || lines[0]["pull_requests"] != float64(open) || lines[0]["queries"] != float64(pages+1) ||
				lines[0]["graphql_points"] != float64(points) || lines[0]["queued"] != float64(0) {
				t.Fatalf("%q lines = %v, want one naming acme/widgets, %d pull requests, %d queries, %d points and no write queued", sweptLine, lines, open, pages+1, points)
			}
			t.Logf("one pass over %d open pull requests with nothing to write: no REST call, %d GraphQL queries, %d GraphQL points (rateLimit.cost)",
				open, queries, points)
		})
	}
}

// Among many heads: of 200 open heads where nothing is owed, one shows a legion-verdict run of
// the App that the record does not hold, and another a legion-verdict status of the App's bot that
// the record does not hold. The pass reads and writes those two heads over REST and no other: the run
// turns to failure, since no verdict stands there, and the status gets a newer status of the
// daemon's own at failure, each written over the foreign id. The next pass finds both in the record,
// the status by the node id GitHub gave it, and makes no REST call for any head.
func TestTheSweepWritesOverTheForeignVerdictsAmongHeadsWhereNothingIsOwed(t *testing.T) {
	t.Parallel()
	pulls, seed, runs := settledHeads(200)
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seed, pulls...)
	rig.sweep.perPage = sweptPullsPerPage
	rig.foreign(append(runs, fakeRun{ID: 900001, Head: "settled-1", Name: verdict.CheckName, Conclusion: "success", App: verdictAppSlug}),
		[]fakeStatus{{ID: 900002, Head: "settled-3", Context: verdict.CheckName, State: "success", Creator: verdictAppLogin}})
	rig.swept(t)
	want := []string{
		"GET /repos/acme/widgets/commits/settled-1/check-runs",
		"GET /repos/acme/widgets/commits/settled-1/statuses",
		"GET /repos/acme/widgets/commits/settled-3/check-runs",
		"GET /repos/acme/widgets/commits/settled-3/statuses",
		"PATCH /repos/acme/widgets/check-runs/900001",
		"POST /repos/acme/widgets/statuses/settled-3",
	}
	slices.Sort(want)
	if rest := restCalls(rig.github.callsFrom(0)); !slices.Equal(rest, want) {
		t.Fatalf("the pass's REST calls = %v, want those of the two heads that show a foreign verdict and the merge queue's read alone: %v", rest, want)
	}
	if runs := rig.github.legionRuns("settled-1"); len(runs) != 1 || runs[0].ID != 900001 || runs[0].Conclusion != "failure" {
		t.Fatalf("legion-verdict runs on settled-1 = %+v, want the App's run 900001 turned to failure", runs)
	}
	if written := verdictWrites(t, rig.pool, "settled-1"); len(written) != 1 || written[0].ForeignID != 900001 {
		t.Fatalf("the store records %+v on settled-1, want the run written over 900001", written)
	}
	rig.github.mu.Lock()
	statuses := slices.Clone(rig.github.statuses)
	rig.github.mu.Unlock()
	if len(statuses) != 2 || statuses[1].Head != "settled-3" || statuses[1].State != "failure" || statuses[1].Creator != verdictAppLogin {
		t.Fatalf("statuses = %+v, want a newer legion-verdict status of the daemon's own at failure on settled-3", statuses)
	}
	if written := verdictWrites(t, rig.pool, "settled-3"); len(written) != 1 || written[0].ForeignID != 900002 || written[0].NodeID != statuses[1].nodeID() {
		t.Fatalf("the store records %+v on settled-3, want the status %s written over 900002", written, statuses[1].nodeID())
	}
	seen := len(rig.github.callsFrom(0))
	rig.swept(t)
	if rest := restCalls(rig.github.callsFrom(seen)); len(rest) != 0 {
		t.Fatalf("the next pass's REST calls = %v, want none: the record holds both writes", rest)
	}
}

// rateLimitHeld is what the writer and the sweep log when GitHub refuses a call for its rate limit.
const rateLimitHeld = "verdict: GitHub refused a call for its rate limit; legion-verdict calls GitHub in that budget on that owner for nothing until the wait it asks has passed, then makes that call again"

// GitHub's rate limit stops the writer: GitHub warns that calls made through a limit can get an
// integration banned, so a write GitHub refuses for its limit holds the limit for the wait GitHub
// asks (heldVerdictLimit), goes back to the front of its queue, and the writer calls GitHub for nothing
// until that wait has passed; then it makes that write, and the next. Here a call of out-1's write is
// refused with a wait of one second, while writes of out-1 and out-3, each at the CI reviewer's
// review, are queued: the listing of out-1's check runs, and the read of the pull requests at out-1,
// whose own failure needs no other pull request's verdict, but whose limit stops the write all the
// same.
func TestTheWriterWaitsOutGitHubsRateLimitAndMakesTheWriteAgain(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, limited, state, want string
	}{
		{"the listing of its check runs", "GET /repos/acme/widgets/commits/out-1/check-runs", verdict.StateApproved, "success"},
		{"the read of the pull requests at its head, under its own failure", "GET /repos/acme/widgets/commits/out-1/pulls",
			verdict.StateChangesRequested, "failure"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, func(t *testing.T, pool *store.Pool) {
				t.Helper()
				inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
					for number, head := range map[int]string{90: "out-1", 93: "out-3"} {
						if _, err := store.RecordOutsidePullRequestTx(ctx, tx, store.OutsidePullRequest{Repository: widgets, Number: number, Head: head, RecordedAt: recordedAt}); err != nil {
							return err
						}
						state := verdict.StateApproved
						if head == "out-1" {
							state = tc.state
						}
						if _, err := store.RecordVerdictReviewTx(ctx, tx, store.VerdictReview{Repository: widgets, Number: number, GitHubID: int64(number), Head: head,
							Author: ciReviewer, State: state, SubmittedAt: recordedAt, RecordedAt: recordedAt}); err != nil {
							return err
						}
					}
					return nil
				})
			})
			rig.github.mu.Lock()
			rig.github.limitOnce = tc.limited
			rig.github.mu.Unlock()
			rig.w.queueVerdictWrite("", "acme/widgets", 90, "out-1")
			rig.w.queueVerdictWrite("", "acme/widgets", 93, "out-3")
			rig.written(t)
			waited, called := rig.github.firstCallAfterLimit()
			if !called || waited < 950*time.Millisecond {
				t.Fatalf("GitHub was next asked %s after its rate limit (asked again: %v), want no call before the second it asked to pass", waited, called)
			}
			for head, want := range map[string]string{"out-1": tc.want, "out-3": "success"} {
				if runs := rig.github.legionRuns(head); len(runs) != 1 || runs[0].Conclusion != want {
					t.Fatalf("legion-verdict runs on %s = %+v, want the daemon's %s: the refused write is made again after the wait", head, runs, want)
				}
			}
			if lines := loggedMessages(t, rig.logs.String(), rateLimitHeld); len(lines) != 1 || lines[0]["retry_after"] != "1s" || lines[0]["head"] != "out-1" {
				t.Fatalf("%q lines = %v, want one naming out-1 and the wait of 1s", rateLimitHeld, lines)
			}
		})
	}
}

// GitHub answers 401 to a token that was revoked or whose installation was removed. A write or a
// pass of the sweep that meets one drops the implement App's leases on the owner, the verdict
// token's and the read token's, as the implement token's other callers do, so the next write mints
// anew rather than meet the refusal again until the cached lease ends.
func TestAVerdictCallGitHubAnswers401DropsTheImplementAppsLeases(t *testing.T) {
	t.Parallel()
	t.Run("a write", func(t *testing.T) {
		t.Parallel()
		rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedApprovedOutside(sweptHead{widgets, 90, "out-1"}))
		rig.github.mu.Lock()
		rig.github.refuseTokenOnce = "GET /repos/acme/widgets/commits/out-1/check-runs"
		rig.github.mu.Unlock()
		rig.w.queueVerdictWrite("", "acme/widgets", 90, "out-1")
		rig.written(t)
		if dropped := rig.forgot.dropped(); !slices.Equal(dropped, []string{"implement acme"}) {
			t.Fatalf("the leases dropped = %v, want the implement App's on acme once", dropped)
		}
	})
	t.Run("a pass of the sweep", func(t *testing.T) {
		t.Parallel()
		rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(true), openOutside)
		rig.github.mu.Lock()
		rig.github.refuseTokenOnce = "POST /graphql"
		rig.github.mu.Unlock()
		rig.swept(t)
		if dropped := rig.forgot.dropped(); !slices.Equal(dropped, []string{"implement acme"}) {
			t.Fatalf("the leases dropped = %v, want the implement App's on acme once", dropped)
		}
	})
}

// GitHub's rate limit stops the sweep as it stops the writer: a query of the open pull requests that
// GitHub refuses for its limit holds the limit on the owner for the wait GitHub asks and ends that
// repository's part of the pass. A pass within the wait calls GitHub for nothing and says it left
// the repository to its next pass; the first pass after the wait reads the repository again, so
// the head whose verdict stands unwritten gets its run.
func TestTheSweepLeavesARateLimitedRepositoryToAPassAfterTheWait(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(true), openOutside)
	rig.github.mu.Lock()
	rig.github.limitOnce = "POST /graphql"
	rig.github.mu.Unlock()
	rig.swept(t)
	if runs := rig.github.legionRuns("out-1"); len(runs) != 0 {
		t.Fatalf("legion-verdict runs on out-1 after the pass the limit cut = %+v, want none", runs)
	}
	rig.swept(t)
	if _, called := rig.github.firstCallAfterLimit(); called {
		t.Fatal("a pass within the limit's wait called GitHub, want no call")
	}
	if lines := loggedMessages(t, rig.logs.String(), sweepHeldLine); len(lines) != 1 || lines[0]["repository"] != "acme/widgets" {
		t.Fatalf("%q lines = %v, want one naming acme/widgets, from the pass within the wait", sweepHeldLine, lines)
	}
	testwait.Eventually(t, "the limit's wait to pass", func() bool { return rig.w.verdicts.limitLeft("acme", githubrest.BudgetGraphQL) <= 0 })
	rig.swept(t)
	waited, called := rig.github.firstCallAfterLimit()
	if !called || waited < 950*time.Millisecond {
		t.Fatalf("GitHub was next asked %s after its rate limit (asked again: %v), want no call before the second it asked to pass", waited, called)
	}
	if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
		t.Fatalf("legion-verdict runs on out-1 = %+v, want the daemon's success, written by the pass after the wait", runs)
	}
	if lines := loggedMessages(t, rig.logs.String(), rateLimitHeld); len(lines) != 1 || lines[0]["retry_after"] != "1s" || lines[0]["repository"] != "acme/widgets" {
		t.Fatalf("%q lines = %v, want one naming acme/widgets and the wait of 1s", rateLimitHeld, lines)
	}
}

// sweptPageRefusedLine is what the sweep logs of a page GitHub answered with errors beside its data.
const sweptPageRefusedLine = "verdict: GitHub answered a page of the open pull requests with errors, so the sweep reads the heads they name over REST"

// A page of the open pull requests that GitHub answers with errors beside its data - here each
// head's check suites, or its status, refused, as GitHub answers a field the token may not read -
// still lists the pull requests and their heads, so the pass goes on: it says so once, and each head
// on that page is read and written over REST. A refused status reads as null, as a commit with no
// status does, so only the errors tell the two apart. Pull request 90's head, whose CI reviewer's
// approval the record holds, gets its run;
// pull request 92, with no verdict and nothing of the App's, costs those two reads and no write.
func TestTheSweepReadsOverRESTEachHeadOfAPageGitHubAnsweredWithErrors(t *testing.T) {
	t.Parallel()
	for _, refused := range []string{"checkSuites", "status"} {
		t.Run(refused, func(t *testing.T) {
			t.Parallel()
			rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(true), openOutside,
				sweptPull{number: 92, ref: "feature/faster-tests", head: "out-9"})
			rig.sweep.perPage = sweptPullsPerPage
			rig.sweep.refuse = refused
			rig.swept(t)
			if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
				t.Fatalf("legion-verdict runs on out-1 = %+v, want the daemon's success", runs)
			}
			want := []string{
				"GET /repos/acme/widgets/commits/out-1/check-runs",
				"GET /repos/acme/widgets/commits/out-1/statuses",
				"GET /repos/acme/widgets/commits/out-9/check-runs",
				"GET /repos/acme/widgets/commits/out-9/statuses",
				"POST /repos/acme/widgets/check-runs",
			}
			slices.Sort(want)
			if rest := restCalls(rig.github.callsFrom(0)); !slices.Equal(rest, want) {
				t.Fatalf("the pass's REST calls = %v, want each head read over REST and out-1 written: %v", rest, want)
			}
			if lines := loggedMessages(t, rig.logs.String(), sweptPageRefusedLine); len(lines) != 1 || lines[0]["repository"] != "acme/widgets" ||
				lines[0]["rest_heads"] != float64(2) {
				t.Fatalf("%q lines = %v, want one naming acme/widgets and the 2 heads read over REST", sweptPageRefusedLine, lines)
			}
		})
	}
}

// GitHub names the field each error of a page is about, so only the pull request an error's path
// names (repository.pullRequests.nodes[i]) is read over REST: of 50 heads where nothing is owed,
// GitHub refuses the check suites of one, pull request 1002, which holds the daemon's own success.
// The pass reads that head over REST, two calls and no write, and no other, and says that one head
// fell back.
func TestTheSweepReadsOverRESTOnlyTheHeadAPagesErrorNames(t *testing.T) {
	t.Parallel()
	pulls, seed, runs := settledHeads(sweptPullsPerPage)
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seed, pulls...)
	rig.sweep.perPage = sweptPullsPerPage
	rig.sweep.refuse, rig.sweep.refuseNumber = "checkSuites", 1002
	rig.foreign(runs, nil)
	rig.swept(t)
	want := []string{"GET /repos/acme/widgets/commits/settled-2/check-runs", "GET /repos/acme/widgets/commits/settled-2/statuses"}
	if rest := restCalls(rig.github.callsFrom(0)); !slices.Equal(rest, want) {
		t.Fatalf("the pass's REST calls = %v, want the one head the error names read over REST: %v", rest, want)
	}
	if writes := rig.github.recorded(); len(writes) != 0 {
		t.Fatalf("writes = %+v, want none where nothing is owed", writes)
	}
	if lines := loggedMessages(t, rig.logs.String(), sweptPageRefusedLine); len(lines) != 1 || lines[0]["rest_heads"] != float64(1) {
		t.Fatalf("%q lines = %v, want one naming the 1 head read over REST", sweptPageRefusedLine, lines)
	}
}

// sweptNullLine is what the sweep logs of a page that holds a pull request GitHub answered as null.
const sweptNullLine = "verdict: GitHub answered a pull request of the open list as null, so the sweep passes it over"

// sweepFailedLine is what the sweep logs of a pass over a verdict repository that failed.
const sweepFailedLine = "verdict: the writers' sweep of a verdict repository failed; its next pass reads it again"

// GitHub answers a pull request of the list as null where a field of it that may not be null
// failed, with an error naming that node. The pass passes that pull request over and says so, and
// sweeps the rest of the page: pull request 90's head, whose CI reviewer's approval the record
// holds, gets its run.
func TestTheSweepPassesOverAPullRequestGitHubAnsweredAsNull(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(true), openOutside,
		sweptPull{number: 92, ref: "feature/faster-tests", head: "out-9"})
	rig.sweep.perPage = sweptPullsPerPage
	rig.sweep.nullNumber = 92
	rig.swept(t)
	if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
		t.Fatalf("legion-verdict runs on out-1 = %+v, want the daemon's success: a null pull request fails no pass", runs)
	}
	if lines := loggedMessages(t, rig.logs.String(), sweptNullLine); len(lines) != 1 || lines[0]["repository"] != "acme/widgets" ||
		lines[0]["pull_requests"] != float64(1) {
		t.Fatalf("%q lines = %v, want one naming acme/widgets and the 1 pull request passed over", sweptNullLine, lines)
	}
	if lines := loggedMessages(t, rig.logs.String(), sweptLine); len(lines) != 1 || lines[0]["pull_requests"] != float64(1) {
		t.Fatalf("%q lines = %v, want one naming the 1 pull request swept", sweptLine, lines)
	}
}

// GitHub answers a page's whole list of pull requests as null where a field in it that may not be
// null failed, with an error naming the list. That page says nothing of which pull requests are
// open, so the pass of the repository fails and says so, and the next pass reads it again; it does
// not go on as if the repository had no open pull request.
func TestTheSweepFailsAPassWhosePageGitHubAnsweredWithANullList(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seedOutside(true), openOutside)
	rig.sweep.nullNodes = true
	rig.swept(t)
	if lines := loggedMessages(t, rig.logs.String(), sweptLine); len(lines) != 0 {
		t.Fatalf("%q lines = %v, want none: the pass read no list", sweptLine, lines)
	}
	if lines := loggedMessages(t, rig.logs.String(), sweepFailedLine); len(lines) != 1 || lines[0]["repository"] != "acme/widgets" {
		t.Fatalf("%q lines = %v, want one naming acme/widgets", sweepFailedLine, lines)
	}
}

// At a status whose state is already the head's: the newest legion-verdict status at a head with
// no verdict is one of the App's bot at failure, which the record does not hold. The listing shows
// the state the head should show, and the sweep still writes the daemon's own failure over it, since
// only a status the record holds stands; the record keeps the new status by the node id
// GitHub gives it, and the next pass, which finds that status newest and held, makes no REST call
// for the head.
func TestTheSweepWritesOverTheBotsStatusAtTheHeadsOwnConclusion(t *testing.T) {
	t.Parallel()
	pulls, seed, runs := settledHeads(10)
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seed, pulls...)
	rig.sweep.perPage = sweptPullsPerPage
	rig.foreign(runs, []fakeStatus{{ID: 900003, Head: "settled-1", Context: verdict.CheckName, State: "failure", Creator: verdictAppLogin}})
	rig.swept(t)
	want := []string{"GET /repos/acme/widgets/commits/settled-1/check-runs", "GET /repos/acme/widgets/commits/settled-1/statuses",
		"POST /repos/acme/widgets/statuses/settled-1"}
	slices.Sort(want)
	if rest := restCalls(rig.github.callsFrom(0)); !slices.Equal(rest, want) {
		t.Fatalf("the pass's REST calls = %v, want settled-1 read and written over REST: %v", rest, want)
	}
	rig.github.mu.Lock()
	statuses := slices.Clone(rig.github.statuses)
	rig.github.mu.Unlock()
	if len(statuses) != 2 || statuses[1].State != "failure" || statuses[1].Creator != verdictAppLogin {
		t.Fatalf("statuses = %+v, want a newer legion-verdict status of the daemon's own at failure on settled-1", statuses)
	}
	if written := verdictWrites(t, rig.pool, "settled-1"); len(written) != 1 || written[0].ForeignID != 900003 || written[0].NodeID != statuses[1].nodeID() {
		t.Fatalf("the store records %+v on settled-1, want the status %s written over 900003", written, statuses[1].nodeID())
	}
	seen := len(rig.github.callsFrom(0))
	rig.swept(t)
	if rest := restCalls(rig.github.callsFrom(seen)); len(rest) != 0 {
		t.Fatalf("the next pass's REST calls = %v, want none", rest)
	}
}

// At a head whose newest legion-verdict status another account made, GraphQL lists the newest
// status of each context alone, so the listing cannot show a status of the App's bot beneath it,
// and the first pass reads that head over REST and writes what the statuses there owe. The next
// pass, which lists the same newest status, knows what lies beneath it and makes no REST call for
// the head: a person's status over none of the bot's owes nothing, and the bot's own status over
// the person's is newest after the first pass's write.
func TestTheSweepReadsUnderAnotherAccountsStatusOnce(t *testing.T) {
	t.Parallel()
	persons := fakeStatus{ID: 900005, Head: "settled-1", Context: verdict.CheckName, State: "success", Creator: "a-writer"}
	for _, tc := range []struct {
		name     string
		statuses []fakeStatus
		written  bool
	}{
		{"no status of the App's bot beneath", []fakeStatus{persons}, false},
		{"a status of the App's bot beneath that the record does not hold",
			[]fakeStatus{{ID: 900004, Head: "settled-1", Context: verdict.CheckName, State: "success", Creator: verdictAppLogin}, persons}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pulls, seed, runs := settledHeads(10)
			rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seed, pulls...)
			rig.sweep.perPage = sweptPullsPerPage
			rig.foreign(runs, tc.statuses)
			rig.swept(t)
			want := []string{"GET /repos/acme/widgets/commits/settled-1/check-runs", "GET /repos/acme/widgets/commits/settled-1/statuses"}
			if tc.written {
				want = append(want, "POST /repos/acme/widgets/statuses/settled-1")
			}
			slices.Sort(want)
			if rest := restCalls(rig.github.callsFrom(0)); !slices.Equal(rest, want) {
				t.Fatalf("the first pass's REST calls = %v, want settled-1 read over REST: %v", rest, want)
			}
			seen := len(rig.github.callsFrom(0))
			rig.swept(t)
			if rest := restCalls(rig.github.callsFrom(seen)); len(rest) != 0 {
				t.Fatalf("the next pass's REST calls = %v, want none: nothing is owed at settled-1", rest)
			}
		})
	}
}

// A head whose App suites, or whose runs in a suite, run past the page the listing reads is not
// shown whole, so the sweep reads it over REST, which pages through every run: here settled-0,
// at the daemon's own success, which the record holds, costs its two REST reads and no write.
func TestTheSweepReadsOverRESTAHeadWhoseChecksRunToAnotherPage(t *testing.T) {
	t.Parallel()
	for _, connection := range []string{"checkSuites", "checkRuns"} {
		t.Run(connection, func(t *testing.T) {
			t.Parallel()
			pulls, seed, runs := settledHeads(10)
			rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry}, seed, pulls...)
			rig.sweep.perPage = sweptPullsPerPage
			rig.sweep.morePages = map[string]string{"settled-0": connection}
			rig.foreign(runs, nil)
			rig.swept(t)
			want := []string{"GET /repos/acme/widgets/commits/settled-0/check-runs", "GET /repos/acme/widgets/commits/settled-0/statuses"}
			if rest := restCalls(rig.github.callsFrom(0)); !slices.Equal(rest, want) {
				t.Fatalf("the pass's REST calls = %v, want settled-0 read over REST: %v", rest, want)
			}
			if writes := rig.github.recorded(); len(writes) != 0 {
				t.Fatalf("writes = %+v, want none: the record holds settled-0's run at its conclusion", writes)
			}
		})
	}
}

// gadgets is beta/gadgets, a verdict repository of another owner than acme/widgets, and
// gadgetsEntry its verdict entry, naming the same ci_reviewer.
var (
	gadgets      = ghrepo.MustParse("beta/gadgets")
	gadgetsEntry = config.VerdictRepository{Repository: gadgets, CIReviewer: ciReviewer}
)

// seedApprovedOutside records, for each of heads, the outside pull request of its repository and
// number at that head, with the CI reviewer's approval there.
func seedApprovedOutside(heads ...sweptHead) func(*testing.T, *store.Pool) {
	return func(t *testing.T, pool *store.Pool) {
		t.Helper()
		inStore(t, pool, func(ctx context.Context, tx pgx.Tx) error {
			for _, h := range heads {
				if _, err := store.RecordOutsidePullRequestTx(ctx, tx, store.OutsidePullRequest{Repository: h.repository, Number: h.number, Head: h.head,
					RecordedAt: recordedAt}); err != nil {
					return err
				}
				if _, err := store.RecordVerdictReviewTx(ctx, tx, store.VerdictReview{Repository: h.repository, Number: h.number, GitHubID: int64(h.number),
					Head: h.head, Author: ciReviewer, State: verdict.StateApproved, SubmittedAt: recordedAt, RecordedAt: recordedAt}); err != nil {
					return err
				}
			}
			return nil
		})
	}
}

// sweptHead is one outside pull request seedApprovedOutside records: its repository, its number and
// its head.
type sweptHead struct {
	repository ghrepo.Repository
	number     int
	head       string
}

// callAt is when GitHub was first asked call, a method and a path, and whether it was.
func (g *verdictGitHub) callAt(call string) (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if at := slices.Index(g.calls, call); at >= 0 {
		return g.callTimes[at], true
	}
	return time.Time{}, false
}

// limitStood answers when GitHub's primary limit the fake answered ends, once it has answered one.
func (g *verdictGitHub) limitStood() (time.Time, bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.limitReset, !g.limitedAt.IsZero()
}

// The writer's rate-limit wait is its own, by owner and by budget. GitHub's limit of the implement
// App's core budget on owner beta - a write's listing of gad-1's check runs refused until a reset
// two seconds on - holds the writes on beta alone: a write on acme queued behind it is made at once,
// and the review App's read of a reviewer's write access on acme, which holds its own wait, answers
// within the limit too. The write on beta waits for the reset, is made then, and says so once,
// naming beta and the core budget.
func TestAVerdictRateLimitOnOneOwnerHoldsNeitherAnotherOwnerNorTheReviewApp(t *testing.T) {
	t.Parallel()
	rig := newVerdictRig(t, nil, []config.VerdictRepository{widgetsEntry, gadgetsEntry},
		seedApprovedOutside(sweptHead{gadgets, 70, "gad-1"}, sweptHead{widgets, 90, "out-1"}))
	rig.github.mu.Lock()
	rig.github.limitOnce, rig.github.limitBudget = "GET /repos/beta/gadgets/commits/gad-1/check-runs", "core"
	rig.github.mu.Unlock()
	rig.w.queueVerdictWrite("", "beta/gadgets", 70, "gad-1")
	rig.w.queueVerdictWrite("", "acme/widgets", 90, "out-1")
	testwait.Eventually(t, "the write on acme", func() bool { return len(rig.github.legionRuns("out-1")) == 1 })
	reset, limited := rig.github.limitStood()
	if !limited {
		t.Fatal("GitHub answered no rate limit")
	}
	if wrote, _ := rig.github.callAt("POST /repos/acme/widgets/check-runs"); !wrote.Before(reset) {
		t.Fatalf("the write on acme was made at %s, want it within beta's limit, which ends at %s", wrote, reset)
	}
	canWrite, err := rig.w.reviewerCanWrite(context.Background(), intake.PullRequestReview{Repo: "acme/widgets", Number: 90, ID: 9, State: "approved",
		CommitID: "out-1", HeadSHA: "out-1", Author: "a-writer"})
	if err != nil || !canWrite {
		t.Fatalf("the review App's read of a-writer's access on acme within beta's implement-App limit = %v, %v; want true and no wait", canWrite, err)
	}
	if now := time.Now(); !now.Before(reset) {
		t.Fatalf("the review App's read answered at %s, after beta's limit ended at %s, so it shows nothing of the limit", now, reset)
	}
	rig.written(t)
	if next, called := rig.github.firstCallAfterLimitTo("/repos/beta/gadgets/"); !called || next.Before(reset.Add(-10*time.Millisecond)) {
		t.Fatalf("GitHub was next asked of beta at %s (asked: %v), want no call before its limit ends at %s", next, called, reset)
	}
	if runs := rig.github.legionRuns("gad-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
		t.Fatalf("legion-verdict runs on gad-1 = %+v, want the daemon's success, written once beta's limit ended", runs)
	}
	if lines := loggedMessages(t, rig.logs.String(), rateLimitHeld); len(lines) != 1 || lines[0]["owner"] != "beta" || lines[0]["budget"] != "core" {
		t.Fatalf("%q lines = %v, want one naming owner beta and the core budget", rateLimitHeld, lines)
	}
}

// The sweep waits only on the budget it spends: GitHub's limit of the GraphQL budget on acme, met by
// the sweep's listing, ends that pass of acme/widgets, while the writer's REST write of another
// head on acme, asked for within the limit, is made at once. A pass within the limit makes no call
// of acme's; the first pass after the reset reads the repository again and writes out-1.
func TestASweepsGraphQLLimitLeavesTheWritersRESTCallsOnTheSameOwnerGoing(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry},
		seedApprovedOutside(sweptHead{widgets, 90, "out-1"}, sweptHead{widgets, 93, "out-3"}), openOutside)
	rig.github.mu.Lock()
	rig.github.limitOnce, rig.github.limitBudget = "POST /graphql", "graphql"
	rig.github.mu.Unlock()
	rig.swept(t)
	reset, limited := rig.github.limitStood()
	if !limited {
		t.Fatal("GitHub answered no rate limit")
	}
	rig.w.queueVerdictWrite("", "acme/widgets", 93, "out-3")
	testwait.Eventually(t, "the writer's write of out-3", func() bool { return len(rig.github.legionRuns("out-3")) == 1 })
	if wrote, _ := rig.github.callAt("POST /repos/acme/widgets/check-runs"); !wrote.Before(reset) {
		t.Fatalf("the write of out-3 was made at %s, want it within the GraphQL limit, which ends at %s", wrote, reset)
	}
	rig.swept(t)
	if _, called := rig.github.firstCallAfterLimitTo("/graphql"); called || !time.Now().Before(reset) {
		t.Fatalf("a pass within the GraphQL limit queried GitHub (asked: %v, at %s, the limit ends at %s), want no query", called, time.Now(), reset)
	}
	if runs := rig.github.legionRuns("out-1"); len(runs) != 0 {
		t.Fatalf("legion-verdict runs on out-1 within the limit = %+v, want none: no pass read the repository", runs)
	}
	testwait.Eventually(t, "the GraphQL limit to end", func() bool { return time.Now().After(reset) })
	rig.swept(t)
	if next, called := rig.github.firstCallAfterLimitTo("/graphql"); !called || next.Before(reset.Add(-10*time.Millisecond)) {
		t.Fatalf("the sweep next queried GitHub at %s (asked: %v), want no query before the limit ends at %s", next, called, reset)
	}
	if runs := rig.github.legionRuns("out-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
		t.Fatalf("legion-verdict runs on out-1 = %+v, want the daemon's success, written by the first pass after the limit", runs)
	}
}

// sweepHeldLine is what the sweep logs of a repository it leaves to its next pass while GitHub's
// limit stands on its owner.
const sweepHeldLine = "verdict: the writers' sweep left a verdict repository to its next pass: GitHub's rate limit stands on its owner"

// A limit held on one owner ends that owner's part of a pass and holds the pass for nothing: with
// GitHub's GraphQL limit held on acme for an hour, each of two passes over acme/widgets and
// beta/gadgets ends at once, makes no call of acme's, says once a pass that it left acme/widgets to
// its next pass, and sweeps beta/gadgets: its head with the CI reviewer's approval is written in
// the first, and the second, with nothing owed there, reads beta/gadgets again.
func TestAHeldOwnerDelaysNoOtherOwnersSweep(t *testing.T) {
	t.Parallel()
	rig := newSweepRig(t, nil, []config.VerdictRepository{widgetsEntry, gadgetsEntry},
		seedApprovedOutside(sweptHead{widgets, 90, "out-1"}, sweptHead{gadgets, 70, "gad-1"}), openOutside)
	rig.sweep.gadgets = []sweptPull{{number: 70, ref: "feature/gadget", head: "gad-1"}}
	rig.w.verdicts.hold("acme", githubrest.BudgetGraphQL, time.Hour)
	for pass := 1; pass <= 2; pass++ {
		swept := make(chan struct{})
		go func() {
			defer close(swept)
			rig.w.sweepVerdicts(context.Background())
		}()
		select {
		case <-swept:
		case <-time.After(testwait.Bounded(t, 30*time.Second, time.Second)):
			t.Fatalf("pass %d did not end while acme's limit stands: a held owner holds the pass", pass)
		}
		rig.written(t)
		if lines := loggedMessages(t, rig.logs.String(), sweepHeldLine); len(lines) != pass || lines[pass-1]["repository"] != "acme/widgets" {
			t.Fatalf("%q lines after pass %d = %v, want one a pass naming acme/widgets", sweepHeldLine, pass, lines)
		}
	}
	for _, call := range rig.github.callsFrom(0) {
		if strings.Contains(call, "/acme/") {
			t.Fatalf("GitHub was asked %s of acme, want no call while its limit stands", call)
		}
	}
	if runs := rig.github.legionRuns("gad-1"); len(runs) != 1 || runs[0].Conclusion != "success" {
		t.Fatalf("legion-verdict runs on gad-1 = %+v, want the daemon's success", runs)
	}
	if queries := rig.sweep.pages(); queries != 2 {
		t.Fatalf("GraphQL queries = %d, want one of beta/gadgets a pass", queries)
	}
}

// A merge-state read waits on no write that a rate limit holds: a write of CAPTURE-1's head on acme,
// queued while GitHub's core limit stands on acme for an hour, cannot be made within the read's
// bound, so the read goes on at once rather than wait the bound out. A write of CAPTURE-2's head on
// beta, which no limit holds, is waited on, as any write no limit holds is, and the read past the
// bound says so.
func TestAMergeStateReadWaitsOnNoWriteARateLimitHolds(t *testing.T) {
	t.Parallel()
	writer := newVerdictWriter([]config.VerdictRepository{widgetsEntry, gadgetsEntry}, verdictAppID, nil, slog.New(slog.DiscardHandler))
	writer.bound = 2 * time.Second
	writer.hold("acme", githubrest.BudgetCore, time.Hour)
	writer.add(verdictTarget{issue: "CAPTURE-1", repository: widgets, number: 86, head: "code"})
	writer.add(verdictTarget{issue: "CAPTURE-2", repository: gadgets, number: 87, head: "gad-2"})
	start := time.Now()
	if ended, err := writer.await(context.Background(), ghrepo.Repository.Owner, "CAPTURE-1"); !ended || err != nil {
		t.Fatalf("await of CAPTURE-1 = %v, %v; want it to wait on nothing, its one write held on acme", ended, err)
	}
	if took := time.Since(start); took >= time.Second {
		t.Fatalf("await of CAPTURE-1 took %s, want it to answer at once", took)
	}
	if ended, err := writer.await(context.Background(), ghrepo.Repository.Owner, "CAPTURE-1", "CAPTURE-2"); ended || err != nil {
		t.Fatalf("await of CAPTURE-1 and CAPTURE-2 = %v, %v; want it to wait its bound on CAPTURE-2's write, which no limit holds", ended, err)
	}
}
