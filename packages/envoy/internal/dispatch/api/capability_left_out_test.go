package api

import (
	"encoding/json"
	"maps"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"
)

type leftOutDrive struct {
	route   string
	values  stepPath
	body    map[string]any
	defers  []string
	prose   []string
	browser bool
	refused string
}

func TestEveryJudgedRouteDefersARuleOnAMemberItsRequestLeavesOut(t *testing.T) {
	t.Parallel()
	rig, session := newHiddenPairRig(t, capabilityMatrixFixture(t), "person-broker")
	covered := map[string][]string{}
	for _, drive := range leftOutDrives(t, rig) {
		method, pattern, _ := strings.Cut(drive.route, " ")
		route := routeMountedAt(rig.check.served.capabilityRoutes, method, pattern)
		state, _ := drive.body["state"].(string)
		covered[drive.route+" "+state] = append(append(covered[drive.route+" "+state], drive.defers...), drive.prose...)
		class := session
		if drive.browser {
			class = rig.class(t, "browser")
		}
		step := func(t *testing.T, leftOut string) plannedStep {
			body := maps.Clone(drive.body)
			delete(body, leftOut)
			encoded, err := json.Marshal(body)
			if err != nil {
				t.Fatal(err)
			}
			path := pattern
			for name, value := range drive.values {
				path = strings.ReplaceAll(path, "{"+name+"}", value)
			}
			return plannedStep{route: route, path: path, values: drive.values, body: encoded}
		}
		t.Run(drive.route+"/"+state+"/whole", func(t *testing.T) {
			whole := directStepAdvice(t, rig.check, class, step(t, "")).step
			if whole.Code != drive.refused && whole.Verdict == "denied" || drive.refused != "" && whole.Verdict != "denied" {
				t.Errorf("the whole request answered %+v, want it denied only for %q", whole, drive.refused)
			}
		})
		for _, member := range drive.defers {
			t.Run(drive.route+"/"+state+"/"+member, func(t *testing.T) {
				without := step(t, member)
				advice := directStepAdvice(t, rig.check, class, without).step
				call := serveRawPairCall(t, rig.call, class, without)
				if call.status < http.StatusBadRequest || call.status >= http.StatusInternalServerError {
					t.Fatalf("the call without %s answered %d %s, want a refusal", member, call.status, call.body)
				}
				if advice.Verdict != "at-call" || advice.Reason != "RULE_AT_CALL" || advice.Code != call.code || advice.Message != call.message {
					t.Errorf("the check without %s answered %+v, want at-call with the rule its call answers: %d %s", member, advice, call.status, call.body)
				}
				var wire map[string]any
				if err := json.Unmarshal([]byte(call.body), &wire); err != nil {
					t.Fatalf("decode call refusal %q: %v", call.body, err)
				}
				if _, leaked := wire["input"]; leaked {
					t.Errorf("the call refusal leaked input on the wire: %s", call.body)
				}
			})
		}
		for _, member := range drive.prose {
			t.Run(drive.route+"/"+state+"/"+member, func(t *testing.T) {
				if advice := directStepAdvice(t, rig.check, class, step(t, member)).step; advice.Verdict == "denied" {
					t.Errorf("the check without the prose %s answered %+v, want the verdict of a request that gives it", member, advice)
				}
			})
		}
	}
	for name := range judgedRoutes {
		method, pattern, _ := strings.Cut(name, " ")
		body := routeMountedAt(rig.check.served.capabilityRoutes, method, pattern).Body
		arms := body.Arms
		if arms == nil {
			arms = map[string]any{"": body.Type}
		}
		for state, decoded := range arms {
			for _, member := range requiredMembers(decoded) {
				if body.Kind == bodyStateUnion && member == "state" {
					continue
				}
				if !slices.Contains(covered[name+" "+state], member) {
					t.Errorf("%s %s requires %s, and no drive leaves it out", name, state, member)
				}
			}
		}
	}
	t.Run("caller-refusal-without-attempt-stays-denied", func(t *testing.T) {
		for _, row := range []struct {
			name  string
			class credentialClass
			code  string
		}{
			{name: "browser", class: rig.class(t, "browser"), code: "REPLY_FORBIDDEN"},
			{name: "personal-without-actor", class: rig.class(t, "writing-personal"), code: "ACTOR_KIND"},
		} {
			t.Run(row.name, func(t *testing.T) {
				class := row.class
				class.acting = false
				answer := rig.ask(t, class, "dispatch_message", map[string]string{"in_reply_to": matrixMessageID(matrixTargetedIssueMessage)}, nil).answer
				step := oneStep(t, row.name, answer)
				if answer.Decision != "denied" || step.Verdict != "denied" || step.Code != row.code {
					t.Errorf("%s reply without attempt answered %+v, want denied %s", row.name, answer, row.code)
				}
			})
		}
	})
}

func requiredMembers(body any) []string {
	if body == nil {
		return nil
	}
	var required []string
	for _, field := range reflect.VisibleFields(reflect.TypeOf(body)) {
		if field.Tag.Get("required") == "true" {
			name, _, _ := strings.Cut(field.Tag.Get("json"), ",")
			required = append(required, name)
		}
	}
	return required
}

