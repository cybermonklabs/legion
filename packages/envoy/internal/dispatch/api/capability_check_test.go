package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	pg_query "github.com/pganalyze/pg_query_go/v6"
	pgquery "github.com/wasilibs/go-pgquery"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/events"
	"github.com/sjawhar/envoy/internal/dispatch/identity"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/accessrule"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testwait"
)

var writeStatement = regexp.MustCompile(
	`\b(?:insert into|delete from|merge into|truncate)\b|\bupdate [a-z_."]+(?: (?:as )?[a-z_]+)? set\b`)

var capabilityLockStatement = regexp.MustCompile(`(?s)\b(?:pg_(?:try_)?advisory\w*|owner_lock)\b|\bfor\s+(?:(?:no\s+key|key)\s+)?(?:update|share)\b|(?:^|;)\s*lock\b`)

var capabilityTransactionStatement = regexp.MustCompile(`(?s)(?:^|;)\s*(?:begin|start\s+transaction|commit|end|rollback|abort|savepoint|release|prepare\s+transaction|set|reset|discard)\b|\bset_config"?\s*\(`)

var capabilityReadStatement = regexp.MustCompile(`^(?:\(\s*)*(?:select|with)\b`)

var capabilityEffectStatement = regexp.MustCompile(`\b(?:pg_notify|nextval|setval|pg_logical_emit_message)"?\s*\(`)

func TestTheCapabilityRouteNamesNoDeclarationForAToolTheCatalogueLeavesOut(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	for _, command := range []string{"dispatch_review", "dispatch_finding", "dispatch_no_such_tool"} {
		t.Run(command, func(t *testing.T) {
			answer := rig.ask(t, writer, command, map[string]string{"issue": capabilityTitled}, nil).answer
			if answer.Command != command || answer.Decision != "at-call" || answer.Steps == nil || len(answer.Steps) != 0 ||
				len(answer.Gaps) != 1 || answer.Gaps[0].Reason != "NO_DECLARATION" || answer.Gaps[0].Input != command || answer.Gaps[0].Message == "" {
				t.Fatalf("%s answered %+v, want decision at-call, no step and one NO_DECLARATION gap naming the command", command, answer)
			}
		})
	}
}

func TestTheReasonOfAnIssueUpdateIsAnInputNoStepReads(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	targets, policy := titleUpdate(capabilityTitled, "Renamed with a reason")
	policy["reason"] = "the old title was wrong"
	answer := rig.ask(t, writer, "dispatch_issue_update", targets, policy).answer
	step := oneStep(t, "a title update with a reason", answer)
	if step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+capabilityTitled || step.Verdict != "allowed" {
		t.Errorf("the title update's step is %+v, want PATCH /api/v2/issues/{key} at its path, allowed", step)
	}
	if answer.Decision != "at-call" || len(answer.Gaps) != 1 || answer.Gaps[0].Reason != "INPUT_NOT_DECLARED" || answer.Gaps[0].Input != "reason" {
		t.Errorf("answer %+v, want decision at-call and one INPUT_NOT_DECLARED gap naming reason", answer)
	}
	requirePairedWithCall(t, "a title update with a reason", step, rig.makeCall(t, writer, "dispatch_issue_update", callArguments(targets, policy), nil))

	t.Run("an argument the tool does not declare", func(t *testing.T) {
		targets, policy := titleUpdate(capabilityTitled, "Renamed with a colour")
		policy["colour"] = "blue"
		answer := rig.ask(t, writer, "dispatch_issue_update", targets, policy).answer
		if answer.Decision != "at-call" || !slices.ContainsFunc(answer.Gaps, func(gap capabilityGapForTest) bool {
			return gap.Reason == "INPUT_NOT_DECLARED" && gap.Input == "colour"
		}) {
			t.Errorf("answer %+v, want decision at-call and an INPUT_NOT_DECLARED gap naming colour", answer)
		}
	})
}

func TestAReadOnlyTokenIsDeniedEachWriteStep(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	reader := rig.class(t, "read-only-broker")
	targets, policy := titleUpdate(capabilityTitled, "Renamed by a reader")
	answer := rig.ask(t, reader, "dispatch_issue_update", targets, policy).answer
	step := oneStep(t, "a reader's title update", answer)
	if step.Verdict != "denied" || step.Code != "READ_ONLY_TOKEN" || answer.Decision != "denied" {
		t.Errorf("a reader's title update answered %+v, want its step denied READ_ONLY_TOKEN", answer)
	}
	requirePairedWithCall(t, "a reader's title update", step, rig.makeCall(t, reader, "dispatch_issue_update", callArguments(targets, policy), nil))
}

func deployCapabilityCaller(t *testing.T, rig capabilityRig) credentialClass {
	t.Helper()
	caller := newBrokerCaller(t)
	const token = "capability-deploys-only"
	for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
		twin.broker.Says(token, deploysOnlyToken(caller.jkt))
	}
	return credentialClass{name: "deploys-only", session: deploysTokenSession,
		request: func(t *testing.T, method, path string, body any) *http.Request {
			return caller.presenting(t, method, path, token, body)
		}}
}

