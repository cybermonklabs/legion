package api

import (
	"context"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	coldWriteReads   = 20
	coldBoundFacts   = 23
	coldBoundLeftOut = coldBoundFacts - coldWriteReads
)

type coldRecorder struct {
	handler  http.Handler
	logged   *logtest.Buffer
	registry *metrics.Registry
}

func (r *coldRig) recorder(t *testing.T, configure func(*testServerOptions)) *coldRecorder {
	t.Helper()
	recorder := &coldRecorder{logged: &logtest.Buffer{}, registry: &metrics.Registry{}}
	options := testServerOptions{
		store: r.database, app: &auth.AppConfig{ClientID: "Iv1.test", PEM: r.appKey},
		githubAPIBase: r.github.counter.URL(), ciRecord: r.ci,
		logger: slog.New(slog.NewJSONHandler(recorder.logged, nil)), metrics: recorder.registry,
	}
	if configure != nil {
		configure(&options)
	}
	recorder.handler, _, _, _ = newRegisteredTestServer(t, options)
	return recorder
}

type coldWrite struct {
	what     string
	response *httptest.ResponseRecorder
	logID    string
	lines    []map[string]any
}

func (c *coldRecorder) record(t *testing.T, issue, check, commit, what string) coldWrite {
	t.Helper()
	path := "/api/v1/issues/" + issue + "/results"
	from := c.logged.Len()
	body := resultBody(check, "pass", commit, nil)
	delete(body, "role")
	response := dispatchRequest(t, c.handler, http.MethodPost, path, body, "alice")
	lines := logtest.JSONLines(t, c.logged.String()[from:])
	return coldWrite{what: what, response: response, logID: coldWriteLogID(t, lines, path), lines: lines}
}

func coldWriteLogID(t *testing.T, lines []map[string]any, path string) string {
	t.Helper()
	for _, line := range slices.Backward(lines) {
		if line["msg"] == accesslog.Message && line["path"] == path {
			id, _ := line["log_id"].(string)
			return id
		}
	}
	t.Fatalf("the write's log holds no request line of %s", path)
	return ""
}

func (w coldWrite) recorded(t *testing.T) string {
	t.Helper()
	if w.response.Code != http.StatusCreated {
		t.Fatalf("%s: status=%d body=%s", w.what, w.response.Code, w.response.Body.String())
	}
	return decodeBody[recordedResult](t, w.response).Result.ID
}

func (w coldWrite) refused(t *testing.T) {
	t.Helper()
	refusal := decodeBody[refusalAnswer](t, w.response)
	if w.response.Code != http.StatusBadGateway || refusal.Code != apicode.GitHubUnreadable.Name() {
		t.Errorf("%s answered %d %s (%s), want %d %s",
			w.what, w.response.Code, refusal.Code, refusal.Error, http.StatusBadGateway, apicode.GitHubUnreadable.Name())
	}
	wait, err := strconv.Atoi(w.response.Header().Get("Retry-After"))
	if err != nil || wait <= 0 {
		t.Errorf("%s carries Retry-After %q, want the whole seconds to wait before recording again",
			w.what, w.response.Header().Get("Retry-After"))
	}
}

func (w coldWrite) boundLines() []map[string]any {
	var bound []map[string]any
	for _, line := range w.lines {
		if line["msg"] == delivery.ResultsWriterBoundMessage {
			bound = append(bound, line)
		}
	}
	return bound
}

type coldProxy struct {
	url   string
	mu    sync.Mutex
	asked []string
}

func (p *coldProxy) took(part string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	taken := 0
	for _, path := range p.asked {
		if strings.Contains(path, part) {
			taken++
		}
	}
	return taken
}

func (p *coldProxy) text() string {
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.asked) == 0 {
		return "none"
	}
	return strings.Join(p.asked, ", ")
}

func coldRefusing(t *testing.T, rig *coldRig, refuse func(path string) bool) *coldProxy {
	t.Helper()
	return coldRefusingWith(t, rig, http.StatusBadGateway, `{"message":"Bad Gateway"}`, refuse)
}

