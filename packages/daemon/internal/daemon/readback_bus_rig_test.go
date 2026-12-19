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
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelifecycle"
)

// busRig is one whole daemon (run, through startDaemonLogging) on the package's test bus against
// a fake Dispatch (liveProof's liveDispatch), for the tests of the read-back of each Dispatch
// event by its id before the daemon applies it and of the rule of who approved. A test seeds its
// roots through the store, boots, waits for the seeds the boot queued, and then publishes Dispatch
// envelopes as Dispatch's outbox publishes them, each under `dispatch-<id>`: an event the fake
// stores under that id first (store), or one it does not (a forgery). It reads what each delivery
// left from the store, the fake's record of what the daemon read and wrote, and the daemon's own
// JSON log (logs).
//
// A test asserts that a delivery left nothing only once the consumer has finished handling it:
// once the Dispatch consumer's acknowledgement floor is at or past the delivery's stream sequence
// (handled), which also moves past a message the consumer terminates, so it says the handling
// ended and not how. A log line a delivery writes on commit is read after that floor too, since
// the commit makes the processed_events row visible before its hooks write the line.
type busRig struct {
	liveProof
	rt    *fake.Runtime
	built *built
	// logs is the daemon's own log, JSON at info.
	logs *syncBuffer
	// nextID is the last Dispatch event id the rig gave out: each event of the fake has an id of
	// its own, global as Dispatch's are (events.id bigserial), and never the issue's sequence.
	nextID int64
}

// newBusRig readies the daemon's configuration over the package's broker, with the fake Dispatch
// answering its parked listing, for the test to seed and then boot.
func newBusRig(t *testing.T) *busRig {
	t.Helper()
	proof := newLiveProofOn(t, workflowNATS(t))
	proof.board.parkedListing = true
	rt := fake.NewRuntime()
	// The runtime provisions each claim's workspace itself, so a launch reaches the fake without
	// the daemon cloning acme/widgets, which does not exist.
	rt.InPod = true
	return &busRig{liveProof: proof, rt: rt, built: &built{}, logs: &syncBuffer{}, nextID: 7000}
}

// key is issue n of the run's own project.
func (r *busRig) key(n int) string {
	return r.cfg.Project + "-" + strconv.Itoa(n)
}

// boot starts the daemon over the seeded store, writing its own log to logs. tune sets only
// this boot's overrides, as liveIssueProof.boot does.
func (r *busRig) boot(tune ...func(*overrides)) {
	r.t.Helper()
	o := r.bootOverrides()
	for _, change := range tune {
		change(&o)
	}
	r.d = startDaemonLogging(r.t, r.cfg, o, slog.New(slog.NewJSONHandler(r.logs, nil)))
}

// bootOverrides is the bus rig's runtime and integrations, also used by a test that calls run
// directly to stop it before it serves.
func (r *busRig) bootOverrides() overrides {
	r.t.Helper()
	o := fakeRuntime(r.rt, r.built)
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = admissionIssuesGitHub(r.t)
	return o
}

// restart stops the daemon and boots it again on the same configuration and store, with a fresh
// runtime, as the package's other second boots do (personHandoverRig.restart): the durable
// consumer hands the new daemon every event published while none ran, and the boot's catch-up
// reads each root it holds again.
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

// busArchitect is a root's architect as its agent holds it: the root, the session its
// registration named and the capability secret the registration returned.
type busArchitect struct {
	root, session, secret string
}

// architectClaim records the claim of key's architect as a launch a previous daemon began and
// never recorded, which the boot relaunches (registerArchitect then brings it to ready). It is
// seeded before the boot, as admission_issues_live_test.go seeds its architects.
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

// registerArchitect brings key's relaunched architect claim to ready, as its pane's shim and its
// agent do: it waits for the launch, dials the worker stream with the launch's boot token,
// registers the session and reports it ready.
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

// registerGate is the architect's register_gate call with body, under a grant minted for it now,
// as its `legion` tool mints one per operation: the status, and the refusal's code ("" for a 200).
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