func TestADeploysTokenGetsAdviceWithoutExecutingItsWrite(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{tracer: requestTracer{}})
	caller := deployCapabilityCaller(t, rig)
	browser := rig.class(t, "browser")
	documentResponse := rig.check.serve(browser.request(t, http.MethodPost, "/api/v1/projects/"+privateTestProject+"/artifacts",
		map[string]any{"name": "Private advice document", "content": "A private project document."}))
	requireTaken(t, "create the hidden reply document", documentResponse, http.StatusCreated)
	document := decodeBody[uploadedArtifact](t, documentResponse).Artifact
	commentResponse := rig.check.serve(browser.request(t, http.MethodPost, "/api/v1/artifacts/"+document.ID+"/comments",
		map[string]any{"body": "A private document comment."}))
	requireTaken(t, "create the hidden document comment", commentResponse, http.StatusCreated)
	documentComment := decodeBody[model.Comment](t, commentResponse).ID
	snapshot := func() string {
		t.Helper()
		var state string
		if err := rig.check.database.Pool.QueryRow(t.Context(), `
			select jsonb_build_object(
				'issue', (select to_jsonb(i) from issues i where key = $1),
				'events', (select coalesce(jsonb_agg(to_jsonb(e) - 'published_at' - 'published_destinations' order by id), '[]'::jsonb)
					from events e where issue_key = $1))::text`, capabilityTitled).Scan(&state); err != nil {
			t.Fatalf("read the requested issue and its domain events: %v", err)
		}
		return state
	}
	before := snapshot()
	const key = "deploy-advice-runs-no-title-update"
	targets, policy := titleUpdate(capabilityTitled, "A title advice must not write")
	keyedCaller := caller
	keyedCaller.request = func(t *testing.T, method, path string, body any) *http.Request {
		request := caller.request(t, method, path, body)
		request.Header.Set("Idempotency-Key", `"`+key+`"`)
		return request
	}
	for range 2 {
		response, _ := rig.tracedSend(t, keyedCaller, capabilityRequest(caller, "dispatch_issue_update", targets, policy))
		answered := checked{response: response, answer: decodeBody[capabilityAnswerForTest](t, response)}
		if answered.response.Code != http.StatusOK || answered.response.Header().Get("Idempotency-Replayed") != "" {
			t.Fatalf("deploy advice = %d %s, replay %q; want 200 without replay", answered.response.Code,
				answered.response.Body, answered.response.Header().Get("Idempotency-Replayed"))
		}
		step := oneStep(t, "the deploy caller's title update", answered.answer)
		call := rig.makeCall(t, caller, "dispatch_issue_update", callArguments(targets, policy), nil)
		var refusal refusalAnswer
		if err := json.Unmarshal([]byte(call.body), &refusal); err != nil {
			t.Fatal(err)
		}
		if answered.answer.Decision != "denied" || len(answered.answer.Gaps) != 0 ||
			step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+capabilityTitled ||
			step.Verdict != "denied" || step.Code != "DEPLOYS_ONLY_TOKEN" || step.Reason != "" ||
			call.status != http.StatusForbidden || call.code != step.Code || step.Message != refusal.Error {
			t.Errorf("deploy advice %+v, twin PATCH %d %s; want denied DEPLOYS_ONLY_TOKEN in the write's words",
				answered.answer, call.status, call.body)
		}
	}
	if after := snapshot(); after != before {
		t.Errorf("advice changed the requested issue or its domain events:\nbefore %s\nafter %s", before, after)
	}
	if held := countRows(t, rig.check.database, `select count(*) from request_keys where idempotency_key = $1`, key); held != 0 {
		t.Errorf("deploy advice stored %d request-key rows, want none", held)
	}

	t.Run("private-and-missing-issue", func(t *testing.T) {
		var answers []string
		for _, issue := range []string{capabilityPrivateIssue, missingIssue} {
			targets, policy := titleUpdate(issue, "A title advice must not write")
			answered := rig.ask(t, caller, "dispatch_issue_update", targets, policy)
			step := oneStep(t, issue, answered.answer)
			call := rig.makeCall(t, caller, "dispatch_issue_update", callArguments(targets, policy), nil)
			var refusal refusalAnswer
			if err := json.Unmarshal([]byte(call.body), &refusal); err != nil {
				t.Fatal(err)
			}
			if answered.answer.Decision != "denied" || len(answered.answer.Gaps) != 0 ||
				step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+issue ||
				step.Verdict != "denied" || step.Code != "DEPLOYS_ONLY_TOKEN" || step.Reason != "" ||
				call.status != http.StatusForbidden || call.code != step.Code || step.Message != refusal.Error {
				t.Errorf("%s: advice %+v, twin PATCH %d %s; want denied DEPLOYS_ONLY_TOKEN before target resolution",
					issue, answered.answer, call.status, call.body)
			}
			answers = append(answers, strings.ReplaceAll(answered.response.Body.String(), issue, "<supplied-issue>"))
		}
		if answers[0] != answers[1] {
			t.Errorf("private and missing issues differ beyond the supplied identifier:\n%s\n%s", answers[0], answers[1])
		}
		for _, hidden := range []string{privateTestProject, "Private work"} {
			if strings.Contains(answers[0], hidden) {
				t.Errorf("deploy advice disclosed %q: %s", hidden, answers[0])
			}
		}
	})

	for _, hiddenReply := range []struct{ name, id string }{{"issue", capabilityPrivateComment}, {"document", documentComment}} {
		t.Run("reply-to-only/"+hiddenReply.name, func(t *testing.T) {
			var answers []string
			for _, replyTo := range []string{hiddenReply.id, capabilityMissingID} {
				answered := rig.ask(t, caller, "dispatch_comment", nil, map[string]any{"reply_to": replyTo})
				answers = append(answers, strings.ReplaceAll(answered.response.Body.String(), replyTo, "<supplied-comment>"))
				selected := rig.ask(t, caller, "dispatch_comment", map[string]string{"issue": capabilityTitled}, map[string]any{"reply_to": replyTo})
				step := oneStep(t, "a reply with an explicitly selected issue", selected.answer)
				if selected.answer.Decision != "denied" || len(selected.answer.Gaps) != 0 ||
					step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/comments" ||
					step.Verdict != "denied" || step.Code != "DEPLOYS_ONLY_TOKEN" || step.Message == "" {
					t.Errorf("selected reply advice %+v, want denied DEPLOYS_ONLY_TOKEN", selected.answer)
				}
				requireReplyOnEachRoute(t, "reply_to-only advice", answered.answer,
					capabilityStepForTest{Verdict: "denied", Code: "DEPLOYS_ONLY_TOKEN", Message: step.Message})
			}
			if answers[0] != answers[1] {
				t.Errorf("hidden and missing reply_to-only answers differ:\n%s\n%s", answers[0], answers[1])
			}
			for _, hidden := range []string{capabilityPrivateIssue, privateTestProject, "Private work", document.ID, document.Name} {
				if strings.Contains(answers[0], hidden) {
					t.Errorf("reply_to-only advice disclosed %q: %s", hidden, answers[0])
				}
			}
		})
	}
}

func TestABodyPastItsRoutesBoundIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	f := newJudgeDispatchFixture(t)
	serviceRig := capabilityRig{check: f.rig.brokerTokenRig, call: f.rig.brokerTokenRig}
	serviceIssue := f.rig.issue(t, brokerTestProject, "A service token's oversized title update", nil)
	title := strings.Repeat("<", int(maxJSONRequestBytes)/len(`\u003c`)+1)
	tooLarge := matrixWant{verdict: "at-call", reason: "INPUT_REFUSED", code: "REQUEST_TOO_LARGE", status: http.StatusRequestEntityTooLarge}
	for _, row := range []struct {
		rig   capabilityRig
		class credentialClass
		issue string
		want  matrixWant
	}{
		{rig, rig.class(t, "person-broker"), capabilityTitled, tooLarge},
		{rig, rig.class(t, "read-only-broker"), capabilityTitled, tooLarge},
		{rig, rig.class(t, "project-scoped"), capabilityPrivateIssue, tooLarge},
		{serviceRig, f.class(judgeFixtureService), serviceIssue, matrixWant{verdict: "denied", code: "UNAUTHORIZED", status: http.StatusUnauthorized}},
		{serviceRig, f.class(publisherFixtureService), serviceIssue, tooLarge},
	} {
		t.Run(row.class.name, func(t *testing.T) {
			class, want := row.class, row.want
			targets, policy := titleUpdate(row.issue, title)
			var unescaped bytes.Buffer
			encoder := json.NewEncoder(&unescaped)
			encoder.SetEscapeHTML(false)
			if err := encoder.Encode(capabilityRequest(class, "dispatch_issue_update", targets, policy)); err != nil {
				t.Fatalf("encode the check: %v", err)
			}
			request := class.request(t, http.MethodPost, capabilityChecksPath, nil)
			request.Body, request.ContentLength = io.NopCloser(&unescaped), int64(unescaped.Len())
			request.Header.Set("Content-Type", "application/json")
			response := row.rig.check.serve(request)
			if response.Code != http.StatusOK {
				t.Fatalf("the check answered %d %s, want 200", response.Code, response.Body)
			}
			what := row.class.name + "'s title past the bound on " + row.issue
			answer := decodeBody[capabilityAnswerForTest](t, response)
			step := oneStep(t, what, answer)
			call := row.rig.makeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil)
			var refusal refusalAnswer
			_ = json.Unmarshal([]byte(call.body), &refusal)
			if answer.Decision != want.verdict || step.Verdict != want.verdict || step.Reason != want.reason || step.Code != want.code ||
				step.Message != refusal.Error || call.status != want.status {
				t.Errorf("%s: advice %+v, want %s in its call's words; its call answered %d %s", what, answer, want, call.status, call.body)
			}
			requireStepAsCall(t, what, step, call, want)
		})
	}
}

func TestAClientsOwnStepListChangesNoVerdict(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	targets, policy := titleUpdate(capabilityPriorityTwo, "Renamed with a step list")
	policy["priority"] = 0
	plain := capabilityRequest(writer, "dispatch_issue_update", targets, policy)
	listed := capabilityRequest(writer, "dispatch_issue_update", targets, policy)
	listed["steps"] = []map[string]any{{"method": http.MethodPatch, "route": "/api/v2/issues/{key}", "verdict": "allowed"}}
	without, with := rig.send(t, writer, plain, nil).response, rig.send(t, writer, listed, nil).response
	if without.Code != http.StatusOK || with.Code != without.Code || with.Body.String() != without.Body.String() {
		t.Fatalf("with a step list %d %s, without one %d %s; want the same answer", with.Code, with.Body, without.Code, without.Body)
	}
}

func TestThePriorityZeroRuleReadsTheStoredPriority(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	controller := newBrokerCaller(t)
	controllerAnswer := liveNamedToken(controller.jkt)
	controllerAnswer.Session = capabilityControllerSession
	for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
		twin.broker.Says("controller", controllerAnswer)
	}
	controlling := credentialClass{name: "controller", session: capabilityControllerSession, request: func(t *testing.T, method, path string, body any) *http.Request {
		return controller.presenting(t, method, path, "controller", body)
	}}
	for _, row := range []struct {
		name    string
		class   credentialClass
		issue   string
		verdict string
		code    string
	}{
		{"own priority 0", writer, capabilityOwnP0, "allowed", ""},
		{"own priority 2", writer, capabilityPriorityTwo, "denied", "OAUTH_SCOPE_REQUIRED"},
		{"the project's controller", controlling, capabilityControlled, "allowed", ""},
	} {
		t.Run(row.name, func(t *testing.T) {
			targets, policy := map[string]string{"issue": row.issue}, map[string]any{"priority": 0}
			step := oneStep(t, row.name, rig.ask(t, row.class, "dispatch_issue_update", targets, policy).answer)
			if step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Verdict != row.verdict || step.Code != row.code {
				t.Errorf("priority 0 on %s from %s answered %+v, want PATCH /api/v2/issues/{key} %s %q", row.issue, row.class.name, step, row.verdict, row.code)
			}
			requirePairedWithCall(t, row.name, step, rig.makeCall(t, row.class, "dispatch_issue_update", callArguments(targets, policy), nil))
		})
	}
}

