package daemon

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/envoybus/envoybustest"
	"github.com/sjawhar/envoy/hosttool"
	"github.com/sjawhar/envoy/webhooktest"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/execfile"
	"github.com/sjawhar/legion/daemon/internal/fixtureenv"
	"github.com/sjawhar/legion/daemon/internal/fixturegit"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/shellprefix"
	"github.com/sjawhar/legion/daemon/internal/runtime/tmux"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testtmp"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const mountedReviewerAgent = "LEGION_TEST_MOUNTED_REVIEWER_AGENT"

const mountedReviewFile = "read-me.txt"

type mountedReview struct {
	Task, Repository, Directory, Checkout, Head, Base, File, BaseFile, Session string
	Number, PID                                                                int
	PullID                                                                     int64
	Identity                                                                   reportTaskIdentity
	First, Retry                                                               report.Receipt
	WrongHeadCode, WrongLaunchCode, WrongRepositoryCode, WrongPullCode         string
	UnprovedPullCode, SwappedAssignmentCode                                    string
	Interrupted                                                                bool
}

type mountedReviewDirective struct {
	OtherPull       *report.ResultPullRequest `json:"other_pull,omitempty"`
	OtherAssignment *reportTaskIdentity       `json:"other_assignment,omitempty"`
}

func openMountedPull(r *tasksRig, branch, head string) attestationPullObservation {
	r.t.Helper()
	var pull attestationPullObservation
	r.hub("review-fixture", http.MethodPost, "/repos/"+liveRepo+"/pulls",
		map[string]string{"head": branch, "base": "main", "title": "Dispatch: " + r.key}, http.StatusCreated, &pull)
	if pull.Number <= 0 || pull.ID <= 0 || pull.Head.SHA != head {
		r.t.Fatalf("fixture pull on %s has no exact provider identity", branch)
	}
	return pull
}

