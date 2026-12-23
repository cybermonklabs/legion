//go:build e2e

package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
)

func init() {
	for _, spec := range []struct {
		id      string
		method  string
		pattern string
	}{
		{"r11-post-api-v1-delivery-session-groups-name", http.MethodPost, "/api/v1/delivery/session-groups"},
		{"r11-patch-api-v1-delivery-session-groups-id-name", http.MethodPatch, "/api/v1/delivery/session-groups/{id}"},
		{"r11-post-api-v2-session-groups-name", http.MethodPost, "/api/v2/session-groups"},
		{"r11-patch-api-v2-session-groups-id-name", http.MethodPatch, "/api/v2/session-groups/{id}"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: spec.method, Pattern: spec.pattern, Field: "name", Branch: "default"},
			fieldRowStandardForms,
			fieldRowBuildSessionGroup,
		)
	}

	for _, spec := range []struct {
		id      string
		method  string
		pattern string
		field   string
	}{
		{"r12-post-api-v1-delivery-session-groups-sessions", http.MethodPost, "/api/v1/delivery/session-groups", "sessions[]"},
		{"r12-patch-api-v1-delivery-session-groups-id-add", http.MethodPatch, "/api/v1/delivery/session-groups/{id}", "add[]"},
		{"r12-patch-api-v1-delivery-session-groups-id-remove", http.MethodPatch, "/api/v1/delivery/session-groups/{id}", "remove[]"},
		{"r12-post-api-v2-session-groups-sessions", http.MethodPost, "/api/v2/session-groups", "sessions[]"},
		{"r12-patch-api-v2-session-groups-id-add", http.MethodPatch, "/api/v2/session-groups/{id}", "add[]"},
		{"r12-patch-api-v2-session-groups-id-remove", http.MethodPatch, "/api/v2/session-groups/{id}", "remove[]"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: spec.method, Pattern: spec.pattern, Field: spec.field, Branch: "default"},
			fieldRowStandardForms,
			fieldRowBuildSessionGroup,
		)
	}

	for _, spec := range []struct {
		id      string
		pattern string
		field   string
	}{
		{"r13-post-api-v1-deploys-url", "/api/v1/deploys", "url"},
		{"r13-post-api-v1-deploys-config-fingerprint", "/api/v1/deploys", "config_fingerprint"},
		{"r13-post-api-v2-deploys-url", "/api/v2/deploys", "url"},
		{"r13-post-api-v2-deploys-config-fingerprint", "/api/v2/deploys", "config_fingerprint"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: http.MethodPost, Pattern: spec.pattern, Field: spec.field, Branch: "default"},
			fieldRowStandardForms,
			fieldRowBuildDeploy,
		)
		registerIdentifierGitHubEntries(spec.id)
	}

	for _, ver := range []struct {
		prefix  string
		pattern string
	}{
		{"v1", "/api/v1/settings/delivery"},
		{"v2", "/api/v2/settings/delivery"},
	} {
		for _, field := range []struct {
			slug  string
			field string
		}{
			{"deploy-workflow-path", "deploy_workflow_path"},
			{"pr-checks-workflow-path", "pr_checks_workflow_path"},
			{"production-apply-step-name", "production_apply_step_name"},
			{"staging-e2e-job-name", "staging_e2e_job_name"},
			{"staging-apply-job-name", "staging_apply_job_name"},
			{"pr-checks-rollup-job-name", "pr_checks_rollup_job_name"},
			{"production-job-names", "production_job_names[]"},
			{"population-authors", "population_authors[]"},
			{"excluded-repos", "excluded_repos[]"},
		} {
			id := fmt.Sprintf("r14-put-api-%s-settings-delivery-%s", ver.prefix, field.slug)
			registerIdentifierWritingBuilder(
				id,
				identifierEntryKey{Method: http.MethodPut, Pattern: ver.pattern, Field: field.field, Branch: "default"},
				fieldRowStandardForms,
				fieldRowBuildDeliverySettings,
			)
			registerIdentifierGitHubEntries(id)
		}
	}

	for _, spec := range []struct {
		id      string
		pattern string
	}{
		{"r15-post-api-v1-broadcasts-session-ids", "/api/v1/broadcasts"},
		{"r15-post-api-v2-broadcasts-session-ids", "/api/v2/broadcasts"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: http.MethodPost, Pattern: spec.pattern, Field: "session_ids[]", Branch: "default"},
			fieldRowStandardForms,
			fieldRowBuildBroadcast,
		)
	}

	registerIdentifierWritingBuilder(
		"r16-put-api-v1-me-issues-key-state-dismissed",
		identifierEntryKey{Method: http.MethodPut, Pattern: "/api/v1/me/issues/{key}/state", Field: "dismissed[]", Branch: "default"},
		fieldRowStandardForms,
		fieldRowBuildDismissed,
	)

	registerIdentifierWritingBuilder(
		"r17-patch-api-v2-me-marks-kind-id-pinned-items-kind-issue",
		identifierEntryKey{Method: http.MethodPatch, Pattern: "/api/v2/me/marks/{kind}/{id}", Field: "pinned_items[]", Branch: "kind:issue"},
		fieldRowStandardForms,
		fieldRowBuildPinnedItems,
	)
	registerIdentifierWritingBuilder(
		"r17-patch-api-v2-me-marks-items-pinned-items-items-issue",
		identifierEntryKey{Method: http.MethodPatch, Pattern: "/api/v2/me/marks", Field: "items[].pinned_items[]", Branch: "items:issue"},
		fieldRowStandardForms,
		fieldRowBuildPinnedItems,
	)

	for _, spec := range []struct {
		id      string
		pattern string
	}{
		{"r18-post-api-v1-agents-session-id-interrupts-turn-id", "/api/v1/agents/{session_id}/interrupts"},
		{"r18-post-api-v2-agents-session-id-interrupts-turn-id", "/api/v2/agents/{session_id}/interrupts"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: http.MethodPost, Pattern: spec.pattern, Field: "turn_id", Branch: "default"},
			fieldRowStandardForms,
			fieldRowBuildInterrupt,
		)
	}

	registerIdentifierWritingBuilder(
		"r19-put-api-v1-issues-key-design-gates-gates-artifact-id",
		identifierEntryKey{Method: http.MethodPut, Pattern: "/api/v1/issues/{key}/design-gates", Field: "gates[].artifact_id", Branch: "default"},
		fieldRowStandardForms,
		fieldRowBuildDesignGates,
	)
	registerIdentifierWritingBuilder(
		"r19-patch-api-v2-issues-key-design-gates-artifact-id-plain",
		identifierEntryKey{Method: http.MethodPatch, Pattern: "/api/v2/issues/{key}", Field: "design_gates[].artifact_id", Branch: "plain"},
		fieldRowStandardForms,
		fieldRowBuildDesignGates,
	)

	for _, spec := range []struct {
		id      string
		pattern string
		field   string
		branch  string
	}{
		{"r20-put-api-v1-projects-key-controller-session-daemon", "/api/v1/projects/{key}/controller", "session", "daemon"},
		{"r20-put-api-v1-projects-key-controller-session-non-daemon", "/api/v1/projects/{key}/controller", "session", "non-daemon"},
		{"r20-put-api-v2-projects-key-controller-session-daemon", "/api/v2/projects/{key}/controller", "session", "daemon"},
		{"r20-put-api-v2-projects-key-controller-session-non-daemon", "/api/v2/projects/{key}/controller", "session", "non-daemon"},
		{"r20-put-api-v1-projects-key-controller-status-session-daemon", "/api/v1/projects/{key}/controller", "status_session", "daemon"},
		{"r20-put-api-v1-projects-key-controller-status-session-non-daemon", "/api/v1/projects/{key}/controller", "status_session", "non-daemon"},
		{"r20-put-api-v2-projects-key-controller-status-session-daemon", "/api/v2/projects/{key}/controller", "status_session", "daemon"},
		{"r20-put-api-v2-projects-key-controller-status-session-non-daemon", "/api/v2/projects/{key}/controller", "status_session", "non-daemon"},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: http.MethodPut, Pattern: spec.pattern, Field: spec.field, Branch: spec.branch},
			fieldRowStandardForms,
			fieldRowBuildProjectController,
		)
	}

	for _, spec := range []struct {
		id      string
		pattern string
		branch  string
		forms   []string
	}{
		{"r21-post-api-v1-issues-key-results-screenshots-recording", "/api/v1/issues/{key}/results", "recording", fieldRowScreenshotForms},
		{"r21-post-api-v2-issues-key-results-screenshots-recording", "/api/v2/issues/{key}/results", "recording", fieldRowScreenshotForms},
		{"r21-post-api-v1-issues-key-results-dry-run-screenshots-dry-run", "/api/v1/issues/{key}/results/dry-run", "dry-run", fieldRowStandardForms},
		{"r21-post-api-v2-issues-key-results-dry-run-screenshots-dry-run", "/api/v2/issues/{key}/results/dry-run", "dry-run", fieldRowStandardForms},
	} {
		registerIdentifierWritingBuilder(
			spec.id,
			identifierEntryKey{Method: http.MethodPost, Pattern: spec.pattern, Field: "screenshots[]", Branch: spec.branch},
			spec.forms,
			fieldRowBuildResultScreenshots,
		)
	}
}

