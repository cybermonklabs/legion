//go:build e2e

package daemon

import (
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	rankWindowOwner     = "acme"
	rankWindowName      = "widgets"
	rankWindowRepo      = rankWindowOwner + "/" + rankWindowName
	rankWindowCheck     = "merge-window"
	rankWindowRequired  = "ci-ok"
	rankCIBucket        = "envoy_ci_state"
	rankWindowWait      = 90 * time.Second
	rankReconcileLease  = "merge-window-reconcile"
	rankReconcilePeriod = 5 * time.Minute
)

type rankWindow struct {
	t      *testing.T
	board  *rankBoardRig
	repo   string
	git    fixturegit.Runner
	server string
	work   string
	base   string
	github *rankWindowGitHub
	worker string
	ci     jetstream.KeyValue
}

func (p *deliveryRankProof) windowBoard() (*rankBoardRig, *rankWindow) {
	return p.windowBoardOf("", nil)
}

func (p *deliveryRankProof) windowBoardOf(binary string, env []string) (*rankBoardRig, *rankWindow) {
	w := p.windowFixture()
	w.board = p.withBoard(startScratchDispatchOn(p.t, scratchDispatchOptions{root: p.root, binary: binary, natsURL: p.broker, log: p.dispatchLog, github: w.github.url, env: env}))
	p.note("Dispatch's App reads GitHub at %s; conflict worker %s over origin %s", w.github.url, w.worker, w.server)
	return w.board, w
}

func (p *deliveryRankProof) windowFixture() *rankWindow {
	w := &rankWindow{t: p.t, repo: rankWindowRepo}
	w.origin()
	w.worker = w.startWorker()
	w.github = newRankWindowGitHub(p.t, w.repo, w.base)
	w.github.url = githubtest.Server(p.t, githubtest.Spec{Handle: w.github.serve})
	w.ci = rankCIRecords(p.t, p.broker)
	return w
}

func (w *rankWindow) otherRepository(repo string) *rankWindow {
	other := &rankWindow{t: w.t, board: w.board, repo: repo, server: w.server, worker: w.worker, ci: w.ci}
	other.origin()
	other.github = newRankWindowGitHub(w.t, repo, other.base)
	w.github.mu.Lock()
	other.github.repoID = len(w.github.others) + 2
	w.github.others = append(w.github.others, other.github)
	w.github.mu.Unlock()
	return other
}

func (w *rankWindow) on(env ...string) {
	w.t.Helper()
	w.turnOn(w.board.server, env...)
}

func (w *rankWindow) turnOn(server *scratchDispatch, env ...string) []string {
	w.t.Helper()
	server.stop()
	repos := []string{w.repo}
	w.github.mu.Lock()
	for _, other := range w.github.others {
		repos = append(repos, other.repo)
	}
	w.github.mu.Unlock()
	server.env = append(append(server.env, "DISPATCH_MERGE_WINDOW_REPOS="+strings.Join(repos, ","), "DISPATCH_MERGE_WINDOW_WORKER_URL="+w.worker), env...)
	server.start()
	w.board.note("started Dispatch at %s again on the step's database with its merge window on over %v", server.base, repos)
	return repos
}

