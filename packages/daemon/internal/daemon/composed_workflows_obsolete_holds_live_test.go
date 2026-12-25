//go:build e2e

package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgconn"

	"github.com/sjawhar/legion/daemon/internal/claim"
	composed "github.com/sjawhar/legion/daemon/internal/core/daemon"
	coreworkflow "github.com/sjawhar/legion/daemon/internal/core/workflow"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var obsoleteHoldsForms = []string{"failed", "escalated", "paused-failed", "children-retro", "children-merge", "agent-wait",
	"textless-behind", "textless-level", "review-handoff-undecided", "review-handoff-approved", "review-handoff-stale-approval"}

type obsoleteHoldsPins struct {
	Predecessor string `json:"predecessor"`
	Migration   int    `json:"migration"`
}

func readObsoleteHoldsJSON(t *testing.T, path string, into any) {
	t.Helper()
	body, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("obsolete-holds read required input %q: %v", path, err)
	}
	if err := json.Unmarshal(body, into); err != nil {
		t.Fatalf("obsolete-holds invalid JSON in %q: %v", path, err)
	}
}

func assertObsoleteHoldsTerminalStart(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, previousFence string) {
	t.Helper()
	var at, phase, state, wait, fence string
	var held bool
	if err := pool.QueryRow(t.Context(), `select coalesce(i.children_wait_start, ''), i.phase, p.state, p.step_wait,
		coalesce(i.children_waited_at::text, ''),
		exists (select 1 from core_live_obligations l where l.core = 'workflow' and l.issue = i.key and l.kind = 'start'
			and l.episode = p.agent_wait_effect and l.subject like i.key || '/' || p.task || '/%/agent-wait')
		from issues i join plan_tasks p on (p.issue, p.generation) = (i.key, i.generation)
		where i.key = $1 and i.generation = $2 and p.task = $3 and p.running_kind = $4 and p.position = $5`,
		f.Issue, f.Generation, f.Task, f.Kind, f.Place).Scan(&at, &phase, &state, &wait, &fence, &held); err != nil {
		t.Fatalf("obsolete-holds terminal place is not at its original task and generation: %v", err)
	}
	if at != "" || phase != f.HeldFrom || state != "running" || wait != "agent" || !held || fence != previousFence {
		t.Fatalf("obsolete-holds terminal place did not get its ordinary start: wait on the children %q, phase %q, state %q, wait %q, held start %t, fence changed %t",
			at, phase, state, wait, held, fence != previousFence)
	}
	if countObsoleteHoldsTerminalRuns(t, pool, f) != 0 || len(obsoleteHoldsStarts(t, pool, f.Issue, f.Task)) != 0 {
		t.Fatal("obsolete-holds terminal place started before the daemon booted")
	}
}

