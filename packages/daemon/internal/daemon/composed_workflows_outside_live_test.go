//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/cipherclient"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/commitid"

	"github.com/sjawhar/legion/daemon/internal/appauth"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/stream"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

//nolint:paralleltest // The composed driver owns the NATS server and evidence directory.
func TestComposedWorkflowsOutsideRed(t *testing.T) {
	if os.Getenv(liveNATSURLEnv) == "" {
		t.Skip("the composed driver supplies the real services")
	}
	t.Run("child-wait-defaults", func(t *testing.T) {
		f := newComposedOutside(t, "child-wait-defaults")
		parent := f.issue(f.home, "Parent with an explicit child input", "backlog", "")
		child := f.issue(f.home, "Existing delegated child", "backlog", parent.Key)
		f.selectPlan("default-with-child", parent.Key, uuid.NewString(), map[string]any{
			"source": "default", "generation": 1, "tasks": []map[string]any{
				composedOutsideTask("preceding"),
				{"id": "delegated", "role": "implementer", "child_issue": child.Key, "merges": false},
				composedOutsideTask("waiting", "delegated"),
			},
		})
		view := f.workflow("open-child", parent.Key)
		if view.Plan == nil || !slices.ContainsFunc(view.Plan.Tasks, func(task composedOutsideDefinition) bool {
			return task.ID == "delegated" && task.ChildIssue == child.Key
		}) {
			t.Fatalf("selected plan lost original child binding %s", child.Key)
		}
		if !view.slot(t, "preceding").Ready || view.slot(t, "delegated").Ready || view.slot(t, "waiting").Ready {
			t.Fatalf("the open child withheld unrelated work or released its consumer: %+v", view.Tasks)
		}
	})
	t.Run("needs", func(t *testing.T) {
		f := newComposedOutside(t, "needs")
		parent := f.issue(f.home, "Parent with independent work", "backlog", "")
		child := f.issue(f.home, "Existing child with independent work", "backlog", parent.Key)
		f.ownerPlan("parent-v1", parent.Key, f.document(parent.Key, "a", "c", "d", "same"), 1,
			composedOutsideTask("a"), composedOutsideTask("c"), composedOutsideTask("d"), composedOutsideTask("same"))
		f.ownerPlan("child-v1", child.Key, f.document(child.Key, "b", "e", "same"), 1,
			composedOutsideTask("b", composedOutsideRef(parent.Key, "a")), composedOutsideTask("e"), composedOutsideTask("same"))
		view := f.workflow("child-wait", child.Key)
		if view.slot(t, "b").Ready || !view.slot(t, "e").Ready {
			t.Fatalf("qualified need failed to hold only the child consumer: %+v", view.Tasks)
		}
	})
	t.Run("unplanned-takeover", func(t *testing.T) {
		f := newComposedOutside(t, "unplanned-takeover")
		source := f.issue(f.home, "Original unplanned backlog issue", "backlog", "")
		if view := f.workflow("unplanned", source.Key); view.Plan != nil || len(view.Tasks) != 0 || view.PlanTask == nil ||
			view.PlanTask.ID != "@plan" || !view.PlanTask.Ready || view.PlanTask.Attempt != "" {
			t.Fatalf("unplanned issue did not expose its sole open plan task: %+v", view)
		}
	})
	t.Run("handover", func(t *testing.T) {
		f := newComposedOutside(t, "handover")
		source := f.issue(f.home, "Previously planned original issue", "backlog", "")
		plan := f.ownerPlan("before", source.Key, f.document(source.Key, "retained", "unheld"), 1,
			composedOutsideTask("retained"), composedOutsideTask("unheld"))
		view := f.workflow("management", source.Key)
		if view.Plan == nil || view.Plan.ID != plan || len(view.Tasks) != 2 || view.PlanTask == nil || view.PlanTask.ID != "@plan" {
			t.Fatalf("planned issue lacks its two original tasks and the separate current plan task: %+v", view)
		}
	})
	t.Run("subset", func(t *testing.T) {
		f := newComposedOutside(t, "subset")
		source := f.issue(f.home, "Original source with pending approval", "in_progress", "")
		f.holdSpec(source)
		f.selectPlan("source-plan", source.Key, uuid.NewString(), map[string]any{
			"source": "default", "generation": 1, "tasks": []map[string]any{
				composedOutsideTask("contribution"), composedOutsideTask("untaken"),
			},
		})
		view := f.workflow("approval-pending", source.Key)
		f.take("without-source-approval", source.Key, "contribution", map[string]any{
			"team_run": uuid.NewString(), "request_id": uuid.NewString(),
			"readiness_revision": view.slot(t, "contribution").ReadinessRevision,
		}, http.StatusConflict)
		after := f.workflow("approval-refused", source.Key)
		if len(after.Attempts) != 0 || f.home.issue(source.Key).Status != "in_progress" {
			t.Fatalf("the approval refusal changed source custody or status: %+v", after)
		}
	})
}

