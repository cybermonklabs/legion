//go:build multiprocess

package main

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/duty"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	missMode   = "DISPATCH_TEST_RESULTS_MISS_MODE"
	missBudget = 60
	missQuery  = "per_page=1&page=2"
	missFirst  = 51
	missSecond = 52
	missApp    = "app-4242"
)

var missRepos = [2]string{"acme/widgets", "bolt/gadgets"}
var missInstallations = map[string]string{"acme/widgets": "77", "bolt/gadgets": "78"}

const missChecks = `:::check{#k5 when="after_merge"}
The result holds at the issue's merge.
:::

:::check{#k6 when="default_branch"}
The result holds on the default branch.
:::
`

func TestResultsComparisonMissAcrossProcesses(t *testing.T) {
	t.Run("main", func(t *testing.T) {
		missSharedAndRestarted(t, "")
		missDeadline(t)
		missSpend(t, "")
	})
	t.Run("control_every_get", func(t *testing.T) {
		missSharedAndRestarted(t, "every_get")
	})
	t.Run("control_no_share", func(t *testing.T) {
		missSpend(t, "no_share")
	})
}

type missGitHub struct {
	*githubtest.Counter
	hold atomic.Pointer[missHeldCompare]
}

type missHeldCompare struct {
	entered chan struct{}
	release chan struct{}
}

func newMissGitHub(t *testing.T) *missGitHub {
	t.Helper()
	g := &missGitHub{}
	permissions := `"permissions":{"contents":"read","pull_requests":"read","metadata":"read"}`
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, r *http.Request) {
		repo := r.PathValue("owner") + "/" + r.PathValue("repo")
		if id := missInstallations[repo]; id != "" {
			fmt.Fprintf(w, `{"id":%s,"app_slug":"multiprocess",%s}`, id, permissions)
			return
		}
		http.NotFound(w, r)
	})
	mux.HandleFunc("GET /app/installations/{id}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"id":%s,"app_slug":"multiprocess",%s}`, r.PathValue("id"), permissions)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusCreated)
		fmt.Fprintf(w, `{"token":"ghs_miss_%s","expires_at":%q}`, r.PathValue("id"), time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /app/installations", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `[]`) })
	mux.HandleFunc("GET /repos/{owner}/{repo}", func(w http.ResponseWriter, r *http.Request) {
		fmt.Fprintf(w, `{"full_name":%q,"default_branch":"main"}`, r.PathValue("owner")+"/"+r.PathValue("repo"))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/pulls", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `[]`) })
	mux.HandleFunc("GET /repos/{owner}/{repo}/compare/{pair}", func(w http.ResponseWriter, r *http.Request) {
		base, head, _ := strings.Cut(r.PathValue("pair"), "...")
		if len(base) == 40 && len(head) == 40 && head == missSHA(missFirst) && base > head {
			if held := g.hold.Load(); held != nil {
				select {
				case held.entered <- struct{}{}:
				default:
				}
				select {
				case <-held.release:
				case <-r.Context().Done():
					return
				}
			}
		} else if base != "main" || len(head) != 40 {
			http.NotFound(w, r)
			return
		}
		fmt.Fprint(w, `{"status":"behind","ahead_by":0,"behind_by":1,"total_commits":0,"commits":[]}`)
	})
	g.Counter = githubtest.NewCounter(t, githubtest.Spec{Handle: mux.ServeHTTP})
	return g
}

func (g *missGitHub) holdCompare() (entered <-chan struct{}, release func()) {
	held := &missHeldCompare{make(chan struct{}, 8), make(chan struct{})}
	g.hold.Store(held)
	return held.entered, sync.OnceFunc(func() { close(held.release) })
}

func (g *missGitHub) mark() int                           { return len(g.Requests()) }
func (g *missGitHub) since(mark int) []githubtest.Request { return g.Requests()[mark:] }

func missCompares(sends []githubtest.Request) []githubtest.Request {
	var compares []githubtest.Request
	for _, send := range sends {
		if strings.Contains(send.Path, "/compare/") {
			compares = append(compares, send)
		}
	}
	return compares
}

func missExactlyOneCompare(sends []githubtest.Request, path string) bool {
	compares := missCompares(sends)
	return len(compares) == 1 && compares[0].Method == "GET" && compares[0].Path == path && compares[0].Query == missQuery
}

func missPair(t *testing.T, env map[string]string, mode string) (*dispatchPair, func()) {
	t.Helper()
	pair := newPair(t)
	missHoldDeliveryReconcile(t, pair.databaseURL(t))
	var binary string
	switch {
	case mode != "":
		env[missMode] = mode
		binary = cmdtest.Build(t, "envoy-dispatch", "testhooks")
	case os.Getenv("DISPATCH_RESULTS_MISS_PRODUCTION_BIN") != "":
		binary = filepath.Join(os.Getenv("TEST_SRCDIR"), os.Getenv("DISPATCH_RESULTS_MISS_PRODUCTION_BIN"))
	case os.Getenv("ENVOY_TEST_BINARIES") == "":
		binary = cmdtest.Build(t, "envoy-dispatch")
	default:
		pair.start(t, env)
		missAwaitRateRead(t, pair)
		return pair, func() {
			pair.start(t, env)
			missAwaitRateRead(t, pair)
		}
	}
	restart := func() {
		missStartPair(t, pair, env, binary)
		missAwaitRateRead(t, pair)
	}
	restart()
	return pair, restart
}

func missHoldDeliveryReconcile(t *testing.T, databaseURL string) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), databaseURL)
	if err != nil {
		t.Fatalf("connect to hold the delivery reconcile lease: %v", err)
	}
	t.Cleanup(func() {
		ctx, cancel := duty.LeaseCall()
		defer cancel()
		if err := conn.Close(ctx); err != nil {
			t.Errorf("close the session holding the delivery reconcile lease: %v", err)
		}
	})
	var held bool
	if err := conn.QueryRow(t.Context(), `select pg_try_advisory_lock($1, hashtext($2))`,
		duty.LeaseNamespace, deliveryReconcileLeaseName).Scan(&held); err != nil || !held {
		t.Fatalf("take the delivery reconcile lease: held %t, %v", held, err)
	}
}

