package store

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/pods"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"
)

type pauseStatement struct {
	SQL  string
	Args []any
}

type pauseTracer struct {
	statements []pauseStatement
}

func (t *pauseTracer) TraceQueryStart(ctx context.Context, _ *pgx.Conn, d pgx.TraceQueryStartData) context.Context {
	if strings.Contains(d.SQL, "project_pause_pod_holds h") || (strings.Contains(d.SQL, "select 1 from project_pause_pod_holds where ") && strings.Contains(d.SQL, "select 1 from project_pauses where ")) {
		t.statements = append(t.statements, pauseStatement{d.SQL, append([]any(nil), d.Args...)})
	}
	return ctx
}
func (*pauseTracer) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

type pauseMeasurement struct {
	SQL     string          `json:"sql"`
	Args    []any           `json:"args"`
	Plan    json.RawMessage `json:"plan"`
	Buffers int64           `json:"buffers"`
	Millis  float64         `json:"milliseconds"`
}

// pauseHoldMeasurements names each statement form the pause-hold read sends,
// so the growth check and the artifact reference them by name, not position.
type pauseHoldMeasurements struct {
	Sweep          pauseMeasurement `json:"sweep"`
	Issue          pauseMeasurement `json:"issue"`
	IdleOwed       pauseMeasurement `json:"idle_owed"`
	IdleHeldOutbox pauseMeasurement `json:"idle_held_outbox"`
}

func (m pauseHoldMeasurements) each(fn func(name string, pm pauseMeasurement)) {
	fn("sweep", m.Sweep)
	fn("issue", m.Issue)
	fn("idle-owed", m.IdleOwed)
	fn("idle-held-outbox", m.IdleHeldOutbox)
}

type pausePageMeasurements struct {
	Sweep          pausePageDiagnostic `json:"sweep"`
	IdleOwed       pausePageDiagnostic `json:"idle_owed"`
	IdleHeldOutbox pausePageDiagnostic `json:"idle_held_outbox"`
	HoldProbe      pausePageDiagnostic `json:"hold_probe"`
	PauseProbe     pausePageDiagnostic `json:"pause_probe"`
}

type pausePageEvidence struct {
	Before          pausePageDiagnostic `json:"before"`
	After           pausePageDiagnostic `json:"after"`
	Deep            pausePageDiagnostic `json:"deep"`
	DeepMeasurement pauseMeasurement    `json:"deep_measurement"`
}

// growthComparison records the derived allowance for one statement form across
// two adjacent fixture sizes, so the assertion and the artifact use the same number.
type growthComparison struct {
	Name      string             `json:"name"`
	Before    pauseMeasurement   `json:"before"`
	After     pauseMeasurement   `json:"after"`
	Allowance int64              `json:"allowance"`
	Credit    int64              `json:"credit"`
	Probes    int                `json:"probes"`
	Pages     *pausePageEvidence `json:"pages,omitempty"`
}

func measurePauseStatement(t *testing.T, st *Store, q pauseStatement) pauseMeasurement {
	t.Helper()
	var raw []byte
	if err := st.Pool().QueryRow(context.Background(), "explain (analyze, buffers, format json) "+q.SQL, q.Args...).Scan(&raw); err != nil {
		t.Fatal(err)
	}
	var result []struct {
		Plan struct {
			Hit  int64 `json:"Shared Hit Blocks"`
			Read int64 `json:"Shared Read Blocks"`
		} `json:"Plan"`
		Time float64 `json:"Execution Time"`
	}
	if err := json.Unmarshal(raw, &result); err != nil || len(result) != 1 {
		t.Fatalf("invalid plan: %s: %v", raw, err)
	}
	return pauseMeasurement{q.SQL, q.Args, raw, result[0].Plan.Hit + result[0].Plan.Read, result[0].Time}
}

