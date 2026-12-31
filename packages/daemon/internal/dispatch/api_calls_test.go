package dispatch_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
)

type documentedCall struct {
	send     func(context.Context, *dispatch.HTTPClient, *apiDocument) error
	answer   map[string]any
	refusals []string
}

const (
	callIssue   = "ACME-1"
	callProject = "ACME"
	callUUID    = "11111111-1111-4111-8111-111111111111"
)

var (
	callLaunch = claim.TaskLaunch{Issue: callIssue, Task: "build", Attempt: callUUID, Launch: 1}
	callProof  = claim.TaskLaunchProof{TeamRun: callUUID, BindingID: callUUID}
)

func errorOf[T any](_ T, err error) error { return err }

func sampled[T any](d *apiDocument, schema string) T {
	sample, _ := d.sample(&apiSchema{Ref: "#/components/schemas/" + schema})
	raw, err := json.Marshal(sample)
	if err != nil {
		panic(err)
	}
	var value T
	if err := json.Unmarshal(raw, &value); err != nil {
		panic(fmt.Sprintf("the Go type %T does not take a sample of %s: %v", value, schema, err))
	}
	return value
}

var documentedCalls = map[string]documentedCall{
	"IssueRow": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.IssueRow(ctx, callIssue))
		},
		refusals: []string{dispatch.IssueNotFound},
	},
	"WebhookAppInstalled": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.WebhookAppInstalled(ctx, "acme/app"))
		},
	},
	"RankOrder": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.RankOrder(ctx, callProject))
		},
		answer: map[string]any{"project": callProject},
	},
	"RequestClose": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.RequestClose(ctx, callIssue, sampled[dispatch.CloseRequest](d, "IssueCloseInput")))
		},
		refusals: []string{dispatch.CloseRevisionStale, "CLOSE_CHILD_OPEN", "CLOSE_PULL_REQUEST_OPEN", "CLOSE_DELIVERY_MISSING",
			"CLOSE_CHECK_FAILED", "CLOSE_CHECK_PENDING", "CLOSE_DEFECT_OPEN", "CLOSE_ASK_OPEN"},
	},
	"ReadCloseState": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.ReadCloseState(ctx, callIssue))
		},
	},
	"FoldCloseSequence": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			_, _, err := c.FoldCloseSequence(ctx, callIssue)
			return err
		},
	},
	"PostNoticeComment": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.PostNoticeComment(ctx, callIssue, "body", "key", nil)
		},
		refusals: []string{dispatch.IdempotencyKeyReused, "NOTICE_ARTIFACT_REFUSAL_INVALID"},
	},
	"OutageJoin": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.OutageJoin(ctx, dispatch.OutageJoin{Project: callProject, Item: 1, Effect: 1, Kind: "launch", Subject: "s", Episode: 1, LastError: "e"}))
		},
	},
	"OutageEnd": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.OutageEnd(ctx, callProject, 1, 1)
		},
	},
	"PutRoleHolders": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return c.PutRoleHolders(ctx, callIssue, []dispatch.RoleHolder{sampled[dispatch.RoleHolder](d, "IssueRoleHolderSetEntry")})
		},
	},
	"BindReportLaunch": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return c.BindReportLaunch(ctx, callIssue, callUUID, 1, sampled[report.Binding](d, "Binding"))
		},
	},
	"RetireReportLaunch": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.RetireReportLaunch(ctx, callIssue, callUUID, 1))
		},
	},
	"CancelReportLaunch": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.CancelReportLaunch(ctx, callIssue, callUUID, 1)
		},
	},
	"RunReport": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.RunReport(ctx, callIssue, callUUID))
		},
	},
	"RunReportReceipt": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.RunReportReceipt(ctx, callIssue, callUUID, callUUID))
		},
	},
	"SubmitRunReport": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.SubmitRunReport(ctx, callIssue, callUUID, sampled[report.Submission](d, "Submission")))
		},
	},
	"SubmitRunReportBody": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			body, err := json.Marshal(sampled[report.Submission](d, "Submission"))
			if err != nil {
				return err
			}
			return errorOf(c.SubmitRunReportBody(ctx, callIssue, callUUID, "key", body))
		},
		refusals: []string{dispatch.IssueNotFound},
	},
	"ApplyRunReport": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.ApplyRunReport(ctx, callIssue, callUUID, callUUID)
		},
	},
	"ReturnRunReport": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return c.ReturnRunReport(ctx, callIssue, callUUID, callUUID, "reason")
		},
	},
	"EndTaskCheckoutMismatch": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.EndTaskCheckoutMismatch(ctx, callLaunch, callProof))
		},
		answer: map[string]any{"result": "checkout_mismatch"},
	},
	"DeclareTaskWait": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.DeclareTaskWait(ctx, callIssue, "wait", sampled[report.TaskWaitDeclaration](d, "TaskWaitDeclaration")))
		},
		answer: map[string]any{"task_wait.id": "wait"},
	},
	"EndTaskWait": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.EndTaskWait(ctx, callIssue, "wait", sampled[report.TaskWaitProof](d, "TaskWaitProof")))
		},
		answer: map[string]any{"task_wait.id": "wait"},
	},
	"PutTaskPlan": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.PutTaskPlan(ctx, callIssue, "plan", sampled[dispatch.TaskPlanWrite](d, "PlanRecordInput")))
		},
		answer: map[string]any{"id": "plan"},
	},
	"CheckPreparedPull": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.CheckPreparedPull(ctx, callIssue, sampled[dispatch.PreparedPullCheck](d, "PreparedPullCheckInput")))
		},
	},
	"OutsideTaskGrants": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.OutsideTaskGrants(ctx, callProject))
		},
		answer: map[string]any{"grants.issue": "OTHER-1", "grants.team_issue": callIssue},
	},
	"WorkflowSnapshot": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.WorkflowSnapshot(ctx, callIssue))
		},
		answer: map[string]any{"issue": callIssue},
	},
	"TakeTask": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			take := sampled[dispatch.TaskTake](d, "TaskTake")
			take.TeamRun, take.HeldAttempt = callUUID, ""
			return errorOf(c.TakeTask(ctx, callIssue, "build", take))
		},
		answer: map[string]any{"task": "build", "team_run": callUUID},
	},
	"PutTaskLaunchExecution": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return c.PutTaskLaunchExecution(ctx, callIssue, callUUID, 1, sampled[report.LaunchExecution](d, "LaunchExecution"))
		},
	},
	"ConfirmTaskLaunch": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.ConfirmTaskLaunch(ctx, callIssue, callUUID, 1, sampled[report.Binding](d, "Binding")))
		},
		answer:   map[string]any{"report_write_route": report.DurableWriteRoute},
		refusals: []string{"RUN_REPORT_PULL_IDENTITY_UNAVAILABLE"},
	},
	"TaskLaunchEligible": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.TaskLaunchEligible(ctx, callLaunch, "session", callProof))
		},
	},
	"TaskLaunchText": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, _ *apiDocument) error {
			return errorOf(c.TaskLaunchText(ctx, callLaunch, "session", callProof))
		},
	},
	"CloseTaskRelease": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.CloseTaskRelease(ctx, callIssue, "build", sampled[dispatch.TaskReleaseClose](d, "TaskCloseInput")))
		},
		answer: map[string]any{"task": "build"},
	},
	"OpenTaskRelease": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			return errorOf(c.OpenTaskRelease(ctx, callIssue, "build", sampled[dispatch.TaskReleaseOpen](d, "TaskOpenInput")))
		},
		answer: map[string]any{"task": "build"},
	},
	"ImportTaskWorkflow": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			body, err := json.Marshal(sampled[dispatch.TaskWorkflowImport](d, "TaskWorkflowImport"))
			if err != nil {
				return err
			}
			return errorOf(c.ImportTaskWorkflow(ctx, callIssue, body))
		},
	},
	"ContinueTaskWorkflow": {
		send: func(ctx context.Context, c *dispatch.HTTPClient, d *apiDocument) error {
			body, err := json.Marshal(sampled[dispatch.TaskImportContinuation](d, "TaskImportContinuation"))
			if err != nil {
				return err
			}
			return errorOf(c.ContinueTaskWorkflow(ctx, callIssue, body))
		},
	},
}