type composedOutside struct {
	t                *testing.T
	name             string
	board            *scratchDispatch
	proxy            *recordingProxy
	home             *personHandoverRig
	other            *personHandoverRig
	gitHome          *githubtest.GitRepo
	gitOther         *githubtest.GitRepo
	clients          map[*personHandoverRig]*http.Client
	architectClients map[string]*http.Client
	streams          map[*personHandoverRig]*built
	workerRuntimes   map[*personHandoverRig]*composedWorkerRuntime
	broker           *ciphertest.Rig
	sourceAccess     *composedSourceApp
	pullObservations *sync.Map
	launchFailure    *composedLaunchFailure
	origin           string
}

type composedAppRepository struct {
	ID       int64  `json:"id"`
	FullName string `json:"full_name"`
}

func writeComposedInstallationToken(t *testing.T, w http.ResponseWriter, req *http.Request, granted map[string]string, repositories []composedAppRepository) {
	t.Helper()
	var asked struct {
		Permissions   map[string]string `json:"permissions"`
		RepositoryIDs []int64           `json:"repository_ids"`
		Repositories  []string          `json:"repositories"`
	}
	if err := json.NewDecoder(req.Body).Decode(&asked); err != nil && err != io.EOF {
		t.Errorf("decode the composed GitHub App's requested token scope: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	if len(asked.RepositoryIDs)+len(asked.Repositories) == 0 {
		w.WriteHeader(http.StatusCreated)
		mintedToken(w, "composed-workflow-app-token", granted)
		return
	}
	var selected []composedAppRepository
	for _, repository := range repositories {
		name := strings.TrimPrefix(repository.FullName, "example-org/")
		if slices.Contains(asked.RepositoryIDs, repository.ID) || slices.Contains(asked.Repositories, name) {
			selected = append(selected, repository)
		}
	}
	if len(selected) != 1 || len(asked.Permissions) == 0 {
		t.Errorf("the composed GitHub App request did not identify one repository and its permissions: %+v", asked)
		w.WriteHeader(http.StatusUnprocessableEntity)
		return
	}
	for permission, access := range asked.Permissions {
		if granted[permission] != access {
			t.Errorf("the composed GitHub App did not grant %s:%s", permission, access)
			w.WriteHeader(http.StatusUnprocessableEntity)
			return
		}
	}
	w.WriteHeader(http.StatusCreated)
	_ = json.NewEncoder(w).Encode(map[string]any{
		"token": "composed-workflow-repository-" + uuid.NewString(), "expires_at": time.Now().Add(time.Hour).UTC(),
		"permissions": asked.Permissions, "repository_selection": "selected", "repositories": selected,
	})
}

func newComposedOutside(t *testing.T, name string) *composedOutside {
	t.Helper()
	return newComposedOutsideWithGitHub(t, name, nil)
}

func newComposedOutsideWithGitHub(t *testing.T, name string, handle func(http.ResponseWriter, *http.Request) bool) *composedOutside {
	t.Helper()
	return newComposedOutsideOn(t, name, handle, true)
}

func newComposedOutsideOn(t *testing.T, name string, handle func(http.ResponseWriter, *http.Request) bool, activate bool) *composedOutside {
	t.Helper()
	if os.Getenv("BROKER_TEST_DATABASE_URL") == "" {
		dsn := os.Getenv("LEGION_TEST_PG_DSN")
		if dsn == "" {
			t.Fatal("the composed proof requires an isolated PostgreSQL service for its broker")
		}
		t.Setenv("BROKER_TEST_DATABASE_URL", dsn)
	}
	root := liveCLICheckout(t)
	_, nats := testnats.StartInProcess(t)
	broker := ciphertest.NewRig(t, ciphertest.WithDelegationAccounts())
	brokerRig := &dispatchBrokerRig{t: t, broker: broker, dir: t.TempDir()}
	homeGit := githubtest.GitRepository(t, "example-org", "source", "main")
	otherGit := githubtest.GitRepository(t, "example-org", "contributor", "main")
	repositories := []composedAppRepository{{81, composedSourceRepo}, {82, "example-org/contributor"}}
	homeGit.Identify(repositories[0].ID)
	otherGit.Identify(repositories[1].ID)
	sourceAccess := &composedSourceApp{}
	pullObservations := &sync.Map{}
	readPermissions := map[string]string{"contents": "read", "metadata": "read", "pull_requests": "read"}
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, req *http.Request) {
		if handle != nil && handle(w, req) {
			return
		}
		if status := int(sourceAccess.repositoryStatus.Load()); status != 0 && req.Method == http.MethodGet && req.URL.Path == "/repos/"+composedSourceRepo {
			token := req.Header.Get("Authorization")
			if token == "Bearer "+composedImplementToken || token == "Bearer "+composedImplementToken+"-read" {
				sourceAccess.refusals.Add(1)
				w.WriteHeader(status)
				_, _ = io.WriteString(w, `{"message":"Repository is unavailable to this installation"}`)
				return
			}
		}
		if req.Method == http.MethodGet {
			if object, ok := pullObservations.Load(req.URL.Path); ok {
				if err := json.NewEncoder(w).Encode(object); err != nil {
					t.Error(err)
				}
				return
			}
		}
		if homeGit.Handler(w, req) || otherGit.Handler(w, req) {
			return
		}
		switch {
		case req.Method == http.MethodGet && strings.HasPrefix(name, "native-joined-") &&
			strings.HasPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/git/commits/"):
			sha := strings.TrimPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/git/commits/")
			if !commitid.Valid(sha) {
				http.NotFound(w, req)
				return
			}
			reply, err := exec.CommandContext(req.Context(), "git", "-C", homeGit.Dir(),
				"show", "--no-patch", "--format=%H%n%T%n%P", "--end-of-options", sha).Output()
			if err != nil {
				http.NotFound(w, req)
				return
			}
			fields := strings.Split(strings.TrimSuffix(string(reply), "\n"), "\n")
			if len(fields) != 3 || fields[0] != sha || !commitid.Valid(fields[1]) {
				t.Errorf("read the exact Git commit and its root tree for %s: %q", sha, reply)
				http.Error(w, "invalid Git commit and root tree", http.StatusInternalServerError)
				return
			}
			parents := []map[string]string{}
			for _, parent := range strings.Fields(fields[2]) {
				parents = append(parents, map[string]string{"sha": parent})
			}
			_ = json.NewEncoder(w).Encode(map[string]any{
				"sha": sha, "tree": map[string]string{"sha": fields[1]}, "parents": parents,
			})
		case req.Method == http.MethodGet && req.URL.Path == "/repos/"+composedSourceRepo+"/branches/main":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"name": "main", "commit": map[string]string{"sha": homeGit.Head(t, "main")},
			})
		case req.Method == http.MethodGet && (strings.HasPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/commits/") ||
			strings.HasPrefix(req.URL.Path, "/repos/"+composedSourceRepo+"/git/commits/")):
			head := homeGit.Head(t, "main")
			if !strings.HasSuffix(req.URL.Path, "/"+head) {
				rigGitHub(w, req)
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]string{"sha": head})
		case req.Method == http.MethodGet && req.URL.Path == "/app":
			_, _ = io.WriteString(w, `{"id":1,"slug":"composed-workflow-app"}`)
		case req.Method == http.MethodGet && req.URL.Path == "/app/hook/deliveries":
			_, _ = io.WriteString(w, `[]`)
		case req.Method == http.MethodGet && req.URL.Path == "/app/installations":
			_, _ = io.WriteString(w, `[{"id":1,"account":{"login":"example-org"}}]`)
		case req.Method == http.MethodGet && (req.URL.Path == "/app/installations/1" || strings.HasSuffix(req.URL.Path, "/installation")):
			_ = json.NewEncoder(w).Encode(map[string]any{
				"id": 1, "account": map[string]string{"login": "example-org"}, "permissions": readPermissions,
			})
		case req.Method == http.MethodPost && req.URL.Path == "/app/installations/1/access_tokens":
			writeComposedInstallationToken(t, w, req, readPermissions, repositories)
		case req.Method == http.MethodGet && req.URL.Path == "/installation/repositories":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": len(repositories), "repositories": repositories})
		case req.Method == http.MethodGet && (req.URL.Path == "/repos/"+composedSourceRepo+"/actions/workflows" ||
			req.URL.Path == "/repos/example-org/contributor/actions/workflows"):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"total_count":0,"workflows":[]}`)
		case req.Method == http.MethodGet && slices.Contains([]string{
			"/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results.yaml",
			"/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results-push.yaml",
			"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results.yaml",
			"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results-push.yaml",
		}, req.URL.Path):
			w.WriteHeader(http.StatusNotFound)
			_, _ = io.WriteString(w, `{"message":"Not Found"}`)
		case req.Method == http.MethodGet && slices.Contains([]string{
			"/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results.yaml/runs",
			"/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results-push.yaml/runs",
			"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results.yaml/runs",
			"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results-push.yaml/runs",
		}, req.URL.Path):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"total_count":0,"workflow_runs":[]}`)
		case req.Method == http.MethodGet && slices.Contains([]string{
			"/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results.yaml",
			"/repos/" + composedSourceRepo + "/actions/workflows/.github/workflows/ci-results-push.yaml",
			"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results.yaml",
			"/repos/example-org/contributor/actions/workflows/.github/workflows/ci-results-push.yaml",
		}, req.URL.Path):
			w.Header().Set("Content-Type", "application/json")
			_, _ = io.WriteString(w, `{"state":"active"}`)
		case req.Method == http.MethodGet && (strings.Contains(req.URL.Path, "/contents/.legion/roles") || strings.HasSuffix(req.URL.Path, "/protection/required_status_checks")):
			rigGitHub(w, req)
		case req.Method == http.MethodPost && req.URL.Path == "/graphql":
			_, _ = io.WriteString(w, `{"data":{"repository":{"pullRequest":null}}}`)
		default:
			githubtest.Unexpected(t, w, req)
		}
	}})
	listener := httptest.NewServer(newNoticeListener())
	t.Cleanup(listener.Close)
	proxy := newRecordingProxy()
	front := httptest.NewServer(proxy.at("composed"))
	t.Cleanup(front.Close)
	board := startScratchDispatchOn(t, scratchDispatchOptions{
		root: root, natsURL: nats, github: github,
		log: evidenceFile(t, filepath.Join(composedEvidence(t), name+"-dispatch.log")),
		env: []string{
			"DISPATCH_AGENT_SECRETS_URL=" + broker.URL,
			"DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE=" + brokerRig.file("dispatch-token", broker.UIToken),
			"DISPATCH_PROOF_ORIGINS=" + front.URL,
			"DISPATCH_TEST_HOOKS=1",
			"DISPATCH_TEST_CREATE_STAGED=1",
			"ENVOY_URL=" + listener.URL,
		},
	})
	if activate {
		activateFreshComposedDispatch(t, board)
	}
	proxy.forward(board.base)
	home := newProjectRigOn(t, board, nats, ciphertest.DelegationProject, "example-org/source", 8)
	other := newProjectRigOn(t, board, nats, ciphertest.OtherProject, "example-org/contributor", 8)
	if status, body := dispatchAnswerWith(t, board.base, http.MethodGet, "/api/v1/whoami", nil, func(req *http.Request) {
		req.Header.Set("X-Dispatch-User", ciphertest.DelegationDaemonPerson)
	}); status != http.StatusOK {
		t.Fatalf("sign in the broker fixture's operator: HTTP %d %s", status, body)
	}
	for _, project := range []string{home.cfg.Project, other.cfg.Project} {
		dispatchCallAs(t, board.base, http.MethodPut, "/api/v2/projects/"+project+"/access/persons/"+
			url.PathEscape(ciphertest.DelegationDaemonPerson), nil, nil, asPerson)
	}
	f := &composedOutside{
		t: t, name: name, board: board, proxy: proxy, home: home, other: other, gitHome: homeGit, gitOther: otherGit,
		clients: map[*personHandoverRig]*http.Client{}, streams: map[*personHandoverRig]*built{}, broker: broker, origin: front.URL,
		sourceAccess:     sourceAccess,
		workerRuntimes:   map[*personHandoverRig]*composedWorkerRuntime{},
		pullObservations: pullObservations, architectClients: map[string]*http.Client{},
	}
	for r, account := range map[*personHandoverRig]string{
		home:  ciphertest.DelegationDaemonAccount,
		other: ciphertest.DelegationOtherDaemonAccount,
	} {
		subject := brokerRig.file(r.cfg.Project+"-daemon-subject", broker.MintSubjectToken(t, account, uuid.NewString()))
		brokerEnv := map[string]string{
			cipherclient.BrokerURLVar: broker.URL, cipherclient.IdentityVar: cipherclient.IdentityKubernetes,
			cipherclient.MachineTokenFileVar: subject,
		}
		getenv := getenvOf(brokerEnv)
		r.cfg.DispatchURL, r.cfg.DispatchTokenBroker = front.URL, true
		transport, err := settledDispatch(t.Context(), r.cfg, getenv, quietLogger())
		if err != nil {
			t.Fatalf("exchange the %s daemon credential: %v", r.cfg.Project, err)
		}
		f.clients[r] = &http.Client{Transport: transport, Timeout: 30 * time.Second}
		f.streams[r] = &built{}
		r.bootRuntime = fake.NewRuntime()
		workers := newComposedWorkerRuntime(r.bootRuntime)
		f.workerRuntimes[r] = workers
		r.tune = func(o *overrides) {
			o.runtime = func(ctx context.Context, listener *stream.Listener, address string, apps appauth.Source, roles appauth.RoleApps,
				repository func(context.Context, string) (ghrepo.Repository, string, error), st *store.Store,
				cached func() []ghrepo.Repository, proactive func() bool) (runtime.Runtime, error) {
				rt, err := fakeRuntime(workers, f.streams[r]).runtime(ctx, listener, address, apps, roles, repository, st, cached, proactive)
				if err == nil && r == home && f.launchFailure != nil {
					return composedFailureRuntime{composedWorkerRuntime: workers, failure: f.launchFailure}, nil
				}
				return rt, err
			}
			o.getenv = getenv
			o.environ = tmuxCheckEnviron(r.cfg.StateDir, brokerEnv)
		}
		r.github = github
		r.cfg.EnvoyURL = listener.URL
		r.daemonLog = evidenceFile(t, filepath.Join(composedEvidence(t), name+"-daemon-"+r.cfg.Project+".log"))
	}
	executable, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	composedCapture(t, name+"-executables.json", map[string]any{
		"dispatch": composedExecutableDigest(t, board.binary), "daemon_and_worker": composedExecutableDigest(t, executable),
		"projects": []string{home.cfg.Project, other.cfg.Project},
	})
	return f
}

