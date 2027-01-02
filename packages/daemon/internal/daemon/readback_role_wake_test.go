package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/dispatchwire/report"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const (
	readbackEarlierEarlier = "earlier client x earlier listener"
	readbackEarlierCurrent = "earlier client x current listener"
	readbackCurrentCurrent = "current client x current listener"
	readbackWakeSubject    = "notifications.legion.wake"
	readbackQuiet          = 4 * time.Second
)

func TestReadbackRoleWakeStoppedRoleStaysUnclaimedEarlierClientEarlierListener(t *testing.T) {
	t.Parallel()
	readbackStoppedRoleStaysUnclaimed(t, readbackEarlierEarlier)
}

func TestReadbackRoleWakeLiveRoleFirstInputIsItsMessageEarlierClientEarlierListener(t *testing.T) {
	t.Parallel()
	readbackLiveRoleFirstInputIsItsMessage(t, readbackEarlierEarlier)
}

func TestReadbackRoleWakeUnretainedOfferSuppliesNoInputEarlierClientEarlierListener(t *testing.T) {
	t.Parallel()
	readbackUnretainedOfferSuppliesNoInput(t, readbackEarlierEarlier)
}

func TestReadbackRoleWakeStoppedRoleStaysUnclaimedEarlierClientCurrentListener(t *testing.T) {
	t.Parallel()
	readbackStoppedRoleStaysUnclaimed(t, readbackEarlierCurrent)
}

func TestReadbackRoleWakeLiveRoleFirstInputIsItsMessageEarlierClientCurrentListener(t *testing.T) {
	t.Parallel()
	readbackLiveRoleFirstInputIsItsMessage(t, readbackEarlierCurrent)
}

func TestReadbackRoleWakeUnretainedOfferSuppliesNoInputEarlierClientCurrentListener(t *testing.T) {
	t.Parallel()
	readbackUnretainedOfferSuppliesNoInput(t, readbackEarlierCurrent)
}

func TestReadbackRoleWakeStoppedRoleStaysUnclaimedCurrentClientCurrentListener(t *testing.T) {
	t.Parallel()
	readbackStoppedRoleStaysUnclaimed(t, readbackCurrentCurrent)
}

func TestReadbackRoleWakeLiveRoleFirstInputIsItsMessageCurrentClientCurrentListener(t *testing.T) {
	t.Parallel()
	readbackLiveRoleFirstInputIsItsMessage(t, readbackCurrentCurrent)
}

func TestReadbackRoleWakeUnretainedOfferSuppliesNoInputCurrentClientCurrentListener(t *testing.T) {
	t.Parallel()
	readbackUnretainedOfferSuppliesNoInput(t, readbackCurrentCurrent)
}

func TestReadbackRoleWakeEarlierWakeOmitsTheRetentionFlagForBoth202And404EarlierClientEarlierListener(t *testing.T) {
	t.Parallel()
	kept, unkept := readbackEarlierListenerWakes(t)
	for _, offer := range []*readbackOffer{kept, unkept} {
		if flag, named := offer.report["kept"]; named {
			t.Errorf("The earlier wake omits the retention flag for both 202 and 404: the earlier listener's wake for the %d offer names kept=%s: %s",
				offer.published.Status, flag, offer.wake.data)
		}
	}
}

func TestReadbackRoleWakeEarlierWakeNamesTheRetentionFlagOnlyOnAKept202EarlierClientEarlierListener(t *testing.T) {
	t.Parallel()
	kept, unkept := readbackEarlierListenerWakes(t)
	if flag := string(kept.report["kept"]); flag != "true" {
		t.Errorf("The earlier wake names the retention flag only on a kept 202; its 404 omits it: the wake for the kept 202 names kept=%q, want true: %s",
			flag, kept.wake.data)
	}
	if flag, named := unkept.report["kept"]; named {
		t.Errorf("The earlier wake names the retention flag only on a kept 202; its 404 omits it: the wake for the 404 names kept=%s: %s",
			flag, unkept.wake.data)
	}
}