func countObsoleteHoldsTerminalRuns(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from step_starts
		where issue = $1 and generation = $2 and task = $3 and kind = $4 and place = $5`,
		f.Issue, f.Generation, f.Task, f.Kind, f.Place).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func observeObsoleteHoldsTerminalStart(t *testing.T, r *stepRecordsRig, board *scratchDispatch, f obsoleteHoldsFixture) int {
	t.Helper()
	child := scratchIssueOf(t, board.base, f.Child)
	if child.Key != f.Child || child.Status == "done" {
		t.Fatal("obsolete-holds child control requires the writer's still-open child")
	}
	pool := r.st.Pool()
	testwait.Eventually(t, "the original terminal place to start with its child still open", func() bool {
		return countObsoleteHoldsTerminalRuns(t, pool, f) == 1
	})
	var starts int
	var at string
	if err := pool.QueryRow(t.Context(), `select s.starts, coalesce(i.children_wait_start, '') from step_starts s
		join issues i on (i.key, i.generation) = (s.issue, s.generation)
		where s.issue = $1 and s.generation = $2 and s.task = $3 and s.kind = $4 and s.place = $5`,
		f.Issue, f.Generation, f.Task, f.Kind, f.Place).Scan(&starts, &at); err != nil || starts != 1 || at != "" {
		t.Fatalf("obsolete-holds terminal place did not start once with no wait on the children: %v", err)
	}
	if child := scratchIssueOf(t, board.base, f.Child); child.Status == "done" {
		t.Fatal("obsolete-holds child closed before the terminal place started, so the start proves nothing about the wait")
	}
	return starts
}

func assertObsoleteHoldsClaimExists(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) {
	t.Helper()
	var found bool
	if err := pool.QueryRow(t.Context(), `select exists(select 1 from claims where token = $1 and issue = $2)`, f.Entry.Claim, f.Issue).Scan(&found); err != nil {
		t.Fatal(err)
	}
	if !found {
		t.Fatalf("obsolete-holds lost the writer's claim for %s/%s", f.Issue, f.Task)
	}
}

func obsoleteHoldsStarts(t *testing.T, pool *store.Pool, issue, task string) []record.SuperviseRequest {
	t.Helper()
	rows, err := pool.Query(t.Context(), `select payload from outbox where issue = $1 and kind = 'supervise'
		and payload->>'op' = 'start' and payload->>'planTask' = $2 order by id`, issue, task)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var starts []record.SuperviseRequest
	for rows.Next() {
		var start record.SuperviseRequest
		if err := rows.Scan(&start); err != nil {
			t.Fatal(err)
		}
		starts = append(starts, start)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return starts
}

func plantObsoleteHoldsStart(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) {
	t.Helper()
	const match = ` where issue = $1 and kind = 'supervise' and payload->>'op' = 'start' and payload->>'planTask' = $2`
	var tag pgconn.CommandTag
	var err error
	switch os.Getenv("LEGION_E2E_COMPOSED_HOLDS_CONTROL") {
	case "duplicate-holds-start":
		tag, err = pool.Exec(t.Context(), `insert into outbox (issue, kind, payload) select issue, kind, payload from outbox`+match, f.Issue, f.Task)
	case "fresh-holds-entry":
		tag, err = pool.Exec(t.Context(), `update outbox set payload = jsonb_set(payload, '{entry}', to_jsonb($3::bigint))`+match, f.Issue, f.Task, f.Entry.Entry+1)
	default:
		return
	}
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("obsolete-holds start plant did not affect exactly one start: %v", err)
	}
}

func assertObsoleteHoldsGivenAndServed(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, when string) {
	t.Helper()
	var given, served int64
	if err := pool.QueryRow(t.Context(), `select given_entry, served_entry from claims where token = $1`,
		f.Entry.Claim).Scan(&given, &served); err != nil || given != f.GivenEntry || served != f.ServedEntry {
		t.Fatalf("obsolete-holds %s given/served counters %s are %d/%d, want %d/%d: %v", f.Form, when, given, served, f.GivenEntry, f.ServedEntry, err)
	}
}

func assertObsoleteHoldsDeferredEntry(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) int64 {
	t.Helper()
	if starts := obsoleteHoldsStarts(t, pool, f.Issue, f.Task); len(starts) != 0 {
		t.Fatalf("obsolete-holds %s produced %d starts before the ordinary daemon could decide what to deliver", f.Form, len(starts))
	}
	subject := obsoleteHoldsSubject(f)
	var n int
	var episode int64
	if err := pool.QueryRow(t.Context(), `select count(*), coalesce(min(episode),0) from core_live_obligations
		where core = 'workflow' and project = $1 and issue = $2 and generation = $3 and kind = 'step' and subject = $4`,
		f.Project, f.Issue, f.Generation, subject).Scan(&n, &episode); err != nil || n != 1 || episode <= 0 {
		t.Fatalf("obsolete-holds textless saved entry has %d open obligations, want one: %v", n, err)
	}
	assertObsoleteHoldsEpisode(t, pool, f, subject, episode)
	return episode
}

func assertObsoleteHoldsPausedOrQueued(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, episode int64) {
	t.Helper()
	if obsoleteHoldsReview(f.Form) {
		assertObsoleteHoldsGivenAndServed(t, pool, f, "before delivery")
		assertObsoleteHoldsNoReviewDebt(t, pool, f)
		return
	}
	if episode == 0 {
		assertObsoleteHoldsStart(t, pool, f, obsoleteHoldsStarts(t, pool, f.Issue, f.Task))
		return
	}
	assertObsoleteHoldsGivenAndServed(t, pool, f, "before delivery")
	if got := assertObsoleteHoldsDeferredEntry(t, pool, f); got != episode {
		t.Fatalf("obsolete-holds %s reissued the debt as episode %d, want original %d", f.Form, got, episode)
	}
}

func assertObsoleteHoldsNoReviewDebt(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) {
	t.Helper()
	if starts := obsoleteHoldsStarts(t, pool, f.Issue, f.Task); len(starts) != 0 {
		t.Fatalf("obsolete-holds %s produced %d starts for a reviewer whose handoff stands", f.Form, len(starts))
	}
	var obligations, points int
	if err := pool.QueryRow(t.Context(), `select (select count(*) from core_live_obligations
			where core = 'workflow' and project = $1 and issue = $2 and generation = $3 and kind = 'step' and subject = $4),
		(select count(*) from outbox where kind = 'core_point' and issue = $2
			and payload->'obligation'->>'subject' = $4)`,
		f.Project, f.Issue, f.Generation, obsoleteHoldsSubject(f)).Scan(&obligations, &points); err != nil || obligations != 0 || points != 0 {
		t.Fatalf("obsolete-holds %s staged %d obligations and %d points for a reviewer whose handoff stands, want none: %v", f.Form, obligations, points, err)
	}
}

func obsoleteHoldsSubject(f obsoleteHoldsFixture) string {
	e := f.Entry
	return fmt.Sprintf("%s/%s/%d/%s/%d", f.Issue, f.Task, e.Place, e.Role, e.Entry)
}

func assertObsoleteHoldsStart(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, starts []record.SuperviseRequest) {
	t.Helper()
	if len(starts) != 1 {
		t.Fatalf("obsolete-holds durable start: %s/%s has %d ordinary starts before the daemon boots, want one", f.Issue, f.Task, len(starts))
	}
	s, e := starts[0], f.Entry
	token := s.Claim
	if token == "" {
		project, _ := claim.ProjectToken(f.Project)
		var err error
		token, err = claim.NewToken(project, f.Issue, s.Role)
		if err != nil {
			t.Fatal(err)
		}
	}
	subject := obsoleteHoldsSubject(f)
	if token != e.Claim || s.Generation != f.Generation || s.Tree != f.Tree || s.Role != e.Role || s.Entry != e.Entry || s.Task == "" ||
		s.Obligation == nil || s.Obligation.Kind != "step" || s.Obligation.Subject != subject || s.OwedEffect <= 0 ||
		s.Obligation.Episode != s.OwedEffect || s.ObligationGeneration != f.Generation {
		t.Fatal("obsolete-holds durable start does not name the original claim, task, place, role and entry")
	}
	assertObsoleteHoldsEpisode(t, pool, f, subject, s.OwedEffect)
}

func assertObsoleteHoldsEpisode(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture, subject string, episode int64) {
	t.Helper()
	e := f.Entry
	var state composed.WorkflowState
	var effect composed.WorkflowEffect
	var projections, points int
	if err := pool.QueryRow(t.Context(), `select
		(select state from core_obligation_tables where core = 'workflow' and project = $1),
		(select effect from core_effects where core = 'workflow' and subject = $2 and id = $5),
		(select count(*) from core_live_obligations where core = 'workflow' and project = $1 and issue = $2
		 and generation = $3 and kind = 'step' and subject = $4 and episode = $5),
		(select count(*) from outbox where issue = $2 and kind = 'core_point'
		 and payload @> jsonb_build_object('obligation', jsonb_build_object('kind', 'step', 'subject', $4::text, 'episode', $5::bigint)))`,
		f.Project, f.Issue, f.Generation, subject, episode).Scan(&state, &effect, &projections, &points); err != nil {
		t.Fatalf("obsolete-holds durable start has no open table and kept effect: %v", err)
	}
	opened := 0
	for _, row := range state.Table.Entries {
		if row.ID.Kind == "step" && row.ID.Subject == subject && row.ID.Episode == episode {
			opened++
		}
	}
	if opened != 1 || projections != 1 || points != 3 || effect.Part != composed.PartWorkflow || effect.Issue != f.Issue ||
		int64(effect.Workflow.ID) != episode || effect.Workflow.Kind != coreworkflow.EffectOweEntry ||
		effect.Workflow.Owe.Task != f.Task || effect.Workflow.Owe.Role != string(e.Role) ||
		effect.Workflow.Owe.Entry != e.Entry || int(effect.Workflow.Owe.Place) != e.Place || effect.Workflow.Owe.Claim != string(e.Claim) {
		t.Fatalf("obsolete-holds durable start needs one exact table entry, one projection, one kept owe-entry effect and three points; got %d/%d/%d", opened, projections, points)
	}
}

func assertObsoleteHoldsWait(t *testing.T, pool *store.Pool, f obsoleteHoldsFixture) {
	t.Helper()
	var wait string
	var mark int64
	var entries int
	if err := pool.QueryRow(t.Context(), `select step_wait, agent_wait_effect, (select count(*) from step_starts s
		where s.issue = p.issue and s.generation = p.generation and s.task = p.task)
		from plan_tasks p where issue = $1 and generation = $2 and task = $3`, f.Issue, f.Generation, f.Task).Scan(&wait, &mark, &entries); err != nil {
		t.Fatalf("obsolete-holds legitimate wait read: %v", err)
	}
	if wait != "agent" || mark != f.AgentWait || entries != 0 || len(obsoleteHoldsStarts(t, pool, f.Issue, f.Task)) != 0 {
		t.Fatal("obsolete-holds legitimate wait started or changed while its agent remained occupied")
	}
}

func obsoleteHoldsFactCount(t *testing.T, pool *store.Pool) int {
	t.Helper()
	var n int
	if err := pool.QueryRow(t.Context(), `select count(*) from processed_events where source = 'api'`).Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

func (r *stepRecordsRig) workerForObsoleteHoldsClaim(e obsoleteHoldsEntry) *stepClaimant {
	t := r.t
	t.Helper()
	r.awaitLaunch(e.Claim)
	launch := lastLaunch(t, r.rt, e.Claim)
	if launch.ResumeSessionFile != sessionFile(e.Session) {
		t.Fatalf("obsolete-holds launch for %s did not resume its original session", e.Claim)
	}
	r.built.mu.Lock()
	address := r.built.address
	r.built.mu.Unlock()
	c := &stepClaimant{r: r, token: e.Claim, tree: launch.Tree, issue: r.key, role: e.Role,
		session: e.Session, model: launch.Model, setModel: launch.Model, bootToken: launch.BootToken,
		sh: dialCountingShim(t, address, launch.BootToken), prompts: make(chan shimwire.Prompt, 8)}
	c.secret = c.register(launch.BootToken)
	sh, d := c.sh, r.d
	sh.serve(func() { c.serve(sh, d) })
	c.ready(launch.Generation)
	r.claims[e.Claim] = c
	return c
}

func obsoleteHoldsIncarnation(t *testing.T, pool *store.Pool, token claim.Token) string {
	t.Helper()
	var incarnation string
	if err := pool.QueryRow(t.Context(), `select coalesce(locator->>'incarnation', '') from claims where token = $1`,
		token).Scan(&incarnation); err != nil || incarnation == "" {
		t.Fatalf("obsolete-holds busy agent %s records no process of the writer's: %v", token, err)
	}
	return incarnation
}

func endObsoleteHoldsWriterTurn(t *testing.T, r *stepRecordsRig, token claim.Token, incarnation string) {
	t.Helper()
	c := r.d.claim(token)
	if c.State != string(supervise.StateWorking) || c.Locator == nil || c.Locator.Incarnation != incarnation {
		t.Fatalf("obsolete-holds busy agent %s after boot: state %s, process %+v; want it working on the writer's process %s",
			token, c.State, c.Locator, incarnation)
	}
	r.rt.Emit(runtime.Observation{Locator: *c.Locator, Kind: runtime.Gone, At: time.Now()})
}

func observeObsoleteHoldsLaunch(t *testing.T, r *stepRecordsRig, f obsoleteHoldsFixture, replay *finishFailure, episode int64) int {
	t.Helper()
	worker := r.workerForObsoleteHoldsClaim(f.Entry)
	prompt := worker.take()
	if obsoleteHoldsTextless(f.Form) && !strings.Contains(prompt.Message, "Resume the existing phase work.") {
		t.Fatal("obsolete-holds did not render the ordinary resume instruction for the textless tester")
	}
	delivery := obsoleteHoldsDelivery(t, r.st.Pool(), f.Entry.Claim)
	if delivery.Task != f.Task || delivery.Entry != f.Entry.Entry || delivery.Generation != f.Generation {
		t.Fatal("obsolete-holds confirmed delivery did not name the original entry and task")
	}
	if episode > 0 {
		pool := r.st.Pool()
		testwait.Eventually(t, "the ordinary delivery to finish the exact saved episode", func() bool {
			return coreKeySpent(t, pool, f.Issue, fmt.Sprintf("delivered:%d", episode))
		})
		delivered := f
		delivered.GivenEntry = f.Entry.Entry
		assertObsoleteHoldsGivenAndServed(t, pool, delivered, "after delivery")
	}
	got := readObsoleteHoldsEntry(t, r.st.Pool(), f.Issue, f.Task)
	if lost := lostObsoleteHoldsEntry(t, r.st.Pool(), r.logs, f, got); lost != "" || got.Session != f.Entry.Session {
		t.Fatalf("obsolete-holds launched work does not have the writer's entry, branch, task, claim and session: stored %+v, now %+v: %s", f.Entry, got, lost)
	}
	if replay != nil {
		pool, ctx := r.st.Pool(), t.Context()
		testwait.Eventually(t, "obsolete-holds start's first finish to fail", func() bool { return replay.count() == 1 })
		tag, err := pool.Exec(ctx, `update outbox set lease_until = now() - interval '1 minute' where id = $1 and lease_token is not null`, replay.row)
		if err != nil || tag.RowsAffected() != 1 {
			t.Fatalf("obsolete-holds could not expire the unfinished start's lease: %v", err)
		}
		testwait.Eventually(t, "obsolete-holds leased start to finish after replay", func() bool {
			var present bool
			if err := pool.QueryRow(ctx, `select exists(select 1 from outbox where id = $1)`, replay.row).Scan(&present); err != nil {
				t.Fatal(err)
			}
			return !present
		})
		if got := readObsoleteHoldsDelivery(t, pool, f.Entry.Claim); got != delivery {
			t.Fatal("obsolete-holds lease replay changed the confirmed delivery")
		}
		composedCapture(t, "obsolete-holds-lease-replay.json", map[string]any{"row": replay.row, "delivery_id": delivery.ID, "failed_finishes": replay.count()})
	}
	r.d.stop()
	if os.Getenv("LEGION_E2E_COMPOSED_HOLDS_CONTROL") == "repeat-holds-launch" && f.Form == "failed" {
		replayLaunches(t, r.rt, launchesSince(r.rt, f.Entry.Claim, 0))
	}
	n := len(launchesSince(r.rt, f.Entry.Claim, 0))
	if n == 0 {
		t.Fatalf("obsolete-holds runtime record holds no launch of %s, want one", f.Entry.Claim)
	}
	if n != 1 {
		t.Fatalf("obsolete-holds duplicate launch: %s launched %d times, want one", f.Entry.Claim, n)
	}
	return n
}

type obsoleteHoldsDeliveryState struct {
	ID         string
	Task       string
	Entry      int64
	Generation uint64
	Confirmed  bool
}

func readObsoleteHoldsDelivery(t *testing.T, pool *store.Pool, token claim.Token) (d obsoleteHoldsDeliveryState) {
	t.Helper()
	if err := pool.QueryRow(t.Context(), `select delivery_id, plan_task, entry, generation, confirmed_at is not null
		from pending_task_deliveries where claim_token = $1`, token).Scan(&d.ID, &d.Task, &d.Entry, &d.Generation, &d.Confirmed); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		t.Fatalf("obsolete-holds read delivery on %s: %v", token, err)
	}
	return d
}

func obsoleteHoldsDelivery(t *testing.T, pool *store.Pool, token claim.Token) obsoleteHoldsDeliveryState {
	t.Helper()
	return testwait.Until(t, "obsolete-holds confirmed delivery", func() (obsoleteHoldsDeliveryState, bool) {
		d := readObsoleteHoldsDelivery(t, pool, token)
		return d, d.ID != "" && d.Confirmed
	})
}

func runObsoleteHoldsPredecessor(t *testing.T, role, test string, env []string, log string, refused func() string) {
	t.Helper()
	prefix := "LEGION_E2E_COMPOSED_" + role
	driver, root := os.Getenv(prefix+"_DRIVER"), os.Getenv(prefix+"_ROOT")
	if !filepath.IsAbs(driver) || !filepath.IsAbs(root) {
		t.Fatalf("obsolete-holds lacks the archived %s daemon driver and source", role)
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	var refusal string
	watched := make(chan struct{})
	go func() {
		defer close(watched)
		if refused == nil {
			return
		}
		tick := time.NewTicker(time.Second)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
			}
			if refusal = refused(); refusal != "" {
				cancel()
				return
			}
		}
	}()
	cmd := exec.CommandContext(ctx, driver, "-test.run", "^"+test+"$", "-test.count=1", "-test.v")
	cmd.Dir = root
	cmd.Env = append(os.Environ(), testbuild.RootEnv+"="+root, testbuild.PrebuiltEnv+"="+filepath.Join(filepath.Dir(driver), "bin"))
	cmd.Env = append(cmd.Env, env...)
	out, err := cmd.CombinedOutput()
	cancel()
	<-watched
	var redact []string
	for _, v := range env {
		key, value, _ := strings.Cut(v, "=")
		switch key {
		case "LEGION_E2E_COMPOSED_TRANSFER_DAEMON", "LEGION_E2E_COMPOSED_TRANSFER_DISPATCH", "LEGION_E2E_COMPOSED_WAY_BACK_BEARER":
			if value != "" {
				redact = append(redact, value, "<private fixture input>")
			}
		}
	}
	composedCapture(t, log, string(out), redact...)
	if refusal != "" {
		t.Fatalf("obsolete-holds %s driver of %s was ended on the refusal its daemon got: %s; see %s", role, test, refusal, log)
	}
	if err != nil || !strings.Contains(string(out), "--- PASS: "+test+" (") {
		t.Fatalf("obsolete-holds %s driver did not pass %s: %v; see %s", role, test, err, log)
	}
}

func obsoleteHoldsExecutableDigest(t *testing.T, executable string) string {
	t.Helper()
	out, err := exec.CommandContext(t.Context(), "sha256sum", executable).Output()
	if err != nil {
		t.Fatalf("obsolete-holds read loaded executable digest: %v", err)
	}
	digest, _, ok := strings.Cut(string(out), " ")
	if !ok || len(digest) != 64 {
		t.Fatal("obsolete-holds executable has no digest")
	}
	return digest
}