func mountedPullEvents(r *tasksRig, db *pgx.Conn, natsURL string) func(string, attestationPullObservation, string, string, time.Time) {
	t := r.t
	t.Helper()
	publisher, err := envoybustest.ConnectOwningStream([]string{natsURL}, envoybustest.WithName("mounted-review-pull-events"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(publisher.Close)
	const secret = "mounted-review-fixture"
	handler := webhooktest.GitHubHandler(secret, "@legion", "", publisher, nil)
	return func(repository string, pull attestationPullObservation, branch, base string, at time.Time) {
		t.Helper()
		owner, project, _ := strings.Cut(repository, "/")
		repo := map[string]any{"id": attestationRepositoryID, "full_name": repository, "name": project,
			"owner": map[string]string{"login": owner}}
		title := "Dispatch: " + r.key
		body, err := json.Marshal(map[string]any{"action": "opened", "number": pull.Number, "repository": repo,
			"pull_request": map[string]any{
				"id": pull.ID, "number": pull.Number, "title": title, "body": title, "state": "open",
				"html_url":   fmt.Sprintf("https://github.com/%s/pull/%d", repository, pull.Number),
				"updated_at": at.Format(time.RFC3339Nano), "user": map[string]string{"login": "example-author"},
				"head": map[string]any{"sha": pull.Head.SHA, "ref": branch, "repo": repo},
				"base": map[string]any{"sha": base, "ref": "main", "repo": repo},
			}})
		if err != nil {
			t.Fatal(err)
		}
		mac := hmac.New(sha256.New, []byte(secret))
		_, _ = mac.Write(body)
		request := httptest.NewRequestWithContext(t.Context(), http.MethodPost, "/webhook/github", bytes.NewReader(body))
		request.Header.Set("X-GitHub-Delivery", uuid.NewString())
		request.Header.Set("X-GitHub-Event", "pull_request")
		request.Header.Set("X-Hub-Signature-256", "sha256="+hex.EncodeToString(mac.Sum(nil)))
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, request)
		if response.Code != http.StatusOK {
			t.Fatalf("listener refused synthetic pull event for %s#%d: HTTP %d", repository, pull.Number, response.Code)
		}
		testwait.WithinPolling(t, 8*time.Second, testwait.Poll, "Dispatch to store the provider observation", func() bool {
			var observed bool
			err := db.QueryRow(t.Context(), `select exists(select from pull_request_heads
				where repo = $1 and number = $2 and pull_repository_id = $3 and pull_request_id = $4
				and head_sha = $5 and base_sha = $6)`, repository, pull.Number, attestationRepositoryID, pull.ID, pull.Head.SHA, base).Scan(&observed)
			if err != nil {
				t.Fatal(err)
			}
			return observed
		})
	}
}

func TestMountedReviewerSeed(t *testing.T) {
	testdb.ServerDSN(t)
	seedAttestationRigOn(t, testnats.InProcessURL(t), nil, nil)
	t.Log("mounted seed boundary: Dispatch client ready")
}

func TestMountedReviewersReadTheirAssignedPull(t *testing.T) {
	t.Parallel()
	testdb.ServerDSN(t)
	observations := make(chan mountedReview, 2*5)
	var interrupted atomic.Bool
	var otherPull atomic.Pointer[report.ResultPullRequest]
	writerAssignment := make(chan reportTaskIdentity, 1)
	retire := make(chan struct{})
	observer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var seen mountedReview
		if r.Method != http.MethodPost || json.NewDecoder(http.MaxBytesReader(w, r.Body, 64<<10)).Decode(&seen) != nil {
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		status := http.StatusOK
		if seen.Task == "server" && seen.First.ID == "" && interrupted.CompareAndSwap(false, true) {
			seen.Interrupted, status = true, http.StatusServiceUnavailable
		}
		select {
		case observations <- seen:
			if seen.Interrupted {
				select {
				case <-retire:
				case <-r.Context().Done():
					return
				}
			}
			var directive mountedReviewDirective
			if seen.First.ID == "" {
				switch seen.Task {
				case "writer":
					select {
					case writerAssignment <- seen.Identity:
					default:
					}
				case "reader":
					directive.OtherPull = otherPull.Load()
					select {
					case assignment := <-writerAssignment:
						directive.OtherAssignment = &assignment
					case <-r.Context().Done():
						return
					}
				}
			}
			if status != http.StatusOK {
				w.WriteHeader(status)
			} else {
				w.Header().Set("Content-Type", "application/json")
				_ = json.NewEncoder(w).Encode(directive)
			}
		default:
			w.WriteHeader(http.StatusConflict)
		}
	}))
	t.Cleanup(observer.Close)
	t.Log("mounted fixture: build Legion")
	legion := buildLegion(t)
	t.Log("mounted fixture: seed Dispatch and Git")
	natsURL := testnats.InProcessURL(t)
	r, dispatchClient := seedAttestationRigOn(t, natsURL, func(r *tasksRig) {
		t.Log("mounted fixture: configure tmux and local Git")
		installMountedReviewRuntime(t, r, legion, observer.URL)
	}, nil)
	t.Log("mounted fixture: prepare competing pulls")
	oldBase := r.repo.Commit(t, "main", map[string]string{mountedReviewFile: "issue base\n"}, "Base of the issue pull")
	issueBranch := claim.IssueBranch(r.key)
	issueHead := r.repo.Commit(t, issueBranch, map[string]string{mountedReviewFile: "merged issue work\n"}, "Issue work")
	provider, issueNumber := attestationPull(r, issueBranch, issueHead, oldBase)
	opening := report.OpeningGitHubReference{Repository: liveRepo, Number: issueNumber, Kind: "pull_request", RepositoryID: attestationRepositoryID}
	if err := provider.QueryRow(t.Context(), `update pull_request_heads set state = 'merged', merge_commit_sha = $3, merged_at = now()
		where repo = $1 and number = $2 returning pull_request_id`, liveRepo, issueNumber, issueHead).Scan(&opening.PullID); err != nil {
		t.Fatal(err)
	}
	r.githubMu.Lock()
	r.merged[issueNumber] = issueHead
	r.githubMu.Unlock()
	if rows, err := provider.Exec(t.Context(), `update events set payload = jsonb_set(payload, '{opening_github_reference}', $2::jsonb)
		where issue_key = $1 and type = 'issue.created'`, r.key, opening); err != nil || rows.RowsAffected() != 1 {
		t.Fatalf("set the issue's competing opening pull: %v", err)
	}

	base := r.repo.Commit(t, "main", map[string]string{mountedReviewFile: "task base\n"}, "Base of the task pulls")
	first := r.repo.Commit(t, "readers", map[string]string{mountedReviewFile: "reader work\n"}, "Reader work")
	second := r.repo.Commit(t, "servers", map[string]string{mountedReviewFile: "server work\n"}, "Server work")
	r.git.Run(r.repo.Dir(), "git", "update-ref", "refs/heads/writers", first)
	reader := openMountedPull(r, "readers", first)
	server := openMountedPull(r, "servers", second)
	writer := openMountedPull(r, "writers", first)
	conflict := openMountedPull(r, "conflict", r.repo.Commit(t, "conflict", map[string]string{mountedReviewFile: "must not be reviewed\n"}, "Conflicting pull"))
	observePull := mountedPullEvents(r, provider, natsURL)
	at := time.Now().UTC().Truncate(time.Second).Add(-time.Minute)
	observePull(liveRepo, reader, "readers", base, at)
	observePull(liveRepo, server, "servers", base, at)
	observePull(liveRepo, writer, "writers", base, at)
	observePull(liveRepo, conflict, "conflict", base, at)
	otherPull.Store(&report.ResultPullRequest{Repository: liveRepo, Number: writer.Number, RepositoryID: attestationRepositoryID, PullID: writer.ID})
	wants := map[string]mountedReview{
		"reader":   {Number: reader.Number, PullID: reader.ID, Checkout: first, Head: first, Base: base, File: "reader work\n", BaseFile: "task base\n"},
		"server":   {Number: server.Number, PullID: server.ID, Checkout: second, Head: second, Base: base, File: "server work\n", BaseFile: "task base\n"},
		"writer":   {Number: writer.Number, PullID: writer.ID, Checkout: first, Head: first, Base: base, File: "reader work\n", BaseFile: "task base\n"},
		"fallback": {Number: issueNumber, PullID: opening.PullID, Checkout: issueHead, Head: issueHead, Base: oldBase, File: "merged issue work\n", BaseFile: "issue base\n"},
	}
	var tasks []dispatch.WorkflowTask
	for _, id := range []string{"reader", "server", "writer", "fallback"} {
		pull := wants[id].Number
		if id == "fallback" {
			pull = 0
		}
		tasks = append(tasks, dispatch.WorkflowTask{ID: id, Role: "reviewer", Type: "review", Agent: id,
			Workspace: new("worktree"), Repository: liveRepo, PullRequest: pull, Merges: new(false), Needs: []string{}})
	}
	tasks = append(tasks, dispatch.WorkflowTask{ID: "conflict", Role: "reviewer", Type: "review", Agent: "conflict",
		Workspace: new("worktree"), Repository: liveRepo, PullRequest: conflict.Number, Merges: new(false), Needs: []string{}})
	t.Log("mounted fixture: select the plan")
	if selected, err := dispatchClient.PutTaskPlan(t.Context(), r.key, workflow.PlanID(r.key, 1), dispatch.TaskPlanWrite{
		Generation: 1, Source: "default", Group: "owner", Tasks: tasks,
	}); err != nil || len(selected.Tasks) != len(tasks) {
		t.Fatalf("select the mounted review tasks: %v", err)
	}
	conflict.Head.SHA = second
	observePull("acme/renamed-widgets", conflict, "conflict", base, at)
	approveTypedPlan(r)
	t.Log("mounted fixture: boot the tmux daemon")
	r.boot()
	t.Log("mounted fixture: wait for first reads")
	seen := make(map[string]mountedReview, len(wants))
	firstReads := make(map[string]mountedReview, len(wants))
	var stopped mountedReview
	for len(seen) < len(wants) {
		got := testwait.Receive(t, "the installed reviewer to read and report", observations)
		want, ok := wants[got.Task]
		if !ok || seen[got.Task].PID != 0 {
			t.Fatalf("unexpected or repeated mounted review: %q", got.Task)
		}
		if got.Number != want.Number || got.Repository != liveRepo || got.Checkout != want.Checkout || got.Head != want.Head ||
			got.Base != want.Base || got.File != want.File || got.BaseFile != want.BaseFile {
			t.Fatalf("mounted review %s: pull #%d at %s, checkout %s, base %s; want pull #%d at %s, checkout %s, base %s, and the files at both tips",
				got.Task, got.Number, got.Head, got.Checkout, got.Base, want.Number, want.Head, want.Checkout, want.Base)
		}
		if got.Interrupted {
			stopped = got
			if _, err := dispatchClient.RetireReportLaunch(t.Context(), r.key, got.Identity.Run, got.Identity.Launch); err != nil {
				t.Fatalf("the issue daemon could not retire the interrupted launch: %v", err)
			}
			close(retire)
			continue
		}
		if got.First.ID == "" {
			if firstReads[got.Task].PID != 0 {
				t.Fatalf("mounted review %s read twice without an interrupted launch", got.Task)
			}
			firstReads[got.Task] = got
			continue
		}
		if first := firstReads[got.Task]; first.PID != got.PID || first.Identity.BindingID != got.Identity.BindingID {
			t.Fatalf("mounted review %s reported without its first read", got.Task)
		}
		if got.PID == 0 || !filepath.IsAbs(got.Directory) || got.First.ID == "" || got.First.Status != report.Accepted ||
			!got.First.ForLaunch(r.key, got.Identity.Run, got.Identity.Launch, got.Session) || got.First.Commit != want.Head ||
			got.Retry.ID != got.First.ID || !got.Retry.ForLaunch(r.key, got.Identity.Run, got.Identity.Launch, got.Session) {
			t.Fatalf("mounted review %s did not complete with its own exact, retryable report", got.Task)
		}
		if got.WrongHeadCode != "RUN_REPORT_INPUT" || got.WrongLaunchCode != "RUN_REPORT_NOT_FOUND" ||
			got.WrongRepositoryCode != "RUN_REPORT_INPUT" || got.UnprovedPullCode != "RUN_REPORT_INPUT" {
			t.Fatalf("mounted review %s gave unexpected head, absent-launch, repository or unproved-pull refusal codes: %q, %q, %q, %q",
				got.Task, got.WrongHeadCode, got.WrongLaunchCode, got.WrongRepositoryCode, got.UnprovedPullCode)
		}
		if got.Task == "reader" && (got.WrongPullCode != "RUN_REPORT_INPUT" || got.SwappedAssignmentCode != "RUN_REPORT_FORBIDDEN") {
			t.Fatalf("a reader must not use the other pull or its launch despite their shared head: pull %q; launch %q",
				got.WrongPullCode, got.SwappedAssignmentCode)
		}
		t.Logf("mounted review %s read pull #%d and replayed its own receipt", got.Task, got.Number)
		seen[got.Task] = got
	}
	replacement := seen["server"]
	if stopped.PID == 0 || stopped.PID == replacement.PID || stopped.Identity.BindingID == replacement.Identity.BindingID ||
		stopped.Identity.Run == replacement.Identity.Run && stopped.Identity.Launch >= replacement.Identity.Launch {
		t.Fatal("the interrupted reviewer did not get a successor process and a fresh report binding")
	}
	view := readTypedPlan(t, dispatchClient, r.key)
	retired := attestationAttempt(t, view, stopped.Identity.Run)
	var foundRetired bool
	for _, launch := range retired.Launches {
		if launch.Number == stopped.Identity.Launch && launch.Session == stopped.Session &&
			launch.BindingID == stopped.Identity.BindingID && launch.Retired {
			foundRetired = true
		}
	}
	if !foundRetired {
		t.Fatal("Dispatch did not retain and retire the interrupted worker's original launch")
	}
	late := report.Submission{Launch: stopped.Identity.Launch, BindingID: stopped.Identity.BindingID, Session: stopped.Session,
		Facts: report.Facts{Summary: "Late report from the interrupted reviewer.", Commit: stopped.Head, Verdict: "pass", Body: "{}"}}
	historical, err := dispatchClient.SubmitRunReport(t.Context(), r.key, stopped.Identity.Run, late)
	if err != nil || historical.Status != report.Historical || historical.ID == replacement.First.ID ||
		!historical.ForLaunch(r.key, stopped.Identity.Run, stopped.Identity.Launch, stopped.Session) {
		t.Fatalf("the recorded retired launch must retain a distinct historical report, not the nonexistent-launch refusal: %s, %v", historical.Status, err)
	}
	testwait.WithinPolling(t, 8*time.Second, testwait.Poll, "Dispatch to refuse the conflicting pull before spawn", func() bool {
		for line := range strings.Lines(r.logs.String()) {
			var denial struct{ Msg, Task, Code string }
			if json.Unmarshal([]byte(line), &denial) == nil && denial.Msg == "Dispatch refused a task launch" &&
				denial.Task == "default/conflict" && denial.Code == "RUN_REPORT_CONFLICT" {
				return true
			}
		}
		return false
	})
	view = readTypedPlan(t, dispatchClient, r.key)
	blocked := typedPlanSlot(t, view, "conflict")
	if blocked.Attempt == "" || len(attestationAttempt(t, view, blocked.Attempt).Launches) != 0 {
		t.Fatal("the conflicting provider observation bound a launch, or no attempt was exercised")
	}
	for id, got := range seen {
		attempt := attestationAttempt(t, view, got.Identity.Run)
		if attempt.Report == nil || attempt.Report.ID != got.First.ID {
			t.Errorf("Dispatch did not retain the mounted review's receipt for %s", id)
		}
		want := wants[id]
		var bound *report.Placement
		for _, launch := range attempt.Launches {
			if launch.Number == got.Identity.Launch && launch.Session == got.Session && launch.BindingID == got.Identity.BindingID {
				bound = launch.Placement
			}
		}
		if bound == nil || bound.Repository != liveRepo || bound.Revision != want.Head ||
			bound.PullRequest != want.Number || bound.RepositoryID != attestationRepositoryID || bound.PullID != want.PullID {
			t.Errorf("Dispatch did not retain the exact repository, pull and head for %s: %+v", id, bound)
		}
		for other, old := range seen {
			if other != id && (old.PID == got.PID || old.Directory == got.Directory || old.First.ID == got.First.ID) {
				t.Errorf("%s and %s did not get distinct processes, working copies and reports", id, other)
			}
		}
	}
}