func activateFreshComposedDispatch(t *testing.T, d *scratchDispatch) {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatalf("connect the launcher to its isolated Dispatch database: %v", err)
	}
	defer conn.Close(t.Context())
	var known []string
	token := uuid.NewString()
	if err := conn.QueryRow(t.Context(), `select public.begin_qualified_need_activation($1)::text[]`, token).Scan(&known); err != nil {
		t.Fatalf("fence the isolated Dispatch database: %v", err)
	}
	if known == nil || len(known) != 0 {
		t.Fatalf("the launcher started one compatible Dispatch in a fresh database, but its fence returned %v", known)
	}
	var activated bool
	if err := conn.QueryRow(t.Context(), `select public.finish_qualified_need_activation($1, array[]::uuid[])`, token).Scan(&activated); err != nil || !activated {
		t.Fatalf("activate the isolated database with its one compatible serving process: %t, %v", activated, err)
	}
}

func composedExecutableDigest(t *testing.T, executable string) string {
	t.Helper()
	file, err := os.Open(executable)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	digest := sha256.New()
	if _, err := io.Copy(digest, file); err != nil {
		t.Fatal(err)
	}
	return hex.EncodeToString(digest.Sum(nil))
}

func (f *composedOutside) issue(r *personHandoverRig, title, status, parent string) scratchIssue {
	f.t.Helper()
	fields := map[string]any{"force": true}
	if parent != "" {
		fields["parent"] = parent
	}
	issue := r.create(asPerson, title, fields)
	if issue.Status != status {
		issue = r.setStatus(issue.Key, status)
	}
	if issue.Status != status || (issue.Parent == nil && parent != "") || (issue.Parent != nil && *issue.Parent != parent) {
		f.t.Fatalf("original issue setup returned %+v, want status %s and parent %q", issue, status, parent)
	}
	return issue
}