func fieldRowBuildSessionGroup(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	trimmed := strings.TrimSpace(sent)
	basePath := "/api/v1/delivery/session-groups"
	if entry.Version == 2 {
		basePath = "/api/v2/session-groups"
	}

	warnField := strings.TrimSuffix(entry.Field, "[]")
	tag := fieldRowHashString(entry.ID + "|" + form)[:10]
	var path string
	var bodyMap map[string]any
	var groupID string

	if entry.Method == http.MethodPost {
		path = basePath
		name := "grp-" + tag
		sessions := []string{"ses-base-" + tag}
		if entry.Field == "name" {
			name = sent
		} else {
			sessions = []string{sent}
		}
		bodyMap = map[string]any{
			"name":     name,
			"sessions": sessions,
			"actor":    map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		}
	} else {
		kept := "ses-kept-" + tag
		groupID = fieldRowCreateSessionGroup(t, env.Stack, "grp-edit-"+tag, []string{kept})
		if entry.Field == "remove[]" && trimmed != "" {
			// Enforcement refuses a group create whose member holds a lone CR, as the interior
			// form's does, so each form's member is written in storage: a legacy row as the warning
			// release stored it.
			fieldRowSeedFollowerSQL(t, env.Stack, "session-group", groupID, trimmed)
		}
		path = basePath + "/" + groupID
		bodyMap = map[string]any{
			"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		}
		switch entry.Field {
		case "name":
			bodyMap["name"] = sent
		case "add[]":
			bodyMap["add"] = []string{sent}
		case "remove[]":
			bodyMap["remove"] = []string{sent}
		}
	}

	payload, err := json.Marshal(bodyMap)
	if err != nil {
		t.Fatal(err)
	}

	req := identifierBuiltRequest{
		Method:               entry.Method,
		Path:                 path,
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens(entry.Field, form, left, right),
		ExtraTables:          []string{"delivery_session_groups", "delivery_session_group_members"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: entry.Method + " " + entry.Pattern,
		ExpectedWarningField: warnField,
		AfterComparison:      fieldRowBindDynamicResponse,
	}

	if form != "only" && fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			id := groupID
			if id == "" {
				var out struct {
					ID string `json:"id"`
				}
				if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
					t.Fatalf("W decode session group: err=%v body=%s", err, string(ans.body))
				}
				id = out.ID
			}
			switch entry.Field {
			case "name":
				fieldRowAssertWarningRowExists(t, stack,
					`SELECT COUNT(*) FROM delivery_session_groups WHERE id = $1::uuid AND name = $2`,
					id, trimmed)
			case "sessions[]", "add[]":
				fieldRowAssertWarningRowExists(t, stack,
					`SELECT COUNT(*) FROM delivery_session_group_members WHERE group_id = $1::uuid AND session_id = $2`,
					id, trimmed)
			case "remove[]":
				var n int
				if err := stack.Pool.QueryRow(context.Background(),
					`SELECT COUNT(*) FROM delivery_session_group_members WHERE group_id = $1::uuid AND session_id = $2`,
					id, trimmed).Scan(&n); err != nil || n != 0 {
					t.Fatalf("W group remove did not delete member: count=%d err=%v", n, err)
				}
			}
		}
	}
	return req
}

func fieldRowBuildDeploy(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	prog := "dep-" + fieldRowHashString(entry.ID + "|" + form)[:16]
	body := map[string]any{
		"repo":               fieldRowGitHubRepo,
		"program":            prog,
		"commit":             fieldRowGitHubCommit,
		"url":                "https://deploys.example.test/runs/" + prog,
		"config_fingerprint": "fp-" + prog,
	}
	body[entry.Field] = sent
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:               http.MethodPost,
		Path:                 entry.Pattern,
		Body:                 string(payload),
		Credential:           credPersonCookie,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens(entry.Field, form, left, right),
		ExtraTables:          []string{"deploys"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "POST " + entry.Pattern,
		ExpectedWarningField: entry.Field,
		AfterComparison:      fieldRowBindDynamicResponse,
	}
	if fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			fieldRowAssertWarningRowExists(t, stack,
				`SELECT COUNT(*) FROM deploys WHERE repo = $1 AND program = $2 AND `+entry.Field+` = $3`,
				fieldRowGitHubRepo, prog, sent)
		}
	}
	// A new deploy owes the deploy.recorded events a worker appends after the answer, so B marks
	// the answer's audience unknown (partialWriteRecipients, api/results_deploys.go:177-179 at
	// d00d0711); each form's program is its own, so its deploy is new.
	req.RecipientSeeds = &identifierRecipientSeeds{Unknown: true, Actor: identifierSelectActor{Kind: "user", ID: idRefPersonEmail}}
	return req
}

