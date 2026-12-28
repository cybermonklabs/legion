package api

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/capabilities"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghconfig"
	"github.com/sjawhar/legion/daemon/internal/pause"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/plan"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
)

var updateGolden = flag.Bool("update", false, "rewrite the golden fixtures this package pins")

const settingsFixtureFile = `project: LEGION
port: 13370
bind: 0.0.0.0
advertise_host: legion-daemon.internal.example
postgres_dsn: postgres://legion:fixture-dsn-password@postgres.internal.example:5432/legion
state_dir: /var/lib/legion
admission_cap: 7
admission_p0_bound: 4
daemon_url: http://legion-daemon.internal.example:13370
worker_stream_port: 13371
provider_keys: {ANTHROPIC_API_KEY: ANTHROPIC_API_KEY_FIXTURE, GEMINI_API_KEY: GEMINI_API_KEY_FIXTURE}
instructions: /etc/legion/deployment-instructions.md
plan_guidance: /etc/legion/plan-guidance.md
private_name_rules_file: /etc/legion/private-names.toml
worker_boot_timeout_seconds: 180
worker_boot_registration_deadline_intervals: 2
worker_rpc_timeout_seconds: 8
worker_stop_timeout_seconds: 30
tree_stop_timeout_seconds: 90
slow_command_timeout_seconds: 600
probe_interval_seconds: 20
controller_wake_interval_seconds: 1800
launch_failure_limit: 4
prompt_failure_limit: 5
prompt_retire_limit: 3
worker_wakes_per_minute: 12
worker_wake_burst: 2
operator_token_file: /var/run/legion/OPERATOR_TOKEN
envoy_url: http://legion:fixture-envoy-password@envoy-listener.internal.example:9020
nats_urls: ["nats://fixture-nats-user@nats.internal.example:4222", nats://nats-2.internal.example:4222]
envoy_token_file: /var/run/legion/ENVOY_TOKEN
nats_nkey_seed_file: /var/run/legion/NATS_NKEY_SEED
nats_daemon_nkey_seed_file: /var/run/legion/NATS_DAEMON_NKEY_SEED
dispatch_url: https://dispatch.internal.example
dispatch_token_file: /var/run/legion/DISPATCH_TOKEN
projects:
  LEGION:
    deploys:
      - {repo: sjawhar/legion, workflow: .github/workflows/release.yaml, step: Apply}
  WIDGETS:
    production_check: off
    default_steps: [implementer, reviewer]
gates:
  design: root-issues
github_apps:
  implement:
    app_id: "1001"
    private_key: |
      -----BEGIN PRIVATE KEY-----
      fixture
      -----END PRIVATE KEY-----
    installations: {sjawhar: "2001", acme: "2002"}
  review:
    app_id: "1002"
    private_key: |
      -----BEGIN PRIVATE KEY-----
      fixture
      -----END PRIVATE KEY-----
    installations: {sjawhar: "2003"}
linger_hours: 1.5
production_check_hours: 240
worker_silence_minutes: 45
worker_background_hours: 6
pod_update_max_open_rounds: 6
pod_update_rounds_per_minute: 2
controller: daemon
consumer_names: fresh
worker_backends: {tester: omp}
repository_renames:
  - {from: acme/widgets-legacy, to: acme/widgets}
  - {from: sjawhar/legion, to: cybermonklabs/legion}
capabilities:
  decided:
    pool-capacity: "the pool is sized by hand for the admission cap"
hooks:
  - name: back-to-implementing
    on: work_back
    moves: [reviewing-implementing, testing-implementing]
    every: 2
    roles: [implementer]
    prompt_file: /etc/legion/hooks/back-to-implementing.md
runtime:
  kubernetes:
    namespace: legion
    image: ghcr.io/cybermonklabs/legion-worker@sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef
    storage_class: gp3
    issue_volume: 30Gi
    kubeconfig: /etc/legion/kubeconfig
    context: legion-daemon@fixture-cluster
    session_store: postgres
    session_dsn_secret: SESSION_DSN_FIXTURE
    capture_session_evidence: true
    scheduling:
      node_selector: {node.kubernetes.io/instance-type: m7i.xlarge}
      tolerations:
        - {key: dedicated, operator: Equal, value: legion, effect: NoSchedule}
        - {key: spot, operator: Exists, effect: NoExecute}
      priority_class: legion-workers
    resources:
      issue: {cpu: 4, memory: 24Gi}
      controller: {cpu: 2, cpu_request: 1, memory: 6Gi, memory_request: 4Gi}
    pod:
      env: {PI_CONFIG_FILES: /etc/legion-operator/overlay.yml, OPERATOR_FIXTURE_FLAG: operator-fixture-value}
      service_account: fixture-operator-account
      volumes:
        - name: operator-creds
          secret: {name: fixture-operator-creds}
      volume_mounts:
        - {volume: operator-creds, mount_path: /etc/legion-operator/creds}
    agent_secrets:
      url: https://agent-secrets.internal.example
      token_file: /var/run/secrets/agent-secrets/token
      audience: fixture-broker-audience
      token_expiry_seconds: 1800
      exchange_audience: fixture-exchange-audience
    plugins:
      pi_legion: 10.4.0
      pi_envoy: https://legion:fixture-plugin-password@plugins.internal.example/pi-envoy-10.4.0.tgz?token=fixture-plugin-token
    setup: [/bin/sh, -c, 'echo fixture-setup']
    test_postgres: true
    test_postgres_disk: 8Gi
    repository_cache:
      volume: 40Gi
      refresh_minutes: 15
      retain_hours: 48
      resources: {cpu: 500m, memory: 1Gi}
    memory_guard:
      issue_pods:
        enabled: true
        act_percent: 80
        floor_percent: 15
        wait_seconds: 8
        interval_milliseconds: 250
    volume_trim:
      enabled: true
      high_percent: 90
      low_percent: 60
      min_age_minutes: 120
      interval_seconds: 30
`