func (w *rankWindow) rollTo(branch *scratchDispatch) {
	w.t.Helper()
	if !w.board.server.stop() {
		w.t.Fatal("the earlier process did not stop cleanly")
	}
	w.board.note("the earlier process stopped")
	key := rankReconcileLease + "/" + strconv.FormatInt(rankReconcilePeriod.Nanoseconds(), 10)
	asked := time.Now()
	periodBound := testwait.Bounded(w.t, rankReconcilePeriod+time.Minute, 5*time.Second)
	var passes string
	if !testwait.Holds(periodBound, time.Second, func() bool {
		var rows int
		var served bool
		if err := w.board.pool.QueryRow(w.t.Context(), `select count(*),
				coalesce(string_agg(format('%s period_ns %s boundary %s', lease, period_ns, boundary), '; ' order by lease), ''),
				coalesce(bool_or(period_ns = $3 and boundary >= $4), false)
			from duty_passes where lease in ($1, $2)`,
			rankReconcileLease, key, rankReconcilePeriod.Nanoseconds(), time.Now().UTC().Truncate(rankReconcilePeriod)).Scan(&rows, &passes, &served); err != nil {
			w.t.Fatal(err)
		}
		if rows == 0 {
			w.t.Fatalf("duty_passes holds no row of %s or %s, and the earlier process's first reconcile pass writes one: these names no longer match duty.passKey and duty.readPeriod", rankReconcileLease, key)
		}
		return !served
	}) {
		w.t.Fatalf("waited %s for a reconcile period that no process's pass has served: duty_passes holds %s", periodBound, passes)
	}
	w.board.note("no process's pass has served the reconcile period of %s, %s after the step asked: duty_passes holds %s", time.Now().UTC().Truncate(rankReconcilePeriod).Format(time.TimeOnly), time.Since(asked).Round(time.Second), passes)
	var on time.Time
	if err := w.board.pool.QueryRow(w.t.Context(), `select clock_timestamp()`).Scan(&on); err != nil {
		w.t.Fatal(err)
	}
	repos := w.turnOn(branch)
	readBound := testwait.Bounded(w.t, rankWindowWait, 5*time.Second)
	var read bool
	var rows string
	if !testwait.Holds(readBound, 250*time.Millisecond, func() bool {
		if err := w.board.pool.QueryRow(w.t.Context(), `select count(*) filter (where reviews_read and read_at >= $3) = $2,
				coalesce(string_agg(format('%s reviews_read %s read_at %s', repo, reviews_read, read_at), '; ' order by repo), 'no row')
			from merge_window_repositories where repo = any($1)`, repos, len(repos), on).Scan(&read, &rows); err != nil {
			w.t.Fatal(err)
		}
		return read
	}) {
		w.t.Fatalf("waited %s for a complete read of the branch's window, begun after %s, to record the review rules of %v: %s", readBound, on.UTC().Format(time.RFC3339Nano), repos, rows)
	}
	w.board.note("a complete read of the branch's window recorded the review rules: %s", rows)
}

func (w *rankWindow) origin() {
	t := w.t
	root := t.TempDir()
	if w.server == "" {
		w.server = filepath.Join(root, "server")
	}
	bare := filepath.Join(w.server, filepath.FromSlash(w.repo)+".git")
	if err := os.MkdirAll(filepath.Dir(bare), 0o700); err != nil {
		t.Fatal(err)
	}
	w.git = fixturegit.Isolated(t, root).With("GIT_ALLOW_PROTOCOL=file", "GIT_AUTHOR_NAME=Delivery rank", "GIT_AUTHOR_EMAIL=rank@example.test",
		"GIT_COMMITTER_NAME=Delivery rank", "GIT_COMMITTER_EMAIL=rank@example.test")
	w.git.Run(root, fixturegit.InitBare(bare, "main")...)
	w.git.Run(bare, "git", "config", "uploadpack.allowFilter", "true")
	w.git.Run(bare, "git", "config", "uploadpack.allowAnySHA1InWant", "true")
	w.work = filepath.Join(root, "work")
	w.git.Run(root, fixturegit.InitWorkTree(w.work, "main")...)
	w.git.Run(w.work, "git", "remote", "add", "origin", "file://"+bare)
	w.base = w.commit("", "main: the widgets", map[string]string{"s.txt": "base\n", "README": "widgets\n"})
	w.git.Run(w.work, "git", "push", "--quiet", "origin", w.base+":refs/heads/main")
}