// seed runs body in one transaction against the daemon's own database.
func (r *busRig) seed(what string, body func(ctx context.Context, tx pgx.Tx) error) {
	r.t.Helper()
	if err := store.Transact(context.Background(), r.st.Pool(), body); err != nil {
		r.t.Fatalf("seed %s: %v", what, err)
	}
}

// rootAt is key as the record holds a root of its own tree in phase at, last observed at
// Dispatch's sequence 1.
func (r *busRig) rootAt(key string, at phase.Phase) record.Issue {
	return record.Issue{Key: key, Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, Tree: key, Project: r.cfg.Project,
		Title: key, Phase: at, Generation: 1, Status: "in_progress", DispatchStatus: "in_progress", Rank: "A1", LastDispatchSeq: 1, HandedOver: true}
}

// seedRoot records issue standing at its phase (seedIssueAt, which writes the copy of that phase
// with its wait on a person in one statement, as issues_awaiting_shape holds them), with gates, in
// a tree whose lifecycle the workflow holds, and shows it on the board at its status.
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

// gatedRoot records key at admitted with its spec step closed at version of artifact, which the
// fake shows at that version with no review (showDraft): the gate seed that the boot queues reads
// it and changes nothing.
func (r *busRig) gatedRoot(key, artifact string, version int) {
	r.t.Helper()
	r.showDraft(artifact, version)
	r.seedRoot(r.rootAt(key, phase.Admitted), record.DesignGate{Step: record.DesignStepSpec, ArtifactID: artifact, LatestVersion: version})
}

// showDraft shows artifact at its latest version latest with no review, as Dispatch answers GET
// /api/v1/artifacts/{id} for a document nobody has reviewed.
func (r *busRig) showDraft(artifact string, latest int) {
	r.board.approvals.showBody(artifact, fmt.Sprintf(`{"approval":{"state":"draft","latest_version":%d}}`, latest))
}

// outboxCount is how many rows of kind the outbox holds for key.
func (r *busRig) outboxCount(key string, kind record.OutboxKind) int {
	r.t.Helper()
	var n int
	if err := r.st.Pool().QueryRow(context.Background(), "select count(*) from outbox where issue = $1 and kind = $2", key, string(kind)).Scan(&n); err != nil {
		r.t.Fatalf("count the %s rows of %s: %v", kind, key, err)
	}
	return n
}

// waitSeeded waits until the outbox holds no row of kind for any of keys: the seeds that their
// registration and the boot queued have run.
func (r *busRig) waitSeeded(kind record.OutboxKind, keys ...string) {
	r.t.Helper()
	for _, key := range keys {
		testwait.Eventually(r.t, fmt.Sprintf("the %s rows of %s to run", kind, key), func() bool { return r.outboxCount(key, kind) == 0 })
	}
}

// busEvent is one Dispatch event as Dispatch's feed stores it: its global id, its issue, its
// type, its sequence on the issue, its actor and its payload.
type busEvent struct {
	ID      int64
	Key     string
	Type    string
	Seq     int64
	Actor   map[string]any
	Payload map[string]any
	At      time.Time
}

// raw is the event as GET /api/v1/issues/{key}/events answers it, and as the envelope's payload
// carries it.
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

// with is the event with payload's keys set over its own: nil deletes a key.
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

// event is a new event of key under an id of its own.
func (r *busRig) event(key, typ string, seq int64, actor map[string]any, payload map[string]any) busEvent {
	r.nextID++
	return busEvent{ID: r.nextID, Key: key, Type: typ, Seq: seq, Actor: actor, Payload: payload, At: time.Now().UTC().Truncate(time.Microsecond)}
}

// freshID is an id no event of the fake has.
func (r *busRig) freshID() int64 {
	r.nextID++
	return r.nextID
}

// store has the fake store e under its id, for the read-back of its envelope to find.
func (r *busRig) store(e busEvent) {
	r.board.storeEvent(e.Key, e.ID, e.raw())
}

// storeNext has the fake store, under its id, the event build makes of key at the issue's next
// sequence (liveDispatch.storeAtNext), after every event of key already stored or appended, the
// daemon's own status writes among them, and answers that event.
func (r *busRig) storeNext(key string, build func(seq int64) busEvent) busEvent {
	var e busEvent
	r.board.storeAtNext(key, func(seq int64) (int64, json.RawMessage) {
		e = build(seq)
		return e.ID, e.raw()
	})
	return e
}