func missStartPair(t *testing.T, pair *dispatchPair, env map[string]string, binary string) {
	t.Helper()
	database := pair.databaseURL(t)
	options := dispatchOptions{
		Binary: binary, NATSURL: pair.nats, SkipProvision: true, SigningKey: multiprocessSigningKey, Env: env,
		ListedSettingsOnly: env[missMode] == "",
	}
	pair.a = startDispatchProcessWith(t, database, options)
	pair.b = startDispatchProcessWith(t, database, options)
	pair.a.waitHealthy(t)
	pair.b.waitHealthy(t)
}

func missAwaitRateRead(t *testing.T, pair *dispatchPair) {
	t.Helper()
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		process.awaitLog(t, "GET /app/installations listed no installation of the App")
	}
}

type missFixture struct {
	repo, issue, credited string
	pair                  *dispatchPair
	anchor                time.Time
}

func missSHA(n int) string { return fmt.Sprintf("%040x", n) }

func seedMissFixture(t *testing.T, pair *dispatchPair, index int) missFixture {
	t.Helper()
	repo, project := missRepos[index], []string{"MISS", "OTHER"}[index]
	pair.a.createProject(t, project, "Check comparison evidence")
	pair.a.call(t, http.MethodPatch, "/api/v2/projects/"+project, fmt.Sprintf(`{"default_repository":%q}`, repo), http.StatusOK)
	issue, _ := pair.a.createIssueIn(t, project, "Work merged first", "This issue owns merge 51.")
	credited, _ := pair.a.createIssueIn(t, project, "Work merged later", "This issue owns the later merges.")
	pair.a.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/artifacts", fmt.Sprintf(`{"name":"verification.md","content":%q}`, missChecks), http.StatusCreated)
	f := missFixture{repo: repo, issue: issue, credited: credited, pair: pair, anchor: time.Now()}
	f.land(t, missSecond, credited)
	missRecord(t, pair.a, issue, "k6", missSHA(missSecond))
	f.land(t, missFirst, issue)
	return f
}

func (f missFixture) land(t *testing.T, number int, issue string) string {
	t.Helper()
	merged := f.anchor.Add(time.Duration(number-1000) * time.Second)
	sha := missSHA(number)
	head := delivery.PullRequestHead{Repo: f.repo, Number: number, HeadSHA: missSHA(10000 + number),
		HeadRef: "legion/" + issue, BaseRef: "main", State: "merged", IssueKey: &issue,
		Title: issue + ": the work", URL: fmt.Sprintf("https://github.com/%s/pull/%d", f.repo, number),
		AttributionSource: "branch", AttributionComplete: true, MergeCommitSHA: sha, MergedAt: &merged,
		EventAt: &merged, CheckedAt: new(time.Now())}
	if err := delivery.UpsertPullRequestHead(t.Context(), f.pair.database.Pool, nil, head); err != nil {
		t.Fatalf("store %s#%d at %s: %v", f.repo, number, sha, err)
	}
	return sha
}