func (w *rankWindow) commit(parent, message string, files map[string]string) string {
	if parent != "" {
		w.git.Run(w.work, "git", "checkout", "--quiet", "--detach", parent)
	}
	for name, content := range files {
		path := filepath.Join(w.work, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
			w.t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
			w.t.Fatal(err)
		}
	}
	w.git.Run(w.work, "git", "add", "-A")
	w.git.Run(w.work, "git", "commit", "--quiet", "-m", message)
	sha := w.git.Run(w.work, "git", "rev-parse", "HEAD")
	w.git.Run(w.work, "git", "push", "--quiet", "origin", sha+":refs/fixture/"+sha)
	return sha
}

func (w *rankWindow) startWorker() string {
	t := w.t
	binary := testbuild.EnvoyBinary(t, "./cmd/merge-window")
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	address := listener.Addr().String()
	listener.Close()
	cmd := exec.Command(binary)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + t.TempDir(), "MERGE_WINDOW_LISTEN=" + address,
		"MERGE_WINDOW_GIT_DIR=" + t.TempDir(), "MERGE_WINDOW_ORIGIN=file://" + w.server, "MERGE_WINDOW_PARALLEL=2"}
	logs := &syncBuffer{}
	cmd.Stdout, cmd.Stderr = logs, logs
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	exited := make(chan struct{})
	go func() { _ = cmd.Wait(); close(exited) }()
	t.Cleanup(func() {
		_ = cmd.Process.Signal(os.Interrupt)
		select {
		case <-exited:
		case <-time.After(15 * time.Second):
			_ = cmd.Process.Kill()
			testwait.Receive(t, "the conflict worker to exit after its kill", exited)
		}
		if t.Failed() {
			t.Logf("conflict worker log:\n%s", logs.String())
		}
	})
	url := "http://" + address
	if !testwait.Holds(30*time.Second, 50*time.Millisecond, func() bool {
		resp, err := pollClient.Get(url + "/livez")
		if err != nil {
			return false
		}
		resp.Body.Close()
		return resp.StatusCode == http.StatusOK
	}) {
		t.Fatalf("the conflict worker did not serve %s:\n%s", url, logs.String())
	}
	return url
}

func rankCIRecords(t *testing.T, broker string) jetstream.KeyValue {
	t.Helper()
	js := workflowJetStream(t, broker)
	kv, err := js.CreateKeyValue(t.Context(), jetstream.KeyValueConfig{Bucket: rankCIBucket, TTL: time.Hour})
	if errors.Is(err, jetstream.ErrBucketExists) {
		kv, err = js.KeyValue(t.Context(), rankCIBucket)
	}
	if err != nil {
		t.Fatalf("make the CI record bucket %s: %v", rankCIBucket, err)
	}
	return kv
}

type rankWindowStack struct {
	Number int
	Trunk  string
}

type rankWindowPull struct {
	Number                        int
	Head, HeadRef, BaseRef, Title string
	Body                          string
	Stack                         *rankWindowStack
	ApprovedAt                    time.Time
	ChangesRequestedAt            time.Time
}

func (w *rankWindow) open(number int, issue scratchIssue, head, baseRef string, stack *rankWindowStack) rankWindowPull {
	w.t.Helper()
	pull := rankWindowPull{Number: number, Head: head, HeadRef: "legion/" + issue.Key, BaseRef: baseRef,
		Title: issue.Key + ": the change of " + issue.Key, Body: statesClaim(issue.Key), Stack: stack, ApprovedAt: time.Now().UTC()}
	w.github.put(pull)
	w.passed(number, head)
	w.board.note("opened #%d of %s at %s, %s into %s, approved and %s passed at its head", number, issue.Key, head[:7], pull.HeadRef, baseRef, rankWindowRequired)
	return pull
}

