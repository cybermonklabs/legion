package api

import (
	"context"
	"fmt"
	"math/rand/v2"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
)

func TestNewLinksBesideAsManyAsABodyHoldsAreDecidedAtTheCall(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	person := rig.class(t, "person-broker")
	nearTheBound := func(status int) matrixWant {
		return matrixWant{verdict: "at-call", reason: "RULE_AT_CALL", code: "REQUEST_TOO_LARGE", status: status}
	}
	for _, row := range []struct {
		issue string
		held  int
		want  matrixWant
	}{
		{capabilityTitled, 0, wantAllowed()},
		{capabilityPriorityTwo, 20, wantAllowed()},
		{capabilityControlled, 980, nearTheBound(http.StatusOK)},
		{capabilityKeyedPriority, 1100, nearTheBound(http.StatusRequestEntityTooLarge)},
	} {
		name := fmt.Sprintf("a link beside the %d that %s holds", row.held, row.issue)
		sent := make([]any, 0, row.held+1)
		for index := range row.held {
			sent = append(sent, map[string]any{"url": fmt.Sprintf("https://example.com/%s/%04d/%s", row.issue, index, strings.Repeat("x", 980)), "kind": "url"})
		}
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			seedExec(t, twin.database, name, `insert into issue_external_links (issue_key, url, kind)
				select $1::text, format('https://example.com/%s/%s/%s', $1::text, lpad(nth::text, 4, '0'), repeat('x', 980)), 'url' from generate_series(0, $2::integer - 1) nth`,
				row.issue, row.held)
		}
		added := "https://example.com/added/" + row.issue
		step := oneStep(t, name, rig.ask(t, person, "dispatch_issue_update", map[string]string{"issue": row.issue}, map[string]any{"external_links": []any{added}}).answer)
		if step.Verdict != row.want.verdict || step.Reason != row.want.reason || step.Code != row.want.code {
			t.Errorf("%s: the check answered %+v, want %s", name, step, row.want)
		}
		call := commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + row.issue,
			body: map[string]any{"external_links": append(sent, map[string]any{"url": added})}}.serve(t, rig.call, person)
		requireStepAsCall(t, name, step, call, row.want)
	}
}