func TestAnUnreadableTargetIsAtCallAndToldNothingMore(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	unreadable := func(t *testing.T, command string, targets map[string]string, policy map[string]any) string {
		t.Helper()
		answered := rig.ask(t, writer, command, targets, policy)
		step := oneStep(t, command, answered.answer)
		if step.Verdict != "at-call" || step.Reason != "TARGET_NOT_READABLE" || step.Path != "" || step.Code != "" || step.Message != "" {
			t.Errorf("%s of %v answered %+v, want at-call TARGET_NOT_READABLE with no path, code or message", command, targets, step)
		}
		return answered.response.Body.String()
	}
	t.Run("an issue the writer may not read and a missing key", func(t *testing.T) {
		private := unreadable(t, "dispatch_issue_update", map[string]string{"issue": capabilityPrivateIssue}, map[string]any{"title": "Renamed unseen"})
		missing := unreadable(t, "dispatch_issue_update", map[string]string{"issue": missingIssue}, map[string]any{"title": "Renamed unseen"})
		if private != missing {
			t.Errorf("the private issue answered %s and the missing key %s, want the same bytes", private, missing)
		}
		for _, told := range []string{capabilityPrivateIssue, privateTestProject, "Private work"} {
			if strings.Contains(private, told) {
				t.Errorf("the answer about an unreadable issue tells %q: %s", told, private)
			}
		}
	})
	t.Run("an external reference no readable issue holds", func(t *testing.T) {
		unreadable(t, "dispatch_issue_update", map[string]string{"issue": "acme/widgets#7"}, map[string]any{"title": "Renamed by reference"})
	})
	t.Run("an ask and a comment of the private project", func(t *testing.T) {
		var ask string
		if err := rig.check.database.Pool.QueryRow(t.Context(), `select id::text from asks where issue_key = $1`, capabilityPrivateIssue).Scan(&ask); err != nil {
			t.Fatalf("read the private ask: %v", err)
		}
		for _, row := range []struct {
			command, target, held string
			policy                map[string]any
		}{
			{"dispatch_edit_ask", "ask", ask, map[string]any{"question": "Edited unseen"}},
			{"dispatch_delete_comment", "comment", capabilityPrivateComment, nil},
		} {
			held := rig.ask(t, writer, row.command, map[string]string{row.target: row.held}, row.policy)
			missing := rig.ask(t, writer, row.command, map[string]string{row.target: capabilityMissingID}, row.policy)
			if held.response.Body.String() != missing.response.Body.String() {
				t.Errorf("%s of the private %s answered %s and of an id no row holds %s, want the same bytes", row.command, row.target, held.response.Body, missing.response.Body)
			}
		}
	})
	t.Run("comment prefixes", func(t *testing.T) {
		ambiguous := oneStep(t, "an ambiguous comment prefix", rig.ask(t, writer, "dispatch_delete_comment", map[string]string{"comment": capabilityCommentPrefix}, nil).answer)
		if ambiguous.Verdict != "denied" || ambiguous.Code != "ID_AMBIGUOUS" {
			t.Errorf("a comment prefix two comments share answered %+v, want denied ID_AMBIGUOUS", ambiguous)
		}
		unreadable(t, "dispatch_delete_comment", map[string]string{"comment": "deadbeef"}, nil)
	})
}

func TestAPrivateIssueAndAMissingKeyAnswerAlike(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	for _, row := range []struct{ class, code string }{{"project-scoped", "PROJECT_SCOPE"}, {"results-only", "RESULTS_ONLY_TOKEN"}} {
		t.Run(row.class, func(t *testing.T) {
			class := rig.class(t, row.class)
			var steps []capabilityStepForTest
			for _, issue := range []string{capabilityPrivateIssue, missingIssue} {
				targets, policy := titleUpdate(issue, "Renamed out of scope")
				step := oneStep(t, issue, rig.ask(t, class, "dispatch_issue_update", targets, policy).answer)
				call := rig.makeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil)
				if step.Verdict != "denied" || step.Code != row.code || call.code != row.code || call.status != http.StatusForbidden {
					t.Errorf("%s on %s: the step is %+v and the call answered %d %s, want both 403 %s", row.class, issue, step, call.status, call.body, row.code)
				}
				var refusal refusalAnswer
				_ = json.Unmarshal([]byte(call.body), &refusal)
				if step.Message != refusal.Error {
					t.Errorf("%s on %s: the step's message %q, the call's %q, want the call's", row.class, issue, step.Message, refusal.Error)
				}
				step.Path = ""
				steps = append(steps, step)
			}
			if steps[0] != steps[1] {
				t.Errorf("%s: the private issue answered %+v and the missing key %+v, want the same verdict, code and message", row.class, steps[0], steps[1])
			}
		})
	}
}

func TestAnIdempotencyKeyOnACapabilityCheckStoresNothing(t *testing.T) {
	t.Parallel()
	cacheClock := clocktest.New(time.Now())
	rig := newCapabilityRig(t, testServerOptions{}, func(options *ciphertoken.Options) { options.Now = cacheClock.Now })
	caller := newBrokerCaller(t)
	answer := consentedToken(caller.jkt, model.ScopePerson)
	answer.ExpiresAt = cacheClock.Now().Add(time.Hour).Unix()
	rig.check.broker.Says("keyed", answer)
	class := credentialClass{name: "keyed", session: brokerTestSession, request: func(t *testing.T, method, path string, body any) *http.Request {
		return caller.presenting(t, method, path, "keyed", body)
	}}
	const key = "a-capability-check-key"
	body := capabilityRequest(class, "dispatch_issue_update", map[string]string{"issue": capabilityKeyedPriority}, map[string]any{"priority": 0})
	headers := http.Header{"Idempotency-Key": {`"` + key + `"`}}
	var verdicts []string
	for range 2 {
		answered := rig.send(t, class, body, headers)
		if answered.response.Code != http.StatusOK || answered.response.Header().Get("Idempotency-Replayed") != "" {
			t.Fatalf("a keyed check answered %d %s with Idempotency-Replayed %q, want 200 and no replay",
				answered.response.Code, answered.response.Body, answered.response.Header().Get("Idempotency-Replayed"))
		}
		verdicts = append(verdicts, oneStep(t, "a keyed check", answered.answer).Verdict)
		answer.Scope = model.ScopePerson + " " + model.ScopeP0
		rig.check.broker.Says("keyed", answer)
		cacheClock.Set(cacheClock.Now().Add(time.Duration(*answer.ValidFor) * time.Second))
	}
	if !slices.Equal(verdicts, []string{"denied", "allowed"}) {
		t.Errorf("the two keyed checks answered %v, want denied then allowed once the token holds p0", verdicts)
	}
	if held := countRows(t, rig.check.database, `select count(*) from request_keys where idempotency_key = $1`, key); held != 0 {
		t.Errorf("the request keys hold %d rows for the check's key, want none", held)
	}
}

var sessionTieLockStatement = normalizedStatement(`
	with person_locked as (
		select pg_advisory_xact_lock_shared(hashtext($3), hashtext($2))
	)
	select pg_advisory_xact_lock(hashtext('dispatch-session-tie'), hashtext($1)) from person_locked`)

var sessionTieWriteStatement = normalizedStatement(`
	with written as (
		insert into session_owners (session_id, login, first_at)
		select $1, $2, greatest(clock_timestamp(), max(first_at) + interval '1 microsecond')
		from (
			select login, first_at from public.session_owners
			where session_id = $1 order by first_at desc fetch first row with ties
		) newest
		having not coalesce(bool_and(login = $2), false)
		returning 1
	)
	select ` + events.AnnounceSessionAccess + ` from written`)

