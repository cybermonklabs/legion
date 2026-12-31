package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime/fake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
	"github.com/cybermonklabs/legion/packages/daemon/internal/treelifecycle"
)

type busRig struct {
	liveProof
	rt     *fake.Runtime
	built  *built
	logs   *syncBuffer
	nextID int64
}

func newBusRig(t *testing.T) *busRig {
	t.Helper()
	return newBusRigOn(newLiveProofOn(t, workflowNATS(t)))
}

func newBusRigOn(proof liveProof) *busRig {
	proof.board.parkedListing = true
	rt := fake.NewRuntime()
	rt.InPod = true
	return &busRig{liveProof: proof, rt: rt, built: &built{}, logs: &syncBuffer{}, nextID: 7000}
}

func (r *busRig) key(n int) string {
	return r.cfg.Project + "-" + strconv.Itoa(n)
}

func (r *busRig) boot(tune ...func(*overrides)) {
	r.t.Helper()
	o := r.bootOverrides()
	for _, change := range tune {
		change(&o)
	}
	r.d = startDaemonLogging(r.t, r.cfg, o, slog.New(slog.NewJSONHandler(r.logs, nil)))
}

func (r *busRig) bootOverrides() overrides {
	r.t.Helper()
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(r.t)
	return o
}

func (r *busRig) restart(between func()) {
	r.t.Helper()
	r.d.stop()
	if between != nil {
		between()
	}
	rebindHeldPorts(r.t, &r.cfg)
	r.rt, r.built = fake.NewRuntime(), &built{}
	r.rt.InPod = true
	r.boot()
}

type busArchitect struct {
	root, session, secret string
}

func (r *busRig) architectClaim(key string) {
	r.t.Helper()
	token, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		r.t.Fatal(err)
	}
	if _, err := r.st.AdmitClaim(context.Background(), supervise.Claim{
		Token: token, Project: r.project, Tree: key, Issue: key, Role: claim.RoleArchitect,
		Generation: 1, State: supervise.StateLaunching, BootTokenHash: supervise.HashBootToken("interrupted-" + randomSuffix(r.t)),
	}); err != nil {
		r.t.Fatalf("record the architect's unfinished launch on %s: %v", key, err)
	}
	writePrompt(r.t, r.cfg, token)
}

