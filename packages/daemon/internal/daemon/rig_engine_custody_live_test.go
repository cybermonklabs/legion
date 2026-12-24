//go:build e2e

package daemon

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/ciphertest"
	"github.com/sjawhar/envoy/engineevent"
)

// custodyRepo is the repository every task of the custody cases checks out, and the project
// default an issue with no repository of its own resolves to.
const custodyRepo = "example/workflow-source"

// workCustodyRig is the engine contract rig of the handover and subset cases: one scratch Dispatch
// with project LEGION, its database for the stored rows no route answers, and the person's, the
// daemon's and the runtime's credentials. Each architect and worker is a session of its own,
// minted by session.
type workCustodyRig struct {
	*engineContractRig
	db                      *pgx.Conn
	person, daemon, runtime func(*http.Request)
}

func startWorkCustody(t *testing.T) *workCustodyRig {
	t.Helper()
	r := startEngineContract(t)
	d := r.startDispatch()
	createScratchDispatchIssue(t, d.base)
	db, err := pgx.Connect(t.Context(), d.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close(context.Background()) })
	return &workCustodyRig{engineContractRig: r, db: db,
		person: r.token("person", "LEGION"), daemon: r.token("daemon", "LEGION"), runtime: r.token("runtime", "LEGION")}
}

// session mints the credential of a new session scoped to project and answers its id.
func (c *workCustodyRig) session(project string) (string, func(*http.Request)) {
	c.t.Helper()
	id := uuid.NewString()
	credentials := rankCredentials{t: c.t}
	_, present := credentials.mint(ciphertest.Introspection{
		Session: id, Person: "smoke@example.test", ProjectScope: "named", Projects: []string{project},
	})
	return id, present
}

// call sends one request and requires HTTP want; it answers the body.
func (c *workCustodyRig) call(method, route string, body any, who func(*http.Request), want int) []byte {
	c.t.Helper()
	status, answer := dispatchAnswerWith(c.t, c.dispatch.base, method, route, body, who)
	if status != want {
		c.t.Fatalf("%s %s: HTTP %d %s; want %d", method, route, status, answer, want)
	}
	return answer
}

func (c *workCustodyRig) decode(wire []byte, into any) {
	c.t.Helper()
	if err := json.Unmarshal(wire, into); err != nil {
		c.t.Fatalf("decode %s: %v", wire, err)
	}
}

// custodyIssue is the part of an issue the custody cases read back.
type custodyIssue struct {
	Key               string   `json:"key"`
	Status            string   `json:"status"`
	Title             string   `json:"title"`
	Priority          *int     `json:"priority"`
	ResolvedPriority  *int     `json:"resolved_priority"`
	Labels            []string `json:"labels"`
	Parent            *string  `json:"parent"`
	ResolvedRepo      *string  `json:"resolved_repo"`
	ClosedAt          *string  `json:"closed_at"`
	PrimaryArtifactID string   `json:"primary_artifact_id"`
}

// custodySameInt reports whether a and b are both nil or hold one value.
func custodySameInt(a, b *int) bool { return a == nil && b == nil || a != nil && b != nil && *a == *b }

// issue files an issue as the person and makes it an A2 issue in progress, as the daemon's
// admission would; the admission itself is outside these cases.
func (c *workCustodyRig) issue(fields map[string]any) custodyIssue {
	c.t.Helper()
	fields["force"] = true
	var created custodyIssue
	c.decode(c.call(http.MethodPost, "/api/v1/issues", fields, signedInAsThePerson, http.StatusCreated), &created)
	if created.Key == "" || created.PrimaryArtifactID == "" {
		c.t.Fatalf("issue %v was created without a key or a spec: %+v", fields["title"], created)
	}
	if _, err := c.db.Exec(c.t.Context(), `update issues set mode='a2', status='in_progress' where key=$1`, created.Key); err != nil {
		c.t.Fatal(err)
	}
	return created
}

func (c *workCustodyRig) read(key string) custodyIssue {
	c.t.Helper()
	var issue custodyIssue
	c.decode(c.call(http.MethodGet, "/api/v1/issues/"+key, nil, signedInAsThePerson, http.StatusOK), &issue)
	return issue
}

// claim takes custody of key for the session id through its own credential.
func (c *workCustodyRig) claim(key, id string, who func(*http.Request)) {
	c.t.Helper()
	c.call(http.MethodPut, "/api/v2/issues/"+key+"/claim", map[string]any{
		"actor": map[string]string{"kind": "session", "id": id, "title": "Architect"},
	}, who, http.StatusOK)
}