var sessionMoveStatement = sync.OnceValue(func() string {
	var sent statementRecorder
	_, _ = currentSessionMove(context.Background(), &sent, "")
	return normalizedStatement(sent.sql)
})

const callerSessionStatement = "select generation from user_sessions where login = $1"

var callerTokenStatement = normalizedStatement(`
	select id::text, name, owner, scopes, projects, revoked_at is not null, expires_at, expires_at - now(),
	       last_used_at is null or last_used_at < now() - interval '1 minute', false
	from agent_tokens
	where token_hash = $1
	union all
	select id::text, name, owner, scopes, null::text[], revoked_at is not null, expires_at, expires_at - now(),
	       last_used_at is null or last_used_at < now() - interval '1 minute', true
	from agent_read_tokens
	where token_hash = $1`)

var callerProofStatement = normalizedStatement(`insert into dpop_proofs (jti, htu, expires_at) values ($1, $2, $3)
	on conflict (jti, htu) do update set expires_at = excluded.expires_at
	where dpop_proofs.expires_at <= coalesce($4::timestamptz, now())
	returning true`)

var personRecordStatement = regexp.MustCompile(`(?is)^\s*with\s+stale\s+as\s*\(\s*update\s+people\s+set\s+last_request_at\s*=\s*now\(\)\s+where\s+email\s*=\s*\$1\s+and\s+\(last_request_at\s+is\s+null\s+or\s+last_request_at\s*<\s*now\(\)\s*-\s*interval\s+'1 hour'\)\s+returning\s+1\s*\)\s*` +
	`insert\s+into\s+people\s*\(\s*email\s*,\s*last_request_at\s*\)\s+select\s+\$1\s*,\s*now\(\)\s+where\s+not\s+exists\s*\(\s*select\s+1\s+from\s+stale\s*\)\s+on\s+conflict\s*\(\s*email\s*\)\s+do\s+nothing\s*$`)

type statementRecorder struct{ sql string }

func (sent *statementRecorder) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	sent.sql = sql
	return nil, pgx.ErrNoRows
}

func (sent *statementRecorder) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	sent.sql = sql
	return refusedRow{err: pgx.ErrNoRows}
}

func (*statementRecorder) SendBatch(context.Context, *pgx.Batch) pgx.BatchResults {
	return errorBatch{err: pgx.ErrNoRows}
}

func checkBegins(statements []requestTraceStatement) int {
	return slices.IndexFunc(statements, func(statement requestTraceStatement) bool {
		return !statement.callerTransaction && strings.HasPrefix(strings.ToLower(strings.TrimSpace(statement.sql)), "begin")
	})
}

type capabilityCaller struct {
	person, session, tokenHash, tokenTable string
	proofID, proofTarget                   string
	cookie, pod, recordPerson, tieSession  bool
}

func capabilityRequestCaller(t *testing.T, rig *brokerTokenRig, database *store.Store, request *http.Request) capabilityCaller {
	t.Helper()
	caller := capabilityCaller{}
	scheme, token, _ := strings.Cut(request.Header.Get("Authorization"), " ")
	switch {
	case strings.EqualFold(scheme, "DPoP"):
		form := url.Values{"token": {token}}
		query := httptest.NewRequest(http.MethodPost, ciphertoken.IntrospectPath, strings.NewReader(form.Encode()))
		query.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		response := httptest.NewRecorder()
		rig.broker.Server.Config.Handler.ServeHTTP(response, query)
		var answer ciphertoken.Introspection
		if response.Code != http.StatusOK || json.Unmarshal(response.Body.Bytes(), &answer) != nil || !answer.Active {
			t.Fatalf("read the actual capability credential's broker identity: %d %s", response.Code, response.Body)
		}
		caller.person, caller.session, caller.pod = answer.Person, answer.Session, answer.PersonPod
		caller.tieSession = answer.Person != "" && answer.ProjectScope != ciphertoken.ProjectScopeResults
		parts := strings.Split(request.Header.Get("DPoP"), ".")
		if len(parts) != 3 {
			t.Fatal("the capability request has no readable DPoP claims")
		}
		claims, err := base64.RawURLEncoding.DecodeString(parts[1])
		var proof struct {
			ID     string `json:"jti"`
			Target string `json:"htu"`
		}
		if err != nil || json.Unmarshal(claims, &proof) != nil || proof.ID == "" || proof.Target == "" {
			t.Fatal("the capability request has no DPoP proof identity or target")
		}
		caller.proofID, caller.proofTarget = proof.ID, proof.Target
	case strings.EqualFold(scheme, "Bearer"):
		if !strings.HasPrefix(token, PersonalAgentTokenPrefix) {
			break
		}
		hash := sha256.Sum256([]byte(token))
		rows, err := database.Pool.Query(t.Context(), `
			select owner, 'agent_tokens' from agent_tokens where token_hash = $1
			union all
			select owner, 'agent_read_tokens' from agent_read_tokens where token_hash = $1`, hash[:])
		if err != nil {
			t.Fatalf("read the actual capability credential's owner: %v", err)
		}
		defer rows.Close()
		count := 0
		for rows.Next() {
			count++
			if err := rows.Scan(&caller.person, &caller.tokenTable); err != nil {
				t.Fatalf("read the actual capability credential's row: %v", err)
			}
		}
		if err := rows.Err(); err != nil || count != 1 {
			t.Fatalf("the actual capability credential has %d owner rows (%v), want one", count, err)
		}
		caller.tokenHash = string(hash[:])
	default:
		switch configured := rig.served.deps.Identity.(type) {
		case identity.CookieIdentity:
			session, ok := auth.SessionFromRequest(request, configured.SigningKey)
			if !ok || configured.Sessions == nil || configured.Membership != nil || configured.RecordRequest != nil || configured.Principals != nil {
				t.Fatal("the capability proof requires the configured cookie session-only resolution")
			}
			caller.person, caller.cookie = session.Login, true
		case identity.HeaderIdentity:
			if configured.People == nil {
				t.Fatal("the capability proof requires the configured header person recorder")
			}
			if caller.person = strings.ToLower(strings.TrimSpace(request.Header.Get(identity.UserHeader))); caller.person == "" {
				t.Fatal("the capability proof requires a header login on a HeaderIdentity server")
			}
			caller.recordPerson = true
		default:
			t.Fatalf("the capability proof does not account for configured identity %T", configured)
		}
	}
	return caller
}

func (caller capabilityCaller) permits(statement storetest.SentStatement) bool {
	bound := func(index int, want string) bool {
		got, ok := statement.Text(index)
		return ok && want != "" && got == want
	}
	sql := normalizedStatement(statement.SQL)
	switch {
	case sql == callerSessionStatement:
		return caller.cookie && bound(0, caller.person)
	case sql == sessionMoveStatement():
		return caller.pod && bound(0, caller.session)
	case sql == callerProofStatement:
		return bound(0, caller.proofID) && bound(1, caller.proofTarget)
	case sql == callerTokenStatement || caller.tokenTable != "" && sql == normalizedStatement("update "+caller.tokenTable+" "+agentTokenUse):
		hash, ok := statement.Text(0)
		return ok && caller.tokenHash != "" && (hash == caller.tokenHash || hash == fmt.Sprintf("\\x%x", caller.tokenHash))
	case personRecordStatement.MatchString(statement.SQL):
		return caller.recordPerson && bound(0, caller.person)
	default:
		return false
	}
}

func (caller capabilityCaller) markSessionTie(statements []requestTraceStatement, sent []storetest.SentStatement) {
	if !caller.tieSession || caller.session == "" || caller.person == "" {
		return
	}
	expected := []string{
		"begin isolation level read committed",
		normalizedStatement(store.SaveStatementTimeout),
		normalizedStatement(store.LiftDefaultStatementTimeout),
		sessionTieLockStatement,
		normalizedStatement(store.RestoreStatementTimeout),
		sessionTieWriteStatement,
		"commit",
	}
	i := checkBegins(statements)
	if i < 0 || i+len(expected) > len(statements) {
		return
	}
	for j, sql := range expected {
		statement := statements[i+j]
		before, after := byte('T'), byte('T')
		if j == 0 {
			before = 'I'
		} else if j == len(expected)-1 {
			after = 'I'
		}
		if normalizedStatement(statement.sql) != sql || statement.connection != statements[i].connection ||
			!statement.traced || statement.failed || statement.before != before || statement.after != after {
			return
		}
		if j == 3 || j == 5 {
			session, sessionOK := sent[i+j].Text(0)
			person, personOK := sent[i+j].Text(1)
			if !sessionOK || !personOK || session != caller.session || person != caller.person {
				return
			}
		}
		if j == 3 {
			lock, ok := sent[i+j].Text(2)
			if !ok || lock != accessrule.SessionOwnerLock {
				return
			}
		}
	}
	for j := range expected {
		statements[i+j].callerResolution = true
		statements[i+j].callerTransaction = true
	}
}