func (r *busRig) registerArchitect(key string) busArchitect {
	t := r.t
	t.Helper()
	token, err := claim.NewToken(r.project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	testwait.Eventually(t, "the launch of "+string(token), func() bool {
		return slices.ContainsFunc(r.rt.Calls(), func(call fake.Call) bool {
			return (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Claim == token
		})
	})
	launch := lastLaunch(t, r.rt, token)
	dialShim(t, r.built.address, launch.BootToken)
	session := "ses_" + strings.ToLower(strings.ReplaceAll(key, "-", "_"))
	status, body := r.d.request(http.MethodPost, "/legion/v1/claims/register", claim.RegisterRequest{
		BootToken: launch.BootToken, SessionID: session, OmpSessionFile: "/sessions/" + session + ".jsonl",
		AgentID: session, PluginContract: api.DaemonAPIVersion(),
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s = %d %s, want 200", token, status, body)
	}
	var registered claim.RegisterResponse
	if err := json.Unmarshal(body, &registered); err != nil {
		t.Fatalf("decode the registration of %s: %v", token, err)
	}
	if status, body := r.d.request(http.MethodPost, "/legion/v1/claims/ready", claim.ReadyRequest{
		ClaimToken: token, SessionID: session, Secret: registered.Secret, Generation: launch.Generation,
	}, false); status != http.StatusNoContent {
		t.Fatalf("ready %s = %d %s, want 204", token, status, body)
	}
	return busArchitect{root: key, session: session, secret: registered.Secret}
}

func (r *busRig) registerGate(t *testing.T, architect busArchitect, body map[string]any) (int, string) {
	t.Helper()
	status, answer := r.d.request(http.MethodPost, "/legion/v1/grants",
		api.GrantRequest{SessionID: architect.session, Secret: architect.secret, Tree: architect.root, Issue: architect.root}, false)
	if status != http.StatusOK {
		t.Fatalf("the architect's grant on %s = %d %s, want 200", architect.root, status, answer)
	}
	var granted api.GrantResponse
	if err := json.Unmarshal(answer, &granted); err != nil {
		t.Fatalf("decode the grant: %v", err)
	}
	call := maps.Clone(body)
	call["grantId"], call["issue"] = granted.GrantID, architect.root
	status, answer = r.d.request(http.MethodPost, "/legion/v1/gates/register", call, false)
	if status == http.StatusOK {
		return status, ""
	}
	var failure api.Failure
	if err := json.Unmarshal(answer, &failure); err != nil {
		t.Fatalf("decode register_gate's refusal %s: %v", answer, err)
	}
	return status, failure.Code
}

func (r *busRig) seed(what string, body func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), body); err != nil {
		r.t.Fatalf("seed %s: %v", what, err)
	}
}

func (r *busRig) rootAt(key string, at phase.Phase) record.Issue {
	return record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: key, Project: r.cfg.Project,
		Title: key, Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A1", LastDispatchSeq: 1, HandedOver: true}
}

func (r *busRig) seedRoot(issue record.Issue, gates ...record.DesignGate) {
	r.t.Helper()
	r.board.show(issue.Key, issue.Status)
	r.seed("the root "+issue.Key, func(ctx context.Context, tx pgx.Tx) error {
		if _, err := seedIssueAt(ctx, tx, r.records, issue, issue.Phase); err != nil {
			return err
		}
		for _, gate := range gates {
			gate.Issue = issue.Key
			if err := r.records.PutGate(ctx, tx, gate); err != nil {
				return err
			}
		}
		return nil
	})
	if _, err := r.st.OpenTreeLifecycle(context.Background(), r.project, issue.Key, treelifecycle.AuthorityWorkflow); err != nil {
		r.t.Fatalf("open the lifecycle of %s: %v", issue.Key, err)
	}
}

func (r *busRig) gatedRoot(key, artifact string, version int) {
	r.t.Helper()
	r.showDraft(artifact, version)
	r.seedRoot(r.rootAt(key, phase.Admitted), record.DesignGate{Step: record.DesignStepSpec, ArtifactID: artifact, LatestVersion: version})
}

func (r *busRig) serveStoredHistory(keys ...string) {
	r.t.Helper()
	for _, key := range keys {
		r.board.feed(key, r.recorded(key).LastDispatchSeq)
	}
}

func (r *busRig) showDraft(artifact string, latest int) {
	r.board.approvals.showBody(artifact, fmt.Sprintf(`{"approval":{"state":"draft","latest_version":%d}}`, latest))
}

func (r *busRig) outboxCount(key string, kind record.OutboxKind) int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = $2", key, string(kind)).Scan(&n); err != nil {
		r.t.Fatalf("count the %s rows of %s: %v", kind, key, err)
	}
	return n
}

func (r *busRig) waitSeeded(kind record.OutboxKind, keys ...string) {
	r.t.Helper()
	for _, key := range keys {
		testwait.Eventually(r.t, fmt.Sprintf("the %s rows of %s to run", kind, key), func() bool { return r.outboxCount(key, kind) == 0 })
	}
}

type busEvent struct {
	ID      int64
	Key     string
	Type    string
	Seq     int64
	Actor   map[string]any
	Payload map[string]any
	At      time.Time
}

func (e busEvent) raw() json.RawMessage {
	project := e.Key[:max(strings.LastIndex(e.Key, "-"), 0)]
	raw, err := json.Marshal(map[string]any{
		"id": e.ID, "issue_key": e.Key, "artifact_id": nil, "project": project, "seq": e.Seq, "type": e.Type,
		"actor": e.Actor, "notify": true, "created_at": e.At.Format(time.RFC3339Nano), "payload": e.Payload, "quiet": false,
	})
	if err != nil {
		panic(err)
	}
	return raw
}

