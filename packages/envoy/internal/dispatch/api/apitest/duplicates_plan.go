//go:build testhooks

package apitest

import (
	"context"
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

const (
	NearCopyPlanProject = "GATE"
)

func NearCopyPlanWord(k int) string { return fmt.Sprintf("wq%c%cx", 'a'+k%26, 'a'+k/26) }

func nearCopyPlanWordSQL(k string) string {
	return "('wq' || chr(97 + (" + k + ") % 26) || chr(97 + (" + k + ") / 26) || 'x')"
}

func SeedNearCopyPlanCorpus(t *testing.T, database *store.Store, filler int) {
	t.Helper()
	for _, table := range []string{"projects", "issues", "artifacts", "artifact_versions", "search_items"} {
		SeedExec(t, database, "hold "+table+"'s statistics still",
			"alter table "+table+" set (autovacuum_enabled = false, toast.autovacuum_enabled = false)")
	}
	word := nearCopyPlanWordSQL
	for _, step := range []struct{ what, statement string }{
		{"the projects", `insert into projects (key, name, default_assignee)
			select 'GATE', 'Gate', 'alice' union all select 'OTH' || n, 'Other ' || n, 'alice' from generate_series(1, 60) n`},
		{"the issues", `insert into issues (key, project_key, number, title, status, created_by, rank)
			select p.key || '-' || n, p.key, n, 'Survey ' || n || ' of ' || ` + word("n % 60") + ` || ' and ' || ` + word("(n / 60) % 60") + `,
			       'todo', '{"kind":"user","id":"alice"}', 'G' || lpad(n::text, 6, '0')
			  from (select key, case key when 'GATE' then 3000 when 'OTH1' then 30 else 10 end as size
			          from projects where key = 'GATE' or key like 'OTH%') p
			 cross join lateral generate_series(1, p.size) n`},
		{"their specs", `insert into artifacts (project_key, issue_key, slug, name, kind, is_primary, created_by)
			select i.project_key, i.key, 'spec-' || lower(i.key), 'Spec ' || i.key || '.md', 'doc', true, '{"kind":"user","id":"alice"}'
			  from issues i where i.project_key = 'GATE' or i.project_key like 'OTH%'`},
		{"the specs' text", `insert into artifact_versions (artifact_id, number, markdown, authors)
			select a.id, 1, 'Notes on ' || ` + word("i.number * 7 % 60") + ` || ' and ' || ` + word("(i.number * 11 + 3) % 60") + ` || '. ' ||
			       (select string_agg('h' || substr(md5(i.key || ':' || f), 1, 10), ' ') from generate_series(1, ` + strconv.Itoa(filler) + `) f) || chr(10), '[]'
			  from artifacts a join issues i on i.key = a.issue_key where a.slug like 'spec-%'`},
	} {
		SeedExec(t, database, step.what, step.statement)
	}
	DrainThenAnalyze(t, context.Background(), database, "analyze")
}

type ReportedPlans struct {
	Sent   sentText
	mu     sync.Mutex
	plans  []json.RawMessage
	faults []string
}

var statementParameter = regexp.MustCompile(`\$[0-9]+`)

// sentText is a statement's text between its parameters: the simple protocol sends each value in
// its parameter's place.
type sentText []string

func SentAs(statement string) sentText { return statementParameter.Split(statement, -1) }

func (s sentText) Is(text string) bool {
	rest, found := strings.CutPrefix(text, s[0])
	if !found || len(s) == 1 {
		return found && rest == ""
	}
	for _, part := range s[1 : len(s)-1] {
		if _, rest, found = strings.Cut(rest, part); !found {
			return false
		}
	}
	return strings.HasSuffix(rest, s[len(s)-1])
}

func (p *ReportedPlans) Notice(_ *pgconn.PgConn, notice *pgconn.Notice) {
	_, plan, found := strings.Cut(notice.Message, " plan:\n")
	if !strings.HasPrefix(notice.Message, "duration: ") || !found {
		return
	}
	var explained struct {
		Text string          `json:"Query Text"`
		Plan json.RawMessage `json:"Plan"`
	}
	p.mu.Lock()
	defer p.mu.Unlock()
	if err := json.Unmarshal([]byte(plan), &explained); err != nil {
		p.faults = append(p.faults, fmt.Sprintf("read the plan of a notice (%v): %.200s", err, notice.Message))
		return
	}
	if p.Sent.Is(explained.Text) {
		p.plans = append(p.plans, explained.Plan)
	}
}

func (p *ReportedPlans) Take(t *testing.T) []json.RawMessage {
	t.Helper()
	p.mu.Lock()
	defer p.mu.Unlock()
	if len(p.faults) > 0 {
		t.Fatalf("auto_explain sent plans the test could not read: %q", p.faults)
	}
	plans := p.plans
	p.plans = nil
	return plans
}

func ExplainedStore(t *testing.T, ctx context.Context, database *store.Store, notice pgconn.NoticeHandler, settings ...string) *store.Store {
	t.Helper()
	explaining := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.OnNotice = notice
	})
	conn, err := explaining.Pool.Acquire(ctx)
	if err != nil {
		t.Fatalf("take the connection the plans are read on: %v", err)
	}
	defer conn.Release()
	for _, statement := range append([]string{
		"load 'auto_explain'",
		"set auto_explain.log_min_duration = 0",
		"set auto_explain.log_analyze = on",
		"set auto_explain.log_timing = off",
		"set auto_explain.log_format = json",
		"set auto_explain.log_level = notice",
	}, settings...) {
		if _, err := conn.Exec(ctx, statement); err != nil {
			t.Fatalf("%s on the connection the plans are read on: %v", statement, err)
		}
	}
	return explaining
}