// dispatchSubject is the subject Dispatch's outbox publishes an event of type typ of key on.
func dispatchSubject(key, typ string) string {
	return "notifications.dispatch.issue." + key + "." + typ
}

// dispatchEnvelope is the Envoy envelope Dispatch's outbox publishes on subject for event, under
// event id `dispatch-<id>` (packages/envoy/internal/dispatch/outbox/publisher.go).
func dispatchEnvelope(subject string, id int64, event json.RawMessage) map[string]any {
	eventID := fmt.Sprintf("dispatch-%d", id)
	return map[string]any{
		"event_id": eventID, "source": "dispatch", "source_event_id": strconv.FormatInt(id, 10), "topic": subject, "dedupe_key": eventID,
		"issued_at": time.Now().UnixMilli(), "payload_summary": subject, "payload": string(event), "trace_id": eventID,
	}
}

// publish puts delivered's envelope on its issue's subject under its own id, and answers the
// stream sequence the message took.
func (r *busRig) publish(delivered busEvent) uint64 {
	r.t.Helper()
	subject := dispatchSubject(delivered.Key, delivered.Type)
	return r.publishEnvelope(subject, dispatchEnvelope(subject, delivered.ID, delivered.raw()))
}

// publishOn puts delivered's envelope on subject under id, whatever delivered's own id and issue.
func (r *busRig) publishOn(subject string, id int64, delivered busEvent) uint64 {
	r.t.Helper()
	return r.publishEnvelope(subject, dispatchEnvelope(subject, id, delivered.raw()))
}

// projectUpdate derives a project event from Dispatch's captured global-log answer. Only the
// run's project, event id and project sequence change; the event still names no issue.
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

// publishProjectUpdate publishes on Dispatch's project subject, with the envelope's own id.
func (r *busRig) publishProjectUpdate(id int64, event json.RawMessage) uint64 {
	r.t.Helper()
	subject := projectCueSubject(r)
	return r.publishEnvelope(subject, dispatchEnvelope(subject, id, event))
}

// projectCueSubject is the subject Dispatch publishes the rig's project's update on.
func projectCueSubject(r *busRig) string {
	return "notifications.dispatch.project." + r.cfg.Project + ".project.updated"
}

// publishForeign publishes on the foreign issue's canonical subject, including its project.
func (r *busRig) publishForeign(event busEvent) uint64 {
	r.t.Helper()
	subject := foreignCueSubject(event)
	return r.publishEnvelope(subject, dispatchEnvelope(subject, event.ID, event.raw()))
}

// foreignCueSubject is the canonical subject of a foreign issue's event, including its project.
func foreignCueSubject(event busEvent) string {
	return "notifications.dispatch.issue." + claim.ProjectOfKey(event.Key) + "." + event.Key + "." + event.Type
}

// busRigPublishes numbers the bus rig's publishes, each a republish of its own
// (testnats.LaneRepublish).
var busRigPublishes atomic.Uint64