func (e busEvent) with(payload map[string]any) busEvent {
	e.Payload = maps.Clone(e.Payload)
	for key, value := range payload {
		if value == nil {
			delete(e.Payload, key)
			continue
		}
		e.Payload[key] = value
	}
	return e
}

func (r *busRig) event(key, typ string, seq int64, actor map[string]any, payload map[string]any) busEvent {
	r.nextID++
	return busEvent{ID: r.nextID, Key: key, Type: typ, Seq: seq, Actor: actor, Payload: payload, At: time.Now().UTC().Truncate(time.Microsecond)}
}

func (r *busRig) freshID() int64 {
	r.nextID++
	return r.nextID
}

func (r *busRig) store(e busEvent) {
	r.board.storeEvent(e.Key, e.ID, e.raw())
}

func (r *busRig) storeNext(key string, build func(seq int64) busEvent) busEvent {
	var e busEvent
	r.board.storeAtNext(key, func(seq int64) (int64, json.RawMessage) {
		e = build(seq)
		return e.ID, e.raw()
	})
	return e
}

func dispatchSubject(key, typ string) string {
	return "notifications.dispatch.issue." + key + "." + typ
}

func dispatchEnvelope(subject string, id int64, event json.RawMessage) map[string]any {
	eventID := fmt.Sprintf("dispatch-%d", id)
	return map[string]any{
		"event_id": eventID, "source": "dispatch", "source_event_id": strconv.FormatInt(id, 10), "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": string(event), "trace_id": eventID,
	}
}

func (r *busRig) publish(delivered busEvent) uint64 {
	r.t.Helper()
	subject := dispatchSubject(delivered.Key, delivered.Type)
	return r.publishEnvelope(subject, dispatchEnvelope(subject, delivered.ID, delivered.raw()))
}

func (r *busRig) publishOn(subject string, id int64, delivered busEvent) uint64 {
	r.t.Helper()
	return r.publishEnvelope(subject, dispatchEnvelope(subject, id, delivered.raw()))
}

func (r *busRig) projectUpdate(id, seq int64) json.RawMessage {
	r.t.Helper()
	data, err := os.ReadFile(filepath.Join("..", "intake", "testdata", "dispatch-readback", "project-updated.log.json"))
	if err != nil {
		r.t.Fatal(err)
	}
	var page []map[string]any
	if err := json.Unmarshal(data, &page); err != nil || len(page) != 1 {
		r.t.Fatalf("read the captured project update: %v, %d events", err, len(page))
	}
	event := page[0]
	event["id"], event["seq"], event["project"] = id, seq, r.cfg.Project
	event["payload"].(map[string]any)["key"] = r.cfg.Project
	raw, err := json.Marshal(event)
	if err != nil {
		r.t.Fatal(err)
	}
	return raw
}

func (r *busRig) publishProjectUpdate(id int64, event json.RawMessage) uint64 {
	r.t.Helper()
	subject := projectCueSubject(r)
	return r.publishEnvelope(subject, dispatchEnvelope(subject, id, event))
}

func projectCueSubject(r *busRig) string {
	return "notifications.dispatch.project." + r.cfg.Project + ".project.updated"
}

func (r *busRig) publishForeign(event busEvent) uint64 {
	r.t.Helper()
	subject := foreignCueSubject(event)
	return r.publishEnvelope(subject, dispatchEnvelope(subject, event.ID, event.raw()))
}

func foreignCueSubject(event busEvent) string {
	return "notifications.dispatch.issue." + claim.ProjectOfKey(event.Key) + "." + event.Key + "." + event.Type
}