// coldRefusingWith is a proxy of the stand-in GitHub that answers each path refuse names with
// status and body, and passes every other request through, recording each path it is asked.
func coldRefusingWith(t *testing.T, rig *coldRig, status int, body string, refuse func(path string) bool) *coldProxy {
	t.Helper()
	target, err := url.Parse(rig.github.counter.URL())
	if err != nil {
		t.Fatalf("read the stand-in GitHub's address: %v", err)
	}
	through := httputil.NewSingleHostReverseProxy(target)
	proxy := &coldProxy{}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		proxy.mu.Lock()
		proxy.asked = append(proxy.asked, r.URL.Path)
		proxy.mu.Unlock()
		if refuse(r.URL.Path) {
			w.WriteHeader(status)
			_, _ = fmt.Fprint(w, body)
			return
		}
		through.ServeHTTP(w, r)
	}))
	testcleanup.Add(t, server.Close)
	proxy.url = server.URL
	return proxy
}

// tookExactly counts the requests of path itself.
func (p *coldProxy) tookExactly(path string) int {
	p.mu.Lock()
	defer p.mu.Unlock()
	return len(slices.DeleteFunc(slices.Clone(p.asked), func(asked string) bool { return asked != path }))
}

func coldRefusingPath(t *testing.T, rig *coldRig, path string, times int) *coldProxy {
	t.Helper()
	var mu sync.Mutex
	left := times
	return coldRefusing(t, rig, func(asked string) bool {
		if asked != path {
			return false
		}
		mu.Lock()
		defer mu.Unlock()
		if left == 0 {
			return false
		}
		left--
		return true
	})
}

func coldCoverage(t *testing.T, rig *coldRig, repo, sha string) (source, reason, by string) {
	t.Helper()
	err := rig.database.Pool.QueryRow(t.Context(), `
		select coalesce(source, ''), coalesce(unread_reason, ''), coalesce(failed_by, '')
		from commit_pull_coverage where repo = lower($1) and sha = $2
	`, repo, sha).Scan(&source, &reason, &by)
	if err != nil {
		t.Fatalf("read the stored coverage of %s's pull requests: %v", sha, err)
	}
	return source, reason, by
}

func coldResultRows(t *testing.T, rig *coldRig, issue, commit string) int {
	t.Helper()
	var rows int
	if err := rig.database.Pool.QueryRow(t.Context(), `
		select count(*) from check_results where check_issue_key = $1 and commit_sha = $2
	`, issue, commit).Scan(&rows); err != nil {
		t.Fatalf("count the results of %s at %s: %v", issue, commit, err)
	}
	return rows
}

type coldDefaultBranchReads chan struct{}

func (reads coldDefaultBranchReads) TraceQueryStart(ctx context.Context, _ *pgx.Conn, query pgx.TraceQueryStartData) context.Context {
	if strings.Contains(query.SQL, "from repository_default_branches where repo = lower($1)") {
		select {
		case reads <- struct{}{}:
		default:
		}
	}
	return ctx
}

func (coldDefaultBranchReads) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func (c *coldRecorder) start(t *testing.T, issue, commit string) <-chan *httptest.ResponseRecorder {
	t.Helper()
	body := resultBody("k5", "pass", commit, nil)
	delete(body, "role")
	request := newDispatchRequest(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", body, "alice")
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() {
		response := httptest.NewRecorder()
		c.handler.ServeHTTP(response, request)
		answered <- response
	}()
	return answered
}

func TestConcurrentResultWritesShareOneDefaultBranchRead(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	first := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	second := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true, pair: 1})
	if fact, held, err := delivery.StoredDefaultBranch(t.Context(), rig.database.Pool, coldRepo); err != nil || held {
		t.Fatalf("before either result write, default branch = %+v, held = %t, err = %v; want no row", fact, held, err)
	}
	path := "/repos/" + coldRepo
	hold := rig.github.hold(t, path)
	defer hold.release()
	reads := make(coldDefaultBranchReads, 16)
	writer := rig.recorder(t, func(options *testServerOptions) { options.tracer = reads })
	mark := rig.github.mark()
	one := writer.start(t, first.b, first.m2)
	testwait.Receive(t, "the first write to ask GitHub for the repository", hold.entered)
	for len(reads) > 0 {
		<-reads
	}
	two := writer.start(t, second.b, second.m2)
	testwait.Receive(t, "the second write to look for the missing default branch", reads)
	_, _ = testwait.Within(hold.entered, coldSecondCompareWait)
	hold.release()

	for index, answer := range []<-chan *httptest.ResponseRecorder{one, two} {
		response := testwait.Receive(t, "the result write to answer", answer)
		if response.Code != http.StatusCreated {
			t.Errorf("write %d: status = %d, body = %s; want 201", index+1, response.Code, response.Body)
		}
	}
	for _, c := range []coldCase{first, second} {
		if rows := coldResultRows(t, rig, c.b, c.m2); rows != 1 {
			t.Errorf("issue %s stored %d new results, want 1", c.b, rows)
		}
	}
	if fact, held, err := delivery.StoredDefaultBranch(t.Context(), rig.database.Pool, coldRepo); err != nil || !held || fact.Branch != coldBranch {
		t.Errorf("after both writes, default branch = %+v, held = %t, err = %v; want %q", fact, held, err, coldBranch)
	}
	sent := rig.github.since(mark)
	count := 0
	for _, request := range sent {
		if request.Method == http.MethodGet && request.Path == path {
			count++
		}
	}
	t.Logf("the overlapping result writes sent %d GET %s requests", count, path)
	if count != 1 {
		t.Errorf("overlapping result writes sent %d GET %s requests, want 1; all GitHub requests: %s", count, path, coldRequestsText(sent))
	}
}