func missRecord(t *testing.T, p *dispatchProcess, issue, check, sha string) string {
	t.Helper()
	body := fmt.Sprintf(`{"check":%q,"commit":%q,"verdict":"pass","negative_control":"Break the check and observe failure."}`, check, sha)
	data := p.call(t, http.MethodPost, "/api/v1/issues/"+issue+"/results", body, http.StatusCreated)
	var result struct{ Result struct{ ID string } }
	if err := json.Unmarshal(data, &result); err != nil || result.Result.ID == "" {
		t.Fatalf("record %s %s at %s: no result ID: %v: %s", issue, check, sha, err, data)
	}
	return result.Result.ID
}

func (f missFixture) compare(sha string) string {
	return "/repos/" + f.repo + "/compare/" + sha + "..." + missSHA(missFirst)
}

func (f missFixture) route(index int) string {
	return fmt.Sprintf([]string{"/api/v1/issues/%s/results", "/api/v2/issues/%s/checks"}[index], f.issue)
}

func (f missFixture) stored(t *testing.T, sha string, want bool) {
	t.Helper()
	var found bool
	if err := f.pair.database.Pool.QueryRow(t.Context(), `select exists (select 1 from commit_holds where repo=$1 and commit_sha=$2 and merge_sha=$3)`, f.repo, sha, missSHA(missFirst)).Scan(&found); err != nil {
		t.Fatalf("read the stored comparison %s: %v", f.compare(sha), err)
	}
	if found != want {
		t.Fatalf("stored comparison %s exists: %t, want %t", f.compare(sha), found, want)
	}
}

func missStand(t *testing.T, body []byte, result, answer, reason string) {
	t.Helper()
	var wire struct {
		Checks []displaymodel.CheckBlock
		Items  []displaymodel.CheckBlock
	}
	if err := json.Unmarshal(body, &wire); err != nil {
		t.Fatalf("decode results: %v: %s", err, body)
	}
	for _, check := range slices.Concat(wire.Checks, wire.Items) {
		if check.BlockID != "k5" {
			continue
		}
		for _, row := range check.Results {
			if row.ID != result {
				continue
			}
			if row.CommitStands == nil || row.CommitStands.Answer != answer || row.CommitStands.Reason != reason {
				t.Fatalf("k5 result %s stands %+v, want %s (%q)", result, row.CommitStands, answer, reason)
			}
			return
		}
	}
	t.Fatalf("k5 result %s missing: %s", result, body)
}

func missRead(t *testing.T, p *dispatchProcess, route string) []byte {
	t.Helper()
	return p.call(t, http.MethodGet, route, "", http.StatusOK)
}

func missReadAsync(p *dispatchProcess, route string) <-chan httpAnswer {
	answer := make(chan httpAnswer, 1)
	go func() {
		got, err := p.trySend(http.MethodGet, route, "", asUser(dispatchTestLogin))
		if err != nil {
			got.body = []byte(err.Error())
		}
		answer <- got
	}()
	return answer
}

func missReadAnswer(t *testing.T, pending <-chan httpAnswer) []byte {
	t.Helper()
	a := testwait.Receive(t, "the Dispatch results read to answer", pending)
	if a.status != http.StatusOK {
		t.Fatalf("results read answered %d: %s", a.status, a.body)
	}
	return a.body
}

func missMetrics(t *testing.T, pair *dispatchPair) [2]map[string]int {
	t.Helper()
	var counts [2]map[string]int
	for i, process := range []*dispatchProcess{pair.a, pair.b} {
		counts[i] = map[string]int{}
		metrics := process.call(t, http.MethodGet, "/metrics", "", http.StatusOK)
		for line := range strings.Lines(string(metrics)) {
			labels, matches := strings.CutPrefix(line, "envoy_dispatch_github_requests_total{")
			if !matches || !strings.Contains(labels, `caller="results"`) {
				continue
			}
			_, installation, found := strings.Cut(labels, `installation="`)
			id, _, closed := strings.Cut(installation, `"`)
			_, value, ok := strings.Cut(labels, "} ")
			count, err := strconv.Atoi(strings.TrimSpace(value))
			if !found || !closed || !ok || err != nil {
				t.Fatalf("invalid GitHub counter sample: %s", line)
			}
			counts[i][id] += count
		}
	}
	return counts
}