func installMountedReviewRuntime(t *testing.T, r *tasksRig, legion, observer string) {
	t.Helper()
	dir := t.TempDir()
	home := filepath.Join(dir, "home")
	if err := os.Mkdir(home, 0700); err != nil {
		t.Fatal(err)
	}
	self, err := os.Executable()
	if err != nil || os.Getenv(mountedReviewerAgent) != "" {
		t.Fatal("the mounted launcher must start from the test driver")
	}
	worker := filepath.Join(dir, "standin-omp")
	if err := execfile.Write(worker, []byte("#!/bin/sh\nexec env "+mountedReviewerAgent+"=1 "+shellprefix.Literal(self)+" \"$@\"\n"), 0700); err != nil {
		t.Fatal(err)
	}
	tmuxPath, err := hosttool.Path("tmux")
	if err != nil {
		t.Fatal(err)
	}
	git := fixturegit.CompiledGit(t)
	base := filepath.Join(dir, "origin")
	remote := filepath.Join(base, liveRepo)
	if err := os.MkdirAll(filepath.Dir(remote), 0700); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(r.repo.Dir(), remote); err != nil {
		t.Fatal(err)
	}
	origin := httptest.NewTLSServer(&cgi.Handler{Path: git, Root: "/git", Args: []string{"http-backend"},
		Env: append(fixtureenv.Isolated(home), "GIT_PROJECT_ROOT="+base, "GIT_HTTP_EXPORT_ALL=1")})
	t.Cleanup(origin.Close)
	ca := filepath.Join(dir, "origin.pem")
	if err := os.WriteFile(ca, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: origin.Certificate().Raw}), 0600); err != nil {
		t.Fatal(err)
	}
	r.cfg.GitOrigin = workspace.GitOrigin{Base: origin.URL + "/git", CAFile: ca}
	r.cfg.Runtime = config.Runtime{Name: "tmux", Tmux: &config.Tmux{PaneEnv: map[string]string{
		"LEGION_TEST_MOUNTED_REVIEWER_OBSERVER": observer, "LEGION_TEST_MOUNTED_REVIEWER_BINARY": legion,
		"LEGION_TEST_MOUNTED_REVIEWER_PROJECT": r.cfg.Project, "LEGION_TEST_MOUNTED_REVIEWER_GIT": git,
	}}}
	socket := "legion-" + r.project
	sockets := testtmp.Dir(t, filepath.Join("tmux-"+strconv.Itoa(os.Getuid()), socket))
	env := sharedScratchBroker().withDaemonIdentity(tmuxBootEnviron(r.cfg.StateDir, "HOME="+home,
		"TMUX_TMPDIR="+sockets, "LEGION_TMUX_PATH="+tmuxPath, "LEGION_GIT_PATH="+git, "LEGION_OMP_PATH="+worker, "TERM=xterm-256color"))
	t.Cleanup(func() {
		kill := exec.Command(tmuxPath, "-L", socket, "kill-server")
		kill.Env = env
		_ = kill.Run()
	})
	var queue atomic.Pointer[taskIssueQueue]
	r.tune = func(o *overrides) {
		o.environ, o.getenv, o.paneLegion = env, environValueForMountedReview(env), legion
		o.taskQueue = func(q *taskIssueQueue) { queue.Store(q) }
		o.runtime = func(ctx context.Context, listener *stream.Listener, address string, _ appauth.Source, _ appauth.RoleApps,
			_ func(context.Context, string) (ghrepo.Repository, string, error), _ *store.Store,
			_ func() []ghrepo.Repository, _ func() bool) (runtime.Runtime, error) {
			opts := tmuxOptions(r.cfg, r.project, map[runtime.Backend]tmux.Launcher{runtime.BackendOmp: tmux.NewOmpLauncher(nil, worker)},
				"", "", tmuxReads{environ: env, tmuxPath: tmuxPath}, quietLogger(), legion)
			opts.StreamAddress, opts.Conns = address, listener
			opts.ProvisionTask = func(ctx context.Context, issue string, repository ghrepo.Repository, branch string, task runtime.TaskWorktree) (string, error) {
				selected := queue.Load()
				if selected == nil {
					return "", fmt.Errorf("the daemon did not start its task workflow")
				}
				return selected.work.provisionTask(ctx, issue, repository, branch, task)
			}
			rt, err := tmux.New(opts)
			if err != nil {
				return nil, err
			}
			_, err = rt.ScrubServerEnvironment(ctx)
			return rt, err
		}
	}
}

