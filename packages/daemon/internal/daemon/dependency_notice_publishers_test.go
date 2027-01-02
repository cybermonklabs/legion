package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/testnatsstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testbuild"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTheDependencyNoticesOfTheCurrentAndTheEarlierDispatchReloadTheirIssueAndStartIt(t *testing.T) {
	t.Parallel()
	started := time.Now()
	natsURL := testnats.URL(t)
	github := blockersGitHubWithDelivery(t, true)
	project := "B" + randomSuffix(t)[:9]
	blockers := "S" + randomSuffix(t)[:9]
	root := scratchRepositoryRoot(t)
	earlier := startEarlierNoticeServer(t, root, natsURL)
	seen := newExchangeRecorder(t, nil)
	binary, database := scratchDispatchClone(t, root)
	cfg := workflowConfigOn(t, natsURL, func(*testing.T, string) string { return seen.url })
	cfg.PostgresDSN = blockersDatabase(t)
	earlier.prepare(project)
	t.Logf("the earlier Dispatch holds its issues and the current Dispatch's database is ready after %s", time.Since(started).Round(time.Millisecond))

	board := startScratchDispatchOn(t, scratchDispatchOptions{
		natsURL: natsURL, github: github, root: root, binary: binary, database: database,
		env: append([]string{"DISPATCH_PROOF_ORIGINS=" + seen.url}, quickDispatchStop...),
	})
	seen.forward(t, board.base)
	cfg.Project = project
	cfg.Projects = map[string]config.Project{project: {}}
	cfg.AdmissionCap = 16
	cfg.ControllerWakeInterval = time.Hour
	cfg.Gates.Design = config.DesignGateRootIssues.Steps()
	cfg.DispatchURL = seen.url
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(board.token+"\n"), 0o600); err != nil {
		t.Fatalf("write the scratch Dispatch bearer: %v", err)
	}
	for _, key := range []string{project, blockers} {
		dispatchCall(t, board.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": key, "name": "Dependency notices " + key}, nil)
		dispatchCall(t, board.base, http.MethodPatch, "/api/v2/projects/"+key, map[string]any{"default_repository": "acme/widgets"}, nil)
	}

	rt := fake.NewRuntime()
	rt.InPod = true
	o := fakeRuntime(rt, &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = github
	o.controllerFirstWake = time.Hour
	trace := &intakeTrace{}
	o.editIntakeSpec = trace.edit
	d := startDaemon(t, cfg, o)
	js, err := jetstream.New(testnats.Connect(t, natsURL))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	acks := watchDispatchAcknowledgements(t, js, project)
	client := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, project, nil))
	blockerClient := dispatch.New(board.base, api.DaemonAPIVersion(), signedScratchDaemonTransport(t, blockers, nil))
	fixture := &personHandoverRig{t: t, baseURL: board.base}
	planning := dispatch.WorkflowTask{ID: "planner", Role: "planner", Type: "planning", Agent: "planner", Needs: []string{}, Merges: new(false)}
	launches := func(issue string) []claim.Role {
		var roles []claim.Role
		for _, call := range rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == issue {
				roles = append(roles, call.Spec.Role)
			}
		}
		return roles
	}
	verifyClose := func(issue string) int64 {
		t.Helper()
		artifact := fixture.uploadDocument(issue, "verification.md", ":::check{#delivery when=\"default_branch\"}\nThe default branch contains the agreed document.\n:::\n")
		fixture.approve(artifact)
		dispatchCallAs(t, board.base, http.MethodPost, "/api/v1/issues/"+issue+"/results", map[string]any{
			"check": "delivery", "verdict": "pass", "commit": blockersDefaultHead,
			"observed":         "The default branch at the reported revision contains the agreed document.",
			"negative_control": "Remove handover.md from the default branch tree. The document check must fail.",
		}, nil, asPerson)
		testwait.Eventually(t, "Dispatch to verify the close of "+issue, func() bool {
			current, err := blockerClient.ReadCloseState(t.Context(), issue)
			if err != nil {
				t.Fatalf("read the close of %s: %v", issue, err)
			}
			_, err = blockerClient.RequestClose(t.Context(), issue, dispatch.CloseRequest{RequestID: uuid.NewString(), ExpectedRevision: current.Revision})
			var refusal *dispatch.Error
			if errors.As(err, &refusal) && refusal.Code == dispatch.CloseRevisionStale {
				return false
			}
			if err != nil {
				t.Fatalf("request verified close of %s: %v", issue, err)
			}
			return true
		})
		return storedEventID(t, board.database, issue, "issue.closed")
	}

	laterBlocker := createUnhandedIssue(t, board.base, blockers, "Firmware signing key rotation")
	laterWaiting := createBlockersIssue(t, board.base, project, "Ship the signed firmware", "", []string{laterBlocker})
	if laterWaiting != earlier.waiting {
		t.Fatalf("the daemon's Dispatch named the first waiting issue %s, want %s, the issue the earlier Dispatch wakes", laterWaiting, earlier.waiting)
	}
	firstBlocker := createUnhandedIssue(t, board.base, blockers, "Schema migration for the audit table")
	firstWaiting := createBlockersIssue(t, board.base, project, "Backfill the audit table", "", []string{firstBlocker})
	for _, issue := range []string{laterWaiting, firstWaiting} {
		if _, err := client.PutTaskPlan(t.Context(), issue, workflow.PlanID(issue, 1), dispatch.TaskPlanWrite{
			Generation: 1, Source: "default", Group: "owner", Tasks: []dispatch.WorkflowTask{planning},
		}); err != nil {
			t.Fatalf("select task plan for %s: %v", issue, err)
		}
		setDispatchStatus(t, board.base, issue, "todo")
	}
	settled(t, d, "hold both roots on their open blockers", func(s api.State) bool {
		later, laterHeld := blockedOn(s, laterWaiting)
		first, firstHeld := blockedOn(s, firstWaiting)
		return laterHeld && firstHeld && slices.Equal(later, []string{laterBlocker}) && slices.Equal(first, []string{firstBlocker})
	})
	if got := slices.Concat(launches(laterWaiting), launches(firstWaiting)); len(got) != 0 {
		t.Fatalf("the daemon launched %v on the held roots before any blocker closed", got)
	}
	t.Logf("both roots wait on their blockers after %s", time.Since(started).Round(time.Millisecond))

	quiet := time.Now()
	before := len(seen.exchanges())
	firstSource := verifyClose(firstBlocker)
	current := awaitPublishedNotice(t, js, project, firstWaiting, firstSource)
	if current.Payload.ID != firstSource || current.SourceEventID != strconv.FormatInt(firstSource, 10) {
		t.Fatalf("the current Dispatch's notice for %s carries source %q in its envelope and %d in its payload, want %d in both: %s",
			firstWaiting, current.SourceEventID, current.Payload.ID, firstSource, current.raw)
	}
	if current.Payload.Seq == nil || *current.Payload.Seq != 1 {
		t.Fatalf("the current Dispatch's notice for %s carries seq %v, want 1: %s", firstWaiting, current.Payload.Seq, current.raw)
	}
	acks.await(t, current.sequence, "the current Dispatch's notice for "+firstWaiting)
	requireNoRefusal(t, d, current)
	requireReloadHint(t, trace, firstWaiting, firstSource)
	testwait.Eventually(t, "the daemon to launch the planner of "+firstWaiting+" after the current Dispatch's notice", func() bool {
		return slices.Contains(launches(firstWaiting), claim.RolePlanner)
	})
	requireReloadWithoutLookup(t, seen.exchanges()[before:], firstWaiting, firstSource)
	if got := launches(laterWaiting); len(got) != 0 {
		t.Fatalf("the daemon launched %v on %s, whose blocker %s is still open", got, laterWaiting, laterBlocker)
	}
	t.Logf("the current notice started %s after %s", firstWaiting, time.Since(started).Round(time.Millisecond))

	stopping := time.Now()
	board.stop()
	t.Logf("the current Dispatch stopped %s after its interrupt", time.Since(stopping).Round(time.Millisecond))
	board.natsURL = ""
	board.start()
	verifyClose(laterBlocker)
	earlier.d.start()
	before, foreignAt := len(seen.exchanges()), time.Now()
	foreignSource := earlier.change(earlier.foreignSource)
	foreign := awaitPublishedNotice(t, js, earlier.foreignProject, earlier.foreignWaiting, foreignSource)
	if foreign.Payload.ID != foreignSource || foreign.SourceEventID != strconv.FormatInt(foreignSource, 10) || foreign.Payload.Seq != nil {
		t.Fatalf("the earlier Dispatch's notice for %s carries source %q in its envelope, %d in its payload and seq %v, want %d in both and no seq: %s",
			earlier.foreignWaiting, foreign.SourceEventID, foreign.Payload.ID, foreign.Payload.Seq, foreignSource, foreign.raw)
	}
	acks.await(t, foreign.sequence, "the earlier Dispatch's notice for the other project's "+earlier.foreignWaiting)
	state, body := settled(t, d, "keep "+laterWaiting+" held after the other project's notice", func(s api.State) bool {
		_, held := blockedOn(s, laterWaiting)
		return held
	})
	if got := launches(laterWaiting); len(got) != 0 || slices.Contains(state.Admission.Active, laterWaiting) {
		t.Fatalf("the notice for %s of another project released %s: launches %v, active %v\nstate %s",
			earlier.foreignWaiting, laterWaiting, got, state.Admission.Active, body)
	}
	for _, exchange := range seen.exchanges()[before:] {
		if strings.HasPrefix(exchange.path, "/api/v2/issues/"+laterWaiting+"/") {
			t.Fatalf("the notice for %s of another project made the daemon read %s %s", earlier.foreignWaiting, exchange.method, exchange.path)
		}
	}
	if hints := trace.hintsOf(laterWaiting, foreignAt); len(hints) != 0 {
		t.Fatalf("the notice for %s of another project reached the task queue of %s: %+v", earlier.foreignWaiting, laterWaiting, hints)
	}

	before = len(seen.exchanges())
	laterSource := earlier.change(earlier.source)
	late := awaitPublishedNotice(t, js, project, laterWaiting, laterSource)
	if late.Payload.ID != laterSource || late.SourceEventID != strconv.FormatInt(laterSource, 10) {
		t.Fatalf("the earlier Dispatch's notice for %s carries source %q in its envelope and %d in its payload, want %d in both: %s",
			laterWaiting, late.SourceEventID, late.Payload.ID, laterSource, late.raw)
	}
	if late.Payload.Seq != nil {
		t.Fatalf("the earlier Dispatch's notice for %s carries seq %d, want none: %s", laterWaiting, *late.Payload.Seq, late.raw)
	}
	acks.await(t, late.sequence, "the earlier Dispatch's notice for "+laterWaiting)
	requireNoRefusal(t, d, late)
	requireReloadHint(t, trace, laterWaiting, laterSource)
	testwait.Eventually(t, "the daemon to launch the planner of "+laterWaiting+" after the earlier Dispatch's notice", func() bool {
		return slices.Contains(launches(laterWaiting), claim.RolePlanner)
	})
	requireReloadWithoutLookup(t, seen.exchanges()[before:], laterWaiting, laterSource)
	t.Logf("the earlier notice started %s after %s", laterWaiting, time.Since(started).Round(time.Millisecond))

	if refused, gaps := loggedMessages(t, d.logs.String(), refusedIssueNotificationLine), trace.gapsSince(quiet); len(refused) != 0 || len(gaps) != 0 {
		t.Fatalf("the daemon refused %d notices and ran invalid-notice recovery %d times before any copy lost its source ID: %v", len(refused), len(gaps), refused)
	}
	startedBefore := len(launches(firstWaiting))
	for _, copied := range []struct {
		name  string
		strip func(envelope, payload map[string]any)
	}{
		{"payload", func(_, payload map[string]any) { delete(payload, "id") }},
		{"envelope", func(envelope, _ map[string]any) { delete(envelope, "source_event_id") }},
	} {
		before, recoveries := len(seen.exchanges()), len(trace.gapsSince(time.Time{}))
		sequence := current.republish(t, js, copied.strip)
		acks.await(t, sequence, "the copy of the current notice without the source ID in its "+copied.name)
		if got := len(trace.gapsSince(time.Time{})) - recoveries; got != 1 {
			t.Fatalf("the daemon ran invalid-notice recovery %d times for the copy of %s without the source ID in its %s, want once", got, current.subject, copied.name)
		}
		var refused []map[string]any
		for _, entry := range loggedMessages(t, d.logs.String(), refusedIssueNotificationLine) {
			if entry["stream_seq"] == float64(sequence) {
				refused = append(refused, entry)
			}
		}
		if len(refused) != 1 || refused[0]["subject"] != current.subject {
			t.Fatalf("the daemon logged %v for the copy of %s without the source ID in its %s, want one refusal on %s",
				refused, current.subject, copied.name, current.subject)
		}
		testwait.Eventually(t, "the daemon to list the project's issues after the copy without the source ID in its "+copied.name, func() bool {
			return slices.ContainsFunc(seen.exchanges()[before:], func(exchange recordedExchange) bool {
				return exchange.method == http.MethodGet && listsProjectIssues(exchange.path, project)
			})
		})
	}
	if got := len(launches(firstWaiting)); got != startedBefore {
		t.Fatalf("the copies without the source ID launched %d more workers on %s", got-startedBefore, firstWaiting)
	}
	t.Logf("the copies without the source ID took recovery after %s", time.Since(started).Round(time.Millisecond))
}