const minimalSettingsFile = `project: LEGION
postgres_dsn: postgres://legion:fixture-dsn-password@127.0.0.1:5432/legion
state_dir: /var/lib/legion
`

func settingsFixtureConfig(t *testing.T) config.Config {
	t.Helper()
	return apifixture.LoadSettings(t, settingsFixtureFile)
}

func minimalSettingsConfig(t *testing.T) config.Config {
	t.Helper()
	return apifixture.LoadSettings(t, minimalSettingsFile)
}

func populatedState(t *testing.T) State {
	t.Helper()
	return composedFixture(t, apifixture.Path("state.json"))
}

func pausedState(t *testing.T) State {
	t.Helper()
	return composedFixture(t, apifixture.Path("state-paused.json"))
}

func operatorClaimState(t *testing.T) State {
	t.Helper()
	return composedFixture(t, apifixture.Path("state-operator-claim.json"))
}

func composedFixture(t *testing.T, path string) State {
	t.Helper()
	written, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read %s (run %s): %v", path, apifixture.StateFixturesRewrite, err)
	}
	var state State
	if err := json.Unmarshal(written, &state); err != nil {
		t.Fatalf("decode %s (run %s): %v", path, apifixture.StateFixturesRewrite, err)
	}
	keepNullPriorities(t, path, written, state)
	if again := testgolden.Encode(t, path, state); !bytes.Equal(again, written) {
		line, held, read := testgolden.FirstDifference(written, again)
		t.Fatalf("%s does not read back as it was written (run %s): line %d holds %q, and the state read from it writes %q",
			path, apifixture.StateFixturesRewrite, line, held, read)
	}
	withPullRequestFactsOf(t, path, state)
	for key, issue := range state.Issues {
		if line := issue.WaitingLine; line != nil && line.RootKey == key {
			line.LegacyRootRank = line.OwnRank
		}
	}
	withFixtureStoredStates(t, path, state)
	return state
}