func capabilitySQLHasUnicodeIdentifier(sql string) (escaped bool, err error) {
	if !utf8.ValidString(sql) {
		return false, fmt.Errorf("not valid UTF-8")
	}
	if !strings.Contains(sql, "U&") && !strings.Contains(sql, "u&") {
		return false, nil
	}
	defer func() {
		if recovered := recover(); recovered != nil {
			escaped, err = false, fmt.Errorf("the SQL scanner panicked: %v", recovered)
		}
	}()
	scanned, err := pgquery.Scan(sql)
	if err != nil {
		return false, err
	}
	for _, token := range scanned.GetTokens() {
		if token.GetToken() == pg_query.Token_UIDENT {
			return true, nil
		}
	}
	return false, nil
}

func capabilityStatementHasNoWrites(sql string) bool {
	writes, readable := driveWritesOf(sql)
	return readable && len(writes) == 0
}

func TestEveryReadOfACapabilityCheckRunsInOneReadOnlyTransaction(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{tracer: requestTracer{}})
	for _, class := range append(slices.Clone(rig.classes), deployCapabilityCaller(t, rig)) {
		t.Run(class.name, func(t *testing.T) {
			targets, policy := titleUpdate(capabilityTitled, "Renamed by the "+class.name+" check")
			step := oneStep(t, class.name, rig.tracedAsk(t, class, "dispatch_issue_update", targets, policy))
			if step.Verdict != "at-call" {
				requirePairedWithCall(t, class.name, step, rig.makeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil))
			}
		})
	}
}

func TestEveryReadOfACloseCheckRunsInOneReadOnlyTransaction(t *testing.T) {
	fillCapabilityMatrixAlone(t, "issues")
	t.Parallel()
	for _, row := range []unsettledCloseRow{
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "close-current-sequence", issue: matrixIssue(matrixRenamed),
			body: map[string]any{"status": "done"}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusOK}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "close-current-sequence-pending", issue: matrixIssue(matrixRenamed),
			body: map[string]any{"status": "done"}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: "ISSUE_CHANGED"}},
		{edit: unsettledEdit, ahead: new(1), issuePatchRow: issuePatchRow{name: "close-settled-sequence", issue: matrixIssue(matrixRenamed),
			body: map[string]any{"status": "done"}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusOK}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "close-proposed-parent-depth", issue: matrixIssue(matrixAssigned),
			body: map[string]any{"status": "done", "parent": matrixIssue(matrixDeepBottom)}, verdict: "denied", code: "PARENT_TOO_DEEP", status: http.StatusConflict, refusal: "PARENT_TOO_DEEP"}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "close-proposed-parent-cycle", issue: matrixIssue(matrixDeepRoot),
			body: map[string]any{"status": "done", "parent": matrixIssue(matrixDeepRoot + 1)}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: "ISSUE_CYCLE"}},
		{ahead: new(0), issuePatchRow: issuePatchRow{name: "status-current-sequence", issue: matrixIssue(matrixCascadeParent),
			body: map[string]any{"status": "done", "include_children": true}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusOK}},
		{edit: unsettledEdit, ahead: new(0), issuePatchRow: issuePatchRow{name: "status-current-sequence-pending", issue: matrixIssue(matrixAssigned),
			body: map[string]any{"status": "done", "include_children": true}, verdict: "at-call", code: "ISSUE_CHANGED", reason: "RULE_AT_CALL", status: http.StatusConflict, refusal: "ISSUE_CHANGED"}},
		{issuePatchRow: issuePatchRow{name: "status-implicit-child-close", issue: matrixIssue(matrixCascadeParent),
			body: map[string]any{"status": "done", "include_children": true}, verdict: "at-call", code: "PARENT_STATUS_CONFLICT", reason: "RULE_AT_CALL", status: http.StatusOK}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newUnsettledMatrixRig(t)
			prepareCapabilityCloseTrace(t, rig, row)
			if row.issue == matrixIssue(matrixCascadeParent) {
				for _, twin := range []*brokerTokenRig{rig.check, rig.call} {
					children := countRows(t, twin.database, `select count(*) from issues where key = $1 and parent_key = $2 and closed_at is null`,
						matrixIssue(matrixCascadeChild), row.issue)
					if children != 1 {
						t.Fatalf("the status trace has %d open children, want its cascade child", children)
					}
				}
			}
			targets := map[string]string{"issue": row.issue}
			answer := rig.tracedAsk(t, rig.class, "dispatch_issue_update", targets, row.body)
			step := oneStep(t, row.name, answer)
			if answer.Decision != row.verdict || len(answer.Gaps) != 0 || step.Verdict != row.verdict || step.Code != row.code || step.Reason != row.reason ||
				step.Method != http.MethodPatch || step.Route != "/api/v2/issues/{key}" || step.Path != "/api/v2/issues/"+row.issue {
				t.Errorf("the close trace answered %+v, want %s %s %s at the issue's PATCH", answer, row.verdict, row.reason, row.code)
			}
			owed, err := docs.IssueOwesSettlement(t.Context(), rig.check.database.Pool, row.issue)
			if err != nil || owed != (row.edit != "") {
				t.Fatalf("the check left settlement owed %t (%v), want %t", owed, err, row.edit != "")
			}
			call := rig.makeCall(t, rig.class, "dispatch_issue_update", callArguments(targets, row.body), nil)
			requireStepAsCall(t, row.name, step, call, matrixWant{})
			if call.status != row.status || call.code != row.refusal {
				t.Errorf("the close call answered %d %s, want %d %s", call.status, call.body, row.status, row.refusal)
			}
			if row.issue == matrixIssue(matrixCascadeParent) {
				for _, key := range []string{row.issue, matrixIssue(matrixCascadeChild)} {
					read := rig.call.serve(rig.class.request(t, http.MethodGet, "/api/v1/issues/"+key, nil))
					requireTaken(t, "read the cascaded close", read, http.StatusOK)
					if issue := decodeBody[model.Issue](t, read); issue.ClosedAt == nil || issue.Status != "done" {
						t.Errorf("the status call left %s at %s, want done", key, issue.Status)
					}
				}
			}
		})
	}
	const firstAsk = `:::ask{#first-ask urgency="low" multiple="false"}` + "\nWhich key do we rotate first?\n:::\n"
	for _, statusChange := range []bool{false, true} {
		for _, pending := range []bool{false, true} {
			name := "close-without-sequence"
			if statusChange {
				name = "status-without-sequence"
			}
			if pending {
				name += "-pending-first-ask"
			} else {
				name += "-settled"
			}
			t.Run(name, func(t *testing.T) {
				t.Parallel()
				rig := newUnsettledMatrixRig(t)
				row := unsettledCloseRow{issuePatchRow: issuePatchRow{name: name, issue: matrixIssue(matrixRenamed), body: map[string]any{"status": "done"}}}
				if statusChange {
					row.body["include_children"] = true
				}
				want := matrixWant{verdict: "allowed", status: http.StatusOK}
				if pending {
					row.edit = firstAsk
					want.verdict, want.code, want.reason = "at-call", "DOCUMENT_UNLOADABLE", "RULE_AT_CALL"
				}
				prepareCapabilityCloseTrace(t, rig, row)
				if _, supplied := row.body["expected_sequence"]; supplied {
					t.Fatal("the first-ask trace must omit expected_sequence")
				}
				targets := map[string]string{"issue": row.issue}
				answer := rig.tracedAsk(t, rig.class, "dispatch_issue_update", targets, row.body)
				step := oneStep(t, name, answer)
				if answer.Decision != want.verdict || len(answer.Gaps) != 0 || step.Verdict != want.verdict || step.Code != want.code || step.Reason != want.reason {
					t.Errorf("the first-ask trace answered %+v, want %s %s %s", answer, want.verdict, want.reason, want.code)
				}
				if asks := countRows(t, rig.check.database, `select count(*) from asks where issue_key = $1`, row.issue); asks != 0 {
					t.Fatalf("the check opened %d asks, want none before the call", asks)
				}
				owed, err := docs.IssueOwesSettlement(t.Context(), rig.check.database.Pool, row.issue)
				if err != nil || owed != pending {
					t.Fatalf("the check left settlement owed %t (%v), want %t", owed, err, pending)
				}
				call := rig.makeCall(t, rig.class, "dispatch_issue_update", callArguments(targets, row.body), nil)
				requireStepAsCall(t, name, step, call, want)
				if call.status != http.StatusOK {
					t.Fatalf("the first-ask close answered %d %s, want 200", call.status, call.body)
				}
				var states []string
				if err := rig.call.database.Pool.QueryRow(t.Context(), `select coalesce(array_agg(state), '{}') from asks where issue_key = $1`, row.issue).Scan(&states); err != nil {
					t.Fatalf("read the settled ask: %v", err)
				}
				wantStates := []string{}
				if pending {
					wantStates = []string{"resolved"}
				}
				if !slices.Equal(states, wantStates) {
					t.Errorf("the close left asks %v, want %v", states, wantStates)
				}
			})
		}
	}
}