func TestConcurrentResultWritesKeepTheSharedDefaultBranchFailure(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	first := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	second := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true, pair: 1})
	existing := rig.recordKeyless(t, second.b, "k5", second.c2)
	if err := delivery.RecordCommitPullCoverage(t.Context(), rig.database.Pool, coldRepo, second.c2, "read", time.Now()); err != nil {
		t.Fatalf("store coverage of the result that was already recorded: %v", err)
	}
	path := "/repos/" + coldRepo
	hold := &coldHold{entered: make(chan struct{}, 2), released: make(chan struct{})}
	defer hold.release()
	var asked atomic.Int32
	proxy := coldRefusing(t, rig, func(pathSeen string) bool {
		if pathSeen != path {
			return false
		}
		if asked.Add(1) <= 2 {
			hold.entered <- struct{}{}
		}
		<-hold.released
		return true
	})
	reads := make(coldDefaultBranchReads, 16)
	writer := rig.recorder(t, func(options *testServerOptions) {
		options.tracer = reads
		options.githubAPIBase = proxy.url
	})

	one := writer.start(t, first.b, first.m2)
	testwait.Receive(t, "the first write to ask GitHub for the repository", hold.entered)
	for len(reads) > 0 {
		<-reads
	}
	two := writer.start(t, second.b, second.m2)
	testwait.Receive(t, "the second write to look for the missing default branch", reads)
	_, _ = testwait.Within(hold.entered, coldSecondCompareWait)
	hold.release()

	for index, answer := range []<-chan *httptest.ResponseRecorder{one, two} {
		response := testwait.Receive(t, "the refused write to answer", answer)
		coldWrite{what: fmt.Sprintf("write %d", index+1), response: response}.refused(t)
	}
	t.Logf("the overlapping result writes sent %d GET %s requests when GitHub answered 502", asked.Load(), path)
	if got := asked.Load(); got != 1 {
		t.Errorf("overlapping result writes sent %d GET %s requests, want 1; all GitHub requests: %s", got, path, proxy.text())
	}
	for _, c := range []coldCase{first, second} {
		if rows := coldResultRows(t, rig, c.b, c.m2); rows != 0 {
			t.Errorf("issue %s stored %d new results after the failed read, want 0", c.b, rows)
		}
	}
	lines := logtest.JSONLines(t, writer.logged.String())
	firstLog := coldWriteLogID(t, lines, "/api/v1/issues/"+first.b+"/results")
	secondLog := coldWriteLogID(t, lines, "/api/v1/issues/"+second.b+"/results")
	if firstLog == "" || secondLog == "" || firstLog == secondLog {
		t.Fatalf("the sender and waiter must have distinct log ids, got %q and %q", firstLog, secondLog)
	}
	for _, line := range lines {
		if line["msg"] == accesslog.Message && line["log_id"] == secondLog && fmt.Sprint(line["github_calls"]) != "1" {
			t.Errorf("the waiter counted %v GitHub calls, want just its commit lookup", line["github_calls"])
		}
	}
	if fact, held, err := delivery.StoredDefaultBranch(t.Context(), rig.database.Pool, coldRepo); err != nil || !held ||
		fact.Branch != "" || fact.Unread.Reason != delivery.UnreadReadFailed || fact.Unread.By != firstLog ||
		!strings.Contains(fact.Unread.Cause, "502") {
		t.Errorf("stored default branch = %+v, held = %t, err = %v; want the 502 recorded as unread by %s", fact, held, err, firstLog)
	}
	coldReadEach(t, rig, second.b, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", existing, second.c2, "unknown", "read_failed")
		coldCause(t, read, causeWant{dependency: "the repository's default branch",
			fields: map[string]any{"repo": coldRepo, "earlier_log_id": firstLog}})
	})
	rig.recordKeyed(t, second.b, "k5", second.m2)
	if fact, held, err := delivery.StoredDefaultBranch(t.Context(), rig.database.Pool, coldRepo); err != nil || !held || fact.Branch != coldBranch {
		t.Errorf("after a later write, default branch = %+v, held = %t, err = %v; want %q", fact, held, err, coldBranch)
	}
}

