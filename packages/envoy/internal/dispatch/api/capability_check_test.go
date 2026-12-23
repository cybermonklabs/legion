package api

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/clock/clocktest"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// writeStatement is SQL that writes a row: an insert, an update (not a FOR UPDATE lock), a delete,
// a merge or a truncate, anywhere in the statement, a CTE's included.
var writeStatement = regexp.MustCompile(
	`\b(?:insert into|delete from|merge into|truncate)\b|\bupdate [a-z_."]+(?: (?:as )?[a-z_]+)? set\b`)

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

// TestABodyPastItsRoutesBoundIsJudgedAsItsCall: a step whose body runs past its route's bound is
// at-call INPUT_REFUSED with the code and the message its call is refused with, the bound's 413,
// whether no layer refuses its caller (a person's broker token), the limited-token gate does (a
// read-only token) or the project check does (a token naming its own project, about an issue of
// another): the drain answers such a call the bound's refusal in place of whatever a layer inside
// it answers (drainBeforeAnswer).
//
// The title is "<" over and over. The check's request carries it as the client wrote it, so that
// request stays within the check's own bound; the step's planned body and its call carry it as
// json.Marshal writes it, each "<" as the six bytes \u003c, past the route's.
func TestABodyPastItsRoutesBoundIsJudgedAsItsCall(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	title := strings.Repeat("<", int(maxJSONRequestBytes)/len(`\u003c`)+1)
	want := matrixWant{verdict: "at-call", reason: "INPUT_REFUSED", code: "REQUEST_TOO_LARGE", status: http.StatusRequestEntityTooLarge}
	for _, row := range []struct{ class, issue string }{
		{"person-broker", capabilityTitled},
		{"read-only-broker", capabilityTitled},
		{"project-scoped", capabilityPrivateIssue},
	} {
		t.Run(row.class, func(t *testing.T) {
			class := rig.class(t, row.class)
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
			response := rig.check.serve(request)
			if response.Code != http.StatusOK {
				t.Fatalf("the check answered %d %s, want 200", response.Code, response.Body)
			}
			what := row.class + "'s title past the bound on " + row.issue
			step := oneStep(t, what, decodeBody[capabilityAnswerForTest](t, response))
			call := rig.makeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil)
			var refusal refusalAnswer
			_ = json.Unmarshal([]byte(call.body), &refusal)
			if step.Verdict != want.verdict || step.Reason != want.reason || step.Code != want.code || step.Message != refusal.Error {
				t.Errorf("%s: the step is %+v, want %s in its call's words; its call answered %d %s", what, step, want, call.status, call.body)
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
		cacheClock.Set(cacheClock.Now().Add(ciphertoken.AffirmativeCacheTTL))
	}
	if !slices.Equal(verdicts, []string{"denied", "allowed"}) {
		t.Errorf("the two keyed checks answered %v, want denied then allowed once the token holds p0", verdicts)
	}
	if held := countRows(t, rig.check.database, `select count(*) from request_keys where idempotency_key = $1`, key); held != 0 {
		t.Errorf("the request keys hold %d rows for the check's key, want none", held)
	}
}

// callerResolutionWrites are the writes the caller's own resolution makes, each by its table and the
// columns it writes: a broker token's spent proof (dpopreplay's insert into dpop_proofs), a personal
// or read-only token's use (agentTokenUse), a signed-in person's own row (peoplestore's Record,
// and its Confirm and ConfirmSubject, which Membership.Confirm writes through its rule), and the
// end of a lapsed sign-in, which advances the person's session generation (peoplestore's
// EndSubject and RevokeSessions, revokeSessionsSQL). A broker token's session tie is one too
// (access.TieSession): brokerTokenActor makes it through recordSessionToken as it resolves the
// caller, which routeHandler's decideBrokerToken does on every route outside all of its layers.
// Its insert is a CTE beside the shared lock it takes, so callerResolutionWrite knows it by its
// whole statement (sessionTieStatement).
var callerResolutionWrites = []resolutionWrite{
	{table: "dpop_proofs", columns: []string{"expires_at", "htu", "jti"}},
	{table: "agent_tokens", columns: []string{"last_used_at"}},
	{table: "agent_read_tokens", columns: []string{"last_used_at"}},
	{table: "people", columns: []string{"email"}},
	{table: "people", columns: []string{"confirmed_at", "refresh_token"}},
	{table: "user_sessions", columns: []string{"generation", "login"}},
}

// sessionTieStatement is the statement access.TieSession sends, as normalizedStatement reads it.
var sessionTieStatement = sync.OnceValue(func() string {
	var sent statementRecorder
	_ = access.TieSession(context.Background(), &sent, "", "")
	return normalizedStatement(sent.sql)
})

// statementRecorder keeps the last statement it is sent, which it answers with no row.
type statementRecorder struct{ sql string }

func (sent *statementRecorder) Query(_ context.Context, sql string, _ ...any) (pgx.Rows, error) {
	sent.sql = sql
	return nil, pgx.ErrNoRows
}

func (sent *statementRecorder) QueryRow(_ context.Context, sql string, _ ...any) pgx.Row {
	sent.sql = sql
	return refusedRow{err: pgx.ErrNoRows}
}

// checkBegins is the index of the statement that begins the check's transaction, -1 for none.
func checkBegins(statements []capabilityStatement) int {
	return slices.IndexFunc(statements, func(statement capabilityStatement) bool {
		return strings.HasPrefix(strings.ToLower(strings.TrimSpace(statement.sql)), "begin")
	})
}

type resolutionWrite struct {
	table   string
	columns []string
}

var (
	insertedColumns = regexp.MustCompile(`^insert into (?:public\.)?(\w+)(?: as \w+)? \(([^)]*)\)`)
	updatedColumns  = regexp.MustCompile(`^update (?:public\.)?(\w+)(?: as \w+)? set (.*?)(?: where | returning |$)`)
	conflictColumns = regexp.MustCompile(` do update set (.*?)(?: where | returning |$)`)
)

// callerResolutionWrite reports whether sql is one of callerResolutionWrites: the session tie's
// statement, or a single-table insert or update whose table and set of written columns are one
// entry's exactly, so another write of the same table, such as a token's revoke, is not.
func callerResolutionWrite(sql string) bool {
	normalized := normalizedStatement(sql)
	if normalized == sessionTieStatement() {
		return true
	}
	var table string
	var columns []string
	if match := insertedColumns.FindStringSubmatch(normalized); match != nil {
		table = match[1]
		for _, column := range strings.Split(match[2], ",") {
			columns = append(columns, strings.TrimSpace(column))
		}
		if conflict := conflictColumns.FindStringSubmatch(normalized); conflict != nil {
			columns = append(columns, assignedColumns(conflict[1])...)
		}
	} else if match := updatedColumns.FindStringSubmatch(normalized); match != nil {
		table, columns = match[1], assignedColumns(match[2])
	} else {
		return false
	}
	slices.Sort(columns)
	columns = slices.Compact(columns)
	return slices.ContainsFunc(callerResolutionWrites, func(write resolutionWrite) bool {
		return write.table == table && slices.Equal(write.columns, columns)
	})
}

// assignedColumns is the column each assignment of a set list assigns, splitting the list at the
// commas outside parentheses.
func assignedColumns(list string) []string {
	var columns []string
	depth, start := 0, 0
	assigned := func(assignment string) {
		column, _, _ := strings.Cut(strings.TrimSpace(assignment), "=")
		columns = append(columns, strings.TrimSpace(column))
	}
	for index, char := range list {
		switch char {
		case '(':
			depth++
		case ')':
			depth--
		case ',':
			if depth == 0 {
				assigned(list[start:index])
				start = index + 1
			}
		}
	}
	assigned(list[start:])
	return columns
}

func TestEveryReadOfACapabilityCheckRunsInOneReadOnlyTransaction(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{tracer: capabilityTracer{}})
	for _, class := range rig.classes {
		t.Run(class.name, func(t *testing.T) {
			trace := &capabilityTrace{}
			targets, policy := titleUpdate(capabilityTitled, "Renamed by the "+class.name+" check")
			request := class.request(t, http.MethodPost, capabilityChecksPath, capabilityRequest(class, "dispatch_issue_update", targets, policy))
			response := rig.check.serve(request.WithContext(context.WithValue(request.Context(), capabilityTraceKey{}, trace)))
			if response.Code != http.StatusOK {
				t.Fatalf("%s's check answered %d %s, want 200", class.name, response.Code, response.Body)
			}
			step := oneStep(t, class.name, decodeBody[capabilityAnswerForTest](t, response))
			if step.Verdict != "at-call" {
				requirePairedWithCall(t, class.name, step, rig.makeCall(t, class, "dispatch_issue_update", callArguments(targets, policy), nil))
			}
			statements := trace.read()
			begun := checkBegins(statements)
			if begun < 0 {
				t.Fatalf("the check began no transaction: %+v", statements)
			}
			if begin := strings.ToLower(statements[begun].sql); !strings.Contains(begin, "repeatable read") || !strings.Contains(begin, "read only") {
				t.Errorf("the check began %q, want a repeatable read, read only transaction", statements[begun].sql)
			}
			for _, statement := range statements[:begun] {
				if writeStatement.MatchString(strings.ToLower(statement.sql)) && !callerResolutionWrite(statement.sql) {
					t.Errorf("before its transaction the check wrote %q, which is no write of the caller's resolution", statement.sql)
				}
			}
			ended := false
			for _, statement := range statements[begun+1:] {
				lower := strings.ToLower(strings.TrimSpace(statement.sql))
				switch {
				case ended:
					t.Errorf("after its transaction the check ran %q", statement.sql)
				case lower == "rollback" || lower == "commit":
					ended = true
				case !statement.inTx:
					t.Errorf("the check ran %q outside its transaction", statement.sql)
				case lower == "begin" || strings.HasPrefix(lower, "begin "):
					t.Errorf("the check began a second transaction: %q", statement.sql)
				case writeStatement.MatchString(lower):
					t.Errorf("the check wrote: %q", statement.sql)
				case strings.Contains(lower, "pg_advisory") || strings.Contains(lower, "owner_lock"):
					t.Errorf("the check took a lock: %q", statement.sql)
				}
			}
		})
	}
}

func TestThePatchStillLocksTheControllerBindingItRechecks(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{tracer: capabilityTracer{}})
	controller := newBrokerCaller(t)
	answer := liveNamedToken(controller.jkt)
	answer.Session = capabilityControllerSession
	rig.check.broker.Says("controller", answer)
	trace := &capabilityTrace{}
	request := controller.presenting(t, http.MethodPatch, "/api/v2/issues/"+capabilityControlled, "controller", map[string]any{"priority": 0})
	request.Header.Set("Idempotency-Key", `"a-controllers-p0-patch"`)
	response := rig.check.serve(request.WithContext(context.WithValue(request.Context(), capabilityTraceKey{}, trace)))
	if response.Code != http.StatusOK {
		t.Fatalf("the controller's P0 PATCH answered %d %s, want 200", response.Code, response.Body)
	}
	if !slices.ContainsFunc(trace.read(), func(statement capabilityStatement) bool {
		sql := strings.ToLower(statement.sql)
		return statement.inTx && strings.Contains(sql, "from project_controllers") && strings.Contains(sql, "for share")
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

func TestACallWithoutItsProseIsJudged(t *testing.T) {
	t.Parallel()
	rig := newCapabilityRig(t, testServerOptions{})
	writer := rig.class(t, "person-broker")
	targets := map[string]string{"issue": capabilityTitled}
	step := oneStep(t, "a comment with no body", rig.ask(t, writer, "dispatch_comment", targets, nil).answer)
	if step.Method != http.MethodPost || step.Route != "/api/v2/issues/{key}/comments" || step.Verdict != "allowed" {
		t.Errorf("a comment with no body answered %+v, want POST /api/v2/issues/{key}/comments allowed", step)
	}
	// body is a required argument of dispatch_comment, which the going caller refuses a call without.
	arguments := callArguments(targets, map[string]any{"body": "The prose the client never sends to a check."})
	requirePairedWithCall(t, "a comment with no body", step, rig.makeCall(t, writer, "dispatch_comment", arguments, nil))
}

// TestACreatesProjectIsReadAsTheCreateTrimsIt: the create trims the project its body names
// (createIssueFrom), so the check reads that project trimmed too, and judges the create its call
// makes, not a target the caller cannot read.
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
		{"a comment with mention strings", "dispatch_comment", map[string]string{"issue": capabilityTitled}, map[string]any{"mentions": []any{brokerTestSession}}, "mentions"},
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
	update.CLI[0].Fixed = []cliFixed{{cliInput{partBody, "kind"}, "note"}}
	update.CLI[0].Bind = []cliBind{
		{cliInput: cliInput{partPath, "id"}, Flag: "--comment"},
		{cliInput: cliInput{partBody, "body"}, Item: true},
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
				Path: "note add", Bind: []cliBind{{cliInput: cliInput{partPath, "key"}, Flag: "--issue"}, {cliInput: cliInput{partBody, "body"}, Item: true}},
				Variant:  &cliVariant{TargetFlag: "--issue", Flags: []string{"--issue"}, Output: "issue notes"},
				Examples: []string{"note add --issue ACME-1 hello", "note add --issue ACME-2 again"},
			}}},
		{Method: http.MethodPost, Pattern: "/artifacts/{id}/notes", Versions: onlyV2, Shape: routeShape{Status: http.StatusNoContent},
			Body: requestBody{Kind: bodyJSON, Type: struct {
				Body string `json:"body"`
			}{}}, CLI: []cliBinding{{
				Path: "note add", Bind: []cliBind{{cliInput: cliInput{partPath, "id"}, Flag: "--artifact"}, {cliInput: cliInput{partBody, "body"}, Item: true}},
				Variant:  &cliVariant{TargetFlag: "--artifact", Flags: []string{"--artifact"}, Output: "artifact notes"},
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
