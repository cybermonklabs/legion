package daemon

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const dependencyWait = 20 * time.Second

// TestAnIssueWithOnlyUnchangedWorkMeetsItsWaiterOnVerifiedClose runs real Dispatch and the daemon under
// the controlled runtime on a root issue whose task needs a whole child issue, and the child holds only
// unchanged work and the merge task that names it. The unchanged passes open no pull request and do not
// start the waiter. Once the child's agreed check passes, the daemon closes the child as verified and the
// waiter starts.
func TestAnIssueWithOnlyUnchangedWorkMeetsItsWaiterOnVerifiedClose(t *testing.T) {
	t.Parallel()
	s := newDependencyStory(t)
	root := s.key
	only := s.issue("Hold only unchanged work", root)
	s.verification(only, `:::check{#agreed when="default_branch" surface="cli" run="read the trunk" negative_control="Break the trunk and require a failure."}
The trunk still builds.
:::
`)
	s.plan(only, `:::plan_task{#same role="planner" workspace="worktree"}
Confirm nothing needs a change.
:::

:::plan_task{#deliver role="merger" merge_of="same" workspace="worktree"}
Deliver the confirmed work if it changed.
:::
`)
	s.plan(root, fmt.Sprintf(`:::plan_task{#only role="implementer" needs=%q}
Use the child.
:::
`, "dispatch://"+only))
	s.unchanged(only, "same", claim.RolePlanner)
	s.unchanged(only, "deliver", claim.RoleMerger)
	s.holds("only unchanged work passed and the child is open", root, "only")
	s.unchangedLeftNoTrace(only, 0)
	if state := s.closeState(only); state.State == "closed" {
		t.Fatalf("the child %s closed while its agreed check was pending: %+v", only, state)
	}
	s.result(only, "agreed", s.repo.Head(t, "main"))
	s.closedAs(only, "verified")
	s.starts(root, "only")
}

type dependencyStory struct {
	*tasksRig
	client   *dispatch.HTTPClient
	listener *idleRigListener
	db       *pgx.Conn
}

func newDependencyStory(t *testing.T) *dependencyStory {
	t.Helper()
	nats := workflowNATS(t)
	began := time.Now()
	r, client, listener := dependencyRigOn(t, nats)
	ready := time.Now()
	s := &dependencyStory{tasksRig: r, client: client, listener: listener, db: attestationProvider(r)}
	t.Cleanup(func() {
		if t.Failed() {
			s.explain()
		}
		t.Logf("%s: the rig was ready %s after its NATS server, and the story took %s more", t.Name(),
			ready.Sub(began).Round(time.Millisecond), time.Since(ready).Round(time.Millisecond))
	})
	s.exec("turn on the planned blocker delivery rule", `create or replace function issue_planned_blocker_delivery_enabled() returns boolean
		language sql immutable parallel safe as $$ select true $$`)
	fence := uuid.NewString()
	var known []string
	if err := s.db.QueryRow(t.Context(), `select public.begin_qualified_need_activation($1::uuid)::text[]`, fence).Scan(&known); err != nil || known == nil || len(known) != 0 {
		t.Fatalf("fence the scratch Dispatch for qualified needs: %v (%v)", known, err)
	}
	var activated bool
	if err := s.db.QueryRow(t.Context(), `select public.finish_qualified_need_activation($1::uuid, array[]::uuid[])`, fence).Scan(&activated); err != nil || !activated {
		t.Fatalf("activate qualified needs in the scratch Dispatch: %t (%v)", activated, err)
	}
	named := uuid.NewString()
	if err := s.db.QueryRow(t.Context(), `select public.begin_named_merge_activation($1::uuid)::text[]`, named).Scan(&known); err != nil || known == nil || len(known) != 0 {
		t.Fatalf("fence the scratch Dispatch for named merge tasks: %v (%v)", known, err)
	}
	if err := s.db.QueryRow(t.Context(), `select public.finish_named_merge_activation($1::uuid, array[]::uuid[])`, named).Scan(&activated); err != nil || !activated {
		t.Fatalf("activate named merge tasks in the scratch Dispatch: %t (%v)", activated, err)
	}
	s.exec("record main as the default branch", `insert into merge_window_repositories (repo, default_branch, base_sha, required_checks, read_at)
		values ($1, 'main', $2, '{}', now())`, liveRepo, r.repo.Head(t, "main"))
	return s
}