func withPullRequestFactsOf(t *testing.T, path string, state State) {
	t.Helper()
	sidecar := strings.TrimSuffix(path, ".json") + "-pull-request-facts.json"
	written, err := os.ReadFile(sidecar)
	if err != nil {
		t.Fatalf("read %s, the pull-request facts of %s (run %s): %v", sidecar, path, apifixture.StateFixturesRewrite, err)
	}
	var facts map[string]struct {
		Generation   uint64               `json:"generation"`
		PullRequest  *PullRequestView     `json:"pullRequest"`
		PullRequests []SetPullRequestView `json:"pullRequests"`
		Tasks        []struct {
			ID          string           `json:"id"`
			PullRequest *PullRequestView `json:"pullRequest"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(written, &facts); err != nil {
		t.Fatalf("decode %s: %v", sidecar, err)
	}
	for key, fact := range facts {
		issue, held := state.Issues[key]
		if !held {
			t.Fatalf("%s names %s, which %s holds no issue of (run %s)", sidecar, key, path, apifixture.StateFixturesRewrite)
		}
		issue.Generation, issue.PullRequest, issue.PullRequests = fact.Generation, fact.PullRequest, fact.PullRequests
		for _, task := range fact.Tasks {
			at := slices.IndexFunc(issue.Tasks, func(view TaskView) bool { return view.ID == task.ID })
			if at < 0 {
				t.Fatalf("%s names task %s of %s, which %s holds no task of", sidecar, task.ID, key, path)
			}
			issue.Tasks[at].PullRequest = task.PullRequest
		}
		state.Issues[key] = issue
	}
}

var fixtureStoredStates = map[string]supervise.ClaimState{
	"LEGION-207 implementer":   supervise.StateWorking,
	"LEGION-208 architect":     supervise.StateReady,
	"LEGION-208 implementer":   supervise.StateWorking,
	"LEGION-208 planner":       supervise.StateQueued,
	"LEGION-210 implementer":   supervise.StateFailed,
	"LEGION-211 implementer":   supervise.StateQueued,
	"LEGION-212 tester":        supervise.StateQueued,
	"LEGION-218 architect":     supervise.StateQueued,
	"LEGION-218 implementer":   supervise.StateIdle,
	"LEGION-218 reviewer":      supervise.StateIdle,
	"LEGION-219 architect":     supervise.StateQueued,
	"LEGION-219 implementer":   supervise.StateRegistered,
	"LEGION-219 reviewer":      supervise.StateIdle,
	"LEGION-220 architect":     supervise.StateFailed,
	"LEGION-220 implementer":   supervise.StateWorking,
	"LEGION-241 checker":       supervise.StateFailed,
	"AC91849371-900 architect": supervise.StateIdle,
}

func withFixtureStoredStates(t *testing.T, path string, state State) {
	t.Helper()
	stored := func(at string, view ClaimView) ClaimView {
		t.Helper()
		held, named := fixtureStoredStates[at]
		switch {
		case !named:
			t.Fatalf("%s carries the claim view of %s, and fixtureStoredStates names no state it is stored in", path, at)
		case view.State != string(ClaimWordOf(held)) && view.State != string(held),
			view.InTurn != nil && *view.InTurn != InTurn(held):
			t.Fatalf("%s serves %s as %q, inTurn %v, which a claim fixtureStoredStates says is stored %s is not", path, at, view.State, view.InTurn, held)
		}
		view.stored = held
		return view
	}
	for key, issue := range state.Issues {
		if issue.Architect != nil {
			issue.Architect = new(stored(key+" architect", *issue.Architect))
		}
		for role, worker := range issue.Workers {
			worker.Claim = stored(key+" "+string(role), worker.Claim)
			issue.Workers[role] = worker
		}
		for token, entry := range issue.Claims {
			entry.Claim = stored(key+" "+string(entry.Role), entry.Claim)
			issue.Claims[token] = entry
		}
		state.Issues[key] = issue
	}
}

func keepNullPriorities(t *testing.T, path string, written []byte, state State) {
	t.Helper()
	var held struct {
		Issues map[string]struct {
			Priority         json.RawMessage `json:"priority"`
			ResolvedPriority json.RawMessage `json:"resolvedPriority"`
			WaitingLine      *struct {
				Priority json.RawMessage `json:"priority"`
			} `json:"waitingLine"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(written, &held); err != nil {
		t.Fatalf("decode the priorities of %s: %v", path, err)
	}
	null := []byte("null")
	for key, keys := range held.Issues {
		issue := state.Issues[key]
		if bytes.Equal(keys.Priority, null) {
			issue.Priority = new(PriorityView(record.NoPriority))
		}
		if bytes.Equal(keys.ResolvedPriority, null) {
			issue.ResolvedPriority = new(PriorityView(record.NoPriority))
		}
		if keys.WaitingLine != nil && issue.WaitingLine != nil && bytes.Equal(keys.WaitingLine.Priority, null) {
			issue.WaitingLine.Priority = new(PriorityView(record.NoPriority))
		}
		state.Issues[key] = issue
	}
}

func TestStateNarrowedRepositoriesGolden(t *testing.T) {
	t.Parallel()
	server := stateServer(t, populatedState(t), podClaims(repositoriesLiveContract-1))
	body, taken := apifixture.WithoutContractMarks(t, stateStating(t, server, statePodAddr+":41000", repositoriesLiveContract-1), "daemon")
	if want := map[string]int{"daemon": DaemonAPIVersion()}; !maps.Equal(taken, want) {
		t.Errorf("the state served below repositoriesLiveContract has the daemon mark %v, want %v, this daemon's own contract", taken, want)
	}
	stateGolden(t, "state-narrowed-repositories.json", body)
}

func TestIssueRecordGolden(t *testing.T) {
	t.Parallel()
	stateGolden(t, "issue-record.json", populatedState(t).Issues[recordGoldenIssue])
}

func TestObservedStateGolden(t *testing.T) {
	t.Parallel()
	stateGolden(t, "observed-state.json", observedOf(populatedState(t)))
}

func TestHealthGolden(t *testing.T) {
	t.Parallel()
	golden(t, "health.json", Health{Status: "ok", Project: "legion"})
}

type stubPauses struct {
	pause, resumed      store.Pause
	pauseErr, resumeErr error
	released            int
	open, last          store.Pause
	openFound           bool
	lastFound           bool
	paused              int64
}

func (s stubPauses) Pause(context.Context, store.PauseActor, string) (store.Pause, error) {
	return s.pause, s.pauseErr
}

func (s stubPauses) Resume(context.Context, store.PauseActor) (store.Pause, []record.PauseHeldRow, error) {
	return s.resumed, make([]record.PauseHeldRow, s.released), s.resumeErr
}

func (s stubPauses) OpenPause(context.Context) (store.Pause, bool, error) {
	return s.open, s.openFound, nil
}

func (s stubPauses) LastEndedPause(context.Context) (store.Pause, bool, error) {
	return s.last, s.lastFound, nil
}

func (s stubPauses) Paused() (int64, bool) { return s.paused, s.paused != 0 }

func operatorRouteAnswer(t *testing.T, opts Options, target string, body any, want int, into any) {
	t.Helper()
	quiet := slog.New(slog.NewTextHandler(io.Discard, nil))
	opts.Project, opts.OperatorToken, opts.Log = testProject, testOperatorToken, quiet
	opts.Record = record.NewStore()
	handler := NewServer("127.0.0.1", 8437, opts).Handler
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		reader = bytes.NewReader(encoded)
	}
	req := httptest.NewRequest(http.MethodPost, target, reader)
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	recorder := httptest.NewRecorder()
	handler.ServeHTTP(recorder, req)
	if recorder.Code != want {
		t.Fatalf("POST %s = %d, want %d; body %s", target, recorder.Code, want, recorder.Body)
	}
	decodeInto(t, recorder, into)
}

func TestPauseRouteGoldens(t *testing.T) {
	t.Parallel()
	const pauseRoute, resumeRoute = "/legion/v1/operator/project/pause", "/legion/v1/operator/project/resume"
	reason := OperatorPauseRequest{Reason: apifixture.Pause(false).Reason}

	var paused ProjectPauseResponse
	operatorRouteAnswer(t, Options{Pause: stubPauses{pause: apifixture.Pause(false)}}, pauseRoute, reason, http.StatusOK, &paused)
	golden(t, "project-pause.json", paused)

	var resumed ProjectResumeResponse
	operatorRouteAnswer(t, Options{Pause: stubPauses{resumed: apifixture.Pause(true), released: 3}}, resumeRoute, nil, http.StatusOK, &resumed)
	golden(t, "project-resume.json", resumed)

	var blank Failure
	operatorRouteAnswer(t, Options{Pause: stubPauses{pauseErr: pause.ErrReasonRequired}}, pauseRoute, OperatorPauseRequest{}, http.StatusBadRequest, &blank)
	golden(t, "project-pause-reason-required.json", blank)

	since := apifixture.Pause(false).Since
	running := store.ProjectRelease{ID: 3, Project: "legion", StartedAt: since.Add(-10 * time.Minute),
		BoundAt: since.Add(20 * time.Minute)}
	refusing := &store.ProjectPausedError{Project: "legion", Pause: apifixture.Pause(false)}
	for name, tc := range map[string]struct {
		opts   Options
		target string
		body   any
	}{
		"project-pause-no-workflow.json": {target: pauseRoute, body: reason},
		"project-pause-refused.json": {opts: Options{Pause: stubPauses{pauseErr: fmt.Errorf("pause LEGION: %w",
			&store.AlreadyPausedError{Standing: apifixture.Pause(false)})}}, target: pauseRoute, body: reason},
		"project-resume-refused.json": {opts: Options{Pause: stubPauses{resumeErr: &store.NotPausedError{Project: "LEGION"},
			last: apifixture.Pause(true), lastFound: true}}, target: resumeRoute},
		"project-paused.json": {opts: Options{Pause: stubPauses{paused: 7, open: apifixture.Pause(false), openFound: true},
			Pool: testStore(t).Pool()}, target: "/legion/v1/operator/claims",
			body: SpawnRequest{Tree: "LEGION-208", Issue: "LEGION-209", Role: claim.RoleImplementer}},
		"project-pause-releasing.json": {opts: Options{Pause: stubPauses{pauseErr: fmt.Errorf("pause LEGION: %w",
			&store.ProjectReleasingError{Release: running})}}, target: pauseRoute, body: reason},
		"project-release-paused.json": {opts: Options{ProjectRelease: &fakeProjectRelease{paused: fmt.Errorf("start the project release of legion: %w", refusing)}},
			target: ProjectReleaseRoute, body: ProjectReleaseRequest{}},
	} {
		var refused PauseFailure
		operatorRouteAnswer(t, tc.opts, tc.target, tc.body, http.StatusConflict, &refused)
		golden(t, name, refused)
	}
}

func golden(t *testing.T, name string, value any) {
	t.Helper()
	testgolden.Check(t, apifixture.Path(name), value, *updateGolden, "go test ./internal/api/ -run Golden -update")
}

func stateGolden(t *testing.T, name string, value any) {
	t.Helper()
	testgolden.Check(t, apifixture.Path(name), value, *updateGolden, apifixture.StateFixturesRewrite)
}

func TestRegisterResponseGolden(t *testing.T) {
	t.Parallel()
	golden(t, "register.json", claim.RegisterResponse{
		ClaimToken:   "legion-legion-legion-208-architect",
		Tree:         "LEGION-208",
		Issue:        "LEGION-208",
		Role:         claim.RoleArchitect,
		Generation:   3,
		Secret:       "U3VwZXJ2aXNlZEJ5TGVnaW9u",
		PromptAgents: []string{"deep-worker", "oracle", "plan-gap-analyst", "plan-reviewer", "thermonuclear-code-quality", "thermonuclear-deep-review"},
	})
}

func TestReadyRequestGolden(t *testing.T) {
	t.Parallel()
	golden(t, "ready.json", claim.ReadyRequest{
		ClaimToken: "legion-legion-legion-208-implementer",
		SessionID:  "ses_implementer_208",
		Secret:     "U3VwZXJ2aXNlZEJ5TGVnaW9u",
		Generation: 5,
		Capabilities: &claim.CapabilityReport{
			MeasuredAt: time.Date(2026, 10, 10, 2, 18, 59, 0, time.UTC),
			ElapsedMs:  1200,
			Rows: []claim.CapabilityRow{
				{Name: "subagents", OK: true, Detail: "6 task agents discovered: deep-worker, oracle, plan-gap-analyst, plan-reviewer, thermonuclear-code-quality, thermonuclear-deep-review"},
				{Name: "dispatch-envoy-tools", OK: true, Detail: "dispatch read LEGION-208 answered; envoy_whoami is active"},
				{Name: "github", OK: false, Detail: "gh api user: HTTP 401: Bad credentials"},
			},
		},
	})
}

func TestReadyForUpdateRequestGolden(t *testing.T) {
	t.Parallel()
	golden(t, "ready-for-update.json", claim.ReadyForUpdateRequest{
		ClaimToken: "legion-legion-legion-208-implementer",
		SessionID:  "ses_implementer_208",
		Secret:     "U3VwZXJ2aXNlZEJ5TGVnaW9u",
		Generation: 5,
		Round:      "pod:9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22",
		Head:       "9f1c0a7d4b2e6f8a3c5d1e7b9a0f2c4d6e8b1a35",
	})
}

func TestCapabilityReportViewPartitionsTheRowsAndNeverMarshalsNull(t *testing.T) {
	t.Parallel()
	measured := time.Date(2026, 10, 10, 2, 18, 59, 0, time.UTC)
	report := capabilities.Report{
		Claim: "legion-legion-legion-208-implementer", Generation: 5, MeasuredAt: measured,
		Locator: runtime.Locator{Runtime: runtime.RuntimeSandbox, Claim: "legion-legion-legion-208-implementer", Incarnation: "7f0c2f9a-6a4b-4f2e-9a1c-2f0d5a3b7e11/5"},
		Rows: []capabilities.Row{
			{Name: capabilities.Subagents, OK: true, Detail: "6 task agents discovered"},
			{Name: capabilities.WebSearch, Detail: "web_search is not an active tool"},
			{Name: capabilities.MCP, OK: true, Detail: "no MCP server is configured"},
			{Name: capabilities.GitHub, Detail: "gh api user: HTTP 401: Bad credentials"},
		},
	}
	want := &CapabilityReportView{
		MeasuredAt:  measured,
		Incarnation: "7f0c2f9a-6a4b-4f2e-9a1c-2f0d5a3b7e11/5",
		OK:          []string{"subagents", "mcp"},
		Open: []CapabilityGap{
			{Name: "web-search", Detail: "web_search is not an active tool"},
			{Name: "github", Detail: "gh api user: HTTP 401: Bad credentials"},
		},
	}
	if got := CapabilityReportViewOf(report); !reflect.DeepEqual(got, want) {
		t.Fatalf("CapabilityReportViewOf = %#v, want %#v", got, want)
	}

	allOK := CapabilityReportViewOf(capabilities.Report{Rows: []capabilities.Row{{Name: capabilities.Subagents, OK: true}}})
	encoded, err := json.Marshal(allOK)
	if err != nil {
		t.Fatalf("marshal the view: %v", err)
	}
	if !bytes.Contains(encoded, []byte(`"open":[]`)) {
		t.Fatalf("view = %s, want an empty open array", encoded)
	}
	noneOK := CapabilityReportViewOf(capabilities.Report{Rows: []capabilities.Row{{Name: capabilities.Subagents, Detail: "no task agent discovered"}}})
	if encoded, err = json.Marshal(noneOK); err != nil {
		t.Fatalf("marshal the view: %v", err)
	}
	if !bytes.Contains(encoded, []byte(`"ok":[]`)) {
		t.Fatalf("view = %s, want an empty ok array", encoded)
	}
}

func TestControllerRegisterResponseGolden(t *testing.T) {
	t.Parallel()
	golden(t, "register-controller.json", ControllerRegisterResponse{
		ClaimToken: "legion-legion-controller",
		Role:       claim.RoleController,
		Generation: 2,
		Secret:     "Q29udHJvbGxlZEJ5TGVnaW9u",
	})
}

func TestControllerSecretResponseGolden(t *testing.T) {
	t.Parallel()
	golden(t, "controller-secret.json", ControllerSecretResponse{
		Secret:           "Q2FwYWJpbGl0eUZvclRoZUNvbnRyb2xsZXI",
		DesignGateSteps:  []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec},
		RoleProfile:      "rebuilt",
		RepositoryRole:   "# Controller\n\nAnswer each request in its thread.\n",
		RepositorySkills: goldenRepositorySkills,
	})
}

