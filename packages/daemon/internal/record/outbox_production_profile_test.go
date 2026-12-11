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
	Query          string            `json:"query"`
	CountSource    string            `json:"count_source"`
	EstimateSource string            `json:"estimate_source"`
	Infra          outboxExactCounts `json:"infra"`
	Linux          outboxExactCounts `json:"linux"`
	Slots          int               `json:"slots"`
	Deliveries     int               `json:"pending_task_deliveries"`
	Releases       int               `json:"issue_releases"`
}

type outboxExactCounts struct {
	At         string `json:"at"`
	Outbox     int    `json:"outbox"`
	Claims     int    `json:"claims"`
	Issues     int    `json:"issues"`
	LiveClaims int    `json:"claims_not_retired"`
	Resumes    int    `json:"pod_resumes"`
	Pauses     int    `json:"project_pauses"`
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
	for _, read := range []outboxExactCounts{profile.Infra, profile.Linux} {
		if _, err := time.Parse(time.RFC3339Nano, read.At); err != nil {
			t.Fatalf("production count transaction time %q: %v", read.At, err)
		}
		if read.Outbox <= 0 || read.Claims <= 0 || read.Issues <= 0 || read.LiveClaims < 0 || read.LiveClaims > read.Claims || read.Resumes < 0 || read.Pauses < 1 {
			t.Fatalf("invalid production counts: %+v", read)
		}
	}
	if profile.Slots < 2 || profile.Deliveries <= 0 || profile.Releases <= 0 {
		t.Fatal("production profile needs positive estimates for slots, pending deliveries and issue releases")
	}
	t.Logf("production profile: %s", raw)
	return &profile
}

func (p *outboxProductionProfile) seed(ctx context.Context, db *pgxpool.Pool, outboxRows int) error {
	if outboxRows < max(p.Infra.Outbox, p.Linux.Outbox) {
		return fmt.Errorf("fixture outbox %d is below the exact production count", outboxRows)
	}
	claims, live := p.Infra.Claims, p.Infra.LiveClaims
	if p.Linux.Claims > claims {
		claims, live = p.Linux.Claims, p.Linux.LiveClaims
	}
	if p.Deliveries > live {
		return fmt.Errorf("pending delivery target %d exceeds live claims %d", p.Deliveries, live)
	}
	resumes := max(p.Infra.Resumes, p.Linux.Resumes)
	pauses := max(p.Infra.Pauses, p.Linux.Pauses)
	// Two issues and slots belong to the measured calls. The other slots use issues spread over
	// the same projects as the outbox; those issues exist to satisfy the slots foreign key.
	queries := []struct {
		sql  string
		args []any
	}{
		{`insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq)
		 select project || '-' || (100000 + i), project || '-' || (100000 + i),
		 project, 'fixture', 'implementing', 1, 'in_progress', lpad(i::text, 8, '0'), 0
		 from (select i, case when i % 100 = 0 then 'LEGION' else 'OTHER' || (i % 100) end as project
		       from generate_series(1, $1::int) i) fixture`, []any{p.Slots - 2}},
		{`insert into slots (issue, index, admitted_at)
		 select key, row_number() over (order by key) + 2, now() from issues where key not in ('LEGION-100', 'OTHR-100')`, nil},
		{`insert into claims (token, project, tree, issue, role, generation, session, session_file, state,
		 launch_failures, prompt_failures, prompt_retires, uncertain_streak)
		 select 'legion-' || lower(project) || '-' || lower(project) || '-' || (200000 + i) || '-implementer',
		 lower(project), project || '-' || (200000 + i), project || '-' || (200000 + i), 'implementer', 1, '', '',
		 case when i <= $2::int then 'idle' else 'retired' end, 0, 0, 0, 0
		 from (select i, case when i % 100 = 0 then 'LEGION' else 'OTHER' || (i % 100) end as project
		       from generate_series(1, $1::int) i) fixture`, []any{claims, live}},
		{`insert into pending_task_deliveries (claim_token, delivery_id, task, queued_at)
		 select token, 'fixture-' || token, 'fixture', now() from claims where state <> 'retired' order by token limit $1`, []any{p.Deliveries}},
		{`insert into pod_resumes (release_id, project, issue, role, claim, kind, at, closed_at)
		 select 0, lower(project), project || '-' || (200000 + i),
		 'implementer', 'legion-' || lower(project) || '-' || lower(project) || '-' || (200000 + i) || '-implementer',
		 'checks', now() - interval '1 day', now() from
		 (select i, case when i % 100 = 0 then 'LEGION' else 'OTHER' || (i % 100) end as project
		  from generate_series(1, $1::int) i) fixture`, []any{resumes}},
		{`insert into project_pauses (project, began_at, by_kind, reason, ended_at, ended_by_kind, ended_by_session)
		 select 'OTHER' || i, now() - interval '1 day', 'operator', 'fixture', now(), 'operator', ''
		 from generate_series(1, $1::int) i`, []any{pauses - 1}},
		{`insert into issue_releases (project, issue, generation, boundary_row, started_row, role, first_row, last_row)
		 select 'other' || i, 'OTHER' || i || '-100001', 1, 1, 0, 'implementer', 1, 1 from generate_series(1, $1::int) i`, []any{p.Releases}},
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
	if actual != claims || active != live {
		return fmt.Errorf("fixture claims=%d live=%d, want %d and %d", actual, active, claims, live)
	}
	return nil
}

// requirePlanCensus refuses an unseen relation rather than silently sizing only the tables known
// before this run. The input's outbox count is exact; the three small-table sizes are estimates.
func (p *outboxProductionProfile) requirePlanCensus(t testing.TB, capture *outboxPlanCapture) {
	t.Helper()
	targets := map[string]int{
		"outbox":                  max(p.Infra.Outbox, p.Linux.Outbox),
		"claims":                  max(p.Infra.Claims, p.Linux.Claims),
		"issues":                  max(p.Infra.Issues, p.Linux.Issues),
		"pod_resumes":             max(p.Infra.Resumes, p.Linux.Resumes),
		"project_pauses":          max(p.Infra.Pauses, p.Linux.Pauses),
		"slots":                   p.Slots,
		"pending_task_deliveries": p.Deliveries,
		"issue_releases":          p.Releases,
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
		if actual < int64(target) {
			t.Errorf("plan relation %s has %d rows, want at least %d", relation, actual, target)
		}
		t.Logf("plan census relation=%s fixture_rows=%d production_target=%d", relation, actual, target)
	}
}