func (c *workCustodyRig) approve(artifact string) {
	c.t.Helper()
	c.call(http.MethodPost, "/api/v1/artifacts/"+artifact+"/reviews", map[string]string{"state": "approved"}, signedInAsThePerson, http.StatusCreated)
}

// custodyFence is what a request names to pass the issue's fences: its epochs, its revision and
// its work record's revision, read from the row so a refusal comes from the rule under test.
type custodyFence struct{ run, mode, revision, record int64 }

func (c *workCustodyRig) fence(key string) custodyFence {
	c.t.Helper()
	var f custodyFence
	if err := c.db.QueryRow(c.t.Context(), `select i.run_epoch, i.mode_epoch, i.last_seq,
		coalesce((select record_revision from work_records w where w.issue_key = i.key), 0)
		from issues i where i.key = $1`, key).Scan(&f.run, &f.mode, &f.revision, &f.record); err != nil {
		c.t.Fatal(err)
	}
	return f
}

func (c *workCustodyRig) decision(key string, actions ...any) engineevent.EngineWorkDecisionRequest {
	c.t.Helper()
	f := c.fence(key)
	raw := make([]json.RawMessage, len(actions))
	for i, action := range actions {
		wire, err := json.Marshal(action)
		if err != nil {
			c.t.Fatal(err)
		}
		raw[i] = wire
	}
	return engineevent.EngineWorkDecisionRequest{RequestID: uuid.NewString(), RunEpoch: f.run, ModeEpoch: f.mode,
		ExpectedRevision: f.revision, AuthorityEpoch: new(int64(1)), ExpectedRecordRevision: f.record,
		ObligationIDs: []string{}, Defer: []engineevent.EngineObligationDeferral{}, Actions: raw}
}

// decide posts one decision of actions on key as who and answers Dispatch's status and answer.
func (c *workCustodyRig) decide(key string, who func(*http.Request), actions ...any) (int, engineevent.EngineHTTPAnswer) {
	c.t.Helper()
	status, wire := dispatchAnswerWith(c.t, c.dispatch.base, http.MethodPost, "/api/v2/issues/"+key+"/work-record/decisions",
		c.decision(key, actions...), who)
	var answer engineevent.EngineHTTPAnswer
	c.decode(wire, &answer)
	return status, answer
}

// committed requires the decision to commit and answers its result.
func (c *workCustodyRig) committed(key string, who func(*http.Request), actions ...any) engineevent.EngineRequestWorkDecisionResult {
	c.t.Helper()
	status, answer := c.decide(key, who, actions...)
	if status != http.StatusOK || answer.Answer != "committed" {
		c.t.Fatalf("decision on %s: HTTP %d %+v; want it committed", key, status, answer)
	}
	var result engineevent.EngineRequestWorkDecisionResult
	c.decode(answer.Result, &result)
	return result
}

// start commits one session request and answers its request id and runtime handle.
func (c *workCustodyRig) start(key string, who func(*http.Request), action engineevent.EngineSessionRequestAction) (string, string) {
	c.t.Helper()
	result := c.committed(key, who, action)
	if len(result.Actions) != 1 || result.Actions[0].RequestID == nil || result.Actions[0].RuntimeHandle == nil {
		c.t.Fatalf("session request for %s on %s made no request: %+v", action.TaskID, key, result)
	}
	return *result.Actions[0].RequestID, *result.Actions[0].RuntimeHandle
}

// custodyRefusal answers the refusal reason of an answer Dispatch refused, or "" for any other
// answer.
func custodyRefusal(answer engineevent.EngineHTTPAnswer) string {
	if answer.Answer != "refused" || answer.Reason == nil {
		return ""
	}
	return *answer.Reason
}

// claimRefusal answers the holder and the unmet condition a refused session request names.
func (c *workCustodyRig) claimRefusal(answer engineevent.EngineHTTPAnswer) (string, string) {
	c.t.Helper()
	var detail engineevent.EngineRequestWorkClaimRefusalResult
	if len(answer.Result) != 0 && string(answer.Result) != "null" {
		c.decode(answer.Result, &detail)
	}
	holder, condition := "", ""
	if detail.HolderIssue != nil {
		holder = *detail.HolderIssue
	}
	if detail.Condition != nil {
		condition = *detail.Condition
	}
	return holder, condition
}

func custodyPlan(revision int64, document *engineevent.EnginePlanDocumentRef, tasks ...engineevent.EnginePlanSelectionTask) engineevent.EnginePlanSelectAction {
	return engineevent.EnginePlanSelectAction{ActionID: uuid.NewString(), Kind: "plan_select", PlanRevision: revision, Source: "architect",
		DocumentRef: document, Roles: []engineevent.EnginePlanRole{}, Tasks: tasks, Dispositions: []engineevent.EnginePlanDisposition{}}
}

