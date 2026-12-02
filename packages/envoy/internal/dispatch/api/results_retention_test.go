package api

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/delivery/githubcaptures"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// retentionChecks is a Verification document with a check of each `when`: k1 before_merge, the
// one kind whose superseded results the retention deletes, k2 after_merge and k5 default_branch.
const retentionChecks = ":::check{#k1 surface=\"cli\" run=\"go test ./...\" negative_control=\"Break it and watch it fail.\"}\n" +
	"The server records a result against a check.\n" +
	":::\n\n" +
	":::check{#k2 when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n\n" +
	":::check{#k5 when=\"default_branch\"}\n" +
	"The trunk answers at the merged commit.\n" +
	":::\n"

// retentionChecksReworded is retentionChecks with k1 reworded into an after_merge check: a result
// recorded before it keeps the before_merge `when` its event recorded.
const retentionChecksReworded = ":::check{#k1 when=\"after_merge\"}\n" +
	"The server records a result against a check, after the merge.\n" +
	":::\n\n" +
	":::check{#k2 when=\"after_merge\"}\n" +
	"Production answers at the merged commit.\n" +
	":::\n\n" +
	":::check{#k5 when=\"default_branch\"}\n" +
	"The trunk answers at the merged commit.\n" +
	":::\n"

// retentionRepo is the repository the retention tests' issues resolve to.
const retentionRepo = "acme/widgets"

// retentionTip is the default branch's tip the retention's stand-in GitHub answers.
const retentionTip = "7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e7e"

// retentionCommit is a commit of the retention tests' fixtures, one for each n.
func retentionCommit(n int) string { return fmt.Sprintf("%040x", 0xc0000000+n) }

// retentionGitHub is the GitHub the check-result retention reads, built on resultsGitHubServed
// (which answers the installation, the repository, a commit's presence and the comparisons) and
// serving the answers captured from GitHub (githubcaptures) for a commit's pull requests and the
// default branch's ref: a commit's pull requests are the captured empty list unless a test names
// an answer for it, the default branch's tip is retentionTip unless a test moves it, and the tip
// carries the commits onMain holds. What it answers is the test's to change between passes.
type retentionGitHub struct {
	t  *testing.T
	mu sync.Mutex
	// tips are the tips the ref reads answer in turn, the last one every read after it.
	tips []string
	// onMain is the commits the tip carries; every other commit is diverged from it.
	onMain map[string]bool
	// carries answers whether tip carries commit, where it is set, in place of onMain.
	carries func(tip, commit string) bool
	// pulls is a commit's pull requests as the test names them; nil names none.
	pulls map[string]func(repo string) githubcaptures.Answer
	// compareFails is the status a comparison of a tip and the commit answers instead.
	compareFails map[string]int
	// pullReads counts the reads of each commit's pull requests.
	pullReads map[string]int
}

func newRetentionGitHub(t *testing.T) *retentionGitHub {
	return &retentionGitHub{
		t: t, tips: []string{retentionTip}, onMain: map[string]bool{},
		pulls: map[string]func(string) githubcaptures.Answer{}, compareFails: map[string]int{}, pullReads: map[string]int{},
	}
}

func (g *retentionGitHub) next(list *[]string) string {
	value := (*list)[0]
	if len(*list) > 1 {
		*list = (*list)[1:]
	}
	return value
}

// compare answers a comparison of base and head: the results read compares a branch by its name,
// and the retention a tip by its commit.
func (g *retentionGitHub) compare(base, head string) (int, string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if status, fails := g.compareFails[head]; fails && base != "main" {
		return status, ""
	}
	carried := g.onMain[head]
	if g.carries != nil && base != "main" {
		carried = g.carries(base, head)
	}
	switch {
	case base == head:
		return http.StatusOK, "identical"
	case carried:
		return http.StatusOK, "behind"
	default:
		return http.StatusOK, "diverged"
	}
}

func (g *retentionGitHub) routes() []gitHubRoute {
	none := githubcaptures.Capture(g.t, "none.http")
	ref := githubcaptures.Capture(g.t, "ref-main.http")
	return []gitHubRoute{
		{"GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			sha := r.PathValue("sha")
			g.pullReads[sha]++
			answer := g.pulls[sha]
			g.mu.Unlock()
			if answer == nil {
				none.Serve(w)
				return
			}
			answer(r.PathValue("owner") + "/" + r.PathValue("repo")).Serve(w)
		}},
		{"GET /repos/{owner}/{repo}/pulls/{number}/commits", func(w http.ResponseWriter, _ *http.Request) {
			fmt.Fprint(w, `[]`)
		}},
		{"GET /repos/{owner}/{repo}/git/ref/heads/{branch}", func(w http.ResponseWriter, r *http.Request) {
			g.mu.Lock()
			tip := g.next(&g.tips)
			g.mu.Unlock()
			body := ref.Object(g.t)
			body["ref"] = "refs/heads/" + r.PathValue("branch")
			body["object"].(map[string]any)["sha"] = tip
			ref.WithBody(g.t, body).Serve(w)
		}},
	}
}

