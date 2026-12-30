//go:build multiprocess && testhooks

package main

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/reearth/ygo/crdt"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/bus/bustest"
	"github.com/sjawhar/envoy/internal/dispatch/auth"
	"github.com/sjawhar/envoy/internal/dispatch/docs/docstest"
	"github.com/sjawhar/envoy/internal/dispatch/docs/roombus"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc/pmdoctest/crafted"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/testnatscallout"
	"github.com/sjawhar/envoy/testnatsstream"
)

const (
	forgeryDispatch = "system:serviceaccount:dispatch:dispatch"
	forgeryListener = "system:serviceaccount:example-ns:example-listener"
	forgeryMachine  = "example-hub"
)

type forgeryHub struct {
	*testnatscallout.Hub
	admin                        *natsgo.Conn
	js                           natsgo.JetStreamContext
	interest                     natsgo.KeyValue
	dispatchToken, listenerToken string
}

type deliverForgery func(t *testing.T, subject, key string, body []byte)

type forgedForm struct {
	name string
	wire func(t *testing.T, subject string, body []byte) []byte
}

type forgery struct {
	hub      forgeryHub
	pair     *dispatchPair
	listener *natsgo.Conn
	rooms    *envoybus.Rooms
	project  string
}

// The processes run without the Postgres room channels and without the reread, and B drops the head
// signals while a relay is under test, because each would bring over an edit whose relay a forgery
// had spoiled.
func TestTheListenersNATSUserChangesNoRoom(t *testing.T) {
	t.Parallel()
	dispatchSlots.reserve(t, 2)
	hub := startForgeryHub(t)
	pair := &dispatchPair{database: storetest.Open(t), nats: hub.URL(), proxies: map[*dispatchProcess]*testnats.Proxy{}}
	start := func() *dispatchProcess {
		return startDispatchProcessWith(t, pair.databaseURL(t), dispatchOptions{
			NATSURL: hub.URL(), SkipProvision: true, SigningKey: multiprocessSigningKey, SettleDelay: time.Hour,
			Env: map[string]string{
				bus.ServiceTokenFileEnvVar:           hub.dispatchToken,
				"DISPATCH_TEST_ROOM_REREAD":          "off",
				"DISPATCH_TEST_ROOM_DROP_LEGACY":     strings.Join(legacyRoomStateChannels, ","),
				"DISPATCH_TEST_ROOM_QUERY_DEADLINE":  clock.DeadlineAt(testwait.GiveUpAt(t)).String(),
				"DISPATCH_TEST_STORE_DELIVERY_LIMIT": testwait.UntilGiveUp(t).String(),
			},
		})
	}
	pair.a, pair.b = start(), start()
	pair.a.waitHealthy(t)
	pair.b.waitHealthy(t)

	rooms, err := envoybus.ConnectRooms(t.Name()+"/dispatch", []string{hub.URL()}, func(string) (string, bool) { return "", false },
		natscred.Credential{ServiceTokenFile: hub.dispatchToken, ServiceTokenFileSet: true},
		auth.SingleSigningKey(multiprocessSigningKey).Derive(roomKeysInfo))
	if err != nil {
		t.Fatalf("connect to the room bus as Dispatch's user: %v", err)
	}
	t.Cleanup(func() { _ = rooms.Close() })
	asker := roombus.New(roombus.Over(rooms), "asker", roombus.Options{})
	for _, process := range []*dispatchProcess{pair.a, pair.b} {
		id := roleProcessID(t, process)
		testwait.Eventually(t, "process "+pair.name(process)+" to answer on the room bus", func() bool { return asker.Probe(t.Context(), id) == nil })
	}

	listener, err := bus.Dial(t.Name()+"/listener", []string{hub.URL()}, tokenEnvironment(hub.listenerToken))
	if err != nil {
		t.Fatalf("connect as the listener's user: %v", err)
	}
	t.Cleanup(listener.Close)
	project := uniqueProjectKey(t, "FORG")
	pair.a.createProject(t, project, "Forged room messages")
	f := forgery{hub: hub, pair: pair, listener: listener, rooms: rooms, project: project}

	forms := []forgedForm{
		{"with no seal", func(_ *testing.T, _ string, body []byte) []byte { return body }},
		{"sealed under another key", sealerUnder(t, "a signing key that no Dispatch process holds")},
	}
	for _, route := range []struct {
		name    string
		deliver deliverForgery
	}{
		{"a direct get", f.byDirectGet},
		{"a push consumer", f.byPushConsumer},
		{"a push consumer under the room's own subject", f.byRenamedPushConsumer},
	} {
		for _, form := range forms {
			t.Run("a relay "+form.name+" delivered by "+route.name, func(t *testing.T) {
				f.requireForgedRelayChangesNothing(t, route.deliver, form)
			})
		}
		t.Run("a query delivered by "+route.name, func(t *testing.T) {
			f.requireForgedQueryChangesNothing(t, route.deliver, forms)
		})
	}
	t.Run("a relay that the listener's user captures and sends again", func(t *testing.T) {
		f.requireListenersReplayChangesNothing(t)
	})
}

