package api

import (
	"encoding/json"
	"net/http"
	"strings"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

// approvalMovedTwoPaths is approvalMoved as it was written before it tested the documents key
// first: both path queries on every approval row, or-ed. It is the oracle the rule is held to.
const approvalMovedTwoPaths = `(a.kind = 'approval'
		and (jsonb_path_exists(a.approval, '$.documents[*] ? (@.requested_version < @.version)')
			or jsonb_path_exists(a.approval, '$ ? (!exists(@.documents) && @.requested_version < @.version)')))`

// The moved-approval rule reads the documents key first and then runs one path query, where the
// rule before it ran both. It answers as that rule did for every shape an approval column or an
// older payload can hold: SQL null, JSON null, an array, an object with no documents key (moved
// and not moved), an object whose documents is null, and documents of which one is moved or none
// is, and for an ask that is not an approval.
func TestTheMovedApprovalRuleAnswersAsTheTwoPathRuleDid(t *testing.T) {
	t.Parallel()
	database := storetest.Open(t)
	rows, err := database.Pool.Query(t.Context(), `
		select a.label, `+inboxsql.ApprovalMoved+` as moved, `+approvalMovedTwoPaths+` as was
		from (values
			('SQL null', 'approval', null::jsonb),
			('JSON null', 'approval', 'null'::jsonb),
			('an empty array', 'approval', '[]'::jsonb),
			('an array that holds a moved pair', 'approval', '[{"version": 2, "requested_version": 1}]'::jsonb),
			('an array that holds the word documents', 'approval', '["documents"]'::jsonb),
			('no documents key, moved', 'approval', '{"version": 2, "requested_version": 1}'::jsonb),
			('no documents key, not moved', 'approval', '{"version": 2, "requested_version": 2}'::jsonb),
			('no documents key and no requested version', 'approval', '{"version": 2}'::jsonb),
			('documents null', 'approval', '{"documents": null, "version": 2, "requested_version": 1}'::jsonb),
			('documents empty', 'approval', '{"documents": [], "version": 2, "requested_version": 1}'::jsonb),
			('the second document moved', 'approval', '{"documents": [{"version": 1, "requested_version": 1}, {"version": 3, "requested_version": 2}], "version": 1, "requested_version": 1}'::jsonb),
			('no document moved', 'approval', '{"documents": [{"version": 1, "requested_version": 1}], "version": 2, "requested_version": 1}'::jsonb),
			('a question', 'question', '{"version": 2, "requested_version": 1}'::jsonb)
		) as a(label, kind, approval)`)
	if err != nil {
		t.Fatalf("evaluate the two rules: %v", err)
	}
	defer rows.Close()
	read := 0
	for rows.Next() {
		var label string
		var moved, was *bool
		if err := rows.Scan(&label, &moved, &was); err != nil {
			t.Fatalf("scan the two rules: %v", err)
		}
		read++
		if (moved == nil) != (was == nil) || moved != nil && *moved != *was {
			t.Errorf("%s: the rule answers %v, the two-path rule %v", label, describeBool(moved), describeBool(was))
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("evaluate the two rules: %v", err)
	}
	if read != 13 {
		t.Fatalf("the two rules answered %d rows, want 13", read)
	}
}

// describeBool is a nullable boolean as SQL prints it.
func describeBool(value *bool) string {
	switch {
	case value == nil:
		return "null"
	case *value:
		return "true"
	}
	return "false"
}

// The read of one ask runs every statement of its batch under the generic plan the batch's first
// statement sets (queueLocalSetting), as auto_explain reports the planner settings each ran
// under on the read's connection; the server sends no other notice for the read, so it logs no
// warning (PostgreSQL logs "SET LOCAL can only be used in transaction blocks" for SET LOCAL in a
// batch, since it runs no transaction block); and the connection's plan_cache_mode is its own
// again once the batch's implicit transaction has ended.
func TestTheAskReadPlansItsBatchGenericAndLogsNoWarning(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	handler, database, _, served := newRegisteredTestServer(t, testServerOptions{})
	issue := createInteractionIssue(t, handler, "TEST", "Ask read plans", "A spec")
	created := sessionRequest(t, handler, http.MethodPost, "/api/v1/issues/"+issue.Key+"/asks", map[string]any{
		"question": "Read under the generic plan?",
		"options":  []map[string]string{{"label": "Yes"}},
		"actor":    sessionActor(),
	})
	if created.Code != http.StatusCreated {
		t.Fatalf("create the ask: status=%d body=%s", created.Code, created.Body.String())
	}
	ask, err := served.loadAsk(ctx, database.Pool, decodeBody[askIdentity](t, created).ID)
	if err != nil {
		t.Fatalf("load the ask: %v", err)
	}

	var heard readNotices
	reading := storetest.Reopened(t, database, func(config *pgxpool.Config) {
		config.MaxConns, config.MinConns, config.MinIdleConns = 1, 0, 0
		config.ConnConfig.OnNotice = heard.notice
	})
	for _, statement := range []string{
		"load 'auto_explain'",
		"set auto_explain.log_min_duration = 0",
		"set auto_explain.log_level = notice",
		"set auto_explain.log_format = json",
		"set auto_explain.log_settings = on",
	} {
		if _, err := reading.Pool.Exec(ctx, statement); err != nil {
			t.Fatalf("%s on the read's connection: %v", statement, err)
		}
	}
	heard.take()

	if err := attachAskReadFields(ctx, reading.Pool, model.Actor{Kind: "user", ID: "alice"}, []*model.Ask{&ask}); err != nil {
		t.Fatalf("read the ask's fields: %v", err)
	}
	plans, others := heard.take()
	if len(others) > 0 {
		t.Errorf("the ask read sent notices other than its plans: %q", others)
	}
	read := 0
	for _, plan := range plans {
		if plan.text == localSettingSQL {
			continue
		}
		read++
		if mode := plan.settings["plan_cache_mode"]; mode != "force_generic_plan" {
			t.Errorf("a statement of the ask read ran with plan_cache_mode %q, want force_generic_plan: %.200s", mode, plan.text)
		}
	}
	if read == 0 {
		t.Fatalf("auto_explain reported no statement of the ask read besides its first; it reported %d", len(plans))
	}

	var after string
	if err := reading.Pool.QueryRow(ctx, "show plan_cache_mode").Scan(&after); err != nil {
		t.Fatalf("read plan_cache_mode after the ask read: %v", err)
	}
	if after != "auto" {
		t.Fatalf("plan_cache_mode after the ask read = %q, want the connection's own auto", after)
	}
}

// readNotices are the notices a connection's server sent: each plan auto_explain reported, as its
// statement's text and the planner settings it ran under, and every other notice as its severity
// and message. A plan it cannot read is kept with the other notices.
type readNotices struct {
	mu     sync.Mutex
	plans  []settingsPlan
	others []string
}

// settingsPlan is one statement auto_explain reported with auto_explain.log_settings on.
type settingsPlan struct {
	text     string
	settings map[string]string
}

func (r *readNotices) notice(_ *pgconn.PgConn, notice *pgconn.Notice) {
	r.mu.Lock()
	defer r.mu.Unlock()
	if _, plan, found := strings.Cut(notice.Message, " plan:\n"); found && strings.HasPrefix(notice.Message, "duration: ") {
		var explained struct {
			Text     string            `json:"Query Text"`
			Settings map[string]string `json:"Settings"`
		}
		if json.Unmarshal([]byte(plan), &explained) == nil {
			r.plans = append(r.plans, settingsPlan{text: strings.TrimSpace(explained.Text), settings: explained.Settings})
			return
		}
	}
	r.others = append(r.others, notice.Severity+": "+notice.Message)
}

// take answers the notices heard since the last take.
func (r *readNotices) take() ([]settingsPlan, []string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	plans, others := r.plans, r.others
	r.plans, r.others = nil, nil
	return plans, others
}