func missCheckMetrics(t *testing.T, pair *dispatchPair, before [2]map[string]int, sends []githubtest.Request) {
	t.Helper()
	after := missMetrics(t, pair)
	total := map[string]int{}
	for i, deltas := range after {
		for id, count := range before[i] {
			deltas[id] -= count
		}
		for id, delta := range deltas {
			if delta == 0 {
				delete(deltas, id)
				continue
			}
			total[id] += delta
		}
	}
	want := map[string]int{}
	for _, send := range sends {
		if strings.HasPrefix(send.Path, "/app/") || strings.HasSuffix(send.Path, "/installation") {
			want[missApp]++
			continue
		}
		path := strings.Split(send.Path, "/")
		if len(path) < 4 || path[1] != "repos" {
			t.Fatalf("unexpected GitHub request: %+v", send)
		}
		id := missInstallations[path[2]+"/"+path[3]]
		if id == "" {
			t.Fatalf("no fixture installation for GitHub request: %+v", send)
		}
		want[id]++
	}
	t.Logf("GitHub took %d sends, by installation or App %v; results counter deltas A=%v B=%v", len(sends), want, after[0], after[1])
	if !maps.Equal(total, want) {
		t.Errorf("combined results counters %v, want %v from the counting fake", total, want)
	}
}

func missSharedAndRestarted(t *testing.T, mode string) {
	t.Helper()
	g := newMissGitHub(t)
	env := githubAppEnv(t, g.URL())
	pair, restart := missPair(t, env, mode)
	f := seedMissFixture(t, pair, 0)
	keyless := pair.startProcess(t, nil)
	keyless.waitHealthy(t)
	sha := missSHA(missSecond)
	result := missRecord(t, keyless, f.issue, "k5", sha)
	stop(t, keyless)
	f.stored(t, sha, false)

	before, mark := missMetrics(t, pair), g.mark()
	entered, release := g.holdCompare()
	defer release()
	v1 := missReadAsync(pair.a, f.route(0))
	v2 := missReadAsync(pair.b, f.route(1))
	testwait.Receive(t, "the first fixed-commit compare to reach GitHub", entered)
	_, _ = testwait.Within(entered, 2*time.Second)
	release()
	answers := [2][]byte{missReadAnswer(t, v1), missReadAnswer(t, v2)}
	got := g.since(mark)
	path := f.compare(sha)
	t.Logf("overlapping reads: %d compares: %v", len(missCompares(got)), missCompares(got))
	if mode == "" && !missExactlyOneCompare(got, path) {
		t.Fatalf("overlapping reads must send exactly one GET %s?%s and no other compare; got %v", path, missQuery, missCompares(got))
	}
	missCheckMetrics(t, pair, before, got)
	for _, answer := range answers {
		missStand(t, answer, result, "at_basis", "")
	}
	if mode == "" {
		f.stored(t, sha, true)
	}
	stop(t, pair.a, pair.b)
	restart()
	before, mark = missMetrics(t, pair), g.mark()
	missStand(t, missRead(t, pair.a, f.route(0)), result, "at_basis", "")
	missStand(t, missRead(t, pair.b, f.route(1)), result, "at_basis", "")
	after := g.since(mark)
	missCheckMetrics(t, pair, before, after)
	if mode == "" {
		if len(after) != 0 {
			t.Errorf("reading the stored comparison after restart sent %v, want none", after)
		}
	} else {
		pairCompares := 0
		for _, compare := range missCompares(slices.Concat(got, after)) {
			if compare.Method == "GET" && compare.Path == path && compare.Query == missQuery {
				pairCompares++
			}
		}
		if pairCompares <= 1 {
			t.Fatalf("every_get control sent %d compares of %s across both rounds; it must break the one-compare assertion", pairCompares, path)
		}
		t.Logf("every_get control sent %d compares of the pair (%d after restart)", pairCompares, len(missCompares(after)))
	}
	stop(t, pair.a, pair.b)
}