type relayTrial struct {
	forgery
	room    rotationRoom
	alice   *docstest.Peer
	subject string
	relays  <-chan []byte
}

func (f forgery) openRelayTrial(t *testing.T) relayTrial {
	t.Helper()
	room := openRotationRoom(t, f.pair, f.project, f.pair.a)
	alice := f.pair.b.openEditorAs(t, "alice", room.artifactID, markdown(room.bob))
	relayAlone := roomsOnTheBusAlone
	relayAlone.DropReceived = []string{string(roombus.KindSignal)}
	setProcessRoomFaults(t, f.pair.b, relayAlone)
	t.Cleanup(func() { setProcessRoomFaults(t, f.pair.b, roomsOnTheBusAlone) })
	return relayTrial{forgery: f, room: room, alice: alice,
		subject: roomSubject(t, room.artifactID, roombus.KindRelay), relays: f.hearRelays(t, room.artifactID)}
}

var roomsOnTheBusAlone = processRoomFaults{DropLegacy: legacyRoomStateChannels, RereadOff: true}

func (r relayTrial) relayOf(t *testing.T, text string) ([]byte, roombus.Relay) {
	t.Helper()
	r.room.typed(t, "bob", r.room.bob, r.alice, text)
	for {
		plain := testwait.Receive(t, "the relay of bob's edit"+text, r.relays)
		if carriesText(plain, text) {
			return plain, decodeRoomMessage[roombus.Relay](t, plain)
		}
	}
}

func (r relayTrial) requireNextEditFollows(t *testing.T, before roombus.Relay, text string) {
	t.Helper()
	_, after := r.relayOf(t, text)
	if after.Generation != before.Generation || after.First != before.Head+1 {
		t.Errorf("bob's edit%s is stored from version %d of generation %d, want version %d of generation %d: the listener's message was stored",
			text, after.First, after.Generation, before.Head+1, before.Generation)
	}
	if read := r.pair.b.roomCounters(t, r.room.artifactID).NotifiedHead; read >= int64(after.Head) {
		t.Errorf("B read the store through version %d to take in bob's edit%s, want it taken from its relay: the listener's message moved the room's cursor", read, text)
	}
	requireProcessRoomsEqual(t, r.room.artifactID, r.pair.a, r.pair.b)
}

func (f forgery) requireForgedRelayChangesNothing(t *testing.T, deliver deliverForgery, form forgedForm) {
	t.Helper()
	const known, forged, later = " Known to the forger.", " FORGED BY THE LISTENER.", " Typed after the forgery."
	trial := f.openRelayTrial(t)
	_, before := trial.relayOf(t, known)

	body := encodeRoomMessage(t, roombus.Relay{
		Sender: "forger", Generation: before.Generation, First: before.Head + 1, Head: before.Head + 1,
		Updates: [][]byte{forgedUpdate(t, trial.alice, forged)},
	})
	drops := f.roomDrops(t, roombus.KindRelay)
	deliver(t, trial.subject, "relay", form.wire(t, trial.subject, body))
	f.awaitOutcome(t, roombus.KindRelay, drops, "the forged relay to change alice's text", func() bool {
		return strings.Contains(markdown(trial.alice), forged)
	})
	for login, editor := range map[string]*docstest.Peer{"alice": trial.alice, "bob": trial.room.bob} {
		if text := markdown(editor); strings.Contains(text, forged) {
			t.Errorf("the forged relay changed the room's text: %s's browser shows %q", login, text)
		}
	}
	if t.Failed() {
		return
	}

	trial.requireNextEditFollows(t, before, later)
	setProcessRoomFaults(t, f.pair.b, roomsOnTheBusAlone)
	trial.room.requireShared(t, f.pair.b, "pear", "after the forged relay")
	requireProcessRoomsEqual(t, trial.room.artifactID, f.pair.a, f.pair.b)
}

