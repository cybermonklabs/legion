package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"go/ast"
	"go/parser"
	"go/token"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/apifixture"
	"github.com/sjawhar/legion/daemon/internal/bootprobe"
	"github.com/sjawhar/legion/daemon/internal/cipher"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/runtime/sandbox"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/store/migrations"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testgolden"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

var updateStateFixtures = flag.Bool("update", false, "rewrite the daemon-api state fixtures this package writes")

var apiGoldenFile = filepath.Join("..", "api", "state_golden_test.go")

func apiSettings(t testing.TB, name string) string {
	t.Helper()
	text, err := stringConstant(apiGoldenFile, name)
	if err != nil {
		t.Fatal(err)
	}
	return text
}

func stringConstant(path, name string) (string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return "", fmt.Errorf("read the constant %s of %s: %w", name, path, err)
	}
	for _, decl := range file.Decls {
		declared, ok := decl.(*ast.GenDecl)
		if !ok || declared.Tok != token.CONST {
			continue
		}
		for _, spec := range declared.Specs {
			value, ok := spec.(*ast.ValueSpec)
			if !ok {
				continue
			}
			for i, ident := range value.Names {
				if ident.Name != name {
					continue
				}
				var literal *ast.BasicLit
				if i < len(value.Values) {
					literal, _ = value.Values[i].(*ast.BasicLit)
				}
				if literal == nil || literal.Kind != token.STRING {
					return "", fmt.Errorf("%s declares the constant %s, but not as one string literal", path, name)
				}
				text, err := strconv.Unquote(literal.Value)
				if err != nil {
					return "", fmt.Errorf("unquote the constant %s of %s: %w", name, path, err)
				}
				if text == "" {
					return "", fmt.Errorf("%s declares the constant %s as the empty string", path, name)
				}
				return text, nil
			}
		}
	}
	return "", fmt.Errorf("%s declares no constant %s: the settings fixture moved, and this read must follow it", path, name)
}

func TestTheStateFixturesAreTheDaemonsCompositionOfTheirSeeds(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, file string
		seed       func(s *seeding) composition
	}{
		{name: "populated", file: "state.json", seed: seedPopulated},
		{name: "paused", file: "state-paused.json", seed: seedPaused},
		{name: "stage3", file: "state-stage3.json", seed: seedStage3},
		{name: "operator-claim", file: "state-operator-claim.json", seed: seedOperatorClaim},
		{name: "last-pause", file: "state-last-pause.json", seed: seedLastPause},
		{name: "controller-claim", file: "state-controller-claim.json", seed: seedDaemonController},
		{name: "tasks", file: "state-tasks.json", seed: seedTaskState},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			s := newSeeding(t)
			composed := tc.seed(s)
			if tc.name == "populated" {
				project, err := claim.ProjectToken(composed.cfg.Project)
				s.must("the project token", err)
				claims, err := snapshotClaims(s.ctx, s.st, project)
				s.must("the claims", err)
				prepared := false
				for _, c := range claims {
					if c.Locator == nil || c.Locator.Sandbox == nil {
						continue
					}
					hold := supervise.PodReplacementHold{Operation: "internal-preparation", Incarnation: c.Locator.Incarnation, PodUID: c.Locator.Sandbox.PodUID}
					held, err := s.st.HoldPodReplacement(s.ctx, c.Token, supervise.PodRound(hold.PodUID), time.Time{}, hold)
					s.must("the internal preparation", err)
					prepared = prepared || held
				}
				if !prepared {
					t.Fatal("the populated state has no prepared claim, so it cannot prove preparations stay off the wire")
				}
			}
			body, taken := apifixture.WithoutContractMarks(t, withNoSchemaVersion(t, s.served(composed)), "daemon", "caller")
			if own := api.DaemonAPIVersion(); !maps.Equal(taken, map[string]int{"daemon": own, "caller": own}) {
				t.Fatalf("the state route marked the body %v, want the daemon and the caller mark both at %d, the marks of a caller at this daemon's own contract", taken, own)
			}
			testgolden.Check(t, apifixture.Path(tc.file), json.RawMessage(body), *updateStateFixtures, apifixture.StateFixturesRewrite)
			composed.stated = api.PullRequestFactsFromDispatchVersion() - 1
			testgolden.Check(t, apifixture.Path(strings.TrimSuffix(tc.file, ".json")+"-pull-request-facts.json"),
				pullRequestFactsOf(t, s.served(composed)), *updateStateFixtures, apifixture.StateFixturesRewrite)
		})
	}
}