var rawValues = map[string]reflect.Type{
	"IssueCloseState.close_request_id": reflect.TypeFor[*string](),
	"IssueReadV2.created_at":           timeType,
	"IssueReadV2.resolved_priority":    reflect.TypeFor[*int](),
	"TaskImportContinuation":           reflect.TypeFor[dispatch.TaskImportContinuation](),
	"TaskWorkflowImport":               reflect.TypeFor[dispatch.TaskWorkflowImport](),
}

type exception string

const (
	undeclared      exception = "a field of a Go type that the document does not have"
	leftOut         exception = "a field that the document does not require"
	nullReadsAsZero exception = "a field that can be null and that Go reads as a zero value"
	neverNil        exception = "a member that Go would send as null and that is never nil"
	notSent         exception = "a member that the document requires and that the daemon leaves out"
)

var fieldExceptions = map[exception]map[string][]string{
	undeclared: {
		"the Go type also reads the answer that has it, and the daemon sends none": {
			"PlanTaskInput dependency_inputs guidance qualified_needs role_prompt text",
			"TaskImportLaunch ended_at report_write_route scope_ended_at",
		},
		"one Go type reads the asks and waits of an issue and those of its people": {
			"WorkflowAskRead wait",
			"WorkflowIssueWaitRead acknowledged ask_id current disposition link resolution task_wait",
		},
	},
	leftOut: {
		"Dispatch leaves out an empty value": {
			"AskAnswerWithTrees id",
			"AttemptLaunch agent_key binding_id placement report_write_route result scope_ended_at session",
			"AttemptPlanTask agent attests block_id child_issue dependency_inputs fixes_defect merges model needs pull_request qualified_needs repository role text type workspace",
			"Confirmation placement preceding_review report_write_route review_base review_comparison task_text",
			"ExternalLink kind",
			"IssueCloseState close_sequence",
			"IssueReadV2 cancelled_close_seq rank_revision",
			"IssueWorkflowSnapshot attempts checks ci_failures defects failure_rounds issue open opening_github_reference plan_task project pull_requests repository revision tasks",
			"LaunchEnd binding_id",
			"LaunchExecutionReceipt scope_end",
			"OpeningGitHubReference kind",
			"Placement pull_id pull_request repository repository_id revision",
			"PlanRecord attempts plan_group production_check_role text_edit_base_version",
			"PlanTask agent attests block_id child_issue dependency_inputs fixes_defect merges model pull_request qualified_needs repository role text type workspace",
			"PreparedPullCheckResult prepared_placement_supported pull",
			"Receipt commit failed_tasks handoff_id handoff_version pull_request rating rating_reason reason return_to verdict",
			"ResultPullRequest merge_commit pull_id repository_id",
			"Retirement receipt result retired",
			"ReviewComparison base merge_base previous previous_is_ancestor previous_receipt repository_id",
			"SavedTaskText bound_at read_at text",
			"TaskAttempt check_serial custody_previous decision fix_check legacy_review_id plan_id plan_version prepared_placement previous_attempt report role_type team_issue team_project team_run",
			"TaskCheck ci_case",
			"TaskDependencyResult attempt evidence repository revision task_key",
			"TaskLaunchEligibility task_text",
			"TaskNeed task_key",
			"TaskPull base_commit github_readiness merge pull_id repository_id",
			"TaskRelease closed_at retired_without_end scope_end_census",
			"TaskScopeEnd generation session",
			"TaskSlot attempt closed_at completed_without_commit delivery_ready dependency_inputs release_id release_required team_run",
			"TaskWait ended_at",
			"WorkflowAskRead waiting_on",
			"WorkflowIssueAskRead waiting_on",
			"WorkflowIssueWaitRead deadline",
			"WorkflowNotice attempt original_session sequence session source_event_id thread_version",
			"WorkflowStatus write_id writer_role",
			"WorkflowWait task_wait",
			"WorkflowWaitRead acknowledged_event_id attempt deadline disposition task_key task_wait",
		},
		"one of the two answers of the route has it": {"ProjectRankOrderAnswer|ProjectRankOrderUnread keys unread"},
	},
	nullReadsAsZero: {
		"no close is refused with an empty code": {"IssueCloseRecord code"},
		"no disposition is empty":                {"IssueCloseState disposition"},
	},
	neverNil: {
		"the daemon makes the list before it fills it":         {"TaskOpenInput ended"},
		"a retained task without inputs is refused beforehand": {"PreparedPullCheckInput inputs"},
	},
	notSent: {
		"Dispatch reads a task of an imported plan without it": {"PlanTask attesters guidance role_prompt"},
	},
}