func (f forgery) requireListenersReplayChangesNothing(t *testing.T) {
	t.Helper()
	const captured, later = " Captured by the listener.", " Typed after the listener's replays."
	trial := f.openRelayTrial(t)
	var plain []byte
	var relay roombus.Relay
	var wire []byte
	f.withStreamChangedByListener(t, func(config *natsgo.StreamConfig) {
		config.Subjects = append(slices.Clone(config.Subjects), bus.RoomSubjectPrefix+">")
	}, func() {
		plain, relay = trial.relayOf(t, captured)
		wire = f.lastStoredForListener(t, trial.subject)
	})
	if carriesText(wire, captured) {
		t.Errorf("the relay that the listener's user captured carries the text of bob's edit %q", captured)
	}
	for name, send := range map[string]func(){
		"a direct get":    func() { f.byDirectGet(t, trial.subject, "replay", wire) },
		"a push consumer": func() { f.pushStored(t, trial.subject, trial.subject, wire) },
	} {
		send()
		for opened := false; !opened; {
			opened = bytes.Equal(testwait.Receive(t, "the captured relay, sent again by "+name, trial.relays), plain)
		}
	}
	trial.requireNextEditFollows(t, relay, later)
	for login, editor := range map[string]*docstest.Peer{"alice": trial.alice, "bob": trial.room.bob} {
		text := markdown(editor)
		for _, typed := range []string{captured, later} {
			if count := strings.Count(text, typed); count != 1 {
				t.Errorf("%s's browser shows %q %d times after the listener's replays, want once: %q", login, typed, count, text)
			}
		}
	}
}

func (f forgery) withStreamChangedByListener(t *testing.T, change func(*natsgo.StreamConfig), during func()) {
	t.Helper()
	info, err := f.hub.js.StreamInfo(bus.Stream)
	if err != nil {
		t.Fatalf("read the notification stream: %v", err)
	}
	original := info.Config
	changed := original
	change(&changed)
	f.requestAsListener(t, "$JS.API.STREAM.UPDATE."+bus.Stream, changed)
	during()
	if _, err := f.hub.js.UpdateStream(&original); err != nil {
		t.Fatalf("put the notification stream back: %v", err)
	}
}

func (f forgery) lastStoredForListener(t *testing.T, subject string) []byte {
	t.Helper()
	return testwait.Until(t, "the listener's read of the last message stored on "+subject, func() ([]byte, bool) {
		var read struct {
			Message struct {
				Subject string `json:"subject"`
				Data    []byte `json:"data"`
			} `json:"message"`
		}
		answer, err := f.listener.RequestWithContext(testwait.Context(t), "$JS.API.STREAM.MSG.GET."+bus.Stream,
			encodeRoomMessage(t, map[string]string{"last_by_subj": subject}))
		if err != nil || json.Unmarshal(answer.Data, &read) != nil {
			return nil, false
		}
		return read.Message.Data, read.Message.Subject == subject
	})
}

func (f forgery) requestAsListener(t *testing.T, subject string, body any) {
	t.Helper()
	answer, err := f.listener.RequestWithContext(testwait.Context(t), subject, encodeRoomMessage(t, body))
	if err != nil {
		t.Fatalf("ask %s as the listener's user: %v", subject, err)
	}
	if bytes.Contains(answer.Data, []byte(`"error"`)) {
		t.Fatalf("ask %s as the listener's user: %s", subject, answer.Data)
	}
}

