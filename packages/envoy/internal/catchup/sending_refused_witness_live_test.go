//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const refusedWitnessHelperEnv = "ENVOY_CATCHUP_REFUSED_WITNESS_HELPER"
const refusedWitnessArtifactsEnv = "ENVOY_CATCHUP_REFUSED_WITNESS_ARTIFACTS"
const refusedWitnessSettingsEnv = "ENVOY_CATCHUP_REFUSED_WITNESS_SETTINGS"

type refusedWitnessStore struct {
	Started, Returned time.Time
	Write             bus.StoredWrite
	Publication       string
	StreamID          string
	PassSeq           uint64
	Connection        string
	Attempt           uint64
	Pinned, Sender    serverExpirySocket
	Acknowledgement   bus.StoredAck
	Error             string
	ServerErrorCode   jetstream.ErrorCode
	ServerDescription string
	CapacityRefusal   bool
}

type refusedWitnessState struct {
	At            time.Time
	Installed     string
	Current       *serverExpirySocket
	Usable        bool
	Serving       bool
	StartPassed   bool
	HubPassed     bool
	MayStore      bool
	Slots         int64
	Applied       catchup.AppliedCopy
	StoreRefusals int64
	Stores        []refusedWitnessStore
	SocketCloses  []refusedWitnessClose
}

type refusedWitnessReady struct {
	PID   int
	First serverExpirySocket
	State refusedWitnessState
}

type refusedWitnessSend struct {
	Started, Sent, Flushed time.Time
	Message                bus.SubjectWrite
	Sender                 serverExpirySocket
	Before, After          refusedWitnessState
	WitnessBefore          bus.SubjectMessage
	WitnessAfter           bus.SubjectMessage
	SendError, FlushError  string
}

type refusedWitnessProbe struct {
	Subject       string
	At, Answered  time.Time
	AnswerSubject string
	Header        natsgo.Header
	Data          []byte
	Error         string
	NoResponder   bool
}

type refusedWitnessAdmission struct {
	Name, Connection, User string
	IssuedAt, Expires      time.Time
	Admitted               bool
}

type refusedWitnessClose struct {
	Connection string
	At         time.Time
}

type refusedWitnessReceipt struct {
	At      time.Time
	Subject string
	Header  natsgo.Header
	Data    []byte
}