func (w *rankWindow) passed(number int, head string) {
	w.t.Helper()
	now := time.Now().UTC()
	owner, name, _ := strings.Cut(w.repo, "/")
	record := map[string]any{
		"owner": owner, "repo": name, "number": strconv.Itoa(number), "sha": head,
		"checks": map[string]any{rankWindowRequired: map[string]any{"name": rankWindowRequired, "check_run_id": 9000 + number,
			"url": "https://github.com/" + w.repo + "/runs/" + strconv.Itoa(9000+number), "status": "completed", "conclusion": "success",
			"observed_at": now.Format(time.RFC3339)}},
		"suites": map[string]any{}, "last_event_at": now.UnixMilli(), "generation": 1, "schema": 1, "webhook": true, "webhook_at": now.UnixMilli(),
	}
	value, err := json.Marshal(record)
	if err != nil {
		w.t.Fatal(err)
	}
	key := strings.Join([]string{owner, name, "pr" + strconv.Itoa(number), head}, ".")
	if _, err := w.ci.Put(w.t.Context(), key, value); err != nil {
		w.t.Fatalf("write the CI record of #%d at %s: %v", number, head, err)
	}
}

type rankVerdict struct {
	Posted                     bool
	Conclusion, Title, Summary string
}

func (v rankVerdict) String() string {
	if !v.Posted {
		return "no merge-window run"
	}
	return fmt.Sprintf("%s %q", v.Conclusion, v.Title)
}

func (v rankVerdict) held(holders ...int) bool {
	names := make([]string, len(holders))
	for i, n := range holders {
		names[i] = fmt.Sprintf("#%d", n)
	}
	return v.Posted && v.Conclusion == "failure" && v.Title == "Held by "+strings.Join(names, ", ")
}

func (v rankVerdict) free() bool { return v.Posted && v.Conclusion == "success" }

func (v rankVerdict) waitsForCap(number, cap, above int) bool {
	waits := fmt.Sprintf("%d pull requests wait", above)
	if above == 0 {
		waits = "no pull request waits"
	} else if above == 1 {
		waits = "1 pull request waits"
	}
	return v.Posted && v.Conclusion == "failure" &&
		v.Title == fmt.Sprintf("Waiting for the queue cap: #%d waits for a place in a queue capped at %d", number, cap) &&
		strings.Contains(v.Summary, fmt.Sprintf(", and %s above it", waits))
}

func (w *rankWindow) verdicts(what string, want func(map[int]rankVerdict) bool, pulls ...rankWindowPull) map[int]rankVerdict {
	w.t.Helper()
	read := func() map[int]rankVerdict {
		got := map[int]rankVerdict{}
		for _, pull := range pulls {
			got[pull.Number] = w.github.verdict(pull.Head)
		}
		return got
	}
	var got map[int]rankVerdict
	if !testwait.Holds(rankWindowWait, 200*time.Millisecond, func() bool { got = read(); return want(got) }) {
		w.t.Fatalf("waited %s for %s: the window posted %s", rankWindowWait, what, rankVerdictsText(got))
	}
	w.board.note("%s: the window posted %s", what, rankVerdictsText(got))
	return got
}

func (w *rankWindow) judgeAgain() int64 {
	w.t.Helper()
	release := w.board.holdWindowLease()
	var issued int64
	if err := w.board.pool.QueryRow(w.t.Context(), `select case when is_called then last_value else 0 end
		from merge_window_judgements`).Scan(&issued); err != nil {
		w.t.Fatal(err)
	}
	tag, err := w.board.pool.Exec(w.t.Context(), `update merge_window_passes
		set completed = '', pending = '', retry_at = null where repo = $1`, w.repo)
	if err != nil {
		w.t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		w.t.Fatalf("no completed window pass for %s to judge again", w.repo)
	}
	release()
	if _, err := w.board.pool.Exec(w.t.Context(), `select pg_notify('dispatch_merge_window', '')`); err != nil {
		w.t.Fatal(err)
	}
	testwait.WithinPolling(w.t, rankWindowWait, 50*time.Millisecond, "a new completed window judgement after the edit", func() bool {
		var complete bool
		if err := w.board.pool.QueryRow(w.t.Context(), `select completed <> '' and pending = ''
			from merge_window_passes where repo = $1`, w.repo).Scan(&complete); err != nil {
			w.t.Fatal(err)
		}
		return complete
	})
	w.board.note("the window completed a new judgement after the edit")
	return issued
}