func (f forgery) requireForgedQueryChangesNothing(t *testing.T, deliver deliverForgery, forms []forgedForm) {
	t.Helper()
	room := openRotationRoom(t, f.pair, f.project, f.pair.a)
	alice := f.pair.b.openEditorAs(t, "alice", room.artifactID, markdown(room.bob))
	text := markdown(alice)
	owner, fence := roomProofOwner(t, f.pair, room.artifactID)

	subject := roomSubject(t, room.artifactID, roombus.KindQuery)
	for i, form := range forms {
		forger := fmt.Sprintf("forger-%d", i)
		judged := func(process *dispatchProcess) bool {
			for _, line := range strings.Split(process.Output.String(), "\n") {
				if strings.Contains(line, "asker="+forger) && strings.Contains(line, room.artifactID) {
					return true
				}
			}
			return false
		}
		drops := f.roomDrops(t, roombus.KindQuery)
		deliver(t, subject, "query", form.wire(t, subject, encodeRoomMessage(t, roombus.Query{
			ID: "forged-" + forger, Sender: forger, Room: room.artifactID, Kind: roombus.QueryShare,
		})))
		f.awaitOutcome(t, roombus.KindQuery, drops, "a process to answer the forged question", func() bool {
			return judged(f.pair.a) && judged(f.pair.b)
		})
		for _, process := range []*dispatchProcess{f.pair.a, f.pair.b} {
			if judged(process) {
				t.Errorf("process %s took the forged question %s and tried to answer it", f.pair.name(process), form.name)
			}
		}
	}
	if now := markdown(alice); now != text {
		t.Errorf("the forged questions changed alice's text from %q to %q", text, now)
	}
	if ownerNow, fenceNow := roomProofOwner(t, f.pair, room.artifactID); ownerNow != owner || fenceNow != fence {
		t.Errorf("the forged questions moved the document from process %q at fence %d to %q at fence %d", owner, fence, ownerNow, fenceNow)
	}
	room.requireShared(t, f.pair.b, "pear", "after the forged questions")
	requireProcessRoomsEqual(t, room.artifactID, f.pair.a, f.pair.b)
}

func (f forgery) byDirectGet(t *testing.T, subject, key string, body []byte) {
	t.Helper()
	stored := "$KV." + bus.InterestBucket + ".forged-" + key
	if err := f.listener.Publish(stored, body); err != nil {
		t.Fatalf("store the forged bytes as the listener's user: %v", err)
	}
	f.flushRefused(t)
	testwait.Eventually(t, "the listener's key to be stored", func() bool {
		entry, err := f.hub.interest.Get("forged-" + key)
		return err == nil && bytes.Equal(entry.Value(), body)
	})
	if err := f.listener.PublishRequest("$JS.API.DIRECT.GET.KV_"+bus.InterestBucket+"."+stored, subject, nil); err != nil {
		t.Fatalf("ask for the forged bytes with the room's subject as the reply: %v", err)
	}
	f.flushRefused(t)
}

func (f forgery) byPushConsumer(t *testing.T, subject, key string, body []byte) {
	t.Helper()
	from := "notifications.team.forged-" + key
	if err := f.listener.Publish(from, body); err != nil {
		t.Fatalf("publish the forged bytes as the listener's user: %v", err)
	}
	f.flushRefused(t)
	f.pushStored(t, from, subject, body)
}

// A push consumer's delivery keeps the subject its message is stored under, which a room refuses
// when it is not the room's own. The listener's user may rewrite the subjects of the notification
// stream, so its forged message can be stored under the room's own subject.
func (f forgery) byRenamedPushConsumer(t *testing.T, subject, key string, body []byte) {
	t.Helper()
	from := "notifications.team.renamed-" + key
	f.withStreamChangedByListener(t, func(config *natsgo.StreamConfig) {
		config.SubjectTransform = &natsgo.SubjectTransformConfig{Source: from, Destination: subject}
	}, func() {
		if err := f.listener.Publish(from, body); err != nil {
			t.Fatalf("publish the forged bytes as the listener's user: %v", err)
		}
		f.flushRefused(t)
		if stored := f.lastStoredForListener(t, subject); !bytes.Equal(stored, body) {
			t.Fatalf("the stream holds %q under the room's subject, want the forged bytes", stored)
		}
	})
	f.pushStored(t, subject, subject, body)
}

// The hub starts a push consumer only once a subscription names its exact subject, and Dispatch
// hears its rooms through a wildcard, so the test adds the subscription that a forger would lack.
func (f forgery) pushStored(t *testing.T, stored, subject string, body []byte) {
	t.Helper()
	exact, err := f.hub.admin.SubscribeSync(subject)
	if err != nil {
		t.Fatalf("subscribe to the room's exact subject: %v", err)
	}
	defer func() { _ = exact.Unsubscribe() }()
	if err := f.hub.admin.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("subscribe to the room's exact subject: %v", err)
	}
	durable := bus.ListenerDurable(forgeryMachine)
	f.requestAsListener(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+durable, map[string]any{"stream_name": bus.Stream, "config": map[string]any{
		"durable_name": durable, "deliver_subject": subject, "filter_subject": stored, "ack_policy": "none", "deliver_policy": "last",
	}})
	defer func() {
		if err := f.hub.js.DeleteConsumer(bus.Stream, durable); err != nil {
			t.Errorf("delete the push consumer: %v", err)
		}
	}()
	for {
		delivered, err := exact.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatalf("the push consumer's delivery on the room's subject: %v", err)
		}
		if bytes.Equal(delivered.Data, body) {
			return
		}
	}
}