func TestEveryReadOfANoOpCheckRunsInOneReadOnlyTransaction(t *testing.T) {
	t.Parallel()
	for _, noOp := range unreadableStateNoOps {
		t.Run("readable-no-op/"+noOp.tool, func(t *testing.T) {
			t.Parallel()
			familyName := map[string]string{"dispatch_resolve_comment": "comments", "dispatch_resolve_ask": "asks", "dispatch_result": "records"}[noOp.tool]
			family := capabilityMatrixFamilies[familyName]
			var options testServerOptions
			if family.options != nil {
				options = family.options(t)
			}
			issuer := newServiceTokenIssuer(t)
			options.store = storetest.OpenFilled(t, capabilityMatrixFixture(t))
			options.tracer, options.oidc = requestTracer{}, issuer.verifier(t)
			twin := newCapabilityServingRig(t, options, false, serveDelegationForTest)
			seedMember(t, twin.database, twin.deps, unlistedPerson, "full", "")
			seedMember(t, twin.database, twin.deps, unreadableRowRestricted, string(model.MemberRestricted), "")
			rig := capabilityRig{check: twin, call: twin}
			var readers []unreadableStateCaller
			for _, caller := range unreadableStateOtherCallers(t, twin, issuer) {
				if caller.readsOnlyItsConversations {
					readers = append(readers, caller)
				}
			}
			naming := newBrokerCaller(t)
			scoped := liveNamedToken(naming.jkt)
			scoped.Person, scoped.Projects = unreadableRowRestricted, []string{unreadableStateNoOpProject}
			const token = "the restricted member's readable no-op token"
			twin.broker.Says(token, scoped)
			readers = append(readers, unreadableStateCaller{name: "restricted-project-scoped", session: brokerTestSession, request: unreadableStatePresenting(naming, token)})
			if len(readers) != 3 {
				t.Fatalf("the no-op trace has %d restricted readers, want browser, personal and project-scoped", len(readers))
			}
			issue := createdIssue(t, "file the readable no-op issue", twin.asPerson(t, http.MethodPost, "/api/v1/issues",
				map[string]any{"project": unreadableStateNoOpProject, "title": "Readable no-op trace", "force": true})).Key
			uploadDocument(t, twin.handler, "/api/v1/issues/"+issue, "verification.md", twoChecks)
			gates := unreadableStateGatedCallers(t, twin, issuer)
			for index, reader := range readers {
				t.Run(reader.name, func(t *testing.T) {
					targets, policy := noOp.seed(t, twin, issue, reader)
					class := credentialClass{name: reader.name, session: reader.session, acting: reader.actor != nil, request: reader.request}
					set := rig.makeCall(t, class, noOp.tool, callArguments(targets, policy), nil)
					if set.status != http.StatusOK {
						t.Fatalf("set the no-op state: %d %s, want 200", set.status, set.body)
					}
					var settled bool
					var statement, id string
					switch noOp.tool {
					case "dispatch_resolve_comment":
						statement, id = `select resolved from comments where id = $1::uuid`, targets["comment"]
					case "dispatch_resolve_ask":
						statement, id = `select state = 'resolved' from asks where id = $1::uuid`, targets["ask"]
					case "dispatch_result":
						statement, id = `select exists(select from check_result_retractions where result_id = $1::uuid)`, targets["retract"]
					}
					if err := twin.database.Pool.QueryRow(t.Context(), statement, id).Scan(&settled); err != nil || !settled {
						t.Fatalf("the no-op fixture has not reached its state: settled %t (%v)", settled, err)
					}
					answer := rig.tracedAsk(t, class, noOp.tool, targets, policy)
					step := oneStep(t, reader.name, answer)
					if answer.Decision != "allowed" || len(answer.Gaps) != 0 || step.Verdict != "allowed" || step.Method+" "+step.Route != noOp.route {
						t.Errorf("the readable no-op trace answered %+v, want allowed %s", answer, noOp.route)
					}
					requirePairedWithCall(t, reader.name, step, rig.makeCall(t, class, noOp.tool, callArguments(targets, policy), nil))
					if index != 0 {
						return
					}
					for _, gated := range gates {
						t.Run(gated.name, func(t *testing.T) {
							class := credentialClass{name: gated.name, session: gated.session, acting: gated.actor != nil, request: gated.request}
							answer := rig.tracedAsk(t, class, noOp.tool, targets, policy)
							step := oneStep(t, gated.name, answer)
							if answer.Decision != "denied" || len(answer.Gaps) != 0 || step.Verdict != "denied" || step.Code != gated.gate || step.Method+" "+step.Route != noOp.route {
								t.Errorf("the early-gated no-op trace answered %+v, want denied %s on %s", answer, gated.gate, noOp.route)
							}
							requirePairedWithCall(t, gated.name, step, rig.makeCall(t, class, noOp.tool, callArguments(targets, policy), nil))
						})
					}
				})
			}
		})
	}
}

func TestThePatchStillLocksTheControllerBindingItRechecks(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{tracer: requestTracer{}})
	controller := newBrokerCaller(t)
	answer := liveNamedToken(controller.jkt)
	answer.Session = capabilityControllerSession
	rig.check.broker.Says("controller", answer)
	trace := &requestTrace{}
	request := controller.presenting(t, http.MethodPatch, "/api/v2/issues/"+capabilityControlled, "controller", map[string]any{"priority": 0})
	request.Header.Set("Idempotency-Key", `"a-controllers-p0-patch"`)
	response := rig.check.serve(request.WithContext(context.WithValue(request.Context(), requestTraceKey{}, trace)))
	if response.Code != http.StatusOK {
		t.Fatalf("the controller's P0 PATCH answered %d %s, want 200", response.Code, response.Body)
	}
	if !slices.ContainsFunc(trace.read(), func(statement requestTraceStatement) bool {
		sql := strings.ToLower(statement.sql)
		return statement.before == 'T' && statement.after == 'T' && strings.Contains(sql, "from project_controllers") && strings.Contains(sql, "for share")
	}) {
		t.Errorf("the controller's P0 PATCH read its binding with no for share lock in its transaction: %+v", trace.read())
	}
}

func TestACallValueTheToolSpecRefusesIsRefusedWithNoVerdict(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	for _, row := range []struct {
		name   string
		body   map[string]any
		naming string
	}{
		{"a declared argument of the wrong kind", capabilityRequest(writer, "dispatch_issue_update", map[string]string{"issue": capabilityTitled}, map[string]any{"title": 5}), "title"},
		{"a name in both targets and policy", capabilityRequest(writer, "dispatch_issue_update", map[string]string{"issue": capabilityTitled}, map[string]any{"issue": capabilityOwnP0, "title": "Two issues"}), "issue"},
		{"actor in targets", capabilityRequest(writer, "dispatch_issue_update", map[string]string{"issue": capabilityTitled, "actor": brokerTestSession}, map[string]any{"title": "Named by two actors"}), "actor"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := rig.send(t, writer, row.body, nil).response
			refusal := decodeBody[refusalAnswer](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != "INVALID_BODY" || !strings.Contains(refusal.Error, row.naming) {
				t.Fatalf("%s answered %d %s, want 400 INVALID_BODY naming %s", row.name, response.Code, response.Body, row.naming)
			}
			if strings.Contains(response.Body.String(), `"verdict"`) || strings.Contains(response.Body.String(), `"steps"`) {
				t.Errorf("%s answered a verdict: %s", row.name, response.Body)
			}
		})
	}
}

