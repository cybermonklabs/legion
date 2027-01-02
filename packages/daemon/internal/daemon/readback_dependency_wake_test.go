package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

const (
	releaseOneDispatchEnv        = "LEGION_TEST_RELEASE_ONE_DISPATCH"
	releaseOneDispatchLabel      = "//packages/envoy/scripts:dispatch_release_one_base_release"
	unsequencedDispatchEnv       = "LEGION_TEST_EARLIER_DEPENDENCY_DISPATCH"
	unsequencedDispatchLabel     = "//packages/envoy/scripts:dispatch_dependency_wake_earlier_release"
	unsequencedDispatchCommit    = "b0cd4c21b5d68e3905fc7c7c0b75d28862ea0e2d"
	refusedIssueNotificationLine = "intake: refused an invalid issue notification"
)

type dependencyPublisher struct {
	name     string
	binary   string
	web      string
	omitsSeq bool
}

type dependencyPublisherRow struct {
	name      string
	publisher func(*testing.T) dependencyPublisher
}

func currentDependencyPublisher() dependencyPublisher {
	return dependencyPublisher{name: "the current Dispatch publisher"}
}

func releaseOneDependencyPublisher(t *testing.T) dependencyPublisher {
	t.Helper()
	commit := readbackPin(t, readbackReleaseOneBase)
	return builtDependencyPublisher(t, releaseOneDispatchEnv, releaseOneDispatchLabel, commit,
		"the supported earlier Dispatch publisher, "+readbackReleaseOneBase+" "+commit[:8], false)
}

func unsequencedDependencyPublisher(t *testing.T) dependencyPublisher {
	t.Helper()
	return builtDependencyPublisher(t, unsequencedDispatchEnv, unsequencedDispatchLabel, unsequencedDispatchCommit,
		"the pre-v62.8.0 Dispatch publisher legion-envoy-v62.6.0 "+unsequencedDispatchCommit[:8]+", whose notice omits the sequence", true)
}

func builtDependencyPublisher(t *testing.T, variable, label, commit, name string, omitsSeq bool) dependencyPublisher {
	t.Helper()
	relative := os.Getenv(variable)
	if relative == "" {
		t.Fatalf("%s names no build of %s: the Bazel part holds %s and names its runfiles path there, "+
			"and outside Bazel it names the directory that packages/envoy/scripts/build-dispatch-build.sh --commit %s wrote",
			variable, name, label, commit)
	}
	dir := relative
	if !filepath.IsAbs(dir) {
		root := cmp.Or(os.Getenv("RUNFILES_DIR"), os.Getenv("TEST_SRCDIR"))
		if root == "" {
			t.Fatalf("%s names %s in the test's runfiles, but neither RUNFILES_DIR nor TEST_SRCDIR is set", variable, relative)
		}
		dir = filepath.Join(root, filepath.FromSlash(relative))
	}
	raw, err := os.ReadFile(filepath.Join(dir, "COMMIT"))
	if err != nil {
		t.Fatalf("read the commit of the build %s of %s: %v", dir, name, err)
	}
	if built := strings.TrimSpace(string(raw)); built != commit {
		t.Fatalf("the build %s of %s is commit %q, want %s", dir, name, built, commit)
	}
	binary, err := testbuild.Runfile(dir, "envoy-dispatch")
	if err != nil {
		t.Fatalf("the build %s of %s has no server: %v", dir, name, err)
	}
	return dependencyPublisher{name: name, binary: binary, web: filepath.Join(dir, "web"), omitsSeq: omitsSeq}
}

type recordedDispatchRequest struct {
	method string
	path   string
	query  url.Values
	at     time.Time
}

type dispatchRecorder struct {
	url      string
	upstream atomic.Pointer[url.URL]
	mu       sync.Mutex
	requests []recordedDispatchRequest
}

func newDispatchRecorder(t *testing.T) *dispatchRecorder {
	t.Helper()
	recorder := &dispatchRecorder{}
	proxy := &httputil.ReverseProxy{Rewrite: func(request *httputil.ProxyRequest) {
		request.SetURL(recorder.upstream.Load())
	}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		recorder.mu.Lock()
		recorder.requests = append(recorder.requests, recordedDispatchRequest{method: r.Method, path: r.URL.Path, query: r.URL.Query(), at: time.Now()})
		recorder.mu.Unlock()
		proxy.ServeHTTP(w, r)
	}))
	t.Cleanup(server.Close)
	recorder.url = server.URL
	return recorder
}