func readbackStoppedRoleStaysUnclaimed(t *testing.T, pairing string) {
	w := newReadbackRoleWakeRig(t, pairing)
	w.cancelTester()
	offer := w.offer("stopped", true)
	w.requireKept(offer)
	w.requireRetainedWake(offer)
	w.finishWork()
	if testwait.Holds(readbackQuiet, testwait.Poll, func() bool { return w.testerStarted() != "" }) {
		t.Fatalf("The stopped role stays unclaimed and has no launch: after the retained offer %s and the work it waited on, %s", offer.message, w.testerStarted())
	}
	if status, body := w.roleHolder(); status != http.StatusNotFound {
		t.Fatalf("The stopped role stays unclaimed and has no launch: the %s answers %d %s for %s, want 404 (no holder)", w.pairing.listener.kind, status, body, w.tester)
	}
	if kept := w.keptCopies(); len(kept) == 0 {
		t.Fatalf("the retained offer %s to the stopped role %s left no kept copy on the bus", offer.message, w.tester)
	}
	t.Logf("%s: the stopped role %s stayed unclaimed with no launch, its message kept: %s", pairing, w.tester, w.keptCopies())
}

func readbackLiveRoleFirstInputIsItsMessage(t *testing.T, pairing string) {
	w := newReadbackRoleWakeRig(t, pairing)
	inputs := w.watchInputs()
	offer := w.offer("live", true)
	w.requireKept(offer)
	w.requireRetainedWake(offer)
	if why := w.testerStarted(); why != "" {
		t.Fatalf("the retained offer %s started the tester before its task was ready: %s", offer.message, why)
	}
	w.finishWork()
	tester, start := takePlanTask(w.r, w.client, "test", claim.RoleTester)
	spawn := lastLaunch(t, w.r.rt, tester.token)
	held := w.r.d.claim(tester.token)
	if tester.token != w.tester || spawn.Claim != w.tester || spawn.Role != claim.RoleTester || held.Session != tester.session {
		t.Fatalf("the launch of the live role is %s (role %s) with claim session %s, session %s, want %s as tester on its own session",
			spawn.Claim, spawn.Role, held.Session, tester.session, w.tester)
	}
	t.Logf("%s: the fake runtime started %s as %s on session %s (attempt %s, launch %d, delivery %s)",
		pairing, spawn.Claim, spawn.Role, tester.session, start.Run, start.Launch, start.BindingID)
	registerEnvoySession(t, w.listener, tester)
	if !testwait.Holds(30*time.Second, testwait.Poll, func() bool { return len(inputs.taken(w.tester)) > 1 }) {
		t.Fatalf("The live role receives its original message as its first input: the session %s took no input after its launch prompt within 30s: %s",
			tester.session, inputs)
	}
	quiet := time.NewTimer(readbackQuiet)
	<-quiet.C
	taken := inputs.taken(w.tester)
	t.Logf("%s: every input to a session, in order, as the tester's shim connection took the daemon's prompts and its Envoy delivery subject %s<session> took Envoy's: %s",
		pairing, idleRigDeliverSubjectPrefix, inputs)
	launch := taken[0]
	if launch.kind != readbackDaemonPrompt || launch.delivery != start.BindingID || launch.session != tester.session {
		t.Fatalf("The live role receives its original message as its first input: the first input the tester took is %s, want its launch prompt %s on %s",
			launch, start.BindingID, tester.session)
	}
	first := taken[1]
	needles := append([]string{offer.message, offer.marker, offer.eventID, first.envelope.EventID, first.envelope.Summary}, offer.copies...)
	spec, err := json.Marshal(spawn)
	if err != nil {
		t.Fatal(err)
	}
	for _, needle := range needles {
		if needle != "" && strings.Contains(launch.message, needle) {
			t.Fatalf("The live role receives its original message as its first input: the launch prompt %s carries %q, a copy or notice of the message",
				launch, needle)
		}
		if needle != "" && strings.Contains(string(spec), needle) {
			t.Fatalf("The live role receives its original message as its first input: the launch of %s carries %q, a copy or notice of the message: %s",
				tester.session, needle, spec)
		}
	}
	const launchIsNoDelivery = "the launch prompt is not a delivery of the message: it starts the session, as the daemon's launch of the tester's task, and carries neither the message, its first line, its summary nor its publish or bus event ID"
	if first.kind != readbackEnvoyDelivery || first.session != tester.session || first.envelope.Payload != offer.message {
		t.Fatalf("The live role receives its original message as its first input: the first input %s took after its launch prompt is %s, want the Envoy delivery of the published message %q byte for byte, with no daemon notice, summary or other delivery before it; %s",
			tester.session, first, offer.message, launchIsNoDelivery)
	}
	for _, later := range taken[2:] {
		if strings.Contains(later.message+later.envelope.Payload+later.envelope.Summary, offer.marker) {
			t.Fatalf("The live role receives its original message as its first input: after its first input %s took %s, a second copy or notice of the message",
				tester.session, later)
		}
	}
	t.Logf("%s: the first input %s took after its launch prompt is the Envoy delivery %s of the published message, byte-equal to it; %s",
		pairing, tester.session, first.envelope.EventID, launchIsNoDelivery)
}

