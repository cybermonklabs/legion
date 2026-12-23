package record

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/testpg/pgplan"

	"github.com/jackc/pgx/v5/pgxpool"
)

// outboxProductionProfile is supplied only to the production-sized measurement. Its two exact
// count reads and the estimates are kept in the measurement log, not baked into the fixture.
type outboxProductionProfile struct {
	Shape          string            `json:"shape"`
	Query          string            `json:"query"`
	CountSource    string            `json:"count_source"`
	EstimateSource string            `json:"estimate_source"`
	Infra          outboxExactCounts `json:"infra"`
	Linux          outboxExactCounts `json:"linux"`
}

type outboxExactCounts struct {
	At         string `json:"at"`
	Outbox     int    `json:"outbox"`
	Claims     int    `json:"claims"`
	Issues     int    `json:"issues"`
	LiveClaims int    `json:"claims_not_retired"`
	Resumes    int    `json:"pod_resumes"`
	Pauses     int    `json:"project_pauses"`
	Slots      int    `json:"slots"`
	Deliveries int    `json:"pending_task_deliveries"`
	Releases   int    `json:"issue_releases"`
	// The plan relations a queued start's fence reads (queuedStartStandsSQL): the plan tasks of the
	// project's issues, their steps and the runs started at those steps.
	PlanTasks  int `json:"plan_tasks"`
	PlanSteps  int `json:"plan_steps"`
	StepStarts int `json:"step_starts"`
}

func readOutboxProductionProfile(t testing.TB) *outboxProductionProfile {
	t.Helper()
	raw := os.Getenv("LEGION_OUTBOX_PRODUCTION_PROFILE")
	if raw == "" {
		if os.Getenv("LEGION_OUTBOX_REQUIRE_PRODUCTION") == "1" {
			t.Fatal("production evidence requires the exact count profile, query and transaction times")
		}
		return nil
	}
	var profile outboxProductionProfile
	decoder := json.NewDecoder(strings.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&profile); err != nil {
		t.Fatalf("decode production profile: %v", err)
	}
	if profile.Query != "SELECT * FROM public.legion_read_counts() ORDER BY relation_name;" || profile.CountSource == "" || profile.EstimateSource == "" {
		t.Fatal("production profile needs the exact count query and both sources")
	}
	if profile.Shape != "infra" && profile.Shape != "linux" {
		t.Fatal("production profile shape must be infra or linux")
	}
	for _, read := range []outboxExactCounts{profile.Infra, profile.Linux} {
		if _, err := time.Parse(time.RFC3339Nano, read.At); err != nil {
			t.Fatalf("production count transaction time %q: %v", read.At, err)
		}
		if read.Outbox < 3 || read.Claims <= 0 || read.Issues <= read.Slots || read.LiveClaims < 0 || read.LiveClaims > read.Claims || read.Resumes < 0 || read.Pauses < 1 {
			t.Fatalf("invalid production counts: %+v", read)
		}
		if read.Slots < 2 || read.Deliveries <= 0 || read.Releases <= 0 {
			t.Fatal("production profile needs positive estimates for slots, pending deliveries and issue releases")
		}
		// A profile read before queued starts were fenced on the plan holds no plan counts, and
		// its plans would be sized on empty plan relations, so it is refused rather than read.
		if read.PlanTasks <= 0 || read.PlanSteps < read.PlanTasks || read.StepStarts <= 0 {
			t.Fatal("production profile needs positive counts of plan tasks, plan steps (at least one a task) and step starts")
		}
	}
	t.Logf("production profile: %s", raw)
	return &profile
}

func (p *outboxProductionProfile) selected() outboxExactCounts {
	if p.Shape == "infra" {
		return p.Infra
	}
	return p.Linux
}

