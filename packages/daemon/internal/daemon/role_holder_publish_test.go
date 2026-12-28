package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type roleHoldersPublished struct {
	Issue    string
	Holders  []dispatch.RoleHolder
	Failures []dispatch.RoleFailure
}

type roleHoldersDispatch struct {
	gatePublishDispatch
	mu      sync.Mutex
	sent    []roleHoldersPublished
	answers []error
}

func (d *roleHoldersDispatch) PutRoleHolders(_ context.Context, key string, holders []dispatch.RoleHolder, failures []dispatch.RoleFailure) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	sent := roleHoldersPublished{Issue: key, Holders: append(make([]dispatch.RoleHolder, 0, len(holders)), holders...)}
	if len(failures) > 0 {
		sent.Failures = slices.Clone(failures)
	}
	d.sent = append(d.sent, sent)
	if len(d.answers) == 0 {
		return nil
	}
	answer := d.answers[0]
	d.answers = d.answers[1:]
	return answer
}

func (d *roleHoldersDispatch) taken() []roleHoldersPublished {
	d.mu.Lock()
	defer d.mu.Unlock()
	taken := d.sent
	d.sent = nil
	return taken
}

type roleHoldersRig struct {
	t       *testing.T
	ctx     context.Context
	pool    *store.Pool
	records *record.Postgres
	client  *roleHoldersDispatch
	runner  *outbox
	ahead   time.Duration
}

func newRoleHoldersRig(t *testing.T) *roleHoldersRig {
	t.Helper()
	pool := isolatedOutboxPool(t)
	rig := &roleHoldersRig{t: t, ctx: context.Background(), pool: pool, records: record.NewStore(), client: &roleHoldersDispatch{}}
	rig.runner = &outbox{pool: pool, records: rig.records, dispatch: rig.client, dispatchProject: gatePublishProject,
		now: rig.clock, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: rig.clock}
	return rig
}

func (r *roleHoldersRig) clock() time.Time { return time.Now().UTC().Add(r.ahead) }

func (r *roleHoldersRig) seedClaim(issue string, role claim.Role, session string, state supervise.ClaimState, ago time.Duration) claim.Token {
	r.t.Helper()
	token, err := claim.NewToken("legion", issue, role)
	if err != nil {
		r.t.Fatalf("the token of %s's %s: %v", issue, role, err)
	}
	if _, err := r.pool.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
		state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at)
		values ($1, 'legion', $2, $2, $3, 1, $4, '', $5, 0, 0, 0, 0, now() - $6::interval)`,
		string(token), issue, string(role), session, string(state), fmt.Sprintf("%d seconds", int(ago.Seconds()))); err != nil {
		r.t.Fatalf("seed the %s claim of %s: %v", role, issue, err)
	}
	if session != "" {
		if _, err := r.pool.Exec(r.ctx, `insert into claim_sessions (project, kind, name, claim) values ('legion', 'session', $1, $2)`,
			session, string(token)); err != nil {
			r.t.Fatalf("hold %s for the %s claim of %s: %v", session, role, issue, err)
		}
	}
	return token
}

func (r *roleHoldersRig) moveClaim(token claim.Token, state supervise.ClaimState) {
	r.t.Helper()
	if _, err := r.pool.Exec(r.ctx, `update claims set state = $2, updated_at = now() where token = $1`, string(token), string(state)); err != nil {
		r.t.Fatalf("move %s to %s: %v", token, state, err)
	}
}

func (r *roleHoldersRig) enqueue(issue string) {
	r.t.Helper()
	r.enqueueAt(issue, r.clock())
}

func (r *roleHoldersRig) enqueueAt(issue string, at time.Time) {
	r.t.Helper()
	if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		queued, err := store.EnqueueRoleHolders(ctx, tx, gatePublishProject, issue, at)
		if err == nil && !queued {
			r.t.Errorf("the role-holder publication of %s was refused as another project's than %s", issue, gatePublishProject)
		}
		return err
	}); err != nil {
		r.t.Fatalf("enqueue the role-holder publication of %s: %v", issue, err)
	}
}

func (r *roleHoldersRig) published() []roleHoldersPublished {
	r.t.Helper()
	if drained, _ := r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindRoleHoldersPublish}); !drained {
		r.t.Fatal("the role-holders lane did not drain")
	}
	return r.client.taken()
}

func queuedRoleHolders(t *testing.T, pool *store.Pool) ([]string, int) {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select issue from outbox where kind = $1 order by issue`, string(record.OutboxKindRoleHoldersPublish))
	if err != nil {
		t.Fatalf("read the queued role-holder publications: %v", err)
	}
	issues, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read the queued role-holder publications: %v", err)
	}
	return issues, len(issues)
}

func heldClaim(t *testing.T, issue string, role claim.Role) string {
	t.Helper()
	return string(mustClaimToken(t, issue, role))
}

func TestTheExecutorPublishesTheHeldSetAtRunTime(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	r := newRoleHoldersRig(t)
	tester := r.seedClaim(issue, claim.RoleTester, "ses-1", supervise.StateReady, time.Minute)
	r.seedClaim(issue, claim.RoleImplementer, "ses-2", supervise.StateFailed, time.Minute)
	r.seedClaim(issue, claim.RoleReviewer, "ses-3", supervise.StateQueued, time.Minute)
	r.seedClaim(issue, claim.RolePlanner, "", supervise.StateQueued, time.Minute)
	reviewer := dispatch.RoleHolder{Role: "reviewer", Session: "ses-3", Claim: heldClaim(t, issue, claim.RoleReviewer), WorksStep: true}

	r.enqueue(issue)
	want := []roleHoldersPublished{{Issue: issue, Holders: []dispatch.RoleHolder{reviewer,
		{Role: "tester", Session: "ses-1", Claim: heldClaim(t, issue, claim.RoleTester), WorksStep: true}}}}
	if got := r.published(); !reflect.DeepEqual(got, want) {
		t.Fatalf("published %+v, want %+v", got, want)
	}

	r.enqueue(issue)
	r.moveClaim(tester, supervise.StateFailed)
	want = []roleHoldersPublished{{Issue: issue, Holders: []dispatch.RoleHolder{reviewer}}}
	if got := r.published(); !reflect.DeepEqual(got, want) {
		t.Fatalf("after the tester failed, published %+v, want %+v", got, want)
	}
}