func readbackUnretainedOfferSuppliesNoInput(t *testing.T, pairing string) {
	w := newReadbackRoleWakeRig(t, pairing)
	offer := w.offer("unretained", false)
	if offer.published.Status != http.StatusNotFound {
		t.Fatalf("A 404 supplies no retained input: the unretained offer %s answered %d, want 404: %s", offer.message, offer.published.Status, offer.published.raw)
	}
	if kept := w.keptCopies(); len(kept) != 0 {
		t.Fatalf("A 404 supplies no retained input: the unretained offer %s left kept copies %s", offer.message, kept)
	}
	w.awaitWakeAcked(offer)
	if testwait.Holds(readbackQuiet, testwait.Poll, func() bool { return w.testerStarted() != "" }) {
		t.Fatalf("A 404 supplies no retained input: the unretained offer %s started the tester: %s", offer.message, w.testerStarted())
	}
	w.finishWork()
	tester, _ := takePlanTask(w.r, w.client, "test", claim.RoleTester)
	inbox, _ := findingInbox(t, w.listener, w.bus, tester)
	quiet := time.NewTimer(readbackQuiet)
	defer quiet.Stop()
	for {
		select {
		case next := <-inbox:
			if next.text() == offer.message {
				t.Fatalf("A 404 supplies no retained input: the tester's session %s received the unretained message %q (event %s)", tester.session, offer.message, next.EventID)
			}
			t.Logf("%s: the tester's session %s received %q (event %s)", pairing, tester.session, next.text(), next.EventID)
		case <-quiet.C:
			t.Logf("%s: the 404 offer %s supplied no input to the tester's session %s", pairing, offer.message, tester.session)
			return
		}
	}
}

const readbackRoleWakeWork = `:::plan_task{#work role="implementer" merges="false"}
Do the work.
:::
`

type readbackRoleWakeRig struct {
	t        *testing.T
	pairing  readbackPairing
	r        *tasksRig
	client   *dispatch.HTTPClient
	listener *idleRigListener
	bus      *nats.Conn
	js       jetstream.JetStream
	owner    *stepClaimant
	work     *stepClaimant
	start    reportTaskIdentity
	artifact string
	tester   claim.Token
	topic    string
	wakes    uint64
}

func newReadbackRoleWakeRig(t *testing.T, name string) *readbackRoleWakeRig {
	t.Helper()
	pairing := readbackPairings(t, name)
	var listener *idleRigListener
	r, client := newTypedPlanRig(t, func(r *tasksRig) {
		socket, port := heldSocket(t)
		listener = startIdleRigListenerFrom(t, pairing.listener.path, r.cfg.NatsURLs[0], "readback-role-wake", socket, port)
		r.cfg.EnvoyURL = listener.url
	})
	bus, err := nats.Connect(r.cfg.NatsURLs[0])
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(bus.Close)
	js, err := jetstream.New(bus)
	if err != nil {
		t.Fatal(err)
	}
	tester, err := claim.AgentToken(r.project, r.key, claim.Agent(claim.RoleTester))
	if err != nil {
		t.Fatal(err)
	}
	w := &readbackRoleWakeRig{t: t, pairing: pairing, r: r, client: client, listener: listener, bus: bus, js: js,
		owner: r.worker(claim.RoleArchitect), tester: tester, topic: "notifications.role." + string(tester)}
	dependency := "dispatch://" + r.key + "/artifact/plan-md#b-work"
	w.artifact = r.document("plan.md", readbackRoleWakeWork+fmt.Sprintf(`
:::plan_task{#test role="tester" agent="tester" needs=%q attests=%q}
Check the work.
:::
`, dependency, dependency))
	if status, body := r.registerPlan(w.artifact, 1); status != http.StatusOK {
		t.Fatalf("register the plan of the work and its tester: %d %s", status, body)
	}
	approveTypedPlan(r)
	w.work, w.start = takePlanTask(r, client, "work", claim.RoleImplementer)
	t.Logf("%s: %s serves %s at %s; %s offers as %s; the tester's role is %s",
		name, pairing.listener.kind, pairing.listener.revision, listener.url, pairing.client.kind, pairing.client.revision, tester)
	return w
}