// publishEnvelope puts envelope on subject, as a message the lane's rule takes as Dispatch's that
// the stream stores however often one envelope is published (testnats.LaneRepublish), and answers
// its stream sequence.
func (r *busRig) publishEnvelope(subject string, envelope map[string]any) uint64 {
	r.t.Helper()
	raw, err := json.Marshal(envelope)
	if err != nil {
		r.t.Fatalf("encode the envelope on %s: %v", subject, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ack, err := r.js.PublishMsg(ctx, testnats.LaneRepublish(subject, raw, busRigPublishes.Add(1)))
	if err != nil {
		r.t.Fatalf("publish on %s: %v", subject, err)
	}
	return ack.Sequence
}

// handled waits until the daemon's Dispatch consumer has finished the delivery of the stream's
// message seq (dispatchHandled).
func (r *busRig) handled(seq uint64) {
	r.t.Helper()
	dispatchHandled(r.t, r.js, r.cfg.Project, seq)
}

// dispatchHandled waits until the Dispatch consumer of project's daemon has finished the delivery
// of the notification stream's message seq: its acknowledgement floor is at or past it
// (hold_release_test.go reads the same floor). An acknowledged message and a terminated one both
// move it. Each poll is one request of the consumer's info, the one stream.Consumer makes, whose
// answer CachedInfo holds.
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

// processed says whether the daemon recorded Dispatch's event id as applied.
func (r *busRig) processed(id int64) bool {
	r.t.Helper()
	return r.processedAs("dispatch", intake.DispatchEventID(id))
}

// waitProcessed waits for the processed_events row of Dispatch's event id.
func (r *busRig) waitProcessed(id int64) {
	r.t.Helper()
	testwait.Eventually(r.t, fmt.Sprintf("the processed_events row of dispatch-%d", id), func() bool { return r.processed(id) })
}

// waitProcessedAs waits for a processed marker, including a project-scoped rank marker.
func (r *busRig) waitProcessedAs(source, id string) {
	r.t.Helper()
	testwait.Eventually(r.t, "the processed_events row of "+id, func() bool { return r.processedAs(source, id) })
}

// rankState reads the daemon's persisted decision and its invalidation, not a seeded substitute
// for the rank reader's in-memory watch.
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

// applied publishes delivered, waits for its processed_events row and then for its delivery's
// floor: a delivery that applies.
func (r *busRig) applied(delivered busEvent) {
	r.t.Helper()
	seq := r.publish(delivered)
	r.waitProcessed(delivered.ID)
	r.handled(seq)
}

// gate is key's spec step as the store holds it.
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

// recorded is key as the store holds it.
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

// rootAsk is the mirror row of ask of key.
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

// handoverPending says whether key has a person's handover queued and not yet delivered.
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

// lines is every line of the daemon's log whose message is msg and which holds each of fields,
// compared as the JSON log writes them (a number as a float64, a string as itself).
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

// notStoredLines is every line of the read-back's drop (intake.DispatchEventNotStoredLine) that
// names the delivery on subject of event id `dispatch-<id>`.
func (r *busRig) notStoredLines(subject string, id int64) []map[string]any {
	return r.lines(intake.DispatchEventNotStoredLine, map[string]any{"subject": subject, "event_id": fmt.Sprintf("dispatch-%d", id)})
}

// assertOneNotStoredWarning fails the test unless the daemon logged exactly one line of the
// read-back's drop for the delivery on subject of `dispatch-<id>`, at WARN, naming both.
func (r *busRig) assertOneNotStoredWarning(subject string, id int64) {
	r.t.Helper()
	got := r.notStoredLines(subject, id)
	if len(got) != 1 || got[0]["level"] != "WARN" {
		r.t.Fatalf("lines %q naming subject %s and event_id dispatch-%d = %v, want exactly one at WARN", intake.DispatchEventNotStoredLine, subject, id, got)
	}
}

// The makers of the reviews these tests store, each with Dispatch's actor of the event and of its
// payload: a person at the browser, the same person through a session of theirs (Dispatch writes
// `act`), a session, an App, and nobody (`{}`).
var (
	busPerson        = map[string]any{"kind": "user", "id": "smoke", "proven": true}
	busPersonSession = map[string]any{"kind": "user", "id": "smoke", "act": map[string]any{"session": "00000000-0000-7000-8000-000000000002"}}
	busSession       = map[string]any{"kind": "session", "id": "00000000-0000-7000-8000-000000000001"}
	busApp           = map[string]any{"kind": "github_app", "id": "legion-implement"}
	busNobody        = map[string]any{}
)

// actorName is actor as the daemon's lines name one (dispatch.Actor.Name): `<kind>:<id>`, or ""
// for an actor that names nobody.
func actorName(actor map[string]any) string {
	kind, _ := actor["kind"].(string)
	id, _ := actor["id"].(string)
	if kind == "" && id == "" {
		return ""
	}
	return kind + ":" + id
}

// reviewPayload is the payload Dispatch writes on artifact.approved or artifact.changes_requested of
// version of artifact by actor: of kind `person`, no carry (`carries_version` null), and no
// reason. A row sets or deletes a key with busEvent.with.
func reviewPayload(artifact string, version int, actor map[string]any) map[string]any {
	return map[string]any{"artifact_id": artifact, "version": version, "actor": actor, "kind": "person", "carries_version": nil,
		"reason": nil, "name": "spec.md", "ask_id": nil}
}

// approval is a new artifact.approved of version of artifact on key at seq by actor.
func (r *busRig) approval(key, artifact string, version int, seq int64, actor map[string]any) busEvent {
	return r.event(key, "artifact.approved", seq, actor, reviewPayload(artifact, version, actor))
}

// version is a new artifact.version of artifact on key at seq, reaching version.
func (r *busRig) version(key, artifact string, version int, seq int64) busEvent {
	return r.event(key, "artifact.version", seq, busSession, map[string]any{"artifact_id": artifact, "version": map[string]any{"number": version}, "name": "spec.md"})
}

// issueUpdated is a new issue.updated of key at seq, at status, as Dispatch writes it for a root
// handed to Legion with no parent.
func (r *busRig) issueUpdated(key, status string, seq int64) busEvent {
	return r.event(key, "issue.updated", seq, busPerson, map[string]any{
		"key": key, "status": status, "title": key, "rank": "A1", "labels": []string{"legion"}, "parent": nil,
		"resolved_repo": liveRepo, "changed": []string{"status"}, "last_seq": seq, "blocked_by": []string{}, "claim": nil,
	})
}

// waitingOnAsk records key waiting on the person's answer of its question ask: the root at
// awaiting_person on the ask since sequence 1, and the ask's mirror row a question of the root's
// tree, open and with the person.
func (r *busRig) waitingOnAsk(key, ask string) {
	r.t.Helper()
	root := r.rootAt(key, phase.AwaitingPerson)
	root.Awaiting = &record.Awaiting{Ask: ask, Since: record.EventMark{Seq: 1}}
	r.seedRoot(root)
	r.openQuestion(key, ask, 1)
}

// openQuestion mirrors an open question of key's tree, with the person since seq.
func (r *busRig) openQuestion(key, ask string, seq int64) {
	r.t.Helper()
	r.seed("the ask "+ask+" of "+key, func(ctx context.Context, tx pgx.Tx) error {
		return r.records.PutRootAsk(ctx, tx, record.RootAsk{Issue: key, Ask: ask, Kind: record.AskQuestion, Open: true, Seq: seq,
			WaitingOn: "human", WaitingOnSeq: seq, ByTree: true})
	})
}

// askAnswered is a new ask.answered of key's question ask at seq by actor.
func (r *busRig) askAnswered(key, ask string, seq int64, actor map[string]any) busEvent {
	return r.event(key, "ask.answered", seq, actor, map[string]any{"id": ask, "issue_key": key, "kind": "question", "state": "answered",
		"question": "Which region goes first?", "answer": map[string]any{"id": "b2", "text": "East first.", "selected": []string{}}})
}

// gateShown is a step as a failure names it: open or closed, its latest version, and the version
// it holds approved and by which event's sequence.
func gateShown(gate record.DesignGate) string {
	approved := "none"
	if gate.ApprovedVersion != nil {
		approved = fmt.Sprintf("%d (seq %d)", *gate.ApprovedVersion, gate.ApprovedMark.Seq)
	}
	return fmt.Sprintf("open=%t latest=%d approved=%s", record.GateOpen(gate), gate.LatestVersion, approved)
}

// waitShown is a root's wait as a failure names it: its phase, and whether and by what its wait
// was answered.
func waitShown(root record.Issue) string {
	if root.Awaiting == nil {
		return fmt.Sprintf("phase=%s, no wait", root.Phase)
	}
	return fmt.Sprintf("phase=%s, waiting on ask %q answered=%t by %q", root.Phase, root.Awaiting.Ask, root.Awaiting.AnsweredAt != nil, root.Awaiting.AnsweredBy)
}

// issueInStore is key as the daemon's store at dsn holds it, nil where it holds none: a read of a
// test whose daemon runs over a store it did not open.
func issueInStore(t *testing.T, dsn, key string) *record.Issue {
	t.Helper()
	ctx := context.Background()
	st, err := store.Open(ctx, dsn)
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
