package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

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
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

const (
	fleetIssueA = "LEGION-419"
	fleetIssueB = "LEGION-420"
	fleetPodA   = "6b1d0c4e-7a92-4c1f-8d35-2f6b9c0ad417"
	fleetPodB   = "c8f52a71-04b3-4de6-9a7c-15d8e3b6027f"
	fleetDrift  = "the session store volume, now postgres key=session-dsn"
)

var fleetStart = time.Date(2026, 10, 30, 9, 0, 0, 0, time.UTC)

type fleetIssue struct {
	key          string
	phase        phase.Phase
	pod          string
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
	pods     map[string]string
	noPod    map[string]bool
}

func newFleetRig(t *testing.T, issues ...fleetIssue) *fleetRig {
	t.Helper()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	dsn := pool.Config().ConnString()
	tokens := map[fleetClaim]claim.Token{}
	pods := map[string]string{}
	var busy []claim.Token
	for _, issue := range issues {
		pods[issue.key] = issue.pod
		claims := make([]supervise.Claim, 0, len(issue.roles))
		for _, role := range issue.roles {
			token := mustClaimToken(t, issue.key, role)
			tokens[fleetClaim{issue: issue.key, role: role}] = token
			seeded := supervise.Claim{
				Token: token, Project: podUpdateProject, Tree: issue.key, Issue: issue.key, Role: role,
				Generation: 1, State: supervise.StateReady, PluginContract: api.DaemonAPIVersion(),
				Session: "ses_" + issue.key + "_" + string(role), SessionFile: "/sessions/" + issue.key + "-" + string(role) + ".jsonl",
				CapabilityHash: []byte(issue.key + ":" + string(role)), ServingGeneration: 1,
				Locator: podUpdateLocator(token, issue.key, issue.pod),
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
		seedWorkflowTree(t, dsn, podUpdateProject, record.Issue{
			Key: issue.key, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
			Project: "LEGION", Tree: issue.key, Title: "The fleet round", Phase: issue.phase,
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
	sup := newSupervisor(ctx, st, podUpdateProject, "LEGION", t.TempDir(), quietLogger())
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
	// The round asks no worker anything, so what holds a fleet's pods is each registered worker's
	// report of a running subagent, until signal reports that nothing of it runs.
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
		grants: credential.New(nil), handoffs: &fleetHandoffs{handoffs: map[string]dispatch.Handoff{}},
		tokens: tokens, workers: workers, pods: pods, noPod: map[string]bool{}}
	rig.s = &supervision{
		cfg: config.Config{Project: "LEGION", PodUpdateGrace: podUpdateGrace},
		log: quietLogger(), plan: plan{clock: clock, project: podUpdateProject, pluginRelaunchable: true, orphanSweep: orphanSweepInterval,
			enqueue: (&workflowRuntime{pool: pool, records: records, dispatchProject: "LEGION", log: quietLogger()}).enqueueOutbox},
		runtime: rt, supervisor: sup,
		refreshGate: supervise.NewRefreshGate(0),
	}
	engine := workflow.New(records, workflow.Config{Project: podUpdateProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	rig.api = api.NewServer("127.0.0.1", 0, api.Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: sup, Project: podUpdateProject, DispatchProject: "LEGION", PluginRelaunchable: true,
		Pool: pool, Handlers: []intake.Handler{engine}, Completions: completionRunner(pool, engine), Record: records,
		Grants: rig.grants, Log: quietLogger(),
		Dispatch: rig.handoffs,
	}).Handler
	return rig
}

func (r *fleetRig) drifts(issue string, texts ...string) {
	r.t.Helper()
	r.driftsBy(issue, breaking(texts...)...)
}

func (r *fleetRig) driftsBy(issue string, reasons ...runtime.DriftReason) {
	r.t.Helper()
	for key, token := range r.tokens {
		if key.issue == issue {
			r.rt.ScriptPodDrift(token, reasons...)
		}
	}
}

func (r *fleetRig) tick() {
	r.t.Helper()
	claims, err := r.sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the claims for the sweep: %v", err)
	}
	for i := range claims {
		if r.noPod[claims[i].Issue] {
			claims[i].Locator = nil
		}
	}
	r.s.reconcilePodUpdates(r.ctx, withPodsAwaited(r.t, claims))
}

func (r *fleetRig) podless(issue string) {
	r.t.Helper()
	r.noPod[issue] = true
}

func (r *fleetRig) restart() *fleetRig {
	r.t.Helper()
	r.sup.stop()
	st, err := testpg.OpenStore(r.ctx, r.pool.Config().ConnString())
	if err != nil {
		r.t.Fatalf("open the store again: %v", err)
	}
	r.t.Cleanup(st.Close)
	rt := fake.NewRuntime()
	rt.Now = r.clock.Now
	conns := fake.NewConns()
	sup := newSupervisor(r.ctx, st, podUpdateProject, "LEGION", r.t.TempDir(), quietLogger())
	sup.deps = r.sup.deps
	sup.deps.Runtime, sup.deps.Conns, sup.deps.Store = rt, conns, st
	r.t.Cleanup(sup.stop)
	stored, err := sup.EveryClaimOfProject(r.ctx)
	if err != nil {
		r.t.Fatalf("read the stored claims: %v", err)
	}
	if _, err := sup.restore(r.ctx, stored); err != nil {
		r.t.Fatalf("restore the stored claims: %v", err)
	}
	workers := map[claim.Token]*fake.Conn{}
	for _, token := range r.tokens {
		workers[token] = fake.NewConn()
		conns.Register(token, workers[token])
	}
	next := &fleetRig{t: r.t, ctx: r.ctx, sup: sup, rt: rt, pool: r.pool, records: r.records, clock: r.clock,
		grants: r.grants, handoffs: r.handoffs, tokens: r.tokens, workers: workers, pods: r.pods,
		noPod: maps.Clone(r.noPod)}
	next.s = &supervision{
		cfg: r.s.cfg, log: quietLogger(), plan: r.s.plan, runtime: rt, supervisor: sup,
		refreshGate: supervise.NewRefreshGate(0),
	}
	engine := workflow.New(r.records, workflow.Config{Project: podUpdateProject, Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps()}, quietLogger(), workflowtest.Core)
	next.api = api.NewServer("127.0.0.1", 0, api.Options{
		Steps:      config.DesignGateRootIssues.Steps(),
		Supervisor: sup, Project: podUpdateProject, DispatchProject: "LEGION", PluginRelaunchable: true,
		Pool: r.pool, Handlers: []intake.Handler{engine}, Completions: completionRunner(r.pool, engine), Record: r.records,
		Grants: next.grants, Log: quietLogger(),
		Dispatch: next.handoffs,
	}).Handler
	return next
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

func (r *fleetRig) round(issue string) string {
	r.t.Helper()
	return supervise.PodRound(r.pods[issue])
}

func (r *fleetRig) awaitRound(issue string, role claim.Role) supervise.Claim {
	r.t.Helper()
	want := r.round(issue)
	testwait.Eventually(r.t, fmt.Sprintf("%s's %s to hold the update round %s", issue, role, want), func() bool {
		return r.claimOf(issue, role).UpdateRound == want
	})
	return r.claimOf(issue, role)
}

func (r *fleetRig) signal(issue string, role claim.Role, head string) {
	r.t.Helper()
	m := r.machineOf(issue, role)
	c := m.Claim()
	if err := m.Handle(r.ctx, supervise.PodUpdateSignalled{
		Claim: c.Token, Generation: c.Generation, Session: c.Session, Round: c.UpdateRound, Head: head,
	}); err != nil {
		r.t.Fatalf("%s's %s answered the update round: %v", issue, role, err)
	}
	known, err := r.sup.store.PutClaimActivity(r.ctx, c.Token, c.Generation, claim.SessionActivity{At: r.clock.Now().UTC()})
	if err != nil || !known {
		r.t.Fatalf("report that nothing of %s's %s runs: known %v, %v", issue, role, known, err)
	}
}

// holdsWithSubagent reports a running subagent of the role's current process, which holds its pod.
func (r *fleetRig) holdsWithSubagent(issue string, role claim.Role) {
	r.t.Helper()
	c := r.machineOf(issue, role).Claim()
	known, err := r.sup.store.PutClaimActivity(r.ctx, c.Token, c.Generation, claim.SessionActivity{
		At: r.clock.Now().UTC(), BackgroundWork: claim.BackgroundWork{Running: true, Kinds: []string{"subagent"}},
	})
	if err != nil || !known {
		r.t.Fatalf("report the running subagent of %s's %s: known %v, %v", issue, role, known, err)
	}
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
	mu       sync.Mutex
	handoffs map[string]dispatch.Handoff
	t        testing.TB
}

func (d *fleetHandoffs) report(word, session string) string {
	return fmt.Sprintf(`{"phase":%q,"session":%q}`, word, session)
}

func (d *fleetHandoffs) WriteHandoff(_ context.Context, write dispatch.HandoffWrite) (dispatch.Handoff, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	if handoff, ok := d.handoffs[write.Key]; ok {
		return handoff, nil
	}
	handoff := dispatch.Handoff{ID: fmt.Sprintf("handoff-%s-%s-v%d", write.Issue, write.Phase, len(d.handoffs)+1), IssueKey: write.Issue, Phase: write.Phase,
		Version: 1, Author: dispatch.HandoffAuthor{Kind: "session", ID: write.Session}}
	d.handoffs[write.Key] = handoff
	return handoff, nil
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
func (d *fleetHandoffs) HandOver(context.Context, dispatch.Issue, string) error    { return nil }
func (d *fleetHandoffs) ReleaseClaim(context.Context, string) error                { return nil }
func (d *fleetHandoffs) PostComment(context.Context, string, string, string) error { return nil }
func (d *fleetHandoffs) WebhookAppInstalled(context.Context, string) (bool, error) { return true, nil }
func (d *fleetHandoffs) ArtifactChanges(context.Context, string, int, int) (dispatch.ArtifactChanges, error) {
	return dispatch.ArtifactChanges{}, nil
}
func (d *fleetHandoffs) ApprovedVersionBefore(context.Context, string, int) (int, []dispatch.Review, error) {
	return 0, nil, nil
}
func (d *fleetHandoffs) PutGatedSteps(context.Context, string, []string) error { return nil }
func (d *fleetHandoffs) PutStep(context.Context, string, string, dispatch.StepWrite) error {
	return nil
}
func (d *fleetHandoffs) PutStepRating(context.Context, string, string, dispatch.StepWrite, dispatch.PlanRating) error {
	return nil
}
func (d *fleetHandoffs) PutStepExperiment(context.Context, string, string, dispatch.StepWrite, dispatch.StepExperiment) error {
	return nil
}
func (d *fleetHandoffs) PutPlan(context.Context, string, string, dispatch.PlanWrite) error {
	return nil
}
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

const fleetImportAttempt = "a3d1f6b8-2c47-4e95-8f0a-6b7c1e9d4f23"

func (r *fleetRig) importPlannerLaunch(issue string) {
	r.t.Helper()
	c := r.claimOf(issue, claim.RolePlanner)
	started := fleetStart
	run := store.LegacyTaskRun{Generation: 1, Task: "default", Kind: "step", Place: 1, Starts: 1, Entry: 1,
		Claim: string(c.Token), Role: string(claim.RolePlanner), State: "open", StartedAt: &started}
	run.Record.ID, run.Record.Type = fleetImportAttempt, "planning"
	legacy, err := json.Marshal(store.LegacyTaskSource{
		Runs: []store.LegacyTaskRun{run},
		Claims: []store.LegacyTaskClaim{{Token: string(c.Token), Session: c.Session, Generation: c.Generation,
			Role: string(claim.RolePlanner), State: string(c.State), ServingGeneration: 1, ServedEntry: 1}},
		Tasks: []store.LegacyTaskState{{Task: "default", Generation: 1, State: "running", Position: 1, RunningKind: "step"}},
		Phases: []store.LegacyTaskPhaseReport{{Task: "default", Place: 1, Entry: 1, Role: string(claim.RolePlanner),
			Claim: string(c.Token), EntryRaisedAt: &started}},
	})
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.pool.Exec(r.ctx, `with ids as (select 'converted-' || md5(jsonb_build_array($1::text, 1, 'default', 1)::text) as planner)
		insert into task_workflow_imports (issue, project, import_id, generation, tasks, legacy)
		select $1, 'LEGION', md5(jsonb_build_array('task-workflow-import', 'LEGION', $1::text, 1)::text)::uuid, 1, jsonb_build_array(
			jsonb_build_object('id', ids.planner, 'legacy_task', 'default', 'legacy_place', 1, 'generation', 1, 'role', 'planner',
				'type', 'planning', 'needs', '[]'::jsonb, 'attests', '[]'::jsonb, 'stopped', false, 'merges', false),
			jsonb_build_object('id', 'default', 'legacy_task', 'default', 'legacy_place', 2, 'generation', 1, 'role', 'implementer',
				'type', 'implementation', 'needs', jsonb_build_array(ids.planner), 'attests', '[]'::jsonb, 'stopped', false, 'merges', true)),
			$2::jsonb
		from ids`, issue, legacy); err != nil {
		r.t.Fatalf("record the launch of %s's planner that the upgrade imported: %v", issue, err)
	}
}

func (r *fleetRig) retainedReports(issue string) []store.StagedTaskWorkflowReport {
	r.t.Helper()
	reports, err := store.ReadTaskWorkflowReports(r.ctx, r.pool, issue)
	if err != nil {
		r.t.Fatalf("read the reports retained for %s's import: %v", issue, err)
	}
	return reports
}

func (r *fleetRig) wantRetained(issue string, role claim.Role, summary string) {
	r.t.Helper()
	c := r.claimOf(issue, role)
	reports := r.retainedReports(issue)
	if len(reports) != 1 || reports[0].Attempt != fleetImportAttempt || reports[0].Launch != c.Generation ||
		reports[0].Session != c.Session || reports[0].Facts.Summary != summary {
		r.t.Fatalf("the reports retained for %s = %+v, want the %s's %q on its imported launch %s", issue, reports, role, summary, fleetImportAttempt)
	}
}

func (r *fleetRig) replacementsOf(pod string) []fake.Call {
	r.t.Helper()
	var of []fake.Call
	for _, call := range r.rt.CallsOf("ReplacePod") {
		if call.Pod.Locator == nil || call.Pod.Locator.Sandbox == nil {
			r.t.Fatalf("ReplacePod was called with %+v, want a process of a pod", call.Pod)
		}
		if call.Pod.Locator.Sandbox.PodUID == pod {
			of = append(of, call)
		}
	}
	return of
}

func (r *fleetRig) replacements() []fake.Call { return r.rt.CallsOf("ReplacePod") }

func (r *fleetRig) statusWrites() map[string]string {
	r.t.Helper()
	writes := map[string]string{}
	for _, row := range r.rows(record.OutboxKindDispatchStatus) {
		var write record.StatusWrite
		if err := json.Unmarshal(row.Payload, &write); err != nil {
			r.t.Fatalf("decode status write %d: %v", row.ID, err)
		}
		writes[row.Issue] = write.Status
	}
	return writes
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

func (r *fleetRig) assertNoRootLeftTheWorkflow(issues ...string) {
	r.t.Helper()
	writes := r.statusWrites()
	for _, issue := range issues {
		got := readIssue(r.t, r.pool, issue)
		if got == nil {
			r.t.Fatalf("%s is not recorded", issue)
		}
		if got.Phase == phase.AwaitingPerson || got.Awaiting != nil {
			r.t.Errorf("%s is at phase %s waiting on %+v; the round sends no root to a person", issue, got.Phase, got.Awaiting)
		}
		if got.Phase == phase.Done || got.Status == "backlog" {
			r.t.Errorf("%s is parked: phase %s, status %s", issue, got.Phase, got.Status)
		}
		if status, written := writes[issue]; written && status != "in_progress" {
			r.t.Errorf("the round queued the Dispatch status %q for %s; it parks no issue", status, issue)
		}
		architect := r.claimOf(issue, claim.RoleArchitect)
		if architect.State == supervise.StateQueued {
			r.t.Errorf("%s's architect is %s; the round ends no root's session", issue, architect.State)
		}
	}
}

func TestPodUpdateReplacesEachIssuesPodOnlyAfterItsOwnWorkersAnswer(t *testing.T) {
	t.Parallel()
	rig := newFleetRig(t,
		fleetIssue{key: fleetIssueA, phase: phase.Implementing, pod: fleetPodA,
			roles: []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester}},
		fleetIssue{key: fleetIssueB, phase: phase.Planning, pod: fleetPodB,
			roles: []claim.Role{claim.RoleArchitect, claim.RolePlanner}},
	)
	rig.importPlannerLaunch(fleetIssueB)
	rig.drifts(fleetIssueA, fleetDrift)
	rig.drifts(fleetIssueB, fleetDrift)

	rig.tick()

	for _, c := range []fleetClaim{
		{fleetIssueA, claim.RoleArchitect}, {fleetIssueA, claim.RoleImplementer}, {fleetIssueA, claim.RoleTester},
		{fleetIssueB, claim.RoleArchitect}, {fleetIssueB, claim.RolePlanner},
	} {
		got := rig.awaitRound(c.issue, c.role)
		if want := recordedReasons(fleetDrift); got.UpdateReasons != want {
			t.Errorf("%s's %s was asked for %q, want the one template change %q", c.issue, c.role, got.UpdateReasons, want)
		}
		if got.Pending != nil {
			t.Errorf("%s's %s holds %+v, want no task: the round's ask is a message on the role's topic", c.issue, c.role, got.Pending)
		}
	}
	if a, b := rig.round(fleetIssueA), rig.round(fleetIssueB); a == b {
		t.Fatalf("both issues are in round %s; each issue's pod is a round of its own", a)
	}
	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times before any worker answered", len(calls))
	}

	status, body := rig.complete(fleetIssueB, claim.RolePlanner, "planned; pushed before the pod goes")
	if status != http.StatusOK {
		t.Fatalf("the planner's completion in an open round = %d %s, want 200: the round refuses no completion", status, body)
	}
	rig.wantRetained(fleetIssueB, claim.RolePlanner, "planned; pushed before the pod goes")
	if c := rig.claimOf(fleetIssueB, claim.RolePlanner); c.UpdateRound != rig.round(fleetIssueB) {
		t.Fatalf("the planner's round = %q after its completion, want it still open: the completion ends no round", c.UpdateRound)
	}
	rig.assertNoRootLeftTheWorkflow(fleetIssueA, fleetIssueB)

	rig.signal(fleetIssueB, claim.RolePlanner, "b1b1b1b")
	rig.tick()

	if calls := rig.replacements(); len(calls) != 0 {
		t.Fatalf("ReplacePod called %d times on one worker of %s answering", len(calls), fleetIssueB)
	}

	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester} {
		rig.signal(fleetIssueA, role, "a1a1a1a")
	}
	rig.tick()

	if calls := rig.replacementsOf(fleetPodA); len(calls) != 1 {
		t.Fatalf("ReplacePod over %s's pod called %d times once its workers answered, want once", fleetIssueA, len(calls))
	}
	if calls := rig.replacementsOf(fleetPodB); len(calls) != 0 {
		t.Fatalf("answering in %s's pod replaced %s's pod %d times", fleetIssueA, fleetIssueB, len(calls))
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RoleImplementer, claim.RoleTester} {
		testwait.Eventually(t, fmt.Sprintf("%s's %s to leave its round with the replacement", fleetIssueA, role), func() bool {
			c := rig.claimOf(fleetIssueA, role)
			return c.UpdateRound == "" && c.UpdateSignalledAt == nil
		})
	}
	if c := rig.claimOf(fleetIssueB, claim.RoleArchitect); c.UpdateRound != rig.round(fleetIssueB) || c.UpdateSignalledAt != nil {
		t.Fatalf("%s's architect = %+v, want it still waiting in its own round", fleetIssueB, c)
	}
	rig.drifts(fleetIssueA)

	rig.signal(fleetIssueB, claim.RoleArchitect, "b2b2b2b")
	rig.tick()

	if calls := rig.replacementsOf(fleetPodB); len(calls) != 1 {
		t.Fatalf("ReplacePod over %s's pod called %d times once its workers answered, want once", fleetIssueB, len(calls))
	}
	if calls := rig.replacementsOf(fleetPodA); len(calls) != 1 {
		t.Fatalf("answering in %s's pod replaced %s's pod %d times, want the one replacement its own round made",
			fleetIssueB, fleetIssueA, len(calls))
	}
	for _, role := range []claim.Role{claim.RoleArchitect, claim.RolePlanner} {
		testwait.Eventually(t, fmt.Sprintf("%s's %s to leave its round with the replacement", fleetIssueB, role), func() bool {
			return rig.claimOf(fleetIssueB, role).UpdateRound == ""
		})
	}
	rig.assertNoRootLeftTheWorkflow(fleetIssueA, fleetIssueB)
}

func TestPodUpdateRoundServesAWorkerOnItsPreviousContract(t *testing.T) {
	t.Parallel()
	rig := newFleetRig(t,
		fleetIssue{key: fleetIssueB, phase: phase.Planning, pod: fleetPodB,
			roles: []claim.Role{claim.RoleArchitect, claim.RolePlanner}},
	)
	rig.importPlannerLaunch(fleetIssueB)
	before := rig.claimOf(fleetIssueB, claim.RolePlanner)
	m, ok := rig.sup.Machine(before.Token)
	if !ok {
		t.Fatalf("%s's planner is not supervised", fleetIssueB)
	}
	if err := m.Handle(rig.ctx, supervise.RequestRegister{
		Claim: before.Token, Generation: before.Generation, Session: before.Session, SessionFile: before.SessionFile,
		CapabilityHash: []byte("previous-contract"), PluginContract: api.DaemonAPIVersion() - 1,
	}); err != nil {
		t.Fatalf("register the planner on the previous contract: %v", err)
	}

	status, body := rig.complete(fleetIssueB, claim.RolePlanner, "planned")
	if status != http.StatusConflict || !strings.Contains(body, "STALE_PLUGIN_CONTRACT") {
		t.Fatalf("the completion of a claim on the previous contract with no round open = %d %s, want 409 STALE_PLUGIN_CONTRACT", status, body)
	}
	if got := readIssue(t, rig.pool, fleetIssueB); got.Phase != phase.Planning {
		t.Fatalf("%s moved to %s on a refused completion, want nothing recorded by it", fleetIssueB, got.Phase)
	}
	if retained := rig.retainedReports(fleetIssueB); len(retained) != 0 {
		t.Fatalf("the refused completion retained %+v for %s's import, want nothing", retained, fleetIssueB)
	}

	rig.drifts(fleetIssueB, fleetDrift)
	rig.tick()
	rig.awaitRound(fleetIssueB, claim.RoleArchitect)
	testwait.Eventually(t, "the planner to be in the round of "+fleetIssueB, func() bool {
		return rig.claimOf(fleetIssueB, claim.RolePlanner).UpdateRound == rig.round(fleetIssueB)
	})

	status, body = rig.complete(fleetIssueB, claim.RolePlanner, "planned; pushed for the round")
	if status != http.StatusOK {
		t.Fatalf("the same completion while the round is open = %d %s, want 200: the round serves the claim on its previous contract", status, body)
	}
	rig.wantRetained(fleetIssueB, claim.RolePlanner, "planned; pushed for the round")
	rig.assertNoRootLeftTheWorkflow(fleetIssueB)
}

func TestPodUpdateTheRoundsAsksQueueNothingWhileTheImplementerIsInATurn(t *testing.T) {
	t.Parallel()
	rig := newFleetRig(t,
		fleetIssue{key: fleetIssueA, phase: phase.Implementing, pod: fleetPodA,
			roles: []claim.Role{claim.RoleArchitect, claim.RolePlanner, claim.RoleImplementer}},
	)
	implementer := rig.token(fleetIssueA, claim.RoleImplementer)
	others := []claim.Role{claim.RoleArchitect, claim.RolePlanner}

	const phaseTask = "outbox:1"
	rig.handle(fleetIssueA, claim.RoleImplementer, supervise.RequestDeliver{Claim: implementer,
		Task: "implement the plan", ID: phaseTask, Phase: phase.Implementing, Generation: 1})
	rig.sent(fleetIssueA, claim.RoleImplementer)
	rig.handle(fleetIssueA, claim.RoleImplementer, supervise.StreamTurnStart{Claim: implementer})
	if c := rig.claimOf(fleetIssueA, claim.RoleImplementer); c.State != supervise.StateWorking {
		t.Fatalf("the implementer is %s once its turn started, want working", c.State)
	}

	rig.drifts(fleetIssueA, fleetDrift)
	rig.tick()
	round := rig.round(fleetIssueA)

	for _, role := range others {
		c := rig.awaitRound(fleetIssueA, role)
		if c.Pending != nil {
			t.Fatalf("%s's %s holds %+v once its round opened, want nothing queued for the round", fleetIssueA, role, c.Pending)
		}
		if prompts := rig.prompts(fleetIssueA, role); len(prompts) != 0 {
			t.Errorf("%s's %s was prompted %+v once its round opened, want no prompt: the round's ask is no task", fleetIssueA, role, prompts)
		}
	}

	testwait.Eventually(t, "the implementer to be in the round of "+fleetIssueA, func() bool {
		return rig.claimOf(fleetIssueA, claim.RoleImplementer).UpdateRound == round
	})
	if c := rig.claimOf(fleetIssueA, claim.RoleImplementer); c.Pending == nil || c.Pending.ID != phaseTask {
		t.Fatalf("the implementer in its turn holds %+v once its round opened, want its own phase task", c.Pending)
	}

	rig.sup.post(implementer, supervise.StreamTurnEnd{Claim: implementer})
	rig.sup.post(implementer, supervise.StreamPromptResult{Claim: implementer, DeliveryID: phaseTask, AgentInvoked: true})
	testwait.Eventually(t, "the implementer's phase task to retire with its turn", func() bool {
		c := rig.claimOf(fleetIssueA, claim.RoleImplementer)
		return c.Pending == nil && c.State != supervise.StateWorking
	})
	if prompts := rig.prompts(fleetIssueA, claim.RoleImplementer); len(prompts) != 1 || prompts[0].DeliveryID != phaseTask {
		t.Errorf("the implementer was prompted %+v by the end of its turn, want its phase task alone", prompts)
	}
	for _, role := range others {
		if c := rig.claimOf(fleetIssueA, role); c.Pending != nil {
			t.Errorf("%s's %s holds %+v by the end of the implementer's turn, want nothing queued for the round", fleetIssueA, role, c.Pending)
		}
		if prompts := rig.prompts(fleetIssueA, role); len(prompts) != 0 {
			t.Errorf("%s's %s was prompted %+v by the end of the implementer's turn, want no prompt: the round's ask is no task",
				fleetIssueA, role, prompts)
		}
	}
}