func (r *busRig) publishEnvelope(subject string, envelope map[string]any) uint64 {
	r.t.Helper()
	raw, err := json.Marshal(envelope)
	if err != nil {
		r.t.Fatalf("encode the envelope on %s: %v", subject, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ack, err := r.js.Publish(ctx, subject, raw)
	if err != nil {
		r.t.Fatalf("publish on %s: %v", subject, err)
	}
	return ack.Sequence
}

func (r *busRig) handled(seq uint64) {
	r.t.Helper()
	dispatchHandled(r.t, r.js, r.cfg.Project, seq)
}

func dispatchHandled(t *testing.T, js jetstream.JetStream, project string, seq uint64) {
	t.Helper()
	ctx := testwait.Context(t)
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	name := "legion-go-" + project + "-dispatch"
	testwait.Eventually(t, fmt.Sprintf("the acknowledgement floor of %s to reach stream message %d", name, seq), func() bool {
		consumer, err := stream.Consumer(ctx, name)
		return err == nil && consumer.CachedInfo().AckFloor.Stream >= seq
	})
}

func (r *busRig) processed(id int64) bool {
	r.t.Helper()
	return r.processedAs("dispatch", intake.DispatchEventID(id))
}

func (r *busRig) waitProcessed(id int64) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the processed_events row of dispatch-%d", id), func() bool { return r.processed(id) })
}

func (r *busRig) waitProcessedAs(source, id string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the processed_events row of "+id, func() bool { return r.processedAs(source, id) })
}

func (r *busRig) rankState() record.RankState {
	r.t.Helper()
	state, err := store.ReadOnly(r.t.Context(), r.st.Pool(), "read the rank decision", func(ctx context.Context, tx pgx.Tx) (record.RankState, error) {
		return r.records.RankState(ctx, tx, r.cfg.Project)
	})
	if err != nil {
		r.t.Fatal(err)
	}
	return state
}

func (r *busRig) applied(delivered busEvent) {
	r.t.Helper()
	seq := r.publish(delivered)
	r.waitProcessed(delivered.ID)
	r.handled(seq)
}

func (r *busRig) gate(key string) record.DesignGate {
	r.t.Helper()
	var gate *record.DesignGate
	r.seed("a read of the gates of "+key, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := r.records.GatesOf(ctx, tx, key)
		gate = record.SpecGate(gates)
		return err
	})
	if gate == nil {
		r.t.Fatalf("%s holds no spec step", key)
	}
	return *gate
}

func (r *busRig) recorded(key string) record.Issue {
	r.t.Helper()
	var issue *record.Issue
	r.seed("a read of "+key, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = r.records.Issue(ctx, tx, key)
		return err
	})
	if issue == nil {
		r.t.Fatalf("the store holds no record of %s", key)
	}
	return *issue
}

func (r *busRig) rootAsk(key, ask string) record.RootAsk {
	r.t.Helper()
	var row *record.RootAsk
	r.seed("a read of the ask "+ask+" of "+key, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		row, err = r.records.RootAsk(ctx, tx, key, ask)
		return err
	})
	if row == nil {
		r.t.Fatalf("the store holds no mirror row of %s's ask %s", key, ask)
	}
	return *row
}

func (r *busRig) handoverPending(key string) bool {
	r.t.Helper()
	var pending bool
	r.seed("a read of the handover of "+key, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		pending, err = r.records.PersonHandoverPending(ctx, tx, key)
		return err
	})
	return pending
}

func (r *busRig) lines(msg string, fields map[string]any) []map[string]any {
	r.t.Helper()
	return slices.DeleteFunc(loggedMessages(r.t, r.logs.String(), msg), func(line map[string]any) bool {
		if line["msg"] != msg {
			return true
		}
		for key, want := range fields {
			if fmt.Sprint(line[key]) != fmt.Sprint(want) {
				return true
			}
		}
		return false
	})
}

func (r *busRig) notStoredLines(subject string, id int64) []map[string]any {
	return r.lines(intake.DispatchEventNotStoredLine, map[string]any{"subject": subject, "event_id": fmt.Sprintf("dispatch-%d", id)})
}

func (r *busRig) assertOneNotStoredWarning(subject string, id int64) {
	r.t.Helper()
	got := r.notStoredLines(subject, id)
	if len(got) != 1 || got[0]["level"] != "WARN" {
		r.t.Fatalf("lines %q naming subject %s and event_id dispatch-%d = %v, want exactly one at WARN", intake.DispatchEventNotStoredLine, subject, id, got)
	}
}

