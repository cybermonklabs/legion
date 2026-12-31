package daemon

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/sjawhar/envoy/dispatchbody"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/steprecord"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const liveRepo = "acme/widgets"

type liveDispatch struct {
	t                 *testing.T
	project           string
	url               string
	lists             bool
	rootWorkflows     bool
	mu                sync.Mutex
	issues            map[string]liveDispatchIssue
	posted            []liveDispatchWrite
	handoffs          map[string]map[string]any
	reportReceipts    map[string]report.Receipt
	latestReports     map[string]string
	reportKeys        map[string]report.Receipt
	steps             map[string]map[string]any
	stepOrder         []string
	plans             map[string]map[string]any
	logs              map[string][]json.RawMessage
	approvals         shownApprovals
	unreadChecks      map[string]bool
	events            map[string]map[int64]json.RawMessage
	idReads           []liveDispatchIDRead
	numbered          int64
	filled            map[string]map[int64]liveFilledEvent
	unlogged          map[string]map[int64]string
	logHorizon        *int64
	logReads          []liveDispatchLogRead
	rankInputs        dispatch.RankReadSet
	rankRequests      int
	heldRank          chan struct{}
	held              map[string]chan struct{}
	heldWrites        chan struct{}
	heldArrivals      map[string]chan struct{}
	readPaths         map[string]int
	heldListing       chan struct{}
	listingArrived    chan struct{}
	parkedListing     bool
	fed               map[string]int64
	keptLogs          map[string]bool
	numberedHistory   bool
	reviewLists       map[string]string
	blocks            []dispatch.DocumentBlock
	documentBlocks    map[string][]dispatch.DocumentBlock
	documents         string
	closeWaits        map[string][]string
	verifications     map[string]liveVerification
	refusing, refused map[string]bool
	retained          map[string][]liveDispatchEvent
	retainedWrites    map[string]bool
	results           map[string]dispatch.IssueResults
	replyHolds        map[string]*liveStatusReplyHold
	closeAsks         map[string][]dispatch.CloseRequest
	closeRecords      map[string]dispatch.CloseRecord
	closeRefusals     map[string][]liveCloseRefusal
	runReports        map[string]report.Receipt
	workflows         map[string]dispatch.WorkflowSnapshot
	taskPlans         map[string][]dispatch.TaskPlanWrite
	runLaunches       map[string]map[string][]liveRunLaunch
	refusesWorkflow   map[string]bool
	refusesListings   bool
	historyAfterRead  map[string]int64
	storedPlansOnly   bool
	selectedPlans     map[string]dispatch.WorkflowPlan
}

func (b *liveDispatch) refuseNextStatusWrite(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.refusing == nil {
		b.refusing, b.refused = map[string]bool{}, map[string]bool{}
	}
	b.refusing[key] = true
}

func (b *liveDispatch) statusWriteRefused(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refused[key]
}

func (b *liveDispatch) showWorkflow(key string, snapshot dispatch.WorkflowSnapshot) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.workflows == nil {
		b.workflows = map[string]dispatch.WorkflowSnapshot{}
	}
	b.workflows[key] = snapshot
}

func (b *liveDispatch) showsWorkflow(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, shown := b.workflows[key]
	issue, held := b.issues[key]
	return shown || b.rootWorkflows && held && issue.parent == ""
}

func (b *liveDispatch) serveWorkflow(key string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	if b.refusesWorkflow[key] {
		b.mu.Unlock()
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	snapshot, shown := b.workflows[key]
	if !shown {
		snapshot = b.rootWorkflow(key)
	}
	b.mu.Unlock()
	if err := json.NewEncoder(w).Encode(snapshot); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch workflow of %s: %v", key, err)
	}
}

func (b *liveDispatch) rootWorkflow(key string) dispatch.WorkflowSnapshot {
	issue := b.issues[key]
	open := issue.status != record.DoneStatus
	admits := slices.Contains([]string{"todo", "in_progress", "testing", "needs_review", "retro"}, issue.status)
	return dispatch.WorkflowSnapshot{Issue: key, Project: b.project, Revision: b.lastSeq(key), Open: open, Status: issue.status,
		Labeled: issue.handed, Admission: dispatch.WorkflowAdmission{Eligible: open && issue.handed && admits && len(issue.blockedBy) == 0,
			BlockedBy: slices.Clone(issue.blockedBy)}}
}

func (b *liveDispatch) takeTaskPlan(key, id string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	_, held := b.issues[key]
	_, shown := b.workflows[key]
	b.mu.Unlock()
	if !held && !shown {
		answerRefusal(w, http.StatusNotFound, dispatch.IssueNotFound, "issue not found")
		return
	}
	var write dispatch.TaskPlanWrite
	if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
		b.t.Errorf("decode the task plan write %s of %s: %v", id, key, err)
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	if b.taskPlans == nil {
		b.taskPlans = map[string][]dispatch.TaskPlanWrite{}
	}
	b.taskPlans[key] = append(b.taskPlans[key], write)
	selected := dispatch.WorkflowPlan{ID: id, Generation: int64(write.Generation), Source: write.Source, Group: write.Group, Tasks: write.Tasks}
	if held, kept := b.selectedPlans[key]; !kept || held.Generation <= selected.Generation {
		if b.selectedPlans == nil {
			b.selectedPlans = map[string]dispatch.WorkflowPlan{}
		}
		b.selectedPlans[key] = selected
	}
	b.mu.Unlock()
	if err := json.NewEncoder(w).Encode(selected); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the task plan %s of %s: %v", id, key, err)
	}
}

func (b *liveDispatch) taskPlansOf(key string) []dispatch.TaskPlanWrite {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.taskPlans[key])
}

func (b *liveDispatch) selectedPlanOf(key string) (dispatch.WorkflowPlan, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	plan, kept := b.selectedPlans[key]
	return plan, kept
}

type liveVerification struct {
	document string
	checks   []dispatch.CheckBlock
}

type liveDispatchEvent struct {
	seq int64
	raw json.RawMessage
}

func (b *liveDispatch) approve(artifact string, approved, latest int) {
	b.approvals.approve(artifact, approved, latest)
}

type shownApprovals struct {
	mu     sync.Mutex
	bodies map[string]string
}

func (s *shownApprovals) approve(artifact string, approved, latest int) {
	s.showBody(artifact, fmt.Sprintf(`{"approval":{"state":"approved","version":%d,"latest_version":%d,"by":{"kind":"user","id":%q}}}`,
		approved, latest, liveApprover))
}

const liveApprover = "a-person"

func (s *shownApprovals) body(artifact string) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bodies[artifact]
}

func (s *shownApprovals) showBody(artifact, body string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.bodies == nil {
		s.bodies = map[string]string{}
	}
	s.bodies[artifact] = body
}

func (s *shownApprovals) serve(w http.ResponseWriter, req *http.Request) bool {
	shown := s.body(strings.TrimPrefix(req.URL.Path, "/api/v1/artifacts/"))
	if req.Method != http.MethodGet || !strings.HasPrefix(req.URL.Path, "/api/v1/artifacts/") || shown == "" {
		return false
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = io.WriteString(w, shown)
	return true
}

type liveDispatchIssue struct {
	status, parent string
	handed         bool
	priority       *liveDispatchPriority
	listedSeq      int64
	rank           string
	seq            int64
	blockedBy      []string
	primary        string
}

type liveDispatchPriority struct {
	own, resolved *int
	from          string
	ownOnly       bool
}

func (p liveDispatchPriority) fields() map[string]any {
	if p.ownOnly {
		return map[string]any{"priority": p.own}
	}
	var from any
	if p.from != "" {
		from = p.from
	}
	return map[string]any{"priority": p.own, "resolved_priority": p.resolved, "priority_from": from}
}

type liveDispatchWrite struct {
	Issue  string
	Status string
	Body   string
	// CheckAdmission marks a status write that asked Dispatch to check the issue's admission (check_admission).
	CheckAdmission bool
}

func newLiveDispatch(t *testing.T, project string) *liveDispatch {
	t.Helper()
	b := &liveDispatch{t: t, project: project, issues: map[string]liveDispatchIssue{}, handoffs: map[string]map[string]any{},
		steps: map[string]map[string]any{}, plans: map[string]map[string]any{}, logs: map[string][]json.RawMessage{},
		reportReceipts: map[string]report.Receipt{}, latestReports: map[string]string{}, reportKeys: map[string]report.Receipt{},
		retained: map[string][]liveDispatchEvent{}, retainedWrites: map[string]bool{}, keptLogs: map[string]bool{},
		results: map[string]dispatch.IssueResults{}, replyHolds: map[string]*liveStatusReplyHold{},
		closeAsks: map[string][]dispatch.CloseRequest{}, closeRecords: map[string]dispatch.CloseRecord{},
		closeRefusals: map[string][]liveCloseRefusal{}}
	server := httptest.NewServer(sharedScratchBroker().answersWhoami(b))
	t.Cleanup(server.Close)
	b.url = server.URL
	return b
}

func (b *liveDispatch) show(key, status string) {
	b.place(key, status, "", true)
}

func (b *liveDispatch) place(key, status, parent string, handed bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	held := b.issues[key]
	held.status, held.parent, held.handed = status, parent, handed
	b.issues[key] = held
}

func (b *liveDispatch) sequence(key, rank string, seq int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, held := b.issues[key]
	if !held {
		b.t.Fatalf("sequence %s, an issue the Dispatch stand-in does not hold", key)
	}
	issue.rank, issue.seq = rank, seq
	b.issues[key] = issue
}

func (b *liveDispatch) block(key string, blockedBy []string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, held := b.issues[key]
	if !held {
		b.t.Fatalf("block %s, an issue the Dispatch stand-in does not hold", key)
	}
	issue.blockedBy = slices.Clone(blockedBy)
	b.issues[key] = issue
}

func (b *liveDispatch) prioritize(key string, priority liveDispatchPriority) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, held := b.issues[key]
	if !held {
		b.t.Fatalf("prioritize %s, an issue the Dispatch stand-in does not hold", key)
	}
	issue.priority = &priority
	b.issues[key] = issue
}

func (b *liveDispatch) listing() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.lists = true
}

func (b *liveDispatch) retainStatusChange(key string, seq int64, status, parent string, daemon bool) {
	b.retainIssueUpdate(key, seq, status, parent, daemon, "status")
}