func TestTheExecutorSendsEachFailureItsRowCarriesOnceCutToDispatchsBound(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	r := newRoleHoldersRig(t)
	tester := r.seedClaim(issue, claim.RoleTester, "ses-1", supervise.StateReady, time.Minute)
	died := time.Date(2026, 12, 24, 11, 0, 0, 123456789, time.UTC)
	failure := supervise.RoleFailure{Claim: tester, Role: claim.RoleTester, Kind: supervise.RoleDied, Cause: strings.Repeat("é", 1500), At: died, Session: "ses-1"}
	for range 2 {
		if err := store.Transact(r.ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
			_, err := store.EnqueueRoleHolders(ctx, tx, gatePublishProject, issue, r.clock(), failure)
			return err
		}); err != nil {
			t.Fatalf("queue the publication with the tester's death: %v", err)
		}
	}
	got := r.published()
	if len(got) != 1 || len(got[0].Failures) != 1 {
		t.Fatalf("the executor sent %+v, want one write carrying the death once", got)
	}
	if f := got[0].Failures[0]; f.ID != string(tester)+":death:2026-12-24T11:00:00.123456789Z" || f.Role != "tester" || f.Session != "ses-1" ||
		f.Cause != strings.Repeat("é", 1000) || !f.At.Equal(died) {
		t.Fatalf("the executor sent the death as %+v, want it named by its claim, kind and time, in ses-1, its cause cut to Dispatch's 2000 bytes", f)
	}
	r.enqueue(issue)
	if again := r.published(); len(again) != 1 || len(again[0].Failures) != 0 {
		t.Fatalf("a later publication sent %+v, want the holders alone: the row that carried the death is gone", again)
	}
}

func TestEveryFailureTheClaimsWriteRecordsReachesDispatchPastARefusedSend(t *testing.T) {
	t.Parallel()
	refused := fmt.Errorf("publish the role holders of %s: %w", owedIssue, errors.New("Dispatch is down"))
	lane := func(t *testing.T, rig *owedWriteRig, client *roleHoldersDispatch) func() []roleHoldersPublished {
		ahead := time.Duration(0)
		now := func() time.Time { return time.Now().UTC().Add(ahead) }
		runner := &outbox{pool: rig.pool, records: record.NewStore(), dispatch: client, dispatchProject: gatePublishProject,
			now: now, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: now}
		return func() []roleHoldersPublished {
			t.Helper()
			ahead += time.Hour
			if drained, _ := runner.drain(rig.ctx, "", []record.OutboxKind{record.OutboxKindRoleHoldersPublish}); !drained {
				t.Fatal("the role-holders lane did not drain")
			}
			return client.taken()
		}
	}
	sent := func(published []roleHoldersPublished) []dispatch.RoleFailure {
		var failures []dispatch.RoleFailure
		for _, p := range published {
			for _, f := range p.Failures {
				if !slices.ContainsFunc(failures, func(s dispatch.RoleFailure) bool { return s.ID == f.ID }) {
					failures = append(failures, f)
				}
			}
		}
		return failures
	}
	roomy := func(t *testing.T) *owedWriteRig {
		t.Helper()
		rig := newOwedWriteRig(t, unmeasuredClaimWrite, owedRole{claim.RoleTester, supervise.StateIdle})
		rig.extend = func(deps *supervise.Deps) { deps.Limits.LaunchFailures = 5 }
		rig.sup.stop()
		rig.boot()
		rig.st.PublishRoleHolders(nil)
		rig.sup.deps.Conns.(*fake.Conns).Register(rig.token(claim.RoleTester), fake.NewConn())
		return rig
	}
	connect := func(t *testing.T, rig *owedWriteRig, session string, ready bool) {
		t.Helper()
		token := rig.token(claim.RoleTester)
		generation := rig.machine(claim.RoleTester).Claim().Generation
		events := []supervise.Event{
			supervise.StreamHello{Claim: token, Generation: generation},
			supervise.RequestRegister{Claim: token, Generation: generation, Session: session, SessionFile: "/sessions/" + session + ".jsonl"},
		}
		if ready {
			events = append(events, supervise.RequestReady{Claim: token, Generation: generation, Session: session})
		}
		for _, ev := range events {
			if err := rig.handle(claim.RoleTester, ev); err != nil {
				t.Fatalf("handle %T: %v", ev, err)
			}
		}
	}
	t.Run("two deaths before a send Dispatch takes, the first in the session the claim then left", func(t *testing.T) {
		rig := roomy(t)
		client := &roleHoldersDispatch{answers: []error{refused}}
		drain := lane(t, rig, client)
		token := rig.token(claim.RoleTester)
		gone := func() {
			t.Helper()
			_ = rig.handle(claim.RoleTester, supervise.RuntimeObservation{Observation: runtime.Observation{
				Locator: *rig.machine(claim.RoleTester).Claim().Locator, Kind: runtime.Gone, At: time.Now(), Detail: "the process exited"}})
		}
		gone()
		drain()
		if err := rig.handle(claim.RoleTester, supervise.RequestFreshSession{Claim: token, By: supervise.AskedByOperator}); err != nil {
			t.Fatalf("a fresh session of the tester: %v", err)
		}
		connect(t, rig, "ses-2", false)
		gone()
		var deaths []dispatch.RoleFailure
		for _, f := range sent(drain()) {
			if strings.HasPrefix(f.ID, string(token)+":death:") {
				deaths = append(deaths, f)
			}
		}
		if len(deaths) != 2 || deaths[0].Session != "ses_tester" || deaths[1].Session != "ses-2" {
			t.Fatalf("Dispatch took the deaths %+v, want both, the first in ses_tester and the second in ses-2: R50, Dispatch records failed or "+
				"unproductive exits so the replacement sees prior failures", deaths)
		}
	})
	t.Run("a failed start the claim's ready clears before a send Dispatch takes", func(t *testing.T) {
		rig := roomy(t)
		client := &roleHoldersDispatch{answers: []error{refused}}
		drain := lane(t, rig, client)
		token := rig.token(claim.RoleTester)
		rig.sup.deps.Runtime.(*fake.Runtime).ScriptResume(fake.SpawnResult{Err: errors.New("the pod was never scheduled")})
		_ = rig.handle(claim.RoleTester, supervise.RuntimeObservation{Observation: runtime.Observation{
			Locator: *rig.machine(claim.RoleTester).Claim().Locator, Kind: runtime.Gone, At: time.Now(), Detail: "the process exited"}})
		if c := rig.machine(claim.RoleTester).Claim(); c.State != supervise.StateLaunching || !strings.Contains(c.LastStartFailure, "never scheduled") {
			t.Fatalf("premise: the tester is %s with start failure %q, want launching again after its refused start", c.State, c.LastStartFailure)
		}
		drain()
		if err := rig.handle(claim.RoleTester, supervise.RequestFreshSession{Claim: token, By: supervise.AskedByOperator}); err != nil {
			t.Fatalf("a fresh session of the tester: %v", err)
		}
		connect(t, rig, "ses-3", true)
		if c := rig.machine(claim.RoleTester).Claim(); (c.State != supervise.StateReady && c.State != supervise.StateIdle) || c.LastStartFailure != "" {
			t.Fatalf("premise: the tester is %s with start failure %q, want ready with the start failure cleared", c.State, c.LastStartFailure)
		}
		started := slices.ContainsFunc(sent(drain()), func(f dispatch.RoleFailure) bool {
			return strings.HasPrefix(f.ID, string(token)+":start:") && strings.Contains(f.Cause, "never scheduled")
		})
		if !started {
			t.Fatal("Dispatch took no failed start of the tester, want the one its ready cleared before the send: R50, Dispatch records failed or unproductive exits")
		}
	})
}