// pullRequest is GitHub's pull request object, the captured #6358 (githubcaptures merged.http)
// with its number, head, state and title set: merged into main where merged, at mergeCommit.
func (g *retentionGitHub) pullRequest(repo string, number int, head, state, title, mergeCommit string) map[string]any {
	object := maps.Clone(githubcaptures.Capture(g.t, "merged.http").Objects(g.t)[0])
	headOf := maps.Clone(object["head"].(map[string]any))
	headOf["sha"], headOf["ref"] = head, "legion/work"
	headOf["repo"] = map[string]any{"full_name": repo}
	baseOf := maps.Clone(object["base"].(map[string]any))
	baseOf["ref"] = "main"
	object["number"], object["head"], object["base"], object["title"], object["body"] = number, headOf, baseOf, title, ""
	object["html_url"] = fmt.Sprintf("https://github.com/%s/pull/%d", repo, number)
	object["state"], object["merged_at"], object["merge_commit_sha"] = "open", nil, nil
	if state == "merged" {
		object["state"], object["merged_at"], object["merge_commit_sha"] = "closed", "2026-11-20T12:00:00Z", mergeCommit
	}
	if state == "closed" {
		object["state"] = "closed"
	}
	return object
}

// names makes GitHub name these pull requests, in order, for commit.
func (g *retentionGitHub) names(commit string, pulls ...map[string]any) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[commit] = func(string) githubcaptures.Answer {
		listed := make([]any, len(pulls))
		for i, pull := range pulls {
			listed[i] = pull
		}
		return githubcaptures.Capture(g.t, "none.http").WithBody(g.t, listed)
	}
}

// answers makes GitHub answer commit's pull requests with answer.
func (g *retentionGitHub) answers(commit string, answer func(repo string) githubcaptures.Answer) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[commit] = answer
}

// retentionRig is a Dispatch whose results the retention judges, and its GitHub.
type retentionRig struct {
	t        *testing.T
	handler  http.Handler
	database *store.Store
	served   *server
	github   *retentionGitHub
	project  string
	issues   int
}

// newRetentionRig builds a Dispatch on the retention's GitHub, with project, whose default
// repository is retentionRepo, and its read budgets set past any fixture's pairs unless a test
// sets its own.
func newRetentionRig(t *testing.T, project string) *retentionRig {
	t.Helper()
	github := newRetentionGitHub(t)
	handler, database, served := resultsGitHubServed(t, map[string]bool{retentionRepo: true, "acme/gadgets": true}, nil, "main",
		github.compare, nil, github.routes()...)
	served.retentionPairs, served.retentionRepositories = 1000, 100
	rig := &retentionRig{t: t, handler: handler, database: database, served: served, github: github, project: project}
	issueInRepository(t, handler, project, retentionRepo, "The project's first issue")
	rig.issues = 1
	return rig
}

// issue creates an issue of the rig's project, a child of parent where parent is not "", with the
// retention's checks as its Verification document.
func (r *retentionRig) issue(title, parent string) string {
	r.t.Helper()
	body := map[string]any{"project": r.project, "title": title, "spec": "A spec\n", "force": true}
	if parent != "" {
		body["parent"] = parent
	}
	response := dispatchRequest(r.t, r.handler, http.MethodPost, "/api/v1/issues", body, "alice")
	if response.Code != http.StatusCreated {
		r.t.Fatalf("create issue %q: status=%d body=%s", title, response.Code, response.Body.String())
	}
	key := decodeBody[issueKeyAnswer](r.t, response).Key
	if parent == "" {
		uploadDocument(r.t, r.handler, "/api/v1/issues/"+key, "verification.md", retentionChecks)
	}
	return key
}

type issueKeyAnswer struct {
	Key string `json:"key"`
}

// record records one result of check at commit on issue, as role ("" for a person, who holds no
// role), and answers its id.
func (r *retentionRig) record(issue, check, role, commit string) string {
	r.t.Helper()
	response := recordResult(r.t, r.handler, issue, resultBody(check, "pass", commit, map[string]any{"role": role}))
	if response.Code != http.StatusCreated {
		r.t.Fatalf("record %s at %s on %s as %q: status=%d body=%s", check, commit, issue, role, response.Code, response.Body.String())
	}
	return decodeBody[recordedResult](r.t, response).Result.ID
}