func (b *liveDispatch) retainIssueUpdate(key string, seq int64, status, parent string, daemon bool, changed ...string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, held := b.issues[key]
	if !held {
		b.t.Fatalf("retain an event of %s, an issue the Dispatch stand-in does not hold", key)
	}
	issue.status, issue.parent, issue.listedSeq = status, parent, seq
	b.issues[key] = issue
	actor := map[string]string{"kind": "user", "id": "operator"}
	if daemon {
		actor = map[string]string{"kind": "session", "id": dispatch.DaemonSession(key)}
	}
	payload := map[string]any{
		"key": key, "status": status, "title": key, "parent": parent, "rank": "U", "labels": liveDispatchLabels(issue.handed),
		"last_seq": seq, "project": b.project, "resolved_repo": liveRepo, "external_links": []any{},
	}
	if len(changed) > 0 {
		payload["changed"] = changed
	}
	b.keepEvent(key, seq, "issue.updated", actor, payload)
}

func (b *liveDispatch) writeHandoff(key, word string, req *http.Request, w http.ResponseWriter) {
	var write struct {
		StepSession string `json:"step_session"`
		Body        string `json:"body"`
	}
	if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
		b.t.Errorf("decode the handoff write of %s %s: %v", key, word, err)
		http.Error(w, "bad body", http.StatusBadRequest)
		return
	}
	idempotencyKey := req.Header.Get(dispatch.IdempotencyKeyHeader)
	w.Header().Set(dispatch.IdempotencyKeyHeader, idempotencyKey)
	b.mu.Lock()
	defer b.mu.Unlock()
	if kept, ok := b.handoffs[idempotencyKey]; ok {
		if kept["body"] != write.Body {
			answerRefusal(w, http.StatusUnprocessableEntity, dispatch.IdempotencyKeyReused, "the key "+idempotencyKey+" was used with another body")
			return
		}
		w.Header().Set(dispatch.IdempotencyReplayedHeader, "?1")
		w.WriteHeader(http.StatusCreated)
		if err := json.NewEncoder(w).Encode(kept); err != nil && !clientGone(req, err) {
			b.t.Errorf("replay the handoff of %s %s: %v", key, word, err)
		}
		return
	}
	author := map[string]any{"kind": "session", "id": dispatch.DaemonSession(key)}
	record := b.keepHandoff(key, word, idempotencyKey, write.StepSession, write.Body, author)
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(record); err != nil && !clientGone(req, err) {
		b.t.Errorf("answer the handoff of %s %s: %v", key, word, err)
	}
}

func (b *liveDispatch) keepHandoff(key, word, idempotencyKey, session, body string, author map[string]any) map[string]any {
	version := 1
	for _, held := range b.handoffs {
		if held["issue_key"] == key && held["phase"] == word {
			version++
		}
	}
	record := map[string]any{
		"id": fmt.Sprintf("00000000-0000-4000-8000-%012d", len(b.handoffs)+1), "issue_key": key, "phase": word, "version": version,
		"created_at": "2026-10-27T00:00:00Z", "author": author, "step_session": session, "body": body,
	}
	b.handoffs[idempotencyKey] = record
	return record
}

func (b *liveDispatch) logEvents(key string, events ...json.RawMessage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logs[key] = append(b.logs[key], events...)
}

func (b *liveDispatch) serveLog(key string, req *http.Request, w http.ResponseWriter) {
	query := req.URL.Query()
	after, err := strconv.ParseInt(query.Get("after"), 10, 64)
	if err != nil {
		b.t.Errorf("Dispatch request = %s %s with after %q, not a sequence", req.Method, req.URL, query.Get("after"))
		http.Error(w, "after is no sequence", http.StatusBadRequest)
		return
	}
	limit, err := strconv.Atoi(query.Get("limit"))
	if err != nil || limit <= 0 {
		limit = math.MaxInt
	}
	b.mu.Lock()
	page := []json.RawMessage{}
	for _, raw := range b.logs[key] {
		var event struct {
			Seq int64 `json:"seq"`
		}
		if err := json.Unmarshal(raw, &event); err != nil {
			b.mu.Unlock()
			b.t.Errorf("the event log of %s holds an event that names no seq: %v", key, err)
			http.Error(w, "unreadable event", http.StatusInternalServerError)
			return
		}
		if event.Seq > after && len(page) < limit {
			page = append(page, raw)
		}
	}
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(page); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch event log of %s: %v", key, err)
	}
}

func (b *liveDispatch) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if !b.waitHeld(w, req) {
		return
	}
	if key := issueOfDispatchPath(req.URL.Path); req.Method == http.MethodGet && key != "" && req.URL.Path == "/api/v1/issues/"+key+"/events" &&
		req.URL.Query().Has("after") && !req.URL.Query().Has("ids") {
		b.mu.Lock()
		refused := b.historyRefusedLocked(key)
		b.mu.Unlock()
		if refused {
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		if b.servesNumberedIssueHistory(key) {
			w.Header().Set("Content-Type", "application/json")
			b.logAfter(key, req, w)
			return
		}
		b.mu.Lock()
		retained := len(b.retained[key]) > 0
		b.mu.Unlock()
		if retained {
			w.Header().Set("Content-Type", "application/json")
			b.serveEvents(key, req, w)
			return
		}
		b.serveLog(key, req, w)
		return
	}
	if key := issueOfDispatchPath(req.URL.Path); req.Method == http.MethodGet && key != "" && req.URL.Path == "/api/v1/issues/"+key+"/events" &&
		req.URL.Query().Has("ids") {
		b.readEvent(key, req, w)
		return
	}
	if b.approvals.serve(w, req) {
		return
	}
	if b.serveVerification(w, req) {
		return
	}
	if b.serveRank(w, req) {
		return
	}
	if servedBootCall(b.t, w, req, b.project) {
		return
	}
	w.Header().Set("Content-Type", "application/json")
	path := req.URL.Path
	key := issueOfDispatchPath(path)
	if key != "" && b.serveRunReport(key, w, req) {
		return
	}
	switch {
	case outsideTaskRosterRequest(req, b.project):
		_, _ = io.WriteString(w, `{"grants":[]}`)
	case req.Method == http.MethodGet && path == "/api/v1/issues":
		b.listIssues(req, w)
	case req.Method == http.MethodGet && path == "/api/v2/openapi":
		_, _ = io.WriteString(w, `{"paths":{"/api/v2/issues/{key}/runs/{run}/reports":{"put":{}}}}`)
	case req.Method == http.MethodGet && path == "/healthz":
		_, _ = io.WriteString(w, `{"status":"ok","commit":null}`)
	case req.Method == http.MethodGet && path == "/api/v1/events/log":
		b.readLog(req, w)
	case req.Method == http.MethodGet && strings.HasSuffix(path, "/events") && req.URL.Query().Has("ids"):
		b.readEvent(key, req, w)
	case req.Method == http.MethodGet && strings.HasSuffix(path, "/events") && b.servesNumberedIssueHistory(key):
		b.logAfter(key, req, w)
	case req.Method == http.MethodGet && strings.HasSuffix(path, "/events"):
		b.serveEvents(key, req, w)
	case req.Method == http.MethodGet && key != "" && path == "/api/v1/issues/"+key:
		b.showIssue(key, "NOT_FOUND", req, w)
	case req.Method == http.MethodGet && key != "" && path == "/api/v2/issues/"+key && req.URL.RawQuery == "exclude=artifacts":
		b.showIssue(key, dispatch.IssueNotFound, req, w)
	case req.Method == http.MethodGet && key != "" && path == "/api/v2/issues/"+key && req.URL.RawQuery == "exclude=artifacts&include=children":
		b.showIssue(key, dispatch.IssueNotFound, req, w)
	case req.Method == http.MethodGet && key != "" && path == "/api/v1/issues/"+key+"/artifacts/"+record.CloseWaitDocumentSlug+"/text":
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"`+dispatch.ArtifactNotFound+`","error":"document \"`+record.CloseWaitDocumentSlug+`\" not found by slug"}`)
	case req.Method == http.MethodGet && key != "" && path == "/api/v1/issues/"+key+"/results":
		b.serveResults(key, req, w)
	case req.Method == http.MethodPost && key != "" && path == "/api/v1/issues/"+key+"/artifacts":
		b.takeCloseWait(key, req, w)
	case req.Method == http.MethodPost && key != "" && path == "/api/v1/issues/"+key+"/comments":
		if idempotencyKey := req.Header.Get(dispatch.IdempotencyKeyHeader); idempotencyKey != "" {
			w.Header().Set(dispatch.IdempotencyKeyHeader, idempotencyKey)
		}
		b.record(liveDispatchWrite{Issue: key, Body: b.decode(req, w)}, w)
	case req.Method == http.MethodPost && key != "" && path == "/api/v2/issues/"+key+"/notice-comments":
		var input struct {
			Body    string                        `json:"body"`
			Refusal *dispatchbody.ArtifactRefusal `json:"artifact_refusal"`
		}
		if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
			b.t.Errorf("decode the notice to %s: %v", req.URL.Path, err)
			http.Error(w, "bad request", http.StatusBadRequest)
			return
		}
		if input.Refusal != nil {
			var err error
			input.Body, err = dispatchbody.AppendNoticeRefusal(input.Body, *input.Refusal)
			if err != nil {
				answerRefusal(w, http.StatusBadRequest, "NOTICE_ARTIFACT_REFUSAL_INVALID", err.Error())
				return
			}
		}
		if idempotencyKey := req.Header.Get(dispatch.IdempotencyKeyHeader); idempotencyKey != "" {
			w.Header().Set(dispatch.IdempotencyKeyHeader, idempotencyKey)
		}
		b.record(liveDispatchWrite{Issue: key, Body: dispatchbody.EscapeNoticeParties(input.Body)}, w)
	case req.Method == http.MethodPatch && key != "" && path == "/api/v1/issues/"+key:
		b.mu.Lock()
		refusing := b.refusing[key]
		if refusing {
			delete(b.refusing, key)
			b.refused[key] = true
		}
		b.mu.Unlock()
		if refusing {
			answerRefusal(w, http.StatusConflict, "ISSUE_CHANGED", "issue "+key+" changed since the sequence the write names")
			return
		}
		b.takeStatusWrite(key, req, w)
	case req.Method == http.MethodPost && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/handoffs/"):
		b.writeHandoff(key, strings.TrimPrefix(path, "/api/v1/issues/"+key+"/handoffs/"), req, w)
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/artifacts/") && strings.Contains(path, "/versions/") &&
		b.verifies(documentOfArtifactPath(path)):
		number, _ := strconv.Atoi(path[strings.LastIndex(path, "/")+1:])
		b.showVerificationVersion(documentOfArtifactPath(path), number, req, w)
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/artifacts/") && strings.Contains(path, "/versions/") && b.blocks != nil:
		number, _ := strconv.Atoi(path[strings.LastIndex(path, "/")+1:])
		document := documentOfArtifactPath(path)
		blocks, named := b.documentBlocks[document]
		if !named {
			blocks = b.blocks
		}
		b.showBlocks(document, number, blocks, req, w)
	case req.Method == http.MethodGet && key != "" && path == "/api/v1/issues/"+key+"/artifacts" && b.documents != "":
		_, _ = io.WriteString(w, b.documents)
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/artifacts/") && strings.HasSuffix(path, "/reviews") &&
		b.reviewsOf(strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/artifacts/"), "/reviews")) != "":
		_, _ = io.WriteString(w, b.reviewsOf(strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/artifacts/"), "/reviews")))
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/api/v1/artifacts/") &&
		(strings.HasSuffix(path, "/changes") || strings.HasSuffix(path, "/reviews")):
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"`+dispatch.ArtifactNotFound+`","error":"artifact not found"}`)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/steps/") && strings.HasSuffix(path, "/rating"):
		b.putRating(key, strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/issues/"+key+"/steps/"), "/rating"), req, w)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/steps/") && strings.HasSuffix(path, "/experiment"):
		b.putExperiment(key, strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/issues/"+key+"/steps/"), "/experiment"), req, w)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/steps/") && strings.HasSuffix(path, "/commit-set"):
		b.putCommits(key, strings.TrimSuffix(strings.TrimPrefix(path, "/api/v1/issues/"+key+"/steps/"), "/commit-set"), req, w)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/steps/"):
		b.putStep(key, strings.TrimPrefix(path, "/api/v1/issues/"+key+"/steps/"), req, w)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/plans/"):
		b.putPlan(key, strings.TrimPrefix(path, "/api/v1/issues/"+key+"/plans/"), req, w)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v1/issues/"+key+"/attestations/"):
		b.putAttestation(key, req, w)
	case req.Method == http.MethodGet && key != "" && path == "/api/v2/issues/"+key+"/workflow" && b.showsWorkflow(key):
		b.serveWorkflow(key, req, w)
	case req.Method == http.MethodGet && key != "" && path == "/api/v2/issues/"+key+"/workflow":
		b.answerWorkflow(key, req, w)
	case req.Method == http.MethodPut && key != "" && isRunLaunchPath(path, key):
		b.bindRunLaunch(key, path, req, w)
	case req.Method == http.MethodDelete && key != "" && isRunLaunchPath(path, key):
		b.retireRunLaunch(key, path, req, w)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v2/issues/"+key+"/plans/") && (b.showsWorkflow(key) || b.storedPlansOnly):
		b.takeTaskPlan(key, strings.TrimPrefix(path, "/api/v2/issues/"+key+"/plans/"), req, w)
	case req.Method == http.MethodGet && key != "" && strings.HasPrefix(path, "/api/v2/issues/"+key+"/runs/") && strings.HasSuffix(path, "/report"):
		b.showRunReport(key, strings.TrimSuffix(strings.TrimPrefix(path, "/api/v2/issues/"+key+"/runs/"), "/report"), req, w)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v2/issues/"+key+"/runs/") && strings.HasSuffix(path, "/report"):
		b.takeRunReport(key, strings.TrimSuffix(strings.TrimPrefix(path, "/api/v2/issues/"+key+"/runs/"), "/report"), req, w)
	case req.Method == http.MethodPut && key != "" && strings.HasPrefix(path, "/api/v2/issues/"+key+"/runs/") &&
		strings.Contains(path, "/report-applications/"):
		_, _ = io.WriteString(w, `{}`)
	case req.Method == http.MethodPost && key != "" && path == "/api/v2/issues/"+key+"/close":
		b.takeCloseRequest(key, req, w)
	case req.Method == http.MethodGet && key != "" && path == "/api/v2/issues/"+key+"/close":
		b.showCloseState(key, req, w)
	default:
		b.t.Errorf("Dispatch request = %s %s", req.Method, path)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
	}
}

