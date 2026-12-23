//go:build e2e

package daemon

import (
	"slices"
	"testing"
)

// v87NoWayBackAdded and v87NoWayBackReplaced are the fixed schema change the early way back keeps
// over a fresh legion-v28.13.1 schema: what the twelve migrations of v87NoWayBackShapes and
// step_starts.sign_off_placeholder add to it, and the definitions of it they replace. Each entry
// is one definition as v87Schema writes it on PostgreSQL 18, the major of every CI server. Those
// of the first ten migrations were read, not derived at run time, from two databases of one
// PostgreSQL 18.7 server, both built by the migrations of pausedV87Predecessor, one of them then
// given each of the ten migrations' SQL in version order and the sign_off_placeholder column: the
// definitions only the second holds, and those only the first holds. Those of main's
// 20261222161500_dismissed_reviews (six pull_requests columns, four of them not null) and
// 20261222212959_terminal_capability_hash (two claims columns, one of them not null) were written
// from each migration's SQL as v87Schema prints such a definition, its session in UTC, not read
// from a server. A no-way-back migration whose SQL comes to write more, or other, definitions
// leaves its schema outside this list, and the comparison refuses it (the v87-widen-no-way-back
// control). A change to one of the twelve migrations changes this list in the same commit.
var v87NoWayBackAdded = []string{
	`["column", "public.agent_conversations", "harness", "text", true, "", "", "default", null]`,
	`["column", "public.agent_conversations", "issue", "text", true, "", "", "default", null]`,
	`["column", "public.agent_conversations", "location", "text", true, "", "", "default", null]`,
	`["column", "public.agent_conversations", "project", "text", true, "", "", "default", null]`,
	`["column", "public.agent_conversations", "recorded_at", "timestamp with time zone", true, "", "", null, null]`,
	`["column", "public.agent_conversations", "role", "text", true, "", "", "default", null]`,
	`["column", "public.agent_conversations", "session", "text", true, "", "", "default", null]`,
	`["column", "public.agent_conversations", "source", "text", true, "", "", "default", null]`,
	`["column", "public.agent_conversations", "started_at", "timestamp with time zone", true, "", "", null, null]`,
	`["column", "public.agent_conversations", "token", "text", true, "", "", "default", null]`,
	`["column", "public.answer_questions", "decision_relayed", "boolean", true, "", "", null, "false"]`,
	`["column", "public.answer_questions", "deliveries", "integer", true, "", "", null, "1"]`,
	`["column", "public.answer_questions", "forward_delivered", "boolean", true, "", "", null, "false"]`,
	`["column", "public.answer_questions", "handoff", "jsonb", true, "", "", null, null]`,
	`["column", "public.answer_questions", "holds_decision", "boolean", true, "", "", null, "false"]`,
	`["column", "public.answer_questions", "id", "text", true, "", "", "default", null]`,
	`["column", "public.answer_questions", "identity", "text", true, "", "", "default", null]`,
	`["column", "public.answer_questions", "issue", "text", true, "", "", "default", null]`,
	`["column", "public.answer_questions", "kind", "text", true, "", "", "default", null]`,
	`["column", "public.answer_questions", "last_seen_at", "timestamp with time zone", true, "", "", null, null]`,
	`["column", "public.answer_questions", "may_ask_nothing", "boolean", true, "", "", null, null]`,
	`["column", "public.answer_questions", "pass_reason", "text", true, "", "", "default", "''::text"]`,
	`["column", "public.answer_questions", "project", "text", true, "", "", "default", null]`,
	`["column", "public.answer_questions", "received_at", "timestamp with time zone", true, "", "", null, null]`,
	`["column", "public.answer_questions", "reply_kind", "text", true, "", "", "default", "''::text"]`,
	`["column", "public.answer_questions", "reply_text", "text", true, "", "", "default", "''::text"]`,
	`["column", "public.answer_questions", "role", "text", true, "", "", "default", null]`,
	`["column", "public.answer_questions", "session", "text", true, "", "", "default", null]`,
	`["column", "public.answer_questions", "state", "text", true, "", "", "default", null]`,
	`["column", "public.answer_questions", "token", "text", true, "", "", "default", null]`,
	`["column", "public.answer_questions", "updated_at", "timestamp with time zone", true, "", "", null, null]`,
	`["column", "public.answer_questions", "wake", "boolean", true, "", "", null, "false"]`,
	`["column", "public.answer_spend", "day", "date", true, "", "", null, null]`,
	`["column", "public.answer_spend", "project", "text", true, "", "", "default", null]`,
	`["column", "public.answer_spend", "usd", "double precision", true, "", "", null, null]`,
	`["column", "public.answer_tool_calls", "app", "text", true, "", "", "default", null]`,
	`["column", "public.answer_tool_calls", "args", "jsonb", true, "", "", null, null]`,
	`["column", "public.answer_tool_calls", "exit", "integer", false, "", "", null, null]`,
	`["column", "public.answer_tool_calls", "finished_at", "timestamp with time zone", false, "", "", null, null]`,
	`["column", "public.answer_tool_calls", "owner", "text", true, "", "", "default", null]`,
	`["column", "public.answer_tool_calls", "question", "text", true, "", "", "default", null]`,
	`["column", "public.answer_tool_calls", "result", "text", false, "", "", "default", null]`,
	`["column", "public.answer_tool_calls", "seq", "integer", true, "", "", null, null]`,
	`["column", "public.answer_tool_calls", "started_at", "timestamp with time zone", true, "", "", null, null]`,
	`["column", "public.answer_tool_calls", "tool", "text", true, "", "", "default", "'gh'::text"]`,
	`["column", "public.claims", "terminal_capability_generation", "bigint", true, "", "", null, "0"]`,
	`["column", "public.claims", "terminal_capability_hash", "bytea", false, "", "", null, null]`,
	`["column", "public.project_releases", "bound_at", "timestamp with time zone", true, "", "", null, null]`,
	`["column", "public.project_releases", "ended_at", "timestamp with time zone", false, "", "", null, null]`,
	`["column", "public.project_releases", "ended_by", "text", false, "", "", "default", null]`,
	`["column", "public.project_releases", "finished_at", "timestamp with time zone", false, "", "", null, null]`,
	`["column", "public.project_releases", "id", "bigint", true, "a", "", null, null]`,
	`["column", "public.project_releases", "project", "text", true, "", "", "default", null]`,
	`["column", "public.project_releases", "result", "jsonb", true, "", "", null, "'{}'::jsonb"]`,
	`["column", "public.project_releases", "started_at", "timestamp with time zone", true, "", "", null, null]`,
	`["column", "public.project_releases_id_seq", "is_called", "boolean", true, "", "", null, null]`,
	`["column", "public.project_releases_id_seq", "last_value", "bigint", true, "", "", null, null]`,
	`["column", "public.project_releases_id_seq", "log_cnt", "bigint", true, "", "", null, null]`,
	`["column", "public.pull_requests", "direct_review", "jsonb", false, "", "", null, null]`,
	`["column", "public.pull_requests", "dismissed_review_ids", "bigint[]", true, "", "", null, "'{}'::bigint[]"]`,
	`["column", "public.pull_requests", "review_applied", "bigint", true, "", "", null, "0"]`,
	`["column", "public.pull_requests", "review_applied_at", "timestamp with time zone", true, "", "", null, "'0001-01-01 00:00:00+00'::timestamp with time zone"]`,
	`["column", "public.pull_requests", "review_applied_head", "text", true, "", "", "default", "''::text"]`,
	`["column", "public.pull_requests", "review_fences", "jsonb", false, "", "", null, null]`,
	`["column", "public.step_starts", "sign_off_placeholder", "boolean", true, "", "", null, "false"]`,
	`["constraint", "public.agent_conversations", "agent_conversations_harness_check", "CHECK ((harness = ANY (ARRAY['omp'::text, 'claude'::text])))", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_harness_not_null", "NOT NULL harness", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_issue_not_null", "NOT NULL issue", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_location_not_null", "NOT NULL location", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_pkey", "PRIMARY KEY (session)", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_project_not_null", "NOT NULL project", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_recorded_at_not_null", "NOT NULL recorded_at", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_role_not_null", "NOT NULL role", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_session_not_null", "NOT NULL session", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_source_check", "CHECK ((source = ANY (ARRAY['register'::text, 'scan'::text])))", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_source_not_null", "NOT NULL source", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_started_at_not_null", "NOT NULL started_at", true]`,
	`["constraint", "public.agent_conversations", "agent_conversations_token_not_null", "NOT NULL token", true]`,
	`["constraint", "public.answer_questions", "answer_questions_decision_relayed_not_null", "NOT NULL decision_relayed", true]`,
	`["constraint", "public.answer_questions", "answer_questions_deliveries_check", "CHECK ((deliveries > 0))", true]`,
	`["constraint", "public.answer_questions", "answer_questions_deliveries_not_null", "NOT NULL deliveries", true]`,
	`["constraint", "public.answer_questions", "answer_questions_forward_delivered_not_null", "NOT NULL forward_delivered", true]`,
	`["constraint", "public.answer_questions", "answer_questions_handoff_not_null", "NOT NULL handoff", true]`,
	`["constraint", "public.answer_questions", "answer_questions_holds_decision_not_null", "NOT NULL holds_decision", true]`,
	`["constraint", "public.answer_questions", "answer_questions_id_not_null", "NOT NULL id", true]`,
	`["constraint", "public.answer_questions", "answer_questions_identity_not_null", "NOT NULL identity", true]`,
	`["constraint", "public.answer_questions", "answer_questions_issue_not_null", "NOT NULL issue", true]`,
	`["constraint", "public.answer_questions", "answer_questions_kind_check", "CHECK ((kind = ANY (ARRAY['message'::text, 'mention'::text, 'ask_reply'::text, 'envoy'::text, 'thread_reply'::text])))", true]`,
	`["constraint", "public.answer_questions", "answer_questions_kind_not_null", "NOT NULL kind", true]`,
	`["constraint", "public.answer_questions", "answer_questions_last_seen_at_not_null", "NOT NULL last_seen_at", true]`,
	`["constraint", "public.answer_questions", "answer_questions_may_ask_nothing_not_null", "NOT NULL may_ask_nothing", true]`,
	`["constraint", "public.answer_questions", "answer_questions_pass_reason_not_null", "NOT NULL pass_reason", true]`,
	`["constraint", "public.answer_questions", "answer_questions_pkey", "PRIMARY KEY (id)", true]`,
	`["constraint", "public.answer_questions", "answer_questions_project_identity_token_key", "UNIQUE (project, identity, token)", true]`,
	`["constraint", "public.answer_questions", "answer_questions_project_not_null", "NOT NULL project", true]`,
	`["constraint", "public.answer_questions", "answer_questions_received_at_not_null", "NOT NULL received_at", true]`,
	`["constraint", "public.answer_questions", "answer_questions_reply_kind_not_null", "NOT NULL reply_kind", true]`,
	`["constraint", "public.answer_questions", "answer_questions_reply_text_not_null", "NOT NULL reply_text", true]`,
	`["constraint", "public.answer_questions", "answer_questions_role_not_null", "NOT NULL role", true]`,
	`["constraint", "public.answer_questions", "answer_questions_session_not_null", "NOT NULL session", true]`,
	`["constraint", "public.answer_questions", "answer_questions_state_check", "CHECK ((state = ANY (ARRAY['received'::text, 'generating'::text, 'appended'::text, 'posted'::text, 'forwarded'::text, 'passed_on'::text, 'dropped'::text, 'woken'::text])))", true]`,
	`["constraint", "public.answer_questions", "answer_questions_state_not_null", "NOT NULL state", true]`,
	`["constraint", "public.answer_questions", "answer_questions_token_not_null", "NOT NULL token", true]`,
	`["constraint", "public.answer_questions", "answer_questions_updated_at_not_null", "NOT NULL updated_at", true]`,
	`["constraint", "public.answer_questions", "answer_questions_wake_not_null", "NOT NULL wake", true]`,
	`["constraint", "public.answer_spend", "answer_spend_day_not_null", "NOT NULL day", true]`,
	`["constraint", "public.answer_spend", "answer_spend_pkey", "PRIMARY KEY (project, day)", true]`,
	`["constraint", "public.answer_spend", "answer_spend_project_not_null", "NOT NULL project", true]`,
	`["constraint", "public.answer_spend", "answer_spend_usd_check", "CHECK ((usd >= (0)::double precision))", true]`,
	`["constraint", "public.answer_spend", "answer_spend_usd_not_null", "NOT NULL usd", true]`,
	`["constraint", "public.answer_tool_calls", "answer_tool_calls_app_not_null", "NOT NULL app", true]`,
	`["constraint", "public.answer_tool_calls", "answer_tool_calls_args_not_null", "NOT NULL args", true]`,
	`["constraint", "public.answer_tool_calls", "answer_tool_calls_owner_not_null", "NOT NULL owner", true]`,
	`["constraint", "public.answer_tool_calls", "answer_tool_calls_pkey", "PRIMARY KEY (question, seq)", true]`,
	`["constraint", "public.answer_tool_calls", "answer_tool_calls_question_not_null", "NOT NULL question", true]`,
	`["constraint", "public.answer_tool_calls", "answer_tool_calls_seq_check", "CHECK ((seq > 0))", true]`,
	`["constraint", "public.answer_tool_calls", "answer_tool_calls_seq_not_null", "NOT NULL seq", true]`,
	`["constraint", "public.answer_tool_calls", "answer_tool_calls_started_at_not_null", "NOT NULL started_at", true]`,
	`["constraint", "public.answer_tool_calls", "answer_tool_calls_tool_check", "CHECK ((tool = ANY (ARRAY['gh'::text, 'dispatch'::text, 'web_search'::text])))", true]`,
	`["constraint", "public.answer_tool_calls", "answer_tool_calls_tool_not_null", "NOT NULL tool", true]`,
	`["constraint", "public.claims", "claims_suspended_by_check", "CHECK ((suspended_by = ANY (ARRAY[''::text, 'unknown'::text, 'operator'::text, 'daemon'::text, 'exit'::text, 'released'::text, 'controller'::text, 'project_release'::text])))", true]`,
	`["constraint", "public.claims", "claims_terminal_capability_generation_not_null", "NOT NULL terminal_capability_generation", true]`,
	`["constraint", "public.project_releases", "project_releases_bound_at_not_null", "NOT NULL bound_at", true]`,
	`["constraint", "public.project_releases", "project_releases_ended_by_check", "CHECK ((ended_by = 'boot'::text))", true]`,
	`["constraint", "public.project_releases", "project_releases_id_not_null", "NOT NULL id", true]`,
	`["constraint", "public.project_releases", "project_releases_pkey", "PRIMARY KEY (id)", true]`,
	`["constraint", "public.project_releases", "project_releases_project_not_null", "NOT NULL project", true]`,
	`["constraint", "public.project_releases", "project_releases_result_not_null", "NOT NULL result", true]`,
	`["constraint", "public.project_releases", "project_releases_started_at_not_null", "NOT NULL started_at", true]`,
	`["constraint", "public.pull_requests", "pull_requests_dismissed_review_ids_not_null", "NOT NULL dismissed_review_ids", true]`,
	`["constraint", "public.pull_requests", "pull_requests_review_applied_at_not_null", "NOT NULL review_applied_at", true]`,
	`["constraint", "public.pull_requests", "pull_requests_review_applied_head_not_null", "NOT NULL review_applied_head", true]`,
	`["constraint", "public.pull_requests", "pull_requests_review_applied_not_null", "NOT NULL review_applied", true]`,
	`["constraint", "public.step_starts", "step_starts_sign_off_placeholder_not_null", "NOT NULL sign_off_placeholder", true]`,
	`["index", "public.agent_conversations_pkey", "CREATE UNIQUE INDEX agent_conversations_pkey ON public.agent_conversations USING btree (session)", true, true, null]`,
	`["index", "public.agent_conversations_token", "CREATE INDEX agent_conversations_token ON public.agent_conversations USING btree (token)", true, true, null]`,
	`["index", "public.answer_questions_open", "CREATE INDEX answer_questions_open ON public.answer_questions USING btree (project, received_at) WHERE ((state = ANY (ARRAY['received'::text, 'generating'::text, 'appended'::text])) OR ((state = 'forwarded'::text) AND (NOT forward_delivered)))", true, true, null]`,
	`["index", "public.answer_questions_pkey", "CREATE UNIQUE INDEX answer_questions_pkey ON public.answer_questions USING btree (id)", true, true, null]`,
	`["index", "public.answer_questions_project_identity_token_key", "CREATE UNIQUE INDEX answer_questions_project_identity_token_key ON public.answer_questions USING btree (project, identity, token)", true, true, null]`,
	`["index", "public.answer_spend_pkey", "CREATE UNIQUE INDEX answer_spend_pkey ON public.answer_spend USING btree (project, day)", true, true, null]`,
	`["index", "public.answer_tool_calls_pkey", "CREATE UNIQUE INDEX answer_tool_calls_pkey ON public.answer_tool_calls USING btree (question, seq)", true, true, null]`,
	`["index", "public.claims_issue", "CREATE INDEX claims_issue ON public.claims USING btree (issue, project) WITH (deduplicate_items=off)", true, true, ["deduplicate_items=off"]]`,
	`["index", "public.claims_issue_lifecycle", "CREATE INDEX claims_issue_lifecycle ON public.claims USING btree (retired, issue COLLATE \"C\", project) WHERE (strpos(issue, '-'::text) > 0)", true, true, null]`,
	`["index", "public.claims_live", "CREATE INDEX claims_live ON public.claims USING btree (project, tree) WITH (deduplicate_items=off) WHERE (NOT retired)", true, true, ["deduplicate_items=off"]]`,
	`["index", "public.issues_lingering_roots", "CREATE INDEX issues_lingering_roots ON public.issues USING btree (project, linger_until) WHERE ((linger_until IS NOT NULL) AND (key = tree))", true, true, null]`,
	`["index", "public.project_releases_pkey", "CREATE UNIQUE INDEX project_releases_pkey ON public.project_releases USING btree (id)", true, true, null]`,
	`["relation", "public.agent_conversations", "r", "p", false, false, null, null, null]`,
	`["relation", "public.agent_conversations_pkey", "i", "p", false, false, null, null, null]`,
	`["relation", "public.agent_conversations_token", "i", "p", false, false, null, null, null]`,
	`["relation", "public.answer_questions", "r", "p", false, false, null, null, null]`,
	`["relation", "public.answer_questions_open", "i", "p", false, false, null, null, null]`,
	`["relation", "public.answer_questions_pkey", "i", "p", false, false, null, null, null]`,
	`["relation", "public.answer_questions_project_identity_token_key", "i", "p", false, false, null, null, null]`,
	`["relation", "public.answer_spend", "r", "p", false, false, null, null, null]`,
	`["relation", "public.answer_spend_pkey", "i", "p", false, false, null, null, null]`,
	`["relation", "public.answer_tool_calls", "r", "p", false, false, null, null, null]`,
	`["relation", "public.answer_tool_calls_pkey", "i", "p", false, false, null, null, null]`,
	`["relation", "public.claims_issue", "i", "p", false, false, ["deduplicate_items=off"], null, null]`,
	`["relation", "public.claims_issue_lifecycle", "i", "p", false, false, null, null, null]`,
	`["relation", "public.claims_live", "i", "p", false, false, ["deduplicate_items=off"], null, null]`,
	`["relation", "public.issues_lingering_roots", "i", "p", false, false, null, null, null]`,
	`["relation", "public.project_releases", "r", "p", false, false, null, null, null]`,
	`["relation", "public.project_releases_id_seq", "S", "p", false, false, null, null, null]`,
	`["relation", "public.project_releases_pkey", "i", "p", false, false, null, null, null]`,
	`["sequence", "public.project_releases_id_seq", "bigint", 1, 1, 9223372036854775807, 1, 1, false]`,
	`["type", "public", "_agent_conversations", "b", "-", false, null, null]`,
	`["type", "public", "_answer_questions", "b", "-", false, null, null]`,
	`["type", "public", "_answer_spend", "b", "-", false, null, null]`,
	`["type", "public", "_answer_tool_calls", "b", "-", false, null, null]`,
	`["type", "public", "_project_releases", "b", "-", false, null, null]`,
	`["type", "public", "agent_conversations", "c", "-", false, null, null]`,
	`["type", "public", "answer_questions", "c", "-", false, null, null]`,
	`["type", "public", "answer_spend", "c", "-", false, null, null]`,
	`["type", "public", "answer_tool_calls", "c", "-", false, null, null]`,
	`["type", "public", "project_releases", "c", "-", false, null, null]`,
}