func dependencyRigOn(t *testing.T, nats string) (*tasksRig, *dispatch.HTTPClient, *idleRigListener) {
	t.Helper()
	proof := newLiveProofWith(t, nats, false, true)
	r := newTasksPodRig(t, &proof, false)
	r.repo.Identify(attestationRepositoryID)
	repository := "/repos/" + liveRepo
	app := newRigGitHubCore(t, r.repo.Head(t, "main"))
	routes := http.NewServeMux()
	app.registerRoutes(routes, repository)
	roleContents := repository + "/contents/" + repositoryRolesDir
	routes.HandleFunc("GET "+roleContents, func(w http.ResponseWriter, req *http.Request) {
		out, err := r.git.Try(r.repo.Dir(), "git", "ls-tree", "--name-only", req.URL.Query().Get("ref")+":"+repositoryRolesDir)
		if err != nil {
			app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		var entries []map[string]string
		for name := range strings.Lines(out) {
			entries = append(entries, map[string]string{"name": strings.TrimSpace(name), "type": "file"})
		}
		app.write(w, http.StatusOK, entries)
	})
	routes.HandleFunc("GET "+roleContents+"/{name}", func(w http.ResponseWriter, req *http.Request) {
		out, err := r.git.Try(r.repo.Dir(), "git", "show", "--no-ext-diff", req.URL.Query().Get("ref")+":"+repositoryRolesDir+"/"+req.PathValue("name"))
		if err != nil {
			app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
			return
		}
		_, _ = fmt.Fprint(w, out)
	})
	r.githubURL = githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodGet {
			if suffix, found := strings.CutPrefix(req.URL.Path, repository+"/pulls/"); found && !strings.Contains(suffix, "/") {
				r.pullAnswers(w, req)
				return
			}
			if suffix, found := strings.CutPrefix(req.URL.Path, repository+"/pulls/"); found && strings.HasSuffix(suffix, "/commits") {
				dependencyPullCommits(r, app, w, req, repository+"/pulls/"+strings.TrimSuffix(suffix, "/commits"))
				return
			}
		}
		if r.repo.Handler(w, req) {
			return
		}
		if ref, commit := strings.CutPrefix(req.URL.Path, repository+"/commits/"); req.Method == http.MethodGet && commit {
			out, err := r.git.Try(r.repo.Dir(), "git", "rev-parse", "--verify", "--quiet", "--end-of-options", ref+"^{commit}")
			if err != nil {
				http.NotFound(w, req)
				return
			}
			sha := strings.TrimSpace(out)
			if strings.Contains(req.Header.Get("Accept"), "vnd.github.sha") {
				_, _ = fmt.Fprint(w, sha)
				return
			}
			app.write(w, http.StatusOK, map[string]string{"sha": sha})
			return
		}
		routes.ServeHTTP(w, req)
	}})
	board := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: nats, github: r.githubURL, env: slices.Clone(createsStaged)})
	r.ownerStepsRig = seededOwnerStepsRig(t, proof, board, 1, config.Project{}, nil)
	r.cfg.DispatchTokenBroker = true
	r.cfg.DispatchTokenFile = ""
	listener := startIdleRigListener(t, r.cfg.NatsURLs[0], "dependency-"+strings.ToLower(randomSuffix(t)[:6]), "ENVOY_WEBHOOKS=github",
		"ENVOY_GITHUB_WEBHOOK_SECRET="+findingWebhookSecret, "ENVOY_REVIEWER_APP_ID=1")
	r.cfg.EnvoyURL = listener.url
	client := typedPlanDispatchClient(t, r.cfg)
	r.boot()
	r.registerArchitects()
	return r, client, listener
}