func (f forgery) flushRefused(t *testing.T) {
	t.Helper()
	if err := errors.Join(f.listener.FlushWithContext(testnats.Context(t)), f.listener.LastError()); err != nil {
		t.Fatalf("the hub refused the listener's user: %v", err)
	}
}

func (f forgery) awaitOutcome(t *testing.T, kind roombus.Kind, before [2]int, shown string, took func() bool) {
	t.Helper()
	testwait.Until(t, "each process to count one unopened "+string(kind)+", or "+shown, func() (string, bool) {
		now := f.roomDrops(t, kind)
		return fmt.Sprintf("the counts went from %v to %v", before, now), took() || (now[0] > before[0] && now[1] > before[1])
	})
	if now := f.roomDrops(t, kind); now[0] != before[0]+1 || now[1] != before[1]+1 {
		t.Errorf("A and B count %v unopened %s messages after the forgery and %v before it, want one more on each", now, kind, before)
	}
}

func (f forgery) roomDrops(t *testing.T, kind roombus.Kind) [2]int {
	t.Helper()
	series := regexp.MustCompile(`(?m)^envoy_dispatch_room_bus_drops_total\{kind="` + string(kind) + `"\} (\d+)$`)
	var counted [2]int
	for i, process := range []*dispatchProcess{f.pair.a, f.pair.b} {
		found := series.FindStringSubmatch(scrapeMetrics(t, process))
		if found == nil {
			continue
		}
		count, err := strconv.Atoi(found[1])
		if err != nil {
			t.Fatalf("read %q: %v", found[0], err)
		}
		counted[i] = count
	}
	return counted
}

func (f forgery) hearRelays(t *testing.T, artifactID string) <-chan []byte {
	t.Helper()
	relay, ready := roomSubject(t, artifactID, roombus.KindRelay), roomSubject(t, artifactID, "ready")
	pattern, err := envoybus.RoomPattern(artifactID, "*")
	if err != nil {
		t.Fatalf("name every subject of the room: %v", err)
	}
	relays, subscribed := make(chan []byte, 256), make(chan struct{}, 1)
	sub, err := f.rooms.Subscribe(pattern, envoybus.QueueBound{Messages: 1024, Bytes: 16 << 20},
		func(message envoybus.RoomMessage) {
			switch message.Subject {
			case relay:
				relays <- message.Data
			case ready:
				subscribed <- struct{}{}
			}
		},
		func(message envoybus.RoomMessage) { t.Errorf("the test dropped a message on %s", message.Subject) })
	if err != nil {
		t.Fatalf("hear the room as Dispatch's user: %v", err)
	}
	t.Cleanup(func() { _ = sub.Close() })
	if err := f.rooms.Publish(ready, []byte(`{}`)); err != nil {
		t.Fatalf("publish the test's own message: %v", err)
	}
	testwait.Receive(t, "the test to hear its own message", subscribed)
	return relays
}

func sealerUnder(t *testing.T, signingKey string) func(t *testing.T, subject string, body []byte) []byte {
	t.Helper()
	_, url := testnats.Start(t)
	tap := testnats.Connect(t, url)
	t.Cleanup(tap.Close)
	rooms, err := envoybus.ConnectRooms(t.Name()+"/other-key", []string{url}, func(string) (string, bool) { return "", false }, natscred.Credential{},
		auth.SingleSigningKey(signingKey).Derive(roomKeysInfo))
	if err != nil {
		t.Fatalf("connect a sealer with another key: %v", err)
	}
	t.Cleanup(func() { _ = rooms.Close() })
	testwait.Eventually(t, "the sealer with another key to connect", rooms.Connected)
	return func(t *testing.T, subject string, body []byte) []byte {
		t.Helper()
		sealed, err := tap.SubscribeSync(subject)
		if err != nil {
			t.Fatalf("hear the sealer: %v", err)
		}
		defer func() { _ = sealed.Unsubscribe() }()
		if err := tap.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatalf("hear the sealer: %v", err)
		}
		if err := rooms.Publish(subject, body); err != nil {
			t.Fatalf("seal the forged message under another key: %v", err)
		}
		message, err := sealed.NextMsgWithContext(testnats.Context(t))
		if err != nil {
			t.Fatalf("hear the sealer: %v", err)
		}
		return message.Data
	}
}