func (r *dispatchRecorder) forward(t *testing.T, base string) {
	t.Helper()
	upstream, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	r.upstream.Store(upstream)
}

func (r *dispatchRecorder) since(at time.Time) []recordedDispatchRequest {
	r.mu.Lock()
	defer r.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(r.requests), func(request recordedDispatchRequest) bool { return request.at.Before(at) })
}

type tracedHint struct {
	hint intake.IssueHint
	at   time.Time
}

type intakeTrace struct {
	mu    sync.Mutex
	hints []tracedHint
	gaps  []time.Time
}

func (trace *intakeTrace) edit(spec *intake.ConsumerSpec) {
	handoff, gap := spec.HandoffIssue, spec.DispatchGap
	spec.HandoffIssue = func(ctx context.Context, hint intake.IssueHint, complete func(error)) bool {
		trace.mu.Lock()
		trace.hints = append(trace.hints, tracedHint{hint: hint, at: time.Now()})
		trace.mu.Unlock()
		return handoff(ctx, hint, complete)
	}
	spec.DispatchGap = func() {
		trace.mu.Lock()
		trace.gaps = append(trace.gaps, time.Now())
		trace.mu.Unlock()
		if gap != nil {
			gap()
		}
	}
}

func (trace *intakeTrace) hintsOf(issue string, since time.Time) []tracedHint {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	var hints []tracedHint
	for _, traced := range trace.hints {
		if traced.hint.Issue == issue && !traced.at.Before(since) {
			hints = append(hints, traced)
		}
	}
	return hints
}

func (trace *intakeTrace) gapsSince(since time.Time) []time.Time {
	trace.mu.Lock()
	defer trace.mu.Unlock()
	return slices.DeleteFunc(slices.Clone(trace.gaps), func(at time.Time) bool { return at.Before(since) })
}

type dependencyNotice struct {
	seq           uint64
	subject       string
	eventID       string
	source        string
	sourceEventID string
	topic         string
	payload       map[string]json.RawMessage
	raw           map[string]any
}

func (n dependencyNotice) payloadID(t *testing.T) int64 {
	t.Helper()
	var id int64
	if err := json.Unmarshal(n.payload["id"], &id); err != nil {
		t.Fatalf("the dependency notice at stream message %d holds no payload id: %v", n.seq, err)
	}
	return id
}

type dependencyWakeRig struct {
	t         *testing.T
	publisher dependencyPublisher
	board     *scratchDispatch
	recorder  *dispatchRecorder
	trace     *intakeTrace
	cfg       config.Config
	other     string
	d         *daemon
	rt        *fake.Runtime
	js        jetstream.JetStream
	stream    jetstream.Stream
	reader    *dispatch.HTTPClient
	source    string
	waiting   string
	foreign   string
}