// close sets issue done, closed age ago by the database's clock (an interval, as `8 days`).
func (r *retentionRig) close(issue, age string) {
	r.t.Helper()
	if _, err := r.database.Pool.Exec(context.Background(),
		`update issues set status = 'done', closed_at = now() - $2::interval where key = $1`, issue, age); err != nil {
		r.t.Fatalf("close %s %s ago: %v", issue, age, err)
	}
}

// pass runs one pass of the retention, logging to logs where it is not nil.
func (r *retentionRig) pass(logs io.Writer) error {
	r.t.Helper()
	if logs == nil {
		logs = io.Discard
	}
	return r.served.retainCheckResults(context.Background(), slog.New(slog.NewTextHandler(logs, nil)))
}

// runToItsEnd runs passes until the run in progress has ended, at most passes of them, and fails
// the test where it has not.
func (r *retentionRig) runToItsEnd(passes int) {
	r.t.Helper()
	for range passes {
		if err := r.pass(nil); err != nil {
			r.t.Fatalf("a retention pass: %v", err)
		}
		var ended bool
		if err := r.database.Pool.QueryRow(context.Background(),
			`select run_ended_at is not null from check_results_retention`).Scan(&ended); err != nil {
			r.t.Fatalf("read whether the run ended: %v", err)
		}
		if ended {
			return
		}
	}
	r.t.Fatalf("the retention's run did not end in %d passes", passes)
}

// stored is the ids of every stored result, sorted.
func (r *retentionRig) stored() []string {
	r.t.Helper()
	rows, err := r.database.Pool.Query(context.Background(), `select id::text from check_results order by id`)
	if err != nil {
		r.t.Fatalf("read the stored results: %v", err)
	}
	defer rows.Close()
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			r.t.Fatalf("read a stored result: %v", err)
		}
		ids = append(ids, id)
	}
	return ids
}

// held is the held pairs, as `<issue> <repository> <commit> <reason>` lines, sorted.
func (r *retentionRig) held() []string {
	r.t.Helper()
	rows, err := r.database.Pool.Query(context.Background(),
		`select issue_key || ' ' || repository || ' ' || commit_sha || ' ' || reason from check_results_retention_held order by 1`)
	if err != nil {
		r.t.Fatalf("read the held pairs: %v", err)
	}
	defer rows.Close()
	var held []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			r.t.Fatalf("read a held pair: %v", err)
		}
		held = append(held, line)
	}
	return held
}

// bytesAResult is the mean bytes the text of a stored result takes (the columns W0's production
// read sums), and how many results are stored.
func (r *retentionRig) bytesAResult() (float64, int) {
	r.t.Helper()
	var bytes float64
	var rows int
	if err := r.database.Pool.QueryRow(context.Background(), `
		select coalesce(avg(pg_column_size(observed) + pg_column_size(run) + pg_column_size(negative_control)
		                    + pg_column_size(surface) + pg_column_size(actor) + pg_column_size(screenshots)), 0), count(*)
		  from check_results`).Scan(&bytes, &rows); err != nil {
		r.t.Fatalf("measure the stored results: %v", err)
	}
	return bytes, rows
}

// requireRetained fails naming each result of want that is not stored, and each stored result of
// all that want does not hold.
func requireRetained(t *testing.T, stored, all, want []string, names map[string]string) {
	t.Helper()
	var missing, extra []string
	for _, id := range want {
		if !slices.Contains(stored, id) {
			missing = append(missing, names[id])
		}
	}
	for _, id := range all {
		if slices.Contains(stored, id) && !slices.Contains(want, id) {
			extra = append(extra, names[id])
		}
	}
	sort.Strings(missing)
	sort.Strings(extra)
	if len(missing) > 0 || len(extra) > 0 {
		t.Fatalf("after the retention, these results the rule keeps are gone:\n\t%s\nand these results the rule deletes are stored:\n\t%s",
			strings.Join(missing, "\n\t"), strings.Join(extra, "\n\t"))
	}
}

