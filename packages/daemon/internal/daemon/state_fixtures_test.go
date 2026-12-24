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
				seedStateEngineRun(s, composed.now)
			}
			handler := s.stateFixtureServer(composed)
			body, taken := apifixture.WithoutContractMarks(t, withNoSchemaVersion(t, stateFixtureBody(t, handler, "/legion/v1/state", 0)), "daemon", "caller")
			own := api.DaemonAPIVersion()
			if !maps.Equal(taken, map[string]int{"daemon": own, "caller": own}) {
				t.Fatalf("the state route marked the body %v, want the daemon and the caller mark both at %d, the marks of a caller at this daemon's own contract", taken, own)
			}
			testgolden.Check(t, apifixture.Path(tc.file), json.RawMessage(body), *updateStateFixtures, apifixture.StateFixturesRewrite)
			if tc.name == "populated" {
				observed := withNoSchemaVersion(t, stateFixtureBody(t, handler, "/legion/v1/state?view=observed", 0))
				testgolden.Check(t, apifixture.Path("observed-state.json"), json.RawMessage(observed), *updateStateFixtures, apifixture.StateFixturesRewrite)

				const repositoriesBeforeLive = 199
				legacy := withNoSchemaVersion(t, stateFixtureBody(t, handler, "/legion/v1/state", repositoriesBeforeLive))
				body, taken := apifixture.WithoutContractMarks(t, legacy, "daemon")
				if !maps.Equal(taken, map[string]int{"daemon": own}) {
					t.Fatalf("state served before repositories.live marked the daemon %v, want %d", taken, own)
				}
				testgolden.Check(t, apifixture.Path("state-narrowed-repositories.json"), body, *updateStateFixtures, apifixture.StateFixturesRewrite)
			}
		})
	}
}

func seedStateEngineRun(s *seeding, at time.Time) {
	const project, issue, epoch, revision = "LEGION", "LEGION-209", 4, 10
	const id, session = "00000000-0000-4000-8000-000000000209", "ses_engine_209"
	token := s.token(project, issue, claim.RoleArchitect)
	s.in("a current engine run and its failed attempt", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := record.PutEngineIssue(ctx, tx, record.EngineIssue{IssueKey: issue, Project: project,
			Status: "in_progress", Revision: revision, RunEpoch: epoch, Mode: "a2", ModeEpoch: 1,
			Legion: true, AppliedEventSeq: revision}); err != nil {
			return err
		}
		if _, _, err := record.WantSessionAttempt(ctx, tx, record.SessionAttempt{ID: id, Issue: issue,
			Role: string(claim.RoleArchitect), Claim: string(token), RunEpoch: epoch, Revision: revision,
			ModeEpoch: 1, IntentAt: at}); err != nil {
			return err
		}
		if _, _, err := record.StartSessionAttempt(ctx, tx, id, 1, session); err != nil {
			return err
		}
		_, failed, err := record.FinishSessionAttempt(ctx, tx, id, 1, record.SessionFailed, "process_lost", at)
		if err == nil && !failed {
			return fmt.Errorf("the fixture's attempt %s was not marked failed", id)
		}
		return err
	})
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
}

func (s *seeding) served(c composition) []byte {
	return stateFixtureBody(s.t, s.stateFixtureServer(c), "/legion/v1/state", 0)
}

func (s *seeding) stateFixtureServer(c composition) http.Handler {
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
		machines = supervisorOn(s.t, supervise.Deps{Clock: clock, Runtime: fake.NewRuntime()}, claims...)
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
	return api.NewServer("127.0.0.1", 0, opts).Handler
}

func stateFixtureBody(t *testing.T, handler http.Handler, route string, contract int) []byte {
	t.Helper()
	recorder := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, route, nil)
	request.Header.Set("Authorization", "Bearer "+testOperatorToken)
	if contract != 0 {
		request.Header.Set("Legion-Plugin-Contract", strconv.Itoa(contract))
	}
	handler.ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("GET %s = %d %s, want 200", route, recorder.Code, recorder.Body)
	}
	return recorder.Body.Bytes()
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
		Role: c.Role, Generation: c.Generation, State: supervise.StateQueued})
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
		s.must("the claim "+string(c.Token)+" and its task", s.st.PutClaimAndDelivery(s.ctx, c, *pending))
		c.Pending = pending
	} else {
		s.must("the claim "+string(c.Token), s.st.PutClaim(s.ctx, c))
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
		stopped_at = case when stopped_at is null then null else $2::timestamptz end,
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