func environValueForMountedReview(env []string) func(string) string {
	lookup := environLookup(env)
	return func(name string) string {
		value, _ := lookup(name)
		return value
	}
}

type mountedPaneSubject string

func (s mountedPaneSubject) Token(context.Context) (string, string, error) {
	return string(s), scratchPaneSessionTokenType, nil
}

func (mountedPaneSubject) Describe() string { return "the installed pane's registered session" }

func runMountedReviewerAgent() error {
	var session string
	for i, arg := range os.Args[:len(os.Args)-1] {
		if arg == "--session-id" {
			session = os.Args[i+1]
		}
	}
	if session == "" {
		return fmt.Errorf("the installed launcher did not issue a pane identity")
	}
	boot, err := os.ReadFile(os.Getenv("LEGION_BOOT_TOKEN_FILE"))
	if err != nil {
		return fmt.Errorf("the worker has no boot token file")
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Minute)
	defer cancel()
	client := &http.Client{Timeout: 10 * time.Second}
	daemon := os.Getenv("LEGION_DAEMON_URL") + "/legion/v1/claims/"
	var registered claim.RegisterResponse
	if err := mountedReviewPost(ctx, client, daemon+"register", claim.RegisterRequest{
		BootToken: strings.TrimSpace(string(boot)), SessionID: session, AgentID: session, PluginContract: api.DaemonAPIVersion(),
		OmpSessionFile: filepath.Join(os.Getenv("HOME"), "mounted-"+session+".jsonl"),
	}, &registered); err != nil {
		return fmt.Errorf("register the worker: %w", err)
	}
	if err := mountedReviewPost(ctx, client, daemon+"ready", claim.ReadyRequest{
		ClaimToken: registered.ClaimToken, SessionID: session, Secret: registered.Secret, Generation: registered.Generation,
	}, nil); err != nil {
		return fmt.Errorf("ready the worker: %w", err)
	}
	reader, writer := shimwire.NewReader(os.Stdin), shimwire.NewWriter(os.Stdout)
	for {
		line, err := reader.ReadLine()
		if err == io.EOF {
			return nil
		}
		if err != nil {
			return err
		}
		frame, err := shimwire.Decode(line)
		if err != nil {
			return err
		}
		switch f := frame.(type) {
		case shimwire.NegotiateProtocol:
			err = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeNegotiateProtocol, Success: true})
		case shimwire.GetState:
			err = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypeGetState, Success: true, Data: json.RawMessage(`{"isStreaming":false}`)})
		case shimwire.Prompt:
			if err = writer.WriteFrame(shimwire.Response{ID: f.ID, Command: shimwire.TypePrompt, Success: true}); err != nil {
				return err
			}
			if err = writer.WriteFrame(shimwire.AgentStart{}); err != nil {
				return err
			}
			if f.TaskLaunch != nil && registered.Role == claim.RoleReviewer {
				if err := mountedReviewFirstRead(ctx, client, session, f.TaskLaunch.Issue, f.Message); err != nil {
					return err
				}
			}
			err = writer.WriteFrame(shimwire.AgentEnd{})
		}
		if err != nil {
			return err
		}
	}
}