func (b *liveDispatch) serveRunReport(issue string, w http.ResponseWriter, req *http.Request) bool {
	prefix := "/api/v2/issues/" + issue + "/runs/"
	tail, ok := strings.CutPrefix(req.URL.Path, prefix)
	run, route, split := strings.Cut(tail, "/")
	if !ok || !split || run == "" {
		return false
	}
	runPath := prefix + run
	b.mu.Lock()
	defer b.mu.Unlock()
	answer := json.NewEncoder(w)
	missing := func() { answerRefusal(w, http.StatusNotFound, "RUN_REPORT_NOT_FOUND", "no matching report or launch") }
	switch {
	case req.Method == http.MethodPut && route == "reports":
		b.submitRunReport(issue, run, runPath, w, req)
	case req.Method == http.MethodGet && (route == "report" || strings.HasPrefix(route, "reports/")):
		id := b.latestReports[runPath]
		if route != "report" {
			id = strings.TrimPrefix(route, "reports/")
		}
		receipt := b.reportReceipts[id]
		if receipt.ID == "" || receipt.Issue != issue || receipt.Run != run {
			missing()
			return true
		}
		_ = answer.Encode(receipt)
	case req.Method == http.MethodPut && (strings.HasPrefix(route, "report-applications/") || strings.HasPrefix(route, "report-returns/")):
		action, id, _ := strings.Cut(route, "/")
		receipt := b.reportReceipts[id]
		if receipt.ID == "" || receipt.Issue != issue || receipt.Run != run {
			missing()
			return true
		}
		if action == "report-applications" {
			receipt.Status = report.Applied
		} else {
			var returned struct {
				Reason string `json:"reason"`
			}
			if err := json.NewDecoder(req.Body).Decode(&returned); err != nil || returned.Reason == "" {
				answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "a report return requires a reason")
				return true
			}
			receipt.Status, receipt.Reason = report.Returned, returned.Reason
		}
		b.reportReceipts[id] = receipt
		_ = answer.Encode(struct{}{})
	default:
		return false
	}
	return true
}

func (b *liveDispatch) submitRunReport(issue, run, runPath string, w http.ResponseWriter, req *http.Request) {
	var input report.Submission
	if err := json.NewDecoder(req.Body).Decode(&input); err != nil {
		b.t.Errorf("decode the report of %s: %v", run, err)
		answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "invalid report")
		return
	}
	key := req.Header.Get(dispatch.IdempotencyKeyHeader)
	if key == "" {
		b.t.Errorf("report of %s has no idempotency key", run)
		answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "a report requires an idempotency key")
		return
	}
	w.Header().Set(dispatch.IdempotencyKeyHeader, key)
	if accepted, found := b.reportKeys[key]; found {
		if !accepted.ForLaunch(issue, run, input.Launch, input.Session) || !accepted.Facts.SameAs(input.Facts) {
			answerRefusal(w, http.StatusUnprocessableEntity, dispatch.IdempotencyKeyReused, "the report key was used with another submission")
			return
		}
		w.Header().Set(dispatch.IdempotencyReplayedHeader, "?1")
		_ = json.NewEncoder(w).Encode(accepted)
		return
	}
	bound := slices.ContainsFunc(b.runLaunches[issue][run], func(launch liveRunLaunch) bool {
		return !launch.retired && launch.number == input.Launch && launch.bindingID == input.BindingID && launch.session == input.Session
	})
	if !bound {
		answerRefusal(w, http.StatusConflict, "RUN_REPORT_CONFLICT", "the report does not match the durable binding")
		return
	}
	ordinal := len(b.reportReceipts) + 1
	receipt := report.Receipt{ID: fmt.Sprintf("00000000-0000-4000-8001-%012d", ordinal), Issue: issue, Run: run,
		Launch: input.Launch, Session: input.Session, Status: report.Accepted, Facts: input.Facts}
	role, _ := b.steps[run]["role"].(string)
	if word := report.HandoffPhase(role); input.Body != "" && word != "" {
		author := map[string]any{"kind": "session", "id": input.Session,
			"act": map[string]any{"session": dispatch.DaemonSession(issue), "session_proven": true}}
		handoff := b.keepHandoff(issue, word, key, input.Session, input.Body, author)
		receipt.HandoffID, _ = handoff["id"].(string)
		receipt.HandoffVersion, _ = handoff["version"].(int)
	}
	b.reportReceipts[receipt.ID] = receipt
	b.latestReports[runPath] = receipt.ID
	b.reportKeys[key] = receipt
	_ = json.NewEncoder(w).Encode(receipt)
}
func (b *liveDispatch) listIssues(req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.refusesListings && req.URL.Query().Has("project") {
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	listed := make([]map[string]any, 0, len(b.issues))
	statuses := req.URL.Query()["status"]
	for key, issue := range b.issues {
		switch {
		case b.parkedListing && len(statuses) > 0:
			if issue.handed && issue.parent == "" && slices.Contains(statuses, issue.status) {
				listed = append(listed, b.issueBody(key))
			}
		case b.lists:
			listed = append(listed, b.issueBody(key))
		}
	}
	if err := json.NewEncoder(w).Encode(listed); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch issue list: %v", err)
	}
}

const liveEventPage = 200

func (b *liveDispatch) serveEvents(key string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	log := slices.Clone(b.retained[key])
	b.mu.Unlock()
	page := []json.RawMessage{}
	if len(log) > 0 {
		query := req.URL.Query()
		if query.Has("ids") || query.Has("exclude_types") {
			b.t.Errorf("Dispatch request = %s %s, a read of a retained event log this board does not model", req.Method, req.URL)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
		position := func(field string) (int64, bool) {
			raw := query.Get(field)
			if strings.TrimSpace(raw) == "" {
				return 0, field != "before" || !query.Has(field)
			}
			value, err := strconv.ParseInt(raw, 10, 64)
			return value, err == nil && value >= 0
		}
		after, afterRead := position("after")
		before, beforeRead := position("before")
		limit, limitRead := liveEventPage, true
		if raw := query.Get("limit"); strings.TrimSpace(raw) != "" {
			parsed, err := strconv.Atoi(raw)
			limit, limitRead = parsed, err == nil && parsed >= 1 && parsed <= liveEventPage
		}
		order := strings.TrimSpace(query.Get("order"))
		descending := order == "desc" || query.Has("before")
		switch {
		case !afterRead || !beforeRead || !limitRead || order != "" && order != "asc" && order != "desc":
			answerRefusal(w, http.StatusBadRequest, "INVALID_QUERY", "after and before must be integers from 0, limit from 1 to 200, and order asc or desc")
			return
		case query.Has("after") && descending:
			answerRefusal(w, http.StatusBadRequest, "INVALID_QUERY", "after cannot be combined with before or order=desc")
			return
		}
		if descending {
			slices.Reverse(log)
		}
		for _, event := range log {
			if len(page) == limit {
				break
			}
			if descending && query.Has("before") && event.seq >= before || !descending && event.seq <= after {
				continue
			}
			page = append(page, event.raw)
		}
	}
	if err := json.NewEncoder(w).Encode(page); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch event log of %s: %v", key, err)
	}
}