func dependencyPullCommits(r *tasksRig, app *rigGitHubCore, w http.ResponseWriter, req *http.Request, path string) {
	read := req.Clone(req.Context())
	read.URL.Path, read.URL.RawQuery = path, ""
	recorded := httptest.NewRecorder()
	if !r.repo.Handler(recorded, read) || recorded.Code != http.StatusOK {
		app.write(w, http.StatusNotFound, map[string]string{"message": "Not Found"})
		return
	}
	var pull struct {
		Base struct {
			SHA string `json:"sha"`
		} `json:"base"`
		Head struct {
			SHA string `json:"sha"`
		} `json:"head"`
	}
	if err := json.Unmarshal(recorded.Body.Bytes(), &pull); err != nil {
		app.write(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
		return
	}
	commits, err := r.repo.PullCommits(pull.Base.SHA, pull.Head.SHA)
	if err != nil {
		app.write(w, http.StatusInternalServerError, map[string]string{"message": err.Error()})
		return
	}
	if req.URL.Query().Get("page") != "" && req.URL.Query().Get("page") != "1" {
		commits = []map[string]any{}
	}
	app.write(w, http.StatusOK, commits)
}

func (s *dependencyStory) explain() {
	t := s.t
	for _, issue := range s.issues {
		view, err := s.client.WorkflowSnapshot(testwait.Context(t), issue.key)
		if err != nil {
			t.Logf("explain: read %s: %v", issue.key, err)
			continue
		}
		t.Logf("explain %s: status %s open %t admission %+v", issue.key, view.Status, view.Open, view.Admission)
		for _, slot := range view.Tasks {
			t.Logf("explain %s slot %s role %s ready %t launch_ready %t attempt %q cancelled %t delivery_ready %v inputs %+v",
				issue.key, slot.ID, slot.Role, slot.Ready, slot.LaunchReady, slot.Attempt, slot.Cancelled, slot.DeliveryReady, slot.DependencyInputs)
		}
		for _, attempt := range view.Attempts {
			t.Logf("explain %s attempt %s of %s role %s current %t decision %q pass %t delivered %t report %v",
				issue.key, attempt.ID, attempt.Definition.ID, attempt.Definition.Role, attempt.Current, attempt.Decision, attempt.PassStands, attempt.Delivered, attempt.Report != nil)
		}
		for _, pull := range view.PullRequests {
			t.Logf("explain %s pull %+v", issue.key, pull)
		}
		for _, set := range view.Checks {
			t.Logf("explain %s checks %+v", issue.key, set)
		}
		var results struct {
			Checks []dependencyCheckRead `json:"checks"`
		}
		if status, answer := s.dispatchRequest(http.MethodGet, "/api/v1/issues/"+issue.key+"/results", nil, "X-Dispatch-User", "step-records"); status != http.StatusOK || json.Unmarshal(answer, &results) != nil {
			t.Logf("explain: read the results of %s = %d %s", issue.key, status, answer)
		}
		for _, check := range results.Checks {
			t.Logf("explain %s check %s: %d results, pass_stands %+v", issue.key, check.BlockID, len(check.Results), check.PassStands)
		}
		state, err := s.client.ReadCloseState(testwait.Context(t), issue.key)
		t.Logf("explain %s close: %+v (%v)", issue.key, state, err)
	}
	rows, err := s.db.Query(testwait.Context(t), `select format('%s#%s %s state %s base %s merge %s attributed %s', repo, number, coalesce(issue_key, ''), state, base_ref,
		coalesce(merge_commit_sha, ''), attribution_complete) from pull_request_heads order by number`)
	if err != nil {
		t.Logf("explain: read the pull requests: %v", err)
		return
	}
	heads, err := pgx.CollectRows(rows, pgx.RowTo[string])
	t.Logf("explain pull_request_heads: %q (%v)", heads, err)
}

func (s *dependencyStory) exec(what, query string, args ...any) {
	s.t.Helper()
	if _, err := s.db.Exec(s.t.Context(), query, args...); err != nil {
		s.t.Fatalf("%s: %v", what, err)
	}
}

func (s *dependencyStory) issue(title, parent string, blockedBy ...string) string {
	s.t.Helper()
	body := map[string]any{"project": s.cfg.Project, "title": title, "spec": title + ".\n"}
	if parent != "" {
		body["parent"] = parent
	}
	if len(blockedBy) != 0 {
		body["blocked_by"] = blockedBy
	}
	var created struct {
		createdIssue
		PrimaryArtifactID string `json:"primary_artifact_id"`
	}
	s.person(http.MethodPost, "/api/v1/issues", body, http.StatusCreated, &created)
	s.specs[created.Key] = created.PrimaryArtifactID
	s.issues = append(s.issues, walkIssue{key: created.Key, title: title})
	s.person(http.MethodPatch, "/api/v1/issues/"+created.Key, map[string]any{"status": "todo", "labels": []string{"legion"}}, http.StatusOK, nil)
	return created.Key
}

func (s *dependencyStory) plan(issue, markdown string) {
	s.t.Helper()
	s.on(issue)
	artifact := s.document("plan.md", markdown)
	if status, body := s.registerPlan(artifact, 1); status != http.StatusOK {
		s.t.Fatalf("register the plan of %s = %d %s", issue, status, body)
	}
	approveTypedPlan(s.tasksRig)
}

func (s *dependencyStory) verification(issue, markdown string) {
	s.t.Helper()
	s.on(issue)
	id := s.document("verification.md", markdown)
	s.person(http.MethodPost, "/api/v1/artifacts/"+id+"/reviews", map[string]string{"state": "approved"}, http.StatusCreated, nil)
}

func (s *dependencyStory) take(issue, id string, role claim.Role, head string, pulls ...int) attestationTask {
	s.t.Helper()
	s.on(issue)
	if len(pulls) == 0 {
		pulls = []int{0}
	}
	return takeAttestationTask(s.tasksRig, s.client, id, role, head, pulls...)
}

func (s *dependencyStory) starts(issue, id string) attestationTask {
	t := s.t
	t.Helper()
	var slot dispatch.WorkflowTaskSlot
	if !testwait.Holds(dependencyWait, testwait.Poll, func() bool {
		slot = typedPlanSlot(t, readTypedPlan(t, s.client, issue), id)
		return slot.Ready || slot.LaunchReady || slot.Attempt != ""
	}) {
		t.Fatalf("%s of %s did not start within %s: %+v", id, issue, dependencyWait, slot)
	}
	return s.take(issue, id, claim.RoleImplementer, "")
}

func (s *dependencyStory) unchanged(issue, id string, role claim.Role) {
	s.t.Helper()
	task := s.take(issue, id, role, "")
	task.submit(s.t, s.client, report.Facts{Summary: "The work needed no change.", Body: "{}"})
	task.worker.endTurn()
}

type dependencyFinalization struct {
	Number    int    `json:"number"`
	Head      string `json:"head"`
	Merge     string `json:"merge"`
	Base      string `json:"base"`
	State     string `json:"state"`
	Protected bool   `json:"protected"`
}

func (s *dependencyStory) holds(stage, issue string, ids ...string) {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, issue)
	for _, id := range ids {
		slot := typedPlanSlot(t, view, id)
		if slot.Ready || slot.LaunchReady || slot.Attempt != "" || len(taskAttempts(view, id)) != 0 {
			t.Fatalf("%s: %s of %s started: %+v", stage, id, issue, slot)
		}
	}
}

