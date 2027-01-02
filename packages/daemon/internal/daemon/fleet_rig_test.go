package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/credential"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const fleetIssueB = "LEGION-420"

var fleetStart = time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)

type fleetIssue struct {
	key          string
	phase        phase.Phase
	roles        []claim.Role
	unregistered []claim.Role
	failed       []claim.Role
}

type fleetClaim struct {
	issue string
	role  claim.Role
}

type fleetRig struct {
	t        *testing.T
	ctx      context.Context
	s        *supervision
	sup      *supervisor
	rt       *fake.Runtime
	pool     *store.Pool
	records  record.Store
	clock    *heldClock
	grants   *credential.Grants
	api      http.Handler
	handoffs *fleetHandoffs
	tokens   map[fleetClaim]claim.Token
	workers  map[claim.Token]*fake.Conn
}

func newFleetRig(t *testing.T, issues ...fleetIssue) *fleetRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	dsn := pool.Config().ConnString()
	tokens := map[fleetClaim]claim.Token{}
	var busy []claim.Token
	for _, issue := range issues {
		claims := make([]supervise.Claim, 0, len(issue.roles))
		for _, role := range issue.roles {
			token := mustClaimToken(t, issue.key, role)
			tokens[fleetClaim{issue: issue.key, role: role}] = token
			seeded := supervise.Claim{
				Token: token, Project: rigProject, Tree: issue.key, Issue: issue.key, Role: role,
				Generation: 1, State: supervise.StateReady, PluginContract: api.DaemonAPIVersion(),
				Session: "ses_" + issue.key + "_" + string(role), SessionFile: "/sessions/" + issue.key + "-" + string(role) + ".jsonl",
				CapabilityHash: []byte(issue.key + ":" + string(role)), ServingGeneration: 1,
				Locator: actorLocator(token, issue.key, "actor-"+strings.ToLower(issue.key), role),
			}
			switch {
			case slices.Contains(issue.unregistered, role):
				seeded.State, seeded.Session, seeded.SessionFile = supervise.StateLaunching, "", ""
				seeded.PluginContract, seeded.CapabilityHash, seeded.ServingGeneration = 0, nil, 0
			case slices.Contains(issue.failed, role):
				seeded.State, seeded.Locator = supervise.StateFailed, nil
			default:
				busy = append(busy, token)
			}
			claims = append(claims, seeded)
		}
		seedWorkflowTree(t, dsn, rigProject, record.Issue{
			Key: issue.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: issue.key, Title: "The fleet", Phase: issue.phase,
			Generation: 1, Status: "in_progress", HandedOver: true, Rank: "U",
		}, claims...)
	}

	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	clock := &heldClock{at: fleetStart}
	rt := fake.NewRuntime()
	rt.Now = clock.Now
	conns := fake.NewConns()
	sup := newSupervisor(ctx, st, rigProject, "LEGION", t.TempDir(), quietLogger())
	sup.deps = supervise.Deps{
		Runtime: rt, Conns: conns, Store: st, Specs: outboxSpecs{}, Clock: clock, Log: quietLogger(),
		Limits:         supervise.Limits{LaunchFailures: 2, PromptFailures: 2, PromptRetires: 2},
		Timeouts:       supervise.Timeouts{Boot: time.Second, RegistrationIntervals: 2, RPC: time.Second, Probe: time.Second, Stop: time.Second, LaunchBackoff: time.Millisecond},
		PluginContract: api.DaemonAPIVersion(),
		RefreshGate:    supervise.NewRefreshGate(0),
		Worker:         func(ctx context.Context) context.Context { return pg.Worker(ctx, pg.ClassSupervise) },
	}
	t.Cleanup(sup.stop)
	stored, err := sup.EveryClaimOfProject(ctx)
	if err != nil {
		t.Fatalf("read the seeded claims: %v", err)
	}
	if _, err := sup.restore(ctx, stored); err != nil {
		t.Fatalf("restore the seeded claims: %v", err)
	}
	workers := map[claim.Token]*fake.Conn{}
	for _, token := range tokens {
		workers[token] = fake.NewConn()
		conns.Register(token, workers[token])
	}
	// Each registered worker reports a running subagent.
	for _, token := range busy {
		known, err := st.PutClaimActivity(ctx, token, 1, claim.SessionActivity{
			At: fleetStart.UTC(), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"subagent"}},
		})
		if err != nil || !known {
			t.Fatalf("report the running subagent of %s: known %v, %v", token, known, err)
		}
	}
	records := record.NewStore()
	rig := &fleetRig{t: t, ctx: pg.Worker(ctx, pg.ClassSupervise), sup: sup, rt: rt, pool: pool, records: records, clock: clock,
		grants: credential.New(nil), handoffs: &fleetHandoffs{},
		tokens: tokens, workers: workers}
	rig.s = &supervision{
		cfg: config.Config{Project: "LEGION"},
		log: quietLogger(), plan: plan{clock: clock, project: rigProject, pluginRelaunchable: true, orphanSweep: orphanSweepInterval,
			enqueue: (&workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION", log: quietLogger()}).enqueueOutbox},
		runtime: rt, supervisor: sup,
		refreshGate: supervise.NewRefreshGate(0),
	}
	engine := workflow.New(records, workflow.Config{Project: rigProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	rig.api = api.NewServer("127.0.0.1", 0, api.Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: sup, Project: rigProject, DispatchProject: "LEGION", PluginRelaunchable: true,
		Pool: pool, Handlers: []intake.Handler{engine}, Completions: completionRunner(pool, engine), Record: records,
		Grants: rig.grants, Log: quietLogger(),
		Dispatch: rig.handoffs,
	}).Handler
	return rig
}

func (r *fleetRig) token(issue string, role claim.Role) claim.Token {
	r.t.Helper()
	token, ok := r.tokens[fleetClaim{issue: issue, role: role}]
	if !ok {
		r.t.Fatalf("%s has no %s claim in this rig", issue, role)
	}
	return token
}

func (r *fleetRig) claimOf(issue string, role claim.Role) supervise.Claim {
	r.t.Helper()
	return r.machineOf(issue, role).Claim()
}

func (r *fleetRig) handle(issue string, role claim.Role, ev supervise.Event) {
	r.t.Helper()
	if err := r.machineOf(issue, role).Handle(r.ctx, ev); err != nil {
		r.t.Fatalf("%s's %s handled %T: %v", issue, role, ev, err)
	}
}

func (r *fleetRig) sent(issue string, role claim.Role) {
	r.t.Helper()
	testwait.Returns(r.t, "the machine of "+issue+"'s "+string(role)+" to end its decisions in flight", r.machineOf(issue, role).Wait)
}

func (r *fleetRig) machineOf(issue string, role claim.Role) *supervise.Machine {
	r.t.Helper()
	m, ok := r.sup.Machine(r.token(issue, role))
	if !ok {
		r.t.Fatalf("%s's %s is not supervised", issue, role)
	}
	return m
}

func (r *fleetRig) prompts(issue string, role claim.Role) []fake.Prompt {
	r.t.Helper()
	return r.workers[r.token(issue, role)].Prompts()
}

type fleetHandoffs struct {
	noArtifacts
	t testing.TB
}

func (d *fleetHandoffs) report(word, session string) string {
	return fmt.Sprintf(`{"phase":%q,"session":%q}`, word, session)
}

func (d *fleetHandoffs) ListIssues(context.Context, string, []string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (d *fleetHandoffs) ListChildren(context.Context, string) ([]dispatch.IssueSummary, error) {
	return nil, nil
}

func (d *fleetHandoffs) IssueRow(context.Context, string) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}

func (d *fleetHandoffs) SetStatusAtKeyed(ctx context.Context, issue dispatch.Issue, status, _ string) (dispatch.Issue, error) {
	return d.SetStatusAt(ctx, issue, status)
}

func (d *fleetHandoffs) SetStatusAt(context.Context, dispatch.Issue, string) (dispatch.Issue, error) {
	return dispatch.Issue{}, nil
}

func (d *fleetHandoffs) HandOver(context.Context, dispatch.Issue, string) error { return nil }

func (d *fleetHandoffs) ReleaseClaim(context.Context, string) error { return nil }

func (d *fleetHandoffs) PostComment(context.Context, string, string, string) error { return nil }

func (d *fleetHandoffs) WebhookAppInstalled(context.Context, string) (bool, error) { return true, nil }

func (d *fleetHandoffs) ArtifactChanges(context.Context, string, int, int) (documents.ArtifactChanges, error) {
	return documents.ArtifactChanges{}, nil
}

func (d *fleetHandoffs) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}

func (d *fleetHandoffs) PutGatedSteps(context.Context, string, []string) error { return nil }

func (d *fleetHandoffs) PutDesignGates(context.Context, string, []dispatch.DesignGateDocument, *bool) error {
	return nil
}

func (d *fleetHandoffs) NoticeBodiesSince(context.Context, string, time.Time) ([]dispatch.NoticeBody, error) {
	return nil, nil
}

func (d *fleetHandoffs) EventsAfter(context.Context, string, int64) ([]json.RawMessage, error) {
	return nil, nil
}

func (d *fleetHandoffs) IssueEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "fleetHandoffs", key, id)
}

