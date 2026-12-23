package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cappedPull is pull request 62, open at pastHeadCommit on a branch whose title and messages name
// no issue, as GitHub serves a history past its 10,000-commit cap: a chain of n commits on
// cappedBase holding unheadedCommit, whose count and comparison total stop at 10,000, whose
// comparison lists the newest 10,000 by committer date over 40 pages with the true count as
// ahead_by, and whose commit list is the newest 250. The commits the comparison leaves out come
// from comparisons of cappedBase with an edge, and their dates from GraphQL.
type cappedPull struct {
	n       int
	commits []map[string]any
	index   map[string]int
	// gap, where set, sees each comparison of an edge before it is answered, and drop, where set,
	// is a commit every comparison of an edge leaves out.
	gap  func(r *http.Request)
	drop string
}

const cappedBase = "c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7c7"

var cappedStart = time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)

func newCappedPull(n int) *cappedPull {
	p := &cappedPull{n: n, index: map[string]int{}}
	parent := cappedBase
	for i := range n {
		sha := fmt.Sprintf("c8%038x", i)
		switch i {
		case n - 1:
			sha = pastHeadCommit
		case n - 150:
			sha = unheadedCommit
		}
		p.commits = append(p.commits, map[string]any{"sha": sha, "parents": []any{map[string]any{"sha": parent}},
			"commit": map[string]any{"message": fmt.Sprintf("step %d", i), "committer": map[string]any{"date": p.at(i).Format(time.RFC3339)}}})
		p.index[sha] = i
		parent = sha
	}
	return p
}

// at is the committer date of the i-th commit, a minute apart, and of the base before them all.
func (p *cappedPull) at(i int) time.Time {
	return cappedStart.Add(time.Duration(i) * time.Minute)
}

// serve makes rig's GitHub answer p.
func (p *cappedPull) serve(t *testing.T, rig *discoveryRig) {
	t.Helper()
	rig.github.answer(pullsKey(parityRepo, unheadedCommit), discoveryAnswered(fmt.Sprintf(`[{"number":62,"title":"Tidy the build","body":"","html_url":"https://github.com/%s/pull/62",
		"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
		"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}]`, parityRepo, pastHeadCommit, parityRepo)))
	rig.github.answer(messagesKey(parityRepo, 62), cappedJSON(t, p.commits[p.n-250:]))
	rig.github.answer(parityPull+" of "+parityRepo, cappedJSON(t, map[string]any{
		"number": 62, "title": "Tidy the build", "body": "", "html_url": "https://github.com/" + parityRepo + "/pull/62",
		"state": "open", "merged": false, "updated_at": "2026-11-05T07:15:08Z", "commits": 10_000,
		"head": map[string]any{"ref": "legion/x", "sha": pastHeadCommit, "repo": map[string]any{"full_name": parityRepo}},
		"base": map[string]any{"ref": "main", "sha": cappedBase, "repo": map[string]any{"full_name": parityRepo}},
	}))
	rig.github.holds(func(w http.ResponseWriter, r *http.Request, key string) bool {
		switch {
		case strings.HasPrefix(key, parityGraphQL):
			p.dates(t, w, r)
		case key == parityCompare+" of "+parityRepo:
			p.compare(t, w, r)
		default:
			return false
		}
		return true
	})
}

func (p *cappedPull) compare(t *testing.T, w http.ResponseWriter, r *http.Request) {
	_, tip := compareSides(r)
	compared := p.commits
	if tip != pastHeadCommit {
		if p.gap != nil {
			p.gap(r)
		}
		compared = nil
		if i, held := p.index[tip]; held {
			compared = slices.DeleteFunc(slices.Clone(p.commits[:i+1]), func(commit map[string]any) bool { return commit["sha"] == p.drop })
		}
	}
	window := compared[max(0, len(compared)-10_000):]
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	page = max(page, 1)
	from, to := min((page-1)*250, len(window)), min(page*250, len(window))
	answer := map[string]any{"status": "ahead", "total_commits": len(window), "ahead_by": len(compared),
		"merge_base_commit": map[string]any{"sha": cappedBase}, "commits": window[from:to]}
	if len(compared) == 0 {
		answer["status"] = "identical"
	}
	cappedJSON(t, answer).write(w)
}