func TestAnArchitectsExitLeavesARequestOpenWhileAnotherRolesStepRuns(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	w := &workflowRuntime{pool: pool, records: record.NewStore(), log: quietLogger()}
	const running, admitted = "CAPTURE-701", "CAPTURE-702"
	seedSilentPhaseWorker(t, pool, running, time.Now().UTC())
	putOutboxIssue(t, pool, w.records, record.Issue{Key: admitted, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "CAPTURE", Title: admitted, Tree: admitted, Phase: phase.Admitted, Generation: 1, Status: "in_progress", Rank: "B"})
	project, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		issue  string
		awaits bool
	}{
		{running, true},
		{admitted, false},
	} {
		token, err := claim.NewToken(project, tc.issue, claim.RoleArchitect)
		if err != nil {
			t.Fatal(err)
		}
		awaits, err := w.exitAwaits(context.Background(), supervise.Claim{Token: token, Project: project, Tree: tc.issue, Issue: tc.issue, Role: claim.RoleArchitect})
		if err != nil || awaits != tc.awaits {
			t.Fatalf("the exit of %s's architect leaves a request, ask or wait open: %t (%v), want %t: v-engine-derived-architect, "+
				"an architect's exit is unproductive when it leaves no request, ask or wait", tc.issue, awaits, err, tc.awaits)
		}
	}
}

func TestTheExecutorPublishesTheSessionOfARoleOutsideLegionsSix(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	r := newRoleHoldersRig(t)
	r.seedClaim(issue, claim.RoleTester, "ses-t", supervise.StateWorking, time.Minute)
	r.seedClaim(issue, "checker", "ses-c", supervise.StateReady, time.Minute)
	r.seedClaim(issue, "linter", "ses-l", supervise.StateFailed, time.Minute)

	r.enqueue(issue)
	want := []roleHoldersPublished{{Issue: issue, Holders: []dispatch.RoleHolder{
		{Role: "checker", Session: "ses-c", Claim: heldClaim(t, issue, "checker"), WorksStep: true},
		{Role: "tester", Session: "ses-t", Claim: heldClaim(t, issue, claim.RoleTester), WorksStep: true},
	}}}
	if got := r.published(); !reflect.DeepEqual(got, want) {
		t.Fatalf("published %+v, want %+v", got, want)
	}
}