func (d *fleetHandoffs) ProjectEvent(_ context.Context, project string, id int64) (json.RawMessage, bool, error) {
	return dispatchtest.NoStoredEvents(d.t, "fleetHandoffs", project, id)
}

func (d *fleetHandoffs) Approval(context.Context, string) (dispatch.Approval, error) {
	return dispatch.Approval{}, nil
}

func (r *fleetRig) complete(issue string, role claim.Role, summary string) (int, string) {
	r.t.Helper()
	c := r.claimOf(issue, role)
	grant, err := r.grants.Mint(c)
	if err != nil {
		r.t.Fatalf("mint a grant for %s's %s: %v", issue, role, err)
	}
	stood := readIssue(r.t, r.pool, issue)
	if stood == nil {
		r.t.Fatalf("%s is not recorded", issue)
	}
	word, writer, ok := phase.Handoff(stood.Phase)
	if !ok || writer != role {
		r.t.Fatalf("%s stands at %s, whose handoff is not the %s's: this rig completes a phase its worker writes the handoff of", issue, stood.Phase, role)
	}
	body, err := json.Marshal(api.HandoffCompleteRequest{GrantID: grant.ID, Summary: summary,
		Report: r.handoffs.report(word, c.Session)})
	if err != nil {
		r.t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodPost, "/legion/v1/handoff/complete", bytes.NewReader(body))
	recorder := httptest.NewRecorder()
	r.api.ServeHTTP(recorder, request)
	return recorder.Code, strings.TrimSpace(recorder.Body.String())
}

func (r *fleetRig) rows(kind record.OutboxKind) []record.OutboxRow {
	r.t.Helper()
	query, err := r.pool.Query(r.ctx, "select id, kind, issue, payload from outbox where kind = $1 order by id", string(kind))
	if err != nil {
		r.t.Fatalf("read the %s rows: %v", kind, err)
	}
	defer query.Close()
	var rows []record.OutboxRow
	for query.Next() {
		var row record.OutboxRow
		if err := query.Scan(&row.ID, &row.Kind, &row.Issue, &row.Payload); err != nil {
			r.t.Fatalf("read a %s row: %v", kind, err)
		}
		rows = append(rows, row)
	}
	if err := query.Err(); err != nil {
		r.t.Fatalf("read the %s rows: %v", kind, err)
	}
	return rows
}