func newDependencyWakeRig(t *testing.T, publisher dependencyPublisher) *dependencyWakeRig {
	t.Helper()
	natsURL := testnats.URL(t)
	github := blockersGitHubWithDelivery(t, true)
	r := &dependencyWakeRig{t: t, publisher: publisher, recorder: newDispatchRecorder(t), trace: &intakeTrace{}}
	options := scratchDispatchOptions{natsURL: natsURL, github: github, env: []string{"DISPATCH_PROOF_ORIGINS=" + r.recorder.url}}
	if publisher.binary != "" {
		options.binary = publisher.binary
		options.env = append(options.env, "DISPATCH_WEB_DIST="+publisher.web)
	}
	r.board = startScratchDispatchOn(t, options)
	r.recorder.forward(t, r.board.base)
	r.cfg = workflowConfigOn(t, natsURL, func(*testing.T, string) string { return r.recorder.url })
	r.cfg.AdmissionCap = 16
	r.cfg.ControllerWakeInterval = time.Hour
	r.cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	if err := os.WriteFile(r.cfg.DispatchTokenFile, []byte(r.board.token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r.other = "O" + randomSuffix(t)[:9]
	for project, name := range map[string]string{r.cfg.Project: "The waiting task's project", r.other: "Another project"} {
		dispatchCall(t, r.board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": project, "name": name}, nil)
		dispatchCall(t, r.board.base, http.MethodPatch, "/api/v2/projects/"+project, map[string]string{"default_repository": "acme/widgets"}, nil)
	}
	r.reader = dispatch.New(r.board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, r.cfg.Project, nil))
	r.rt = fake.NewRuntime()
	r.rt.InPod = true
	o := fakeRuntime(r.rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = github
	o.controllerFirstWake = time.Hour
	o.editIntakeSpec = r.trace.edit
	r.d = startDaemon(t, r.cfg, o)
	r.js = workflowJetStream(t, natsURL)
	stream, err := r.js.Stream(t.Context(), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	r.stream = stream
	r.source = createUnhandedIssue(t, r.board.base, r.cfg.Project, "The source the waiting task needs")
	r.waiting = createBlockersIssue(t, r.board.base, r.cfg.Project, "The task that waits on the source", "", []string{r.source})
	r.foreign = createBlockersIssue(t, r.board.base, r.other, "Another project's task that waits on the source", "", []string{r.source})
	planning := dispatch.WorkflowTask{ID: "planner", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{}, Merges: new(false)}
	for issue, project := range map[string]string{r.waiting: r.cfg.Project, r.foreign: r.other} {
		client := dispatch.New(r.board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
		if _, err := client.PutTaskPlan(t.Context(), issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{planning},
		}); err != nil {
			t.Fatalf("select the planning plan of %s on %s: %v", issue, publisher.name, err)
		}
	}
	testwait.Eventually(t, publisher.name+" to read the configured design gate of "+r.waiting, func() bool {
		view, err := r.reader.WorkflowSnapshot(t.Context(), r.waiting)
		if err != nil {
			t.Fatalf("read the design approval of %s: %v", r.waiting, err)
		}
		return view.Approval.Required && !view.Approval.Approved
	})
	setDispatchStatus(t, r.board.base, r.waiting, "todo")
	setDispatchStatus(t, r.board.base, r.foreign, "todo")
	return r
}

func (r *dependencyWakeRig) launches(issue string) []claim.Role {
	var roles []claim.Role
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue {
			roles = append(roles, call.Spec.Role)
		}
	}
	return roles
}

func (r *dependencyWakeRig) lastSeq() uint64 {
	r.t.Helper()
	info, err := r.stream.Info(r.t.Context())
	if err != nil {
		r.t.Fatalf("read the notification stream: %v", err)
	}
	return info.State.LastSeq
}

func dependencySubject(project, issue string) string {
	return "notifications.dispatch.issue." + project + "." + issue + "." + report.TaskDependencyChangedEvent
}

func (r *dependencyWakeRig) notices(subject string, after uint64) []dependencyNotice {
	r.t.Helper()
	var notices []dependencyNotice
	for seq := after + 1; ; {
		message, err := r.stream.GetMsg(r.t.Context(), seq, jetstream.WithGetMsgSubject(subject))
		if errors.Is(err, jetstream.ErrMsgNotFound) {
			return notices
		}
		if err != nil {
			r.t.Fatalf("read the notices on %s from stream message %d: %v", subject, seq, err)
		}
		notice := dependencyNotice{seq: message.Sequence, subject: message.Subject}
		var envelope struct {
			EventID       string `json:"event_id"`
			Source        string `json:"source"`
			SourceEventID string `json:"source_event_id"`
			Topic         string `json:"topic"`
			Payload       string `json:"payload"`
		}
		if err := json.Unmarshal(message.Data, &envelope); err != nil {
			r.t.Fatalf("decode the notice at stream message %d: %v", message.Sequence, err)
		}
		if err := json.Unmarshal(message.Data, &notice.raw); err != nil {
			r.t.Fatalf("decode the notice at stream message %d: %v", message.Sequence, err)
		}
		if err := json.Unmarshal([]byte(envelope.Payload), &notice.payload); err != nil {
			r.t.Fatalf("decode the payload of the notice at stream message %d: %v", message.Sequence, err)
		}
		notice.eventID, notice.source, notice.sourceEventID, notice.topic = envelope.EventID, envelope.Source, envelope.SourceEventID, envelope.Topic
		notices = append(notices, notice)
		seq = message.Sequence + 1
	}
}

func refusedAt(t *testing.T, logs string, seq uint64) bool {
	t.Helper()
	for _, line := range loggedMessages(t, logs, refusedIssueNotificationLine) {
		if at, ok := line["stream_seq"].(float64); ok && uint64(at) == seq {
			return true
		}
	}
	return false
}

func unstoredAt(t *testing.T, logs, issue, event string) bool {
	t.Helper()
	for _, line := range loggedMessages(t, logs, intake.DispatchEventNotStoredLine) {
		if line["issue"] == issue && line["event_id"] == event {
			return true
		}
	}
	return false
}

func describeRequests(requests []recordedDispatchRequest) string {
	var lines []string
	for _, request := range requests {
		lines = append(lines, fmt.Sprintf("%s %s %s?%s", request.at.Format("15:04:05.000000"), request.method, request.path, request.query.Encode()))
	}
	return strings.Join(lines, "\n")
}

type acceptedDependencyReload struct {
	notices   []dependencyNotice
	foreign   []dependencyNotice
	sourceIDs map[int64]bool
	mark      uint64
	done      time.Time
}

func (r *dependencyWakeRig) prepareTheSourcesClose() {
	t := r.t
	t.Helper()
	setDispatchStatus(t, r.board.base, r.source, "in_progress")
	fixture := &personHandoverRig{t: t, baseURL: r.board.base}
	fixture.approve(fixture.uploadDocument(r.source, "verification.md",
		":::check{#delivery when=\"default_branch\"}\nThe default branch contains the agreed document.\n:::\n"))
	dispatchCallAs(t, r.board.base, http.MethodPost, "/api/v1/issues/"+r.source+"/results", map[string]any{
		"check": "delivery", "verdict": "pass", "commit": blockersDefaultHead,
		"observed":         "The default branch at the reported revision contains the agreed document.",
		"negative_control": "Remove handover.md from the default branch tree. The document check must fail.",
	}, nil, asPerson)
}

func (r *dependencyWakeRig) closeTheSource() {
	t := r.t
	t.Helper()
	testwait.Eventually(t, r.publisher.name+" to verify the close of "+r.source, func() bool {
		current, err := r.reader.ReadCloseState(t.Context(), r.source)
		if err != nil {
			t.Fatalf("%s: read the close of %s: %v", r.publisher.name, r.source, err)
		}
		if current.State == "closed" {
			t.Fatalf("%s: %s closed before its verified-close request: %+v", r.publisher.name, r.source, current)
		}
		_, err = r.reader.RequestClose(t.Context(), r.source, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: current.Revision})
		var refusal *dispatch.Error
		if errors.As(err, &refusal) && refusal.Code == dispatch.CloseRevisionStale {
			return false
		}
		if err != nil {
			t.Fatalf("%s: request the verified close of %s: %v", r.publisher.name, r.source, err)
		}
		return true
	})
	if current, err := r.reader.ReadCloseState(t.Context(), r.source); err != nil || current.State != "closed" || current.Disposition != "verified" {
		t.Fatalf("%s: the close of %s is %+v (%v), want verified", r.publisher.name, r.source, current, err)
	}
}

func (r *dependencyWakeRig) releaseTheWaitingTask() acceptedDependencyReload {
	t := r.t
	t.Helper()
	r.prepareTheSourcesClose()
	state, body := settled(t, r.d, "take in "+r.waiting+" as waiting on "+r.source, func(s api.State) bool {
		waits, blocked := blockedOn(s, r.waiting)
		return blocked && slices.Equal(waits, []string{r.source}) && slices.Contains(s.Admission.Waiting, r.waiting)
	})
	if slices.Contains(state.Admission.Active, r.waiting) || len(r.launches(r.waiting)) != 0 || len(r.launches(r.foreign)) != 0 {
		t.Fatalf("Legion started work before %s was done: active %v, launches on %s %v and on %s %v\nstate %s",
			r.source, state.Admission.Active, r.waiting, r.launches(r.waiting), r.foreign, r.launches(r.foreign), body)
	}
	mark := r.lastSeq()
	done := time.Now()
	r.closeTheSource()
	if !testwait.Holds(max(time.Second, testwait.Remaining(t)-3*time.Second), 20*time.Millisecond, func() bool {
		return slices.Contains(r.launches(r.waiting), claim.RolePlanner)
	}) {
		view, err := r.reader.WorkflowSnapshot(t.Context(), r.waiting)
		t.Fatalf("%s: the daemon did not launch the planner of %s once %s was done; the valid notice starts the waiting task. "+
			"Launches %v; notices %v; hints %+v; recoveries %v; workflow %+v (%v); Dispatch requests:\n%s",
			r.publisher.name, r.waiting, r.source, r.launches(r.waiting), r.notices(dependencySubject(r.cfg.Project, r.waiting), mark),
			r.trace.hintsOf(r.waiting, done), r.trace.gapsSince(done), view, err, describeRequests(r.recorder.since(done)))
	}
	notices := testwait.Until(t, r.publisher.name+" to publish a dependency notice for "+r.waiting, func() ([]dependencyNotice, bool) {
		found := r.notices(dependencySubject(r.cfg.Project, r.waiting), mark)
		return found, len(found) != 0
	})
	foreign := testwait.Until(t, r.publisher.name+" to publish a dependency notice for "+r.foreign, func() ([]dependencyNotice, bool) {
		found := r.notices(dependencySubject(r.other, r.foreign), mark)
		return found, len(found) != 0
	})
	for _, notice := range append(slices.Clone(notices), foreign...) {
		dispatchHandled(t, r.js, r.cfg.Project, notice.seq)
	}
	logs := r.d.logs.String()
	requests := r.recorder.since(done)
	t.Logf("%s: the accepted reload of %s after %s was done: notices %v; hints %+v; invalid-notice recoveries %v; Dispatch requests:\n%s",
		r.publisher.name, r.waiting, r.source, notices, r.trace.hintsOf(r.waiting, done), r.trace.gapsSince(done), describeRequests(requests))

	var firstHint time.Time
	for _, notice := range notices {
		if refusedAt(t, logs, notice.seq) {
			t.Fatalf("%s: the dependency notice for %s at stream message %d took the invalid-notice path (%q); "+
				"each dependency notice must reload the affected issue and use no invalid-notice recovery", r.publisher.name, r.waiting, notice.seq, refusedIssueNotificationLine)
		}
	}
	if gaps := r.trace.gapsSince(done); len(gaps) != 0 {
		t.Fatalf("%s: intake ran the invalid-notice recovery (a Dispatch gap: roster read and relist) %d times after %s was done; "+
			"each dependency notice must reload the affected issue and use no invalid-notice recovery", r.publisher.name, len(gaps), r.source)
	}
	for _, notice := range notices {
		source, err := strconv.ParseInt(notice.sourceEventID, 10, 64)
		if err != nil {
			t.Fatalf("%s: the dependency notice at stream message %d names source event %q, not a Dispatch event id", r.publisher.name, notice.seq, notice.sourceEventID)
		}
		hints := slices.DeleteFunc(r.trace.hintsOf(r.waiting, done), func(traced tracedHint) bool { return traced.hint.Event != source })
		if len(hints) == 0 {
			t.Fatalf("%s: intake handed no reload of %s to the task queue for the dependency notice of source event %d; hints %+v",
				r.publisher.name, r.waiting, source, r.trace.hintsOf(r.waiting, done))
		}
		for _, traced := range hints {
			if want := (intake.IssueHint{Issue: r.waiting, Event: source, Kind: report.TaskDependencyChangedEvent, Reload: true}); traced.hint != want {
				t.Fatalf("%s: the dependency notice of source event %d reloaded %+v, want %+v: each dependency notice reloads the affected issue at revision zero",
					r.publisher.name, source, traced.hint, want)
			}
			if firstHint.IsZero() || traced.at.Before(firstHint) {
				firstHint = traced.at
			}
		}
		for _, request := range r.recorder.since(done) {
			if request.method == http.MethodGet && request.path == "/api/v2/issues/"+r.waiting+"/events" && slices.Contains(request.query["ids"], notice.sourceEventID) {
				t.Fatalf("%s: the daemon looked up source event %s on the affected issue %s (%s ?%s); a dependency notice uses no lookup of the source ID on the affected issue",
					r.publisher.name, notice.sourceEventID, r.waiting, request.path, request.query.Encode())
			}
		}
		if unstoredAt(t, logs, r.waiting, notice.eventID) {
			t.Fatalf("%s: intake warned that event %s of %s is not stored; a dependency notice uses no lookup of the source ID on the affected issue",
				r.publisher.name, notice.eventID, r.waiting)
		}
	}
	var reloaded bool
	for _, request := range requests {
		if request.method == http.MethodPost && strings.HasPrefix(request.path, "/api/v2/issues/"+r.waiting+"/tasks/") && strings.HasSuffix(request.path, "/take") &&
			request.at.Before(firstHint) {
			t.Fatalf("%s: the daemon took a task of %s (%s) at %s, before the dependency notice's reload at %s; the valid notice must be what starts the waiting task",
				r.publisher.name, r.waiting, request.path, request.at.Format(time.RFC3339Nano), firstHint.Format(time.RFC3339Nano))
		}
		if request.method == http.MethodGet && request.path == "/api/v2/issues/"+r.waiting+"/workflow" && !request.at.Before(firstHint) {
			reloaded = true
		}
	}
	if !reloaded {
		t.Fatalf("%s: the daemon did not read the workflow of %s after the dependency notice; each dependency notice reloads the affected issue", r.publisher.name, r.waiting)
	}
	state, body = settled(t, r.d, "admit "+r.waiting, func(s api.State) bool { return slices.Contains(s.Admission.Active, r.waiting) })
	if waits, blocked := blockedOn(state, r.waiting); blocked {
		t.Fatalf("%s: %s is admitted and still listed blocked by %v\nstate %s", r.publisher.name, r.waiting, waits, body)
	}
	workers := slices.DeleteFunc(r.launches(r.waiting), func(role claim.Role) bool { return role == claim.RoleArchitect })
	if !slices.Equal(workers, []claim.Role{claim.RolePlanner}) {
		t.Fatalf("%s: the valid notice started the workers %v on %s, want its one planner", r.publisher.name, workers, r.waiting)
	}
	awaitDispatchStatus(t, r.board.base, r.waiting, "in_progress")

	sourceIDs := map[int64]bool{}
	for _, notice := range notices {
		id := notice.payloadID(t)
		if notice.eventID != intake.DispatchEventID(id) || notice.source != "dispatch" || notice.sourceEventID != strconv.FormatInt(id, 10) {
			t.Fatalf("%s: the dependency notice at stream message %d has envelope event_id %q, source %q and source_event_id %q, and payload id %d; "+
				"the source event ID must stay in the envelope and the payload", r.publisher.name, notice.seq, notice.eventID, notice.source, notice.sourceEventID, id)
		}
		if notice.topic != notice.subject || notice.subject != dependencySubject(r.cfg.Project, r.waiting) {
			t.Fatalf("%s: the dependency notice at stream message %d has topic %q on subject %q", r.publisher.name, notice.seq, notice.topic, notice.subject)
		}
		seq, carried := notice.payload["seq"]
		switch {
		case r.publisher.omitsSeq && carried:
			t.Fatalf("%s: the dependency notice at stream message %d carries sequence %s; this publisher omits the sequence", r.publisher.name, notice.seq, seq)
		case !r.publisher.omitsSeq && string(seq) != "1":
			t.Fatalf("%s: the dependency notice at stream message %d carries sequence %q; this publisher sets sequence 1", r.publisher.name, notice.seq, seq)
		}
		stored, found, err := r.reader.IssueEvent(t.Context(), r.source, id)
		if err != nil || !found {
			t.Fatalf("%s: Dispatch does not store source event %d on %s (%v): the notice's source ID must name the source's event", r.publisher.name, id, r.source, err)
		}
		var event struct {
			Type string `json:"type"`
		}
		if err := json.Unmarshal(stored, &event); err != nil || event.Type != "issue.closed" && event.Type != "issue.updated" {
			t.Fatalf("%s: source event %d of %s is %s (%v), want the issue.closed or issue.updated of its verified close", r.publisher.name, id, r.source, stored, err)
		}
		if _, onAffected, err := r.reader.IssueEvent(t.Context(), r.waiting, id); err != nil || onAffected {
			t.Fatalf("%s: Dispatch stores source event %d on the affected issue %s too (found %t, %v): the test cannot tell a lookup of it there apart",
				r.publisher.name, id, r.waiting, onAffected, err)
		}
		sourceIDs[id] = true
	}
	return acceptedDependencyReload{notices: notices, foreign: foreign, sourceIDs: sourceIDs, mark: mark, done: done}
}

func (r *dependencyWakeRig) foreignWakeReleasesNoWork(accepted acceptedDependencyReload) {
	t := r.t
	t.Helper()
	waiting := r.notices(dependencySubject(r.cfg.Project, r.waiting), accepted.mark)
	for _, notice := range waiting {
		accepted.sourceIDs[notice.payloadID(t)] = true
	}
	accepted.foreign = r.notices(dependencySubject(r.other, r.foreign), accepted.mark)
	for _, notice := range accepted.foreign {
		if id := notice.payloadID(t); notice.sourceEventID != strconv.FormatInt(id, 10) || !accepted.sourceIDs[id] {
			t.Fatalf("%s: the dependency notice for %s at stream message %d names source %q and payload id %d, want one of the sources %v of %s's notices",
				r.publisher.name, r.foreign, notice.seq, notice.sourceEventID, id, slices.Sorted(maps.Keys(accepted.sourceIDs)), r.waiting)
		}
	}
	if hints := r.trace.hintsOf(r.foreign, accepted.done); len(hints) != 0 {
		t.Fatalf("%s: the daemon of %s reloaded %s, an issue of %s, for its dependency notice: %+v", r.publisher.name, r.cfg.Project, r.foreign, r.other, hints)
	}
	for _, request := range r.recorder.since(accepted.done) {
		if strings.HasPrefix(request.path, "/api/v2/issues/"+r.foreign) || strings.HasPrefix(request.path, "/api/v1/issues/"+r.foreign) {
			t.Fatalf("%s: the daemon of %s read %s %s of the other project's issue %s after its dependency notice", r.publisher.name, r.cfg.Project, request.method, request.path, r.foreign)
		}
	}
	state, body := settled(t, r.d, "show "+r.waiting+" active", func(s api.State) bool { return slices.Contains(s.Admission.Active, r.waiting) })
	if slices.Contains(state.Admission.Active, r.foreign) || slices.Contains(state.Admission.Waiting, r.foreign) {
		t.Fatalf("%s: the foreign dependency notice put %s into admission: active %v, waiting %v", r.publisher.name, r.foreign, state.Admission.Active, state.Admission.Waiting)
	}
	if got := r.launches(r.foreign); len(got) != 0 {
		t.Fatalf("%s: a dependency notice for the wrong project launched %v on %s; a dependency notice for the wrong project cannot release work", r.publisher.name, got, r.foreign)
	}
	awaitDispatchStatus(t, r.board.base, r.foreign, "todo")
	t.Logf("%s: the foreign notices %v for %s left it todo with no launch, while the valid notices for %s launched %v, admitted it (active %v) and moved it in_progress\nstate %s",
		r.publisher.name, accepted.foreign, r.foreign, r.waiting, r.launches(r.waiting), state.Admission.Active, body)
}

func (r *dependencyWakeRig) wrongProjectCopy(genuine dependencyNotice, subject string) []byte {
	t := r.t
	t.Helper()
	forged := make(map[string]any, len(genuine.raw))
	for key, value := range genuine.raw {
		forged[key] = value
	}
	payload := make(map[string]json.RawMessage, len(genuine.payload))
	for key, value := range genuine.payload {
		payload[key] = value
	}
	other, err := json.Marshal(r.other)
	if err != nil {
		t.Fatal(err)
	}
	payload["project"] = other
	encoded, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	forged["topic"], forged["payload"] = subject, string(encoded)
	raw, err := json.Marshal(forged)
	if err != nil {
		t.Fatal(err)
	}
	return raw
}

func (r *dependencyWakeRig) publishWrongProjectCopy(subject string, raw []byte) uint64 {
	t := r.t
	t.Helper()
	ack, err := r.js.Publish(t.Context(), subject, raw, jetstream.WithMsgID("wrong-project-"+strconv.FormatUint(r.lastSeq(), 10)+"-"+subject))
	if err != nil || ack.Duplicate {
		t.Fatalf("%s: publish the wrong-project copy of %s's dependency notice on %s: %+v (%v)", r.publisher.name, r.waiting, subject, ack, err)
	}
	dispatchHandled(t, r.js, r.cfg.Project, ack.Sequence)
	return ack.Sequence
}

func dependencyHints(traced []tracedHint) []tracedHint {
	return slices.DeleteFunc(traced, func(hint tracedHint) bool { return hint.hint.Kind != report.TaskDependencyChangedEvent })
}

func (r *dependencyWakeRig) wrongProjectNoticeTakesTheInvalidPath(accepted acceptedDependencyReload) {
	t := r.t
	t.Helper()
	genuine := accepted.notices[0]
	launches := r.launches(r.waiting)
	before := time.Now()
	elsewhere := dependencySubject(r.other, r.waiting)
	passed := r.publishWrongProjectCopy(elsewhere, r.wrongProjectCopy(genuine, elsewhere))
	logs := r.d.logs.String()
	t.Logf("%s: a copy of %s's notice for %s on %s's subject, at stream message %d: recoveries %v; hints %+v; Dispatch requests:\n%s",
		r.publisher.name, r.waiting, r.other, r.other, passed, r.trace.gapsSince(before), r.trace.hintsOf(r.waiting, before), describeRequests(r.recorder.since(before)))
	if refusedAt(t, logs, passed) || len(r.trace.gapsSince(before)) != 0 {
		t.Fatalf("%s: the daemon of %s took the notice at stream message %d on %s's subject as its own invalid notice; recoveries %v",
			r.publisher.name, r.cfg.Project, passed, r.other, r.trace.gapsSince(before))
	}
	if hints := dependencyHints(r.trace.hintsOf(r.waiting, before)); len(hints) != 0 {
		t.Fatalf("%s: the notice at stream message %d on %s's subject reloaded %+v; a dependency notice for the wrong project cannot release work",
			r.publisher.name, passed, r.other, hints)
	}
	own := dependencySubject(r.cfg.Project, r.waiting)
	refused := r.publishWrongProjectCopy(own, r.wrongProjectCopy(genuine, own))
	testwait.Eventually(t, "the invalid-notice recovery to read the roster of "+r.cfg.Project, func() bool {
		return slices.ContainsFunc(r.recorder.since(before), func(request recordedDispatchRequest) bool {
			return request.method == http.MethodGet && request.path == "/api/v2/issues" && request.query.Get("project") == r.cfg.Project
		})
	})
	logs = r.d.logs.String()
	t.Logf("%s: the invalid-notice path of a copy of %s's notice naming %s on %s's subject, at stream message %d: recoveries %v; hints %+v; Dispatch requests:\n%s",
		r.publisher.name, r.waiting, r.other, r.cfg.Project, refused, r.trace.gapsSince(before), r.trace.hintsOf(r.waiting, before), describeRequests(r.recorder.since(before)))
	if !refusedAt(t, logs, refused) {
		t.Fatalf("%s: intake did not refuse the copy of %s's dependency notice naming %s at stream message %d with %q",
			r.publisher.name, r.waiting, r.other, refused, refusedIssueNotificationLine)
	}
	if len(r.trace.gapsSince(before)) == 0 {
		t.Fatalf("%s: the refused wrong-project notice at stream message %d ran no invalid-notice recovery", r.publisher.name, refused)
	}
	if hints := dependencyHints(r.trace.hintsOf(r.waiting, before)); len(hints) != 0 {
		t.Fatalf("%s: the wrong-project notice at stream message %d was handed on as a reload %+v; only a valid dependency notice reloads the affected issue",
			r.publisher.name, refused, hints)
	}
	if got := r.launches(r.waiting); !slices.Equal(got, launches) {
		t.Fatalf("%s: the wrong-project notices launched %v on %s, after %v; a dependency notice for the wrong project cannot release work", r.publisher.name, got, r.waiting, launches)
	}
	if got := r.launches(r.foreign); len(got) != 0 {
		t.Fatalf("%s: the wrong-project notices launched %v on %s; a dependency notice for the wrong project cannot release work", r.publisher.name, got, r.foreign)
	}
	awaitDispatchStatus(t, r.board.base, r.foreign, "todo")
}

func TestTheEarlierDispatchsDependencyNoticeStartsTheWaitingTask(t *testing.T) {
	t.Parallel()
	r := newDependencyWakeRig(t, releaseOneDependencyPublisher(t))
	r.releaseTheWaitingTask()
}

func TestTheEarlierDispatchsDependencyNoticeOmitsTheSequence(t *testing.T) {
	t.Parallel()
	publisher := releaseOneDependencyPublisher(t)
	publisher.name += `, held to the unamended sentence "The earlier publisher omits the sequence."`
	publisher.omitsSeq = true
	r := newDependencyWakeRig(t, publisher)
	r.releaseTheWaitingTask()
}

func TestAPreV62Point8DispatchsDependencyNoticeWithoutASequenceStartsTheWaitingTask(t *testing.T) {
	t.Parallel()
	r := newDependencyWakeRig(t, unsequencedDependencyPublisher(t))
	r.releaseTheWaitingTask()
}

func TestTheCurrentDispatchsDependencyNoticeStartsTheWaitingTask(t *testing.T) {
	t.Parallel()
	r := newDependencyWakeRig(t, currentDependencyPublisher())
	r.releaseTheWaitingTask()
}

func TestADependencyNoticeKeepsItsSourceAndAnotherProjectsReleasesNoWork(t *testing.T) {
	t.Parallel()
	for _, row := range []dependencyPublisherRow{
		{"earlier", releaseOneDependencyPublisher},
		{"current", func(*testing.T) dependencyPublisher { return currentDependencyPublisher() }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newDependencyWakeRig(t, row.publisher(t))
			accepted := r.releaseTheWaitingTask()
			r.foreignWakeReleasesNoWork(accepted)
			r.wrongProjectNoticeTakesTheInvalidPath(accepted)
		})
	}
}