func (w *readbackRoleWakeRig) cancelTester() {
	t := w.t
	t.Helper()
	const reason = "The tester's role is stopped before its first message."
	doc := w.r.upload("plan.md", readbackRoleWakeWork, w.r.live(w.artifact).Token)
	status, body := w.r.d.request(http.MethodPost, "/legion/v1/plans/register", api.PlanRegisterRequest{
		GrantID: w.owner.grant(), Issue: w.r.key, ArtifactID: doc.id, Version: doc.version,
		Cancellations: []report.PlanTaskCancellation{{Task: "test", Reason: reason}},
	}, false)
	if status != http.StatusOK {
		t.Fatalf("stop the tester with plan version %d: %d %s", doc.version, status, body)
	}
	if slot := typedPlanSlot(t, readTypedPlan(t, w.client, w.r.key), "test"); !slot.Cancelled {
		t.Fatalf("Dispatch holds the tester's slot %+v after its cancellation, want it cancelled", slot)
	}
}

func (w *readbackRoleWakeRig) finishWork() {
	t := w.t
	t.Helper()
	head := w.r.repo.Commit(t, claim.IssueBranch(w.r.key), map[string]string{"work.txt": "work\n"}, "Do the work")
	submitTypedPlanReport(t, w.client, w.work, w.start, report.Facts{Summary: "Did the work.", Commit: head, Body: "{}"})
	w.work.endTurn()
}

type readbackOffer struct {
	name      string
	marker    string
	message   string
	published readbackPublished
	eventID   string
	copies    []string
	wake      readbackStored
	envelope  readbackEnvelope
	report    map[string]json.RawMessage
}

type readbackStored struct {
	subject string
	seq     uint64
	data    []byte
}

func (s readbackStored) String() string {
	return fmt.Sprintf("%s#%d %s", s.subject, s.seq, s.data)
}

type readbackEnvelope struct {
	EventID   string `json:"event_id"`
	Source    string `json:"source"`
	Topic     string `json:"topic"`
	DedupeKey string `json:"dedupe_key"`
	Summary   string `json:"payload_summary"`
	Payload   string `json:"payload"`
}

func (e readbackEnvelope) text() string {
	if e.Payload != "" {
		return e.Payload
	}
	return e.Summary
}

func (w *readbackRoleWakeRig) offer(name string, keep bool) *readbackOffer {
	t := w.t
	t.Helper()
	readbackRevisionChecked(t, w.pairing.client, "the "+name+" offer")
	readbackRevisionChecked(t, w.pairing.listener, "the "+name+" offer")
	marker := "READBACK-" + strings.ToUpper(name) + "-" + w.r.key
	offer := &readbackOffer{name: name, marker: marker, message: marker + "\nThe original " + name + " message to " + string(w.tester) + "."}
	offer.published = readbackPublish(t, w.pairing.client, w.listener.url, w.topic, offer.message,
		"readback-"+name+"-"+w.r.key, w.owner.session, keep)
	t.Logf("%s: the %s offer of %q to %s (keep %t): publish response %s", w.pairing.name, name, offer.message, w.topic, keep, offer.published.raw)
	offer.wake, offer.envelope, offer.report = w.awaitWake(name)
	t.Logf("%s: the %s offer's raw wake: %s", w.pairing.name, name, offer.wake)
	t.Logf("%s: the %s offer's bus envelopes for %s: %s", w.pairing.name, name, w.tester, w.roleCopies())
	return offer
}

func (w *readbackRoleWakeRig) awaitWake(offer string) (readbackStored, readbackEnvelope, map[string]json.RawMessage) {
	w.t.Helper()
	return readbackAwaitWake(w.t, w.js, string(w.tester), &w.wakes, offer)
}