func (f *composedOutside) holdSpec(source scratchIssue) {
	f.holdSpecIn(f.home, source)
}

func (f *composedOutside) holdSpecIn(rig *personHandoverRig, source scratchIssue) {
	f.t.Helper()
	dispatchCallAs(f.t, f.board.base, http.MethodPut, "/api/v1/projects/"+rig.cfg.Project+"/gated-steps",
		map[string]any{"steps": []string{"spec"}}, nil, asSession)
	dispatchCallAs(f.t, f.board.base, http.MethodPatch, "/api/v2/issues/"+source.Key, map[string]any{
		"design_gates": []map[string]any{{"step": "spec", "artifact_id": source.PrimaryArtifactID, "holds": true}},
	}, nil, asPerson)
}

func (f *composedOutside) document(issue string, tasks ...string) string {
	f.t.Helper()
	var text strings.Builder
	text.WriteString("## Prose\n\nThis paragraph does not name an executable task.\n\n")
	for _, task := range tasks {
		text.WriteString(":::plan_task{#" + task + "}\nPerform " + task + ".\n:::\n\n")
	}
	return f.home.uploadDocument(issue, "plan.md", text.String())
}

func composedOutsideTask(id string, needs ...string) map[string]any {
	return map[string]any{"id": id, "role": "implementer", "merges": false, "needs": append([]string{}, needs...)}
}