// v87NoWayBackReplaced: see v87NoWayBackAdded.
var v87NoWayBackReplaced = []string{
	`["constraint", "public.claims", "claims_suspended_by_check", "CHECK ((suspended_by = ANY (ARRAY[''::text, 'unknown'::text, 'operator'::text, 'daemon'::text, 'exit'::text, 'released'::text, 'controller'::text])))", true]`,
	`["index", "public.claims_issue", "CREATE INDEX claims_issue ON public.claims USING btree (issue, project)", true, true, null]`,
	`["index", "public.claims_live", "CREATE INDEX claims_live ON public.claims USING btree (project, tree) WHERE (NOT retired)", true, true, null]`,
	`["relation", "public.claims_issue", "i", "p", false, false, null, null, null]`,
	`["relation", "public.claims_live", "i", "p", false, false, null, null, null]`,
}

// v87ExpectedWayBackSchema is the schema the early way back must leave: base, a fresh
// legion-v28.13.1 schema as v87Schema reads it, with the fixed change of v87NoWayBackAdded and
// v87NoWayBackReplaced. A replaced definition base lacks, or an added one it holds already, is a
// reference that is not the v28.13.1 schema this list was read from, and fails the test.
func v87ExpectedWayBackSchema(t *testing.T, base []string) []string {
	t.Helper()
	want := slices.Clone(base)
	for _, replaced := range v87NoWayBackReplaced {
		at := slices.Index(want, replaced)
		if at < 0 {
			t.Fatalf("v87 reference schema lacks the definition a no-way-back migration replaces: %s", replaced)
		}
		want = slices.Delete(want, at, at+1)
	}
	for _, added := range v87NoWayBackAdded {
		if slices.Contains(want, added) {
			t.Fatalf("v87 reference schema already holds the definition a no-way-back migration adds: %s", added)
		}
		want = append(want, added)
	}
	slices.Sort(want)
	return want
}