func custodyTask(id string, needs ...engineevent.EnginePlanNeed) engineevent.EnginePlanSelectionTask {
	return engineevent.EnginePlanSelectionTask{TaskID: id, Text: "The original text of " + id + ".", Needs: append([]engineevent.EnginePlanNeed{}, needs...),
		PullRequests: []engineevent.EngineEventPullRequest{}, Steps: []engineevent.EnginePlanSelectionStep{}}
}

func custodyNeed(issue, task string) engineevent.EnginePlanNeed {
	return engineevent.EnginePlanNeed{IssueKey: &issue, TaskID: task}
}

// custodyStart is a session request for task, of the issue source names when source is not nil.
func custodyStart(task string, source *string, role, ref string, inputs ...string) engineevent.EngineSessionRequestAction {
	return engineevent.EngineSessionRequestAction{ActionID: uuid.NewString(), Kind: "session_request", TaskID: task, TaskIssueKey: source,
		Role: role, WorkLabel: role + " of " + task, AgentKey: new("engine-" + role), Brief: "Run " + task + " as its plan states.",
		Checkout: engineevent.EngineCheckout{Repo: custodyRepo, Ref: ref}, Inputs: append([]string{}, inputs...)}
}

func custodyTerminal(task, outcome string) engineevent.EngineTaskTerminalAction {
	return engineevent.EngineTaskTerminalAction{ActionID: uuid.NewString(), Kind: "task_terminal", TaskID: task, Outcome: outcome,
		Reason: "The architect accepted the task's reported work."}
}

func custodyAcknowledge(parent string) engineevent.EngineHandoverAcknowledgeAction {
	return engineevent.EngineHandoverAcknowledgeAction{ActionID: uuid.NewString(), Kind: "handover_acknowledge", ParentIssue: parent}
}

// custodyCommit is a commit id made of one hex digit.
func custodyCommit(digit byte) string { return strings.Repeat(string(digit), 40) }

// fact records, as the project's daemon, the session fact of attempt of request on key.
func (c *workCustodyRig) fact(key, request, attempt string, session *string, role, state, cause string) {
	c.t.Helper()
	f := c.fence(key)
	var agent *string
	if session != nil {
		agent = new("fresh:" + attempt)
	}
	c.call(http.MethodPost, "/api/v2/issues/"+key+"/session-facts", engineevent.EngineSessionFactRequest{
		RequestID: uuid.NewString(), RunEpoch: f.run, ModeEpoch: f.mode, ExpectedRevision: f.revision,
		SessionAttempt: attempt, RequestIDOfSession: &request, Role: role, State: state, Cause: cause,
		SessionID: session, AgentKey: agent,
	}, c.daemon, http.StatusOK)
}

// running records that session runs a new attempt of request on key and answers the attempt.
func (c *workCustodyRig) running(key, request, session, role string) string {
	c.t.Helper()
	attempt := uuid.NewString()
	c.fact(key, request, attempt, &session, role, "running", "running")
	return attempt
}

// report posts who's passing report of attempt of request on key and answers Dispatch's status
// and answer.
func (c *workCustodyRig) report(key string, who func(*http.Request), request, attempt string, evidence engineevent.EngineReportEvidence, attests ...string) (int, engineevent.EngineHTTPAnswer) {
	c.t.Helper()
	f := c.fence(key)
	if evidence.PullRequests == nil {
		evidence.PullRequests = []engineevent.EnginePullRequestHead{}
	}
	status, wire := dispatchAnswerWith(c.t, c.dispatch.base, http.MethodPost, "/api/v2/issues/"+key+"/work-record/reports",
		engineevent.EngineWorkReportRequest{RequestID: uuid.NewString(), RunEpoch: f.run, ModeEpoch: f.mode, ExpectedRevision: f.revision,
			SessionRequestID: request, SessionAttempt: &attempt, Outcome: "pass", WorkRound: 1, Summary: "The attempt finished its task.",
			Evidence: evidence, Attests: append([]string{}, attests...), FailedTasks: []string{}}, who)
	var answer engineevent.EngineHTTPAnswer
	c.decode(wire, &answer)
	return status, answer
}

// credited requires a report to commit and answers its report id.
func (c *workCustodyRig) credited(status int, answer engineevent.EngineHTTPAnswer) string {
	c.t.Helper()
	var result engineevent.EngineRequestReportResult
	if status == http.StatusOK && answer.Answer == "committed" {
		c.decode(answer.Result, &result)
	}
	if result.ReportID == "" || result.Late || result.ObligationID == nil {
		c.t.Fatalf("report: HTTP %d %+v; want it credited on time with its obligation", status, answer)
	}
	return result.ReportID
}