func composedOutsideRef(issue, id string) string {
	return dispatch.DocumentRef(issue, false, "plan-md") + "#b-" + id
}

func (f *composedOutside) ownerPlan(label, issue, artifact string, version int, tasks ...map[string]any) string {
	f.t.Helper()
	id := uuid.NewString()
	f.selectPlan(label, issue, id, map[string]any{"source": "owner", "generation": 1, "tasks": tasks, "artifact_id": artifact, "version": version})
	return id
}

func (f *composedOutside) selectPlan(label, issue, plan string, body map[string]any) {
	f.t.Helper()
	body["actor"] = map[string]string{"kind": "session", "id": dispatch.DaemonSession(f.home.cfg.Project)}
	f.call(label, http.MethodPut, "/api/v2/issues/"+issue+"/plans/"+plan, body, http.StatusOK)
}

func (f *composedOutside) take(label, issue, task string, body map[string]any, want int) []byte {
	f.t.Helper()
	return f.call(label, http.MethodPost, "/api/v2/issues/"+issue+"/tasks/"+url.PathEscape(task)+"/take", body, want)
}

func (f *composedOutside) call(label, method, path string, input any, want int) []byte {
	f.t.Helper()
	return f.callWith(f.clients[f.home], label, method, path, input, want)
}

func (f *composedOutside) callWith(client *http.Client, label, method, path string, input any, want ...int) []byte {
	f.t.Helper()
	return f.callKeyedWith(client, label, method, path, "", input, want...)
}