var goldenRepositorySkills = []RepositorySkillFile{
	{Path: ".omp/skills/filing/SKILL.md", Content: []byte("# Filing\n\nRun scripts/file.sh.\n")},
	{Path: ".omp/skills/filing/scripts/file.sh", Content: []byte("#!/bin/sh\n"), Executable: true},
}

func TestControllerCredentialResponseGolden(t *testing.T) {
	t.Parallel()
	expiresAt := time.Date(2026, 9, 22, 10, 15, 2, 0, time.UTC)
	acme := ghconfig.Render("ghs_placeholder_acme_token", "review", expiresAt)
	sjawhar := ghconfig.Render("ghs_placeholder_sjawhar_token", "review", expiresAt)
	golden(t, "controller-github-credential.json", ControllerCredentialResponse{
		Owners: map[string]ControllerOwnerCredential{
			"acme":    {Hosts: acme.Hosts, Config: acme.Config},
			"sjawhar": {Hosts: sjawhar.Hosts, Config: sjawhar.Config},
		},
		Default:   "acme",
		App:       "review",
		ExpiresAt: expiresAt.UTC().Format(timeFormat),
		Installed: []string{"acme", "sjawhar"},
	})
}

func TestErrorResponseGolden(t *testing.T) {
	t.Parallel()
	golden(t, "error.json", claim.SameAgentRefusal)
	golden(t, "stale-plugin-refusals.json", map[string]claim.Refusal{
		"stale":      claim.StalePluginContract(426, 427),
		"unrecorded": claim.StalePluginContract(0, 427),
	})
}