const (
	holdsActor    = "each answer or body that holds it holds an actor of Dispatch's model"
	untilExported = "Dispatch does not export the type of an answer or body that holds it"
)

var ownStructs = map[string][]string{
	holdsActor: {
		"dispatch.Actor",
		"dispatch.IssueLink",
		"dispatch.PlanTaskArchive",
		"dispatch.PlanTaskCancellation",
		"dispatch.PlanTaskTransfer",
		"dispatch.RoleHolder",
		"dispatch.WorkflowAdmission",
		"dispatch.WorkflowApprovalBasis",
		"dispatch.WorkflowApprovalInput",
		"dispatch.WorkflowAsk",
		"dispatch.WorkflowAskAnswer",
		"dispatch.WorkflowAskResolution",
		"dispatch.WorkflowAttempt",
		"dispatch.WorkflowCIFailure",
		"dispatch.WorkflowCheck",
		"dispatch.WorkflowCheckSet",
		"dispatch.WorkflowChild",
		"dispatch.WorkflowDefect",
		"dispatch.WorkflowFailureRound",
		"dispatch.WorkflowIssueState",
		"dispatch.WorkflowLaunch",
		"dispatch.WorkflowOpeningGitHubReference",
		"dispatch.WorkflowPeople",
		"dispatch.WorkflowPeopleSource",
		"dispatch.WorkflowPull",
		"dispatch.WorkflowSnapshot",
		"dispatch.WorkflowStatus",
		"dispatch.WorkflowTaskReference",
		"dispatch.WorkflowTaskSlot",
		"dispatch.WorkflowWait",
		"dispatch.actor",
		"dispatch.claimResponse",
		"dispatch.issueResponse",
		"dispatch.roleHoldersWrite",
		"unnamed NoticeCommentInput",
		"unnamed PlanRecordInput",
		"unnamed WorkflowWait",
	},
	untilExported: {
		"dispatch.CloseRecord",
		"dispatch.CloseRequest",
		"dispatch.CloseState",
		"dispatch.OutsideTaskGrant",
		"dispatch.PlanAttemptSummary",
		"dispatch.PreparedPull",
		"dispatch.PreparedPullAnswer",
		"dispatch.PreparedPullCheck",
		"dispatch.RankUnread",
		"dispatch.TaskCapability",
		"dispatch.TaskContinuationReceipt",
		"dispatch.TaskGrant",
		"dispatch.TaskImportAttempt",
		"dispatch.TaskImportContinuation",
		"dispatch.TaskImportLaunch",
		"dispatch.TaskImportPersonWait",
		"dispatch.TaskImportPlan",
		"dispatch.TaskImportPlanTask",
		"dispatch.TaskImportWait",
		"dispatch.TaskLaunchEnd",
		"dispatch.TaskRelease",
		"dispatch.TaskReleaseClose",
		"dispatch.TaskReleaseOpen",
		"dispatch.TaskTake",
		"dispatch.TaskWorkflowImport",
		"dispatch.TaskWorkflowImportReceipt",
		"dispatch.WorkflowDependencyInput",
		"dispatch.WorkflowInput",
		"dispatch.WorkflowNotice",
		"dispatch.WorkflowPlan",
		"dispatch.WorkflowQualifiedNeed",
		"dispatch.WorkflowTask",
		"dispatch.WorkflowTaskGuidance",
		"dispatch.outageAnswer",
		"dispatch.outageBody",
		"unnamed IssueCloseState",
		"unnamed OutsideTaskGrants",
		"unnamed ProjectRankOrderAnswer|ProjectRankOrderUnread",
		"unnamed RunReportReturnInput",
		"unnamed WorkflowWaitAcknowledgement",
		"unnamed WorkflowWaitRequest",
	},
}