func mountedReviewFirstRead(ctx context.Context, observer *http.Client, session, issue, message string) error {
	seen := mountedReview{PID: os.Getpid(), Session: session}
	work, ok := strings.CutPrefix(message, "Work on task ")
	if !ok {
		return fmt.Errorf("the reviewer received no task brief")
	}
	seen.Task, _, _ = strings.Cut(work, " of ")
	seen.Task = strings.TrimPrefix(seen.Task, "default/")
	_, target, ok := strings.Cut(message, "\n\nAssigned pull request: ")
	if !ok {
		return fmt.Errorf("the review brief has no assigned pull number")
	}
	target, _, _ = strings.Cut(target, ".\n")
	var number string
	seen.Repository, number, _ = strings.Cut(target, "#")
	var err error
	if seen.Number, err = strconv.Atoi(number); err != nil {
		return fmt.Errorf("the review brief has an invalid pull number")
	}
	_, identity, ok := strings.Cut(message, "\n\nTask report identity: ")
	identity, _, _ = strings.Cut(identity, "\n")
	if !ok || json.Unmarshal([]byte(identity), &seen.Identity) != nil {
		return fmt.Errorf("the reviewer received no report identity")
	}
	if seen.Directory, err = os.Getwd(); err != nil {
		return err
	}
	git, legion := os.Getenv("LEGION_TEST_MOUNTED_REVIEWER_GIT"), os.Getenv("LEGION_TEST_MOUNTED_REVIEWER_BINARY")
	read := func(exe string, args ...string) (string, error) {
		command := exec.CommandContext(ctx, exe, args...)
		command.Dir = seen.Directory
		body, err := command.Output()
		return string(body), err
	}
	if seen.Checkout, err = read(git, "rev-parse", "HEAD"); err != nil {
		return fmt.Errorf("read the installed checkout: %w", err)
	}
	seen.Checkout = strings.TrimSpace(seen.Checkout)
	seen.Head, seen.Base = os.Getenv(workspace.ReviewHeadEnv), os.Getenv(workspace.ReviewBaseEnv)
	if seen.File, err = read(legion, "review-read", "file", mountedReviewFile); err != nil {
		return fmt.Errorf("read the assigned review head: %w", err)
	}
	if seen.BaseFile, err = read(legion, "review-read", "file", "--base", mountedReviewFile); err != nil {
		return fmt.Errorf("read the assigned review base: %w", err)
	}
	url := os.Getenv("LEGION_TEST_MOUNTED_REVIEWER_OBSERVER")
	var directive mountedReviewDirective
	if err := mountedReviewPost(ctx, observer, url, seen, &directive); err != nil {
		return fmt.Errorf("the reviewer stopped at its first read: %w", err)
	}
	key, err := cipherclient.MachineKey(os.Getenv)
	if err != nil {
		return fmt.Errorf("read the pane's proof key: %w", err)
	}
	project := os.Getenv("LEGION_TEST_MOUNTED_REVIEWER_PROJECT")
	credentials, err := cipherclient.New(cipherclient.Config{BrokerURL: cipheraddr.New(os.Getenv(cipherclient.BrokerURLVar)),
		Key: key, Subject: mountedPaneSubject(os.Getenv("AGENT_SECRETS_PANE_REGISTRAR")), Session: session, Projects: []string{project}, HTTP: observer})
	if err != nil {
		return fmt.Errorf("prepare the pane's report proof: %w", err)
	}
	client := daemonDispatchClient(config.Config{DispatchURL: os.Getenv("DISPATCH_URL")}, cipherclient.NewTokenTransport(credentials, http.DefaultTransport), "")
	submission := report.Submission{Launch: seen.Identity.Launch, BindingID: seen.Identity.BindingID,
		Facts: report.Facts{Summary: "Read the installed review range.", Commit: seen.Head, Verdict: "pass", Body: "{}"}}
	refusal := func(run string, input report.Submission) (string, error) {
		body, err := json.Marshal(input)
		if err != nil {
			return "", err
		}
		key, err := dispatch.ForwardReportKey(issue, run, input)
		if err != nil {
			return "", err
		}
		answer, err := client.SubmitRunReportBody(ctx, issue, run, key, body)
		if err != nil || answer.Status < 400 || answer.Status >= 500 {
			return "", fmt.Errorf("unexpected refusal status HTTP %d", answer.Status)
		}
		var problem struct {
			Code string `json:"code"`
		}
		if json.Unmarshal(answer.Body, &problem) != nil || problem.Code == "" {
			return "", fmt.Errorf("the refusal did not name its cause")
		}
		return problem.Code, nil
	}
	wrong := submission
	wrong.Facts.Commit = seen.Base
	if seen.WrongHeadCode, err = refusal(seen.Identity.Run, wrong); err != nil {
		return fmt.Errorf("the wrong-head report was not refused: %w", err)
	}
	wrong = submission
	wrong.Launch += 100
	if seen.WrongLaunchCode, err = refusal(seen.Identity.Run, wrong); err != nil {
		return fmt.Errorf("the nonexistent launch identity was not refused: %w", err)
	}
	wrong = submission
	wrong.Facts.PullRequest = &report.ResultPullRequest{Repository: "other/widgets", Number: seen.Number}
	if seen.WrongRepositoryCode, err = refusal(seen.Identity.Run, wrong); err != nil {
		return fmt.Errorf("the wrong-repository report was not refused: %w", err)
	}
	wrong = submission
	wrong.Facts.PullRequest = &report.ResultPullRequest{Repository: seen.Repository, Number: seen.Number, RepositoryID: attestationRepositoryID}
	if seen.UnprovedPullCode, err = refusal(seen.Identity.Run, wrong); err != nil {
		return fmt.Errorf("the report with only half of the pull identity was not refused: %w", err)
	}
	if directive.OtherPull != nil {
		wrong = submission
		wrong.Facts.PullRequest = directive.OtherPull
		if seen.WrongPullCode, err = refusal(seen.Identity.Run, wrong); err != nil {
			return fmt.Errorf("the same-head report for a different pull was not refused: %w", err)
		}
	}
	if other := directive.OtherAssignment; other != nil {
		wrong = submission
		wrong.BindingID, wrong.Launch = other.BindingID, other.Launch
		if seen.SwappedAssignmentCode, err = refusal(other.Run, wrong); err != nil {
			return fmt.Errorf("the other reviewer's launch did not refuse the reader: %w", err)
		}
	}
	if seen.First, err = client.SubmitRunReport(ctx, issue, seen.Identity.Run, submission); err != nil {
		return fmt.Errorf("the mounted report was refused")
	}
	if seen.Retry, err = client.SubmitRunReport(ctx, issue, seen.Identity.Run, submission); err != nil {
		return fmt.Errorf("the mounted report retry was refused")
	}
	return mountedReviewPost(ctx, observer, url, seen, nil)
}

func mountedReviewPost(ctx context.Context, client *http.Client, url string, value, result any) error {
	body, err := json.Marshal(value)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("HTTP %d", resp.StatusCode)
	}
	if result != nil {
		return json.NewDecoder(resp.Body).Decode(result)
	}
	return nil
}