func (w *rankWindow) botJudgesAgain() {
	w.t.Helper()
	issued := w.judgeAgain()
	var judged int64
	testwait.WithinPolling(w.t, rankWindowWait, 50*time.Millisecond, "the merge bot's judgement of a pass after the edit", func() bool {
		if err := w.board.pool.QueryRow(w.t.Context(), `select coalesce(max(judgement), 0) from merge_bot_judgements
			where repo = $1`, w.repo).Scan(&judged); err != nil {
			w.t.Fatal(err)
		}
		return judged > issued
	})
	w.board.note("the merge bot took judgement %d, above %d, the last the window issued before the edit's pass", judged, issued)
}

func rankVerdictsText(verdicts map[int]rankVerdict) string {
	numbers := slices.Sorted(maps.Keys(verdicts))
	parts := make([]string, len(numbers))
	for i, n := range numbers {
		parts[i] = fmt.Sprintf("#%d %s", n, verdicts[n])
	}
	return strings.Join(parts, "; ")
}

type rankCheckRun struct {
	ID                               int64
	Head, Conclusion, Title, Summary string
	CompletedAt                      time.Time
}

type rankWindowGitHub struct {
	t             *testing.T
	url           string
	mu            sync.Mutex
	repo          string
	repoID        int
	others        []*rankWindowGitHub
	base          string
	requiredCheck string
	pulls         map[int]rankWindowPull
	runs          []rankCheckRun
	nextRun       int64
	unserved      []string
}

func newRankWindowGitHub(t *testing.T, repo, base string) *rankWindowGitHub {
	t.Helper()
	g := &rankWindowGitHub{t: t, repo: repo, repoID: 1, base: base, requiredCheck: rankWindowRequired, pulls: map[int]rankWindowPull{}, nextRun: 1000}
	t.Cleanup(func() {
		g.mu.Lock()
		defer g.mu.Unlock()
		if t.Failed() && len(g.unserved) > 0 {
			t.Logf("fake GitHub answered 404 to: %s", strings.Join(g.unserved, "; "))
		}
	})
	return g
}

func (g *rankWindowGitHub) put(p rankWindowPull) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.pulls[p.Number] = p
}

func (g *rankWindowGitHub) verdict(head string) rankVerdict {
	g.mu.Lock()
	defer g.mu.Unlock()
	for i := len(g.runs) - 1; i >= 0; i-- {
		if run := g.runs[i]; run.Head == head {
			return rankVerdict{Posted: true, Conclusion: run.Conclusion, Title: run.Title, Summary: run.Summary}
		}
	}
	return rankVerdict{}
}

func (g *rankWindowGitHub) created(head string) []rankCheckRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	var runs []rankCheckRun
	for _, run := range g.runs {
		if run.Head == head {
			runs = append(runs, run)
		}
	}
	return runs
}

func (g *rankWindowGitHub) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.runs)
}

func (g *rankWindowGitHub) since(mark int) []rankCheckRun {
	g.mu.Lock()
	defer g.mu.Unlock()
	return slices.Clone(g.runs[mark:])
}

func (g *rankWindowGitHub) encode(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	if err := json.NewEncoder(w).Encode(v); err != nil {
		g.t.Errorf("encode the fake GitHub's answer: %v", err)
	}
}