type namedExceptions struct {
	fields map[exception]map[string]bool
	raw    map[string]bool
	owned  map[string]string
}

func nameExceptions(t *testing.T) *namedExceptions {
	t.Helper()
	named := &namedExceptions{fields: map[exception]map[string]bool{}, raw: map[string]bool{}, owned: map[string]string{}}
	for kind, reasons := range fieldExceptions {
		named.fields[kind] = map[string]bool{}
		for _, line := range slices.Concat(slices.Collect(maps.Values(reasons))...) {
			schema, fields, _ := strings.Cut(line, " ")
			for field := range strings.FieldsSeq(fields) {
				named.fields[kind][schema+"."+field] = false
			}
		}
	}
	return named
}

func (n *namedExceptions) has(kind exception, at string) bool {
	_, ok := n.fields[kind][at]
	if ok {
		n.fields[kind][at] = true
	}
	return ok
}

func (n *namedExceptions) rawValue(at string) (reflect.Type, bool) {
	value, ok := rawValues[at]
	if ok {
		n.raw[at] = true
	}
	return value, ok
}

func (n *namedExceptions) own(t reflect.Type, schema string, actor bool) {
	name := t.String()
	if t.Name() == "" {
		name = "unnamed " + schema
	}
	if !actor {
		n.owned[name] = untilExported
	} else if n.owned[name] == "" {
		n.owned[name] = holdsActor
	}
}