func operatorClaim() OperatorClaim {
	delivered := time.Date(2026, 9, 22, 9, 31, 4, 0, time.UTC)
	lastSendFailure := time.Date(2026, 9, 22, 9, 31, 2, 0, time.UTC)
	return OperatorClaim{
		Token:       "legion-legion-legion-209-implementer",
		Tree:        "LEGION-208",
		Issue:       "LEGION-209",
		Role:        claim.RoleImplementer,
		Generation:  2,
		State:       string(ClaimRunning),
		InTurn:      true,
		Session:     "ses_implementer_209",
		SessionFile: "/srv/legion/state/home/.omp/agent/sessions/ses_implementer_209.jsonl",
		Locator: &runtime.Locator{
			Runtime:     runtime.RuntimeTmux,
			Claim:       "legion-legion-legion-209-implementer",
			Incarnation: "40217:9551230",
			Tmux:        &runtime.TmuxLocator{Window: "@7", Pane: "%23"},
		},
		Budgets:         BudgetsView{LaunchFailures: 1, Deaths: 1, PromptFailures: 0, PromptRetires: 0},
		UncertainStreak: 0,
		Pending: &DeliveryView{
			ID:                "OVXA3ZC6BPIKTOQHKXHRZ7TYVB",
			Task:              "Implement the plan recorded on the issue, which `dispatch handoff-read --issue LEGION-208 --phase plan` reads.",
			QueuedAt:          time.Date(2026, 9, 22, 9, 30, 58, 0, time.UTC),
			DeliveredAt:       &delivered,
			ConfirmedAt:       &delivered,
			Interrupted:       true,
			SendFailures:      2,
			LastSendFailureAt: &lastSendFailure,
			LastSendError:     "prompt the agent: context deadline exceeded",
		},
		UpdateRound:   "plugin:43",
		UpdateHead:    "4c1b8e2a6f9d3047b5e1c8a2f6d940b3e7c5a128",
		LaunchProfile: "rebuilt",
		Step: StepViewOf(supervise.StepRecord{
			At:            time.Date(2026, 9, 22, 9, 31, 22, 0, time.UTC),
			TurnStartedAt: time.Date(2026, 9, 22, 9, 31, 6, 0, time.UTC),
			Tool:          "eval",
			CallID:        "toolu_impl_209_4",
			ArgsBytes:     412,
			ArgsHash:      "c40d9e1b7a52f368",
			StartedAt:     time.Date(2026, 9, 22, 9, 31, 22, 0, time.UTC),
		}),
	}
}