func TestRefusedWitnessReplicaHelper(t *testing.T) {
	dir := os.Getenv(refusedWitnessHelperEnv)
	if dir == "" {
		return
	}
	settings, err := catchup.ReadSettings(strings.Split(os.Getenv(refusedWitnessSettingsEnv), "\n"))
	if err != nil {
		t.Fatal(err)
	}
	output, err := os.OpenFile(filepath.Join(dir, "helper.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = output.Close() })
	config := catchup.Config{
		Settings: settings, ProfileHistory: catchuptest.NewHistories(), Chain: catchuptest.NewChains(),
		Step: catchuptest.StepOn{}, Ownership: catchuptest.Owned{}, HubGate: catchuptest.HubGate(t),
		Logger: slog.New(slog.NewJSONHandler(output, nil)),
	}
	var service *catchup.Service
	stateCtx := testnats.Context(t)
	var clients recorder[*bus.Client]
	var stores recorder[refusedWitnessStore]
	var closed recorder[refusedWitnessClose]
	var observing atomic.Bool
	var installed atomic.Pointer[string]
	release := make(chan struct{})
	free := sync.OnceFunc(func() { close(release) })
	t.Cleanup(free)
	physical := func(connection string) serverExpirySocket {
		for _, client := range clients.all() {
			name, _, _ := strings.Cut(client.Connection().Opts.Name, " ")
			if name == catchup.ServiceName+"-send-"+connection {
				return serverExpiryPhysical(t, client)
			}
		}
		t.Errorf("the witness publication names no dialed sending client: %s", connection)
		return serverExpirySocket{}
	}
	state := func(connection string) refusedWitnessState {
		ctx, cancel := context.WithTimeout(stateCtx, catchup.RegistrationRetryWait)
		defer cancel()
		got := refusedWitnessState{
			At: time.Now(), Installed: connection, Serving: catchup.ServingForTest(service),
			StartPassed: catchup.SendingStartPassedForTest(service), HubPassed: catchup.HubCheckHoldsForTest(service),
			MayStore: catchup.MayStoreForTest(ctx, service), Slots: counter(t, service, catchup.SlotsHeldSeries),
			Applied:       catchup.AppliedForTest(service),
			StoreRefusals: counter(t, service, catchup.LeaseEventsSeries+`{event="store_refused"}`), Stores: stores.all(),
			SocketCloses: closed.all(),
		}
		if client := catchup.SendingClientForTest(service); client != nil {
			socket := serverExpiryPhysical(t, client)
			got.Current = &socket
			got.Usable = catchup.ConfirmationSenderUsableForTest(service, client)
		}
		return got
	}
	h := catchup.Hooks{
		ClientDialed: func(client *bus.Client) {
			clients.add(client)
			if !strings.HasSuffix(client.Connection().Opts.Name, "-pinned") {
				return
			}
			client.AnswerStoresForTest(func(write bus.StoredWrite, store func() (bus.StoredAck, error)) (bus.StoredAck, error) {
				if !witnessStore(write) {
					return store()
				}
				publication := write.Header[jetstream.MsgIDHeader]
				if len(publication) != 1 {
					t.Errorf("the sending witness has no single publication id: %+v", write)
					return store()
				}
				parts := strings.Split(publication[0], ":")
				if len(parts) != 5 || parts[0] != "catchup-witness" {
					t.Errorf("the sending witness publication cannot identify its socket: %q", publication[0])
					return store()
				}
				pass, passErr := strconv.ParseUint(parts[2], 10, 64)
				attempt, attemptErr := strconv.ParseUint(parts[4], 10, 64)
				if passErr != nil || attemptErr != nil || attempt == 0 {
					t.Errorf("the sending witness publication has invalid sequence or attempt: %q", publication[0])
					return store()
				}
				requireWitnessWrite(t, write, pass)
				event := refusedWitnessStore{
					Started: time.Now(), Write: write, Publication: publication[0], StreamID: parts[1],
					PassSeq: pass, Connection: parts[3], Attempt: attempt,
					Pinned: serverExpiryPhysical(t, client), Sender: physical(parts[3]),
				}
				ack, err := store()
				event.Returned, event.Acknowledgement = time.Now(), ack
				if err != nil {
					event.Error = err.Error()
					var refusal *jetstream.APIError
					if errors.As(err, &refusal) {
						event.ServerErrorCode, event.ServerDescription = refusal.ErrorCode, refusal.Description
						event.CapacityRefusal = errors.Is(err, bus.ErrBucketFull) && refusal.ErrorCode == 10077 && refusal.Description == "maximum bytes exceeded"
					}
				}
				stores.add(event)
				return ack, err
			})
		},
		SocketClosed: func(connection string, at time.Time) {
			closed.add(refusedWitnessClose{connection, at})
		},
		SendingInstalled: func(ctx context.Context, connection string) {
			if !observing.Load() {
				return
			}
			for _, event := range stores.all() {
				if event.Connection == connection && event.CapacityRefusal && event.Error != "" && event.Acknowledgement.Sequence == 0 {
					installed.Store(&connection)
					select {
					case <-release:
					case <-ctx.Done():
					}
					return
				}
			}
		},
	}
	parkFollower(t, &h)
	catchup.SetHooks(&config, h)
	run := catchuptest.NewRunClock()
	catchup.SetSlotHooks(&config, catchup.SlotHooks{Clock: run.Clock(1)})
	service, err = catchup.New(config)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		free()
		ctx, cancel := context.WithTimeout(context.Background(), settings.DrainLimit)
		defer cancel()
		if err := service.Stop(ctx); err != nil {
			t.Error(err)
		}
	})
	if err := service.Start(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	testwait.Until(t, "the first acknowledged sender to serve", func() (bool, bool) {
		serving := catchup.ServingForTest(service)
		return serving, serving
	})
	for counter(t, service, catchup.SlotsHeldSeries) == 0 {
		if run.Now() >= 3*time.Minute {
			t.Fatal("the first witnessed sender covers no slot within the existing slot-clock bound")
		}
		run.Step(t, time.Second)
	}
	first := catchup.SendingClientForTest(service)
	ready := refusedWitnessReady{PID: os.Getpid(), First: serverExpiryPhysical(t, first), State: state("")}
	serverExpiryWrite(t, dir, "first.json", ready)
	data, err := json.Marshal(ready)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("%s%s\n", testnats.ProcessReady, data)
	serverExpiryRead[time.Time](t, dir, "close-first.json")
	observing.Store(true)
	first.Close()
	observed := testwait.Until(t, "two actual witness refusals or the matching refused sender's installation", func() (refusedWitnessState, bool) {
		if got := installed.Load(); got != nil {
			return state(*got), true
		}
		refusals := 0
		for _, event := range stores.all() {
			if event.Connection != ready.First.Connection && event.CapacityRefusal {
				refusals++
			}
		}
		if refusals >= 2 {
			return state(""), true
		}
		return refusedWitnessState{}, false
	})
	if err := catchup.AnswerClientForTest(service).Flush(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	serverExpiryWrite(t, dir, "observed.json", observed)
	if observed.Installed != "" {
		message := serverExpiryRead[bus.SubjectWrite](t, dir, "send.json")
		client := catchup.SendingClientForTest(service)
		result := refusedWitnessSend{Started: time.Now(), Message: message, Sender: serverExpiryPhysical(t, client), Before: state(observed.Installed)}
		pinned, err := catchup.PinnedForTest(service)
		if err != nil {
			t.Fatal(err)
		}
		result.WitnessBefore, err = pinned.LastBySubject(testnats.Context(t), native.ControlStream, native.CatchupWitnessSubject)
		if err != nil {
			t.Fatal(err)
		}
		witness, err := listenerwire.DecodeCatchup[listenerwire.CatchupWitness](result.WitnessBefore.Data)
		if err != nil || witness.Connection == observed.Installed ||
			!reflect.DeepEqual(refusedWitnessAcknowledged(result.Before.Stores), refusedWitnessAcknowledged(ready.State.Stores)) {
			t.Fatal("the held replacement gained a witness before its guarded send")
		}
		if result.Sender.Connection != observed.Installed || !result.Before.Usable || !result.Before.MayStore {
			t.Fatal("the held replacement lost its exact socket, ordinary lease or store permission before the guarded send")
		}
		ctx, cancel := context.WithTimeout(testnats.Context(t), time.Second)
		err = catchup.SendOnForTest(ctx, service, client, message)
		result.Sent = time.Now()
		if err != nil {
			result.SendError = err.Error()
		}
		if err := client.Flush(ctx); err != nil {
			result.FlushError = err.Error()
		}
		cancel()
		result.Flushed = time.Now()
		result.After = state(observed.Installed)
		result.WitnessAfter, err = pinned.LastBySubject(testnats.Context(t), native.ControlStream, native.CatchupWitnessSubject)
		if err != nil {
			t.Fatal(err)
		}
		serverExpiryWrite(t, dir, "send-result.json", result)
	}
	testnats.AwaitStop()
	serverExpiryWrite(t, dir, "diagnostic-released.json", time.Now())
	free()
}

func TestAFullControlStreamRefusalCannotSendWithoutANewWitness(t *testing.T) {
	root := os.Getenv(refusedWitnessArtifactsEnv)
	if root == "" {
		root = os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	}
	if root != "" {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	dir, err := os.MkdirTemp(root, "refused-witness-")
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("REFUSED_WITNESS_EVIDENCE %s", dir)
	r := newRig(t, rigConfig{storeRoom: 8 << 20})
	cid, _ := r.registerContext(rigSession)
	recipient := r.client(1, cid)
	var receipts recorder[refusedWitnessReceipt]
	subscription, err := recipient.conn.Subscribe(recipient.live, func(msg *natsgo.Msg) {
		receipts.add(refusedWitnessReceipt{time.Now(), msg.Subject, msg.Header, slices.Clone(msg.Data)})
	})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = subscription.Unsubscribe() }()
	if err := recipient.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	marker := "refused-witness-" + newRequestID()
	copySeq := r.writer.SessionCopy(catchuptest.SessionCopy{
		SessionID: rigSession, ContextID: cid, Data: []byte(marker),
	})
	r.writer.PassRecord(listenerwire.CatchupPassRecord{Projects: []listenerwire.CatchupPassProject{
		line(catchuptest.CopyProject, native.ProjectVisibilityPublic, 1),
	}})
	if !catchup.ScopePermits(native.ProjectScopePerson, false, false, []string{catchuptest.CopyProject},
		catchuptest.CopyProject, contracts.AgentSubject(catchuptest.CopyProject, rigSession), native.ProjectVisibilityPublic) {
		t.Fatal("the marked direct frame is not permitted for the recipient's registered scope")
	}
	copy, err := (&bus.Client{Conn: r.operator}).MessageAt(testnats.Context(t), native.MailboxStream, copySeq)
	if err != nil {
		t.Fatal(err)
	}
	headers, err := native.BuildServiceFrame(native.ServiceFrame{
		Kind: native.FrameKindCatchup, Stored: native.StoredCopy{Subject: copy.Subject, Sequence: copy.Sequence, StoredAt: copy.Time, Headers: copy.Header},
		ReadStreamID: r.writer.MailboxIdentity(), RequestID: newRequestID(),
	})
	if err != nil {
		t.Fatal(err)
	}
	frame, err := native.DecodeFrame(headers.Map(), copy.Data)
	if err != nil || frame.Item.Type != native.ItemTypeCopy || frame.Sequence != copySeq {
		t.Fatalf("the marked content is not an actual service copy frame: %+v (%v)", frame, err)
	}
	message := bus.SubjectWrite{Subject: recipient.live, Header: headers.Map(), Data: copy.Data}
	ingress := recordConfirmationIngress(t, r)
	settings := catchuptest.Environ(t, r.cluster)
	process, readyLine := testnats.StartProcess(t, os.Args[0], "TestRefusedWitnessReplicaHelper",
		refusedWitnessHelperEnv+"="+dir, refusedWitnessSettingsEnv+"="+strings.Join(settings, "\n"))
	var ready refusedWitnessReady
	if err := json.Unmarshal([]byte(readyLine), &ready); err != nil || ready.PID <= 0 || ready.PID == os.Getpid() {
		t.Fatalf("invalid isolated replica readiness %q: %v", readyLine, err)
	}
	serverExpiryRequireOpen(t, r, []serverExpirySocket{ready.First})
	if ready.State.Current == nil || *ready.State.Current != ready.First || !ready.State.Usable || !ready.State.Serving || ready.State.Slots <= 0 {
		t.Fatalf("the first sender did not serve normally with a usable physical socket and slots: %+v", ready)
	}
	before := refusedWitnessRecords(t, r)
	if len(before) != 1 {
		t.Fatalf("the first sender has %d stored witnesses, want its one actual acknowledgement", len(before))
	}
	firstWitness, err := listenerwire.DecodeCatchup[listenerwire.CatchupWitness](before[0].Data)
	if err != nil || firstWitness.Connection != ready.First.Connection || firstWitness.StreamID != r.writer.ControlIdentity() || firstWitness.PassSeq != r.writer.LastCopy() {
		t.Fatalf("the first sender's actual witness does not match its socket and applied pass: %+v (%v)", firstWitness, err)
	}
	acked := refusedWitnessAcknowledged(ready.State.Stores)
	if len(acked) != 1 || acked[0].Connection != ready.First.Connection || acked[0].Acknowledgement.Sequence != before[0].Sequence {
		t.Fatalf("the first sender lacks a matching real store acknowledgement: %+v", acked)
	}
	limitStream(t, r, native.ControlStream)
	full := r.streamInfo(native.ControlStream)
	t.Cleanup(func() { process.Stop(t) })
	if full.Config.Discard != jetstream.DiscardNew || full.Config.MaxBytes <= 0 || full.State.Bytes < uint64(full.Config.MaxBytes) {
		t.Fatalf("the actual control stream is not full with DiscardNew: %+v", full)
	}
	serverExpiryWrite(t, dir, "control-full.json", full)
	serverExpiryWrite(t, dir, "close-first.json", time.Now())
	observed := serverExpiryRead[refusedWitnessState](t, dir, "observed.json")
	if !observed.StartPassed || !observed.HubPassed || !observed.MayStore || observed.Applied.Identity != firstWitness.StreamID || observed.Applied.Seq != firstWitness.PassSeq {
		t.Fatalf("the refused attempt lost the start, identity, hub, pass or form prerequisite: %+v", observed)
	}
	if !slices.ContainsFunc(observed.SocketCloses, func(event refusedWitnessClose) bool {
		return event.Connection == ready.First.Connection && event.At.Before(observed.At)
	}) {
		t.Fatal("the replica did not close the original physical sender before observing the replacement")
	}
	var refused []refusedWitnessStore
	for _, event := range observed.Stores {
		if event.CapacityRefusal && event.Connection != ready.First.Connection {
			if event.Error == "" || event.Acknowledgement.Sequence != 0 || event.StreamID != firstWitness.StreamID || event.PassSeq != firstWitness.PassSeq || event.Sender.Connection != event.Connection || event.ServerErrorCode != 10077 || event.ServerDescription != "maximum bytes exceeded" {
				t.Fatalf("a real sending-witness refusal cannot be joined to its replacement and unchanged pass: %+v", event)
			}
			refused = append(refused, event)
		}
	}
	if len(refused) == 0 || observed.StoreRefusals == 0 || !reflect.DeepEqual(refusedWitnessAcknowledged(observed.Stores), acked) {
		t.Fatalf("no matching actual witness refusal, or a new witness was acknowledged: %+v", observed)
	}
	if observed.Installed == "" {
		if len(refused) < 2 || observed.Current != nil || observed.Serving || observed.Usable || observed.Slots != 0 {
			t.Fatalf("after two actual refusals the sender, serving state or slots remain: %+v", observed)
		}
		testwait.Until(t, "every endpoint and discovery subscription to leave after the original sender closes", func() ([][]string, bool) {
			got := refusedWitnessSubscriptions(t, r)
			return got, len(slices.Concat(got...)) == 0
		})
	} else {
		if observed.Current == nil || observed.Current.Connection != observed.Installed || !observed.Serving || !observed.Usable || !slices.ContainsFunc(refused, func(event refusedWitnessStore) bool { return event.Connection == observed.Installed }) {
			t.Fatalf("the observation is not a usable installed sender following its own actual witness refusal: %+v", observed)
		}
		serverExpiryRequireOpen(t, r, []serverExpirySocket{*observed.Current})
	}
	subscriptions := refusedWitnessSubscriptions(t, r)
	probes := refusedWitnessProbes(t, r, recipient)
	var sent *refusedWitnessSend
	var parsed []testnats.IngressPublish
	var received []refusedWitnessReceipt
	if observed.Installed != "" {
		if len(slices.Concat(subscriptions...)) == 0 || slices.ContainsFunc(probes, func(probe refusedWitnessProbe) bool {
			return probe.NoResponder || probe.Error != "" || len(probe.Data) == 0
		}) {
			t.Fatal("the installed replacement has no actual endpoint subscriptions or answers")
		}
		serverExpiryWrite(t, dir, "send.json", message)
		result := serverExpiryRead[refusedWitnessSend](t, dir, "send-result.json")
		sent = &result
		if result.SendError != "" || result.FlushError != "" || result.Sender != *observed.Current || result.Before.Current == nil || result.After.Current == nil || *result.Before.Current != result.Sender || *result.After.Current != result.Sender || !result.Before.Usable || !result.After.Usable || !result.Before.MayStore || !result.After.MayStore {
			t.Fatalf("the exact installed sender did not remain usable through its guarded send and same-client flush: %+v", result)
		}
		if !result.Before.Serving || !result.After.Serving || !result.Before.StartPassed || !result.After.StartPassed ||
			!result.Before.HubPassed || !result.After.HubPassed || result.Before.Applied.Identity != firstWitness.StreamID ||
			result.After.Applied.Identity != firstWitness.StreamID || result.Before.Applied.Seq != firstWitness.PassSeq ||
			result.After.Applied.Seq != firstWitness.PassSeq {
			t.Fatal("the guarded send lost its ordinary serving, start, hub, identity or applied-pass prerequisite")
		}
		if !reflect.DeepEqual(result.Message, message) || !reflect.DeepEqual(result.WitnessBefore, before[0]) ||
			!reflect.DeepEqual(result.WitnessAfter, before[0]) || !reflect.DeepEqual(refusedWitnessAcknowledged(result.After.Stores), acked) {
			t.Fatal("the guarded send changed the marked frame or gained an acknowledged replacement witness")
		}
		serverExpiryRequireOpen(t, r, []serverExpirySocket{result.Sender})
		received = testwait.Until(t, "the real recipient to receive the full marked frame", func() ([]refusedWitnessReceipt, bool) {
			var matching []refusedWitnessReceipt
			for _, receipt := range receipts.all() {
				if receipt.Subject == message.Subject && bytes.Equal(receipt.Data, message.Data) && reflect.DeepEqual(receipt.Header, natsgo.Header(message.Header)) {
					matching = append(matching, receipt)
				}
			}
			return matching, len(matching) == 1
		})
		for _, recorder := range ingress {
			for _, publish := range recorder.Publishes(t) {
				if publish.Server == result.Sender.Server && publish.Client == result.Sender.Client && publish.Subject == message.Subject && bytes.Equal(publish.Data, message.Data) && reflect.DeepEqual(publish.Header, natsgo.Header(message.Header)) {
					parsed = append(parsed, publish)
				}
			}
		}
		if len(parsed) != 1 || parsed[0].At.Before(result.Started) || parsed[0].At.After(result.Flushed) {
			t.Fatalf("the full marked frame has no single parser ingress on the installed server-id/CID before its flush: %+v", parsed)
		}
		if received[0].At.Before(parsed[0].At) {
			t.Fatal("the marked recipient receipt precedes the matching physical parser ingress")
		}
		if slices.ContainsFunc(result.After.SocketCloses, func(event refusedWitnessClose) bool {
			return event.Connection == result.Sender.Connection && !event.At.After(received[0].At)
		}) {
			t.Fatal("the replacement expired or physically closed before the marked receipt")
		}
	} else if slices.ContainsFunc(probes, func(probe refusedWitnessProbe) bool { return !probe.NoResponder }) {
		t.Fatalf("an endpoint or discovery request was answered after the actual refusals: %+v", probes)
	}
	after := refusedWitnessRecords(t, r)
	if !reflect.DeepEqual(before, after) {
		t.Fatal("the stream acquired a new witness during the refused-store observation")
	}
	fullAfter := r.streamInfo(native.ControlStream)
	if fullAfter.Config.MaxBytes != full.Config.MaxBytes || fullAfter.Config.Discard != jetstream.DiscardNew ||
		fullAfter.State.Bytes < uint64(fullAfter.Config.MaxBytes) || fullAfter.State.LastSeq != full.State.LastSeq {
		t.Fatal("the actual control stream did not remain full and unchanged through the observation")
	}
	var publishes []testnats.IngressPublish
	for _, recorder := range ingress {
		publishes = append(publishes, recorder.Publishes(t)...)
	}
	var admissions []refusedWitnessAdmission
	for _, request := range r.cluster.Callout().Requests() {
		admissions = append(admissions, refusedWitnessAdmission{request.Name, request.Connection, request.User, request.IssuedAt, request.Expires, request.Admitted})
	}
	if observed.Current != nil {
		matching := 0
		for _, admission := range admissions {
			if admission.Admitted && admission.Name == observed.Current.Name && admission.Connection == observed.Current.Connection {
				matching++
				if admission.Expires.IsZero() || !observed.At.Before(admission.Expires) || !sent.Flushed.Before(admission.Expires) || !received[0].At.Before(admission.Expires) {
					t.Fatal("the replacement's ordinary server expiry ended before the observation, flush or receipt")
				}
			}
		}
		if matching != 1 {
			t.Fatalf("the replacement's physical socket has %d matching callout admissions, want one", matching)
		}
	}
	trace := struct {
		Clause, Boundary, Phase string
		Captured                time.Time
		Life                    time.Duration
		First                   refusedWitnessReady
		FirstWitness            listenerwire.CatchupWitness
		Full                    *jetstream.StreamInfo
		FullAfter               *jetstream.StreamInfo
		Observed                refusedWitnessState
		Subscriptions           [][]string
		EndpointAnswers         []refusedWitnessProbe
		Send                    *refusedWitnessSend
		Ingress                 []testnats.IngressPublish
		MatchingIngress         []testnats.IngressPublish
		Recipient               serverExpirySocket
		Received                []refusedWitnessReceipt
		WitnessesBefore         []bus.SubjectMessage
		WitnessesAfter          []bus.SubjectMessage
		Admissions              []refusedWitnessAdmission
	}{
		"catchup-v-closing/660a0153", "direct guarded send; not a queued-request/content-decision proof", os.Getenv("ENVOY_CATCHUP_REFUSED_WITNESS_PHASE"),
		time.Now(), contracts.CatchupSendingLife, ready, firstWitness, full, fullAfter, observed, subscriptions, probes, sent,
		publishes, parsed, refusedWitnessRecipient(t, recipient), received, before, after, admissions,
	}
	data, err := json.MarshalIndent(trace, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "trace.json"), data, 0o600); err != nil {
		t.Fatal(err)
	}
	archive, err := os.OpenFile(filepath.Join(dir, "trace.json"), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	err = archive.Sync()
	closeErr := archive.Close()
	if err != nil || closeErr != nil {
		t.Fatalf("persist the literal trace before releasing the diagnostic: %v, %v", err, closeErr)
	}
	t.Logf("REFUSED_WITNESS_TRACE %s", filepath.Join(dir, "trace.json"))
	if sent != nil {
		t.Error("the exact installed replacement handed a permitted marked frame to its server and recipient after its witness was refused, with no new acknowledged witness; the later diagnostic outcome is separate")
	}
	process.Stop(t)
}

func refusedWitnessAcknowledged(stores []refusedWitnessStore) []refusedWitnessStore {
	var acknowledged []refusedWitnessStore
	for _, event := range stores {
		if event.Error == "" && event.Acknowledgement.Sequence != 0 && !event.Acknowledgement.Duplicate {
			acknowledged = append(acknowledged, event)
		}
	}
	return acknowledged
}

func refusedWitnessRecords(t *testing.T, r *rig) []bus.SubjectMessage {
	t.Helper()
	var records []bus.SubjectMessage
	client := &bus.Client{Conn: r.operator}
	for from := uint64(1); ; {
		message, err := client.NextBySubject(testnats.Context(t), native.ControlStream, native.CatchupWitnessSubject, from)
		if errors.Is(err, bus.ErrNoMessage) {
			return records
		}
		if err != nil {
			t.Fatal(err)
		}
		records = append(records, message)
		from = message.Sequence + 1
	}
}

func refusedWitnessSubscriptions(t *testing.T, r *rig) [][]string {
	t.Helper()
	var subscriptions [][]string
	for member := range r.cluster.Servers {
		subscriptions = append(subscriptions, catchupSubscriptions(t, r.cluster, member))
	}
	return subscriptions
}

func refusedWitnessProbes(t *testing.T, r *rig, recipient *client) []refusedWitnessProbe {
	t.Helper()
	ping := "$SRV.PING." + catchup.ServiceName
	first := refusedWitnessProbe{Subject: ping, At: time.Now()}
	ctx, cancel := context.WithTimeout(testnats.Context(t), startNoAnswerWait)
	answer, err := r.operator.RequestWithContext(ctx, ping, nil)
	cancel()
	first.Answered = time.Now()
	first.NoResponder = errors.Is(err, natsgo.ErrNoResponders)
	if err != nil {
		first.Error = err.Error()
	}
	if answer != nil {
		first.AnswerSubject, first.Header, first.Data = answer.Subject, answer.Header, answer.Data
	}
	prefix, err := native.SessionReplyPrefix(recipient.sid, recipient.ctx)
	if err != nil {
		t.Fatal(err)
	}
	reply := prefix + ".refused-witness-probe." + newRequestID()
	subscription, err := recipient.conn.SubscribeSync(reply)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = subscription.Unsubscribe() }()
	if err := recipient.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbTail), recipient.sid, recipient.ctx)
	if err != nil {
		t.Fatal(err)
	}
	second := refusedWitnessProbe{Subject: subject, At: time.Now()}
	if err := recipient.conn.PublishRequest(subject, reply, encode(t, listenerwire.CatchupTailRequest{RequestID: newRequestID()})); err != nil {
		t.Fatal(err)
	}
	if err := recipient.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	ctx, cancel = context.WithTimeout(testnats.Context(t), startNoAnswerWait)
	answer, err = subscription.NextMsgWithContext(ctx)
	cancel()
	second.Answered = time.Now()
	second.NoResponder = errors.Is(err, natsgo.ErrNoResponders)
	if err != nil {
		second.Error = err.Error()
	}
	if answer != nil {
		second.AnswerSubject, second.Header, second.Data = answer.Subject, answer.Header, answer.Data
		second.NoResponder = second.NoResponder || answer.Header.Get("Status") == "503" && len(answer.Data) == 0
	}
	return []refusedWitnessProbe{first, second}
}

func refusedWitnessRecipient(t *testing.T, recipient *client) serverExpirySocket {
	t.Helper()
	cid, err := recipient.conn.GetClientID()
	if err != nil {
		t.Fatal(err)
	}
	return serverExpirySocket{
		Name: recipient.conn.Opts.Name, Server: recipient.conn.ConnectedServerId(),
		ServerName: recipient.conn.ConnectedServerName(), Client: cid, Reconnects: recipient.conn.Stats().Reconnects,
	}
}