// seed adds the production-shaped rows of every other relation. outboxRows is the fixture's outbox,
// growth times the exact production count; the other relations stay at their production counts.
// The plan tasks spread over the project's issues as its claims do, each issue with a plan, the
// steps over the tasks and the started runs over the steps, each run ended.
func (p *outboxProductionProfile) seed(ctx context.Context, db *pgxpool.Pool, project string, outboxRows, growth int) error {
	size := p.selected()
	if growth < 1 || outboxRows != size.Outbox*growth {
		return fmt.Errorf("fixture outbox %d differs from %d times the exact production count %d", outboxRows, growth, size.Outbox)
	}
	if size.Issues <= size.Slots || size.Deliveries > size.LiveClaims || size.Claims > 6*(size.Issues-2) ||
		size.PlanSteps < size.PlanTasks {
		return fmt.Errorf("production profile cannot construct the requested linked fixture: %+v", size)
	}
	queries := []struct {
		sql  string
		args []any
	}{
		{`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 select $2 || '-' || (100000 + i), $2 || '-' || (100000 + i), $2, 'fixture', 'implementing', 1,
		        'in_progress', lpad(i::text, 8, '0'), 0 from generate_series(1, $1::int) i`, []any{size.Issues - 2, project}},
		{`insert into slots (issue, index, admitted_at)
		 select key, row_number() over (order by key) + 2, now() from issues
		 where key not in ($2 || '-100', $2 || '-101') order by key limit $1`, []any{size.Slots - 2, project}},
		{`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		 select 'legion-' || lower($4) || '-' || lower(issue) || '-' || role,
		        lower($4), issue, issue, role, 1, '', '',
		        case when i * $2::int / $1::int > (i - 1) * $2::int / $1::int then 'idle' else 'retired' end,
		        0, 0, 0, 0
		 from (select i, $4 || '-' || (100001 + (i - 1) % $3::int) as issue,
		              (array['architect','planner','implementer','tester','reviewer','merger'])[((i - 1) / $3::int) + 1] as role
		       from generate_series(1, $1::int) i) fixture`, []any{size.Claims, size.LiveClaims, size.Issues - 2, project}},
		{`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at)
		 select token, 'fixture-' || token, 'fixture', now() from claims where state <> 'retired' order by token limit $1`, []any{size.Deliveries}},
		{`insert into pod_resumes (release_id, project, issue, role, claim, kind, at, closed_at)
		 with numbered as (select project, issue, role, token, row_number() over (order by token) as rn from claims)
		 select 0, c.project, c.issue, c.role, c.token, 'checks', now() - interval '1 day', now()
		 from generate_series(1, $1::int) i join numbered c on c.rn = ((i - 1) % $2::int) + 1`, []any{size.Resumes, size.Claims}},
		{`insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
		 select $2, now() - interval '1 day', 'operator', 'fixture', now(), 'operator', ''
		 from generate_series(1, $1::int) i`, []any{size.Pauses - 1, project}},
		{`insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row)
		 select lower($2), $2 || '-' || (100000 + i), 1, 1, 0, 'implementer', 1, 1 from generate_series(1, $1::int) i`,
			[]any{size.Releases, project}},
		{`insert into issue_plans (issue, generation, version, source, artifact_id, given_by, given_at)
		 select distinct $3 || '-' || (100001 + (i - 1) % $2::int), 1, 1, 'owner', 'doc-fixture',
		        'legion-' || lower($3) || '-' || lower($3) || '-' || (100001 + (i - 1) % $2::int) || '-architect', now()
		 from generate_series(1, $1::int) i`, []any{size.PlanTasks, size.Issues - 2, project}},
		{`insert into plan_tasks (issue, generation, task, plan_version, block_text, state)
		 select $3 || '-' || (100001 + (i - 1) % $2::int), 1, 't' || ((i - 1) / $2::int + 1), 1, 'fixture', 'waiting'
		 from generate_series(1, $1::int) i`, []any{size.PlanTasks, size.Issues - 2, project}},
		{`insert into plan_steps (issue, generation, task, position, role, type, agent)
		 with numbered as (select issue, task, row_number() over (order by issue, task) as rn from plan_tasks)
		 select t.issue, 1, t.task, (j - 1) / $2::int + 1, 'implementer', 'implementation', 'implementer'
		 from generate_series(1, $1::int) j join numbered t on t.rn = (j - 1) % $2::int + 1`,
			[]any{size.PlanSteps, size.PlanTasks}},
		{`insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at, run, record, entry, branch, role)
		 with numbered as (select issue, task, position, row_number() over (order by issue, task, position) as rn from plan_steps)
		 select s.issue, 1, s.task, 'step', s.position, (k - 1) / $2::int + 1,
		        'legion-' || lower($3) || '-' || lower(s.issue) || '-implementer', now() - interval '1 day', 'ended',
		        jsonb_build_object('task', s.task, 'kind', 'step', 'step', s.position, 'generation', 1), 0,
		        'legion/' || s.issue, step_run_role(s.issue, 1, s.task, 'step', s.position)
		 from generate_series(1, $1::int) k join numbered s on s.rn = (k - 1) % $2::int + 1`,
			[]any{size.StepStarts, size.PlanSteps, project}},
	}
	for _, q := range queries {
		if _, err := db.Exec(ctx, q.sql, q.args...); err != nil {
			return fmt.Errorf("seed production-shaped fixture: %w", err)
		}
	}
	var actual, active int
	if err := db.QueryRow(ctx, "select count(*), count(*) filter (where state <> 'retired') from claims").Scan(&actual, &active); err != nil {
		return err
	}
	if actual != size.Claims || active != size.LiveClaims {
		return fmt.Errorf("fixture claims=%d live=%d, want %d and %d", actual, active, size.Claims, size.LiveClaims)
	}
	return nil
}

// requirePlanCensus refuses an unseen relation rather than silently sizing only the tables known
// before this run. The input's outbox count is exact; the three small-table sizes are estimates.
func (p *outboxProductionProfile) requirePlanCensus(t testing.TB, capture *outboxPlanCapture) {
	t.Helper()
	selected := p.selected()
	targets := map[string]int{
		"outbox":                  selected.Outbox,
		"claims":                  selected.Claims,
		"issues":                  selected.Issues,
		"pod_resumes":             selected.Resumes,
		"project_pauses":          selected.Pauses,
		"slots":                   selected.Slots,
		"pending_task_deliveries": selected.Deliveries,
		"issue_releases":          selected.Releases,
		"plan_tasks":              selected.PlanTasks,
		"plan_steps":              selected.PlanSteps,
		"step_starts":             selected.StepStarts,
	}
	counts := map[string]int64{}
	for _, relation := range capture.relations {
		counts[relation.name] = relation.count
	}
	seen := map[string]bool{}
	for _, c := range capture.cases {
		for _, statement := range c.statements {
			for _, measurement := range statement.Measured {
				for _, node := range pgplan.Nodes(t, measurement.Plan) {
					if node.Relation != "" {
						seen[node.Relation] = true
					}
				}
			}
		}
	}
	if len(seen) == 0 {
		t.Error("plan census found no relations")
		return
	}
	for relation := range seen {
		target, known := targets[relation]
		actual, counted := counts[relation]
		if !known || !counted {
			t.Errorf("plan relation %s has no production size or fixture count", relation)
			continue
		}
		if actual != int64(target) {
			t.Errorf("plan relation %s has %d rows, want %d", relation, actual, target)
		}
		t.Logf("plan census relation=%s fixture_rows=%d production_target=%d", relation, actual, target)
	}
}