var (
	busPerson        = map[string]any{"kind": "user", "id": "smoke", "proven": true}
	busPersonSession = map[string]any{"kind": "user", "id": "smoke", "act": map[string]any{"session": "00000000-0000-7000-8000-000000000002"}}
	busSession       = map[string]any{"kind": "session", "id": "00000000-0000-7000-8000-000000000001"}
	busApp           = map[string]any{"kind": "github_app", "id": "legion-implement"}
	busNobody        = map[string]any{}
)

func actorName(actor map[string]any) string {
	kind, _ := actor["kind"].(string)
	id, _ := actor["id"].(string)
	if kind == "" && id == "" {
		return ""
	}
	return kind + ":" + id
}

func reviewPayload(artifact string, version int, actor map[string]any) map[string]any {
	return map[string]any{"artifact_id": artifact, "version": version, "actor": actor, "kind": "person", "carries_version": nil,
		"reason": nil, "name": "spec.md", "ask_id": nil}
}

func (r *busRig) approval(key, artifact string, version int, seq int64, actor map[string]any) busEvent {
	return r.event(key, "artifact.approved", seq, actor, reviewPayload(artifact, version, actor))
}

func (r *busRig) version(key, artifact string, version int, seq int64) busEvent {
	return r.event(key, "artifact.version", seq, busSession, map[string]any{"artifact_id": artifact, "version": map[string]any{"number": version}, "name": "spec.md"})
}

func (r *busRig) issueUpdated(key, status string, seq int64) busEvent {
	return r.event(key, "issue.updated", seq, busPerson, map[string]any{
		"key": key, "status": status, "title": key, "rank": "A1", "labels": []string{"legion"}, "parent": nil,
		"resolved_repo": liveRepo, "changed": []string{"status"}, "last_seq": seq, "blocked_by": []string{}, "claim": nil,
	})
}

func (r *busRig) waitingOnAsk(key, ask string) {
	r.t.Helper()
	root := r.rootAt(key, phase.AwaitingPerson)
	root.Awaiting = &record.Awaiting{Ask: ask, Since: record.EventMark{Seq: 1}}
	r.seedRoot(root)
	r.openQuestion(key, ask, 1)
}

func (r *busRig) openQuestion(key, ask string, seq int64) {
	r.t.Helper()
	r.seed("the ask "+ask+" of "+key, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutRootAsk(ctx, tx, record.RootAsk{Issue: key, Ask: ask, Kind: record.AskQuestion, Open: true, Seq: seq,
			WaitingOn: "human", WaitingOnSeq: seq, ByTree: true})
	})
}

func (r *busRig) askAnswered(key, ask string, seq int64, actor map[string]any) busEvent {
	return r.event(key, "ask.answered", seq, actor, map[string]any{"id": ask, "issue_key": key, "kind": "question", "state": "answered",
		"question": "Which region goes first?", "answer": map[string]any{"id": "b2", "text": "East first.", "selected": []string{}}})
}

func gateShown(gate record.DesignGate) string {
	approved := "none"
	if gate.ApprovedVersion != nil {
		approved = fmt.Sprintf("%d (seq %d)", *gate.ApprovedVersion, gate.ApprovedMark.Seq)
	}
	return fmt.Sprintf("open=%t latest=%d approved=%s", record.GateOpen(gate), gate.LatestVersion, approved)
}

func waitShown(root record.Issue) string {
	if root.Awaiting == nil {
		return fmt.Sprintf("phase=%s, no wait", root.Phase)
	}
	return fmt.Sprintf("phase=%s, waiting on ask %q answered=%t by %q", root.Phase, root.Awaiting.Ask, root.Awaiting.AnsweredAt != nil, root.Awaiting.AnsweredBy)
}

func issueInStore(t *testing.T, dsn, key string) *record.Issue {
	t.Helper()
	ctx := context.Background()
	st, err := testpg.OpenStore(ctx, dsn)
	if err != nil {
		t.Fatalf("open the daemon's store: %v", err)
	}
	defer st.Close()
	var issue *record.Issue
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		var err error
		issue, err = record.NewStore().Issue(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatalf("read %s: %v", key, err)
	}
	return issue
}