// The measurement captures the statement the store actually sends, including its parameters.
func TestThePausePodHoldsReadGrowsOnlyByItsProbes(t *testing.T) {
	// Not parallel: in deep mode it reads page identities from pg_buffercache, the server-wide
	// buffer pool, which other tests' traffic can evict between the probe and the reading; the
	// block totals and index levels it asserts are per connection and per database.
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_pause_measure")
	trace := &pauseTracer{}
	st := meteredStore(t, dsn, trace)
	if _, err := st.Pool().Exec(ctx, withoutAutovacuum); err != nil {
		t.Fatalf("disable autovacuum: %v", err)
	}
	// The measurement reads index levels (pageinspect) and, for the deep growth, page identities
	// (pg_buffercache, pg_visibility). Without them it has not run: it fails, naming the
	// extension, before any fixture or assertion, so a missing extension never reads as a pass.
	requiredExtensions := []string{"pageinspect"}
	if os.Getenv("LEGION_PAUSE_DEEP_GROWTH") == "1" {
		requiredExtensions = append(requiredExtensions, "pg_buffercache", "pg_visibility")
	}
	for _, extension := range requiredExtensions {
		if _, err := st.Pool().Exec(ctx, "create extension if not exists "+extension); err != nil {
			t.Fatalf("NOT RUN: the measurement needs extension %s, which this database refused: %v", extension, err)
		}
	}
	base := 1000
	var productionCounts map[string]json.RawMessage
	if raw := os.Getenv("LEGION_PAUSE_HOLD_BASE_COUNTS"); raw != "" {
		if err := json.Unmarshal([]byte(raw), &productionCounts); err != nil {
			t.Fatalf("invalid production counts: %v", err)
		}
		var source string
		if err := json.Unmarshal(productionCounts["source"], &source); err != nil || strings.TrimSpace(source) == "" {
			t.Fatal("production counts have no source")
		}
		for _, relation := range []string{"claims", "project_pauses", "project_pause_pod_holds", "pod_resumes", "outbox"} {
			var n *int
			if err := json.Unmarshal(productionCounts[relation], &n); err != nil || n == nil || *n < 0 {
				t.Fatalf("missing or invalid production count for %s", relation)
			}
			if *n > base {
				base = *n
			}
		}
		// Half the historical rows belong to the measured project; make that half at least
		// as large as each recorded relation, not merely the two projects' combined total.
		base *= 2
	}
	openRunningTree(t, st)
	p, _ := pauseLegion(t, st, pausedAt)
	for _, issue := range []string{rootIssue, "LEGION-300", "LEGION-301"} {
		if _, err := holdPod(st, p, issue, pausedAt); err != nil {
			t.Fatal(err)
		}
	}
	endPause(t, st, p.ID, pausedAt.Add(time.Minute))
	if _, err := st.Pool().Exec(ctx, `insert into issues
		(key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		values ('LEGION-301', 'LEGION-301', 'LEGION', 'held work', 'implementing', 1, 'in_progress', 'A', 1)`); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into outbox
		(kind, issue, payload, attempts, next_at, last_error, lease_token, held_by_pause)
		values ('role_message', 'LEGION-301', '{}'::jsonb, 0, $1, '', '', $2)`, pausedAt, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `update outbox set held_by_pause = null where issue = 'LEGION-301'`); err != nil {
		t.Fatal(err)
	}
	if control, held, err := st.PausePodHoldOf(ctx, "LEGION", "LEGION-301"); err != nil || !held || control.UnusedSince.IsZero() {
		t.Fatalf("the pod without held outbox work must be unused: %+v, held=%t, error=%v", control, held, err)
	}
	if _, err := st.Pool().Exec(ctx, `update outbox set held_by_pause = $1 where issue = 'LEGION-301'`, p.ID); err != nil {
		t.Fatal(err)
	}
	if _, err := st.EndPausePodHold(ctx, "LEGION", "LEGION-300", PausePodHoldResumed, pausedAt.Add(2*time.Minute)); err != nil {
		t.Fatal(err)
	}
	if _, err := st.Pool().Exec(ctx, `insert into pod_resumes
		(release_id, project, issue, role, claim, kind, at, clock_at, pause_id, first_turn_at, queued)
		values (0, 'legion', $1, 'architect', 'legion-legion-legion-208-architect', 'pause', $3, $3, $2, null, true),
			(0, 'legion', 'LEGION-300', 'tester', 'legion-legion-legion-300-tester', 'pause', $3, $3 + interval '10 minutes', $2, $3 + interval '11 minutes', false)`,
		rootIssue, p.ID, pausedAt.Add(time.Minute)); err != nil {
		t.Fatal(err)
	}
	other, _ := pauseProject(t, st, "OTHER", pausedAt)
	if _, err := holdPod(st, other, "OTHER-1", pausedAt); err != nil {
		t.Fatal(err)
	}
	endPause(t, st, other.ID, pausedAt.Add(time.Minute))
	for _, sample := range []struct {
		role  claim.Role
		state supervise.ClaimState
	}{
		{claim.RoleImplementer, supervise.StateIdle}, {claim.RoleTester, supervise.StateSuspended},
	} {
		token := claim.Token("legion-legion-legion-300-" + string(sample.role))
		c := tmuxClaim(token)
		c.Tree, c.Issue, c.Role, c.State = "LEGION-300", "LEGION-300", sample.role, sample.state
		if sample.state == supervise.StateSuspended {
			c.SuspendedBy = supervise.SuspendedByReleased
		}
		if err := st.PutClaim(ctx, c); err != nil {
			t.Fatal(err)
		}
	}
	seed := func(first, last int) {
		t.Helper()
		_, err := st.Pool().Exec(ctx, `insert into claims (token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select case when n % 2 = 0 then 'legion-legion-legion-'||n||'-implementer' else 'legion-o'||to_hex(n)||'-o'||to_hex(n)||'-'||n||'-implementer' end,
			case when n % 2 = 0 then 'legion' else 'o'||to_hex(n) end,
			case when n % 2 = 0 then 'LEGION-'||n else 'O'||upper(to_hex(n))||'-'||n end,
			case when n % 2 = 0 then 'LEGION-'||n else 'O'||upper(to_hex(n))||'-'||n end,
			'implementer', 0, 's'||n, '', 'retired', 0,0,0,0 from generate_series($1::int,$2::int) n`, first, last)
		if err != nil {
			t.Fatal(err)
		}
		for _, query := range []string{
			`insert into project_pauses (project,began_at,by_kind,reason,ended_at,ended_by_kind,ended_by_session)
			select case when n % 2 = 0 then 'LEGION' else 'O'||upper(to_hex(n)) end, $3::timestamptz - interval '2 days',
				'operator', 'measurement-'||n, case when n % 2 = 0 then $3::timestamptz - interval '1 day' end,
				case when n % 2 = 0 then 'operator' end, case when n % 2 = 0 then '' end
			from generate_series($1::int,$2::int) n`,
			`insert into project_pause_pod_holds (pause_id,project,issue,held_at,ended_at,ended_why)
			select id, project, project||'-'||substring(reason from 13), began_at, ended_at,
				case when ended_at is not null then 'resumed' end
			from project_pauses where $3::timestamptz is not null and reason in (select 'measurement-'||n from generate_series($1::int,$2::int) n)`,
			`insert into pod_resumes (release_id,project,issue,role,claim,kind,at,clock_at,pause_id,first_turn_at)
			select 0, lower(project), project||'-'||substring(reason from 13), 'implementer',
				'legion-'||lower(project)||'-'||lower(project)||'-'||substring(reason from 13)||'-implementer',
				'pause', began_at, began_at, id, began_at
			from project_pauses where $3::timestamptz is not null and reason in (select 'measurement-'||n from generate_series($1::int,$2::int) n)`,
			`insert into outbox (kind,issue,payload,attempts,next_at,last_error,lease_token,held_by_pause)
			select 'role_message', project||'-'||substring(reason from 13), '{}'::jsonb, 0, $3::timestamptz, '', '', id
			from project_pauses where reason in (select 'measurement-'||n from generate_series($1::int,$2::int) n)`,
		} {
			if _, err = st.Pool().Exec(ctx, query, first, last, pausedAt); err != nil {
				t.Fatal(err)
			}
		}
		for _, table := range []string{"claims", "project_pauses", "project_pause_pod_holds", "pod_resumes", "outbox"} {
			if _, err = st.Pool().Exec(ctx, "analyze "+table); err != nil {
				t.Fatal(err)
			}
		}
	}
	checkFixtureProjects := func() {
		t.Helper()
		var total, bad, control int64
		if err := st.Pool().QueryRow(ctx, `select count(*), count(*) filter (where project !~ $1) from project_pauses`,
			claim.ProjectKeyPattern).Scan(&total, &bad); err != nil {
			t.Fatal(err)
		}
		if err := st.Pool().QueryRow(ctx, `select count(*) from
			(select project from project_pauses union all select 'OTHER100000') p where project !~ $1`,
			claim.ProjectKeyPattern).Scan(&control); err != nil {
			t.Fatal(err)
		}
		if total == 0 || bad != 0 || control != 1 {
			t.Fatalf("fixture project-key check: rows=%d invalid=%d planted-invalid=%d", total, bad, control)
		}
	}
	seed(1000, 999+base)
	checkFixtureProjects()
	measure := func() ([]PausePodHold, []PausePodHold, pods.IdleView, pods.IdleView, pauseHoldMeasurements) {
		capture := func(name string, want []any) pauseStatement {
			t.Helper()
			statements := trace.statements
			trace.statements = nil
			if len(statements) != 1 {
				t.Fatalf("%s: captured %d statements, want exactly one", name, len(statements))
			}
			if !reflect.DeepEqual(statements[0].Args, want) {
				t.Fatalf("%s: captured args %v, want %v", name, statements[0].Args, want)
			}
			return statements[0]
		}
		trace.statements = nil
		since, now := pausedAt.Add(3*time.Minute), pausedAt.Add(time.Hour)
		sweep, err := st.PausePodHoldsSince(ctx, "LEGION", since, now, nil)
		if err != nil {
			t.Fatal(err)
		}
		sweepSQL := capture("sweep", []any{"LEGION", since, now})
		filtered, err := st.PausePodHoldsSince(ctx, "LEGION", since, now, []string{"LEGION-300"})
		if err != nil {
			t.Fatal(err)
		}
		issueSQL := capture("issue", []any{"LEGION", since, now, []string{"LEGION-300"}})
		view := idleViewOf(t, st, rootIssue)
		idleOwedSQL := capture("idle-owed", []any{"legion", rootIssue})
		heldView := idleViewOf(t, st, "LEGION-301")
		idleHeldSQL := capture("idle-held-outbox", []any{"legion", "LEGION-301"})
		captureOne := func(name string, s pauseStatement) pauseMeasurement {
			plan := measurePauseStatement(t, st, s)
			relations := make(map[string]bool)
			for _, node := range pgplan.Nodes(t, pgplan.OnePlan(t, plan.Plan)) {
				relations[node.Relation] = true
			}
			requiredRelations := []string{"claims", "project_pauses", "project_pause_pod_holds", "pod_resumes", "outbox"}
			if strings.HasPrefix(name, "idle-") {
				requiredRelations = []string{"project_pauses", "project_pause_pod_holds"}
			}
			for _, required := range requiredRelations {
				if !relations[required] {
					t.Fatalf("captured %s is not the whole pause read: plan has no %s", name, required)
				}
			}
			return plan
		}
		return sweep, filtered, view, heldView, pauseHoldMeasurements{
			Sweep:          captureOne("sweep", sweepSQL),
			Issue:          captureOne("issue", issueSQL),
			IdleOwed:       captureOne("idle-owed", idleOwedSQL),
			IdleHeldOutbox: captureOne("idle-held-outbox", idleHeldSQL),
		}
	}
	counts := func() map[string]int64 {
		t.Helper()
		result := make(map[string]int64)
		for _, relation := range []string{"claims", "project_pauses", "project_pause_pod_holds", "pod_resumes", "outbox"} {
			var n int64
			if err := st.Pool().QueryRow(ctx, "select count(*) from "+relation).Scan(&n); err != nil {
				t.Fatal(err)
			}
			result[relation] = n
		}
		return result
	}
	levels := func(m pauseHoldMeasurements) map[string]int64 {
		t.Helper()
		result := make(map[string]int64)
		m.each(func(_ string, pm pauseMeasurement) {
			for _, node := range pgplan.Nodes(t, pgplan.OnePlan(t, pm.Plan)) {
				if node.Index == "" {
					continue
				}
				if _, ok := result[node.Index]; ok {
					continue
				}
				var level int64
				if err := st.Pool().QueryRow(ctx, "select level from bt_metap($1)", node.Index).Scan(&level); err != nil {
					t.Fatalf("read index level of %s: %v", node.Index, err)
				}
				result[node.Index] = level
			}
		})
		return result
	}
	inspect := func(m pauseHoldMeasurements) pausePageMeasurements {
		t.Helper()
		var holdTID, pauseTID string
		if err := st.Pool().QueryRow(ctx, `select ctid::text from project_pause_pod_holds
			where project = 'LEGION' and issue = $1 and ended_at is null`, rootIssue).Scan(&holdTID); err != nil {
			t.Fatal(err)
		}
		if err := st.Pool().QueryRow(ctx, `select ctid::text from project_pauses where id = $1`, p.ID).Scan(&pauseTID); err != nil {
			t.Fatal(err)
		}
		holdProbe := pauseMeasurement{SQL: `select exists (select 1 from project_pause_pod_holds where
			project = upper($1) and lower(project) = $1 and issue = $2 and ended_at is null)`, Args: []any{"legion", rootIssue}}
		pauseProbe := pauseMeasurement{SQL: `select max(latest.ended_at) from project_pauses latest where
			latest.project = $1 and latest.id >= $2 and latest.ended_at is not null`, Args: []any{"LEGION", p.ID}}
		return pausePageMeasurements{
			IdleOwed:       diagnosePausePage(t, st, "project_pause_pod_holds_one_open", "project_pause_pod_holds", holdTID, m.IdleOwed),
			Sweep:          diagnosePausePage(t, st, "pauses_latest_end", "project_pauses", pauseTID, m.Sweep),
			IdleHeldOutbox: diagnosePausePage(t, st, "project_pause_pod_holds_one_open", "project_pause_pod_holds", holdTID, m.IdleHeldOutbox),
			HoldProbe:      diagnosePausePage(t, st, "project_pause_pod_holds_one_open", "project_pause_pod_holds", holdTID, holdProbe),
			PauseProbe:     diagnosePausePage(t, st, "pauses_latest_end", "project_pauses", pauseTID, pauseProbe),
		}
	}
	beforeCounts := counts()
	beforeSweep, beforeFiltered, beforeView, beforeHeld, before := measure()
	beforeLevels := levels(before)
	var beforePages, afterPages, deepPages pausePageMeasurements
	deepGrowth := os.Getenv("LEGION_PAUSE_DEEP_GROWTH") == "1"
	if deepGrowth {
		beforePages = inspect(before)
	}
	if len(beforeSweep) != 3 || len(beforeFiltered) != 1 || beforeFiltered[0].Issue != "LEGION-300" || !beforeFiltered[0].LetOut.Equal(pausedAt.Add(11*time.Minute)) {
		t.Fatalf("unexpected baseline holds: sweep=%+v filtered=%+v", beforeSweep, beforeFiltered)
	}
	foundHistorical := false
	for _, hold := range beforeSweep {
		if hold.Issue == "LEGION-300" {
			foundHistorical = true
			if !hold.LetOut.Equal(pausedAt.Add(11 * time.Minute)) {
				t.Fatalf("completed historical launch let-out = %s, want %s", hold.LetOut, pausedAt.Add(11*time.Minute))
			}
		}
	}
	if !foundHistorical {
		t.Fatal("the completed historical launch's hold was not returned")
	}
	if beforeView.Paused || !beforeView.PauseHeld {
		t.Fatalf("baseline lifecycle pause answers: paused=%t held=%t", beforeView.Paused, beforeView.PauseHeld)
	}
	if beforeHeld.Paused || !beforeHeld.PauseHeld {
		t.Fatalf("held outbox lifecycle pause answers: paused=%t held=%t", beforeHeld.Paused, beforeHeld.PauseHeld)
	}
	owed, owedHeld, err := st.PausePodHoldOf(ctx, "LEGION", rootIssue)
	if err != nil || !owedHeld || !owed.UnusedSince.IsZero() || len(owed.RolesOnly) != 1 || owed.RolesOnly[0] != claim.RoleArchitect {
		t.Fatalf("baseline pause hold answers: %+v, held=%t, error=%v", owed, owedHeld, err)
	}
	outboxHeld, held, err := st.PausePodHoldOf(ctx, "LEGION", "LEGION-301")
	if err != nil || !held || !outboxHeld.UnusedSince.IsZero() || len(outboxHeld.RolesOnly) != 0 {
		t.Fatalf("held outbox work must be the only reason the pod is used: %+v, held=%t, error=%v", outboxHeld, held, err)
	}
	seed(1000+base, 999+10*base)
	checkFixtureProjects()
	afterSweep, afterFiltered, afterView, afterHeld, after := measure()
	afterLevels := levels(after)
	afterCounts := counts()
	sameAnswers := func(aSweep, aFiltered, bSweep, bFiltered []PausePodHold, aView, aHeld, bView, bHeld pods.IdleView) bool {
		sameIdle := func(a, b pods.IdleView) bool {
			return a.Paused == b.Paused && a.PauseHeld == b.PauseHeld
		}
		return reflect.DeepEqual(aSweep, bSweep) && reflect.DeepEqual(aFiltered, bFiltered) &&
			sameIdle(aView, bView) && sameIdle(aHeld, bHeld)
	}
	if !sameAnswers(beforeSweep, beforeFiltered, afterSweep, afterFiltered, beforeView, beforeHeld, afterView, afterHeld) {
		t.Fatal("irrelevant history changed the hold or idle pause answers")
	}
	// Compare adjacent sizes through one struct, with the derived allowance stored once.
	type compEntry struct {
		name   string
		before pauseMeasurement
		after  pauseMeasurement
		probes int
	}
	compEntries := func(b, a pauseHoldMeasurements, sweepLen, filteredLen int) []compEntry {
		return []compEntry{
			{"sweep", b.Sweep, a.Sweep, sweepLen},
			{"issue", b.Issue, a.Issue, filteredLen},
			{"idle-owed", b.IdleOwed, a.IdleOwed, 1},
			{"idle-held-outbox", b.IdleHeldOutbox, a.IdleHeldOutbox, 1},
		}
	}
	deriveAllowance := func(e compEntry, bLevels, aLevels map[string]int64) int64 {
		var allowance int64
		for _, node := range pgplan.Nodes(t, pgplan.OnePlan(t, e.before.Plan)) {
			if node.Index == "" {
				continue
			}
			growth := aLevels[node.Index] - bLevels[node.Index]
			if growth > 0 {
				allowance += min(int64(node.IndexSearches), int64(e.probes)) * growth
			}
		}
		return allowance
	}
	firstStep := compEntries(before, after, len(beforeSweep), len(beforeFiltered))
	var deep pauseHoldMeasurements
	var deepLevels, deepCounts map[string]int64
	var secondStep []compEntry
	if deepGrowth {
		afterPages = inspect(after)
		seed(1000+10*base, 999+100*base)
		checkFixtureProjects()
		deepSweep, deepFiltered, deepView, deepHeld, measurements := measure()
		deep, deepLevels, deepCounts = measurements, levels(measurements), counts()
		if !sameAnswers(afterSweep, afterFiltered, deepSweep, deepFiltered, afterView, afterHeld, deepView, deepHeld) {
			t.Fatal("the second growth changed the relevant answers")
		}
		secondStep = compEntries(after, deep, len(afterSweep), len(afterFiltered))
		deepPages = inspect(deep)
	}
	evidence := map[string]pausePageEvidence{}
	if deepGrowth {
		evidence["sweep"] = pausePageEvidence{beforePages.Sweep, afterPages.Sweep, deepPages.Sweep, deep.Sweep}
		evidence["idle-owed"] = pausePageEvidence{beforePages.IdleOwed, afterPages.IdleOwed, deepPages.IdleOwed, deep.IdleOwed}
		evidence["idle-held-outbox"] = pausePageEvidence{beforePages.IdleHeldOutbox, afterPages.IdleHeldOutbox, deepPages.IdleHeldOutbox, deep.IdleHeldOutbox}
	}
	compare := func(entries []compEntry, bLevels, aLevels map[string]int64, pages map[string]pausePageEvidence) []growthComparison {
		results := make([]growthComparison, 0, len(entries))
		for _, e := range entries {
			result := growthComparison{Name: e.name, Before: e.before, After: e.after, Allowance: deriveAllowance(e, bLevels, aLevels), Probes: e.probes}
			if page, ok := pages[e.name]; ok {
				result.Pages = &page
				matches := func(probe, measurement pauseMeasurement) bool {
					return probe.SQL == measurement.SQL && reflect.DeepEqual(probe.Args, measurement.Args) && probe.Buffers == measurement.Buffers
				}
				if !matches(page.Before.Probe, e.before) || !matches(page.After.Probe, e.after) || !matches(page.Deep.Probe, page.DeepMeasurement) {
					t.Errorf("%s: page evidence does not match its captured statement", e.name)
					results = append(results, result)
					continue
				}
				index := page.Before.Index
				result.Credit = visibilityGrowthCredit(t, page.Before, page.After, page.Deep, bLevels[index], aLevels[index])
			}
			t.Logf("%s: %d blocks %.3f ms to %d blocks %.3f ms; index allowance %d; visibility-map credit %d",
				result.Name, result.Before.Buffers, result.Before.Millis, result.After.Buffers, result.After.Millis, result.Allowance, result.Credit)
			if result.After.Buffers > result.Before.Buffers+result.Allowance+result.Credit {
				t.Errorf("%s read grew from %d to %d shared blocks, index allowance %d, identified map blocks %d",
					result.Name, result.Before.Buffers, result.After.Buffers, result.Allowance, result.Credit)
			}
			results = append(results, result)
		}
		return results
	}
	comparisons := compare(firstStep, beforeLevels, afterLevels, evidence)
	deepComparisons := compare(secondStep, afterLevels, deepLevels, nil)
	if dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); dir != "" {
		var version string
		if err := st.Pool().QueryRow(ctx, "show server_version").Scan(&version); err != nil {
			t.Fatal(err)
		}
		// The comparison records are the same values used by the assertions.
		data, err := json.MarshalIndent(map[string]any{
			"before": before, "after": after, "comparisons": comparisons,
			"before_counts": beforeCounts, "after_counts": afterCounts,
			"before_levels": beforeLevels, "after_levels": afterLevels,
			"postgres_version":  version,
			"production_counts": productionCounts,
			"before_holds":      beforeSweep, "after_holds": afterSweep,
			"before_issue_holds": beforeFiltered, "after_issue_holds": afterFiltered,
			"before_idle": beforeView, "after_idle": afterView,
			"before_held_idle": beforeHeld, "after_held_idle": afterHeld,
			"before_pages": beforePages, "after_pages": afterPages, "deep_pages": deepPages,
			"deep": deep, "deep_counts": deepCounts, "deep_levels": deepLevels,
			"deep_comparisons": deepComparisons,
		}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pause-hold-measure.json"), data, 0644); err != nil {
			t.Fatal(fmt.Errorf("write measurement: %w", err))
		}
	}
}