func (n *namedExceptions) check(t *testing.T) {
	t.Helper()
	for kind, fields := range n.fields {
		for _, at := range slices.Sorted(maps.Keys(fields)) {
			if !fields[at] {
				t.Errorf("fieldExceptions names %s as %s, and no call meets it: delete it", at, kind)
			}
		}
	}
	for _, at := range slices.Sorted(maps.Keys(rawValues)) {
		if !n.raw[at] {
			t.Errorf("rawValues names %s, which no call meets: delete it", at)
		}
	}
	for _, name := range slices.Sorted(maps.Keys(n.owned)) {
		if reason := n.owned[name]; !slices.Contains(ownStructs[reason], name) {
			t.Errorf("ownStructs does not list %q under %q", name, reason)
		}
	}
	for reason, names := range ownStructs {
		for _, name := range names {
			if n.owned[name] != reason {
				t.Errorf("ownStructs lists %q under %q, which is not so: delete it there", name, reason)
			}
		}
	}
}

func TestEachCallMatchesDispatchsDocument(t *testing.T) {
	document, named := readAPIDocument(t), nameExceptions(t)
	for _, name := range slices.Sorted(maps.Keys(documentedCalls)) {
		t.Run(name, func(t *testing.T) { checkCall(t, document, named, documentedCalls[name]) })
	}
	named.check(t)
}

type roundTripper func(*http.Request) *http.Response

func (f roundTripper) RoundTrip(r *http.Request) (*http.Response, error) { return f(r), nil }

type documentedServer struct {
	t        *testing.T
	document *apiDocument
	named    *namedExceptions
	call     documentedCall
	faults   map[string]bool
	placed   map[string]bool
	declared map[string]bool
	where    string
	body     reflect.Type
	answered *apiSchema
}

func (s *documentedServer) fault(format string, args ...any) {
	s.faults[s.where+": "+fmt.Sprintf(format, args...)] = true
}