type issuePullRequestFacts struct {
	Generation   json.RawMessage       `json:"generation"`
	PullRequest  json.RawMessage       `json:"pullRequest,omitempty"`
	PullRequests json.RawMessage       `json:"pullRequests,omitempty"`
	Tasks        []taskPullRequestFact `json:"tasks,omitempty"`
}

type taskPullRequestFact struct {
	ID          string          `json:"id"`
	PullRequest json.RawMessage `json:"pullRequest"`
}

func pullRequestFactsOf(t *testing.T, body []byte) map[string]issuePullRequestFacts {
	t.Helper()
	var served struct {
		Issues map[string]struct {
			Generation   json.RawMessage `json:"generation"`
			PullRequest  json.RawMessage `json:"pullRequest"`
			PullRequests json.RawMessage `json:"pullRequests"`
			Tasks        []struct {
				ID          string          `json:"id"`
				PullRequest json.RawMessage `json:"pullRequest"`
			} `json:"tasks"`
		} `json:"issues"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the state served below the pull-request-facts entry: %v", err)
	}
	facts := make(map[string]issuePullRequestFacts, len(served.Issues))
	for key, issue := range served.Issues {
		if issue.Generation == nil {
			t.Fatalf("%s is served no generation below the pull-request-facts entry, where every issue carries one", key)
		}
		fact := issuePullRequestFacts{Generation: issue.Generation, PullRequest: issue.PullRequest, PullRequests: issue.PullRequests}
		for _, task := range issue.Tasks {
			if task.PullRequest != nil {
				fact.Tasks = append(fact.Tasks, taskPullRequestFact{ID: task.ID, PullRequest: task.PullRequest})
			}
		}
		facts[key] = fact
	}
	return facts
}

type composition struct {
	cfg            config.Config
	now            time.Time
	startedAt      time.Time
	wakes          []supervise.WaitingWake
	dispatchTokens *sandbox.DispatchTokens
	secretsIssued  bool
	probed         bool
	image          bootprobe.ImageReport
	caches         []sandbox.CacheStatus
	repositories   *repositories
	consumers      []intake.ConsumerLag
	armed          bool
	stated         int
}

func (s *seeding) served(c composition) []byte {
	s.t.Helper()
	cfg, log := c.cfg, quietLogger()
	projectToken, err := claim.ProjectToken(cfg.Project)
	s.must("the project token of "+cfg.Project, err)
	claims, err := snapshotClaims(s.ctx, s.st, projectToken)
	s.must("the claims", err)
	reports, err := s.st.CapabilityReports(s.ctx)
	s.must("the capability reports", err)
	clock := &heldClock{at: c.now}
	repos := c.repositories
	if repos == nil {
		repos = newRepositories(cfg.Project, cfg.RepositoryRenames)
	}
	p := plan{project: projectToken, clock: clock, repositories: repos}
	if c.secretsIssued {
		p.secretsLogin = issuedSecretsLogin(s.t)
	}
	var machines *supervisor
	if c.armed {
		if !c.startedAt.IsZero() {
			clock.at = c.startedAt
		}
		machines = armedStateFixtureMachines(s.t, cfg, clock, claims)
		clock.at = c.now
	} else {
		machines = supervisorOf(s.t, claims...)
	}
	supervising := newSupervision(cfg, log, p, nil, machines, claims, reports)
	supervising.imageReport, supervising.probed = c.image, c.probed
	if c.caches != nil {
		supervising.cacheStatuses = func() []sandbox.CacheStatus { return c.caches }
	}
	records := projectRecords{Store: s.records, project: cfg.Project}
	engineCfg := engineConfig(cfg, "", nil)
	engineCfg.Clock = clock.Now
	admission := workflowAdmission(records, workflow.New(records, engineCfg, log, workflowtest.Core), cfg, clock.Now, log)
	stateRun := ""
	if cfg.DispatchURL != "" {
		stateRun = stateTestRun
	}
	view := stateSource(cfg, s.st, records, c.startedAt, supervising, p, admission, nil, stateRun)
	view.wakes = func() []supervise.WaitingWake { return c.wakes }
	if c.dispatchTokens != nil {
		if !cfg.DispatchTokenBroker {
			s.t.Fatal("the seed gives Dispatch token counts to a daemon without dispatch_token_broker, which reads none (dispatchTokensOf)")
		}
		tokens := *c.dispatchTokens
		view.dispatchTokens = func() sandbox.DispatchTokens { return tokens }
	}
	opts := api.Options{State: view, StateTransactions: s.st.Pool(), Steps: cfg.Gates.Steps(), OperatorToken: testOperatorToken, Log: log}
	if c.consumers != nil {
		opts.ConsumerLag = func(context.Context) []intake.ConsumerLag { return c.consumers }
	}
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/legion/v1/state", nil)
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	if c.stated > 0 {
		request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(c.stated))
	}
	api.NewServer("127.0.0.1", 0, opts).Handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		s.t.Fatalf("GET /legion/v1/state = %d %s, want 200", recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
}

func armedStateFixtureMachines(t *testing.T, cfg config.Config, clock *heldClock, claims []supervise.Claim) *supervisor {
	t.Helper()
	deps := supervise.Deps{
		Clock: clock, Runtime: fake.NewRuntime(), PluginContract: api.DaemonAPIVersion(),
		Limits: supervise.Limits{LaunchFailures: cfg.LaunchFailureLimit, PromptFailures: cfg.PromptFailureLimit, PromptRetires: cfg.PromptRetireLimit},
		Timeouts: supervise.Timeouts{Boot: cfg.WorkerBootTimeout, RegistrationIntervals: cfg.WorkerBootRegistrationDeadlineIntervals,
			RPC: cfg.WorkerRPCTimeout, Probe: cfg.ProbeInterval, Stop: cfg.WorkerStopTimeout, LaunchBackoff: time.Millisecond},
	}
	all := make([]*supervise.Machine, 0, len(claims))
	for _, c := range claims {
		m, err := supervise.NewMachine(context.Background(), deps, c)
		if err != nil {
			t.Fatalf("restore the state fixture's claim %s: %v", c.Token, err)
		}
		all = append(all, m)
	}
	sup := &supervisor{}
	sup.all.Store(&all)
	return sup
}

func withNoSchemaVersion(t testing.TB, body []byte) []byte {
	t.Helper()
	var served struct {
		Daemon struct {
			SchemaVersion int64 `json:"schemaVersion"`
		} `json:"daemon"`
	}
	if err := json.Unmarshal(body, &served); err != nil {
		t.Fatalf("decode the state body's schema version: %v", err)
	}
	all, err := migrations.All()
	if err != nil || len(all) == 0 {
		t.Fatalf("read the migrations the store embeds: %d of them, %v", len(all), err)
	}
	if newest := int64(all[len(all)-1].Version); served.Daemon.SchemaVersion != newest {
		t.Fatalf("the state serves daemon.schemaVersion %d, want %d, the newest migration the store embeds",
			served.Daemon.SchemaVersion, newest)
	}
	version := []byte(`"schemaVersion":` + strconv.FormatInt(served.Daemon.SchemaVersion, 10))
	if n := bytes.Count(body, version); n != 1 {
		t.Fatalf("the state body names %s %d times, want once", version, n)
	}
	return bytes.Replace(body, version, []byte(`"schemaVersion":0`), 1)
}

func issuedSecretsLogin(t *testing.T) *cipher.Client {
	t.Helper()
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/launcher-credentials/token" {
			http.NotFound(w, r)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{
			"credential_id": "cred-fixture", "expires_at": time.Now().Add(time.Hour).UTC().Format(time.RFC3339),
		})
	}))
	t.Cleanup(broker.Close)
	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte("the-daemon's-token\n"), 0o600); err != nil {
		t.Fatalf("write the token file: %v", err)
	}
	login := &cipher.Client{URL: broker.URL, HTTP: broker.Client(), TokenFile: tokenFile, Log: quietLogger()}
	if _, err := login.Login(context.Background()); err != nil {
		t.Fatalf("log in at the stand-in broker: %v", err)
	}
	if state := login.LoginStatus().State; state != "issued" {
		t.Fatalf("the broker login reads %q, want issued", state)
	}
	return login
}

type seeding struct {
	t       *testing.T
	ctx     context.Context
	st      *store.Store
	records *record.Postgres
}

func newSeeding(t *testing.T) *seeding {
	t.Helper()
	if *updateStateFixtures && os.Getenv("LEGION_TEST_PG_DSN") == "" {
		t.Fatal("-update composes the state fixtures over a seeded database, and none can be cloned, so it would write nothing: " + testdb.SkipMessage)
	}
	return &seeding{t: t, ctx: context.Background(), st: testpg.CloneStore(t, "legion_state_fixtures"), records: record.NewStore()}
}

func (s *seeding) in(what string, write func(ctx context.Context, tx pgx.Tx) error) {
	s.t.Helper()
	if err := store.Transact(pg.InClass(s.ctx, pg.ClassFacts), s.st.Pool(), write); err != nil {
		s.t.Fatalf("seed %s: %v", what, err)
	}
}

func (s *seeding) published(project string, at time.Time) {
	s.t.Helper()
	s.in("the state publication", func(ctx context.Context, tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `insert into state_publication (project, last_seq, last_at, store_id) values ($1, 43, $2, $3)`,
			project, at, "7c1e9a4d-3b52-4f08-a6d1-2e9b0c5f8a37")
		return err
	})
}

func (s *seeding) ranked(project string, readAt time.Time, first string, waiting []string, holders []record.RankHolder, bands ...record.RankBand) {
	s.t.Helper()
	s.in("the delivery rank decision", func(ctx context.Context, tx pgx.Tx) error {
		return s.records.PutRankState(ctx, tx, project, record.RankState{Decision: &record.RankDecision{
			Project: project, Setting: record.PriorityFirst, ReadAt: readAt, Bands: bands, First: first, Holders: holders,
			Waiting: waiting,
		}})
	})
}

func (s *seeding) must(what string, err error) {
	s.t.Helper()
	if err != nil {
		s.t.Fatalf("seed %s: %v", what, err)
	}
}

func (s *seeding) token(project, issue string, role claim.Role) claim.Token {
	s.t.Helper()
	projectToken, err := claim.ProjectToken(project)
	s.must("the project token of "+project, err)
	token, err := claim.NewToken(projectToken, issue, role)
	s.must("the token of "+issue+" "+string(role), err)
	return token
}

type recorded struct {
	issue  record.Issue
	mirror record.DispatchReading
	moved  time.Time
}

func (s *seeding) putRecorded(rs ...recorded) {
	s.t.Helper()
	for _, r := range rs {
		s.in("the record of "+r.issue.Key, func(ctx context.Context, tx pgx.Tx) error {
			if err := s.records.PutDispatchIssue(ctx, tx, r.mirror); err != nil {
				return err
			}
			if _, err := seedIssueAt(ctx, tx, s.records, r.issue, r.issue.Phase); err != nil {
				return err
			}
			return s.records.MarkIssueMoved(ctx, tx, r.issue.Key, r.moved)
		})
	}
}

func (s *seeding) mirrorOnly(reading record.DispatchReading) {
	s.t.Helper()
	s.in("the mirror row of "+reading.Key, func(ctx context.Context, tx pgx.Tx) error {
		return s.records.PutDispatchIssue(ctx, tx, reading)
	})
}

func (s *seeding) openTrees(project string, trees ...string) {
	s.t.Helper()
	projectToken, err := claim.ProjectToken(project)
	s.must("the project token", err)
	for _, tree := range trees {
		s.in("the lifecycle of "+tree, func(ctx context.Context, tx pgx.Tx) error {
			if err := testpg.TakeExclusive(ctx, tx); err != nil {
				return err
			}
			_, err := s.records.OpenTreeLifecycle(ctx, tx, projectToken, tree, treelifecycle.AuthorityWorkflow)
			return err
		})
	}
}

func (s *seeding) claimAs(c supervise.Claim) supervise.Claim {
	s.t.Helper()
	admitted, err := s.st.AdmitClaim(s.ctx, supervise.Claim{Token: c.Token, Project: c.Project, Tree: c.Tree, Issue: c.Issue,
		Role: c.Role, State: supervise.StateQueued})
	s.must("the admission of claim "+string(c.Token), err)
	c.TreeEpoch = admitted.TreeEpoch
	return s.writeAdmitted(c)
}

func (s *seeding) claimMovedTo(c supervise.Claim) supervise.Claim {
	s.t.Helper()
	stored, held, err := s.st.ReadClaim(s.ctx, c.Token)
	s.must("the read of claim "+string(c.Token), err)
	if !held {
		s.t.Fatalf("seed the move of claim %s: the store holds no such claim", c.Token)
	}
	admitted, err := s.st.AdmitClaim(s.ctx, stored)
	s.must("the admission of claim "+string(c.Token), err)
	c.TreeEpoch = admitted.TreeEpoch
	return s.writeAdmitted(c)
}

func (s *seeding) writeAdmitted(c supervise.Claim) supervise.Claim {
	s.t.Helper()
	if pending := c.Pending; pending != nil {
		c.Pending = nil
		_, err := s.st.PutClaimAndDelivery(s.ctx, c, *pending)
		s.must("the claim "+string(c.Token)+" and its task", err)
		c.Pending = pending
	} else {
		_, err := s.st.PutClaim(s.ctx, c)
		s.must("the claim "+string(c.Token), err)
	}
	if !c.Step.At.IsZero() {
		known, err := s.st.PutClaimStep(s.ctx, c.Token, c.Step)
		s.must("the step of claim "+string(c.Token), err)
		if !known {
			s.t.Fatalf("seed the step of claim %s: the store holds no such claim", c.Token)
		}
	}
	return c
}

func (s *seeding) claimAt(at time.Time, c supervise.Claim) supervise.Claim {
	s.t.Helper()
	c = s.claimAs(c)
	if at.IsZero() {
		return c
	}
	if _, err := s.st.Pool().Exec(s.ctx, `update claims set updated_at = $2::timestamptz,
		starting_since = case when starting_since is null then null else $2::timestamptz end where token = $1`, string(c.Token), at); err != nil {
		s.t.Fatalf("date the claim %s at %s: %v", c.Token, at, err)
	}
	return c
}

func (s *seeding) enqueue(issue string, payload record.OutboxPayload, nextAt time.Time) int64 {
	s.t.Helper()
	row, err := record.NewOutboxRow(issue, payload, nextAt)
	s.must("the outbox row of "+issue, err)
	var id int64
	s.in("the outbox row of "+issue, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		id, err = s.records.EnqueueID(ctx, tx, row)
		return err
	})
	if _, err := s.st.Pool().Exec(s.ctx, `update outbox set created_at = $2 where id = $1`, id, nextAt); err != nil {
		s.t.Fatalf("date the outbox row %d of %s queued at %s: %v", id, issue, nextAt, err)
	}
	return id
}

func (s *seeding) lease(id int64, at time.Time, leaseFor time.Duration) record.OutboxRow {
	s.t.Helper()
	var row record.OutboxRow
	s.in("the lease of outbox row", func(ctx context.Context, tx pgx.Tx) error {
		leased, ok, err := s.records.ClaimRow(ctx, tx, id, at, leaseFor)
		if err != nil {
			return err
		}
		if !ok {
			s.t.Fatalf("seed the lease of outbox row %d: no lane may run it at %s", id, at)
		}
		row = leased
		return nil
	})
	return row
}