func TestAReopenThatReadsWhatANewerBuildWroteIsDecidedAtTheCall(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	browser, session := rig.class(t, "browser"), rig.class(t, "person-broker")
	newer := matrixWant{verdict: "at-call", reason: "RULE_AT_CALL", code: "DOC_NEWER_CONTENT", status: http.StatusConflict}
	for _, row := range []struct {
		name                       string
		approved, requested, newer bool
		want                       matrixWant
	}{
		{name: "an approved document that a newer build then wrote", approved: true, newer: true, want: newer},
		{name: "a document whose approval is asked for, that a newer build then wrote", requested: true, newer: true, want: newer},
		{name: "an approved document that this build then wrote", approved: true, want: wantAllowed()},
		{name: "a document that a newer build wrote and nobody approved", newer: true, want: wantAllowed()},
	} {
		var key string
		for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
			serve := func(what string, class credentialClass, method, path string, body any, status int) *httptest.ResponseRecorder {
				t.Helper()
				response := twin.serve(class.request(t, method, path, body))
				requireTaken(t, row.name+": "+what, response, status)
				return response
			}
			issue := createdIssue(t, row.name, serve("file the issue", browser, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": brokerTestProject, "title": row.name, "spec": "The first text.\n", "force": true}, http.StatusCreated))
			key = issue.Key
			if row.approved {
				serve("approve its document", browser, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/reviews",
					map[string]any{"state": "approved"}, http.StatusCreated)
			}
			if row.requested {
				serve("ask for its document's approval", session, http.MethodPost, "/api/v1/artifacts/"+issue.PrimaryArtifactID+"/approval-requests",
					map[string]any{"summary": "The first text is ready."}, http.StatusCreated)
			}
			serve("close it", browser, http.MethodPatch, "/api/v1/issues/"+key, map[string]any{"status": "done"}, http.StatusOK)
			insertDeclaredVersion(t, twin.database, issue.PrimaryArtifactID, 2, "The second text.\n", declaredVariant{name: row.name, unknown: row.newer})
		}
		targets, policy := map[string]string{"issue": key}, map[string]any{"status": "todo"}
		step := oneStep(t, row.name, rig.ask(t, session, "dispatch_issue_update", targets, policy).answer)
		if step.Verdict != row.want.verdict || step.Reason != row.want.reason || step.Code != row.want.code {
			t.Errorf("%s: the check answered %+v, want %s", row.name, step, row.want)
		}
		requireStepAsCall(t, row.name, step, rig.makeCall(t, session, "dispatch_issue_update", callArguments(targets, policy), nil), row.want)
	}
}

// No command that the check plans answers an ask, so the step is built here.
func TestAnAnswerOfAnApproveOnlyTokenIsJudgedAsItsGateRefusesIt(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	const name = "PUT /api/v2/asks/{id}/state"
	const open, resolved, hidden, missing = "ca5e0000-0000-4000-8000-000000000001", "ca5e0000-0000-4000-8000-000000000002",
		"ca5e0000-0000-4000-8000-000000000003", "ca5e0000-0000-4000-8000-000000000004"
	for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
		seedExec(t, twin.database, "the asks", `insert into asks (id, issue_key, author, question, state, resolution)
			select id::uuid, issue_key, $1::jsonb, 'Which way?', state, resolution::jsonb from (values
				($2, $5, 'open', null),
				($3, $5, 'resolved', '{"kind":"resolved","reason":"Settled.","actor":{"kind":"user","id":"alice"},"at":"2026-12-28T00:00:00Z"}'),
				($4, $6, 'open', null)) as ask(id, issue_key, state, resolution)`,
			idPrefixAuthor, open, resolved, hidden, capabilityTitled, capabilityPrivateIssue)
	}
	class := rig.class(t, "approve-only")
	var route *apiRoute
	for _, mounted := range rig.check.served.routes() {
		if mounted.Method+" "+mounted.Pattern == name {
			route = &mounted
		}
	}
	if route == nil {
		t.Fatalf("the table mounts no %s", name)
	}
	ctx := context.Background()
	tx, err := rig.check.database.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatalf("begin the check's transaction: %v", err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var asked *http.Request
	withAPIVersion(apiV2, func(_ http.ResponseWriter, r *http.Request) { asked = r })(httptest.NewRecorder(), class.request(t, http.MethodPost, capabilityChecksPath, nil))
	caller, err := checkCaller(rig.check.served, asked)
	if err != nil {
		t.Fatalf("resolve the approve-only token: %v", err)
	}
	if caller, err = caller.withViewer(ctx, tx); err != nil {
		t.Fatalf("read the projects its person reads: %v", err)
	}
	for ask, want := range map[string]string{open: "APPROVE_ONLY_TOKEN", resolved: "APPROVE_ONLY_TOKEN", hidden: "ASK_NOT_FOUND", missing: "ASK_NOT_FOUND"} {
		path := strings.Replace(route.Pattern, "{id}", ask, 1)
		request := class.request(t, http.MethodPut, path, map[string]any{"state": "answered", "text": "West."})
		request.Header.Set(contracts.IdempotencyKeyHeader, uuid.NewString())
		response := rig.call.serve(request)
		if code := gateRefusalOf(response).Code; code != want {
			t.Errorf("the answer of ask %s got %d %s, want %s", ask, response.Code, response.Body, want)
		}
		step, err := rig.check.served.judgeStep(ctx, tx, asked, caller,
			plannedStep{route: route, path: path, values: stepPath{"id": ask}, body: []byte(`{"state":"answered","text":"West."}`)}, judgedRoutes[name].judge)
		if err != nil {
			t.Fatalf("judge the answer of ask %s: %v", ask, err)
		}
		if want == "ASK_NOT_FOUND" && step.Reason != reasonTargetNotReadable || want != "ASK_NOT_FOUND" && (step.Verdict != verdictDenied || step.Code != want) {
			t.Errorf("the check of an answer of ask %s is %+v, and its call answers %s", ask, step, want)
		}
	}
}

func TestAValueTooLongForAnIndexIsDecidedAtTheCall(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	person, personal, shared, browser := rig.class(t, "person-broker"), rig.class(t, "writing-personal"), rig.class(t, "shared-agent"), rig.class(t, "browser")
	random := rand.New(rand.NewPCG(1, 2))
	noise := func(length int) string {
		const letters = "ABCDEFGHIJKLMNOPQRSTUVWXYZabcdefghijklmnopqrstuvwxyz0123456789"
		text := make([]byte, length)
		for index := range text {
			text[index] = letters[random.IntN(len(letters))]
		}
		return string(text)
	}
	atCall := func(code string, status int) matrixWant {
		return matrixWant{verdict: "at-call", reason: "RULE_AT_CALL", code: code, status: status}
	}
	link := func(rest string) map[string]any {
		return map[string]any{"external_links": []any{"https://example.com/" + rest}}
	}
	issue := map[string]string{"issue": capabilityTitled}
	reference := func(name string) map[string]any {
		return map[string]any{"project": brokerTestProject, "title": "Imported", "external": "acme/" + name + "#9", "force": true}
	}
	session := func(id string) map[string]string { return map[string]string{"session": id} }
	message := map[string]any{"body": "To a session with a long name.", "delivery": "btw"}
	comment := map[string]any{"body": "From a session with a long name."}
	// PostgreSQL names the index of a row of 6,000 bytes, and none for one of 20,000.
	for _, row := range []struct {
		name, command string
		class         credentialClass
		targets       map[string]string
		policy        map[string]any
		actor         string
		want          matrixWant
	}{
		{name: "a link that fits however little it compresses", command: "dispatch_issue_update", class: person, targets: issue, policy: link(noise(2400)), want: wantAllowed()},
		{name: "a long link that compresses", command: "dispatch_issue_update", class: person, targets: issue, policy: link(strings.Repeat("page=1&", 900)), want: atCall("INVALID_URL", http.StatusOK)},
		{name: "a long link", command: "dispatch_issue_update", class: person, targets: issue, policy: link(noise(6000)), want: atCall("INVALID_URL", http.StatusBadRequest)},
		{name: "a longer link", command: "dispatch_issue_update", class: person, targets: issue, policy: link(noise(20_000)), want: atCall("INVALID_URL", http.StatusBadRequest)},
		{name: "a long reference that compresses", command: "dispatch_issue", class: person, policy: reference(strings.Repeat("matrix-", 900)), want: atCall("INVALID_ISSUE_REF", http.StatusCreated)},
		{name: "a long reference", command: "dispatch_issue", class: person, policy: reference(noise(6000)), want: atCall("INVALID_ISSUE_REF", http.StatusBadRequest)},
		{name: "a long path that spends a proof", command: "dispatch_send_to_agent", class: person, targets: session(noise(6000)), policy: message,
			want: atCall("PROOF_STORE_UNAVAILABLE", http.StatusServiceUnavailable)},
		{name: "a long session of a browser's message", command: "dispatch_send_to_agent", class: browser, targets: session(noise(6000)), policy: message, want: atCall("MESSAGE_INPUT", http.StatusBadRequest)},
		{name: "a session that fits", command: "dispatch_send_to_agent", class: browser, targets: session(noise(2400)), policy: message, want: wantAllowed()},
		{name: "a long session that compresses", command: "dispatch_send_to_agent", class: personal, targets: session(strings.Repeat("ses_", 1500)), policy: message, want: atCall("MESSAGE_INPUT", http.StatusCreated)},
		{name: "a long actor of a comment", command: "dispatch_comment", class: personal, targets: issue, policy: comment, actor: noise(6000), want: atCall("ACTOR_KIND", http.StatusBadRequest)},
		{name: "a longer actor of a comment", command: "dispatch_comment", class: shared, targets: issue, policy: comment, actor: noise(20_000), want: atCall("ACTOR_KIND", http.StatusBadRequest)},
		{name: "an actor that fits", command: "dispatch_comment", class: personal, targets: issue, policy: comment, actor: noise(2400), want: wantAllowed()},
		{name: "a long actor that compresses", command: "dispatch_comment", class: personal, targets: issue, policy: comment, actor: strings.Repeat("ses_", 1500), want: atCall("ACTOR_KIND", http.StatusCreated)},
		{name: "a long actor of a question", command: "dispatch_ask", class: personal, targets: issue, policy: map[string]any{"question": "Does it fit?"}, actor: noise(6000), want: atCall("ACTOR_KIND", http.StatusBadRequest)},
		{name: "a long actor of an update", command: "dispatch_issue_update", class: shared, targets: issue, policy: map[string]any{"title": "Named by a long session"}, actor: noise(6000), want: atCall("ACTOR_KIND", http.StatusBadRequest)},
	} {
		policy, added := row.policy, map[string]any(nil)
		if row.actor != "" {
			added = map[string]any{"actor": map[string]any{"kind": "session", "id": row.actor}}
			policy = mergeMap(row.policy, added)
		}
		step := oneStep(t, row.name, rig.ask(t, row.class, row.command, row.targets, policy).answer)
		if step.Verdict != row.want.verdict || step.Reason != row.want.reason || step.Code != row.want.code {
			t.Errorf("%s: the check answered %.400v, want %s", row.name, step, row.want)
		}
		var call callResult
		if links, named := row.policy["external_links"].([]any); named {
			call = commandRequest{method: http.MethodPatch, path: "/api/v2/issues/" + capabilityTitled,
				body: map[string]any{"external_links": []any{map[string]any{"url": links[0]}}}}.serve(t, rig.call, row.class)
		} else {
			call = rig.makeCall(t, row.class, row.command, callArguments(row.targets, row.policy), added)
		}
		requireStepAsCall(t, row.name, step, call, row.want)
	}
}