func readbackAwaitWake(t *testing.T, js jetstream.JetStream, role string, after *uint64, offer string) (readbackStored, readbackEnvelope, map[string]json.RawMessage) {
	t.Helper()
	var found readbackStored
	var envelope readbackEnvelope
	var payload map[string]json.RawMessage
	testwait.Eventually(t, "the raw wake of the "+offer+" offer to "+role, func() bool {
		for _, stored := range readbackStream(t, js, readbackWakeSubject) {
			if stored.seq <= *after {
				continue
			}
			var candidate readbackEnvelope
			var fields map[string]json.RawMessage
			if json.Unmarshal(stored.data, &candidate) != nil || json.Unmarshal([]byte(candidate.Payload), &fields) != nil {
				continue
			}
			var named string
			if json.Unmarshal(fields["role"], &named) == nil && named == role {
				found, envelope, payload = stored, candidate, fields
				*after = stored.seq
				return true
			}
		}
		return false
	})
	return found, envelope, payload
}

func (w *readbackRoleWakeRig) requireKept(offer *readbackOffer) {
	t := w.t
	t.Helper()
	var body struct {
		Kept *bool `json:"kept"`
	}
	if offer.published.Status != http.StatusAccepted || json.Unmarshal([]byte(offer.published.Body), &body) != nil || body.Kept == nil || !*body.Kept {
		t.Fatalf("the retained %s offer %s answered %d %s, want 202 with kept true", offer.name, offer.message, offer.published.Status, offer.published.Body)
	}
	var envelopes []string
	for _, stored := range w.roleCopies() {
		var envelope readbackEnvelope
		if json.Unmarshal(stored.data, &envelope) == nil && envelope.text() == offer.message {
			envelopes = append(envelopes, envelope.EventID)
		}
	}
	var answer readbackEnvelope
	_ = json.Unmarshal([]byte(offer.published.Body), &answer)
	if len(envelopes) == 0 {
		t.Fatalf("the retained %s offer %s left no bus envelope for %s: %s", offer.name, offer.message, w.tester, w.roleCopies())
	}
	offer.eventID, offer.copies = answer.EventID, envelopes
	t.Logf("%s: the %s offer's publish ID is %s and its bus envelope IDs are %v; equality is not required", w.pairing.name, offer.name, answer.EventID, envelopes)
}

func (w *readbackRoleWakeRig) requireRetainedWake(offer *readbackOffer) {
	t := w.t
	t.Helper()
	var kind string
	if err := json.Unmarshal(offer.report["kind"], &kind); err != nil || kind != "role_message" || offer.envelope.Source != "envoy" {
		t.Fatalf("the raw wake of the %s offer is kind %q from %q, want a role_message from envoy: %s", offer.name, kind, offer.envelope.Source, offer.wake)
	}
	for field := range offer.report {
		if strings.Contains(field, "event") || strings.Contains(field, "issue") {
			t.Fatalf("A retained role wake reloads current facts without a Dispatch issue event ID: the wake of the %s offer names %s: %s", offer.name, field, offer.wake)
		}
	}
	w.awaitWakeAcked(offer)
}

func (w *readbackRoleWakeRig) awaitWakeAcked(offer *readbackOffer) {
	t := w.t
	t.Helper()
	testwait.Eventually(t, "the daemon's acknowledgement of the "+offer.name+" offer's wake", func() bool {
		return wakeAcked(testwait.Context(t), w.js, w.r.cfg.Project, offer.wake.seq)
	})
}

func (w *readbackRoleWakeRig) testerStarted() string {
	t := w.t
	t.Helper()
	for _, call := range w.r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && (call.Spec.Claim == w.tester || call.Spec.Role == claim.RoleTester) {
			return fmt.Sprintf("the daemon launched %s as %s (%s)", call.Spec.Claim, call.Spec.Role, call.Method)
		}
	}
	held, found, err := w.r.st.ReadClaim(t.Context(), w.tester)
	if err != nil {
		t.Fatalf("read the claim of %s: %v", w.tester, err)
	}
	if found {
		return fmt.Sprintf("the daemon holds the claim %s in state %s", held.Token, held.State)
	}
	var starts int
	if err := w.r.st.Pool().QueryRow(t.Context(), `select count(*) from outbox where kind = 'supervise' and payload->>'op' = 'start'
		and issue = $1 and payload->>'role' = $2`, w.r.key, string(claim.RoleTester)).Scan(&starts); err != nil {
		t.Fatalf("count the tester's supervise starts: %v", err)
	}
	if starts != 0 {
		return fmt.Sprintf("the outbox holds %d supervise start rows for the tester", starts)
	}
	return ""
}