func leftOutDrives(t *testing.T, rig capabilityRig) []leftOutDrive {
	t.Helper()
	read := func(sql string) string {
		t.Helper()
		var id string
		if err := rig.check.database.Pool.QueryRow(t.Context(), sql).Scan(&id); err != nil {
			t.Fatalf("%s: %v", sql, err)
		}
		return id
	}
	issue := stepPath{"key": capabilityTitled}
	ask := stepPath{"id": read(matrixAskBy(matrixAskReword)["ask"])}
	document := stepPath{"id": read(matrixProjectDocumentID)}
	recorded := stepPath{"key": matrixUnlinked(matrixUnlinkedChecks)}
	upload := map[string]any{"name": "left-out.md", "content": ""}
	return []leftOutDrive{
		{route: "POST /api/v2/issues/{key}/asks", values: issue, body: map[string]any{"question": "Which one?"}, prose: []string{"question"}},
		{route: "POST /api/v2/artifacts/{id}/asks", values: document, body: map[string]any{"question": "Which one?"}, prose: []string{"question"}},
		{route: "PATCH /api/v2/asks/{id}", values: ask, body: map[string]any{"question": "Which one, then?"}, defers: []string{"question"}},
		{route: "PUT /api/v2/asks/{id}/state", values: ask, defers: []string{"expected_edited_at"},
			body: map[string]any{"state": "answered", "text": "This one.", "expected_edited_at": nil}},
		{route: "PUT /api/v2/asks/{id}/state", values: ask, body: map[string]any{"state": "resolved", "reason": "Settled."}, prose: []string{"reason"}},
		{route: "PUT /api/v2/asks/{id}/state", values: ask, body: map[string]any{"state": "retracted", "reason": "Settled."}, prose: []string{"reason"}},
		{route: "PATCH /api/v2/comments/{id}", values: stepPath{"id": matrixPersonsComment}, browser: true,
			body: map[string]any{"body": "Reworded."}, prose: []string{"body"}},
		{route: "POST /api/v2/artifacts/{id}/plan-reviews", values: stepPath{"id": read(matrixDocument(matrixPlan)["artifact"])},
			body: map[string]any{"version": 1}, defers: []string{"version"}},
		{route: "POST /api/v2/issues", body: map[string]any{"project": brokerTestProject, "title": "Left out", "force": true},
			defers: []string{"project", "title"}},
		{route: "PATCH /api/v2/issues/{key}", values: issue, body: map[string]any{"status": "in_progress", "include_children": true},
			defers: []string{"status"}},
		{route: "POST /api/v2/issues/{key}/messages", values: issue, body: map[string]any{"body": "A message."}, prose: []string{"body"}},
		{route: "POST /api/v2/agents/{session_id}/messages", values: stepPath{"session_id": matrixRecipient},
			body: map[string]any{"body": "A message.", "delivery": "btw"}, defers: []string{"delivery"}, prose: []string{"body"}},
		{route: "POST /api/v2/messages/{id}/replies", values: stepPath{"id": matrixMessageID(matrixTargetedIssueMessage)},
			body: map[string]any{"attempt": 1, "body": "A reply."}, defers: []string{"attempt"}},
		{route: "PATCH /api/v2/messages/{id}", values: stepPath{"id": matrixMessageID(matrixSessionMessage)},
			body: map[string]any{"body": "Reworded."}, prose: []string{"body"}},
		{route: "PUT /api/v2/results/{id}/state", values: stepPath{"id": read(matrixRetractedResult)}, browser: true,
			body: map[string]any{"state": "retracted", "reason": matrixRetractedReason}, prose: []string{"reason"}},
		{route: "POST /api/v2/issues/{key}/results", values: recorded, defers: []string{"check", "commit", "verdict"},
			body: map[string]any{"check": matrixUnlinkedCheck, "commit": headCommit, "verdict": "fail"}},
		{route: "POST /api/v2/issues/{key}/results", values: recorded, defers: []string{"negative_control"},
			body: map[string]any{"check": matrixUnlinkedCheck, "commit": headCommit, "verdict": "pass", "negative_control": "The rule removed."}},
		{route: "POST /api/v2/issues/{key}/result-carries", values: stepPath{"key": matrixRecord(matrixCarryResults)},
			defers: []string{"check", "commit", "carried_from", "reason"},
			body:   map[string]any{"check": matrixCarryCheck, "commit": newHeadCommit, "carried_from": formerA, "reason": carryReason}},
		{route: "POST /api/v2/deploys", body: map[string]any{"repo": "acme/matrix-deploys", "program": "worker", "commit": headCommit},
			defers: []string{"repo", "program", "commit"}},
		{route: "POST /api/v2/projects", body: map[string]any{"key": "LEFTOUT", "name": "Left out"}, defers: []string{"key"}, prose: []string{"name"}},
		{route: "POST /api/v2/issues/{key}/handoffs", values: issue, body: map[string]any{"phase": "implement", "body": `{"note":"done"}`},
			defers: []string{"phase"}, prose: []string{"body"}},
		{route: "POST /api/v2/issues/{key}/lenses", values: stepPath{"key": matrixRecord(matrixLenses)},
			body: map[string]any{"on": matrixLensSpec, "kind": "trade-off"}, defers: []string{"on", "kind"}},
		{route: "POST /api/v2/issues/{key}/artifacts", values: issue, body: upload, defers: []string{"name"}},
		{route: "POST /api/v2/projects/{key}/artifacts", values: stepPath{"key": brokerTestProject}, body: upload, defers: []string{"name"}},
		{route: "POST /api/v2/agents/{session_id}/artifacts", values: stepPath{"session_id": brokerTestSession}, body: upload,
			defers: []string{"name"}, refused: "ARTIFACT_INPUT"},
	}
}