// TestAResultWriteWhosePairReadFailsIsRefusedForNow: issue B's only merge is #51 at M1, and k6's
// pass at M1, written with the App key, left Dispatch holding the default branch. The write of k5's
// pass at M2 needs one fact more, whether M2 holds M1, and GitHub answers that compare 502 once. The
// write is refused with GITHUB_UNREADABLE and a Retry-After, and records nothing. The same write
// again, which GitHub now answers, records, and a fresh read of B then sends GitHub nothing and
// places the pass at_basis. It fails at a write that records without the fact its answer rests on,
// or that refuses for good.
func TestAResultWriteWhosePairReadFailsIsRefusedForNow(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	rig.recordKeyed(t, c.b, "k6", c.m1)
	proxy := coldRefusingPath(t, rig, coldComparePath(coldRepo, c.m2, c.m1), 1)
	writer := rig.recorder(t, func(options *testServerOptions) { options.githubAPIBase = proxy.url })
	refused := writer.record(t, c.b, "k5", c.m2, "the write of k5's pass at M2 whose compare GitHub answers 502")
	refused.refused(t)
	if rows := coldResultRows(t, rig, c.b, c.m2); rows != 0 {
		t.Errorf("%s stored %d results, want none", refused.what, rows)
	}
	again := writer.record(t, c.b, "k5", c.m2, "the same write once GitHub answers the compare")
	atM2 := again.recorded(t)
	read := rig.read(t, rig.server(t, nil), coldRoutes[0].path(c.b), coldReader,
		"the read of "+c.b+" after the write that was refused and made again")
	coldNoSends(t, read)
	coldStands(t, read, "k5", atM2, c.m2, "at_basis", "")
}

// TestAResultWriteReadsItsCommitsPullRequestsOnceAndNeverRefusesForThem: a result at a commit no
// stored head names and no write covered. The write asks GitHub for that commit's pull requests in
// one read, after the record, and makes no other read of that key: its settle leaves the key out.
// Where GitHub answers that read 502 the write still records, and the coverage holds the failure
// under the write's own log id. Each read of the issue then sends GitHub nothing, so no other read
// of the key follows. It fails at a write that reads the key again in its settle, or that refuses
// the record for it.
func TestAResultWriteReadsItsCommitsPullRequestsOnceAndNeverRefusesForThem(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		answer bool
	}{{"a commit GitHub answers for", false}, {"a commit whose pull requests GitHub refuses", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newColdRig(t)
			c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, openHead: true})
			commit := rig.github.stray(coldRepo)
			pulls := "/repos/" + coldRepo + "/commits/" + commit + "/pulls"
			proxy := coldRefusing(t, rig, func(asked string) bool { return row.answer && asked == pulls })
			writer := rig.recorder(t, func(options *testServerOptions) { options.githubAPIBase = proxy.url })
			writer.record(t, c.a, "k1", c.h, "the write of k1's pass at the issue's open head").recorded(t)
			write := writer.record(t, c.a, "k1", commit, "the write of k1's pass at a commit nobody covered")
			result := write.recorded(t)
			if asked := proxy.took(pulls); !row.answer && asked != 1 {
				t.Errorf("%s asked GitHub for %s %d times, want the one read; it asked %s", write.what, pulls, asked, proxy.text())
			} else if row.answer && asked == 0 {
				t.Errorf("%s never asked GitHub for %s; it asked %s", write.what, pulls, proxy.text())
			}
			source, reason, by := coldCoverage(t, rig, coldRepo, commit)
			switch {
			case row.answer && (reason != "read_failed" || by != write.logID):
				t.Errorf("%s left the coverage of %s unread for %q by %q, want read_failed by the write's log id %s",
					write.what, commit, reason, by, write.logID)
			case !row.answer && source != "read":
				t.Errorf("%s stored the coverage of %s from %q (unread %q), want the read", write.what, commit, source, reason)
			}
			server := rig.server(t, nil)
			if facts := coldMissing(t, server, c.a, true); !row.answer && len(facts) != 0 {
				t.Errorf("%s left %s missing %v, want no fact", write.what, c.a, facts)
			}
			read := rig.read(t, server, coldRoutes[0].path(c.a), coldReader, "the read of "+c.a+" after the write")
			coldNoSends(t, read)
			if !row.answer {
				coldStands(t, read, "k1", result, commit, "other_commit", "")
			}
		})
	}
}