// The rule, row by row: each fixture result is named by its case, and the test holds the store to
// exactly the results the rule keeps after the run. Every superseded before_merge result of two
// issues done a week ago, at a commit off the default branch that GitHub names no open or merged
// pull request for, goes; each check's newest result for each role (the empty role a role), a
// result at a stored merged head or open pull request's head, a squash merge's head and its
// after_merge result at the merge commit, every after_merge and default_branch result, a result
// whose event is missing or names no `when`, and every result of an issue that is open, reopened
// or closed less than a week ago, or recorded by such an issue against an old one's check, stays.
// A check reworded after a result is judged by the `when` the result's event recorded, a result
// closed exactly a week ago goes, re-runs at one commit leave the newest, and a retracted result
// goes with its retraction.
func TestTheResultRetentionDeletesExactlyTheRowsItsRuleNames(t *testing.T) {
	t.Parallel()
	rig := newRetentionRig(t, "RETR")
	names := map[string]string{}
	var all, keep []string
	add := func(id, name string, kept bool) {
		names[id] = name
		all = append(all, id)
		if kept {
			keep = append(keep, id)
		}
	}
	c := retentionCommit

	superseded := rig.issue("Superseded results", "")
	add(rig.record(superseded, "k1", "implementer", c(1)), "a superseded result at a commit GitHub names no pull request for", false)
	add(rig.record(superseded, "k1", "implementer", c(2)), "the newest result of its check and role", true)

	mergedHead := rig.issue("A merged head", "")
	writeHead(t, rig.database, retentionRepo, 31, c(3), "merged", mergedHead)
	add(rig.record(mergedHead, "k1", "implementer", c(3)), "a superseded result at a stored merged head", true)
	add(rig.record(mergedHead, "k1", "implementer", c(4)), "the newest result after a merged head", true)

	openHead := rig.issue("An open head", "")
	writeHead(t, rig.database, retentionRepo, 41, c(5), "open", openHead)
	add(rig.record(openHead, "k1", "implementer", c(5)), "a superseded result at a stored open pull request's head", true)
	add(rig.record(openHead, "k1", "implementer", c(6)), "the newest result after an open head", true)

	squash := rig.issue("A squash merge", "")
	writeKnownMergeOnBase(t, rig.database, retentionRepo, 51, c(7), squash, "main", c(9))
	rig.github.onMain[c(9)] = true
	add(rig.record(squash, "k1", "implementer", c(7)), "a superseded result at a squash merge's head", true)
	add(rig.record(squash, "k1", "implementer", c(8)), "the newest result after a squash merge", true)
	add(rig.record(squash, "k2", "implementer", c(9)), "a superseded after_merge result at a squash merge's commit", true)
	add(rig.record(squash, "k2", "implementer", c(9)), "the newest after_merge result at the merge commit", true)

	later := rig.issue("After-merge and default-branch results", "")
	add(rig.record(later, "k2", "implementer", c(10)), "a superseded after_merge result", true)
	add(rig.record(later, "k2", "implementer", c(11)), "the newest after_merge result", true)
	add(rig.record(later, "k5", "implementer", c(10)), "a superseded default_branch result", true)
	add(rig.record(later, "k5", "implementer", c(12)), "the newest default_branch result", true)

	events := rig.issue("Results whose events say nothing", "")
	noSeq := rig.record(events, "k1", "implementer", c(13))
	add(noSeq, "a superseded result with no event_seq", true)
	noWhen := rig.record(events, "k1", "implementer", c(14))
	add(noWhen, "a superseded result whose event names no when", true)
	add(rig.record(events, "k1", "implementer", c(15)), "the newest result after those", true)
	if _, err := rig.database.Pool.Exec(context.Background(), `update check_results set event_seq = null where id = $1`, noSeq); err != nil {
		t.Fatalf("forget the event of a result: %v", err)
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `
		update events e set payload = e.payload - 'when'
		  from check_results r where r.id = $1 and e.issue_key = r.check_issue_key and e.seq = r.event_seq`, noWhen); err != nil {
		t.Fatalf("take the when out of a result's event: %v", err)
	}

	reworded := rig.issue("A check reworded after its result", "")
	add(rig.record(reworded, "k1", "implementer", c(16)), "a superseded result recorded while its check was before_merge", false)
	uploadDocument(t, rig.handler, "/api/v1/issues/"+reworded, "verification.md", retentionChecksReworded)
	add(rig.record(reworded, "k1", "implementer", c(17)), "the newest result of the reworded check", true)

	week := rig.issue("Closed exactly a week ago", "")
	add(rig.record(week, "k1", "implementer", c(18)), "a superseded result of an issue closed exactly a week ago", false)
	add(rig.record(week, "k1", "implementer", c(19)), "the newest result of an issue closed exactly a week ago", true)
	almost := rig.issue("Closed a week ago less an hour", "")
	add(rig.record(almost, "k1", "implementer", c(20)), "a superseded result of an issue closed six days and 23 hours ago", true)
	add(rig.record(almost, "k1", "implementer", c(21)), "the newest result of an issue closed six days and 23 hours ago", true)

	open := rig.issue("An open issue", "")
	add(rig.record(open, "k1", "implementer", c(22)), "a superseded result of an open issue", true)
	add(rig.record(open, "k1", "implementer", c(23)), "the newest result of an open issue", true)
	reopened := rig.issue("A reopened issue", "")
	add(rig.record(reopened, "k1", "implementer", c(24)), "a superseded result of a reopened issue", true)
	add(rig.record(reopened, "k1", "implementer", c(25)), "the newest result of a reopened issue", true)

	type family struct {
		name, parentAge, childAge string
		kept                      bool
	}
	parents := map[string]string{}
	for i, f := range []family{
		{"the child open and the parent old", "8 days", "", true},
		{"the child old and the parent open", "", "8 days", true},
		{"the child closed two days ago", "8 days", "2 days", true},
		{"both old", "8 days", "8 days", false},
	} {
		parent := rig.issue("A parent: "+f.name, "")
		child := rig.issue("A child: "+f.name, parent)
		add(rig.record(child, "k1", "implementer", c(30+2*i)), "a child's superseded result against its parent's check, "+f.name, f.kept)
		add(rig.record(parent, "k1", "implementer", c(31+2*i)), "the parent's newest result, "+f.name, true)
		parents[parent], parents[child] = f.parentAge, f.childAge
	}

	reruns := rig.issue("Re-runs at one commit", "")
	add(rig.record(reruns, "k1", "implementer", c(40)), "the first re-run at one commit", false)
	add(rig.record(reruns, "k1", "implementer", c(40)), "the second re-run at one commit", false)
	add(rig.record(reruns, "k1", "implementer", c(40)), "the last re-run at one commit", true)

	roles := rig.issue("Three roles", "")
	add(rig.record(roles, "k1", "implementer", c(41)), "the implementer's superseded result", false)
	add(rig.record(roles, "k1", "tester", c(41)), "the tester's superseded result", false)
	add(rig.record(roles, "k1", "", c(41)), "a person's superseded result, of the empty role", false)
	add(rig.record(roles, "k1", "implementer", c(42)), "the implementer's newest result", true)
	add(rig.record(roles, "k1", "tester", c(43)), "the tester's newest result", true)
	add(rig.record(roles, "k1", "", c(44)), "a person's newest result, of the empty role", true)

	retracted := rig.issue("A retracted result", "")
	retractedID := rig.record(retracted, "k1", "implementer", c(45))
	add(retractedID, "a superseded result that was retracted", false)
	add(rig.record(retracted, "k1", "implementer", c(46)), "the newest result after a retracted one", true)
	if response := dispatchRequest(t, rig.handler, http.MethodPost, "/api/v1/results/"+retractedID+"/retract",
		map[string]any{"reason": "The run read the wrong build."}, "alice"); response.Code != http.StatusCreated {
		t.Fatalf("retract a result: status=%d body=%s", response.Code, response.Body.String())
	}

	for _, issue := range []string{superseded, mergedHead, openHead, squash, later, events, reworded, roles, reruns, retracted, reopened} {
		rig.close(issue, "8 days")
	}
	rig.close(week, "7 days")
	rig.close(almost, "6 days 23 hours")
	for issue, age := range parents {
		if age != "" {
			rig.close(issue, age)
		}
	}
	if _, err := rig.database.Pool.Exec(context.Background(), `update issues set status = 'todo' where key = $1`, reopened); err != nil {
		t.Fatalf("reopen %s: %v", reopened, err)
	}

	before, rows := rig.bytesAResult()
	rig.runToItsEnd(5)
	after, left := rig.bytesAResult()
	t.Logf("the fixture's results: %d before the run at %.0f bytes a result, %d after it at %.0f bytes a result", rows, before, left, after)

	requireRetained(t, rig.stored(), all, keep, names)
	var retractions int
	if err := rig.database.Pool.QueryRow(context.Background(),
		`select count(*) from check_result_retractions where result_id = $1`, retractedID).Scan(&retractions); err != nil || retractions != 0 {
		t.Fatalf("the deleted result's retractions = %d, %v; want none, gone with the result", retractions, err)
	}
	if held := rig.held(); !slices.Contains(held, openHead+" "+retentionRepo+" "+c(5)+" "+heldOpenPullRequest) {
		t.Fatalf("the held pairs are %q; want %s's pair at its open pull request's head held for it", held, openHead)
	}
}