var quickDispatchStop = []string{
	"DISPATCH_TEST_HTTP_DRAIN=500ms",
	"DISPATCH_TEST_SEARCH_FILL_RELEASE_TIMEOUT=100ms",
	"DISPATCH_TEST_SEARCH_FILL_SHORT_HOLD=1",
}

func scratchRepositoryRoot(t *testing.T) string {
	t.Helper()
	root := os.Getenv(testbuild.RootEnv)
	if root == "" {
		root = filepath.Join("..", "..", "..", "..")
	}
	root, err := filepath.Abs(root)
	if err != nil {
		t.Fatalf("resolve repository root: %v", err)
	}
	return root
}

type earlierNoticeServer struct {
	t              *testing.T
	d              *scratchDispatch
	migrated       chan error
	migration      *syncBuffer
	waiting        string
	source         string
	foreignProject string
	foreignWaiting string
	foreignSource  string
}

func startEarlierNoticeServer(t *testing.T, root, natsURL string) *earlierNoticeServer {
	t.Helper()
	publisher := unsequencedDependencyPublisher(t)
	d := newScratchDispatch(t, root, publisher.binary, testdb.PlainDatabase(t, "dispatch_earlier_test"), filepath.Join(t.TempDir(), "earlier-home"))
	d.webDist, d.natsURL, d.env = publisher.web, natsURL, quickDispatchStop
	d.socket, d.port = ownPort(t)
	d.base = fmt.Sprintf("http://127.0.0.1:%d", d.port)
	if err := os.MkdirAll(d.home, 0o700); err != nil {
		t.Fatalf("create the earlier Dispatch home: %v", err)
	}
	e := &earlierNoticeServer{t: t, d: d, migrated: make(chan error, 1), migration: &syncBuffer{}}
	migrate := d.subcommand("migrate")
	migrate.Stdout, migrate.Stderr = e.migration, e.migration
	if err := migrate.Start(); err != nil {
		t.Fatalf("start the earlier Dispatch's migration: %v", err)
	}
	exited := make(chan struct{})
	go func() {
		e.migrated <- migrate.Wait()
		close(exited)
	}()
	t.Cleanup(func() {
		select {
		case <-exited:
		default:
			_ = migrate.Process.Kill()
			<-exited
		}
	})
	return e
}