func (s *documentedServer) compareType(verb string, t reflect.Type, schema *apiSchema) {
	name := s.document.resolve(schema, "").name
	if value, ok := rawValues[name]; ok {
		t = value
	}
	s.t.Logf("%s: the daemon %s %s as %s", s.where, verb, name, t)
	types := goTypes{
		document: s.document, named: s.named, write: verb == "sends", actor: s.document.holdsActor(schema, map[string]bool{}),
		fault: s.fault, seen: map[string]bool{},
	}
	types.compare(t, schema, name, true)
}

func (s *documentedServer) takeBody(operation *apiOperation, r *http.Request) {
	var raw []byte
	if r.Body != nil {
		var err error
		if raw, err = io.ReadAll(r.Body); err != nil {
			s.t.Fatal(err)
		}
	}
	switch {
	case operation.RequestBody == nil && len(raw) > 0:
		s.fault("the call sends a body, and the document has none")
	case operation.RequestBody == nil:
	case len(raw) == 0:
		s.fault("the call sends no body, and the document has one")
	default:
		schema := operation.RequestBody.json()
		s.document.checkValue(decodeNumbers(s.t, raw), schema, "the body", s.fault)
		if s.body != nil {
			s.compareType("sends", s.body, schema)
		}
	}
	s.body = nil
}

func (s *documentedServer) serve(path string, operation *apiOperation) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		s.where, s.answered = r.Method+" "+path, nil
		s.document.checkQuery(operation, r.URL.Query(), s.fault)
		for _, parameter := range operation.Parameters {
			if parameter.In == "header" && parameter.Required && r.Header.Get(parameter.Name) == "" {
				s.fault("the request lacks the header %s", parameter.Name)
			}
		}
		for code := range operation.Refusals {
			s.declared[code] = true
		}
		s.takeBody(operation, r)
		status, schema := operation.success()
		w.Header().Set(dispatch.IdempotencyKeyHeader, r.Header.Get(dispatch.IdempotencyKeyHeader))
		w.WriteHeader(status)
		if path == "/api/v2/openapi" {
			_, _ = io.WriteString(w, `{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`)
		}
		if schema == nil {
			return
		}
		value, _ := s.document.sample(schema)
		for at, member := range s.call.answer {
			s.placed[at] = put(value, at, member) || s.placed[at]
		}
		raw, err := json.Marshal(value)
		if err != nil {
			s.t.Fatal(err)
		}
		s.document.checkValue(decodeNumbers(s.t, raw), schema, "the test's own answer", s.fault)
		s.answered = schema
		_, _ = w.Write(raw)
	}
}

func checkCall(t *testing.T, document *apiDocument, named *namedExceptions, call documentedCall) {
	server := &documentedServer{
		t: t, document: document, named: named, call: call,
		faults: map[string]bool{}, placed: map[string]bool{}, declared: map[string]bool{},
	}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		server.where = r.Method + " " + r.URL.Path
		server.fault("the document has no such route")
		http.NotFound(w, r)
	})
	for path, methods := range document.paths {
		for method, operation := range methods {
			mux.HandleFunc(strings.ToUpper(method)+" "+path, server.serve(path, operation))
		}
	}
	client := dispatch.New("http://dispatch", 1, roundTripper(func(r *http.Request) *http.Response {
		w := httptest.NewRecorder()
		mux.ServeHTTP(w, r)
		return w.Result()
	}))
	dispatch.ObserveWire(client, func(sent any) ([]byte, error) {
		server.body = reflect.TypeOf(sent)
		return json.Marshal(sent)
	}, func(raw []byte, into any) error {
		if server.answered != nil {
			server.compareType("decodes", reflect.TypeOf(into).Elem(), server.answered)
		}
		return json.Unmarshal(raw, into)
	})
	if err := call.send(t.Context(), client, document); err != nil {
		t.Errorf("the call failed: %v", err)
	}
	if server.where == "" {
		t.Error("the call sent no request")
	}
	for at := range call.answer {
		if !server.placed[at] {
			t.Errorf("no answer has the member %s to set", at)
		}
	}
	for _, code := range call.refusals {
		if !server.declared[code] {
			t.Errorf("no route of this call refuses with %s", code)
		}
	}
	for _, message := range slices.Sorted(maps.Keys(server.faults)) {
		t.Error(message)
	}
}