func TestOperatorClaimGolden(t *testing.T) {
	t.Parallel()
	golden(t, "operator-claim.json", operatorClaim())
}

func TestFailedOperatorClaimGolden(t *testing.T) {
	t.Parallel()
	failedAt := time.Date(2026, 9, 22, 9, 28, 41, 0, time.UTC)
	golden(t, "operator-failed-claim.json", OperatorClaim{
		Token:           "legion-legion-legion-208-architect",
		Tree:            "LEGION-208",
		Issue:           "LEGION-208",
		Role:            claim.RoleArchitect,
		Generation:      4,
		State:           string(ClaimFailedToStart),
		Session:         "ses_architect",
		SessionFile:     "/sessions/ses_architect.jsonl",
		Budgets:         BudgetsView{LaunchFailures: 3},
		UncertainStreak: 0,
		PluginContract:  38,
		Failure: &ClaimFailureView{
			Cause:    supervise.CauseLaunchRefused,
			Detail:   "launch failures ran out: resume the pane: the session table holds no such session",
			At:       &failedAt,
			Attempts: BudgetsView{LaunchFailures: 3},
		},
	})
}

func TestOperatorClaimsGolden(t *testing.T) {
	t.Parallel()
	golden(t, "operator-claims.json", OperatorClaims{Claims: []OperatorClaim{
		{
			Token:      "legion-legion-legion-208-architect",
			Tree:       "LEGION-208",
			Issue:      "LEGION-208",
			Role:       claim.RoleArchitect,
			Generation: 0,
			State:      string(ClaimQueued),
		},
		operatorClaim(),
		{
			Token:          "legion-legion-legion-211-tester",
			Tree:           "LEGION-211",
			Issue:          "LEGION-211",
			Role:           claim.RoleTester,
			Generation:     3,
			State:          string(ClaimStarting),
			Budgets:        BudgetsView{LaunchFailures: 2},
			LeakCheckCause: "the shared public leak check could not be installed: the pod's launcher did not answer the install of leak-check-v3 within 2m0s",
		},
	}})
}