func fieldRowBuildDeliverySettings(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	body := fieldRowDeliverySettingsPayload(entry.Field, sent)
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	warnField := strings.TrimSuffix(entry.Field, "[]")
	req := identifierBuiltRequest{
		Method:               http.MethodPut,
		Path:                 entry.Pattern,
		Body:                 string(payload),
		Credential:           credPersonCookie,
		SideTokens:           fieldRowSideTokens(entry.Field, form, left, right),
		ExtraTables:          []string{"delivery_settings"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "PUT " + entry.Pattern,
		ExpectedWarningField: warnField,
		AfterComparison:      fieldRowBindDynamicResponse,
		ExchangeHook:         fieldRowDeliverySettingsHook(env.Seq),
	}
	compatOnly := form == "only" && (entry.Field == "deploy_workflow_path" || entry.Field == "pr_checks_workflow_path" || entry.Field == "production_job_names[]")
	if fieldRowIsLoneCRForm(form) && !compatOnly {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			col := warnField
			if form == "only" && strings.HasSuffix(col, "_name") {
				var isNull bool
				if err := stack.Pool.QueryRow(context.Background(), `SELECT `+col+` IS NULL FROM delivery_settings`).Scan(&isNull); err != nil || !isNull {
					t.Fatalf("W optional %s only-CR should store NULL: isNull=%v err=%v", col, isNull, err)
				}
				return
			}
			want := sent
			if col == "production_job_names" || strings.HasSuffix(col, "_name") {
				want = strings.TrimSpace(sent)
			}
			var got string
			if err := stack.Pool.QueryRow(context.Background(), `SELECT array_to_string(array[`+col+`]::text[], '|') FROM delivery_settings`).Scan(&got); err != nil {
				t.Fatalf("W read delivery_settings.%s: %v", col, err)
			}
			if got != want {
				t.Fatalf("W delivery_settings.%s sha=%s, want sha=%s", col, fieldRowHashString(got)[:12], fieldRowHashString(want)[:12])
			}
		}
	}
	return req
}

// fieldRowDeliverySettingsTimes are the time columns of the delivery_settings row its answer
// carries.
var fieldRowDeliverySettingsTimes = []string{"updated_at", "last_event_at", "last_reconcile_at"}

// fieldRowDeliverySettingsHook is the exchange hook of the delivery settings case keyed seq: it
// reads each time of the one delivery_settings row, which every form of the stack rewrites, by
// table.column.
func fieldRowDeliverySettingsHook(seq int64) identifierExchangeHook {
	return identifierExchangeHook{Key: strconv.FormatInt(seq, 10), Read: func(ctx context.Context, at identifierExchangePoint) (any, error) {
		held := make([]*time.Time, len(fieldRowDeliverySettingsTimes))
		dest := make([]any, len(held))
		for i := range held {
			dest[i] = &held[i]
		}
		times := fieldRowSingletonTimes{}
		err := at.Stack.Pool.QueryRow(ctx, `SELECT `+strings.Join(fieldRowDeliverySettingsTimes, ", ")+` FROM delivery_settings`).Scan(dest...)
		switch {
		case errors.Is(err, pgx.ErrNoRows):
		case err != nil:
			return nil, err
		default:
			for i, column := range fieldRowDeliverySettingsTimes {
				if held[i] != nil {
					times["delivery_settings."+column] = *held[i]
				}
			}
		}
		return times, nil
	}}
}