func TestTheExecutorPublishesNoSessionItsClaimDoesNotHold(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-209"
	r := newRoleHoldersRig(t)
	r.seedClaim(issue, claim.RoleTester, "ses-own", supervise.StateReady, time.Minute)
	for _, seeded := range []struct {
		role          claim.Role
		session       string
		holder        string
		held          bool
		kind, project string
	}{
		{claim.RoleReviewer, "ses-another-claims", "legion-legion-legion-299-tester", true, "session", "legion"},
		{claim.RoleImplementer, "ses-held-for-none", "", true, "session", "legion"},
		{claim.RolePlanner, "ses-held-by-no-row", "", false, "", ""},
		{claim.RoleArchitect, "ses-held-as-a-file-name", "self", true, "file-name", "legion"},
		{claim.RoleMerger, "ses-held-in-another-project", "self", true, "session", "other"},
	} {
		token, err := claim.NewToken("legion", issue, seeded.role)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at)
			values ($1, 'legion', $2, $2, $3, 1, $4, '', 'working', 0, 0, 0, 0, now())`,
			string(token), issue, string(seeded.role), seeded.session); err != nil {
			t.Fatalf("seed the %s claim: %v", seeded.role, err)
		}
		if seeded.holder == "self" {
			seeded.holder = string(token)
		}
		if seeded.held {
			if _, err := r.pool.Exec(r.ctx, `insert into claim_sessions (project, kind, name, claim) values ($3, $4, $1, $2)`,
				seeded.session, seeded.holder, seeded.project, seeded.kind); err != nil {
				t.Fatalf("hold %s for %q as %s in %s: %v", seeded.session, seeded.holder, seeded.kind, seeded.project, err)
			}
		}
	}

	r.enqueue(issue)
	want := []roleHoldersPublished{{Issue: issue, Holders: []dispatch.RoleHolder{{Role: "tester", Session: "ses-own", Claim: heldClaim(t, issue, claim.RoleTester), WorksStep: true}}}}
	if got := r.published(); !reflect.DeepEqual(got, want) {
		t.Fatalf("published %+v, want %+v: only the tester holds the session it records", got, want)
	}
}

func TestTheExecutorPublishesASessionOnlyWhileItsClaimHoldsEveryNameOfIt(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-210"
	const uuid = "9d0c8b7a-6e5f-4a3b-8c2d-1e0f9a8b7c6d"
	r := newRoleHoldersRig(t)
	for _, seeded := range []struct {
		role    claim.Role
		session string
		file    string
		skip    supervise.HoldKind
	}{
		{claim.RoleArchitect, "ses-whole", "/state/sessions/2026-11-17T00-00-00-000Z_ses-whole.jsonl", ""},
		{claim.RolePlanner, "ses-no-file-name", "/state/sessions/2026-11-17T00-00-00-000Z_ses-no-file-name.jsonl", supervise.HoldFileName},
		{claim.RoleImplementer, "ses-no-file-id", "/state/sessions/2026-11-17T00-00-00-000Z_ses-other-id.jsonl", supervise.HoldFileID},
		{claim.RoleTester, "ses-no-claude-stem", "/home/agent/.claude/projects/repo/" + uuid + ".jsonl", "stem"},
		{claim.RoleReviewer, "ses-unclean-file", "/state/sessions/ses-unclean-file.jsonl/..", ""},
	} {
		token, err := claim.NewToken("legion", issue, seeded.role)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := r.pool.Exec(r.ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file,
			state, launch_failures, prompt_failures, prompt_retires, uncertain_streak, updated_at)
			values ($1, 'legion', $2, $2, $3, 1, $4, $5, 'working', 0, 0, 0, 0, now())`,
			string(token), issue, string(seeded.role), seeded.session, seeded.file); err != nil {
			t.Fatalf("seed the %s claim: %v", seeded.role, err)
		}
		for _, h := range supervise.RecordedHolds(seeded.session, seeded.file) {
			if h.Kind == seeded.skip || seeded.skip == "stem" && h.Name == uuid {
				continue
			}
			if _, err := r.pool.Exec(r.ctx, `insert into claim_sessions (project, kind, name, claim) values ('legion', $1, $2, $3)`,
				string(h.Kind), h.Name, string(token)); err != nil {
				t.Fatalf("hold %s %s for the %s claim: %v", h.Kind, h.Name, seeded.role, err)
			}
		}
	}

	r.enqueue(issue)
	want := []roleHoldersPublished{{Issue: issue, Holders: []dispatch.RoleHolder{{Role: "architect", Session: "ses-whole", Claim: heldClaim(t, issue, claim.RoleArchitect), WorksStep: true}}}}
	if got := r.published(); !reflect.DeepEqual(got, want) {
		t.Fatalf("published %+v, want %+v: only the architect holds every name of the session it records", got, want)
	}
}

func TestTheReadysQueueOfTheRolePublicationKeepsOneRowAnIssue(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	w := &workflowRuntime{pool: pool, records: record.NewStore(), dispatchProject: gatePublishProject, log: quietLogger()}
	woke := recordWakes(w, record.LaneKey{Issue: "LEGION-208", Lane: record.LaneOf(record.OutboxKindRoleHoldersPublish)})[0]
	tester := supervise.Claim{Token: "legion-legion-legion-208-tester", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleTester}
	for range 2 {
		if err := w.roleHoldersChanged(context.Background(), tester); err != nil {
			t.Fatalf("the ready's queue of the role-holder publication: %v", err)
		}
	}
	if issues, rows := queuedRoleHolders(t, pool); rows != 1 || issues[0] != "LEGION-208" {
		t.Fatalf("the outbox holds %d role-holder publications for %v, want the one of LEGION-208", rows, issues)
	}
	if woke() == 0 {
		t.Fatalf("the board lane of LEGION-208 was not woken, want it woken on commit: the ready route queues through workflowRuntime.enqueueRoleHolders, which wakes the lane")
	}
}