func TestOperatorClaimsPageGolden(t *testing.T) {
	t.Parallel()
	golden(t, "operator-claims-page.json", OperatorClaims{Claims: []OperatorClaim{
		{
			Token:      "legion-legion-legion-208-architect",
			Tree:       "LEGION-208",
			Issue:      "LEGION-208",
			Role:       claim.RoleArchitect,
			Generation: 0,
			State:      string(ClaimQueued),
		},
		operatorClaim(),
	}, Next: string(operatorClaim().Token)})
}

func TestIssueWithoutWorkersMarshalsAnEmptyObject(t *testing.T) {
	t.Parallel()
	encoded, err := json.Marshal(Issue{Key: "LEGION-209", Phase: phase.Held})
	if err != nil {
		t.Fatalf("marshal issue: %v", err)
	}
	if !bytes.Contains(encoded, []byte(`"workers":{}`)) {
		t.Fatalf("issue = %s, want an empty workers object", encoded)
	}
}

func TestTask310RouteGoldens(t *testing.T) {
	t.Parallel()
	golden(t, "grant.json", GrantResponse{
		GrantID: "grant-for-one-command", ExpiresAt: "2026-09-23T12:01:00Z",
	})
	golden(t, "handoff-complete.json", HandoffCompleteResponse{})
	golden(t, "issue-status.json", IssueStatusResponse{})
	golden(t, "issue-pod-update.json", PodUpdateResponse{
		Round:   "pod:9d3f0c7a-2b41-4a39-9f6b-6c1d0a7e5b22",
		Reasons: "the project's controller asked for the replacement of this pod",
		Opened:  true,
	})
	golden(t, "fresh-session.json", FreshSessionResponse{})
	golden(t, "compact.json", CompactResponse{Reason: "Nothing to hand off (already compacted)"})
	golden(t, "agent-stop.json", AgentActionResponse{State: string(ClaimQueued), Claim: "legion-legion-legion-209-implementer"})
	golden(t, "agent-retry.json", AgentActionResponse{
		State:             string(ClaimFailedToStart),
		PhaseNotRestarted: "legion-legion-legion-209-tester stays failed, and the start of its phase testing waits for an admission slot of LEGION-209, which holds none; `read_state` (`legion claims list`) shows its state",
	})
	golden(t, "gate-register.json", GateRegisterResponse{})
	golden(t, "wave-release.json", WaveReleaseResponse{Released: []string{"LEGION-209"}})
	golden(t, "phase-backward.json", PhaseBackwardResponse{})
	golden(t, "signoff.json", SignOffResponse{})
	golden(t, "root-close.json", EmptyResponse{})
	golden(t, "child-rerun.json", EmptyResponse{})
	golden(t, "review-assign.json", EmptyResponse{})
}

func TestOwnerPlanRouteGoldens(t *testing.T) {
	t.Parallel()
	golden(t, "plan-register.json", PlanRegisterResponse{Plan: registeredPlan(plan.Plan{
		ArtifactID: "8f14e45f-ceea-467f-a0e6-1d8b2f8c9d11",
		Version:    4,
		Tasks: []plan.Task{{
			ID:    "a",
			Steps: []plan.Step{{Role: "implementer"}, {Role: "reviewer"}},
		}},
	}, []record.RunningStep{{Task: "a", Place: record.TaskPlace{Kind: record.PlaceStep, Position: 1}, Role: claim.RoleImplementer}}, []string{"a"})})
	golden(t, "task-stop.json", EmptyResponse{})
}

func TestAnswersGolden(t *testing.T) {
	t.Parallel()
	golden(t, "answers.json", frozenAnswers)
}

func TestEnumeratedFieldsGolden(t *testing.T) {
	t.Parallel()
	golden(t, "enumerated-fields.json", enumeratedFields())
}

func TestTurnOutcomeResponseGolden(t *testing.T) {
	t.Parallel()
	golden(t, "turn-outcome.json", claim.TurnOutcomeResponse{RefusedRun: 3})
}