func (f *composedOutside) callKeyedWith(client *http.Client, label, method, path, key string, input any, want ...int) []byte {
	f.t.Helper()
	var body io.Reader
	if input != nil {
		encoded, err := json.Marshal(input)
		if err != nil {
			f.t.Fatal(err)
		}
		body = bytes.NewReader(encoded)
	}
	request, err := http.NewRequestWithContext(f.t.Context(), method, f.origin+path, body)
	if err != nil {
		f.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	if key != "" {
		request.Header.Set("Idempotency-Key", key)
	}
	response, err := client.Do(request)
	if err != nil {
		f.t.Fatalf("%s %s: %v", method, path, err)
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		f.t.Fatal(err)
	}
	evidence := map[string]any{"method": method, "path": path, "status": response.StatusCode, "body": string(answer)}
	if json.Valid(answer) {
		evidence["body"] = json.RawMessage(answer)
	}
	composedCapture(f.t, f.name+"-"+label+".json", evidence, f.origin, "http://dispatch.example", f.board.base, "http://dispatch.example")
	if !slices.Contains(want, response.StatusCode) {
		f.t.Fatalf("%s %s %s: HTTP %d %s, want one of %v", label, method, path, response.StatusCode, answer, want)
	}
	return answer
}

type composedOutsideDefinition struct {
	ID         string `json:"id"`
	ChildIssue string `json:"child_issue"`
}

type composedOutsideSlot struct {
	ID                string `json:"id"`
	TeamRun           string `json:"team_run"`
	Key               string `json:"key"`
	ReadinessRevision int64  `json:"readiness_revision"`
	Attempt           string `json:"attempt"`
	Ready             bool   `json:"ready"`
}

type composedOutsidePull struct {
	Repository string `json:"repository"`
	Number     int    `json:"number"`
	Head       string `json:"head"`
}

type composedOutsideWorkflow struct {
	Issue    string                 `json:"issue"`
	PlanTask *composedOutsideSlot   `json:"plan_task"`
	Asks     []dispatch.WorkflowAsk `json:"asks"`
	Plan     *struct {
		ID      string                      `json:"id"`
		Version int                         `json:"version"`
		Tasks   []composedOutsideDefinition `json:"tasks"`
	} `json:"plan"`
	Tasks        []composedOutsideSlot `json:"tasks"`
	Attempts     []json.RawMessage     `json:"attempts"`
	PullRequests []composedOutsidePull `json:"pull_requests"`
}

func (w composedOutsideWorkflow) slot(t *testing.T, id string) composedOutsideSlot {
	t.Helper()
	for _, task := range w.Tasks {
		if task.ID == id && task.Key != "" && task.ReadinessRevision > 0 {
			return task
		}
	}
	t.Fatalf("UNKNOWN: workflow %s has no observed slot and readiness revision for %s", w.Issue, id)
	return composedOutsideSlot{}
}

func (f *composedOutside) workflow(label, issue string) composedOutsideWorkflow {
	f.t.Helper()
	var result composedOutsideWorkflow
	answer := f.call(label, http.MethodGet, "/api/v2/issues/"+issue+"/workflow", nil, http.StatusOK)
	if err := json.Unmarshal(answer, &result); err != nil || result.Issue != issue || result.Tasks == nil || result.Attempts == nil {
		f.t.Fatalf("UNKNOWN: Dispatch did not enumerate %s's observed task and attempt populations: %s (%v)", issue, answer, err)
	}
	return result
}
