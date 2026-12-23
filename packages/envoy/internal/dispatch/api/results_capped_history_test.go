package api

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/testwait"
)

// cappedPull is pull request 62, open at pastHeadCommit on a branch whose title and messages name
// no issue, as GitHub serves a history past its 10,000-commit cap: a chain of n commits on
// cappedBase holding unheadedCommit, whose count and comparison total stop at 10,000, whose
// comparison lists the first 10,000 of its walk, here the newest by committer date, over 40 pages
// with the true count as ahead_by, and whose commit list is the newest 250. The commits the
// comparison leaves out come from comparisons of cappedBase with an edge, and their dates from
// GraphQL.
type cappedPull struct {
	n       int
	commits []map[string]any
	index   map[string]int
	// gap, where set, sees each comparison of an edge before it is answered, and drop, where set,
	// is a commit every comparison of an edge leaves out.
	gap  func(r *http.Request)
	drop string
	// heads counts the pages 1 of the head's comparison GitHub answered, and pages every page of a
	// comparison of the pull request's history, the head's and its gap's, each from cappedBase.
	heads, pages atomic.Int32
	// seen, where set, sees the key of each request before it is answered.
	seen func(key string)
	// gapCut is sent to where holdGap's held comparison ends with its request rather than at free.
	gapCut chan struct{}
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
		if p.seen != nil {
			p.seen(key)
		}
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
	base, tip := compareSides(r)
	compared := p.commits
	if base == cappedBase {
		p.pages.Add(1)
	}
	if tip == pastHeadCommit && r.URL.Query().Get("page") == "1" {
		p.heads.Add(1)
	}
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

// holdGap makes p hold the first comparison of an edge until free closes or the request ends, and
// answers a channel closed once it is asked.
func (p *cappedPull) holdGap(free <-chan struct{}) <-chan struct{} {
	var once sync.Once
	gapAsked := make(chan struct{})
	p.gapCut = make(chan struct{}, 1)
	p.gap = func(r *http.Request) {
		once.Do(func() {
			close(gapAsked)
			select {
			case <-free:
			case <-r.Context().Done():
				p.gapCut <- struct{}{}
			}
		})
	}
	return gapAsked
}

// startNow begins one read of the rig's issue's results by caller under ctx at once, beside the
// reads and loads under way, where start first waits for every background write to land.
func (r *discoveryRig) startNow(t *testing.T, ctx context.Context, caller discoveryCaller) <-chan *httptest.ResponseRecorder {
	t.Helper()
	request := r.caller.presenting(t, http.MethodGet, "/api/v1/issues/"+r.issue+"/results", caller.token, nil).WithContext(ctx)
	response := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		answer := httptest.NewRecorder()
		r.stack.rig.handler.ServeHTTP(answer, request)
		response <- answer
	}()
	return response
}

// ownHeadStanding is k1's answer where its pass at pull request 62's head stands.
const ownHeadStanding = "k1 compared with [pull request 62 at c4c4c4c], pass_stands yes"

// ownHeadRig is a rig of project with the process's memo of histories, whose issue's k1 holds a
// pass at pull's head, pull request 62, which an earlier read credited to the issue at an earlier
// head, and whose commit naming the issue in a trailer is among the commits the comparison leaves
// out.
func ownHeadRig(t *testing.T, project string, pull *cappedPull) *discoveryRig {
	t.Helper()
	rig := newDiscoveryRigWith(t, fixtureAppPEM(t), project, func(options *testServerOptions) {
		options.commitHistories = delivery.NewCommitHistories()
	})
	rig.upload(t, parityBeforeMergeCheck)
	rig.record(t, "k1's pass at the capped head", "k1", "pass", pastHeadCommit)
	pull.commits[10]["commit"].(map[string]any)["message"] = "step 10\n\nDispatch: " + rig.issue
	storeParityHead(t, rig.stack.rig.database, 62, headCommit, rig.issue, time.Date(2026, 11, 5, 7, 0, 0, 0, time.UTC))
	return rig
}