func (p *cappedPull) dates(t *testing.T, w http.ResponseWriter, r *http.Request) {
	var body struct {
		Variables map[string]any `json:"variables"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		t.Errorf("decode the GraphQL query: %v", err)
	}
	repository := map[string]any{}
	for name, value := range body.Variables {
		sha, asked := value.(string)
		if !asked || !strings.HasPrefix(name, "s") {
			continue
		}
		at := cappedStart.Add(-time.Hour)
		if i, held := p.index[sha]; held {
			at = p.at(i)
		}
		repository["c"+strings.TrimPrefix(name, "s")] = map[string]any{"oid": sha, "committedDate": at.Format(time.RFC3339)}
	}
	cappedJSON(t, map[string]any{"data": map[string]any{"repository": repository}}).write(w)
}

func cappedJSON(t *testing.T, body any) discoveryAnswer {
	t.Helper()
	text, err := json.Marshal(body)
	if err != nil {
		t.Fatalf("encode %T: %v", body, err)
	}
	return discoveryAnswered(string(text))
}

// TestACutWritersReadFinishesAHistoryPastGitHubsCap: a writer's results read whose caller leaves
// while the history of a pull request past GitHub's cap is being read goes on reading it, since a
// writer's fetches outlive its caller to the read's GitHub deadline, and keeps it: the next
// writer's read answers the pass at that pull request's commit as standing and asks GitHub for no
// page of its history. A read-only caller's read that its caller leaves keeps nothing, so the next
// read reads the history again.
func TestACutWritersReadFinishesAHistoryPastGitHubsCap(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		caller discoveryCaller
		kept   bool
	}{
		{name: "a writer's read", caller: discoveryWriter, kept: true},
		{name: "a read-only caller's read", caller: discoveryReadOnly, kept: false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig, _ := newDiscoveryIssue(t, fixtureAppPEM(t), true)
			rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
			pull := newCappedPull(10_844)
			var once sync.Once
			gapAsked, left := make(chan struct{}), make(chan struct{})
			pull.gap = func(*http.Request) {
				once.Do(func() {
					close(gapAsked)
					<-left
				})
			}
			pull.serve(t, rig)
			reading, leave := context.WithCancel(t.Context())
			response := rig.startAt(t, reading, row.caller, noCommitNamed)
			testwait.Receive(t, "the cut read to ask for the history's gap", gapAsked)
			leave()
			close(left)
			testwait.Receive(t, "the cut read to answer", response)
			before := rig.github.snapshot()
			again, asked := rig.read(t, discoveryWriter, "the next writer's read")
			comparisons := asked[parityCompare+" of "+parityRepo]
			if row.kept && comparisons != 0 {
				t.Fatalf("the next read asked %d comparison pages (%v), want none: the cut read kept the history", comparisons, rig.github.since(before))
			}
			if !row.kept && comparisons == 0 {
				t.Fatalf("the next read asked no comparison page, want the history read again: a read-only caller's cut read keeps nothing")
			}
			if summary := rig.summary(again); !strings.Contains(summary, "k1 compared with [pull request 51 at 1111111], pass_stands yes") {
				t.Fatalf("the next read answered %s, want k1's pass standing", summary)
			}
		})
	}
}

// TestAResultsReadTakesAnIssuesOwnHeadAtGitHubsCapThatAReconcileLeftToIt: pull request 62, credited
// to the rig's issue at an earlier head and now past GitHub's cap, whose trailer naming the issue
// is among the commits the comparison leaves out, is read with no results read's
// history deadline, as the reconcile's pass over stale heads reads it
// (delivery.Attributor.RefreshPullRequestHead), which writes its new head read and incomplete and
// keeps its issue. The next writer's results read reads its history, as an unproven head of the
// issue (resolveUnproven), and answers k1's pass at its head as standing. Its control is a stamp at that
// write's read time, which the results path reads as a refusal and skips the head on for an hour
// (refusedRecently).
func TestAResultsReadTakesAnIssuesOwnHeadAtGitHubsCapThatAReconcileLeftToIt(t *testing.T) {
	t.Parallel()
	rig := newDiscoveryRig(t, fixtureAppPEM(t), "FCR")
	rig.upload(t, parityBeforeMergeCheck)
	rig.record(t, "k1's pass at the capped head", "k1", "pass", pastHeadCommit)
	pull := newCappedPull(10_844)
	pull.commits[10]["commit"].(map[string]any)["message"] = "step 10\n\nDispatch: " + rig.issue
	pull.serve(t, rig)
	storeParityHead(t, rig.stack.rig.database, 62, headCommit, rig.issue, time.Date(2026, 11, 5, 7, 0, 0, 0, time.UTC))
	pool := rig.served.deps.Store.Pool
	if err := delivery.NewAttributor().RefreshPullRequestHead(t.Context(), pool, rig.served.deps.GitHub, nil, nil, parityRepo, 62, time.Now()); err != nil {
		t.Fatalf("the read with no history deadline: %v", err)
	}
	var head, issue string
	var complete bool
	if err := pool.QueryRow(t.Context(), `select head_sha, coalesce(issue_key, ''), attribution_complete from pull_request_heads
		where repo = $1 and number = 62`, parityRepo).Scan(&head, &issue, &complete); err != nil {
		t.Fatalf("read the head of #62: %v", err)
	}
	if head != pastHeadCommit || issue != rig.issue || complete {
		t.Fatalf("after the read with no history deadline #62 is at %s, credited to %q, complete = %t; want it at %s, credited to %s, incomplete", head, issue, complete, pastHeadCommit, rig.issue)
	}
	read, asked := rig.read(t, discoveryWriter, "the next writer's read")
	if summary := rig.summary(read); !strings.Contains(summary, "k1 compared with [pull request 62 at c4c4c4c], pass_stands yes") || asked[parityCompare+" of "+parityRepo] == 0 {
		t.Fatalf("the read answered %s and asked GitHub %v, want it to read #62's history and k1's pass at its head to stand", summary, asked)
	}
}

// TestAResultsReadSparesAHistoryAtGitHubsCapItCouldNotReadForTheSettleHour: pull request 62 is past
// GitHub's cap, and the comparisons of its gap leave a commit out, so its history never adds up at
// that head. k1's pass is at a commit of it: an older commit, where the pull request is attributed
// by no link, branch or body trailer, as the pull requests this read exists for are; or its head,
// where an earlier read credited the pull request to the issue at an earlier head. The server
// holds the process's memo of histories. A writer's results read reads the history and answers
// the pass not known. A writer's read six minutes later, past a claim's span
// (delivery.CommitPullReadStaleAfter), asks GitHub for no page of the comparison and answers it not
// known still, since the process holds the failure for the settle hour
// (delivery.CommitPullSettledFor); a read past that hour reads the history again. Its control is
// no such hold.
func TestAResultsReadSparesAHistoryAtGitHubsCapItCouldNotReadForTheSettleHour(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		commit string
		own    bool
	}{
		{name: "at an unattributed pull request's older commit", commit: unheadedCommit},
		{name: "at the head of the issue's own pull request", commit: pastHeadCommit, own: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newDiscoveryRigWith(t, fixtureAppPEM(t), "FCH", func(options *testServerOptions) {
				options.commitHistories = delivery.NewCommitHistories()
			})
			rig.upload(t, parityBeforeMergeCheck)
			rig.record(t, "k1's pass at the capped pull request", "k1", "pass", row.commit)
			pull := newCappedPull(10_844)
			pull.drop = pull.commits[5]["sha"].(string)
			pull.serve(t, rig)
			if row.own {
				rig.github.answer(pullsKey(parityRepo, pastHeadCommit), discoveryAnswered(fmt.Sprintf(`[{"number":62,"title":"Tidy the build","body":"","html_url":"https://github.com/%s/pull/62",
					"state":"open","merged":false,"updated_at":"2026-11-05T07:15:08Z",
					"head":{"ref":"legion/x","sha":%q,"repo":{"full_name":%q}},"base":{"ref":"main"}}]`, parityRepo, pastHeadCommit, parityRepo)))
				storeParityHead(t, rig.stack.rig.database, 62, headCommit, rig.issue, time.Date(2026, 11, 5, 7, 0, 0, 0, time.UTC))
			}
			compare := parityCompare + " of " + parityRepo
			for _, read := range []struct {
				after time.Duration
				what  string
				reads bool
			}{
				{what: "the first writer's read", reads: true},
				{after: 6 * time.Minute, what: "a writer's read six minutes later", reads: false},
				{after: delivery.CommitPullSettledFor, what: "a writer's read past the settle hour", reads: true},
			} {
				rig.clock.advance(read.after)
				answered, asked := rig.read(t, discoveryWriter, read.what)
				if summary := rig.summary(answered); !strings.Contains(summary, "pass_stands unknown") || (asked[compare] > 0) != read.reads {
					t.Fatalf("%s answered %s and asked GitHub %v; want k1's pass unknown, and the history read = %t", read.what, summary, asked, read.reads)
				}
			}
		})
	}
}