func TestACapabilityCheckRequiresACommandBeforeItPlansTheCall(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	for _, row := range []struct {
		name string
		body map[string]any
		code string
	}{
		{"an empty body", map[string]any{}, "INVALID_BODY"},
		{"a call with no command", map[string]any{"targets": map[string]string{"issue": capabilityTitled}, "policy": map[string]any{"title": "Renamed by no command"}}, "INVALID_BODY"},
		{"an empty command", map[string]any{"command": ""}, "INVALID_BODY"},
		{"a null command", map[string]any{"command": nil}, "INVALID_BODY"},
		{"no command and actor in targets", map[string]any{"targets": map[string]string{"actor": brokerTestSession}}, "INVALID_BODY"},
		{"a command of the wrong kind", map[string]any{"command": 5}, "INVALID_JSON"},
	} {
		t.Run(row.name, func(t *testing.T) {
			response := rig.send(t, writer, row.body, nil).response
			refusal := decodeBody[refusalAnswer](t, response)
			if response.Code != http.StatusBadRequest || refusal.Code != row.code || !strings.Contains(refusal.Error, "command") {
				t.Fatalf("%s answered %d %s, want 400 %s naming command", row.name, response.Code, response.Body, row.code)
			}
		})
	}
	t.Run("a command path no binding holds", func(t *testing.T) {
		const command = "issue no-such-command"
		answer := rig.ask(t, writer, command, map[string]string{"issue": capabilityTitled}, nil).answer
		if answer.Command != command || answer.Decision != "at-call" || len(answer.Steps) != 0 ||
			len(answer.Gaps) != 1 || answer.Gaps[0].Reason != "NO_DECLARATION" || answer.Gaps[0].Input != command {
			t.Errorf("%s answered %+v, want decision at-call and one NO_DECLARATION gap naming the command", command, answer)
		}
	})
}

func TestACallWithoutItsProseIsJudged(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	targets := map[string]string{"issue": capabilityTitled}
	step := oneStep(t, "a comment with no body", rig.ask(t, writer, "dispatch_comment", targets, nil).answer)
	if step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/comments" || step.Verdict != "allowed" {
		t.Errorf("a comment with no body answered %+v, want POST /api/v2/issues/{key}/comments allowed", step)
	}
	arguments := callArguments(targets, map[string]any{"body": "The prose the client never sends to a check."})
	requirePairedWithCall(t, "a comment with no body", step, rig.makeCall(t, writer, "dispatch_comment", arguments, nil))
}

func TestALensCheckRefusesInvalidInputBeforeReadingItsNodes(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	missingLens := lensAddress(capabilityMissingID)
	otherActor := map[string]any{"kind": "session", "id": "ses-another-lens-writer"}
	for _, row := range []struct {
		name, class, code string
		policy, added     map[string]any
	}{
		{
			name:   "blank finding with missing on",
			class:  "person-broker",
			code:   "LENS_INPUT",
			policy: map[string]any{"on": missingLens, "kind": "trade-off", "findings": []any{"   "}},
		},
		{
			name:   "blank finding with missing triggered_by",
			class:  "person-broker",
			code:   "LENS_INPUT",
			policy: map[string]any{"on": "dispatch://" + capabilityTitled, "kind": "trade-off", "triggered_by": missingLens, "findings": []any{"   "}},
		},
		{
			name:   "actor mismatch with missing on",
			class:  "person-broker",
			code:   "ACTOR_SESSION_MISMATCH",
			policy: map[string]any{"on": missingLens, "kind": "trade-off", "actor": otherActor},
			added:  map[string]any{"actor": otherActor},
		},
		{
			name:   "author visibility with no person and missing on",
			class:  "shared-agent",
			code:   "AUTHOR_NAMES_NOBODY",
			policy: map[string]any{"on": missingLens, "kind": "botec", "visibility": "author"},
		},
	} {
		t.Run(row.name, func(t *testing.T) {
			caller := rig.class(t, row.class)
			targets := map[string]string{"issue": capabilityTitled}
			answer := rig.ask(t, caller, "dispatch_lens", targets, row.policy).answer
			step := oneStep(t, row.name, answer)
			if answer.Decision != "denied" || step.Verdict != "denied" || step.Code != row.code {
				t.Errorf("%s answered %+v, want denied %s", row.name, answer, row.code)
			}
			args := callArguments(targets, row.policy)
			delete(args, "actor")
			requirePairedWithCall(t, row.name, step, rig.makeCall(t, caller, "dispatch_lens", args, row.added))
		})
	}
}

func TestABlankUploadPastTheRenderingBoundIsDenied(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	blankTooLarge := strings.Repeat("\u00a0\n\n", 16385)
	for _, row := range []struct {
		name    string
		targets map[string]string
	}{
		{name: "issue-upload", targets: map[string]string{"issue": capabilityTitled}},
		{name: "project-upload", targets: map[string]string{"project": brokerTestProject}},
	} {
		t.Run(row.name, func(t *testing.T) {
			policy := map[string]any{"name": "blank-large-" + row.name + ".md", "content": blankTooLarge}
			answer := rig.ask(t, writer, "dispatch_artifact", row.targets, policy).answer
			step := oneStep(t, row.name, answer)
			call := rig.makeCall(t, writer, "dispatch_artifact", callArguments(row.targets, policy), nil)
			if call.status != http.StatusRequestEntityTooLarge || call.code != "REQUEST_TOO_LARGE" {
				t.Errorf("%s call answered %d %s, want 413 REQUEST_TOO_LARGE", row.name, call.status, call.body)
			}
			if answer.Decision != "denied" || step.Verdict != "denied" || step.Code != "REQUEST_TOO_LARGE" {
				t.Errorf("%s answered %+v, want denied REQUEST_TOO_LARGE", row.name, answer)
			}
			requirePairedWithCall(t, row.name, step, call)
		})
	}
}

func TestARewordOfABlockAskIsDecidedAtTheCallByTheRoomInItsDocument(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	rig.call = rig.check
	writer, browser := rig.class(t, "person-broker"), rig.class(t, "browser")
	for _, row := range []struct {
		block         string
		bytes, status int
		code          string
	}{
		{block: "in-a-full-document", bytes: pmdoc.MaxDocumentBytes - 200, status: http.StatusRequestEntityTooLarge, code: "REQUEST_TOO_LARGE"},
		{block: "in-a-short-document", bytes: 1000, status: http.StatusOK},
	} {
		t.Run(row.block, func(t *testing.T) {
			block := "\n\n:::ask{#" + row.block + " urgency=\"med\" multiple=\"false\"}\nWhich block has room for more words?\n:::\n"
			prose := row.bytes - len(block)
			words := (prose - 1) / len("word ")
			created := rig.check.serve(browser.request(t, http.MethodPost, "/api/v1/projects/"+brokerTestProject+"/artifacts", map[string]any{
				"name": row.block + ".md", "content": strings.Repeat("word ", words) + strings.Repeat("w", prose-words*len("word ")) + block,
			}))
			requireTaken(t, "upload the document of the ask "+row.block, created, http.StatusCreated)
			ask := testwait.Until(t, "the settlement to index the ask "+row.block, func() (string, bool) {
				var id string
				err := rig.check.database.Pool.QueryRow(t.Context(), `select id::text from asks where block_id = $1`, row.block).Scan(&id)
				return id, err == nil
			})
			targets := map[string]string{"ask": ask}
			policy := map[string]any{"options": []any{map[string]any{"label": "Neither", "description": strings.Repeat("word ", 1000)}}}
			step := oneStep(t, row.block, rig.ask(t, writer, "dispatch_edit_ask", targets, policy).answer)
			if step.Verdict != "at-call" || step.Reason != "RULE_AT_CALL" || step.Code != "ASK_BLOCK_TEXT" {
				t.Errorf("the reword of the ask %s is judged %+v, want at-call RULE_AT_CALL ASK_BLOCK_TEXT", row.block, step)
			}
			if call := rig.makeCall(t, writer, "dispatch_edit_ask", callArguments(targets, policy), nil); call.status != row.status || call.code != row.code {
				t.Errorf("the reword of the ask %s answered %d %.300s, want %d %s", row.block, call.status, call.body, row.status, row.code)
			}
		})
	}
}