func TestTheReadyOfAClaimOfAnotherProjectsIssueQueuesNoRolePublication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := isolatedOutboxPool(t)
	var logs syncBuffer
	w := &workflowRuntime{pool: pool, records: record.NewStore(), dispatchProject: gatePublishProject, log: jsonLogger(&logs)}
	const theirs = "OTHERPROJECT-9"
	if _, err := pool.Exec(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token, lease_until)
		values ($1, $2, jsonb_build_object('issue', $2::text), 0, now() + interval '1 minute', '', 'otherproject-lease', now() + interval '5 minutes')`,
		string(record.OutboxKindRoleHoldersPublish), theirs); err != nil {
		t.Fatalf("queue the other project's daemon's publication of %s: %v", theirs, err)
	}
	held := func() string {
		t.Helper()
		var row string
		if err := pool.QueryRow(ctx, `select string_agg(concat_ws(' ', id, next_at, attempts, lease_token, lease_until), '; ')
			from outbox where kind = $1 and issue = $2`, string(record.OutboxKindRoleHoldersPublish), theirs).Scan(&row); err != nil {
			t.Fatalf("read the publication rows of %s: %v", theirs, err)
		}
		return row
	}
	before := held()
	spawn := supervise.Claim{Token: "legion-legion-otherproject-9-architect", Project: "legion", Tree: theirs, Issue: theirs, Role: claim.RoleArchitect}
	if err := w.roleHoldersChanged(ctx, spawn); err != nil {
		t.Fatalf("the ready of the spawn of %s: %v", theirs, err)
	}
	if after := held(); after != before {
		t.Errorf("after the ready of the spawn of %s its publication rows are %q, want the other project's daemon's row as it stood, %q", theirs, after, before)
	}
	if strings.Contains(logs.String(), `"level":"WARN"`) {
		t.Errorf("the ready of the spawn of %s logged a warning, want none on this ordinary path; the log:\n%s", theirs, logs.String())
	}
	tester := supervise.Claim{Token: "legion-legion-legion-208-tester", Project: "legion", Tree: "LEGION-208", Issue: "LEGION-208", Role: claim.RoleTester}
	if err := w.roleHoldersChanged(ctx, tester); err != nil {
		t.Fatalf("the ready of the tester of LEGION-208: %v", err)
	}
	if issues, _ := queuedRoleHolders(t, pool); !slices.Equal(issues, []string{"LEGION-208", theirs}) {
		t.Fatalf("the outbox holds the role-holder publications of %v, want LEGION-208's, which the tester's ready queued, and the other project's daemon's", issues)
	}
}

func TestBootQueuesEveryRecentIssue(t *testing.T) {
	t.Parallel()
	r := newRoleHoldersRig(t)
	for _, issue := range []struct {
		key    string
		linger any
	}{{"LEGION-2", nil}, {"LEGION-3", nil}, {"LEGION-6", r.clock().Add(time.Hour)}} {
		if _, err := r.pool.Exec(r.ctx, `insert into issues
			(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, linger_until)
			values ($1, $1, $2, 'done', 'done', 0, 'done', $1, 0, $3)`, issue.key, gatePublishProject, issue.linger); err != nil {
			t.Fatal(err)
		}
	}
	r.seedClaim("LEGION-1", claim.RoleTester, "ses-1", supervise.StateIdle, 30*24*time.Hour)
	r.seedClaim("LEGION-2", claim.RoleTester, "ses-2", supervise.StateQueued, 24*time.Hour)
	r.seedClaim("LEGION-6", claim.RoleTester, "ses-6", supervise.StateQueued, 24*time.Hour)
	r.seedClaim("LEGION-3", claim.RoleTester, "ses-3", supervise.StateQueued, 10*24*time.Hour)
	r.seedClaim("OTHER-1", claim.RoleTester, "ses-4", supervise.StateReady, time.Minute)
	r.seedClaim("LEGIONX-1", claim.RoleTester, "ses-5", supervise.StateReady, time.Minute)
	r.seedClaim("LEGION-40", claim.RoleArchitect, "ses-ended", supervise.StateQueued, 30*24*time.Hour)
	var over int
	if err := r.pool.QueryRow(r.ctx, `select count(*) from claims where over and issue = any($1)`,
		[]string{"LEGION-2", "LEGION-3", "LEGION-6"}).Scan(&over); err != nil || over != 3 {
		t.Fatalf("the seeded claims of the three done issues are over: %d of 3 (%v)", over, err)
	}
	want := []string{"LEGION-1", "LEGION-40", "LEGION-6"}
	slices.Sort(want)
	w := &workflowRuntime{pool: r.pool, records: r.records, dispatchProject: gatePublishProject, log: quietLogger()}

	if err := w.queueRoleHoldersPublish(r.ctx); err != nil {
		t.Fatalf("the boot's queue of the role-holder publications: %v", err)
	}
	issues, _ := queuedRoleHolders(t, r.pool)
	if slices.Sort(issues); !slices.Equal(issues, want) {
		t.Fatalf("the boot queued %v, want %v", issues, want)
	}
	if err := w.queueRoleHoldersPublish(r.ctx); err != nil {
		t.Fatalf("the second boot's queue: %v", err)
	}
	if issues, rows := queuedRoleHolders(t, r.pool); rows != len(want) {
		t.Fatalf("after a second boot the outbox holds %v, want the same %d rows", issues, len(want))
	}
}

const heldRoleIssue = "LEGION-330"

type heldRoleRig struct {
	*roleHoldersRig
	st    *store.Store
	token claim.Token
}

func newHeldRoleRig(t *testing.T) *heldRoleRig {
	t.Helper()
	r := &heldRoleRig{roleHoldersRig: newRoleHoldersRig(t)}
	r.st = outboxTreeStore(t, r.pool)
	r.st.PublishRoleHolders(nil)
	token, err := claim.NewToken("legion", heldRoleIssue, claim.RoleArchitect)
	if err != nil {
		t.Fatalf("the token of %s's architect: %v", heldRoleIssue, err)
	}
	r.token = token
	for _, session := range []string{"ses-1", "ses-2"} {
		if _, err := r.pool.Exec(r.ctx, `insert into claim_sessions (project, kind, name, claim) values ('legion', 'session', $1, $2)`,
			session, string(token)); err != nil {
			t.Fatalf("hold %s for %s: %v", session, token, err)
		}
	}
	return r
}

func (r *heldRoleRig) step(name string, state supervise.ClaimState, session string, moves bool, architect string) {
	r.t.Helper()
	if _, err := r.st.PutClaim(r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: heldRoleIssue, Issue: heldRoleIssue,
		Role: claim.RoleArchitect, Generation: 1, State: state, Session: session}); err != nil {
		r.t.Fatalf("%s: write the claim: %v", name, err)
	}
	if _, rows := queuedRoleHolders(r.t, r.pool); (rows == 1) != moves {
		r.t.Errorf("%s queued %d role-holder publications, want a publication queued: %t", name, rows, moves)
	}
	if !moves {
		r.enqueue(heldRoleIssue)
	}
	want := []roleHoldersPublished{{Issue: heldRoleIssue, Holders: []dispatch.RoleHolder{}}}
	if architect != "" {
		want[0].Holders = []dispatch.RoleHolder{{Role: "architect", Session: architect, Claim: string(r.token), WorksStep: true}}
	}
	if got := r.published(); !reflect.DeepEqual(got, want) {
		r.t.Errorf("%s: Dispatch was sent %+v, want %+v", name, got, want)
	}
}

func TestASessionEndKeepsItsClaimsRole(t *testing.T) {
	t.Parallel()
	r := newHeldRoleRig(t)
	r.step("the registration", supervise.StateRegistered, "ses-1", true, "ses-1")
	r.step("a turn's end", supervise.StateIdle, "ses-1", false, "ses-1")
	r.step("the daemon's end of the session", supervise.StateQueued, "ses-1", false, "ses-1")
	r.step("the launch of the next start", supervise.StateLaunching, "ses-1", false, "ses-1")
	r.step("the started agent's hello", supervise.StateShimConnected, "ses-1", false, "ses-1")
	r.step("the started agent's registration", supervise.StateRegistered, "ses-1", false, "ses-1")
}

func TestTheWorkflowsBootQueuesTheRolePublicationOfALiveClaim(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	seedSilentPhaseWorker(t, pool, "CAPTURE-701", time.Now().UTC())
	if issues, rows := queuedRoleHolders(t, pool); rows != 0 {
		t.Fatalf("control: the seed left role-holder publications for %v, want none, so only the boot can queue one", issues)
	}
	bootedTickWorkflow(t, pool)
	if issues, rows := queuedRoleHolders(t, pool); rows != 1 || issues[0] != "CAPTURE-701" {
		t.Fatalf("after the boot the outbox holds role-holder publications for %v, want the one of CAPTURE-701, whose implementer runs", issues)
	}
}

func TestARepairedEndIsPublishedWhenItsWriteLands(t *testing.T) {
	t.Parallel()
	for _, end := range []struct {
		state supervise.ClaimState
		event func(claim.Token) supervise.Event
	}{
		{supervise.StateQueued, func(token claim.Token) supervise.Event {
			return supervise.RequestStop{Claim: token, By: supervise.AskedByOperator}
		}},
		{supervise.StateQueued, func(token claim.Token) supervise.Event {
			return supervise.RequestEnd{Claim: token}
		}},
	} {
		t.Run(string(end.state), func(t *testing.T) {
			rig := newOwedWriteRig(t, unmeasuredClaimWrite, owedRole{claim.RoleTester, supervise.StateIdle})
			rig.st.PublishRoleHolders(nil)
			client := &roleHoldersDispatch{}
			lane := &outbox{pool: rig.pool, records: record.NewStore(), dispatch: client, dispatchProject: gatePublishProject,
				now: func() time.Time { return time.Now().UTC() }, log: quietLogger(), owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: func() time.Time { return time.Now().UTC() }}
			published := func() []roleHoldersPublished {
				t.Helper()
				if drained, _ := lane.drain(rig.ctx, "", []record.OutboxKind{record.OutboxKindRoleHoldersPublish}); !drained {
					t.Fatal("the role-holders lane did not drain")
				}
				return client.taken()
			}
			booted := &workflowRuntime{pool: rig.pool, records: record.NewStore(), dispatchProject: gatePublishProject, log: quietLogger()}
			if err := booted.queueRoleHoldersPublish(rig.ctx); err != nil {
				t.Fatalf("the boot's queue of the role-holder publications: %v", err)
			}
			live := []roleHoldersPublished{{Issue: owedIssue, Holders: []dispatch.RoleHolder{{Role: "tester", Session: "ses_tester", Claim: string(rig.token(claim.RoleTester)), WorksStep: true}}}}
			if got := published(); !reflect.DeepEqual(got, live) {
				t.Fatalf("the booted tester published %+v, want %+v", got, live)
			}

			rig.refuse(claim.RoleTester, brokenConnection())
			if err := rig.handle(claim.RoleTester, end.event(rig.token(claim.RoleTester))); err == nil {
				t.Fatal("the end whose claim write the store refused returned no error")
			}
			if held, stored := rig.held(claim.RoleTester), rig.stored(claim.RoleTester); held != end.state || stored != supervise.StateIdle {
				t.Fatalf("control: after the refused end memory holds %s and the row %s, want %s over the idle row", held, stored, end.state)
			}
			if issues, rows := queuedRoleHolders(t, rig.pool); rows != 0 {
				t.Fatalf("the refused end queued role-holder publications for %v, want none while the row is live", issues)
			}

			rig.answers()
			if err := rig.handle(claim.RoleTester, rig.nudge(claim.RoleTester)); err != nil {
				t.Fatalf("the decision after the database answered again = %v, want none", err)
			}
			if stored := rig.stored(claim.RoleTester); stored != end.state {
				t.Fatalf("the repair left the row %s, want %s", stored, end.state)
			}
			if end.state == supervise.StateQueued {
				if got := published(); len(got) != 0 {
					t.Fatalf("after the repair of the end the lane published %+v, want nothing: the queued tester still holds its role", got)
				}
				if err := store.Transact(rig.ctx, rig.pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := store.EnqueueRoleHolders(ctx, tx, gatePublishProject, owedIssue, time.Now().UTC())
					return err
				}); err != nil {
					t.Fatalf("queue a publication of %s: %v", owedIssue, err)
				}
				if got := published(); !reflect.DeepEqual(got, live) {
					t.Fatalf("a publication after the end published %+v, want %+v: the queued tester holds its role", got, live)
				}
				return
			}
			ended := []roleHoldersPublished{{Issue: owedIssue, Holders: []dispatch.RoleHolder{}}}
			if got := published(); !reflect.DeepEqual(got, ended) {
				t.Fatalf("after the repair landed the lane published %+v, want %+v: the stopped tester holds no role", got, ended)
			}
		})
	}
}

func TestRoleHoldersExecutorRetriesARefusal(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	r := newRoleHoldersRig(t)
	logs := &syncBuffer{}
	r.runner.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.seedClaim(issue, claim.RoleTester, "ses-1", supervise.StateWorking, time.Minute)
	r.client.answers = []error{
		fmt.Errorf("publish the role holders of %s: %w", issue, errors.New("Dispatch is down")),
		&dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE", Message: "no route for PUT /api/v2/issues/" + issue + "/role-holder-session-set"},
		&dispatch.Error{Status: http.StatusNotFound, Code: "NOT_FOUND", Message: "not found"},
		&dispatch.Error{Status: http.StatusInternalServerError, Code: "INTERNAL", Message: "internal server error"},
		&dispatch.Error{Status: http.StatusBadRequest, Message: "<html>400 Bad Request</html>"},
		&dispatch.Error{Status: http.StatusBadRequest, Code: "INVALID_ROLE_HOLDER", Message: "the session of tester is not a session id."},
		&dispatch.Error{Status: http.StatusNotFound, Code: dispatch.IssueNotFound, Message: "no issue " + issue},
	}
	r.enqueue(issue)

	sent := roleHoldersPublished{Issue: issue, Holders: []dispatch.RoleHolder{{Role: "tester", Session: "ses-1", Claim: heldClaim(t, issue, claim.RoleTester), WorksStep: true}}}
	for _, step := range []struct {
		what    string
		rows    int
		after   time.Duration
		requeue bool
	}{
		{what: "a Dispatch that is down", rows: 1},
		{what: "the router's 404 NO_ROUTE of a Dispatch with no such route", rows: 1, after: time.Minute},
		{what: "a handler's 404 NOT_FOUND for a row it did not find", rows: 1, after: time.Minute},
		{what: "a 500", rows: 1, after: time.Minute},
		{what: "a 400 with no code, from whatever stands in front of Dispatch", rows: 1, after: time.Minute},
		{what: "the 400 that refuses the set", rows: 0, after: time.Minute},
		{what: "the 404 that names the issue as unknown, on the row the next ready queued", rows: 0, requeue: true},
		{what: "a publication Dispatch takes, on the row the next end queued", rows: 0, requeue: true},
	} {
		r.ahead += step.after
		if step.requeue {
			r.enqueue(issue)
		}
		if got := r.published(); !reflect.DeepEqual(got, []roleHoldersPublished{sent}) {
			t.Fatalf("after %s, published %+v, want %+v", step.what, got, sent)
		}
		if rows := outboxRows(t, r.pool); rows != step.rows {
			t.Fatalf("after %s the outbox holds %d rows, want %d", step.what, rows, step.rows)
		}
	}
	if answers := len(r.client.answers); answers != 0 {
		t.Fatalf("%d of the answers were never given, so the rows never met them", answers)
	}

	var refused, failed, waited []string
	for _, line := range strings.Split(logs.String(), "\n") {
		if strings.Contains(line, "role-holders publish refused by Dispatch") {
			refused = append(refused, line)
		}
		if strings.Contains(line, `msg="outbox row failed"`) {
			failed = append(failed, line)
		}
		if strings.Contains(line, `msg="outbox row waits"`) {
			waited = append(waited, line)
		}
	}
	if len(failed) != 4 {
		t.Errorf("logged %d failed rows, want the four retried failures:\n%s", len(failed), logs.String())
	}
	if len(waited) != 1 || !strings.Contains(waited[0], "no route for PUT") {
		t.Errorf("logged the waits %q, want one, the router's 404:\n%s", waited, logs.String())
	}
	if len(refused) != 2 {
		t.Fatalf("logged %d refusals, want the 400 and the ISSUE_NOT_FOUND once each:\n%s", len(refused), logs.String())
	}
	if line := refused[0]; !strings.Contains(line, "level=ERROR") || !strings.Contains(line, "issue="+issue) || !strings.Contains(line, "code=INVALID_ROLE_HOLDER") {
		t.Errorf("the 400's line is %q, want one ERROR that names the issue and Dispatch's code", line)
	}
	if line := refused[1]; !strings.Contains(line, "level=WARN") || !strings.Contains(line, "code="+dispatch.IssueNotFound) {
		t.Errorf("the ISSUE_NOT_FOUND line is %q, want a WARN that names the code", line)
	}
}

func TestARoleHoldersPublicationWaitsForADispatchThatHasNoRouteForIt(t *testing.T) {
	t.Parallel()
	const issue = "LEGION-208"
	r := newRoleHoldersRig(t)
	logs := &syncBuffer{}
	r.runner.log = slog.New(slog.NewTextHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	r.seedClaim(issue, claim.RoleTester, "ses-1", supervise.StateWorking, time.Minute)

	var mu sync.Mutex
	routed, asked := false, 0
	var landed [][]dispatch.RoleHolder
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		asked++
		w.Header().Set("Content-Type", "application/json")
		if !routed || req.Method != http.MethodPut || req.URL.Path != "/api/v2/issues/"+issue+"/role-holder-session-set" {
			w.WriteHeader(http.StatusNotFound)
			_ = json.NewEncoder(w).Encode(map[string]string{
				"code": "NO_ROUTE", "error": "no route for " + req.Method + " " + req.URL.Path, "hint": "GET /api/v2 lists every route",
			})
			return
		}
		var body struct {
			Holders []dispatch.RoleHolder `json:"holders"`
		}
		if err := json.NewDecoder(req.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		landed = append(landed, body.Holders)
		_ = json.NewEncoder(w).Encode(map[string]any{"issue": issue, "holders": body.Holders})
	}))
	t.Cleanup(server.Close)
	r.runner.dispatch = dispatch.New(server.URL, api.DaemonAPIVersion(), dispatch.BearerTransport("agent-token", nil))
	run := func() {
		t.Helper()
		if drained, _ := r.runner.drain(r.ctx, "", []record.OutboxKind{record.OutboxKindRoleHoldersPublish}); !drained {
			t.Fatal("the role-holders lane did not drain")
		}
	}
	r.enqueue(issue)

	const tries = waitWarnAttempts + 1
	for try := 1; try <= tries; try++ {
		run()
		var attempts int
		var nextAt time.Time
		if err := r.pool.QueryRow(r.ctx, `select attempts, next_at from outbox where kind = $1 and issue = $2`,
			string(record.OutboxKindRoleHoldersPublish), issue).Scan(&attempts, &nextAt); err != nil {
			t.Fatalf("after try %d, read the row: %v", try, err)
		}
		if attempts != try || !nextAt.After(r.clock()) {
			t.Fatalf("after try %d the row has %d attempts and runs next at %s, want %d attempts and a run after %s", try, attempts, nextAt, try, r.clock())
		}
		mu.Lock()
		reached := asked
		mu.Unlock()
		if reached != try {
			t.Fatalf("after try %d the stand-in was asked %d times, want once a try", try, reached)
		}
		r.ahead += 2 * time.Minute
	}

	mu.Lock()
	routed = true
	mu.Unlock()
	run()
	if want := [][]dispatch.RoleHolder{{{Role: "tester", Session: "ses-1", Claim: heldClaim(t, issue, claim.RoleTester), WorksStep: true}}}; !reflect.DeepEqual(landed, want) {
		t.Fatalf("once the route was served the stand-in took %+v, want %+v", landed, want)
	}
	if rows := outboxRows(t, r.pool); rows != 0 {
		t.Fatalf("after the publication landed the outbox holds %d rows, want none", rows)
	}

	var levels []string
	for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
		if strings.Contains(line, "level=ERROR") {
			t.Errorf("logged an ERROR line while Dispatch had no route: %s", line)
		}
		if strings.Contains(line, `msg="outbox row waits"`) {
			for _, field := range strings.Fields(line) {
				if level, ok := strings.CutPrefix(field, "level="); ok {
					levels = append(levels, level)
				}
			}
		}
	}
	want := []string{"INFO", "DEBUG", "DEBUG", "DEBUG", "DEBUG", "DEBUG", "DEBUG", "WARN"}
	if !slices.Equal(levels, want) {
		t.Fatalf("the waits logged at %v, want %v:\n%s", levels, want, logs.String())
	}
}

type roleHoldersArrival struct {
	holders []dispatch.RoleHolder
	at      time.Time
}

type heldSendDispatch struct {
	gatePublishDispatch
	release  chan struct{}
	arrived  chan roleHoldersArrival
	answered chan time.Time
	mu       sync.Mutex
	held     bool
}

func (d *heldSendDispatch) PutRoleHolders(ctx context.Context, _ string, holders []dispatch.RoleHolder, _ []dispatch.RoleFailure) error {
	arrival := roleHoldersArrival{holders: append(make([]dispatch.RoleHolder, 0, len(holders)), holders...), at: time.Now()}
	select {
	case d.arrived <- arrival:
	case <-ctx.Done():
		return ctx.Err()
	}
	d.mu.Lock()
	first := !d.held
	d.held = true
	d.mu.Unlock()
	if !first {
		return nil
	}
	select {
	case <-d.release:
	case <-ctx.Done():
		return ctx.Err()
	}
	d.answered <- time.Now()
	return nil
}

func TestARoleChangeDuringASendIsPublishedWhenTheSendEnds(t *testing.T) {
	t.Parallel()
	r := newHeldRoleRig(t)
	d := &heldSendDispatch{release: make(chan struct{}), arrived: make(chan roleHoldersArrival, 8), answered: make(chan time.Time, 1)}
	r.runner.dispatch = d
	r.st.PublishRoleHolders(func(issue string) { r.runner.wake(issue, record.OutboxKindRoleHoldersPublish) })
	ctx, cancel := context.WithCancel(r.ctx)
	ran := make(chan struct{})
	go func() {
		defer close(ran)
		r.runner.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "the outbox run to return after the cancel", ran)
	})

	write := func(what string, state supervise.ClaimState) {
		t.Helper()
		if _, err := r.st.PutClaim(r.ctx, supervise.Claim{Token: r.token, Project: "legion", Tree: heldRoleIssue, Issue: heldRoleIssue,
			Role: claim.RoleArchitect, Generation: 1, State: state, Session: "ses-1"}); err != nil {
			t.Fatalf("%s: write the claim: %v", what, err)
		}
	}
	write("the registration", supervise.StateRegistered)
	first := testwait.Receive(t, "the PUT of the registration's set", d.arrived)
	if want := []dispatch.RoleHolder{{Role: "architect", Session: "ses-1", Claim: string(r.token), WorksStep: true}}; !reflect.DeepEqual(first.holders, want) {
		t.Fatalf("the first PUT carried %+v, want %+v", first.holders, want)
	}
	write("the failure", supervise.StateFailed)
	close(d.release)
	answered := testwait.Receive(t, "the answer to the first PUT", d.answered)
	second := testwait.ReceiveWithin(t, time.Second, "the PUT of the failure's set",
		"the row waits for the lease of the first send to lapse", d.arrived)
	if len(second.holders) != 0 {
		t.Fatalf("the second PUT carried %+v, want the empty set: the architect's claim failed", second.holders)
	}
	if gap := second.at.Sub(answered); gap >= time.Second {
		t.Fatalf("the second PUT came %s after the first one answered, want less than a second", gap)
	}
	testwait.Eventually(t, "the second publication finished", func() bool {
		_, rows := queuedRoleHolders(t, r.pool)
		return rows == 0
	})
}