func missDeadline(t *testing.T) {
	t.Helper()
	g := newMissGitHub(t)
	pair, _ := missPair(t, githubAppEnv(t, g.URL()), "")
	f := seedMissFixture(t, pair, 0)
	keyless := pair.startProcess(t, nil)
	keyless.waitHealthy(t)
	sha := missSHA(missSecond)
	result := missRecord(t, keyless, f.issue, "k5", sha)
	stop(t, keyless)
	f.stored(t, sha, false)

	before, mark := missMetrics(t, pair), g.mark()
	entered, release := g.holdCompare()
	defer release()
	began := time.Now()
	v1 := missReadAsync(pair.a, f.route(0))
	testwait.Receive(t, "the compare that GitHub will hold past its deadline", entered)
	v2 := missReadAsync(pair.b, f.route(1))
	missStand(t, missReadAnswer(t, v1), result, "unknown", "read_failed")
	missStand(t, missReadAnswer(t, v2), result, "unknown", "read_failed")
	elapsed := time.Since(began)
	t.Logf("deadline pair answered in %s", elapsed.Round(time.Millisecond))
	if elapsed > 40*time.Second {
		t.Errorf("deadline pair took %s, past the results read's 40 s bound", elapsed)
	}
	pair.a.awaitLog(t, "a results read could not learn a fact", "deadline exceeded", f.repo, sha, missSHA(missFirst))
	pair.b.awaitLog(t, "a results read could not learn a fact", "deadline exceeded", f.repo, sha, missSHA(missFirst))
	f.stored(t, sha, false)
	sends := g.since(mark)
	if len(sends) != 1 || !missExactlyOneCompare(sends, f.compare(sha)) {
		t.Errorf("the deadline pair sent %v, want one GET %s?%s", sends, f.compare(sha), missQuery)
	}
	missCheckMetrics(t, pair, before, sends)
	stop(t, pair.a, pair.b)
	if final := g.since(mark); len(final) != len(sends) {
		t.Errorf("GitHub received requests after both timed-out reads ended: %v", final[len(sends):])
	}
}

func missSpend(t *testing.T, mode string) {
	t.Helper()
	g := newMissGitHub(t)
	pair, _ := missPair(t, githubAppEnv(t, g.URL()), mode)
	fixtures := [2]missFixture{seedMissFixture(t, pair, 0), seedMissFixture(t, pair, 1)}
	servers := [2]*dispatchProcess{pair.a, pair.b}
	keyless := pair.startProcess(t, nil)
	keyless.waitHealthy(t)
	fresh := func(read int) (missFixture, string, string) {
		f := fixtures[read%2]
		sha := missSHA(missSecond)
		if read >= 2 {
			sha = f.land(t, missSecond+read, f.credited)
		}
		return f, sha, missRecord(t, keyless, f.issue, "k5", sha)
	}

	before, mark := missMetrics(t, pair), g.mark()
	var stored [2]string
	var sent, reads int
	for sent < missBudget && reads < missBudget {
		f, sha, result := fresh(reads)
		at := g.mark()
		body := missRead(t, servers[reads%2], f.route(reads%2))
		step := g.since(at)
		if !missExactlyOneCompare(step, f.compare(sha)) {
			t.Fatalf("read %d after %d sends: got %v, want its one compare %s; results: %s", reads+1, sent, step, f.compare(sha), body)
		}
		sent += len(step)
		missStand(t, body, result, "at_basis", "")
		if stored[reads%2] == "" {
			stored[reads%2] = result
		}
		reads++
	}
	if sent != missBudget || stored[0] == "" || stored[1] == "" {
		t.Fatalf("spent %d sends across %d reads, want 60 with a stored verdict for each installation: %v", sent, reads, stored)
	}
	if total := g.since(mark); len(total) != sent {
		t.Fatalf("GitHub took %d sends in the budget window but %d within reads: %v", len(total), sent, total)
	}
	missCheckMetrics(t, pair, before, g.since(mark))

	f, sha, result := fresh(reads)
	before, mark = missMetrics(t, pair), g.mark()
	answer := missRead(t, servers[reads%2], f.route(reads%2))
	extra := g.since(mark)
	missCheckMetrics(t, pair, before, extra)
	if mode == "no_share" {
		if len(extra) != 1 || !missExactlyOneCompare(extra, f.compare(sha)) {
			t.Fatalf("no_share control did not send request 61: got %v, want one GET %s?%s", extra, f.compare(sha), missQuery)
		}
		missStand(t, answer, result, "at_basis", "")
		t.Logf("no_share control sent request %d: GET %s?%s", sent+len(extra), f.compare(sha), missQuery)
	} else {
		if len(extra) != 0 {
			t.Errorf("the exhausted comparison share sent request %d: %v", sent+1, extra)
		}
		missStand(t, answer, result, "unknown", "comparison_budget_spent")
		f.stored(t, sha, false)
		before, mark = missMetrics(t, pair), g.mark()
		for i, f := range fixtures {
			missStand(t, missRead(t, servers[i], f.route(i)), stored[i], "at_basis", "")
		}
		if sends := g.since(mark); len(sends) != 0 {
			t.Errorf("reading stored comparisons with the share spent sent %v, want none", sends)
		}
		missCheckMetrics(t, pair, before, g.since(mark))
	}
	stop(t, keyless, pair.a, pair.b)
}