// recordWire is key's work record as the person reads it, byte for byte.
func (c *workCustodyRig) recordWire(key string) []byte {
	c.t.Helper()
	return c.call(http.MethodGet, "/api/v2/issues/"+key+"/work-record", nil, c.person, http.StatusOK)
}

func (c *workCustodyRig) record(key string) engineevent.EngineWorkRecord {
	c.t.Helper()
	var record engineevent.EngineWorkRecord
	c.decode(c.recordWire(key), &record)
	return record
}

// executions counts the session requests, in any issue, that run task of source in role ("" for
// any role).
func (c *workCustodyRig) executions(source, task, role string) int {
	c.t.Helper()
	var n int
	if err := c.db.QueryRow(c.t.Context(), `select count(*) from work_session_requests
		where owning_issue = $1 and task_id = $2 and ($3 = '' or role = $3)`, source, task, role).Scan(&n); err != nil {
		c.t.Fatal(err)
	}
	return n
}

// prepared is a decision request of actions on key, signed as who, for a send that must not stop
// the test from another goroutine.
func (c *workCustodyRig) prepared(ctx context.Context, key string, who func(*http.Request), actions ...any) *http.Request {
	c.t.Helper()
	wire, err := json.Marshal(c.decision(key, actions...))
	if err != nil {
		c.t.Fatal(err)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, c.dispatch.base+"/api/v2/issues/"+key+"/work-record/decisions", bytes.NewReader(wire))
	if err != nil {
		c.t.Fatal(err)
	}
	request.Header.Set("Content-Type", "application/json")
	who(request)
	return request
}

// custodySent is one prepared request's answer, read on the goroutine that sent it.
type custodySent struct {
	status int
	answer engineevent.EngineHTTPAnswer
	err    error
}

func sendPrepared(request *http.Request) custodySent {
	response, err := scratchDispatchClient.Do(request)
	if err != nil {
		return custodySent{err: err}
	}
	defer response.Body.Close()
	wire, err := io.ReadAll(response.Body)
	if err != nil {
		return custodySent{err: err}
	}
	sent := custodySent{status: response.StatusCode}
	if err := json.Unmarshal(wire, &sent.answer); err != nil {
		sent.err = fmt.Errorf("decode %s: %w", wire, err)
	}
	return sent
}

// custodyPosition is the work a record holds, in a form two records compare by: its plan, each
// task with its steps, each session request with its attempt and session, and each report with
// its author and evidence. Custody, the parent and the issue's revision are not part of it.
func custodyPosition(record engineevent.EngineWorkRecord) string {
	var b strings.Builder
	if record.Plan == nil {
		b.WriteString("no plan\n")
	} else {
		document := "none"
		if record.Plan.DocumentRef != nil {
			document = fmt.Sprintf("%s@%d", record.Plan.DocumentRef.ArtifactID, record.Plan.DocumentRef.Version)
		}
		fmt.Fprintf(&b, "plan %d from %s, document %s\n", record.Plan.PlanRevision, record.Plan.Source, document)
	}
	text := func(value *string) string {
		if value == nil {
			return "-"
		}
		return *value
	}
	for _, task := range record.Tasks {
		fmt.Fprintf(&b, "task %s %s\n", task.TaskID, task.State)
		for _, step := range task.Steps {
			fmt.Fprintf(&b, "  step %s %s attempt %s session state %s\n", step.RequestID, step.RequestState, text(step.CurrentAttempt), text(step.LastSessionState))
		}
	}
	for _, request := range record.SessionRequests {
		fmt.Fprintf(&b, "request %s of %s/%s as %s: %s attempt %s session %s\n", request.RequestID, text(request.TaskIssueKey), request.TaskID,
			request.Role, request.State, text(request.CurrentAttempt), text(request.SessionID))
	}
	if set := record.DeliverySet; set != nil {
		fmt.Fprintf(&b, "delivery set at %d delivers %s: %+v\n", set.RecordRevision, set.Delivers, set.PullRequests)
	}
	for _, report := range record.Reports {
		fmt.Fprintf(&b, "report %s of %s attempt %s %s by %s, commits %s..%s, %d pull requests, attests %v\n", report.ReportID, report.RequestID,
			text(report.SessionAttempt), report.Outcome, report.Author.Session, text(report.Evidence.StartCommit), text(report.Evidence.EndCommit),
			len(report.Evidence.PullRequests), report.Attests)
	}
	return b.String()
}