func forgedUpdate(t *testing.T, editor *docstest.Peer, text string) []byte {
	t.Helper()
	forged := crdt.New()
	if err := crdt.ApplyUpdateV1(forged, crdt.EncodeStateAsUpdateV1(editor.Doc, nil), nil); err != nil {
		t.Fatalf("copy the document: %v", err)
	}
	before, fragment, missing := forged.StateVector(), forged.GetXmlFragment("prosemirror"), false
	forged.Transact(func(txn *crdt.Transaction) {
		paragraph := crafted.FirstText(fragment)
		if missing = paragraph == nil; !missing {
			paragraph.Insert(txn, paragraph.Len(), text, nil)
		}
	}, nil)
	if missing {
		t.Fatal("the copied document holds no paragraph text to forge an edit of")
	}
	return crdt.EncodeStateAsUpdateV1(forged, before)
}

func encodeRoomMessage(t *testing.T, message any) []byte {
	t.Helper()
	body, err := json.Marshal(message)
	if err != nil {
		t.Fatalf("encode a forged room message: %v", err)
	}
	return body
}

func startForgeryHub(t *testing.T) forgeryHub {
	t.Helper()
	issued := time.Now().Truncate(time.Second)
	expires := issued.Add(50 * time.Minute)
	accounts := map[string]string{}
	token := func(account, name string) string {
		payload, err := json.Marshal(map[string]any{"sub": account, "iat": issued.Unix(), "exp": expires.Unix()})
		if err != nil {
			t.Fatalf("write a service token: %v", err)
		}
		encode := base64.RawURLEncoding.EncodeToString
		raw := encode([]byte(`{"alg":"none"}`)) + "." + encode(payload) + ".unsigned"
		accounts[raw] = account
		path := filepath.Join(t.TempDir(), name)
		if err := os.WriteFile(path, []byte(raw), 0o600); err != nil {
			t.Fatalf("write a service token: %v", err)
		}
		return path
	}
	dispatchToken, listenerToken := token(forgeryDispatch, "dispatch.token"), token(forgeryListener, "listener.token")
	hub := testnatscallout.Start(t,
		"dispatch/example-dispatch/*="+forgeryDispatch+" listener/"+forgeryMachine+"/*="+forgeryListener,
		func(_ context.Context, raw string) (string, bool, time.Time, time.Time, error) {
			account, known := accounts[raw]
			if !known {
				return "", false, time.Time{}, time.Time{}, errors.New("unknown test service token")
			}
			return account, false, issued, expires, nil
		})
	admin := hub.Admin(t)
	js, err := admin.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatal(err)
	}
	testnats.CreateStreamOn(t, admin, natsgo.StreamConfig{Name: bus.Stream, Subjects: testnatsstream.Subjects()})
	if err := bustest.ProvisionPrivateProjects(js, 1); err != nil {
		t.Fatalf("provision private-projects bucket: %v", err)
	}
	if err := bustest.ProvisionCIEvidence(js, 1); err != nil {
		t.Fatalf("provision CI evidence streams: %v", err)
	}
	durable := bus.ClickHouseDurableConfig()
	if _, err := js.AddConsumer(bus.Stream, &durable); err != nil {
		t.Fatalf("provision the GitHub rate reader's durable: %v", err)
	}
	interest := testnats.CreateKeyValueOn(t, admin, &natsgo.KeyValueConfig{Bucket: bus.InterestBucket})
	return forgeryHub{Hub: hub, admin: admin, js: js, interest: interest, dispatchToken: dispatchToken, listenerToken: listenerToken}
}

func tokenEnvironment(file string) func(string) (string, bool) {
	return func(name string) (string, bool) {
		if name == bus.ServiceTokenFileEnvVar {
			return file, true
		}
		return "", false
	}
}