func (g *rankWindowGitHub) serve(w http.ResponseWriter, r *http.Request) {
	repo := "/repos/" + g.repo
	path := r.URL.Path
	g.mu.Lock()
	defer g.mu.Unlock()
	for _, other := range g.others {
		if path == "/repos/"+other.repo || strings.HasPrefix(path, "/repos/"+other.repo+"/") {
			other.serve(w, r)
			return
		}
	}
	switch {
	case r.Method == http.MethodGet && path == "/app":
		g.encode(w, http.StatusOK, map[string]any{"id": 1, "slug": "delivery-rank-window"})
	case r.Method == http.MethodGet && (path == "/app/installations" || path == "/app/hook/deliveries"):
		g.encode(w, http.StatusOK, []any{})
	case r.Method == http.MethodGet && path == repo+"/installation":
		g.encode(w, http.StatusOK, map[string]any{"id": 1, "app_slug": "delivery-rank-window",
			"permissions": map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read", "checks": "write"}})
	case r.Method == http.MethodGet && path == repo:
		g.encode(w, http.StatusOK, map[string]any{"id": g.repoID, "full_name": g.repo, "default_branch": "main"})
	case r.Method == http.MethodPost && strings.HasPrefix(path, "/app/installations/") && strings.HasSuffix(path, "/access_tokens"):
		var grant struct {
			RepositoryIDs []int             `json:"repository_ids"`
			Permissions   map[string]string `json:"permissions"`
		}
		_ = json.NewDecoder(r.Body).Decode(&grant)
		var scope []map[string]any
		if len(grant.RepositoryIDs) > 0 {
			if slices.Contains(grant.RepositoryIDs, g.repoID) {
				scope = append(scope, map[string]any{"id": g.repoID, "full_name": g.repo})
			}
			for _, repository := range g.others {
				if slices.Contains(grant.RepositoryIDs, repository.repoID) {
					scope = append(scope, map[string]any{"id": repository.repoID, "full_name": repository.repo})
				}
			}
		}
		token := "ghs_delivery_rank_window_read"
		if grant.Permissions["checks"] == "write" {
			token = "ghs_delivery_rank_window_checks"
		}
		g.encode(w, http.StatusCreated, map[string]any{"token": token, "expires_at": time.Now().Add(time.Hour).Format(time.RFC3339),
			"permissions": grant.Permissions, "repositories": scope})
	case r.Method == http.MethodPost && path == "/graphql":
		g.graphQL(w, r)
	case r.Method == http.MethodGet && path == repo+"/rules/branches/main":
		g.encode(w, http.StatusOK, []any{map[string]any{"type": "required_status_checks",
			"parameters": map[string]any{"required_status_checks": []any{
				map[string]any{"context": g.requiredCheck}, map[string]any{"context": rankWindowCheck},
			}}}})
	case r.Method == http.MethodGet && strings.HasPrefix(path, repo+"/commits/") && strings.HasSuffix(path, "/check-runs"):
		head := strings.TrimSuffix(strings.TrimPrefix(path, repo+"/commits/"), "/check-runs")
		g.checkRuns(w, r, head)
	case r.Method == http.MethodPost && path == repo+"/check-runs":
		var run struct {
			Name, Status, Conclusion string
			HeadSHA                  string `json:"head_sha"`
			Output                   struct{ Title, Summary string }
			CompletedAt              time.Time `json:"completed_at"`
		}
		if err := json.NewDecoder(r.Body).Decode(&run); err != nil || run.Name != rankWindowCheck {
			g.t.Errorf("the window created a check run that is not %s: %+v (%v)", rankWindowCheck, run, err)
		}
		g.nextRun++
		g.runs = append(g.runs, rankCheckRun{ID: g.nextRun, Head: run.HeadSHA, Conclusion: run.Conclusion, Title: run.Output.Title,
			Summary: run.Output.Summary, CompletedAt: run.CompletedAt})
		g.encode(w, http.StatusCreated, map[string]any{"id": g.nextRun})
	case r.Method == http.MethodPatch && strings.HasPrefix(path, repo+"/check-runs/"):
		id, _ := strconv.ParseInt(strings.TrimPrefix(path, repo+"/check-runs/"), 10, 64)
		var patch struct {
			Output struct{ Title, Summary string }
		}
		_ = json.NewDecoder(r.Body).Decode(&patch)
		i := slices.IndexFunc(g.runs, func(run rankCheckRun) bool { return run.ID == id })
		if i < 0 {
			g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
			return
		}
		g.runs[i].Title, g.runs[i].Summary = patch.Output.Title, patch.Output.Summary
		g.encode(w, http.StatusOK, map[string]any{"id": id})
	case r.Method == http.MethodGet && strings.HasPrefix(path, repo+"/pulls/"):
		g.pull(w, strings.TrimPrefix(path, repo+"/pulls/"))
	default:
		g.unserved = append(g.unserved, r.Method+" "+r.URL.RequestURI())
		g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	}
}

func (g *rankWindowGitHub) checkRuns(w http.ResponseWriter, r *http.Request, head string) {
	var runs []rankCheckRun
	for _, run := range g.runs {
		if run.Head == head {
			runs = append(runs, run)
		}
	}
	if r.URL.Query().Get("filter") == "latest" && len(runs) > 0 {
		latest := runs[0]
		for _, run := range runs[1:] {
			if run.CompletedAt.After(latest.CompletedAt) || run.CompletedAt.Equal(latest.CompletedAt) && run.ID > latest.ID {
				latest = run
			}
		}
		runs = []rankCheckRun{latest}
	}
	page, _ := strconv.Atoi(r.URL.Query().Get("page"))
	start := min(max(page-1, 0)*100, len(runs))
	end := min(start+100, len(runs))
	answer := []any{}
	for _, run := range runs[start:end] {
		answer = append(answer, map[string]any{"id": run.ID, "name": rankWindowCheck, "head_sha": head, "status": "completed",
			"conclusion": run.Conclusion, "completed_at": run.CompletedAt, "app": map[string]any{"id": 1},
			"output": map[string]any{"title": run.Title, "summary": run.Summary}})
	}
	g.encode(w, http.StatusOK, map[string]any{"total_count": len(runs), "check_runs": answer})
}

func (g *rankWindowGitHub) pull(w http.ResponseWriter, rest string) {
	number, tail, _ := strings.Cut(rest, "/")
	n, err := strconv.Atoi(number)
	p, held := g.pulls[n]
	switch {
	case err != nil || !held || (tail != "" && tail != "commits"):
		g.encode(w, http.StatusNotFound, map[string]any{"message": "Not Found"})
	case tail == "commits":
		g.encode(w, http.StatusOK, []any{})
	default:
		g.encode(w, http.StatusOK, map[string]any{
			"number": n, "title": p.Title, "body": p.Body, "html_url": fmt.Sprintf("https://github.com/%s/pull/%d", g.repo, n),
			"state": "open", "merged": false, "updated_at": p.ApprovedAt.Format(time.RFC3339),
			"head": map[string]any{"ref": p.HeadRef, "sha": p.Head, "repo": map[string]any{"full_name": g.repo}},
			"base": map[string]any{"ref": p.BaseRef, "repo": map[string]any{"full_name": g.repo}},
		})
	}
}

func (p rankWindowPull) node() map[string]any {
	var stack any
	if p.Stack != nil {
		stack = map[string]any{"number": p.Stack.Number, "baseRefName": p.Stack.Trunk}
	}
	review := map[string]any{"databaseId": 100*p.Number + 1, "state": "APPROVED", "submittedAt": p.ApprovedAt.Format(time.RFC3339Nano),
		"author": map[string]any{"login": "alice"}, "commit": map[string]any{"oid": p.Head}}
	history := maps.Clone(review)
	history["authorCanPushToRepository"] = true
	opinion := review
	histories := []any{history}
	updatedAt := p.ApprovedAt
	reviewDecision := "APPROVED"
	if !p.ChangesRequestedAt.IsZero() {
		updatedAt = p.ChangesRequestedAt
		reviewDecision = "CHANGES_REQUESTED"
		opinion = maps.Clone(review)
		opinion["databaseId"] = 100*p.Number + 2
		opinion["state"] = "CHANGES_REQUESTED"
		opinion["submittedAt"] = p.ChangesRequestedAt.Format(time.RFC3339Nano)
		changed := maps.Clone(opinion)
		changed["authorCanPushToRepository"] = true
		histories = append(histories, changed)
	}
	return map[string]any{"number": p.Number, "state": "OPEN", "updatedAt": updatedAt.Format(time.RFC3339Nano),
		"headRefOid": p.Head, "headRefName": p.HeadRef, "baseRefName": p.BaseRef,
		"isCrossRepository": false, "isDraft": false, "isInMergeQueue": false, "mergeable": "MERGEABLE",
		"reviewDecision": reviewDecision, "stack": stack, "title": p.Title,
		"labels":                   map[string]any{"nodes": []any{}},
		"latestOpinionatedReviews": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{opinion}},
		"reviews":                  map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": histories}}
}

type rankWindowQuery struct {
	Query     string         `json:"query"`
	Variables map[string]any `json:"variables"`
}

func (g *rankWindowGitHub) graphQL(w http.ResponseWriter, r *http.Request) {
	var body rankWindowQuery
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
		g.t.Errorf("decode a GraphQL request: %v", err)
	}
	owner, _ := body.Variables["owner"].(string)
	name, _ := body.Variables["name"].(string)
	search, _ := body.Variables["query"].(string)
	for _, other := range g.others {
		if owner+"/"+name == other.repo || strings.Contains(search, "repo:"+other.repo+" ") {
			other.mu.Lock()
			defer other.mu.Unlock()
			other.answerGraphQL(w, body)
			return
		}
	}
	g.answerGraphQL(w, body)
}

func (g *rankWindowGitHub) answerGraphQL(w http.ResponseWriter, body rankWindowQuery) {
	numbers := make([]int, 0, len(g.pulls))
	for n := range g.pulls {
		numbers = append(numbers, n)
	}
	slices.Sort(numbers)
	nodes := make([]any, len(numbers))
	for i, n := range numbers {
		nodes[i] = g.pulls[n].node()
	}
	data := map[string]any{"rateLimit": map[string]any{"cost": 1, "remaining": 4999}}
	var errs []any
	switch {
	case strings.Contains(body.Query, "mergeQueue"):
		data["repository"] = map[string]any{"nameWithOwner": g.repo, "defaultBranchRef": map[string]any{"name": "main", "target": map[string]any{"oid": g.base}},
			"mergeQueue": map[string]any{"entries": map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": []any{}}}}
	case strings.Contains(body.Query, "pullRequests(states:OPEN"):
		data["repository"] = map[string]any{"nameWithOwner": g.repo,
			"pullRequests": map[string]any{"pageInfo": map[string]any{"hasNextPage": false, "endCursor": strconv.Itoa(len(nodes))}, "nodes": nodes}}
	case strings.Contains(body.Query, "search("):
		data["search"] = map[string]any{"pageInfo": map[string]any{"hasNextPage": false}, "nodes": nodes}
	default:
		repository := map[string]any{"nameWithOwner": g.repo}
		for i := 0; ; i++ {
			n, ok := body.Variables[fmt.Sprintf("n%d", i)].(float64)
			if !ok {
				break
			}
			alias := fmt.Sprintf("p%d", i)
			if p, found := g.pulls[int(n)]; found {
				repository[alias] = p.node()
				continue
			}
			repository[alias] = nil
			errs = append(errs, map[string]any{"type": "NOT_FOUND", "message": fmt.Sprintf("Could not resolve to a PullRequest with the number of %d.", int(n)), "path": []any{"repository", alias}})
		}
		data["repository"] = repository
	}
	answer := map[string]any{"data": data}
	if errs != nil {
		answer["errors"] = errs
	}
	g.encode(w, http.StatusOK, answer)
}