func (s *dependencyStory) closeState(issue string) dispatch.CloseState {
	s.t.Helper()
	state, err := s.client.ReadCloseState(s.t.Context(), issue)
	if err != nil {
		s.t.Fatalf("read the close of %s: %v", issue, err)
	}
	return state
}

func (s *dependencyStory) closedAs(issue, disposition string) {
	t := s.t
	t.Helper()
	var state dispatch.CloseState
	if !testwait.Holds(dependencyWait, testwait.Poll, func() bool {
		state = s.closeState(issue)
		return state.State == "closed"
	}) {
		t.Fatalf("%s did not close within %s: %+v", issue, dependencyWait, state)
	}
	if state.Disposition != disposition {
		t.Fatalf("%s closed %s, want %s: %+v", issue, state.Disposition, disposition, state)
	}
}

func (s *dependencyStory) result(issue, check, commit string) {
	s.t.Helper()
	s.person(http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]string{
		"check": check, "verdict": "pass", "commit": commit, "surface": "cli", "run": "check " + check,
		"observed": "The check passed at " + commit + ".", "negative_control": "Break " + check + " and require a failure.",
	}, http.StatusCreated, nil)
}

type dependencyCheckRead struct {
	BlockID    string            `json:"block_id"`
	Results    []json.RawMessage `json:"results"`
	PassStands struct {
		Answer string `json:"answer"`
		Reason string `json:"reason"`
		Commit string `json:"commit"`
	} `json:"pass_stands"`
}

func (s *dependencyStory) unchangedLeftNoTrace(issue string, changed int) {
	t := s.t
	t.Helper()
	view := readTypedPlan(t, s.client, issue)
	if slices.ContainsFunc(view.PullRequests, func(pull dispatch.WorkflowPull) bool { return pull.Number != changed }) {
		t.Fatalf("the unchanged task of %s opened a pull request: %+v", issue, view.PullRequests)
	}
	for _, event := range scratchEventsOf(t, s.dispatch.base, issue) {
		var final dependencyFinalization
		if event.Type == "pull_request.finalized" && json.Unmarshal(event.Payload, &final) == nil && final.Number != changed {
			t.Fatalf("Dispatch finalized a merge for the unchanged task of %s: %s", issue, event.Payload)
		}
	}
}