func (e *earlierNoticeServer) prepare(project string) {
	t := e.t
	t.Helper()
	select {
	case err := <-e.migrated:
		if err != nil {
			t.Fatalf("migrate the earlier Dispatch database: %v\n%s", err, e.migration.String())
		}
	case <-testwait.Context(t).Done():
		t.Fatalf("the earlier Dispatch's migration did not end:\n%s", e.migration.String())
	}
	conn, err := pgx.Connect(t.Context(), e.d.database)
	if err != nil {
		t.Fatalf("open the earlier Dispatch database: %v", err)
	}
	_, err = conn.Exec(t.Context(), `select setval(pg_get_serial_sequence('events', 'id'), 900000000)`)
	_ = conn.Close(context.Background())
	if err != nil {
		t.Fatalf("move the earlier Dispatch's event IDs away from the current Dispatch's: %v", err)
	}
	settings := testnatsstream.Settings{Environment: environLookup(e.d.env)}
	if _, bounded := t.Deadline(); bounded {
		settings.GiveUp, _ = testwait.Context(t).Deadline()
	}
	if _, err := testnatsstream.Provision([]string{e.d.natsURL}, settings); err != nil {
		t.Fatalf("provision the earlier Dispatch's bus: %v", err)
	}
	readRateLaneAt(t, e.d.natsURL)
	t.Cleanup(func() { e.d.stop() })
	e.d.start()
	sources, foreign := "E"+randomSuffix(t)[:9], "F"+randomSuffix(t)[:9]
	for _, key := range []string{project, sources, foreign} {
		dispatchCall(t, e.d.base, http.MethodPost, "/api/v2/projects", map[string]string{"key": key, "name": "Earlier dependency notices " + key}, nil)
	}
	e.foreignProject = foreign
	e.source = createUnhandedIssue(t, e.d.base, sources, "Vendor library release")
	e.foreignSource = createUnhandedIssue(t, e.d.base, sources, "Partner API change")
	e.waiting = createDispatchIssue(t, e.d.base, "Adopt the vendor release", map[string]any{"project": project, "title": "Adopt the vendor release", "blocked_by": []string{e.source}}, asPerson)
	e.foreignWaiting = createDispatchIssue(t, e.d.base, "Adopt the partner change", map[string]any{"project": foreign, "title": "Adopt the partner change", "blocked_by": []string{e.foreignSource}}, asPerson)
	if e.waiting != project+"-1" {
		t.Fatalf("the earlier Dispatch named the waiting issue %s, want %s-1", e.waiting, project)
	}
	js, err := jetstream.New(testnats.Connect(t, e.d.natsURL))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	stream, err := js.Stream(testwait.Context(t), "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	last := dispatchSubject(foreign+"."+e.foreignWaiting, "issue.created")
	testwait.Eventually(t, "the earlier Dispatch to publish "+last, func() bool {
		_, err := stream.GetLastMsgForSubject(testwait.Context(t), last)
		return err == nil
	})
	stopping := time.Now()
	e.d.stop()
	t.Logf("the earlier Dispatch stopped %s after its interrupt", time.Since(stopping).Round(time.Millisecond))
}

func (e *earlierNoticeServer) change(source string) int64 {
	e.t.Helper()
	setDispatchStatus(e.t, e.d.base, source, "in_progress")
	return storedEventID(e.t, e.d.database, source, "issue.updated")
}

func storedEventID(t *testing.T, database, issue, typ string) int64 {
	t.Helper()
	conn, err := pgx.Connect(t.Context(), database)
	if err != nil {
		t.Fatalf("open the Dispatch database: %v", err)
	}
	defer conn.Close(context.Background())
	var id int64
	if err := conn.QueryRow(t.Context(), `select id from events where issue_key = $1 and type = $2 order by id desc limit 1`, issue, typ).Scan(&id); err != nil {
		t.Fatalf("read the newest %s event of %s: %v", typ, issue, err)
	}
	return id
}

type publishedNotice struct {
	subject       string
	sequence      uint64
	raw           string
	EventID       string `json:"event_id"`
	SourceEventID string `json:"source_event_id"`
	PayloadText   string `json:"payload"`
	Payload       struct {
		ID       int64  `json:"id"`
		IssueKey string `json:"issue_key"`
		Project  string `json:"project"`
		Seq      *int64 `json:"seq"`
		Type     string `json:"type"`
	} `json:"-"`
}

func awaitPublishedNotice(t *testing.T, js jetstream.JetStream, project, issue string, source int64) publishedNotice {
	t.Helper()
	ctx := testwait.Context(t)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	subject := dependencySubject(project, issue)
	var notice publishedNotice
	testwait.Eventually(t, fmt.Sprintf("a dependency notice for %s from event %d on %s", issue, source, subject), func() bool {
		message, err := stream.GetLastMsgForSubject(ctx, subject)
		if err != nil {
			return false
		}
		notice = publishedNotice{subject: subject, sequence: message.Sequence, raw: string(message.Data)}
		if err := json.Unmarshal(message.Data, &notice); err != nil {
			t.Fatalf("decode the dependency notice on %s: %v\n%s", subject, err, message.Data)
		}
		if err := json.Unmarshal([]byte(notice.PayloadText), &notice.Payload); err != nil {
			t.Fatalf("decode the payload of the dependency notice on %s: %v\n%s", subject, err, message.Data)
		}
		return notice.EventID == fmt.Sprintf("dispatch-%d", source)
	})
	if notice.Payload.IssueKey != issue || notice.Payload.Project != project || notice.Payload.Type != report.TaskDependencyChangedEvent {
		t.Fatalf("the dependency notice on %s names %s of %s as %s: %s", subject, notice.Payload.IssueKey, notice.Payload.Project, notice.Payload.Type, notice.raw)
	}
	return notice
}

func (n publishedNotice) republish(t *testing.T, js jetstream.JetStream, strip func(envelope, payload map[string]any)) uint64 {
	t.Helper()
	var envelope, payload map[string]any
	if err := json.Unmarshal([]byte(n.raw), &envelope); err != nil {
		t.Fatalf("decode the notice on %s: %v", n.subject, err)
	}
	if err := json.Unmarshal([]byte(n.PayloadText), &payload); err != nil {
		t.Fatalf("decode the payload of the notice on %s: %v", n.subject, err)
	}
	strip(envelope, payload)
	text, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	envelope["payload"] = string(text)
	raw, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := replyContext(t)
	defer cancel()
	ack, err := js.Publish(ctx, n.subject, raw)
	if err != nil {
		t.Fatalf("publish the copy on %s: %v", n.subject, err)
	}
	return ack.Sequence
}

func requireNoRefusal(t *testing.T, d *daemon, notice publishedNotice) {
	t.Helper()
	for _, entry := range loggedMessages(t, d.logs.String(), refusedIssueNotificationLine) {
		if entry["subject"] == notice.subject && entry["stream_seq"] == float64(notice.sequence) {
			t.Fatalf("the daemon took the valid dependency notice on %s into invalid-notice recovery: %v", notice.subject, entry)
		}
	}
}

func requireReloadHint(t *testing.T, trace *intakeTrace, issue string, source int64) {
	t.Helper()
	traced := trace.hintsOf(issue, time.Time{})
	want := intake.IssueHint{Issue: issue, Event: source, Kind: report.TaskDependencyChangedEvent, Reload: true}
	matched := 0
	for _, hint := range traced {
		if hint.hint.Event != source {
			continue
		}
		matched++
		if hint.hint != want {
			t.Fatalf("the dependency notice of event %d reached the task queue as %+v, want %+v", source, hint.hint, want)
		}
	}
	if matched == 0 {
		t.Fatalf("the dependency notice of event %d reached the task queue of %s as no reload; the queue took %+v", source, issue, traced)
	}
}

func requireReloadWithoutLookup(t *testing.T, exchanges []recordedExchange, issue string, source int64) {
	t.Helper()
	reloaded := false
	for _, exchange := range exchanges {
		address, err := url.Parse(exchange.path)
		if err != nil {
			t.Fatalf("read the request %s: %v", exchange.path, err)
		}
		if slices.Contains(address.Query()["ids"], strconv.FormatInt(source, 10)) {
			t.Fatalf("the daemon looked up the source event %d with %s %s", source, exchange.method, exchange.path)
		}
		reloaded = reloaded || exchange.method == http.MethodGet && address.Path == "/api/v2/issues/"+issue+"/workflow"
	}
	if !reloaded {
		t.Fatalf("the daemon started %s without reading its workflow after the notice", issue)
	}
}

func listsProjectIssues(path, project string) bool {
	address, err := url.Parse(path)
	return err == nil && address.Path == "/api/v2/issues" && address.Query().Get("project") == project
}

type dispatchAcknowledgements struct {
	mu   sync.Mutex
	seen map[uint64]bool
}

func watchDispatchAcknowledgements(t *testing.T, js jetstream.JetStream, project string) *dispatchAcknowledgements {
	t.Helper()
	acks := &dispatchAcknowledgements{seen: map[uint64]bool{}}
	reader := "legion-go-" + project + "-dispatch"
	subscription, err := js.Conn().Subscribe("$JS.ACK.ENVOY_NOTIFICATIONS."+reader+".>", func(message *nats.Msg) {
		tokens := strings.Split(message.Subject, ".")
		if len(tokens) != 9 || string(message.Data) != "+ACK" {
			return
		}
		sequence, err := strconv.ParseUint(tokens[5], 10, 64)
		if err != nil {
			return
		}
		acks.mu.Lock()
		acks.seen[sequence] = true
		acks.mu.Unlock()
	})
	if err != nil {
		t.Fatalf("watch the acknowledgements of %s: %v", reader, err)
	}
	t.Cleanup(func() { _ = subscription.Unsubscribe() })
	if err := js.Conn().FlushWithContext(testwait.Context(t)); err != nil {
		t.Fatalf("watch the acknowledgements of %s: %v", reader, err)
	}
	return acks
}

func (a *dispatchAcknowledgements) await(t *testing.T, sequence uint64, what string) {
	t.Helper()
	testwait.Eventually(t, fmt.Sprintf("the daemon to acknowledge %s (stream message %d)", what, sequence), func() bool {
		a.mu.Lock()
		defer a.mu.Unlock()
		return a.seen[sequence]
	})
}