func fieldRowBuildBroadcast(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	const liveSession = "idref-field-bcast-live"
	fieldRowRegisterLiveSession(t, env.Stack, liveSession, "Row15 Broadcast Target")

	payload, err := json.Marshal(map[string]any{
		"body":        fmt.Sprintf("Row15 broadcast %s %s", entry.ID, form),
		"delivery":    "btw",
		"session_ids": []string{liveSession, sent},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:               http.MethodPost,
		Path:                 entry.Pattern,
		Body:                 string(payload),
		Credential:           credPersonCookie,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens("session_ids[]", form, left, right),
		ExtraTables:          []string{"broadcasts", "messages", "message_deliveries", "delivery_intents"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "POST " + entry.Pattern,
		ExpectedWarningField: "session_ids",
		AfterComparison:      fieldRowBindBroadcastAfterComparison,
	}
	if fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			var out struct {
				ID string `json:"id"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil || out.ID == "" {
				t.Fatalf("W decode broadcast: err=%v body=%s", err, string(ans.body))
			}
			fieldRowAwaitBroadcastDeliveries(t, stack, out.ID)
			fieldRowAssertWarningRowExists(t, stack, `SELECT COUNT(*) FROM broadcasts WHERE id = $1::uuid`, out.ID)
		}
	}
	// The live session is the one recipient a session store read finds; the form's value names
	// no session, so the broadcast excludes it (resolveBroadcastTargets, api/broadcasts.go:260-278
	// at d00d0711). B answers once the message is committed, with no wait for its delivery, which the
	// relay makes after the commit (:149-156 and :370-381 at B d00d0711; the attempt is written
	// pending, :361-362 at B), so the answer names the one
	// message.created, a targeted message with no owner, and that attempt, of the message the write
	// minted, which B's answer names.
	live := liveSession
	req.RecipientSeeds = &identifierRecipientSeeds{
		Events:        []identifierSelectEvent{{Kind: "message.created", Targeted: true}},
		Actor:         identifierSelectActor{Kind: "user", ID: idRefPersonEmail},
		Deliveries:    []expectedRecipientAttempt{{Target: "session:" + liveSession, SessionID: &live, State: "pending", Delivery: "btw", Attempt: 1}},
		MintedMessage: "recipients.0.message.id",
	}
	return req
}

// fieldRowBindBroadcastAfterComparison binds a broadcast's two answers once each side's deliveries
// have left pending, then the envelope of each delivery (fieldRowBindBroadcastEnvelopes).
func fieldRowBindBroadcastAfterComparison(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
	t.Helper()
	var l, r struct {
		ID string `json:"id"`
	}
	lSent := json.Unmarshal(leftAns.body, &l) == nil && l.ID != ""
	rSent := json.Unmarshal(rightAns.body, &r) == nil && r.ID != ""
	if lSent {
		fieldRowAwaitBroadcastDeliveries(t, leftStack, l.ID)
	}
	if rSent {
		fieldRowAwaitBroadcastDeliveries(t, rightStack, r.ID)
	}
	fieldRowBindDynamicResponse(t, built, leftStack, rightStack, leftAns, rightAns, binder)
	if lSent && rSent {
		fieldRowBindBroadcastEnvelopes(t, leftStack, rightStack, l.ID, r.ID, binder)
	}
}

type fieldRowBroadcastMessage struct {
	id, target string
	envelopes  map[int]string
}

// fieldRowBroadcastMessages reads the messages broadcastID sent, in their broadcast position, each
// with the envelope id of every delivery attempt the listener answered one for.
func fieldRowBroadcastMessages(t testing.TB, stack *identifierRoleStack, broadcastID string) []fieldRowBroadcastMessage {
	t.Helper()
	rows, err := stack.Pool.Query(context.Background(), `
		SELECT m.id::text, coalesce(m.target, ''), md.attempt, md.envelope_id
		FROM messages m LEFT JOIN message_deliveries md ON md.message_id = m.id
		WHERE m.broadcast_id = $1::uuid
		ORDER BY m.broadcast_position, m.id, md.attempt`, broadcastID)
	if err != nil {
		t.Fatalf("%s read the deliveries of broadcast %s: %v", stack.Role, broadcastID, err)
	}
	defer rows.Close()
	var out []fieldRowBroadcastMessage
	for rows.Next() {
		var id, target string
		var attempt *int
		var envelope *string
		if err := rows.Scan(&id, &target, &attempt, &envelope); err != nil {
			t.Fatalf("%s read a delivery of broadcast %s: %v", stack.Role, broadcastID, err)
		}
		if len(out) == 0 || out[len(out)-1].id != id {
			out = append(out, fieldRowBroadcastMessage{id: id, target: target, envelopes: map[int]string{}})
		}
		if attempt != nil && envelope != nil {
			out[len(out)-1].envelopes[*attempt] = *envelope
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s read the deliveries of broadcast %s: %v", stack.Role, broadcastID, err)
	}
	return out
}

// fieldRowBindBroadcastEnvelopes binds the envelope id of each delivery the two broadcasts made,
// which the listener also publishes the message under as its event_id, to its counterpart: the
// messages pair by broadcast position where they name one target, and their deliveries by attempt.
func fieldRowBindBroadcastEnvelopes(t testing.TB, leftStack, rightStack *identifierRoleStack, leftID, rightID string, binder *identifierIDBinder) {
	t.Helper()
	lMsgs := fieldRowBroadcastMessages(t, leftStack, leftID)
	rMsgs := fieldRowBroadcastMessages(t, rightStack, rightID)
	if len(lMsgs) != len(rMsgs) {
		return
	}
	for i, l := range lMsgs {
		r := rMsgs[i]
		if l.target != r.target {
			continue
		}
		if err := binder.BindPair(l.id, r.id, "messages.id"); err != nil {
			t.Fatalf("bind broadcast message %d: %v", i, err)
		}
		for attempt, lEnv := range l.envelopes {
			if rEnv, ok := r.envelopes[attempt]; ok {
				if err := binder.BindPair(lEnv, rEnv, "message_deliveries.envelope_id"); err != nil {
					t.Fatalf("bind the envelope of attempt %d of broadcast message %d: %v", attempt, i, err)
				}
			}
		}
	}
}

func fieldRowBuildDismissed(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)
	issueKey, _ := fieldRowCreateIssue(t, env.Stack, project, fmt.Sprintf("Row16 dismissed %s", form))
	payload, err := json.Marshal(map[string]any{
		"dismissed": []string{sent},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:               http.MethodPut,
		Path:                 "/api/v1/me/issues/" + issueKey + "/state",
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		SideTokens:           fieldRowSideTokens("dismissed[]", form, left, right),
		ExtraTables:          []string{"user_issue_state"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "PUT /api/v1/me/issues/{key}/state",
		ExpectedWarningField: "dismissed",
		AfterComparison:      fieldRowBindDynamicResponse,
	}
	if fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			fieldRowAssertWarningRowExists(t, stack,
				`SELECT COUNT(*) FROM user_issue_state WHERE issue_key = $1 AND dismissed->>0 = $2`,
				issueKey, sent)
		}
	}
	return req
}

func fieldRowBuildPinnedItems(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)
	issueKey, _ := fieldRowCreateIssue(t, env.Stack, project, fmt.Sprintf("Row17 pinned %s %s", entry.Branch, form))

	var path string
	var bodyMap map[string]any
	if entry.Branch == "items:issue" {
		path = "/api/v2/me/marks"
		bodyMap = map[string]any{
			"items": []map[string]any{
				{"kind": "issue", "id": issueKey, "pinned_items": []string{sent}},
			},
		}
	} else {
		path = "/api/v2/me/marks/issue/" + issueKey
		bodyMap = map[string]any{
			"pinned_items": []string{sent},
		}
	}
	payload, err := json.Marshal(bodyMap)
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:               http.MethodPatch,
		Path:                 path,
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens(entry.Field, form, left, right),
		ExtraTables:          []string{"user_issue_state"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "PATCH " + entry.Pattern,
		ExpectedWarningField: "pinned_items",
		AfterComparison:      fieldRowBindDynamicResponse,
	}
	if fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			fieldRowAssertWarningRowExists(t, stack,
				`SELECT COUNT(*) FROM user_issue_state WHERE issue_key = $1 AND dismissed->>0 = $2`,
				issueKey, sent)
		}
	}
	return req
}

func fieldRowBuildInterrupt(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	sessionID := fieldRowDeterministicUUID("row18-interrupt|" + entry.ID)
	fieldRowEnsureInterruptResponder(t, env.Stack, sessionID)

	beforeLen := len(env.Stack.Process.Output.String())
	path := fmt.Sprintf("/api/v%d/agents/%s/interrupts", entry.Version, sessionID)
	payload, err := json.Marshal(map[string]any{
		"turn_id": sent,
	})
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:               http.MethodPost,
		Path:                 path,
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens("turn_id", form, left, right),
		ExtraTables:          []string{"messages", "message_deliveries", "delivery_intents"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "POST " + entry.Pattern,
		ExpectedWarningField: "turn_id",
		AfterComparison: func(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
			t.Helper()
			fieldRowAwaitStopLog(t, rightStack, beforeLen)
			fieldRowBindDynamicResponse(t, built, leftStack, rightStack, leftAns, rightAns, binder)
		},
	}
	if fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			fieldRowAwaitStopLog(t, stack, beforeLen)
			var resp struct {
				TurnID  string `json:"turn_id"`
				Outcome string `json:"outcome"`
			}
			if err := json.Unmarshal(ans.body, &resp); err != nil || resp.TurnID != sent || resp.Outcome != "stopped" {
				t.Fatalf("W interrupt answer mismatch: err=%v outcome=%q", err, resp.Outcome)
			}
		}
	}
	// The stop reaches the session as an agent stream frame with no event, so B marks the answer's
	// audience unknown (partialWriteRecipients, api/agent_interrupts.go:137 at d00d0711).
	req.RecipientSeeds = &identifierRecipientSeeds{Unknown: true, Actor: identifierSelectActor{Kind: "user", ID: idRefPersonEmail}}
	return req
}

func fieldRowBuildDesignGates(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)
	issueKey, _ := fieldRowCreateIssue(t, env.Stack, project, fmt.Sprintf("Row19 gates %s", form))

	gates := []map[string]any{{"step": "spec", "artifact_id": sent}}
	var path string
	var bodyMap map[string]any
	if entry.Version == 1 {
		path = "/api/v1/issues/" + issueKey + "/design-gates"
		bodyMap = map[string]any{
			"gates": gates,
			"actor": map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		}
	} else {
		path = "/api/v2/issues/" + issueKey
		bodyMap = map[string]any{
			"design_gates": gates,
			"actor":        map[string]string{"kind": "session", "id": idRefSharedAgentSess},
		}
	}
	payload, err := json.Marshal(bodyMap)
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:               entry.Method,
		Path:                 path,
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens(entry.Field, form, left, right),
		ExtraTables:          []string{"design_gates", "design_gate_changes", "design_gate_publications"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: entry.Method + " " + entry.Pattern,
		ExpectedWarningField: "artifact_id",
		AfterComparison:      fieldRowBindDesignGatePublishAfterComparison,
	}
	if entry.Version == 2 {
		req.AfterComparison = fieldRowBindDesignGatesIssueAfterComparison
	}
	if fieldRowIsLoneCRForm(form) {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			fieldRowAssertWarningRowExists(t, stack,
				`SELECT COUNT(*) FROM design_gates WHERE issue = $1 AND step = 'spec' AND artifact_id = $2`,
				issueKey, sent)
		}
	}
	return req
}

// fieldRowBindDesignGatePublishAfterComparison is fieldRowBindIssueAfterComparison for a design gate
// publish, whose answer carries the published_at of the publication row its own transaction writes,
// that row's clock_timestamp() (writeDesignGates, api/issue_design_gates.go:202 at B d00d0711, :204
// at H). Each side's value binds to its own row of the issue its own answer names, read on its own
// database, and to its own window; W writes no such row and answers no such member.
func fieldRowBindDesignGatePublishAfterComparison(t testing.TB, built *identifierBuiltRequest, leftStack, rightStack *identifierRoleStack, leftAns, rightAns httpAnswer, binder *identifierIDBinder) {
	t.Helper()
	fieldRowBindIssueAfterComparison(t, built, leftStack, rightStack, leftAns, rightAns, binder)
	lAt, lOK := fieldRowDesignGatePublishedAt(t, leftStack, leftAns)
	rAt, rOK := fieldRowDesignGatePublishedAt(t, rightStack, rightAns)
	if !lOK || !rOK {
		return
	}
	if built.TimestampPaths == nil {
		built.TimestampPaths = map[string]identifierTimestampBinding{}
	}
	built.TimestampPaths["$.published_at"] = identifierTimestampBinding{
		SourceColumn: "design_gate_publications.published_at", LeftExpected: lAt, RightExpected: rAt,
	}
}

// fieldRowDesignGatePublishedAt is the published_at of stack's own publication row of the issue ans
// names, and false for an answer that carries no published_at.
func fieldRowDesignGatePublishedAt(t testing.TB, stack *identifierRoleStack, ans httpAnswer) (time.Time, bool) {
	t.Helper()
	var answer struct {
		Issue       string     `json:"issue"`
		PublishedAt *time.Time `json:"published_at"`
	}
	if json.Unmarshal(ans.body, &answer) != nil || answer.Issue == "" || answer.PublishedAt == nil {
		return time.Time{}, false
	}
	var at time.Time
	if err := stack.Pool.QueryRow(context.Background(), `SELECT published_at FROM design_gate_publications WHERE issue = $1`, answer.Issue).Scan(&at); err != nil {
		t.Fatalf("%s read the design gate publication of %s: %v", stack.Role, answer.Issue, err)
	}
	return at, true
}

func fieldRowBuildProjectController(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	sent := fieldRowFormValue(form, left, right)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)
	path := fmt.Sprintf("/api/v%d/projects/%s/controller", entry.Version, project)
	rev := fieldRowNextControllerRev(env.Stack, project)
	// A status_session goes with session null, so it alone names the controller.
	body := map[string]any{"session": sent, "revision": rev}
	if entry.Field == "status_session" {
		body["session"], body["status_session"] = nil, sent
	}
	payload, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}

	cred := credPersonCookie
	var headers http.Header
	if entry.Branch == "daemon" {
		cred = credUnauthenticated
		headers = fieldRowDaemonHeaders(t, env.Stack, project, http.MethodPut, path)
	}

	req := identifierBuiltRequest{
		Method:               http.MethodPut,
		Path:                 path,
		Body:                 string(payload),
		Headers:              headers,
		Credential:           cred,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens(entry.Field, form, left, right),
		ExtraTables:          []string{"project_controllers"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "PUT " + entry.Pattern,
		ExpectedWarningField: entry.Field,
		AfterComparison:      fieldRowBindDynamicResponse,
	}
	if entry.Branch == "daemon" && form == "interior" {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			fieldRowAssertWarningRowExists(t, stack,
				`SELECT COUNT(*) FROM project_controllers WHERE project_key = $1 AND `+entry.Field+` = $2 AND published_`+entry.Field+` = $2`,
				project, sent)
		}
	}
	return req
}

func fieldRowBuildResultScreenshots(t *testing.T, env *identifierCaseEnv, entry identifierInventoryEntry, form string) identifierBuiltRequest {
	t.Helper()
	left, right := fieldRowTokens(entry.ID + "-" + form)
	project := fieldRowIsolatedProject(t, env.Stack, entry.ID, form, env.Seq)
	issueKey, _ := fieldRowCreateIssue(t, env.Stack, project, fmt.Sprintf("Row21 results %s %s", entry.Branch, form))
	fieldRowUploadDocument(t, env.Stack, issueKey, "verification.md", fieldRowTwoChecks)

	var sent string
	if entry.Branch == "recording" {
		_, slug := fieldRowUploadImage(t, env.Stack, issueKey, "shot.png")
		shotRef := "dispatch://" + issueKey + "/artifact/" + slug
		sent = fieldRowShotFormValue(form, shotRef, left, right)
	} else {
		sent = fieldRowFormValue(form, left, right)
	}

	path := fmt.Sprintf("/api/v%d/issues/%s/results", entry.Version, issueKey)
	if entry.Branch == "dry-run" {
		path += "/dry-run"
	}
	payload, err := json.Marshal(map[string]any{
		"check":            "k1",
		"verdict":          "pass",
		"commit":           fieldRowGitHubCommit,
		"negative_control": "Removed the guard and watched the check fail.",
		"screenshots":      []string{sent},
		"actor":            map[string]string{"kind": "session", "id": idRefSharedAgentSess},
	})
	if err != nil {
		t.Fatal(err)
	}
	req := identifierBuiltRequest{
		Method:               http.MethodPost,
		Path:                 path,
		Body:                 string(payload),
		Credential:           credPersonalPerson,
		IdempotencyKey:       fieldRowIdemKey(entry, form, env.Seq),
		SideTokens:           fieldRowSideTokens("screenshots[]", form, left, right),
		ExtraTables:          []string{"check_results"},
		ExpectWarning:        fieldRowIsLoneCRForm(form),
		ExpectedWarningRoute: "POST " + entry.Pattern,
		ExpectedWarningField: "screenshots",
		AfterComparison:      fieldRowBindDynamicResponse,
	}
	if entry.Branch == "recording" && slices.ContainsFunc(entry.Compat, func(c identifierInventoryCompat) bool { return c.Form == form }) {
		// The refusal names the screenshot through lonecr.Diagnostic (api/results.go), which writes
		// LoneCRWords for a value that holds a lone carriage return.
		req.R4Permissions = append(req.R4Permissions, identifierR4TransformPermission("$.error", r4PermittedTransform{
			RuleID: "R4/whole-identifier", Kind: r4TransformWholeIdentifier, Slot: sent, Quoted: true,
		}))
	}
	if entry.Branch == "recording" && (form == "after-ref" || form == "after-ref-tail") {
		req.AfterWarningWrite = func(t *testing.T, stack *identifierRoleStack, ans httpAnswer) {
			t.Helper()
			var out struct {
				Result struct {
					ID          string   `json:"id"`
					Screenshots []string `json:"screenshots"`
				} `json:"result"`
			}
			if err := json.Unmarshal(ans.body, &out); err != nil || out.Result.ID == "" {
				t.Fatalf("W decode result: err=%v body=%s", err, string(ans.body))
			}
			var stored []string
			if err := stack.Pool.QueryRow(context.Background(), `SELECT screenshots FROM check_results WHERE id = $1::uuid`, out.Result.ID).Scan(&stored); err != nil {
				t.Fatalf("W query check_results screenshots: %v", err)
			}
			if !slices.Equal(stored, []string{sent}) {
				t.Fatalf("W check_results did not store exact screenshot")
			}
		}
	}
	return req
}

// TestFieldRowBroadcastEnvelopesBindTheirOwnDeliveries holds the envelope pairs a broadcast's
// AfterComparison binds to each side's own deliveries: the envelope of each attempt binds in its
// message_deliveries row and as the event_id of the notification published under it, and another
// message's envelope, another attempt's, or a value no delivery holds fails.
func TestFieldRowBroadcastEnvelopesBindTheirOwnDeliveries(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	type delivery struct {
		message, session, envelope string
		attempt                    int
	}
	type seeded struct {
		stack      *identifierRoleStack
		broadcast  string
		deliveries []delivery
	}
	seed := func(role string) seeded {
		t.Helper()
		database := storetest.Open(t)
		pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		s := seeded{stack: &identifierRoleStack{Role: role, Pool: pool}}
		if err := pool.QueryRow(ctx, `
			insert into broadcasts (author, body, delivery) values ('{"kind":"user","id":"ada@example.test"}', 'Envelope broadcast', 'btw')
			returning id::text
		`).Scan(&s.broadcast); err != nil {
			t.Fatalf("seed broadcast: %v", err)
		}
		for position, session := range []string{"idref-field-bcast-live", "idref-field-bcast-other"} {
			var message string
			if err := pool.QueryRow(ctx, `
				insert into messages (author, body, target, broadcast_id, broadcast_position)
				values ('{"kind":"user","id":"ada@example.test"}', 'Envelope broadcast', $1, $2::uuid, $3) returning id::text
			`, "session:"+session, s.broadcast, position).Scan(&message); err != nil {
				t.Fatalf("seed the message to %s: %v", session, err)
			}
			attempts := 1
			if position == 0 {
				attempts = 2
			}
			for attempt := 1; attempt <= attempts; attempt++ {
				envelope := fieldRowHashString(fmt.Sprintf("%s|%s|%d", role, session, attempt))[:32]
				if _, err := pool.Exec(ctx, `
					insert into message_deliveries (message_id, attempt, delivery, session_id, state, envelope_id)
					values ($1::uuid, $2, 'btw', $3, 'sent', $4)
				`, message, attempt, session, envelope); err != nil {
					t.Fatalf("seed attempt %d to %s: %v", attempt, session, err)
				}
				s.deliveries = append(s.deliveries, delivery{message: message, session: session, envelope: envelope, attempt: attempt})
			}
		}
		return s
	}
	left, right := seed("W"), seed("B")
	start := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	effects := func(win identifierTimeWindow, s seeded, rowEnvelopes, eventIDs []string) *identifierRequestEffectDelta {
		t.Helper()
		rows := make([]r4TableRow, 0, len(s.deliveries))
		calls := make([]map[string]any, 0, len(s.deliveries))
		for i, d := range s.deliveries {
			rows = append(rows, r4TableRow{
				Key: fmt.Sprintf("message_id=%s,attempt=%d", d.message, d.attempt),
				Columns: map[string]any{"operation": "added", "after": map[string]any{
					"message_id": d.message, "attempt": json.Number(strconv.Itoa(d.attempt)), "delivery": "btw",
					"session_id": d.session, "state": "sent", "envelope_id": rowEnvelopes[i],
				}},
			})
			data, err := json.Marshal(map[string]any{"event_id": eventIDs[i], "session_id": d.session, "body": "Envelope broadcast"})
			if err != nil {
				t.Fatal(err)
			}
			calls = append(calls, map[string]any{
				"stream": "S", "sequence": json.Number(strconv.Itoa(i + 1)), "subject": "notifications.agent." + d.session,
				"headers": map[string]any{}, "data": identifierEffectPayload(data),
			})
		}
		return &identifierRequestEffectDelta{
			Tables: map[string][]r4TableRow{"message_deliveries": rows}, Probes: map[string]int64{},
			Calls: map[string][]map[string]any{"nats": calls}, Window: win,
		}
	}
	own := func(s seeded) []string {
		out := make([]string, len(s.deliveries))
		for i, d := range s.deliveries {
			out[i] = d.envelope
		}
		return out
	}
	compare := func(rowEnvelopes, eventIDs []string) identifierComparisonResult {
		t.Helper()
		binder := newIdentifierIDBinder()
		created := func(s seeded) httpAnswer {
			return httpAnswer{status: http.StatusCreated, body: []byte(`{"id":"` + s.broadcast + `","recipients":[]}` + "\n")}
		}
		built := identifierBuiltRequest{Method: http.MethodPost, Path: "/api/v2/broadcasts"}
		fieldRowBindBroadcastAfterComparison(t, &built, left.stack, right.stack, created(left), created(right), binder)
		answer := func(d *identifierRequestEffectDelta) identifierObservedAnswer {
			return identifierObservedAnswer{Method: http.MethodPost, Status: http.StatusCreated, Header: http.Header{}, Body: []byte("{}"), Window: d.Window, RequestEffects: d}
		}
		return compareIdentifierAnswersUnrecorded(
			answer(effects(lWin, left, own(left), own(left))),
			answer(effects(rWin, right, rowEnvelopes, eventIDs)),
			identifierComparisonConfig{Mode: compareWToB, IDBinder: binder},
		)
	}
	replaced := func(at int, value string) []string {
		out := own(right)
		out[at] = value
		return out
	}

	t.Run("each-delivery's-own-envelope-binds", func(t *testing.T) {
		if res := compare(own(right), own(right)); !res.Equal {
			t.Fatalf("the envelope of each side's own delivery must bind: %v", res.Differences)
		}
	})
	t.Run("another-message's-envelope-fails", func(t *testing.T) {
		res := compare(replaced(0, right.deliveries[2].envelope), own(right))
		if res.Equal {
			t.Fatal("a delivery row holding the envelope of another message's delivery passed")
		}
		t.Logf("rejected another message's envelope: %v", res.Differences)
	})
	t.Run("another-attempt's-envelope-fails", func(t *testing.T) {
		res := compare(replaced(0, right.deliveries[1].envelope), own(right))
		if res.Equal {
			t.Fatal("a delivery row holding the envelope of the message's other attempt passed")
		}
		t.Logf("rejected another attempt's envelope: %v", res.Differences)
	})
	t.Run("an-event-id-no-delivery-holds-fails", func(t *testing.T) {
		res := compare(own(right), replaced(0, fieldRowHashString("no delivery")[:32]))
		if res.Equal {
			t.Fatal("a notification whose event_id no delivery holds passed")
		}
		t.Logf("rejected an unheld event_id: %v", res.Differences)
	})
}

// TestFieldRowSingletonTimesBindTheirOwnRequestsRead holds the updated_at a delivery settings answer
// carries to the one delivery_settings row, which every form of a stack rewrites, as the case's
// exchange hook read it on each side's own stack right after that side's own request. The time a
// later form wrote, the other side's time, and a time no read or only a failed read holds each
// leave it unbound or unmatched, a difference.
func TestFieldRowSingletonTimesBindTheirOwnRequestsRead(t *testing.T) {
	t.Parallel()
	const seq = 3242040
	start := time.Date(2026, 12, 15, 9, 0, 0, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(2 * time.Second)}
	rWin := identifierTimeWindow{Start: start.Add(time.Minute), End: start.Add(time.Minute + 2*time.Second)}
	lAt, rAt := lWin.Start.Add(time.Second), rWin.Start.Add(time.Second)
	lLater, rLater := lAt.Add(30*time.Minute), rAt.Add(30*time.Minute)
	hook := fieldRowDeliverySettingsHook(seq)
	own := func(at time.Time) []identifierExchangeRead {
		return []identifierExchangeRead{{Method: http.MethodPut, Moment: identifierAfterExchange, Value: fieldRowSingletonTimes{"delivery_settings.updated_at": at}}}
	}
	failed := own(rAt)
	failed[0].Err = errors.New("read failed")
	answer := func(at time.Time) []byte {
		body := fieldRowDeliverySettingsPayload("deploy_workflow_path", ".github/workflows/deploy.yml")
		delete(body, "actor")
		body["last_event_at"], body["last_reconcile_at"], body["last_error"] = nil, nil, nil
		body["updated_by"] = map[string]string{"kind": "user", "id": idRefPersonEmail}
		body["updated_at"] = at.Format(time.RFC3339Nano)
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		return append(b, '\n')
	}
	// compare binds the two answers from the reads each stack holds for the case. Each stack also
	// holds what a later form left in the row, under that form's own key, which a read when the
	// comparison runs would find.
	compare := func(t *testing.T, lReads, rReads []identifierExchangeRead) identifierComparisonResult {
		t.Helper()
		lStack, rStack := &identifierRoleStack{Role: "W"}, &identifierRoleStack{Role: "B"}
		for _, side := range []struct {
			stack *identifierRoleStack
			reads []identifierExchangeRead
			later time.Time
		}{{lStack, lReads, lLater}, {rStack, rReads, rLater}} {
			side.stack.keepExchangeRead(strconv.Itoa(seq+1), own(side.later)[0])
			for _, read := range side.reads {
				side.stack.keepExchangeRead(hook.Key, read)
			}
		}
		lBody, rBody := answer(lAt), answer(rAt)
		built := identifierBuiltRequest{Method: http.MethodPut, Path: "/api/v1/settings/delivery", ExchangeHook: hook}
		binder := newIdentifierIDBinder()
		fieldRowBindDynamicResponse(t, &built, lStack, rStack, httpAnswer{status: http.StatusOK, body: lBody}, httpAnswer{status: http.StatusOK, body: rBody}, binder)
		return actRowCompareEffects(actRowEffectAnswer(lBody, nil, lWin, nil, nil), actRowEffectAnswer(rBody, nil, rWin, nil, nil), built, binder)
	}

	t.Run("each-side's-own-read-binds", func(t *testing.T) {
		res := compare(t, own(lAt), own(rAt))
		if !res.Equal || !slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
			return b.Path == "$.updated_at" && b.Source == "delivery_settings.updated_at"
		}) {
			t.Fatalf("the time each side's own request left in the row must bind $.updated_at: %v", res.Differences)
		}
	})
	for _, c := range []struct {
		name        string
		left, right []identifierExchangeRead
		want        string
	}{
		{"a-later-form's-time-fails", own(lLater), own(rAt), "left timestamp"},
		{"the-other-side's-time-fails", own(lAt), own(lAt), "right timestamp"},
		{"no-read-fails", own(lAt), nil, "value mismatch"},
		{"a-failed-read-fails", own(lAt), failed, "value mismatch"},
	} {
		t.Run(c.name, func(t *testing.T) {
			res := compare(t, c.left, c.right)
			if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "$.updated_at "+c.want) }) {
				t.Fatalf("$.updated_at must stay a difference (%s): %v", c.want, res.Differences)
			}
		})
	}
}

// TestFieldRowDesignGatePublishedAtBindsItsOwnPublication holds the published_at a design gate
// publish answers to the publication row of the issue each side's own answer names, on that side's
// own database and inside that side's own window, and the Content-Length the time's text lengthens
// to the bodies the binding makes equal. The issue's binder alone, another issue's publication time,
// the other side's time and a time of the side's own row outside its window each leave
// $.published_at a difference.
func TestFieldRowDesignGatePublishedAtBindsItsOwnPublication(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	start := time.Date(2026, 12, 20, 6, 8, 50, 0, time.UTC)
	lWin := identifierTimeWindow{Start: start, End: start.Add(200 * time.Millisecond)}
	rWin := identifierTimeWindow{Start: start.Add(-8 * time.Second), End: start.Add(-8*time.Second + 200*time.Millisecond)}
	// Go writes the left time with five digits of fraction and the right with six, so the two bodies
	// differ in length by the time's text alone.
	lAt, rAt := lWin.Start.Add(102290*time.Microsecond), rWin.Start.Add(103514*time.Microsecond)
	type side struct {
		stack *identifierRoleStack
		other time.Time
	}
	open := func(role string, at time.Time) side {
		t.Helper()
		database := storetest.Open(t)
		pool, err := pgxpool.New(ctx, database.Pool.Config().ConnString())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		other := at.Add(-time.Second)
		for _, statement := range []string{
			`insert into projects (key, name, default_assignee) values ('FRDG', 'FRDG', 'alice'), ('FRDH', 'FRDH', 'alice')`,
			`insert into issues (key, project_key, number, title, created_by, rank) values
				('FRDG-1', 'FRDG', 1, 'Row19 gates', '{"kind":"session","id":"s"}', 'U'),
				('FRDH-1', 'FRDH', 1, 'Another case''s', '{"kind":"session","id":"s"}', 'V')`,
		} {
			if _, err := pool.Exec(ctx, statement); err != nil {
				t.Fatalf("%s: seed the issues: %v", role, err)
			}
		}
		if _, err := pool.Exec(ctx, `insert into design_gate_publications (issue, published_at) values ('FRDG-1', $1), ('FRDH-1', $2)`, at, other); err != nil {
			t.Fatalf("%s: seed the publications: %v", role, err)
		}
		return side{stack: &identifierRoleStack{Role: role, Pool: pool}, other: other}
	}
	left, right := open("B", lAt), open("H", rAt)
	type afterComparison func(testing.TB, *identifierBuiltRequest, *identifierRoleStack, *identifierRoleStack, httpAnswer, httpAnswer, *identifierIDBinder)
	compare := func(t *testing.T, bind afterComparison, lSent, rSent time.Time) identifierComparisonResult {
		t.Helper()
		body := func(at time.Time) []byte {
			return []byte(`{"issue":"FRDG-1","gates":[{"step":"spec","artifact_id":"FL834BC7L-clean-FRFF5A78R","holds":null}],"open":null,"published_at":"` +
				at.Format(time.RFC3339Nano) + `","write_recipients":{"known":true,"items":[],"event_ids":[]}}` + "\n")
		}
		lBody, rBody := body(lSent), body(rSent)
		built := identifierBuiltRequest{Method: http.MethodPut, Path: "/api/v1/issues/FRDG-1/design-gates"}
		binder := newIdentifierIDBinder()
		bind(t, &built, left.stack, right.stack, httpAnswer{status: http.StatusOK, body: lBody}, httpAnswer{status: http.StatusOK, body: rBody}, binder)
		length := func(b []byte) http.Header { return http.Header{"Content-Length": {strconv.Itoa(len(b))}} }
		return compareIdentifierAnswersUnrecorded(actRowEffectAnswer(lBody, length(lBody), lWin, nil, nil), actRowEffectAnswer(rBody, length(rBody), rWin, nil, nil),
			identifierComparisonConfig{Mode: compareBToH, IDBinder: binder, IDPaths: built.IDPaths, TimestampPaths: built.TimestampPaths})
	}
	bound := func(res identifierComparisonResult, path, kind, source string) bool {
		return slices.ContainsFunc(res.Bindings, func(b identifierBindingRecord) bool {
			return b.Path == path && b.Kind == kind && (source == "" || b.Source == source)
		})
	}
	t.Run("each-side's-own-publication-binds", func(t *testing.T) {
		res := compare(t, fieldRowBindDesignGatePublishAfterComparison, lAt, rAt)
		if !res.Equal || !bound(res, "$.published_at", "timestamp", "design_gate_publications.published_at") || !bound(res, "header:Content-Length", "derived-content-length", "") {
			t.Fatalf("each side's own publication time must bind $.published_at to its row and window and derive Content-Length: %v (bindings %v)", res.Differences, res.Bindings)
		}
	})
	unbound := func(t *testing.T, res identifierComparisonResult, want string) {
		t.Helper()
		if res.Equal || !slices.ContainsFunc(res.Differences, func(d string) bool { return strings.HasPrefix(d, "$.published_at "+want) }) {
			t.Fatalf("$.published_at must stay a difference (%s): %v", want, res.Differences)
		}
		t.Logf("differences: %v", res.Differences)
	}
	t.Run("the-issue's-binder-alone-fails", func(t *testing.T) {
		unbound(t, compare(t, fieldRowBindIssueAfterComparison, lAt, rAt), "value mismatch")
	})
	t.Run("another-issue's-publication-fails", func(t *testing.T) {
		unbound(t, compare(t, fieldRowBindDesignGatePublishAfterComparison, lAt, right.other), "right timestamp")
	})
	t.Run("the-other-side's-time-fails", func(t *testing.T) {
		unbound(t, compare(t, fieldRowBindDesignGatePublishAfterComparison, rAt, lAt), "left timestamp")
	})
	t.Run("a-time-outside-its-window-fails", func(t *testing.T) {
		late := lWin.End.Add(time.Minute)
		if _, err := left.stack.Pool.Exec(ctx, `update design_gate_publications set published_at = $1 where issue = 'FRDG-1'`, late); err != nil {
			t.Fatal(err)
		}
		unbound(t, compare(t, fieldRowBindDesignGatePublishAfterComparison, late, rAt), "left timestamp")
	})
}