func (b *liveDispatch) showIssue(key, notFound string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, ok := b.issues[key]; !ok {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"code":"`+notFound+`","error":"no such issue"}`)
		return
	}
	body := b.issueBody(key)
	body["children"] = []any{}
	if err := json.NewEncoder(w).Encode(body); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch issue %s: %v", key, err)
	}
}

func (b *liveDispatch) takeCloseWait(key string, req *http.Request, w http.ResponseWriter) {
	var upload struct {
		Name    string `json:"name"`
		Content string `json:"content"`
	}
	if err := json.NewDecoder(req.Body).Decode(&upload); err != nil || upload.Name != record.CloseWaitDocumentName {
		b.t.Errorf("Dispatch upload of %s = %q (%v), want %s", key, upload.Name, err, record.CloseWaitDocumentName)
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	b.mu.Lock()
	if b.closeWaits == nil {
		b.closeWaits = map[string][]string{}
	}
	b.closeWaits[key] = append(b.closeWaits[key], upload.Content)
	version := len(b.closeWaits[key])
	b.mu.Unlock()
	w.WriteHeader(http.StatusCreated)
	if err := json.NewEncoder(w).Encode(map[string]any{
		"artifact": map[string]any{"slug": record.CloseWaitDocumentSlug, "name": record.CloseWaitDocumentName, "kind": "doc", "issue_key": key},
		"version":  map[string]any{"number": version},
	}); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch upload of %s: %v", key, err)
	}
}

func (b *liveDispatch) closeWaitsOf(key string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.closeWaits[key])
}

func (b *liveDispatch) verify(key, document string, checks ...dispatch.CheckBlock) {
	b.showReviews(document, "[]")
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.verifications == nil {
		b.verifications = map[string]liveVerification{}
	}
	b.verifications[key] = liveVerification{document: document, checks: append([]dispatch.CheckBlock{}, checks...)}
}

func (b *liveDispatch) serveResults(key string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	unread := b.unreadChecks[key]
	answer, shown := b.results[key]
	if verification, verified := b.verifications[key]; verified {
		answer = dispatch.IssueResults{Issue: key, VerificationArtifactID: verification.document, Checks: verification.checks}
	} else if !shown {
		answer = dispatch.IssueResults{Issue: key, Checks: []dispatch.CheckBlock{}}
	}
	b.mu.Unlock()
	if unread {
		http.Error(w, "the Verification read is unavailable", http.StatusServiceUnavailable)
		return
	}
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch results of %s: %v", key, err)
	}
}

func (b *liveDispatch) verifies(document string) bool {
	_, verified := b.checksOf(document)
	return verified
}

func (b *liveDispatch) checksOf(document string) ([]dispatch.CheckBlock, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, verification := range b.verifications {
		if verification.document == document {
			return verification.checks, true
		}
	}
	return nil, false
}

func documentOfArtifactPath(path string) string {
	document, _, _ := strings.Cut(strings.TrimPrefix(path, "/api/v1/artifacts/"), "/")
	return document
}

func (b *liveDispatch) showVerificationVersion(document string, number int, req *http.Request, w http.ResponseWriter) {
	var markdown strings.Builder
	blocks := []map[string]any{}
	checks, _ := b.checksOf(document)
	for _, check := range checks {
		from := markdown.Len()
		fmt.Fprintf(&markdown, "```check id=%s when=%s\n%s holds.\n```", check.BlockID, check.When, check.BlockID)
		blocks = append(blocks, map[string]any{"id": check.BlockID, "type": "check", "from": from, "to": markdown.Len(),
			"attributes": []map[string]string{{"name": "when", "value": check.When}}})
		markdown.WriteString("\n\n")
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"markdown": markdown.String(), "number": number, "blocks": blocks}); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the version %d of %s: %v", number, document, err)
	}
}

func (b *liveDispatch) showBlocks(document string, number int, blocks []dispatch.DocumentBlock, req *http.Request, w http.ResponseWriter) {
	var markdown strings.Builder
	answered := []map[string]any{}
	for _, block := range blocks {
		from := markdown.Len()
		attributes := []map[string]string{}
		fmt.Fprintf(&markdown, ":::%s{#%s", block.Type, block.ID)
		for _, name := range slices.Sorted(maps.Keys(block.Attributes)) {
			fmt.Fprintf(&markdown, " %s=%q", name, block.Attributes[name])
			attributes = append(attributes, map[string]string{"name": name, "value": block.Attributes[name]})
		}
		fmt.Fprintf(&markdown, "}\n%s\n:::", block.Text)
		answered = append(answered, map[string]any{"id": block.ID, "type": block.Type, "from": from, "to": markdown.Len(), "attributes": attributes})
		markdown.WriteString("\n\n")
	}
	if err := json.NewEncoder(w).Encode(map[string]any{"markdown": markdown.String(), "number": number, "blocks": answered}); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the version %d of %s: %v", number, document, err)
	}
}

func (b *liveDispatch) issueBody(key string) map[string]any {
	issue := b.issues[key]
	var parent any
	if issue.parent != "" {
		parent = issue.parent
	}
	rank, _ := issue.boardRank()
	body := map[string]any{
		"key": key, "project": b.project, "title": key, "status": issue.status, "parent": parent, "rank": rank,
		"labels": liveDispatchLabels(issue.handed), "last_seq": b.lastSeq(key), "resolved_repo": liveRepo,
	}
	if b.retainedWrites[key] {
		body["external_links"] = []any{}
	}
	if issue.priority != nil {
		maps.Copy(body, issue.priority.fields())
	}
	if issue.blockedBy != nil {
		body["blocked_by"] = slices.Clone(issue.blockedBy)
	}
	if issue.primary != "" {
		body["primary_artifact_id"] = issue.primary
	}
	return body
}

func (b *liveDispatch) lastSeq(key string) int64 {
	issue := b.issues[key]
	_, seq := issue.boardRank()
	seq = max(seq, issue.listedSeq)
	if fed, ok := b.fed[key]; ok {
		seq = max(seq, fed)
	}
	return seq
}

func (b *liveDispatch) storeIssueUpdateNext(key string, atLeast int64, priority *liveDispatchPriority, build func(seq int64, body map[string]any) map[string]any) (int64, json.RawMessage, string) {
	b.t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, held := b.issues[key]
	if !held {
		b.t.Fatalf("store the next event of %s, an issue the Dispatch stand-in does not hold", key)
	}
	seq := max(atLeast, b.lastSeq(key)+1)
	issue.rank, issue.seq, issue.priority = "U", seq, priority
	b.issues[key] = issue
	numbered := maps.Clone(build(seq, b.issueBody(key)))
	id := b.nextEventIDLocked()
	numbered["id"] = id
	stored, err := json.Marshal(numbered)
	if err != nil {
		b.t.Fatalf("encode the Dispatch event of %s: %v", key, err)
	}
	b.putEvent(key, id, stored)
	return seq, stored, fmt.Sprintf("dispatch-%d", id)
}

func (b *liveDispatch) appendEvent(key, kind string, actor any, payload func() map[string]any) liveDispatchEvent {
	issue := b.issues[key]
	issue.listedSeq = b.lastSeq(key) + 1
	b.issues[key] = issue
	retained := len(b.retained[key]) > 0 || b.retainedWrites[key]
	_, fed := b.fed[key]
	stored := fed || b.keptLogs[key]
	if !stored {
		b.unloggedLocked(key, issue.listedSeq, "the board's "+kind+" write")
	}
	if !retained && !stored {
		return liveDispatchEvent{}
	}
	body := payload()
	var kept liveDispatchEvent
	if retained {
		kept = b.keepEvent(key, issue.listedSeq, kind, actor, body)
	}
	if stored {
		id := b.nextEventIDLocked()
		raw, err := json.Marshal(map[string]any{
			"id": id, "issue_key": key, "project": b.project, "seq": issue.listedSeq, "type": kind,
			"actor": actor, "notify": true, "created_at": time.Now().UTC().Format(time.RFC3339Nano), "payload": body,
		})
		if err != nil {
			b.t.Fatalf("encode the Dispatch event of %s at %d: %v", key, issue.listedSeq, err)
		}
		b.putEvent(key, id, raw)
	}
	return kept
}

func (b *liveDispatch) unloggedLocked(key string, seq int64, write string) {
	if b.unlogged == nil {
		b.unlogged = map[string]map[int64]string{}
	}
	if b.unlogged[key] == nil {
		b.unlogged[key] = map[int64]string{}
	}
	b.unlogged[key][seq] = write
}

func (b *liveDispatch) storeAtNext(key string, build func(seq int64) (int64, json.RawMessage)) int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, fed := b.fed[key]; !fed {
		b.t.Fatalf("store the next event of %s, whose log the board does not feed", key)
	}
	seq := b.lastSeq(key) + 1
	id, raw := build(seq)
	b.putEvent(key, id, raw)
	b.fed[key] = seq
	return seq
}

func (i liveDispatchIssue) boardRank() (string, int64) {
	if i.seq == 0 {
		return "U", 1
	}
	return i.rank, i.seq
}

func (b *liveDispatch) putStep(key, id string, req *http.Request, w http.ResponseWriter) {
	write, ok := b.daemonWrite(key, "a step record", req, w)
	if !ok {
		return
	}
	b.writeStep(key, id, write, false, req, w)
}

func (b *liveDispatch) putRating(key, id string, req *http.Request, w http.ResponseWriter) {
	write, ok := b.daemonWrite(key, "a step record", req, w)
	if !ok {
		return
	}
	b.writeStep(key, id, write, true, req, w)
}

func (b *liveDispatch) putExperiment(key, id string, req *http.Request, w http.ResponseWriter) {
	write, ok := b.daemonWrite(key, "a step record", req, w)
	if !ok {
		return
	}
	b.writeStep(key, id, write, false, req, w)
}

func (b *liveDispatch) putCommits(key, id string, req *http.Request, w http.ResponseWriter) {
	write, ok := b.daemonWrite(key, "a step record", req, w)
	if !ok {
		return
	}
	b.writeStep(key, id, write, false, req, w)
}

func (b *liveDispatch) daemonWrite(key, what string, req *http.Request, w http.ResponseWriter) (map[string]any, bool) {
	var write map[string]any
	if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
		b.t.Errorf("decode the write to %s: %v", req.URL.Path, err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return nil, false
	}
	project, _, _ := strings.Cut(key, "-")
	actor, _ := write["actor"].(map[string]any)
	if actor["kind"] != "session" || actor["id"] != dispatch.DaemonSession(key) {
		answerRefusal(w, http.StatusForbidden, steprecord.CodeWriter, fmt.Sprintf("only the session legion-daemon:%s writes %s of %s", project, what, key))
		return nil, false
	}
	delete(write, "actor")
	return write, true
}

func answerRefusal(w http.ResponseWriter, status int, code, message string) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]string{"code": code, "error": message})
}

func clientGone(req *http.Request, err error) bool {
	return req.Context().Err() != nil || errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}

func (b *liveDispatch) writeStep(key, id string, write map[string]any, rates bool, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	defer b.mu.Unlock()
	stored, refused := nodeOf(b.steps, "step", steprecord.CodeOtherIssue, key, id, w)
	if refused {
		return
	}
	if rates {
		kind := write["kind"]
		if stored["kind"] != nil {
			kind = stored["kind"]
		}
		if kind != "retro" {
			answerRefusal(w, http.StatusBadRequest, steprecord.CodeInput, fmt.Sprintf("a rating belongs to a retro's record; this record is of kind %v", kind))
			return
		}
	}
	if stored == nil {
		b.stepOrder = append(b.stepOrder, id)
	}
	stored = setOnce(b.steps, key, id, write)
	answer := map[string]any{}
	for field, value := range stored {
		answer[field] = value
	}
	attempt := 0
	for _, other := range b.stepOrder {
		record := b.steps[other]
		if record["task"] == stored["task"] && record["kind"] == stored["kind"] && record["step"] == stored["step"] {
			attempt++
		}
		if other == id {
			break
		}
	}
	answer["attempt"] = attempt
	if err := json.NewEncoder(w).Encode(answer); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the step record %s: %v", id, err)
	}
}

func nodeOf(nodes map[string]map[string]any, what, code, key, id string, w http.ResponseWriter) (stored map[string]any, refused bool) {
	stored = nodes[id]
	if stored != nil && stored["issue"] != key {
		answerRefusal(w, http.StatusConflict, code, fmt.Sprintf("%s %s is part of %v, and this write names %s", what, id, stored["issue"], key))
		return nil, true
	}
	return stored, false
}

func setOnce(nodes map[string]map[string]any, key, id string, write map[string]any) map[string]any {
	stored := nodes[id]
	if stored == nil {
		stored = map[string]any{"id": id, "issue": key}
		nodes[id] = stored
	}
	for field, value := range write {
		if _, written := stored[field]; !written {
			stored[field] = value
		}
	}
	return stored
}

func (b *liveDispatch) putPlan(key, id string, req *http.Request, w http.ResponseWriter) {
	write, ok := b.daemonWrite(key, "a plan", req, w)
	if !ok {
		return
	}
	tasks, _ := write["tasks"].([]any)
	if len(tasks) == 0 {
		answerRefusal(w, http.StatusBadRequest, steprecord.CodePlanInput, "a plan has at least one task")
		return
	}
	for _, task := range tasks {
		named, _ := task.(map[string]any)
		if steps, _ := named["steps"].([]any); len(steps) == 0 {
			answerRefusal(w, http.StatusBadRequest, steprecord.CodePlanInput, "a task has at least one step")
			return
		}
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, refused := nodeOf(b.plans, "plan", steprecord.CodePlanOtherIssue, key, id, w); refused {
		return
	}
	stored := setOnce(b.plans, key, id, write)
	if err := json.NewEncoder(w).Encode(stored); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the plan %s: %v", id, err)
	}
}

func (b *liveDispatch) putAttestation(key string, req *http.Request, w http.ResponseWriter) {
	write, ok := b.daemonWrite(key, "an attestation record", req, w)
	if !ok {
		return
	}
	write["issue"] = key
	if err := json.NewEncoder(w).Encode(write); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the attestation %s: %v", req.URL.Path, err)
	}
}

func (b *liveDispatch) decode(req *http.Request, w http.ResponseWriter) string {
	var write struct {
		Body string `json:"body"`
	}
	if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
		b.t.Errorf("decode the Dispatch write to %s: %v", req.URL.Path, err)
		http.Error(w, "bad request", http.StatusBadRequest)
		return ""
	}
	return write.Body
}

func (b *liveDispatch) record(write liveDispatchWrite, w http.ResponseWriter) {
	b.mu.Lock()
	b.posted = append(b.posted, write)
	if _, held := b.issues[write.Issue]; held {
		id := fmt.Sprintf("comment-%s-%d", write.Issue, len(b.posted))
		b.appendEvent(write.Issue, "comment.created", map[string]string{"kind": "session", "id": dispatch.DaemonSession(write.Issue)},
			func() map[string]any { return map[string]any{"id": id, "issue_key": write.Issue, "body": write.Body} })
	}
	b.mu.Unlock()
	_, _ = io.WriteString(w, `{}`)
}

func (b *liveDispatch) writes() []liveDispatchWrite {
	b.mu.Lock()
	defer b.mu.Unlock()
	return append([]liveDispatchWrite(nil), b.posted...)
}

func (b *liveDispatch) wrote(issue, status string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	for _, write := range b.posted {
		if write.Issue == issue && write.Status == status {
			return true
		}
	}
	return false
}

func (b *liveDispatch) statusWritesOf(key string) []string {
	b.mu.Lock()
	defer b.mu.Unlock()
	var written []string
	for _, write := range b.posted {
		if write.Issue == key && write.Status != "" {
			written = append(written, write.Status)
		}
	}
	return written
}

func (b *liveDispatch) statusOf(key string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.issues[key].status
}

func (b *liveDispatch) issueFacts(key string) (liveDispatchIssue, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, held := b.issues[key]
	issue.blockedBy = slices.Clone(issue.blockedBy)
	return issue, held
}

func issueOfDispatchPath(path string) string {
	rest, ok := strings.CutPrefix(path, "/api/v1/issues/")
	if !ok {
		rest = strings.TrimPrefix(path, "/api/v2/issues/")
	}
	key, _, _ := strings.Cut(rest, "/")
	return key
}

func (b *liveDispatch) placeParked(key, status, primary string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	held := b.issues[key]
	held.status, held.parent, held.handed, held.primary = status, "", true, primary
	b.issues[key] = held
}

type liveDispatchIDRead struct {
	Issue string
	ID    int64
}

func (b *liveDispatch) storeEvent(key string, id int64, event json.RawMessage) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.putEvent(key, id, event)
}

func (b *liveDispatch) putEvent(key string, id int64, event json.RawMessage) {
	if b.events == nil {
		b.events = map[string]map[int64]json.RawMessage{}
	}
	if b.events[key] == nil {
		b.events[key] = map[int64]json.RawMessage{}
	}
	if b.numberedIssueHistoryLocked(key) {
		seq := liveEventSeq(b.t, key, event)
		for held, stored := range b.events[key] {
			if held != id && liveEventSeq(b.t, key, stored) == seq {
				b.t.Errorf("the numbered log of %s would hold events %d and %d at sequence %d: Dispatch numbers each event of an issue once", key, held, id, seq)
			}
		}
	}
	if filled := b.filled[key]; len(filled) != 0 {
		seq := liveEventSeq(b.t, key, event)
		if kept, ok := filled[seq]; ok {
			b.t.Errorf("the board would store event %d of %s at sequence %d, where the idle rig's fake already gave the filled event %d: Dispatch numbers each event of an issue once", id, key, seq, kept.id)
		}
	}
	if b.filledIDLocked(id) {
		b.t.Errorf("the board would give event %d of %s the id of a filled event: Dispatch numbers each event once", id, key)
	}
	b.events[key][id] = event
}

func liveEventSeq(t testing.TB, key string, event json.RawMessage) int64 {
	var header struct {
		Seq int64 `json:"seq"`
	}
	if err := json.Unmarshal(event, &header); err != nil {
		t.Errorf("decode a stored event of %s: %v", key, err)
	}
	return header.Seq
}

const liveEventIDs = 1_000_001

func (b *liveDispatch) storeNext(event map[string]any) (stored json.RawMessage, eventID string) {
	b.t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	stored, id := b.storeNextLocked(event)
	return stored, fmt.Sprintf("dispatch-%d", id)
}

func (b *liveDispatch) storeNextLocked(event map[string]any) (json.RawMessage, int64) {
	b.t.Helper()
	key, _ := event["issue_key"].(string)
	if project, _ := event["project"].(string); key == "" && project == "" {
		b.t.Fatalf("store a Dispatch event that names neither an issue nor a project: %v", event)
	}
	id := b.nextEventIDLocked()
	numbered := maps.Clone(event)
	numbered["id"] = id
	stored, err := json.Marshal(numbered)
	if err != nil {
		b.t.Fatalf("encode the Dispatch event of %s: %v", key, err)
	}
	b.putEvent(key, id, stored)
	return stored, id
}

func (b *liveDispatch) standingReport(issue, run string) (report.Receipt, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	receipt := b.reportReceipts[b.latestReports["/api/v2/issues/"+issue+"/runs/"+run]]
	return receipt, receipt.ID != "" && (receipt.Status == report.Accepted || receipt.Status == report.Applied)
}

func (b *liveDispatch) storeNextOf(key string, build func(seq int64) map[string]any) (seq int64, stored json.RawMessage, eventID string) {
	b.t.Helper()
	b.mu.Lock()
	defer b.mu.Unlock()
	issue := b.issues[key]
	issue.listedSeq = b.lastSeq(key) + 1
	b.issues[key] = issue
	id := b.nextEventIDLocked()
	numbered := maps.Clone(build(issue.listedSeq))
	numbered["id"] = id
	stored, err := json.Marshal(numbered)
	if err != nil {
		b.t.Fatalf("encode the Dispatch event of %s at %d: %v", key, issue.listedSeq, err)
	}
	b.putEvent(key, id, stored)
	return issue.listedSeq, stored, fmt.Sprintf("dispatch-%d", id)
}

func (b *liveDispatch) skipEventID() int64 {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.nextEventIDLocked()
}

func (b *liveDispatch) nextEventIDLocked() int64 {
	b.numbered = max(b.numbered+1, liveEventIDs)
	for b.holdsEventID(b.numbered) {
		b.numbered++
	}
	return b.numbered
}

type liveDispatchLogRead struct {
	After, Through int64
	Limit          int
	IDs            []int64
}

func (b *liveDispatch) setLogHorizon(id int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.logHorizon = &id
}

func (b *liveDispatch) readLog(req *http.Request, w http.ResponseWriter) {
	after, err := strconv.ParseInt(cmp.Or(req.URL.Query().Get("after"), "0"), 10, 64)
	limit, limitErr := strconv.Atoi(cmp.Or(req.URL.Query().Get("limit"), "1000"))
	if err != nil || after < 0 || limitErr != nil || limit < 1 || limit > 1000 {
		http.Error(w, "invalid event-log page", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	through := int64(0)
	all := map[int64]json.RawMessage{}
	for _, events := range b.events {
		for id, event := range events {
			through = max(through, id)
			all[id] = event
		}
	}
	if b.logHorizon != nil {
		through = *b.logHorizon
	}
	ids := slices.Sorted(maps.Keys(all))
	page := make([]json.RawMessage, 0)
	read := liveDispatchLogRead{After: after, Through: through, Limit: limit}
	for _, id := range ids {
		if id > after && id <= through {
			page = append(page, all[id])
			read.IDs = append(read.IDs, id)
			if len(page) == limit {
				break
			}
		}
	}
	b.logReads = append(b.logReads, read)
	b.mu.Unlock()
	if err := json.NewEncoder(w).Encode(page); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the global event log: %v", err)
	}
}

func (b *liveDispatch) logReadsAfter(after int64) []liveDispatchLogRead {
	b.mu.Lock()
	defer b.mu.Unlock()
	var reads []liveDispatchLogRead
	for _, read := range b.logReads {
		if read.After == after {
			reads = append(reads, read)
		}
	}
	return reads
}

func (b *liveDispatch) serveRank(w http.ResponseWriter, req *http.Request) bool {
	if req.Method != http.MethodPost || req.URL.Path != b.deliveryRankPath() {
		return false
	}
	var ask struct{ Returned, Starting, Holding, Waiting []string }
	if err := json.NewDecoder(req.Body).Decode(&ask); err != nil {
		b.t.Errorf("read the rank request: %v", err)
		w.WriteHeader(http.StatusBadRequest)
		return true
	}
	decision := fixtureRank(b.project, ask.Returned, ask.Starting, ask.Holding, ask.Waiting, b.rankIssue)
	b.mu.Lock()
	for key, seq := range b.rankInputs.Issues {
		decision.ReadSet.Issues[key] = seq
	}
	for project, seq := range b.rankInputs.Projects {
		decision.ReadSet.Projects[project] = seq
	}
	b.rankRequests++
	b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if err := json.NewEncoder(w).Encode(decision); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the rank decision: %v", err)
	}
	return true
}

func (b *liveDispatch) rankReadCount() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.rankRequests
}

func (b *liveDispatch) deliveryRankPath() string {
	return "/api/v1/projects/" + b.project + "/delivery-rank"
}

func (b *liveDispatch) holdsEventID(id int64) bool {
	for _, events := range b.events {
		if _, held := events[id]; held {
			return true
		}
	}
	return b.filledIDLocked(id)
}

type liveFilledEvent struct {
	id  int64
	raw json.RawMessage
}

func (b *liveDispatch) fillLocked(key string, seq int64, build func(id int64) (json.RawMessage, error)) (json.RawMessage, error) {
	if kept, ok := b.filled[key][seq]; ok {
		return kept.raw, nil
	}
	if write, took := b.unlogged[key][seq]; took {
		b.t.Errorf("the idle rig's fake would fill sequence %d of %s, which %s took without logging an event there: Dispatch answers that write's event at its sequence", seq, key, write)
	}
	id := b.nextEventIDLocked()
	raw, err := build(id)
	if err != nil {
		return nil, err
	}
	if b.filled == nil {
		b.filled = map[string]map[int64]liveFilledEvent{}
	}
	if b.filled[key] == nil {
		b.filled[key] = map[int64]liveFilledEvent{}
	}
	b.filled[key][seq] = liveFilledEvent{id: id, raw: raw}
	return raw, nil
}

func (b *liveDispatch) filledEventLocked(key string, id int64) (json.RawMessage, bool) {
	for _, kept := range b.filled[key] {
		if kept.id == id {
			return kept.raw, true
		}
	}
	return nil, false
}

func (b *liveDispatch) filledIDLocked(id int64) bool {
	for key := range b.filled {
		if _, ok := b.filledEventLocked(key, id); ok {
			return true
		}
	}
	return false
}

func (b *liveDispatch) readEvent(key string, req *http.Request, w http.ResponseWriter) {
	id, err := strconv.ParseInt(req.URL.Query().Get("ids"), 10, 64)
	if err != nil || len(req.URL.Query()["ids"]) != 1 {
		b.t.Errorf("Dispatch request = %s %s: the daemon reads one event by its id", req.Method, req.URL.String())
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	b.idReads = append(b.idReads, liveDispatchIDRead{Issue: key, ID: id})
	stored, ok := b.events[key][id]
	if !ok {
		stored, ok = b.filledEventLocked(key, id)
	}
	b.mu.Unlock()
	if !ok {
		_, _ = io.WriteString(w, `[]`)
		return
	}
	_, _ = io.WriteString(w, "["+string(stored)+"]")
}

func (b *liveDispatch) idReadsOf(id int64) []liveDispatchIDRead {
	b.mu.Lock()
	defer b.mu.Unlock()
	var reads []liveDispatchIDRead
	for _, read := range b.idReads {
		if read.ID == id {
			reads = append(reads, read)
		}
	}
	return reads
}

func (b *liveDispatch) feed(key string, lastSeq int64) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.fed == nil {
		b.fed = map[string]int64{}
	}
	b.fed[key] = lastSeq
}

func (b *liveDispatch) showReviews(artifact, body string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.reviewLists == nil {
		b.reviewLists = map[string]string{}
	}
	b.reviewLists[artifact] = body
}

func (b *liveDispatch) reviewsOf(artifact string) string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.reviewLists[artifact]
}

func (b *liveDispatch) feeds(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	_, fed := b.fed[key]
	return fed
}

func (b *liveDispatch) keepLogOf(key string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.keptLogs[key] = true
}

func (b *liveDispatch) servesNumberedIssueHistory(key string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.numberedIssueHistoryLocked(key)
}

func (b *liveDispatch) numberedIssueHistoryLocked(key string) bool {
	_, fed := b.fed[key]
	return key != "" && (fed || b.numberedHistory)
}

func (b *liveDispatch) logAfter(key string, req *http.Request, w http.ResponseWriter) {
	after, err := strconv.ParseInt(cmp.Or(req.URL.Query().Get("after"), "0"), 10, 64)
	if err != nil {
		b.t.Errorf("Dispatch request = %s %s: an after that is no sequence", req.Method, req.URL.String())
		http.Error(w, "bad request", http.StatusBadRequest)
		return
	}
	b.mu.Lock()
	type sequenced struct {
		seq   int64
		event json.RawMessage
	}
	var log []sequenced
	for _, event := range b.events[key] {
		if seq := liveEventSeq(b.t, key, event); seq > after {
			log = append(log, sequenced{seq, event})
		}
	}
	b.mu.Unlock()
	slices.SortFunc(log, func(a, b sequenced) int { return cmp.Compare(a.seq, b.seq) })
	events := make([]json.RawMessage, len(log))
	for i, entry := range log {
		events[i] = entry.event
	}
	if err := json.NewEncoder(w).Encode(events); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the event log of %s: %v", key, err)
	}
}

func (b *liveDispatch) holdDocument(artifact string) (release func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.held == nil {
		b.held = map[string]chan struct{}{}
		b.heldArrivals = map[string]chan struct{}{}
	}
	hold := make(chan struct{})
	b.held[artifact] = hold
	b.heldArrivals[artifact] = make(chan struct{})
	var once sync.Once
	release = func() {
		once.Do(func() {
			b.mu.Lock()
			delete(b.held, artifact)
			b.mu.Unlock()
			close(hold)
		})
	}
	b.t.Cleanup(release)
	return release
}

func (b *liveDispatch) documentHeld(artifact string) <-chan struct{} {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.heldArrivals[artifact]
}

func (b *liveDispatch) pathReads(path string) int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.readPaths[path]
}

func (b *liveDispatch) startCountingReads() {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.readPaths = map[string]int{}
}

func (b *liveDispatch) stopCountingReads() map[string]int {
	b.mu.Lock()
	defer b.mu.Unlock()
	reads := b.readPaths
	b.readPaths = nil
	return reads
}

func (b *liveDispatch) holdWrites() (release func()) {
	return b.holdSlot(&b.heldWrites)
}

func (b *liveDispatch) holdRankReads() (release func()) {
	return b.holdSlot(&b.heldRank)
}

func (b *liveDispatch) holdListing() (arrived <-chan struct{}, release func()) {
	b.mu.Lock()
	b.listingArrived = make(chan struct{})
	arrived = b.listingArrived
	b.mu.Unlock()
	return arrived, b.holdSlot(&b.heldListing)
}

func (b *liveDispatch) holdSlot(slot *chan struct{}) (release func()) {
	b.mu.Lock()
	defer b.mu.Unlock()
	hold := make(chan struct{})
	*slot = hold
	var once sync.Once
	release = func() {
		once.Do(func() {
			b.mu.Lock()
			*slot = nil
			b.mu.Unlock()
			close(hold)
		})
	}
	b.t.Cleanup(release)
	return release
}

func (b *liveDispatch) waitHeld(w http.ResponseWriter, req *http.Request) bool {
	var hold chan struct{}
	b.mu.Lock()
	if req.Method == http.MethodGet && b.readPaths != nil {
		b.readPaths[req.URL.Path]++
	}
	if document, ok := strings.CutPrefix(req.URL.Path, "/api/v1/artifacts/"); ok && req.Method == http.MethodGet && !strings.Contains(document, "/") {
		hold = b.held[document]
		if arrived := b.heldArrivals[document]; hold != nil && arrived != nil {
			select {
			case <-arrived:
			default:
				close(arrived)
			}
		}
	}
	if issue, ok := strings.CutPrefix(req.URL.Path, "/api/v1/issues/"); ok && req.Method == http.MethodPatch && !strings.Contains(issue, "/") {
		hold = b.heldWrites
	}
	if req.Method == http.MethodPost && req.URL.Path == b.deliveryRankPath() {
		hold = b.heldRank
	}
	if req.Method == http.MethodGet && req.URL.Path == "/api/v1/issues" && req.URL.Query().Get("project") != "" && b.heldListing != nil {
		hold = b.heldListing
		select {
		case <-b.listingArrived:
		default:
			close(b.listingArrived)
		}
	}
	b.mu.Unlock()
	if hold == nil {
		return true
	}
	select {
	case <-hold:
		return true
	case <-req.Context().Done():
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return false
	}
}

// refuseWorkflowReads makes the board answer each GET /api/v2/issues/{key}/workflow of key with 503, as a Dispatch
// that cannot read the workflow does, until it is called again with refuse false.
func (b *liveDispatch) refuseWorkflowReads(key string, refuse bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.refusesWorkflow == nil {
		b.refusesWorkflow = map[string]bool{}
	}
	b.refusesWorkflow[key] = refuse
}

func (b *liveDispatch) refuseProjectListings(refuse bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.refusesListings = refuse
}

func (b *liveDispatch) refuseHistoryUntilReadLocked(key string, id int64) {
	if b.historyAfterRead == nil {
		b.historyAfterRead = map[string]int64{}
	}
	b.historyAfterRead[key] = id
}

func (b *liveDispatch) historyRefusedLocked(key string) bool {
	id, gated := b.historyAfterRead[key]
	return gated && !slices.Contains(b.idReads, liveDispatchIDRead{Issue: key, ID: id})
}

// liveRunLaunch is one launch the board binds to a run, as Dispatch's PUT
// /api/v2/issues/{key}/runs/{run}/launches/{number} binds it (envoy api/workflow_reports.go, bindReportLaunch); a
// DELETE of the same path retires it.
type liveRunLaunch struct {
	number    uint64
	session   string
	start     int64
	bindingID string
	retired   bool
}

// liveWorkflowPlanning is envoy workflowstore.PlanningTaskKey, the key of the planning slot each workflow answers.
const liveWorkflowPlanning = "@plan"

// liveInFlight is envoy model.IssueStatusesInFlight, the statuses work runs in.
var liveInFlight = []string{"in_progress", "testing", "needs_review", "retro"}

// runLaunchOf names the run and the launch number of the path /api/v2/issues/{key}/runs/{run}/launches/{number}.
// A longer path, such as a launch's execution, is not a launch.
func runLaunchOf(path, key string) (run, number string, ok bool) {
	rest, found := strings.CutPrefix(path, "/api/v2/issues/"+key+"/runs/")
	parts := strings.Split(rest, "/")
	if !found || len(parts) != 3 || parts[0] == "" || parts[1] != "launches" || parts[2] == "" {
		return "", "", false
	}
	return parts[0], parts[2], true
}

func isRunLaunchPath(path, key string) bool {
	_, _, ok := runLaunchOf(path, key)
	return ok
}

func liveUUID(value string) bool {
	if len(value) != 36 {
		return false
	}
	for i, r := range value {
		switch {
		case i == 8 || i == 13 || i == 18 || i == 23:
			if r != '-' {
				return false
			}
		case !strings.ContainsRune("0123456789abcdefABCDEF", r):
			return false
		}
	}
	return true
}

// bindRunLaunch answers the daemon's binding of a launch of a step run as Dispatch does: 200 and an empty
// report.Confirmation (workflow_reports.go:190), the same answer to the same binding again, 409 RUN_REPORT_CONFLICT
// to another binding of a number already bound, 409 ISSUE_CLOSED for a closed issue, and 400 RUN_REPORT_INPUT for
// a binding Dispatch refuses (bindReportLaunch: a binding_id that is no UUID, no session, a start below 1). The
// board holds no task attempt, so a task launch (team_run) answers 404 RUN_REPORT_NOT_FOUND, as Dispatch does for
// a run with no attempt. The board binds a launch of any run: the daemon writes the step record before it binds.
func (b *liveDispatch) bindRunLaunch(key, path string, req *http.Request, w http.ResponseWriter) {
	run, number, _ := runLaunchOf(path, key)
	if req.URL.Query().Get("report_write_route") != report.DurableWriteRoute {
		answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "a durable binding requires report_write_route=reports")
		return
	}
	var write struct {
		Session   string `json:"session"`
		Start     int64  `json:"start"`
		BindingID string `json:"binding_id"`
		TeamRun   string `json:"team_run"`
	}
	if err := json.NewDecoder(req.Body).Decode(&write); err != nil {
		answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "the launch binding is no JSON object: "+err.Error())
		return
	}
	n, err := strconv.ParseUint(number, 10, 64)
	switch {
	case err != nil || n == 0:
		answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "the launch number must be a positive integer")
		return
	case !liveUUID(write.BindingID):
		answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "binding_id must be a UUID")
		return
	case write.TeamRun != "":
		answerRefusal(w, http.StatusNotFound, "RUN_REPORT_NOT_FOUND", "this issue and run hold no matching launch or report receipt")
		return
	case write.Start < 1 || write.Session == "":
		answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "a launch requires a session ID and a positive start ordinal")
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	issue, held := b.issues[key]
	switch {
	case !held:
		answerRefusal(w, http.StatusNotFound, dispatch.IssueNotFound, "issue not found")
		return
	case issue.status == record.DoneStatus:
		answerRefusal(w, http.StatusConflict, "ISSUE_CLOSED", "issue "+key+" is closed")
		return
	}
	if b.runLaunches == nil {
		b.runLaunches = map[string]map[string][]liveRunLaunch{}
	}
	if b.runLaunches[key] == nil {
		b.runLaunches[key] = map[string][]liveRunLaunch{}
	}
	bound := b.runLaunches[key][run]
	for _, held := range bound {
		if held.number != n {
			continue
		}
		if held.session != write.Session || held.bindingID != write.BindingID || held.start != write.Start {
			answerRefusal(w, http.StatusConflict, "RUN_REPORT_CONFLICT", "the run or launch is not current")
			return
		}
		_, _ = io.WriteString(w, "{}\n")
		return
	}
	b.runLaunches[key][run] = append(bound, liveRunLaunch{number: n, session: write.Session, start: write.Start, bindingID: write.BindingID})
	_, _ = io.WriteString(w, "{}\n")
}

// retireRunLaunch answers the daemon's retirement (and its cancel=true form) of a launch as Dispatch's
// retireReportLaunch does for an ordinary retirement: a report.Retirement that retired it. A test seeds launches
// into the daemon's store that the board never saw bound, so the board retires a launch it does not hold too.
func (b *liveDispatch) retireRunLaunch(key, path string, req *http.Request, w http.ResponseWriter) {
	run, number, _ := runLaunchOf(path, key)
	for name := range req.URL.Query() {
		if name != "cancel" {
			b.t.Errorf("Dispatch request = %s %s, a launch retirement this board does not model", req.Method, req.URL)
			http.Error(w, "unavailable", http.StatusServiceUnavailable)
			return
		}
	}
	n, err := strconv.ParseUint(number, 10, 64)
	if err != nil || n == 0 {
		answerRefusal(w, http.StatusBadRequest, "RUN_REPORT_INPUT", "the launch number must be a positive integer")
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if _, held := b.issues[key]; !held {
		answerRefusal(w, http.StatusNotFound, dispatch.IssueNotFound, "issue not found")
		return
	}
	bound := b.runLaunches[key][run]
	for i := range bound {
		if bound[i].number == n {
			bound[i].retired = true
		}
	}
	_, _ = io.WriteString(w, `{"retired":true}`+"\n")
}

// runLaunchesOf names the launches the board holds bound for one run of an issue.
func (b *liveDispatch) runLaunchesOf(key, run string) []liveRunLaunch {
	b.mu.Lock()
	defer b.mu.Unlock()
	return slices.Clone(b.runLaunches[key][run])
}

// answerWorkflow answers GET /api/v2/issues/{key}/workflow of an issue no test showed a workflow for, as Dispatch's
// getIssueWorkflow answers a project daemon (envoy api/workflow_tasks.go), from what the board holds:
//
//   - 404 ISSUE_NOT_FOUND for an issue the board does not hold.
//   - issue, project, repository, open and revision from the issue: open is a status other than done; the revision,
//     Dispatch's issues.last_seq, is the greatest of the board's own sequence of the issue (lastSeq) and the
//     sequence of each event it holds of the issue.
//   - status, labeled, admission, parent and children as readWorkflowIssueFacts (workflow_snapshot_facts.go:17):
//     labeled is the Legion label (handed); admission.rank is the board's rank; admission.blocked_by lists the
//     blockers the board does not hold done (IssueUnmetBlockersOf); admission.eligible is workflowAdmissionEligible;
//     parent and children come only from a task's child_issue in a plan with roles (readWorkflowChildren).
//   - plan as workflowstore.NewestPlan and planRecord shape it: the plan of the greatest generation the daemon
//     published (PUT /api/v1/issues/{key}/plans/{id}).
//     Derived: where the daemon published none for an issue the board holds handed and in flight, the plan is the
//     positional default plan the engine publishes for it (workflow/plan.go, planNode): id workflow.PlanID(key,
//     generation), source default, one task "default" without a role, at the greatest generation of the issue's
//     step records, else 1. A test seeds such an issue into the daemon's store past planning (seedWorkflowTreeIn,
//     seedRoot) and does not publish its plan; Dispatch would hold that plan.
//   - plan_task as the planning slot each workflow holds (workflowstore.PlanCustody: "@plan", planner, readiness 1,
//     ready while the issue is open), and tasks empty: the board holds no task slot.
//   - attempts as readTaskWorkflowFacts answers a plan without roles (task_snapshot.go:212): one per step record
//     the daemon wrote, in the order it wrote them, each with the record and the launches the daemon bound to that
//     run (readEvidence).
//   - approval as readWorkflowApproval: no gate line on the board names a step, so it is not required, approved,
//     cites nothing, at the issue's revision.
//   - people as readWorkflowPeopleFor: the status at the issue's revision and the event that set it, where the board
//     holds that event; no approvals, asks, waits or notices, which the board holds none of. asks likewise.
func (b *liveDispatch) answerWorkflow(key string, req *http.Request, w http.ResponseWriter) {
	b.mu.Lock()
	if b.refusesWorkflow[key] {
		b.mu.Unlock()
		http.Error(w, "unavailable", http.StatusServiceUnavailable)
		return
	}
	snapshot, held := b.workflowLocked(key)
	b.mu.Unlock()
	if !held {
		answerRefusal(w, http.StatusNotFound, dispatch.IssueNotFound, "issue not found")
		return
	}
	if err := json.NewEncoder(w).Encode(snapshot); err != nil && !clientGone(req, err) {
		b.t.Errorf("write the Dispatch workflow of %s: %v", key, err)
	}
}

type liveEventHeader struct {
	ID        int64          `json:"id"`
	Seq       int64          `json:"seq"`
	Type      string         `json:"type"`
	Actor     map[string]any `json:"actor"`
	CreatedAt string         `json:"created_at"`
	Payload   struct {
		Status  *string  `json:"status"`
		Changed []string `json:"changed"`
	} `json:"payload"`
}

// heldEventsLocked lists the events the board holds of an issue, in each log it keeps.
func (b *liveDispatch) heldEventsLocked(key string) []liveEventHeader {
	var raws []json.RawMessage
	for _, raw := range b.events[key] {
		raws = append(raws, raw)
	}
	for _, kept := range b.retained[key] {
		raws = append(raws, kept.raw)
	}
	raws = append(raws, b.logs[key]...)
	headers := make([]liveEventHeader, 0, len(raws))
	for _, raw := range raws {
		var header liveEventHeader
		if err := json.Unmarshal(raw, &header); err == nil {
			headers = append(headers, header)
		}
	}
	return headers
}

// statusSourceOf names the event that set the issue's current status, where the board holds it.
func statusSourceOf(events []liveEventHeader, status string) any {
	var source *liveEventHeader
	for i, event := range events {
		kind, _ := event.Actor["kind"].(string)
		id, _ := event.Actor["id"].(string)
		if event.Payload.Status == nil || *event.Payload.Status != status || event.ID <= 0 || event.Seq <= 0 ||
			event.Type != "issue.updated" && event.Type != "issue.created" && event.Type != "issue.closed" || kind == "" || id == "" {
			continue
		}
		if event.Type == "issue.updated" && event.Payload.Changed != nil && !slices.Contains(event.Payload.Changed, "status") {
			continue
		}
		if _, err := time.Parse(time.RFC3339Nano, event.CreatedAt); err != nil {
			continue
		}
		if source == nil || event.Seq > source.Seq {
			source = &events[i]
		}
	}
	if source == nil {
		return nil
	}
	return map[string]any{"event_id": source.ID, "sequence": source.Seq, "at": source.CreatedAt,
		"actor": map[string]any{"kind": source.Actor["kind"], "id": source.Actor["id"]}}
}

func liveNumber(value any) int64 {
	switch v := value.(type) {
	case float64:
		return int64(v)
	case int64:
		return v
	case int:
		return int64(v)
	case uint64:
		return int64(v)
	case json.Number:
		n, _ := v.Int64()
		return n
	}
	return 0
}

func liveTasksOf(plan map[string]any) []map[string]any {
	held, _ := plan["tasks"].([]any)
	tasks := make([]map[string]any, 0, len(held))
	for _, task := range held {
		if named, ok := task.(map[string]any); ok {
			tasks = append(tasks, named)
		}
	}
	return tasks
}

// liveTaskForm reports whether a plan names a role for a task, as workflowstore's TaskForm does.
func liveTaskForm(plan map[string]any) bool {
	return slices.ContainsFunc(liveTasksOf(plan), func(task map[string]any) bool {
		role, _ := task["role"].(string)
		return role != ""
	})
}

// liveTaskKey is workflowstore's TaskKey of a plan task: its block, else "default/" and its id.
func liveTaskKey(task map[string]any) string {
	if block, _ := task["block_id"].(string); block != "" {
		return block
	}
	id, _ := task["id"].(string)
	return "default/" + id
}

// newestPlanLocked is the newest plan the daemon published for an issue: the one of the greatest generation.
func (b *liveDispatch) newestPlanLocked(key string) map[string]any {
	var newest map[string]any
	for _, id := range slices.Sorted(maps.Keys(b.plans)) {
		plan := b.plans[id]
		if plan["issue"] == key && (newest == nil || liveNumber(plan["generation"]) >= liveNumber(newest["generation"])) {
			newest = plan
		}
	}
	return newest
}

// livePlanTaskFields are the fields of PlanTask (dispatchwire/report/workflow_records.go) a plan's task may carry.
var livePlanTaskFields = []string{"block_id", "steps", "role", "type", "agent", "model", "attests", "workspace", "merges", "repository",
	"pull_request", "child_issue", "qualified_needs", "dependency_inputs", "fixes_defect", "text"}

// workflowPlanLocked answers the issue's plan as planRecord shapes it, or the derived positional default plan.
func (b *liveDispatch) workflowPlanLocked(key string, issue liveDispatchIssue) map[string]any {
	stored := b.newestPlanLocked(key)
	if stored == nil && !b.storedPlansOnly && issue.handed && slices.Contains(liveInFlight, issue.status) {
		generation := int64(1)
		for _, step := range b.steps {
			if step["issue"] == key {
				generation = max(generation, liveNumber(step["generation"]))
			}
		}
		stored = map[string]any{"id": workflow.PlanID(key, uint64(generation)), "issue": key, "generation": generation,
			"source": "default", "tasks": []any{map[string]any{"id": "default"}}}
	}
	if stored == nil {
		return nil
	}
	var artifact, version any
	if document, ok := stored["plan_document"].(map[string]any); ok {
		artifact, version = document["artifact_id"], document["version"]
	}
	source, _ := stored["source"].(string)
	plan := map[string]any{"id": stored["id"], "issue": key, "generation": liveNumber(stored["generation"]),
		"source": cmp.Or(source, "default"), "artifact_id": artifact, "version": version}
	tasks := make([]any, 0)
	for _, task := range liveTasksOf(stored) {
		answered := map[string]any{"id": task["id"], "needs": task["needs"], "attesters": task["attesters"],
			"guidance": map[string]any{"skills": "", "docs": ""}, "role_prompt": nil}
		for _, field := range livePlanTaskFields {
			if value, named := task[field]; named && value != nil {
				answered[field] = value
			}
		}
		tasks = append(tasks, answered)
	}
	plan["tasks"] = tasks
	return plan
}

// boundParentLocked is the parent task that binds the issue as its child_issue in the parent's newest plan with roles.
func (b *liveDispatch) boundParentLocked(key string, issue liveDispatchIssue) any {
	if issue.parent == "" {
		return nil
	}
	plan := b.newestPlanLocked(issue.parent)
	if plan == nil || !liveTaskForm(plan) {
		return nil
	}
	for _, task := range liveTasksOf(plan) {
		if task["child_issue"] == key {
			return map[string]any{"issue": issue.parent, "task_key": liveTaskKey(task)}
		}
	}
	return nil
}

// boundChildrenLocked lists the children the issue's own plan with roles binds by child_issue.
func (b *liveDispatch) boundChildrenLocked(key string) []any {
	children := []any{}
	plan := b.newestPlanLocked(key)
	if plan == nil || !liveTaskForm(plan) {
		return children
	}
	for _, task := range liveTasksOf(plan) {
		child, _ := task["child_issue"].(string)
		held, found := b.issues[child]
		if child == "" || !found || held.parent != key {
			continue
		}
		children = append(children, map[string]any{"issue": child, "status": held.status, "open": held.status != record.DoneStatus,
			"task_key": liveTaskKey(task), "labeled": held.handed})
	}
	return children
}

// stepAttemptsLocked answers the attempts of a plan without roles: one per step record of the issue, in the order
// the daemon wrote them, each with its record and the launches the daemon bound to its run.
func (b *liveDispatch) stepAttemptsLocked(key string) []any {
	attempts := []any{}
	for _, id := range b.stepOrder {
		step := b.steps[id]
		if step == nil || step["issue"] != key {
			continue
		}
		run := b.stepRecordLocked(id, step)
		definition := map[string]any{"id": run["task"], "guidance": map[string]any{"skills": "", "docs": ""}, "role_prompt": nil}
		for _, field := range []string{"role", "type"} {
			if value, _ := run[field].(string); value != "" {
				definition[field] = value
			}
		}
		launches := []any{}
		for _, launch := range b.runLaunches[key][id] {
			launches = append(launches, map[string]any{"number": launch.number, "session": launch.session, "retired": launch.retired,
				"execution_model": nil, "ended_at": nil})
		}
		attempt := map[string]any{"id": id, "task": run["task"], "task_key": "", "definition": definition, "inputs": []any{},
			"launches": launches, "current": false, "pass_stands": false, "delivered": false, "independent_for": []any{},
			"findings": []any{}, "step": run}
		if started, _ := step["started_at"].(string); started != "" {
			attempt["started_at"] = started
		}
		attempts = append(attempts, attempt)
	}
	return attempts
}

// stepRecordLocked answers a step record as StepRead.Record does (workflowstore/read.go:64): each text the daemon
// left unwritten is empty, each other field it left unwritten null, and attempt counts the records of its place.
func (b *liveDispatch) stepRecordLocked(id string, step map[string]any) map[string]any {
	attempt := 0
	for _, other := range b.stepOrder {
		held := b.steps[other]
		if held["task"] == step["task"] && held["kind"] == step["kind"] && held["step"] == step["step"] {
			attempt++
		}
		if other == id {
			break
		}
	}
	answer := map[string]any{"id": id, "issue": step["issue"], "step": liveNumber(step["step"]), "generation": liveNumber(step["generation"]),
		"attempt": attempt, "plan_document": nil}
	for _, field := range []string{"task", "kind", "role", "type", "agent", "session", "model", "set_model", "result"} {
		text, _ := step[field].(string)
		answer[field] = text
	}
	for _, field := range []string{"answers", "profile", "started_at", "ended_at", "returned_to", "report", "rating", "rating_reason",
		"experiment", "variant", "start_commit", "end_commit", "fix_check", "repo", "pull_request"} {
		answer[field] = step[field]
	}
	return answer
}

func (b *liveDispatch) workflowLocked(key string) (map[string]any, bool) {
	issue, held := b.issues[key]
	if !held {
		return nil, false
	}
	events := b.heldEventsLocked(key)
	revision := b.lastSeq(key)
	for _, event := range events {
		revision = max(revision, event.Seq)
	}
	open := issue.status != record.DoneStatus
	blockedBy := []string{}
	for _, blocker := range issue.blockedBy {
		if held, found := b.issues[blocker]; !found || held.status != record.DoneStatus {
			blockedBy = append(blockedBy, blocker)
		}
	}
	var rank any
	if shown, _ := issue.boardRank(); shown != "" {
		rank = shown
	}
	eligible := open && issue.handed && len(blockedBy) == 0 && (issue.status == "todo" || slices.Contains(liveInFlight, issue.status))
	var plan any
	if selected, kept := b.selectedPlans[key]; kept && b.storedPlansOnly {
		plan = selected
	} else if answered := b.workflowPlanLocked(key, issue); answered != nil {
		plan = answered
	}
	return map[string]any{
		"issue": key, "project": b.project, "revision": revision, "repository": liveRepo, "open": open,
		"status": issue.status, "labeled": issue.handed, "parent": b.boundParentLocked(key, issue), "children": b.boundChildrenLocked(key),
		"admission": map[string]any{"eligible": eligible, "rank": rank, "blocked_by": blockedBy},
		"plan":      plan,
		"plan_task": map[string]any{"id": liveWorkflowPlanning, "key": liveWorkflowPlanning, "role": "planner", "serves": nil,
			"merge_occurrence": nil, "readiness_revision": 1, "cancelled": false, "cancel_reason": nil, "ready": open,
			"launch_ready": false, "child": nil},
		"tasks": []any{}, "attempts": b.stepAttemptsLocked(key), "failure_rounds": []any{}, "checks": []any{},
		"pull_requests": []any{}, "defects": []any{}, "ci_failures": []any{},
		"approval": map[string]any{"required": false, "approved": true, "cited": []any{}, "revision": revision},
		"people": map[string]any{
			"status":    map[string]any{"value": issue.status, "issue_revision": revision, "changed": statusSourceOf(events, issue.status)},
			"approvals": []any{}, "asks": []any{}, "waits": []any{}, "notices": []any{},
		},
		"asks": []any{}, "opening_pull_request": nil,
	}, true
}
