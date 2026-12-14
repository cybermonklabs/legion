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
	ctx := context.Background()
	dsn := migratedStoreTemplate.Clone(t, "legion_pause_measure")
	trace := &pauseTracer{}
	st := meteredStore(t, dsn, trace)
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
	if control := idleViewOf(t, st, "LEGION-301"); !control.PauseUnused {
		t.Fatalf("the pod without held outbox work must be unused: %+v", control)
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
	measure := func() ([]PausePodHold, []PausePodHold, pods.IdleView, pods.IdleView, []pauseMeasurement) {
		trace.statements = nil
		sweep, err := st.PausePodHoldsSince(ctx, "LEGION", pausedAt.Add(3*time.Minute), pausedAt.Add(time.Hour), nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		filtered, err := st.PausePodHoldsSince(ctx, "LEGION", pausedAt.Add(3*time.Minute), pausedAt.Add(time.Hour), nil, []string{"LEGION-300"})
		if err != nil {
			t.Fatal(err)
		}
		view := idleViewOf(t, st, rootIssue)
		heldView := idleViewOf(t, st, "LEGION-301")
		statements := append([]pauseStatement(nil), trace.statements...)
		if len(statements) != 4 {
			t.Fatalf("captured %d statements, want sweep, issue and both idle pause cases", len(statements))
		}
		plans := make([]pauseMeasurement, 0, len(statements))
		for i, statement := range statements {
			plan := measurePauseStatement(t, st, statement)
			relations := make(map[string]bool)
			for _, node := range pgplan.Nodes(t, pgplan.OnePlan(t, plan.Plan)) {
				relations[node.Relation] = true
			}
			for _, required := range []string{"claims", "project_pauses", "project_pause_pod_holds", "pod_resumes", "outbox"} {
				if !relations[required] {
					t.Fatalf("captured statement %d is not the whole pause read: plan has no %s", i, required)
				}
			}
			plans = append(plans, plan)
		}
		return sweep, filtered, view, heldView, plans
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
	if _, err := st.Pool().Exec(ctx, "create extension if not exists pageinspect"); err != nil {
		t.Fatal(err)
	}
	levels := func(measurements []pauseMeasurement) map[string]int64 {
		t.Helper()
		result := make(map[string]int64)
		for _, measurement := range measurements {
			for _, node := range pgplan.Nodes(t, pgplan.OnePlan(t, measurement.Plan)) {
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
		}
		return result
	}
	inspect := func(measurements []pauseMeasurement) []pausePageDiagnostic {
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
		return []pausePageDiagnostic{
			diagnosePausePage(t, st, "project_pause_pod_holds_one_open", "project_pause_pod_holds", holdTID, measurements[2]),
			diagnosePausePage(t, st, "pauses_latest_end", "project_pauses", pauseTID, measurements[0]),
			diagnosePausePage(t, st, "project_pause_pod_holds_one_open", "project_pause_pod_holds", holdTID, measurements[3]),
			diagnosePausePage(t, st, "project_pause_pod_holds_one_open", "project_pause_pod_holds", holdTID, holdProbe),
			diagnosePausePage(t, st, "pauses_latest_end", "project_pauses", pauseTID, pauseProbe),
		}
	}
	beforeCounts := counts()
	beforeSweep, beforeFiltered, beforeView, beforeHeld, before := measure()
	beforeLevels := levels(before)
	var beforePages, afterPages, deepPages []pausePageDiagnostic
	if os.Getenv("LEGION_PAUSE_DEEP_GROWTH") == "1" {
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
	if beforeView.Paused || !beforeView.PauseHeld || beforeView.PauseUnused || len(beforeView.PauseRolesOnly) != 1 || string(beforeView.PauseRolesOnly[0]) != "architect" {
		t.Fatalf("baseline idle pause answers: paused=%t held=%t unused=%t roles=%v", beforeView.Paused, beforeView.PauseHeld, beforeView.PauseUnused, beforeView.PauseRolesOnly)
	}
	if beforeHeld.Paused || !beforeHeld.PauseHeld || beforeHeld.PauseUnused || len(beforeHeld.PauseRolesOnly) != 0 {
		t.Fatalf("held outbox work must be the only reason the pod is used: paused=%t held=%t unused=%t roles=%v", beforeHeld.Paused, beforeHeld.PauseHeld, beforeHeld.PauseUnused, beforeHeld.PauseRolesOnly)
	}
	// Control: add only retired claims to the measured issue, not irrelevant history.
	if _, err := st.Pool().Exec(ctx, `insert into claims
		(token, project, tree, issue, role, generation, session, session_file, state, launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		select 'legion-legion-legion-' || n || '-implementer', 'legion', $1, $1,
			'implementer', 0, 'control' || n, '', 'retired', 0, 0, 0, 0
		from generate_series($2::int, $3::int) n`, rootIssue, 1000+base, 999+10*base); err != nil {
		t.Fatal(err)
	}
	checkFixtureProjects()
	afterSweep, afterFiltered, afterView, afterHeld, after := measure()
	afterLevels := levels(after)
	afterCounts := counts()
	if !reflect.DeepEqual(beforeSweep, afterSweep) || !reflect.DeepEqual(beforeFiltered, afterFiltered) ||
		beforeView.Paused != afterView.Paused || beforeView.PauseHeld != afterView.PauseHeld ||
		beforeView.PauseUnused != afterView.PauseUnused || !reflect.DeepEqual(beforeView.PauseRolesOnly, afterView.PauseRolesOnly) ||
		beforeHeld.Paused != afterHeld.Paused || beforeHeld.PauseHeld != afterHeld.PauseHeld ||
		beforeHeld.PauseUnused != afterHeld.PauseUnused || !reflect.DeepEqual(beforeHeld.PauseRolesOnly, afterHeld.PauseRolesOnly) {
		t.Fatal("irrelevant history changed the hold or idle pause answers")
	}
	allowances := make([]int64, 4)
	for i, name := range []string{"sweep", "issue", "idle-owed", "idle-held-outbox"} {
		for _, node := range pgplan.Nodes(t, pgplan.OnePlan(t, before[i].Plan)) {
			if node.Index == "" {
				continue
			}
			growth := afterLevels[node.Index] - beforeLevels[node.Index]
			if growth > 0 {
				probes := min(int64(node.IndexSearches), int64([]int{len(beforeSweep), len(beforeFiltered), 1, 1}[i]))
				allowances[i] += probes * growth
			}
		}
		t.Logf("%s: before %d blocks %.3f ms; after %d blocks %.3f ms; allowance %d", name, before[i].Buffers, before[i].Millis, after[i].Buffers, after[i].Millis, allowances[i])
	}
	var deep []pauseMeasurement
	var deepLevels, deepCounts map[string]int64
	var deepAllowances []int64
	if os.Getenv("LEGION_PAUSE_DEEP_GROWTH") == "1" {
		afterPages = inspect(after)
		seed(1000+10*base, 999+100*base)
		checkFixtureProjects()
		deepSweep, deepFiltered, deepView, deepHeld, measurements := measure()
		deep, deepLevels, deepCounts = measurements, levels(measurements), counts()
		if !reflect.DeepEqual(afterSweep, deepSweep) || !reflect.DeepEqual(afterFiltered, deepFiltered) ||
			afterView.Paused != deepView.Paused || afterView.PauseHeld != deepView.PauseHeld ||
			afterView.PauseUnused != deepView.PauseUnused || !reflect.DeepEqual(afterView.PauseRolesOnly, deepView.PauseRolesOnly) ||
			afterHeld.Paused != deepHeld.Paused || afterHeld.PauseHeld != deepHeld.PauseHeld ||
			afterHeld.PauseUnused != deepHeld.PauseUnused || !reflect.DeepEqual(afterHeld.PauseRolesOnly, deepHeld.PauseRolesOnly) {
			t.Fatal("the second growth changed the relevant answers")
		}
		deepAllowances = make([]int64, 4)
		for i, name := range []string{"sweep", "issue", "idle-owed", "idle-held-outbox"} {
			for _, node := range pgplan.Nodes(t, pgplan.OnePlan(t, after[i].Plan)) {
				if node.Index == "" {
					continue
				}
				growth := deepLevels[node.Index] - afterLevels[node.Index]
				if growth > 0 {
					deepAllowances[i] += min(int64(node.IndexSearches), int64([]int{len(afterSweep), len(afterFiltered), 1, 1}[i])) * growth
				}
			}
			t.Logf("second growth %s: %d to %d blocks; index-height allowance %d", name, after[i].Buffers, deep[i].Buffers, deepAllowances[i])
			if deep[i].Buffers > after[i].Buffers+deepAllowances[i] {
				t.Errorf("%s second growth exceeded the index-height allowance", name)
			}
		}
		deepPages = inspect(deep)
	}
	credits := make([]int64, 4)
	if len(deepPages) != 0 {
		for _, pair := range []struct{ statement, page int }{{0, 1}, {2, 0}, {3, 2}} {
			if beforePages[pair.page].Probe.Buffers != before[pair.statement].Buffers ||
				afterPages[pair.page].Probe.Buffers != after[pair.statement].Buffers ||
				deepPages[pair.page].Probe.Buffers != deep[pair.statement].Buffers {
				continue
			}
			index := beforePages[pair.page].Index
			credits[pair.statement] = visibilityGrowthCredit(t, beforePages[pair.page], afterPages[pair.page], deepPages[pair.page], beforeLevels[index], afterLevels[index])
		}
	}
	for i, name := range []string{"sweep", "issue", "idle-owed", "idle-held-outbox"} {
		t.Logf("%s: visibility-map block credit %d", name, credits[i])
		if after[i].Buffers > before[i].Buffers+allowances[i]+credits[i] {
			t.Errorf("%s read grew from %d to %d shared blocks, index allowance %d, identified map blocks %d",
				name, before[i].Buffers, after[i].Buffers, allowances[i], credits[i])
		}
	}
	if dir := os.Getenv("LEGION_GO_JOB_ARTIFACTS"); dir != "" {
		var version string
		if err := st.Pool().QueryRow(ctx, "show server_version").Scan(&version); err != nil {
			t.Fatal(err)
		}
		data, err := json.MarshalIndent(map[string]any{"before": before, "after": after, "before_counts": beforeCounts, "after_counts": afterCounts, "before_levels": beforeLevels, "after_levels": afterLevels, "allowances": allowances, "visibility_credits": credits, "postgres_version": version, "production_counts": productionCounts, "before_holds": beforeSweep, "after_holds": afterSweep, "before_issue_holds": beforeFiltered, "after_issue_holds": afterFiltered, "before_idle": beforeView, "after_idle": afterView, "before_held_idle": beforeHeld, "after_held_idle": afterHeld, "before_pages": beforePages, "after_pages": afterPages, "deep_pages": deepPages, "deep": deep, "deep_counts": deepCounts, "deep_levels": deepLevels, "deep_allowances": deepAllowances}, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, "pause-hold-measure.json"), data, 0644); err != nil {
			t.Fatal(fmt.Errorf("write measurement: %w", err))
		}
	}
}