func TestACheckKeepsEachNumberAsItsRequestWritesIt(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	create := `"project":"` + brokerTestProject + `","title":"Numbered","force":true,"priority":`
	for _, row := range []struct{ name, check, method, path, call string }{
		{"priority 1.0", `{"command":"dispatch_issue","policy":{` + create + `1.0}}`, http.MethodPost, "/api/v2/issues", `{` + create + `1.0}`},
		{"priority 1e0", `{"command":"dispatch_issue","policy":{` + create + `1e0}}`, http.MethodPost, "/api/v2/issues", `{` + create + `1e0}`},
		{"expected_sequence 1.0", `{"command":"dispatch_issue_update","targets":{"issue":"` + capabilityTitled + `"},"policy":{"title":"Numbered","expected_sequence":1.0}}`,
			http.MethodPatch, "/api/v2/issues/" + capabilityTitled, `{"title":"Numbered","expected_sequence":1.0}`},
	} {
		t.Run(row.name, func(t *testing.T) {
			checked := rig.check.serve(writer.request(t, http.MethodPost, capabilityChecksPath, json.RawMessage(row.check)))
			step := oneStep(t, row.name, decodeBody[capabilityAnswerForTest](t, checked))
			call := rig.call.serve(writer.request(t, row.method, row.path, json.RawMessage(row.call)))
			if call.Code != http.StatusBadRequest || step.Verdict == "allowed" || step.Code != responseCode(t, call) {
				t.Errorf("the check answered %+v, and its call %d %s, want the refusal of a number that is no whole one", step, call.Code, call.Body)
			}
		})
	}
}

func TestACreatesProjectIsReadAsTheCreateTrimsIt(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	const what = "a create naming its project with spaces around it"
	policy := map[string]any{"project": " " + brokerTestProject + " ", "title": "Filed with spaces around its project", "force": true}
	step := oneStep(t, what, rig.ask(t, writer, "dispatch_issue", nil, policy).answer)
	if step.Method != http.MethodPost || step.Route != "/api/v2/issues" || step.Verdict != "allowed" {
		t.Errorf("%s answered %+v, want POST /api/v2/issues allowed", what, step)
	}
	requirePairedWithCall(t, what, step, rig.makeCall(t, writer, "dispatch_issue", callArguments(nil, policy), nil))
}

func TestAMappingTheStepsDecoderRefusesIsNeverAllowed(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	for _, row := range []struct {
		name, command string
		targets       map[string]string
		policy        map[string]any
		input         string
	}{
		{"an issue update with a reason", "dispatch_issue_update", map[string]string{"issue": capabilityTitled}, map[string]any{"title": "Renamed with a reason", "reason": "the old title was wrong"}, "reason"},
	} {
		t.Run(row.name, func(t *testing.T) {
			answer := rig.ask(t, writer, row.command, row.targets, row.policy).answer
			named := slices.ContainsFunc(answer.Gaps, func(gap capabilityGapForTest) bool { return gap.Input == row.input }) ||
				slices.ContainsFunc(answer.Steps, func(step capabilityStepForTest) bool {
					return step.Reason == "INPUT_REFUSED" && step.Input == row.input
				})
			if answer.Decision == "allowed" || !named {
				t.Errorf("%s answered %+v, want a gap or an INPUT_REFUSED step naming %s, and no allowed decision", row.name, answer, row.input)
			}
		})
	}
}

func TestACommandBindingOfARouteIsOneStepOfItsRoute(t *testing.T) {
	t.Parallel()
	update := cliInputRow()
	update.Versions = onlyV2
	update.CLI[0].Fixed = []CLIFixed{{CLIInput{PartBody, "kind"}, "note"}}
	update.CLI[0].Bind = []CLIBind{
		{CLIInput: CLIInput{PartPath, "id"}, Flag: "--comment"},
		{CLIInput: CLIInput{PartBody, "body"}, Item: true},
	}
	update.Body = requestBody{Kind: bodyJSON, Type: struct {
		Body string `json:"body"`
		Kind string `json:"kind"`
	}{}}
	routes := mountRow(update)
	for _, row := range []routeRow{
		{Method: http.MethodPost, Pattern: "/issues/{key}/notes", Versions: onlyV2, Shape: routeShape{Status: http.StatusNoContent},
			Body: requestBody{Kind: bodyJSON, Type: struct {
				Body string `json:"body"`
			}{}}, CLI: []cliBinding{{
				Path: "note add", Bind: []CLIBind{{CLIInput: CLIInput{PartPath, "key"}, Flag: "--issue"}, {CLIInput: CLIInput{PartBody, "body"}, Item: true}},
				Variant:  &CLIVariant{TargetFlag: "--issue", Flags: []string{"--issue"}, Output: "issue notes"},
				Examples: []string{"note add --issue ACME-1 hello", "note add --issue ACME-2 again"},
			}}},
		{Method: http.MethodPost, Pattern: "/artifacts/{id}/notes", Versions: onlyV2, Shape: routeShape{Status: http.StatusNoContent},
			Body: requestBody{Kind: bodyJSON, Type: struct {
				Body string `json:"body"`
			}{}}, CLI: []cliBinding{{
				Path: "note add", Bind: []CLIBind{{CLIInput: CLIInput{PartPath, "id"}, Flag: "--artifact"}, {CLIInput: CLIInput{PartBody, "body"}, Item: true}},
				Variant:  &CLIVariant{TargetFlag: "--artifact", Flags: []string{"--artifact"}, Output: "artifact notes"},
				Examples: []string{"note add --artifact a1 hello", "note add --artifact a2 again"},
			}}},
	} {
		routes = append(routes, mountRow(row)...)
	}

	steps, gaps, held := cliBindingSteps(routes, "comment update", map[string]any{"id": "c1", "body": "Revised", "colour": "blue"})
	if !held || len(steps) != 1 {
		t.Fatalf("comment update planned %d steps (held %t), want one", len(steps), held)
	}
	step := steps[0]
	var body map[string]any
	if err := json.Unmarshal(step.body, &body); err != nil {
		t.Fatalf("the step's body %s: %v", step.body, err)
	}
	if step.route.Method != http.MethodPatch || step.route.Pattern != "/api/v2/comments/{id}" || step.path != "/api/v2/comments/c1" ||
		step.values.PathValue("id") != "c1" || body["kind"] != "note" || body["body"] != "Revised" || len(body) != 2 {
		t.Errorf("comment update planned %s %s at %s, values %v, body %s; want PATCH /api/v2/comments/{id} at /api/v2/comments/c1 with its fixed kind and its bound body",
			step.route.Method, step.route.Pattern, step.path, step.values, step.body)
	}
	if len(gaps) != 1 || gaps[0].Reason != gapInputNotDeclared || gaps[0].Input != "colour" {
		t.Errorf("comment update's gaps %+v, want one INPUT_NOT_DECLARED gap naming colour", gaps)
	}

	steps, gaps, held = cliBindingSteps(routes, "note add", map[string]any{"key": "ACME-1", "body": "hello"})
	if !held || len(steps) != 1 || steps[0].path != "/api/v2/issues/ACME-1/notes" || len(gaps) != 0 {
		t.Errorf("note add naming its issue planned %+v with gaps %+v, want one step on the issue's notes", steps, gaps)
	}
	steps, gaps, held = cliBindingSteps(routes, "note add", map[string]any{"key": "ACME-1", "id": "a1", "body": "hello"})
	if !held || len(steps) != 0 || len(gaps) != 1 || gaps[0].Reason != gapRouteNotChosen {
		t.Errorf("note add naming both target flags planned %+v with gaps %+v, want no step and one ROUTE_NOT_CHOSEN gap", steps, gaps)
	}
	if _, _, held := cliBindingSteps(routes, "note remove", map[string]any{}); held {
		t.Errorf("a command path no binding holds was held")
	}
}