// TestASecondResultWriteSendsNoReadGitHubRefusedTheFirst: GitHub refuses the pull requests of a
// result's commit, with a 403, or with a 404 in a repository it answers (one read of the repository
// follows that 404 and tells it is the commit's). The first write's read-through stores that
// refusal as the GET's settles store one, under the write's own log id: repository_unreadable, or
// commit_not_found. A second write at the same commit finds the refusal stored and sends GitHub no
// read of the commit's pull requests and no read of the repository. It fails at a write that stores
// a refusal as read_failed, or that asks GitHub again on every write.
func TestASecondResultWriteSendsNoReadGitHubRefusedTheFirst(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		status  int
		body    string
		refusal string
		probes  int
	}{
		{"a 403 for the commit's pull requests", http.StatusForbidden, `{"message":"Resource not accessible by integration"}`, "repository_unreadable", 0},
		{"a 404 for the commit's pull requests in a repository GitHub answers", http.StatusNotFound, `{"message":"Not Found"}`, "commit_not_found", 1},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newColdRig(t)
			c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, openHead: true})
			commit := rig.github.stray(coldRepo)
			pulls := "/repos/" + coldRepo + "/commits/" + commit + "/pulls"
			repository := "/repos/" + coldRepo
			proxy := coldRefusingWith(t, rig, row.status, row.body, func(asked string) bool { return asked == pulls })
			writer := rig.recorder(t, func(options *testServerOptions) { options.githubAPIBase = proxy.url })
			writer.record(t, c.a, "k1", c.h, "the write of k1's pass at the issue's open head").recorded(t)
			before := proxy.tookExactly(repository)
			first := writer.record(t, c.a, "k1", commit, "the first write at a commit whose pull requests GitHub refuses")
			first.recorded(t)
			if asked := proxy.tookExactly(pulls); asked != 1 {
				t.Fatalf("%s asked GitHub for %s %d times, want once; it asked %s", first.what, pulls, asked, proxy.text())
			}
			if probes := proxy.tookExactly(repository) - before; probes != row.probes {
				t.Errorf("%s read %s %d times, want %d; it asked %s", first.what, repository, probes, row.probes, proxy.text())
			}
			var reason, refusal, by string
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select coalesce(unread_reason, ''), coalesce(refusal, ''), coalesce(failed_by, '')
				from commit_pull_coverage where repo = lower($1) and sha = $2
			`, coldRepo, commit).Scan(&reason, &refusal, &by); err != nil {
				t.Fatalf("read the stored coverage of %s's pull requests: %v", commit, err)
			}
			if reason != "read_refused" || refusal != row.refusal || by != first.logID {
				t.Errorf("%s stored the coverage of %s unread for %q (refusal %q) by %q, want read_refused (%s) by the write's log id %s",
					first.what, commit, reason, refusal, by, row.refusal, first.logID)
			}
			second := writer.record(t, c.a, "k1", commit, "the second write at the same commit")
			second.recorded(t)
			if asked := proxy.tookExactly(pulls); asked != 1 {
				t.Errorf("%s asked GitHub for %s again: %d reads in all, want the first write's one; it asked %s", second.what, pulls, asked, proxy.text())
			}
			if probes := proxy.tookExactly(repository) - before; probes != row.probes {
				t.Errorf("after %s %s was read %d times, want the first write's %d; it asked %s", second.what, repository, probes, row.probes, proxy.text())
			}
		})
	}
}

// TestAResultWriteReadsTheMergeHoldItsOnBranchYesExposes: issue B's only merge is #51 at M1,
// Dispatch holds main as the default branch, and k5's pass is written at X, main's tip. The write
// finds X on main in its first round, and that yes exposes the next fact, whether X holds M1, which
// GitHub answers 502. The write is refused and records nothing. It fails at a write that settles one
// round only, and so records without the fact its own answer rests on.
func TestAResultWriteReadsTheMergeHoldItsOnBranchYesExposes(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	if err := delivery.RecordDefaultBranch(t.Context(), rig.database.Pool, coldRepo, coldBranch, time.Now(), "pull_request"); err != nil {
		t.Fatalf("store the default branch of %s: %v", coldRepo, err)
	}
	x := coldOnMain(rig.github, coldRepo)
	compare := coldComparePath(coldRepo, x, c.m1)
	proxy := coldRefusing(t, rig, func(asked string) bool { return asked == compare })
	writer := rig.recorder(t, func(options *testServerOptions) { options.githubAPIBase = proxy.url })
	write := writer.record(t, c.b, "k5", x, "the write of k5's pass at X, whose merge hold GitHub refuses")
	write.refused(t)
	if rows := coldResultRows(t, rig, c.b, x); rows != 0 {
		t.Errorf("%s stored %d results, want none", write.what, rows)
	}
	if asked := proxy.took(compare); asked == 0 {
		t.Errorf("%s never asked whether %s holds %s: it asked %s", write.what, x, c.m1, proxy.text())
	}
}

// TestAfterAResultWriteTheIssueMissesNoFact: every result of the cold fixture written with the App
// key leaves its issue missing no fact at all, unread rows included. It fails at a write that
// records without storing what its issue's answer rests on.
func TestAfterAResultWriteTheIssueMissesNoFact(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, openHead: true, afterMerge: true})
	rig.recordKeyed(t, c.a, "k1", c.h)
	rig.recordKeyed(t, c.a, "k1", c.o)
	rig.recordKeyed(t, c.b, "k5", c.m2)
	rig.recordKeyed(t, c.b, "k5", c.c2)
	rig.recordKeyed(t, c.b, "k6", c.m2)
	server := rig.server(t, nil)
	for _, issue := range []string{c.a, c.b} {
		if facts := coldMissing(t, server, issue, true); len(facts) != 0 {
			t.Errorf("after its results were written %s misses %v, want no fact", issue, facts)
		}
	}
}

// TestAResultWritePastItsBoundRecordsAndCountsIt: issue A holds passes at twenty-three commits no
// stored head names, each written with no App key, so a write with the App key finds twenty-three
// facts missing. It reads twenty, stores the three past its bound as read_bound, and records; it
// logs one bound line naming the writer, the issue, its log id and the three, and counts one under
// writer="result_write". With GitHub refusing a commit's pull requests among the twenty, the same
// write is refused and records nothing. It fails at a write with no bound, one that stores nothing
// for the facts past it, or one that records through a failed read.
func TestAResultWritePastItsBoundRecordsAndCountsIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		refuse bool
	}{{"every read answers", false}, {"a read among the twenty fails", true}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newColdRig(t)
			c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, openHead: true})
			for range coldBoundFacts {
				rig.recordKeyless(t, c.a, "k1", rig.github.stray(coldRepo))
			}
			own := rig.github.stray(coldRepo)
			ownPulls := "/repos/" + coldRepo + "/commits/" + own + "/pulls"
			proxy := coldRefusing(t, rig, func(asked string) bool {
				return row.refuse && asked != ownPulls && strings.HasSuffix(asked, "/pulls")
			})
			writer := rig.recorder(t, func(options *testServerOptions) { options.githubAPIBase = proxy.url })
			write := writer.record(t, c.a, "k1", own, "the write whose issue misses twenty-three facts")
			if row.refuse {
				write.refused(t)
				if rows := coldResultRows(t, rig, c.a, own); rows != 0 {
					t.Errorf("%s stored %d results, want none", write.what, rows)
				}
				return
			}
			write.recorded(t)
			var left int
			if err := rig.database.Pool.QueryRow(t.Context(), `
				select count(*) from commit_pull_coverage where repo = lower($1) and unread_reason = 'read_bound'
			`, coldRepo).Scan(&left); err != nil {
				t.Fatalf("count the commits left unread past the write's bound: %v", err)
			}
			if left != coldBoundLeftOut {
				t.Errorf("%s left %d commits' pull requests unread past its bound of %d reads, want %d",
					write.what, left, coldWriteReads, coldBoundLeftOut)
			}
			bound := write.boundLines()
			if len(bound) != 1 {
				t.Fatalf("%s logged %d bound lines, want one: %v", write.what, len(bound), write.lines)
			}
			line := bound[0]
			if line["writer"] != resultWriteWriter || line["issue"] != c.a || line["log_id"] != write.logID ||
				line["unread"] != float64(coldBoundLeftOut) {
				t.Errorf("%s logged the bound line %v, want writer=%s issue=%s log_id=%s unread=%d",
					write.what, line, resultWriteWriter, c.a, write.logID, coldBoundLeftOut)
			}
			want := `envoy_dispatch_results_writer_bound_total{writer="` + resultWriteWriter + `"} 1`
			if scraped := scrape(t, writer.registry); !strings.Contains(scraped, want) {
				t.Errorf("the metrics hold no line %q: %s", want, scraped)
			}
		})
	}
}

// TestAResultWriteRecordsItsCommitsPullRequestsAsCovered: a result at the head of a stored pull
// request is covered by that row, with no request of GitHub; a result at a commit no row names is
// covered by the one read the write makes. It fails at a write that reads a commit a stored head
// already answers for, or that leaves either commit uncovered.
func TestAResultWriteRecordsItsCommitsPullRequestsAsCovered(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, openHead: true})
	proxy := coldRefusing(t, rig, func(string) bool { return false })
	writer := rig.recorder(t, func(options *testServerOptions) { options.githubAPIBase = proxy.url })
	writer.record(t, c.a, "k1", c.h, "the write of k1's pass at the stored open head").recorded(t)
	if source, reason, _ := coldCoverage(t, rig, coldRepo, c.h); source != "stored_head" || reason != "" {
		t.Errorf("the write at the open head stored the coverage %q (unread %q), want stored_head", source, reason)
	}
	if asked := proxy.took("/commits/" + c.h + "/pulls"); asked != 0 {
		t.Errorf("the write at the open head asked GitHub for its pull requests %d times, want none: %s", asked, proxy.text())
	}
	writer.record(t, c.a, "k1", c.o, "the write of k1's pass at a commit no row names").recorded(t)
	if source, reason, _ := coldCoverage(t, rig, coldRepo, c.o); source != "read" || reason != "" {
		t.Errorf("the write at a commit no row names stored the coverage %q (unread %q), want read", source, reason)
	}
	if asked := proxy.took("/commits/" + c.o + "/pulls"); asked != 1 {
		t.Errorf("the write at a commit no row names asked GitHub for its pull requests %d times, want once: %s", asked, proxy.text())
	}
}

// TestAResultWriteWhoseCoverageReadFailsLeavesTheCauseForTheGet: the one read a write makes of its
// commit's pull requests fails. The result is recorded, and each later read of the issue places it
// unknown for read_failed, names the commit's pull requests on its own cause line with the write's
// read as earlier_log_id, and asks GitHub for nothing. It fails at a write that drops the failure,
// or at a read that asks GitHub for it again.
func TestAResultWriteWhoseCoverageReadFailsLeavesTheCauseForTheGet(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	c := seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, openHead: true})
	commit := rig.github.stray(coldRepo)
	pulls := "/repos/" + coldRepo + "/commits/" + commit + "/pulls"
	proxy := coldRefusing(t, rig, func(asked string) bool { return asked == pulls })
	writer := rig.recorder(t, func(options *testServerOptions) { options.githubAPIBase = proxy.url })
	write := writer.record(t, c.a, "k1", commit, "the write whose read of its commit's pull requests failed")
	result := write.recorded(t)
	coldReadEach(t, rig, c.a, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k1", result, commit, "unknown", "read_failed")
		coldCause(t, read, causeWant{dependency: "a commit's pull requests",
			fields: map[string]any{"repo": coldRepo, "commit": commit, "earlier_log_id": write.logID}})
	})
}

func coldTip(g *coldGitHub, repo string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.repos[repo].tip()
}

func coldSideCommit(g *coldGitHub, repo, parent string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.commitLocked(repo, 0xf0, parent)
}

func coldLandOnMain(g *coldGitHub, repo, head string) string {
	g.mu.Lock()
	defer g.mu.Unlock()
	held := g.repos[repo]
	merge := g.commitLocked(repo, 0xf1, held.tip(), head)
	held.main = append(held.main, merge)
	return merge
}

func coldStoreMerge(t *testing.T, rig *coldRig, head delivery.PullRequestHead) {
	t.Helper()
	if err := delivery.UpsertPullRequestHead(t.Context(), rig.database.Pool, nil, head); err != nil {
		t.Fatalf("store the merge of %s#%d: %v", head.Repo, head.Number, err)
	}
}

// TestAfterALandingTheGetSendsNothing: an issue's work, #70, merged into an integration branch, and
// k5's pass was recorded at the commit of main that lands the branch, while Dispatch held no row of
// that landing and placed the merge on a side branch alone. The landing, #5, is then stored and the
// intake's writer settles the issues behind its head branch, which is where this issue is. The issue
// then misses no fact, and each read of it sends GitHub nothing and places the pass at_basis. It
// fails where only the issue credited with the landing is settled, or where the facts the landing
// exposes are left for the read to ask GitHub for.
func TestAfterALandingTheGetSendsNothing(t *testing.T) {
	t.Parallel()
	rig := newColdRig(t)
	seedColdCase(t, coldFixture{rig: rig, repo: coldRepo, afterMerge: true})
	work := rig.issue(t, coldRepo, "Work merged into an integration branch", afterMergeChecks)
	integration := "legion/" + work + "-integration"
	head := coldSideCommit(rig.github, coldRepo, coldTip(rig.github, coldRepo))
	side := coldSideCommit(rig.github, coldRepo, head)
	tip := coldSideCommit(rig.github, coldRepo, side)
	landing := coldLandOnMain(rig.github, coldRepo, tip)
	mergedAt := coldMergedAt.Add(time.Hour)
	landedAt := mergedAt.Add(time.Hour)
	coldStoreMerge(t, rig, delivery.PullRequestHead{
		Repo: coldRepo, Number: 70, HeadSHA: head, HeadRef: "legion/" + work, BaseRef: integration,
		State: "merged", IssueKey: &work, AttributionSource: "branch", AttributionComplete: true,
		Title: work + ": the work", URL: "https://github.com/" + coldRepo + "/pull/70",
		EventAt: &mergedAt, MergedAt: &mergedAt, MergeCommitSHA: side,
	})
	atLanding := rig.recordKeyed(t, work, "k5", landing)
	coldStoreMerge(t, rig, delivery.PullRequestHead{
		Repo: coldRepo, Number: 5, HeadSHA: tip, HeadRef: integration, BaseRef: coldBranch,
		State: "merged", Title: "Land the integration branch", URL: "https://github.com/" + coldRepo + "/pull/5",
		EventAt: &landedAt, MergedAt: &landedAt, MergeCommitSHA: landing,
	})
	server := rig.server(t, nil)
	if err := delivery.SettleMerge(t.Context(), rig.database.Pool, coldFactsOf(server), nil,
		coldRepo, 5, integration, "a-landing-of-the-integration-branch"); err != nil {
		t.Fatalf("settle the issues behind the landing: %v", err)
	}
	if facts := coldMissing(t, server, work, true); len(facts) != 0 {
		t.Errorf("after the landing was settled %s misses %v, want no fact", work, facts)
	}
	coldReadEach(t, rig, work, func(read coldRead) {
		coldNoSends(t, read)
		coldStands(t, read, "k5", atLanding, landing, "at_basis", "")
	})
}