func (w *readbackRoleWakeRig) roleHolder() (int, string) {
	t := w.t
	t.Helper()
	request, err := http.NewRequestWithContext(t.Context(), http.MethodGet, w.listener.url+"/v1/roles/"+string(w.tester), nil)
	if err != nil {
		t.Fatal(err)
	}
	return w.listener.answer(request)
}

func (w *readbackRoleWakeRig) roleCopies() []readbackStored {
	w.t.Helper()
	var copies []readbackStored
	for _, stored := range readbackStream(w.t, w.js, "notifications.>") {
		if stored.subject != readbackWakeSubject && !strings.HasSuffix(stored.subject, ".wake") && strings.Contains(stored.subject, string(w.tester)) {
			copies = append(copies, stored)
		}
	}
	return copies
}

func (w *readbackRoleWakeRig) keptCopies() []readbackStored {
	w.t.Helper()
	return slices.DeleteFunc(w.roleCopies(), func(stored readbackStored) bool {
		return !strings.HasPrefix(stored.subject, "notifications.envoy.kept.")
	})
}

func readbackStream(t *testing.T, js jetstream.JetStream, filter string) []readbackStored {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 30*time.Second)
	defer cancel()
	stream, err := js.Stream(ctx, "ENVOY_NOTIFICATIONS")
	if err != nil {
		t.Fatalf("open the notification stream: %v", err)
	}
	info, err := stream.Info(ctx, jetstream.WithSubjectFilter(filter))
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	var want uint64
	for _, count := range info.State.Subjects {
		want += count
	}
	if want == 0 {
		return nil
	}
	consumer, err := stream.OrderedConsumer(ctx, jetstream.OrderedConsumerConfig{
		FilterSubjects: []string{filter}, DeliverPolicy: jetstream.DeliverAllPolicy, InactiveThreshold: 30 * time.Second,
	})
	if err != nil {
		t.Fatalf("read %s: %v", filter, err)
	}
	var stored []readbackStored
	for uint64(len(stored)) < want {
		batch, err := consumer.Fetch(int(want)-len(stored), jetstream.FetchMaxWait(5*time.Second))
		if err != nil {
			t.Fatalf("fetch %s: %v", filter, err)
		}
		got := 0
		for msg := range batch.Messages() {
			got++
			meta, err := msg.Metadata()
			if err != nil {
				t.Fatalf("read a stored message's metadata: %v", err)
			}
			stored = append(stored, readbackStored{subject: msg.Subject(), seq: meta.Sequence.Stream, data: append([]byte(nil), msg.Data()...)})
		}
		if got == 0 {
			break
		}
	}
	return stored
}

func readbackEarlierListenerWakes(t *testing.T) (*readbackOffer, *readbackOffer) {
	t.Helper()
	pairing := readbackPairings(t, readbackEarlierEarlier)
	natsURL := workflowNATS(t)
	socket, port := heldSocket(t)
	listener := startIdleRigListenerFrom(t, pairing.listener.path, natsURL, "readback-role-wake-flag", socket, port)
	js := workflowJetStream(t, natsURL)
	var after uint64
	offers := make([]*readbackOffer, 0, 2)
	for _, given := range []struct {
		name  string
		agent claim.Agent
		keep  bool
		want  int
	}{
		{"kept", claim.Agent(claim.RoleTester), true, http.StatusAccepted},
		{"unkept", claim.Agent(claim.RoleReviewer), false, http.StatusNotFound},
	} {
		role, err := claim.AgentToken("rb", "RB-1", given.agent)
		if err != nil {
			t.Fatal(err)
		}
		readbackRevisionChecked(t, pairing.client, "the "+given.name+" offer")
		readbackRevisionChecked(t, pairing.listener, "the "+given.name+" offer")
		offer := &readbackOffer{name: given.name, message: "READBACK-FLAG-" + strings.ToUpper(given.name)}
		offer.published = readbackPublish(t, pairing.client, listener.url, "notifications.role."+string(role), offer.message,
			"readback-flag-"+given.name, "readback-flag-owner", given.keep)
		if offer.published.Status != given.want {
			t.Fatalf("the %s offer to %s answered %d, want %d: %s", given.name, role, offer.published.Status, given.want, offer.published.raw)
		}
		offer.wake, offer.envelope, offer.report = readbackAwaitWake(t, js, string(role), &after, given.name)
		t.Logf("%s: the %s offer to %s: publish response %s; raw wake %s", pairing.name, given.name, role, offer.published.raw, offer.wake)
		offers = append(offers, offer)
	}
	return offers[0], offers[1]
}