// leaveOwnHeadUnproven reads pull request 62 with no results read's history deadline, as the
// reconcile's pass over stale heads reads it, which writes its new head unproven: the row a results
// read refreshes (resolveUnproven).
func leaveOwnHeadUnproven(t *testing.T, rig *discoveryRig) {
	t.Helper()
	if err := delivery.NewAttributor().RefreshPullRequestHead(t.Context(), rig.served.deps.Store.Pool, rig.served.deps.GitHub, nil, nil, parityRepo, 62, time.Now()); err != nil {
		t.Fatalf("the read with no history deadline: %v", err)
	}
}

// TestACutWritersReadLeavesItsLoadOfAHistoryPastGitHubsCapReading: a writer's results read that
// meets a history past GitHub's cap starts the process's load of it, which runs on the server's
// lifetime rather than the read's. Its caller cuts the read while the load reads the history's
// gap, as the Legion daemon cuts each close read at 10 s; the load reads on and keeps the history,
// so the next writer's read asks GitHub for no page of the comparison and answers the pass at that
// pull request's commit as standing. That holds on both routes such a read takes: a result
// commit's pull requests, read through, and the issue's own head, which the read refreshes
// (resolveUnproven). Its control is a load run on the context of the read that started it, which
// fails the issue's own head; the read-through's fetch outlives its caller (prefetchCommitPulls),
// so its load reads on under that control too.
func TestACutWritersReadLeavesItsLoadOfAHistoryPastGitHubsCapReading(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		rig   func(t *testing.T, pull *cappedPull) *discoveryRig
		stand string
		// served, where set, runs once the rig's GitHub answers the pull request.
		served func(t *testing.T, rig *discoveryRig)
	}{
		{name: "a result commit's pull requests", stand: "k1 compared with [pull request 51 at 1111111], pass_stands yes",
			rig: func(t *testing.T, _ *cappedPull) *discoveryRig {
				rig := newDiscoveryRigWith(t, fixtureAppPEM(t), "FCW", func(options *testServerOptions) {
					options.commitHistories = delivery.NewCommitHistories()
				})
				rig.upload(t, siblingChecks)
				writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
				rig.record(t, passAtHead, "k1", "pass", headCommit)
				rig.record(t, failAtHead, "k3", "fail", headCommit)
				rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
				return rig
			}},
		{name: "the issue's own head", stand: ownHeadStanding,
			rig:    func(t *testing.T, pull *cappedPull) *discoveryRig { return ownHeadRig(t, "FCX", pull) },
			served: leaveOwnHeadUnproven},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pull := newCappedPull(10_844)
			rig := row.rig(t, pull)
			free := make(chan struct{})
			gapAsked := pull.holdGap(free)
			pull.serve(t, rig)
			if row.served != nil {
				row.served(t, rig)
			}
			reading, cut := context.WithCancel(t.Context())
			response := rig.startAt(t, reading, discoveryWriter, noCommitNamed)
			testwait.Receive(t, "the load to ask for the history's gap", gapAsked)
			cut()
			close(free)
			testwait.Receive(t, "the cut read to answer", response)
			// The load the cut read started ends among the server's background work.
			settleAndQuiesce(t, rig.stack.rig, rig.stack.documentClock)
			before := pull.pages.Load()
			again, _ := rig.read(t, discoveryWriter, "the next writer's read")
			if pages := pull.pages.Load() - before; pages != 0 {
				t.Fatalf("the next read asked %d pages of the history's comparisons, want none: the load the cut read started kept the history", pages)
			}
			if summary := rig.summary(again); !strings.Contains(summary, row.stand) {
				t.Fatalf("the next read answered %s, want %s", summary, row.stand)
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

// TestAReadOnlyResultsReadAtGitHubsCapStartsNoLoad: a read-only caller's results read keeps
// nothing in the process's caches, so it starts no load of a history past GitHub's cap: where none
// runs, it asks GitHub for no page of the comparison and answers k1's pass at an older commit of
// the pull request not known, where a writer's read loads the history and answers it standing, the
// one answer of a read-only read that a writer's read does not give (plan D32). Where a writer's
// load of the history runs, as one a writer's refresh of the issue's own head starts, a read-only
// read of that head joins it: it waits for the load rather than answering at once, and both reads
// answer the pass at the head standing from the one load, which asks GitHub for the comparison
// once. Its controls are a read-only caller that starts a load and one that joins none.
func TestAReadOnlyResultsReadAtGitHubsCapStartsNoLoad(t *testing.T) {
	t.Parallel()
	const standing = "k1 compared with [pull request 51 at 1111111], pass_stands yes"
	newRig := func(t *testing.T) (*discoveryRig, *cappedPull) {
		t.Helper()
		rig := newDiscoveryRigWith(t, fixtureAppPEM(t), "FCO", func(options *testServerOptions) {
			options.commitHistories = delivery.NewCommitHistories()
		})
		rig.upload(t, siblingChecks)
		writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
		rig.record(t, passAtHead, "k1", "pass", headCommit)
		rig.record(t, failAtHead, "k3", "fail", headCommit)
		rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
		return rig, newCappedPull(10_844)
	}
	t.Run("with no load running", func(t *testing.T) {
		t.Parallel()
		rig, pull := newRig(t)
		pull.serve(t, rig)
		readOnly, _ := rig.read(t, discoveryReadOnly, "the read-only caller's read")
		if summary := rig.summary(readOnly); strings.Contains(summary, standing) || pull.pages.Load() != 0 {
			t.Fatalf("the read-only read answered %s after %d pages of the history's comparisons; want k1's pass not known, and none", summary, pull.pages.Load())
		}
		writer, _ := rig.read(t, discoveryWriter, "a writer's read")
		if summary := rig.summary(writer); !strings.Contains(summary, standing) || pull.pages.Load() == 0 {
			t.Fatalf("the writer's read answered %s after %d pages of the history's comparisons; want it to load the history and k1's pass standing", summary, pull.pages.Load())
		}
	})
	t.Run("during a writer's load", func(t *testing.T) {
		t.Parallel()
		pull := newCappedPull(10_844)
		rig := ownHeadRig(t, "FCJ", pull)
		free := make(chan struct{})
		gapAsked := pull.holdGap(free)
		pull.serve(t, rig)
		leaveOwnHeadUnproven(t, rig)
		writing := rig.startAt(t, t.Context(), discoveryWriter, noCommitNamed)
		testwait.Receive(t, "the writer's load to ask for the history's gap", gapAsked)
		// The read-only read reads pull request 62 before its history, as the writer's did.
		var pulls atomic.Int32
		readOnlyPull := make(chan struct{})
		pull.seen = func(key string) {
			if key == parityPull+" of "+parityRepo && pulls.Add(1) == 1 {
				close(readOnlyPull)
			}
		}
		reading := rig.startNow(t, t.Context(), discoveryReadOnly)
		testwait.Receive(t, "the read-only read to read the pull request", readOnlyPull)
		testwait.Quiet(t, "the read-only read while the writer's load reads the gap", reading, time.Second,
			"no state shows a read waiting on a load, and a read that joins none answers once it has read the commit list")
		close(free)
		for _, read := range []struct {
			response <-chan *httptest.ResponseRecorder
			caller   discoveryCaller
			what     string
		}{
			{writing, discoveryWriter, "the writer's read"},
			{reading, discoveryReadOnly, "the read-only read"},
		} {
			answered := rig.finish(t, testwait.Receive(t, read.what, read.response), read.caller, read.what)
			if summary := rig.summary(answered); !strings.Contains(summary, ownHeadStanding) {
				t.Fatalf("%s answered %s, want %s", read.what, summary, ownHeadStanding)
			}
		}
		if heads := pull.heads.Load(); heads != 1 {
			t.Fatalf("GitHub answered page 1 of the head's comparison %d times, want once, for the one load", heads)
		}
	})
}

// TestEightWritersWaitingOnALoadAtGitHubsCapLeaveItToRun: a load of a history past GitHub's cap
// takes none of the server's eight results slots (takeResultsRead). Eight writers' results reads
// of a result at an older commit of such a pull request fill every slot, each waiting on the one
// load of its history, and the load still reads the history, so all eight answer the pass
// standing. While they wait, none of them holds a database connection, so the reads that wait on
// a load do not keep other requests off the pool. Its controls are a load that takes a results
// slot, and a writer that holds a connection while it waits.
func TestEightWritersWaitingOnALoadAtGitHubsCapLeaveItToRun(t *testing.T) {
	t.Parallel()
	rig := newDiscoveryRigWith(t, fixtureAppPEM(t), "FCE", func(options *testServerOptions) {
		options.commitHistories = delivery.NewCommitHistories()
	})
	rig.upload(t, siblingChecks)
	writeKnownMergeOnBase(t, rig.stack.rig.database, parityRepo, 51, headCommit, rig.issue, "main", mergeCommit)
	rig.record(t, passAtHead, "k1", "pass", headCommit)
	rig.record(t, failAtHead, "k3", "fail", headCommit)
	rig.record(t, passAtUnheaded, "k1", "pass", unheadedCommit)
	pull := newCappedPull(10_844)
	free := make(chan struct{})
	gapAsked := pull.holdGap(free)
	// The history, and so its load, is learned only from GitHub's answer for the commit's pull
	// requests, so a request for it before all eight reads hold a results slot is the race this row
	// must not run.
	allIn := make(chan struct{})
	pull.seen = func(key string) {
		if key != pullsKey(parityRepo, unheadedCommit) {
			return
		}
		select {
		case <-allIn:
		default:
			t.Errorf("GitHub was asked for the pull requests of %s before all eight reads held a results slot", unheadedCommit)
		}
	}
	pull.serve(t, rig)
	settleAndQuiesce(t, rig.stack.rig, rig.stack.documentClock)
	served := rig.served
	if err := served.takeResultsRead(t.Context()); err != nil {
		t.Fatalf("take a results slot: %v", err)
	}
	<-served.resultsReads
	// Each read waits, inside its slot and before it asks GitHub for the commit's pull requests, by
	// its prefetch (resultsFetchRefused) or its walk (resultsReadingThrough), until all eight hold
	// one, so no load starts before every slot is taken.
	waitAllIn := func() {
		select {
		case <-allIn:
		case <-t.Context().Done():
		}
	}
	served.resultsFetchRefused = func(string, string) bool {
		waitAllIn()
		return false
	}
	served.resultsReadingThrough = func(context.Context, string, string) { waitAllIn() }
	// Each read spends its DPoP proof within that one statement's bound (dpopreplay's
	// proofSpendTimeout), and on a busy machine a connection the pool must open for it can take
	// longer, so the pool opens the reads' connections before they start.
	pool := rig.stack.rig.database.Pool
	opened := make([]interface{ Release() }, 2*resultsComputationConcurrency)
	for index := range opened {
		connection, err := pool.Acquire(t.Context())
		if err != nil {
			t.Fatalf("open the pool's connection %d: %v", index+1, err)
		}
		opened[index] = connection
	}
	for _, connection := range opened {
		connection.Release()
	}
	// Each read starts once the one before holds its slot, and one that answers first fails the row.
	reads := make([]<-chan *httptest.ResponseRecorder, resultsComputationConcurrency)
	for index := range reads {
		reads[index] = rig.startNow(t, t.Context(), discoveryWriter)
		var early *httptest.ResponseRecorder
		testwait.Eventually(t, fmt.Sprintf("writer's read %d to hold a results slot", index+1), func() bool {
			select {
			case early = <-reads[index]:
				return true
			default:
				return len(served.resultsReads) == index+1
			}
		})
		if early != nil {
			t.Fatalf("writer's read %d answered before it held a results slot: status=%d body=%s", index+1, early.Code, early.Body.String())
		}
	}
	close(allIn)
	testwait.Receive(t, "the load to ask for the history's gap", gapAsked)
	testwait.UntilBeforeAnswer(t, "every database connection given back while eight reads wait on the load",
		"the load's held gap comparison, which its GitHub client's request timeout cut,", pull.gapCut, func() (int32, bool) {
			acquired := pool.Stat().AcquiredConns()
			return acquired, acquired == 0
		})
	close(free)
	for index, response := range reads {
		what := fmt.Sprintf("writer's read %d", index+1)
		answered := rig.finish(t, testwait.Receive(t, what, response), discoveryWriter, what)
		if summary := rig.summary(answered); !strings.Contains(summary, "k1 compared with [pull request 51 at 1111111], pass_stands yes") {
			t.Fatalf("%s answered %s, want k1's pass standing", what, summary)
		}
	}
}