const (
	readbackDaemonPrompt  = "daemon prompt"
	readbackEnvoyDelivery = "Envoy delivery"
	readbackEnvoyProbe    = "Envoy probe"
)

type readbackInput struct {
	at       time.Time
	kind     string
	token    claim.Token
	session  string
	delivery string
	message  string
	envelope readbackEnvelope
	headers  nats.Header
}

func (i readbackInput) String() string {
	at := i.at.Format(time.RFC3339Nano)
	if i.kind == readbackDaemonPrompt {
		return fmt.Sprintf("%s %s to %s at %s: %q", i.kind, i.delivery, i.session, at, i.message)
	}
	return fmt.Sprintf("%s %s to %s at %s (headers %v): payload %q, summary %q%s", i.kind, i.envelope.EventID, i.session, at, i.headers,
		i.envelope.Payload, i.envelope.Summary, i.message)
}

type readbackInputs struct {
	mu       sync.Mutex
	sessions map[string]claim.Token
	seen     []readbackInput
}

func (i *readbackInputs) String() string {
	i.mu.Lock()
	defer i.mu.Unlock()
	lines := make([]string, 0, len(i.seen))
	for n, input := range i.seen {
		lines = append(lines, fmt.Sprintf("\n  %d. %s", n+1, input))
	}
	return strings.Join(lines, "")
}

func (i *readbackInputs) taken(token claim.Token) []readbackInput {
	i.mu.Lock()
	defer i.mu.Unlock()
	var taken []readbackInput
	for _, input := range i.seen {
		if input.kind != readbackEnvoyProbe && i.sessions[input.session] == token {
			taken = append(taken, input)
		}
	}
	return taken
}

func (w *readbackRoleWakeRig) watchInputs() *readbackInputs {
	t := w.t
	t.Helper()
	inputs := &readbackInputs{sessions: map[string]claim.Token{}}
	tap := func(c *stepClaimant, prompt shimwire.Prompt) {
		inputs.mu.Lock()
		defer inputs.mu.Unlock()
		inputs.sessions[c.session] = c.token
		inputs.seen = append(inputs.seen, readbackInput{at: time.Now(), kind: readbackDaemonPrompt, token: c.token, session: c.session,
			delivery: prompt.DeliveryID, message: prompt.Message})
	}
	w.r.promptTap.Store(&tap)
	sub, err := w.bus.Subscribe(idleRigDeliverSubjectPrefix+">", func(msg *nats.Msg) {
		input := readbackInput{at: time.Now(), kind: readbackEnvoyDelivery, session: strings.TrimPrefix(msg.Subject, idleRigDeliverSubjectPrefix), headers: msg.Header}
		if msg.Header.Get(idleRigProbeHeader) == "1" {
			input.kind = readbackEnvoyProbe
		} else if err := json.Unmarshal(msg.Data, &input.envelope); err != nil {
			input.message = fmt.Sprintf(", undecodable %q: %v", msg.Data, err)
		}
		inputs.mu.Lock()
		token, known := inputs.sessions[input.session]
		input.token = token
		inputs.seen = append(inputs.seen, input)
		inputs.mu.Unlock()
		if known {
			_ = msg.Respond([]byte(idleRigRelayDone))
		}
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = sub.Unsubscribe()
		w.r.promptTap.Store(nil)
	})
	if err := w.bus.Flush(); err != nil {
		t.Fatal(err)
	}
	return inputs
}
