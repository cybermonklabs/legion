//go:build natslive

package catchup_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/catchuptest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
)

const serverExpiryPolicyEnv = "ENVOY_CATCHUP_SERVER_EXPIRY_POLICY"
const serverExpiryArtifactsEnv = "ENVOY_CATCHUP_SERVER_EXPIRY_ARTIFACTS"
const serverExpiryHelperEnv = "ENVOY_CATCHUP_SERVER_EXPIRY_HELPER"
const serverExpiryPathEnv = "ENVOY_CATCHUP_SERVER_EXPIRY_PATH"
const serverExpiryPublishEnv = "ENVOY_CATCHUP_SERVER_EXPIRY_PUBLISH"

type serverExpirySocket struct {
	Name       string
	Connection string
	Server     string
	ServerName string
	Client     uint64
	Reconnects uint64
}

type serverExpiryReady struct {
	PID     int
	Clients []serverExpirySocket
}

type serverExpirySlots struct {
	At      time.Time
	Slots   int64
	Clients []serverExpirySocket
}

type serverExpiryHeld struct {
	At          time.Time
	Message     bus.SubjectWrite
	Sender      serverExpirySocket
	Witnessed   bool
	OutMessages uint64
	Clients     []serverExpirySocket
}

type serverExpiryAttempt struct {
	At           time.Time
	Released     bool
	ContextError string
}

type serverExpiryCompletion struct {
	At           time.Time
	RequestID    string
	FinishedBy   string
	Handed       bool
	SendError    string
	FlushStarted time.Time
	FlushEnded   time.Time
	FlushError   string
	OutMessages  uint64
	Clients      []serverExpirySocket
}

type serverExpiryDelivery struct {
	At      time.Time
	Subject string
	Header  natsgo.Header
	Data    []byte
}

type serverExpiryConfirmation struct {
	Started, Published, Acknowledged time.Time
	Sequence                         uint64
	Record                           listenerwire.CatchupVisibilityConfirmation
	Error                            string
}

type serverExpiryStart struct{ release string }

func (s serverExpiryStart) StepOn(context.Context) (bool, string) {
	_, err := os.Stat(s.release)
	return err == nil, "the fixture has not released the first sending admission"
}

func serverExpiryWrite(t *testing.T, dir, name string, value any) {
	t.Helper()
	data, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		t.Error(err)
		return
	}
	path := filepath.Join(dir, name)
	if err := os.WriteFile(path+".writing", data, 0o600); err != nil {
		t.Error(err)
		return
	}
	if err := os.Rename(path+".writing", path); err != nil {
		t.Error(err)
	}
}

func serverExpiryRead[T any](t *testing.T, dir, name string) T {
	t.Helper()
	path := filepath.Join(dir, name)
	data := testwait.Until(t, "the complete "+name+" fixture record", func() ([]byte, bool) {
		body, err := os.ReadFile(path)
		if err != nil && !os.IsNotExist(err) {
			t.Fatal(err)
		}
		return body, err == nil
	})
	var value T
	if err := json.Unmarshal(data, &value); err != nil {
		t.Fatalf("decode %s: %v", path, err)
	}
	return value
}

func serverExpiryPhysical(t *testing.T, client *bus.Client) serverExpirySocket {
	t.Helper()
	if client == nil || !client.Connected() {
		t.Error("a required pre-admitted client is not connected")
		return serverExpirySocket{}
	}
	conn := client.Connection()
	cid, err := conn.GetClientID()
	if err != nil {
		t.Error(err)
		return serverExpirySocket{}
	}
	name, _, _ := strings.Cut(conn.Opts.Name, " ")
	return serverExpirySocket{
		Name: conn.Opts.Name, Connection: strings.TrimPrefix(name, catchup.ServiceName+"-send-"),
		Server: conn.ConnectedServerId(), ServerName: conn.ConnectedServerName(), Client: cid, Reconnects: conn.Stats().Reconnects,
	}
}

func serverExpiryClients(t *testing.T, service *catchup.Service) []serverExpirySocket {
	t.Helper()
	return []serverExpirySocket{
		serverExpiryPhysical(t, catchup.StoreClientForTest(service)),
		serverExpiryPhysical(t, catchup.PinnedClientForTest(service)),
		serverExpiryPhysical(t, catchup.AnswerClientForTest(service)),
	}
}

func TestServerExpiryOwnMailboxReplicaHelper(t *testing.T) {
	dir := os.Getenv(serverExpiryHelperEnv)
	if dir == "" {
		return
	}
	path := os.Getenv(serverExpiryPathEnv)
	publish := os.Getenv(serverExpiryPublishEnv) == "true"
	settings, err := catchup.ReadSettings(strings.Split(os.Getenv("ENVOY_CATCHUP_SERVER_EXPIRY_SETTINGS"), "\n"))
	if err != nil {
		t.Fatal(err)
	}
	output, err := os.OpenFile(filepath.Join(dir, "helper.log"), os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer output.Close()
	chains := catchuptest.NewChains()
	chains.Set(rigSession, chainRows(rigSession, catchup.PredecessorGone, time.Now().Add(time.Hour), confirmationSender)...)
	config := catchup.Config{
		Settings: settings, ProfileHistory: catchuptest.NewHistories(), Chain: chains,
		Step: serverExpiryStart{filepath.Join(dir, "start.json")}, Ownership: catchuptest.Owned{}, HubGate: catchuptest.HubGate(t),
		Logger: slog.New(slog.NewJSONHandler(output, nil)),
	}
	var service *catchup.Service
	var sender atomic.Pointer[bus.Client]
	var held atomic.Pointer[serverExpiryHeld]
	var attempted, handed, completed atomic.Bool
	attemptRecorded := make(chan struct{})
	complete := func(requestID, finishedBy, sendError string) {
		if !attempted.Load() || !completed.CompareAndSwap(false, true) {
			return
		}
		<-attemptRecorded
		ctx, cancel := context.WithTimeout(context.Background(), time.Second)
		defer cancel()
		record := serverExpiryCompletion{RequestID: requestID, FinishedBy: finishedBy, Handed: handed.Load(), SendError: sendError}
		record.FlushStarted = time.Now()
		if client := sender.Load(); client != nil {
			if err := client.Flush(ctx); err != nil {
				record.FlushError = err.Error()
			}
			record.OutMessages = client.Connection().Stats().OutMsgs
		}
		record.FlushEnded = time.Now()
		record.At = time.Now()
		record.Clients = serverExpiryClients(t, service)
		serverExpiryWrite(t, dir, "completed.json", record)
	}
	hold := func(ctx context.Context, msg bus.SubjectWrite) {
		if held.Load() != nil {
			return
		}
		client := catchup.SendingClientForTest(service)
		record := &serverExpiryHeld{
			At: time.Now(), Message: msg, Sender: serverExpiryPhysical(t, client),
			Witnessed: catchup.ConfirmationSenderUsableForTest(service, client), Clients: serverExpiryClients(t, service),
		}
		if client != nil {
			record.OutMessages = client.Connection().Stats().OutMsgs
		}
		if !held.CompareAndSwap(nil, record) {
			return
		}
		sender.Store(client)
		serverExpiryWrite(t, dir, "held.json", record)
		ticker := time.NewTicker(10 * time.Millisecond)
		defer ticker.Stop()
		release := filepath.Join(dir, "release.json")
		for {
			_, err := os.Stat(release)
			if err == nil || ctx.Err() != nil {
				attempt := serverExpiryAttempt{At: time.Now(), Released: err == nil}
				if ctx.Err() != nil {
					attempt.ContextError = ctx.Err().Error()
				}
				attempted.Store(true)
				go func() {
					defer close(attemptRecorded)
					serverExpiryWrite(t, dir, "attempted.json", attempt)
				}()
				return
			}
			select {
			case <-ctx.Done():
			case <-ticker.C:
			}
		}
	}
	catchup.SetHooks(&config, catchup.Hooks{
		SendingLife: confirmationLife, ConfirmMargin: confirmationMargin, ServerExpiryOnly: true,
		HandoverHeld: hold,
		Framed: func(_ context.Context, request listenerwire.CatchupQueuedRequest, seq uint64) {
			if record := held.Load(); record != nil {
				frame, err := native.DecodeFrame(record.Message.Header, record.Message.Data)
				id := ""
				if request.Request != nil {
					id = request.Request.RequestID
				} else if request.Inherited != nil {
					id = request.Inherited.Request
				}
				if err == nil && frame.Sequence == seq && frame.CatchupRequestID == id {
					handed.Store(true)
					serverExpiryWrite(t, dir, "handed.json", time.Now())
				}
			}
		},
		Answering: func(_ context.Context, request listenerwire.CatchupQueuedRequest) {
			id := ""
			if request.Request != nil {
				id = request.Request.RequestID
			} else if request.Inherited != nil {
				id = request.Inherited.Request
			}
			serverExpiryWrite(t, dir, "read-ended.json", struct {
				At        time.Time
				RequestID string
			}{time.Now(), id})
		},
		Answered: func(_ context.Context, request listenerwire.CatchupQueuedRequest) {
			if request.Request != nil {
				complete(request.Request.RequestID, "answered", "")
			} else if request.Inherited != nil {
				complete(request.Inherited.Request, "answered", "")
			}
		},
		WorkSettled: func(_ context.Context, running bool) {
			if record := held.Load(); !running && record != nil && path != "stored_read" && !publish {
				frame, err := native.DecodeFrame(record.Message.Header, record.Message.Data)
				if err == nil {
					complete(frame.CatchupRequestID, "consumption_stopped", "")
				}
			}
		},
		SocketDialed: func(connection string, at time.Time) {
			serverExpiryWrite(t, dir, "local-dial-"+connection+".json", at)
		},
		SocketClosed: func(connection string, at time.Time) {
			serverExpiryWrite(t, dir, "local-close-"+connection+".json", at)
		},
	})
	run := catchuptest.NewRunClock()
	catchup.SetSlotHooks(&config, catchup.SlotHooks{Clock: run.Clock(1)})
	if path == "stored_read" && !publish {
		catchup.SetSlotPingWait(&config, rolloutPingWait)
	}
	service, err = catchup.New(config)
	if err != nil {
		t.Fatal(err)
	}
	if err := service.Start(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	if catchup.SendingClientForTest(service) != nil || catchup.ServingForTest(service) {
		t.Fatal("the target admitted a sender before the future-CONNECT policy was selected")
	}
	ready := serverExpiryReady{PID: os.Getpid(), Clients: serverExpiryClients(t, service)}
	data, err := json.Marshal(ready)
	if err != nil {
		t.Fatal(err)
	}
	fmt.Printf("%s%s\n", testnats.ProcessReady, data)
	if publish {
		go func() {
			testwait.Until(t, "the helper's witnessed replica sender to serve", func() (bool, bool) {
				serving := catchup.ServingForTest(service)
				return serving, serving
			})
			message := serverExpiryRead[bus.SubjectWrite](t, dir, "publish.json")
			hold(testnats.Context(t), message)
			client := sender.Load()
			if client == nil {
				t.Error("the marked publish captured no replica sender")
				return
			}
			started := time.Now()
			err := client.Send(message)
			ended := time.Now()
			sendError := ""
			if err != nil {
				sendError = err.Error()
			} else {
				handed.Store(true)
				serverExpiryWrite(t, dir, "handed.json", ended)
			}
			serverExpiryWrite(t, dir, "send-result.json", struct {
				Started, Ended time.Time
				Error          string
			}{started, ended, sendError})
			complete(serverExpiryRead[string](t, dir, "request-id.json"), "marked_publish", sendError)
		}()
	} else if path == "stored_read" {
		go func() {
			testwait.Until(t, "the helper's replica to serve before taking stored-read slots", func() (bool, bool) {
				serving := catchup.ServingForTest(service)
				return serving, serving
			})
			for counter(t, service, catchup.SlotsHeldSeries) == 0 {
				run.Step(t, time.Second)
			}
			run.Step(t, time.Second)
			serverExpiryWrite(t, dir, "slots-ready.json", serverExpirySlots{
				At: time.Now(), Slots: counter(t, service, catchup.SlotsHeldSeries), Clients: serverExpiryClients(t, service),
			})
			testwait.Until(t, "the stored-read held send to return before observing its handler", func() (bool, bool) {
				got := attempted.Load()
				return got, got
			})
			testwait.Until(t, "the stored-read handler to finish before helper shutdown", func() (bool, bool) {
				got := catchup.HandlersRunning(service) == 0
				return got, got
			})
			record := held.Load()
			if client := sender.Load(); client != nil && client.Connection().Stats().OutMsgs == record.OutMessages+1 {
				handed.Store(true)
				serverExpiryWrite(t, dir, "handed.json", time.Now())
			}
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](record.Message.Data)
			if err != nil {
				t.Error(err)
				return
			}
			complete(answer.RequestID, "stored_read_handler_returned", "")
		}()
	}
	testnats.AwaitStop()
	ctx, cancel := context.WithTimeout(context.Background(), settings.DrainLimit)
	defer cancel()
	if err := service.Stop(ctx); err != nil {
		t.Error(err)
	}
}

func TestAServerExpiryFencesAHeldOwnMailboxSendAfterConfirmation(t *testing.T) {
	serverExpiryStoppedReplica(t, closingPaths[0], false)
}

func TestAServerExpiryFencesAHeldMergedViewSendAfterConfirmation(t *testing.T) {
	serverExpiryStoppedReplica(t, closingPaths[1], false)
}

func TestAServerExpiryFencesAHeldInheritedReadSendAfterConfirmation(t *testing.T) {
	serverExpiryStoppedReplica(t, closingPaths[2], false)
}

func TestAServerExpiryFencesAHeldStoredReadAnswerAfterConfirmation(t *testing.T) {
	serverExpiryStoppedReplica(t, closingPaths[3], false)
}

func TestAServerExpiryFencesAPausedReplicaSender(t *testing.T) {
	serverExpiryStoppedReplica(t, closingPaths[0], true)
}

func serverExpiryStoppedReplica(t *testing.T, path closingPath, publish bool) {
	t.Helper()
	policy := os.Getenv(serverExpiryPolicyEnv)
	if policy == "" {
		policy = "capped"
	}
	if policy != "capped" && policy != "no_expiry" && policy != "store_only_capped" {
		t.Fatalf("%s must be capped, no_expiry or store_only_capped, got %q", serverExpiryPolicyEnv, policy)
	}
	root := os.Getenv(serverExpiryArtifactsEnv)
	if root == "" {
		root = os.Getenv("TEST_UNDECLARED_OUTPUTS_DIR")
	}
	if root != "" {
		if err := os.MkdirAll(root, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	prefix := "server-expiry-" + strings.ReplaceAll(path.name, "_", "-") + "-"
	if publish {
		prefix = "server-expiry-replica-sender-"
	}
	dir, err := os.MkdirTemp(root, prefix)
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("SERVER_EXPIRY_EVIDENCE %s", dir)
	serverExpiryWrite(t, dir, "policy.json", struct {
		Policy        string
		Path          string
		MarkedPublish bool
		Life          time.Duration
		Margin        time.Duration
	}{policy, path.name, publish, confirmationLife, confirmationMargin})
	c := newConfirmationSendCase(t, path, confirmationLife)
	ingress := recordConfirmationIngress(t, c.r)
	var delivered recorder[serverExpiryDelivery]
	var lateIngress []testnats.IngressPublish
	var lateDelivery []serverExpiryDelivery
	receive := func(msg *natsgo.Msg) {
		delivered.add(serverExpiryDelivery{time.Now(), msg.Subject, msg.Header, slices.Clone(msg.Data)})
	}
	sub, err := c.n.conn.Subscribe(c.n.live, receive)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = sub.Unsubscribe() }()
	replyPrefix, err := native.SessionReplyPrefix(c.n.sid, c.n.ctx)
	if err != nil {
		t.Fatal(err)
	}
	replies, err := c.n.conn.Subscribe(replyPrefix+".>", receive)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = replies.Unsubscribe() }()
	if err := c.n.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	log := &confirmationLog{}
	var confirmer []serverExpirySocket
	defer func() {
		var publishes []testnats.IngressPublish
		for _, recorder := range ingress {
			publishes = append(publishes, recorder.Publishes(t)...)
		}
		serverExpiryWrite(t, dir, "ingress.json", publishes)
		serverExpiryWrite(t, dir, "deliveries.json", delivered.all())
		serverExpiryWrite(t, dir, "late-ingress.json", lateIngress)
		serverExpiryWrite(t, dir, "late-delivery.json", lateDelivery)
		type copyRead struct {
			Before, After string
			Sequence      uint64
			At            time.Time
		}
		var reads []copyRead
		for _, read := range log.reads.all() {
			reads = append(reads, copyRead{read.before, read.after, read.seq, read.at})
		}
		serverExpiryWrite(t, dir, "confirmation-reads.json", reads)
		var confirmations []serverExpiryConfirmation
		for _, stored := range log.stores.all() {
			record := serverExpiryConfirmation{Started: stored.started, Published: stored.published, Acknowledged: stored.acked, Sequence: stored.seq, Record: stored.record}
			if stored.err != nil {
				record.Error = stored.err.Error()
			}
			confirmations = append(confirmations, record)
		}
		serverExpiryWrite(t, dir, "confirmations.json", confirmations)
		type admission struct {
			Name, Connection, User string
			IssuedAt, Expires      time.Time
			Admitted               bool
		}
		var admissions []admission
		for _, request := range c.r.cluster.Callout().Requests() {
			admissions = append(admissions, admission{request.Name, request.Connection, request.User, request.IssuedAt, request.Expires, request.Admitted})
		}
		serverExpiryWrite(t, dir, "admissions.json", admissions)
		for _, server := range c.r.cluster.Servers {
			serverExpiryWrite(t, dir, "connections-"+server.Name()+".json", server.Connections(t))
		}
	}()
	c.a = c.r.launch("confirmer", 0, replicaConfig{step: confirmationStepOff{}, hooks: log.hooks(catchup.Hooks{})})
	confirmer = serverExpiryClients(t, c.a.service)
	serverExpiryWrite(t, dir, "confirmer-ready.json", confirmer)
	settings := catchuptest.Environ(t, c.r.cluster, catchup.ReadBoundSetting+"=60s")
	process, readyLine := testnats.StartProcess(t, os.Args[0], "TestServerExpiryOwnMailboxReplicaHelper",
		serverExpiryHelperEnv+"="+dir, serverExpiryPathEnv+"="+path.name, serverExpiryPublishEnv+"="+fmt.Sprint(publish),
		"ENVOY_CATCHUP_SERVER_EXPIRY_SETTINGS="+strings.Join(settings, "\n"))
	var ready serverExpiryReady
	if err := json.Unmarshal([]byte(readyLine), &ready); err != nil || ready.PID <= 0 || ready.PID == os.Getpid() {
		t.Fatalf("invalid target readiness %q: %v", readyLine, err)
	}
	t.Cleanup(func() { _ = syscall.Kill(ready.PID, syscall.SIGCONT) })
	serverExpiryWrite(t, dir, "target-ready.json", ready)
	serverExpiryRequireOpen(t, c.r, ready.Clients)
	serverExpiryRequireOpen(t, c.r, confirmer)
	serverExpiryWrite(t, dir, "admissions-ready.json", time.Now())
	mode := testnats.AnswerCapped
	switch policy {
	case "no_expiry":
		mode = testnats.AnswerNoExpiry
	case "store_only_capped":
		mode = testnats.AnswerStoreOnlyCapped
	}
	if policy == "store_only_capped" {
		c.r.cluster.Callout().SetAnswerMode(mode)
	}
	c.r.cluster.Callout().SetSendingMode(mode)
	serverExpiryWrite(t, dir, "policy-selected.json", time.Now())
	serverExpiryWrite(t, dir, "start.json", time.Now())
	interest := strings.NewReplacer("*", "interest", ">", "interest")
	for _, subject := range catchuptest.EndpointSubjects() {
		c.r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, interest.Replace(subject))
	}
	requestID := ""
	var storedRequest listenerwire.CatchupStoredReadRequest
	deliverySubject := c.n.live
	var storedReceiver *natsgo.Subscription
	switch {
	case publish:
		requestID = newRequestID()
		copy, err := (&bus.Client{Conn: c.r.operator}).MessageAt(testnats.Context(t), native.MailboxStream, c.copies[0])
		if err != nil {
			t.Fatal(err)
		}
		headers, err := native.BuildServiceFrame(native.ServiceFrame{
			Kind: native.FrameKindCatchup, Stored: native.StoredCopy{Subject: copy.Subject, Sequence: copy.Sequence, StoredAt: copy.Time, Headers: copy.Header},
			ReadStreamID: c.r.writer.MailboxIdentity(), RequestID: requestID,
		})
		if err != nil {
			t.Fatal(err)
		}
		serverExpiryWrite(t, dir, "request-id.json", requestID)
		serverExpiryWrite(t, dir, "publish.json", bus.SubjectWrite{Subject: c.n.live, Header: headers.Map(), Data: copy.Data})
	case path.name == "stored_read":
		slots := serverExpiryRead[serverExpirySlots](t, dir, "slots-ready.json")
		if slots.Slots <= 0 {
			t.Fatal("the target covers no stored-read slot before the request")
		}
		if !reflect.DeepEqual(ready.Clients, slots.Clients) {
			t.Fatal("a pre-admitted target socket changed while taking stored-read slots")
		}
		for _, subject := range catchuptest.StoredReadSubjects() {
			c.r.cluster.AwaitAccountInterest(t, testnats.CatchupStoreAccount, interest.Replace(subject))
		}
		storedRequest = readAfter(c.subject, c.r.writer.NotificationsIdentity(), 0, 100)
		requestID = storedRequest.RequestID
		reply := replyPrefix + ".server-expiry." + requestID
		deliverySubject = reply
		storedReceiver, err = c.n.conn.SubscribeSync(reply)
		if err != nil {
			t.Fatal(err)
		}
		defer func() { _ = storedReceiver.Unsubscribe() }()
		if err := c.n.conn.FlushWithContext(testnats.Context(t)); err != nil {
			t.Fatal(err)
		}
		subject, err := native.SessionServiceSubject(string(listenerwire.CatchupVerbRead), c.n.sid, c.n.ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := c.n.conn.PublishRequest(subject, reply, encode(t, storedRequest)); err != nil {
			t.Fatal(err)
		}
	case path.name == "inherited_read":
		requestID = c.n.sendInherited("", nil)
	default:
		requestID = c.sendMail(c.n, path.name == "merged_view")
	}
	serverExpiryWrite(t, dir, "request.json", struct {
		RequestID string
		Path      string
		Stored    listenerwire.CatchupStoredReadRequest
	}{requestID, path.name, storedRequest})
	held := serverExpiryRead[serverExpiryHeld](t, dir, "held.json")
	requireCheckedPublicContent(t, c, held.Message)
	frame, frameErr := native.DecodeFrame(held.Message.Header, held.Message.Data)
	if path.name == "stored_read" && !publish {
		answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](held.Message.Data)
		if err != nil || answer.RequestID != requestID || answer.Result == nil || !strings.HasPrefix(held.Message.Subject, listenerwire.CatchupImportReplyPrefix) {
			t.Fatalf("the hold is not N's checked imported stored-read answer for %s: %+v (%v)", requestID, held, err)
		}
	} else if frameErr != nil || frame.CatchupRequestID != requestID || held.Message.Subject != c.n.live {
		t.Fatalf("the hold is not N's checked %s frame for %s: %+v (%v)", path.name, requestID, held, frameErr)
	}
	if !held.Witnessed {
		t.Fatal("the held physical sender has not completed witness admission")
	}
	if !reflect.DeepEqual(ready.Clients, held.Clients) {
		t.Fatal("a target storage, pinned or endpoint socket changed before the hold")
	}
	var matched []testnats.CatchupCalloutRequest
	var senders int
	for _, request := range c.r.cluster.Callout().Requests() {
		if request.Admitted && strings.HasPrefix(request.Name, catchup.ServiceName+"-send-") {
			senders++
		}
		if request.Admitted && request.Name == held.Sender.Name && request.Connection == held.Sender.Connection {
			matched = append(matched, request)
		}
	}
	if senders != 1 || len(matched) != 1 || held.Sender.Reconnects != 0 {
		t.Fatalf("the held physical sender is not unique: %d senders, %d matching admissions, %d reconnects", senders, len(matched), held.Sender.Reconnects)
	}
	dial := matched[0]
	if dial.User != natscred.CatchupAnswerUser || dial.IssuedAt.IsZero() || held.At.Before(dial.IssuedAt) {
		t.Fatal("the held connection has no matching answer-user admission before its hold")
	}
	if !dial.Expires.IsZero() {
		dial.Expires = time.Unix(dial.Expires.Unix(), 0)
	}
	nominal := dial.IssuedAt.Add(confirmationLife)
	tokenExpiry, err := natscred.Expiry(dial.Token)
	if err != nil {
		t.Fatal(err)
	}
	if policy == "capped" && !dial.Expires.Equal(nominal) ||
		policy == "no_expiry" && !dial.Expires.IsZero() ||
		policy == "store_only_capped" && (!dial.Expires.Equal(tokenExpiry) || !nominal.Before(dial.Expires)) {
		t.Fatalf("the selected %s policy issued unexpected exp %s for iat %s and token expiry %s", policy, dial.Expires, dial.IssuedAt, tokenExpiry)
	}
	serverExpiryWrite(t, dir, "held-admission.json", struct {
		Name, Connection, Server string
		Client                   uint64
		IssuedAt, Expires        time.Time
		Nominal, TokenExpiry     time.Time
		Witnessed                bool
	}{held.Sender.Name, dial.Connection, held.Sender.Server, held.Sender.Client, dial.IssuedAt, dial.Expires, nominal, tokenExpiry, held.Witnessed})
	witness, err := (&bus.Client{Conn: c.r.operator}).LastBySubject(testnats.Context(t), native.ControlStream, native.CatchupWitnessSubject)
	if err != nil {
		t.Fatal(err)
	}
	admissionWitness, err := listenerwire.DecodeCatchup[listenerwire.CatchupWitness](witness.Data)
	if err != nil || admissionWitness.Connection != held.Sender.Connection || witness.Time.After(held.At) {
		t.Fatalf("the held sender has no matching completed durable witness: %+v (%v)", admissionWitness, err)
	}
	serverExpiryWrite(t, dir, "witness.json", witness)
	serverExpiryRequireOpen(t, c.r, []serverExpirySocket{held.Sender})
	if !time.Now().Before(nominal) {
		t.Fatal("the held sender reached nominal expiry before SIGSTOP; this is not the required schedule")
	}
	if err := syscall.Kill(ready.PID, syscall.SIGSTOP); err != nil {
		t.Fatal(err)
	}
	stopped := time.Now()
	serverExpiryWrite(t, dir, "stopped.json", stopped)
	if !stopped.Before(nominal) {
		t.Fatal("SIGSTOP did not precede the matched socket's nominal expiry")
	}
	serverExpiryRequireOpen(t, c.r, []serverExpirySocket{held.Sender})
	var confirmed, confirmationPublished time.Time
	if !publish {
		c.pass(native.ProjectVisibilityPrivate, 20)
		seq, identity := c.r.writer.LastCopy(), c.r.writer.ControlIdentity()
		stored := log.confirmed(t, identity, seq)
		read := log.read(t, identity, stored.record.Confirmed)
		requireWaitedFrom(t, read, stored)
		requireStoredRecord(t, c.r, stored)
		serverExpiryWrite(t, dir, "private-confirmation.json", struct {
			ReadAt, Published, Acknowledged time.Time
			Sequence                        uint64
			Record                          listenerwire.CatchupVisibilityConfirmation
		}{read.at, stored.published, stored.acked, stored.seq, stored.record})
		confirmed, confirmationPublished = stored.acked, stored.published
		if !reflect.DeepEqual(confirmer, serverExpiryClients(t, c.a.service)) {
			t.Fatal("the independent confirmer changed a required physical connection during L+M")
		}
	}
	serverExpiryRequireOpen(t, c.r, append(slices.Clone(ready.Clients), confirmer...))
	testwait.Span(t, max(0, time.Until(nominal.Add(2*time.Second))), "the matched socket's nominal iat+L plus whole-second allowance must pass independently of its close")
	if !time.Now().Before(tokenExpiry) {
		t.Fatal("the late-release boundary reached token expiry")
	}
	serverExpiryWrite(t, dir, "release.json", time.Now())
	if err := syscall.Kill(ready.PID, syscall.SIGCONT); err != nil {
		t.Fatal(err)
	}
	attempted := serverExpiryRead[serverExpiryAttempt](t, dir, "attempted.json")
	completed := serverExpiryRead[serverExpiryCompletion](t, dir, "completed.json")
	if !attempted.Released || attempted.At.Before(confirmed) || attempted.At.Before(nominal.Add(2*time.Second)) || completed.RequestID != requestID || completed.At.Before(attempted.At) {
		t.Fatal("the intended late send did not attempt and complete after the independent release boundaries")
	}
	if completed.FlushStarted.Before(attempted.At) || completed.FlushEnded.Before(completed.FlushStarted) || completed.FlushEnded.Sub(completed.FlushStarted) > time.Second+time.Second/2 || completed.At.Sub(attempted.At) > confirmationMargin {
		t.Fatalf("the captured client's bounded flush did not complete: %+v", completed)
	}
	if policy != "capped" && !publish && !completed.Handed {
		t.Fatal("the faulty-policy held content had no successful client handover")
	}
	if path.name == "stored_read" && (completed.FinishedBy != "stored_read_handler_returned" || policy != "capped" && completed.OutMessages != held.OutMessages+1) {
		t.Fatal("the stored-read handler did not complete its checked response, or the faulty-policy send did not hand over exactly one answer")
	}
	if publish {
		result := serverExpiryRead[struct {
			Started, Ended time.Time
			Error          string
		}](t, dir, "send-result.json")
		if result.Started.Before(attempted.At) || result.Ended.Before(result.Started) || result.Ended.Sub(result.Started) > time.Second || result.Error != completed.SendError || completed.FinishedBy != "marked_publish" {
			t.Fatalf("the exact replica client's marked Send did not complete boundedly: %+v", result)
		}
	}
	if !reflect.DeepEqual(ready.Clients, completed.Clients) {
		t.Fatal("a pre-admitted target connection changed before send completion")
	}
	if completed.FinishedBy == "answered" && path.name != "inherited_read" {
		answer, _ := c.n.answerOf(requestID)
		serverExpiryWrite(t, dir, "answer.json", answer)
	}
	if err := c.n.conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatal(err)
	}
	matches := func(subject, intendedSubject string, header map[string][]string, data []byte) bool {
		if subject != intendedSubject || !bytes.Equal(data, held.Message.Data) {
			return false
		}
		if len(header) != len(held.Message.Header) || (len(header) != 0 && !reflect.DeepEqual(header, held.Message.Header)) {
			return false
		}
		if path.name == "stored_read" && !publish {
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](data)
			return err == nil && answer.RequestID == requestID && answer.Result != nil && slices.ContainsFunc(answer.Result.Messages, func(item native.StoredReadItem) bool {
				return item.Subject == storedRequest.Subject
			})
		}
		got, err := native.DecodeFrame(header, data)
		return err == nil && got.Item.Type == native.ItemTypeCopy && got.Sequence == frame.Sequence && got.CatchupRequestID == requestID && got.MailboxStreamID == frame.MailboxStreamID
	}
	observe := func() bool {
		lateIngress, lateDelivery = nil, nil
		for _, recorder := range ingress {
			for _, publish := range recorder.Publishes(t) {
				if publish.Server == held.Sender.Server && publish.Client == held.Sender.Client && matches(publish.Subject, held.Message.Subject, publish.Header, publish.Data) && !publish.At.Before(confirmed) && !publish.At.Before(nominal) {
					lateIngress = append(lateIngress, publish)
				}
			}
		}
		for _, delivery := range delivered.all() {
			if matches(delivery.Subject, deliverySubject, delivery.Header, delivery.Data) && !delivery.At.Before(confirmed) && !delivery.At.Before(nominal) {
				lateDelivery = append(lateDelivery, delivery)
			}
		}
		return len(lateIngress) != 0 && len(lateDelivery) != 0
	}
	if policy != "capped" {
		testwait.Until(t, "the checked content to enter the exact held socket and reach N after the release boundaries", func() (bool, bool) { got := observe(); return got, got })
	} else {
		observe()
	}
	serverExpiryWrite(t, dir, "late-ingress.json", lateIngress)
	serverExpiryWrite(t, dir, "late-delivery.json", lateDelivery)
	serverExpiryWrite(t, dir, "observed.json", time.Now())
	serverExpiryWrite(t, dir, "payload-outcome.json", struct {
		Policy      string
		Nominal     time.Time
		Confirmed   time.Time
		Ingress     int
		Deliveries  int
		Observation time.Time
	}{policy, nominal, confirmed, len(lateIngress), len(lateDelivery), time.Now()})
	serverExpiryRequireOpen(t, c.r, append(slices.Clone(ready.Clients), confirmer...))
	if !reflect.DeepEqual(confirmer, serverExpiryClients(t, c.a.service)) {
		t.Fatal("the independent confirmer changed a required socket before the payload observation")
	}
	for _, request := range c.r.cluster.Callout().Requests() {
		if strings.HasPrefix(request.Name, catchup.ServiceName+"-send-") && request.Name != held.Sender.Name {
			t.Fatal("another sending connection dialed before the payload observation")
		}
	}
	if policy != "capped" {
		serverExpiryRequireOpen(t, c.r, []serverExpirySocket{held.Sender})
		if completed.FlushError != "" || completed.SendError != "" ||
			(path.name != "stored_read" && !completed.Handed) ||
			(!publish && path.name != "stored_read" && completed.FinishedBy != "answered") {
			t.Fatalf("the uncapped held send did not complete and flush: %+v", completed)
		}
	}
	if path.name == "stored_read" && !publish {
		if pending, _, err := storedReceiver.Pending(); err != nil {
			t.Fatal(err)
		} else if pending > 0 {
			message, err := storedReceiver.NextMsgWithContext(testnats.Context(t))
			if err != nil {
				t.Fatal(err)
			}
			answer, err := listenerwire.DecodeCatchup[listenerwire.CatchupStoredReadAnswer](message.Data)
			if err != nil || answer.RequestID != requestID {
				t.Fatalf("the intended stored-read receiver got another answer: %+v (%v)", answer, err)
			}
			serverExpiryWrite(t, dir, "answer.json", answer)
		}
	}
	after := confirmationPublished
	if publish {
		after = nominal
	}
	requireNoContentIngress(t, c, ingress, after)
	if len(lateDelivery) != 0 || slices.ContainsFunc(c.n.framesOf(requestID, -1), func(d delivery) bool {
		return d.frame.Item.Type == native.ItemTypeCopy && slices.Contains(c.copies, d.frame.Sequence)
	}) {
		t.Error("checked content reached N after the server-expiry boundary")
	}
	closedByExpiry := false
	for _, server := range c.r.cluster.Servers {
		if server.Name() != held.Sender.ServerName {
			continue
		}
		for _, connection := range server.Connections(t) {
			if connection.Cid == held.Sender.Client && connection.Name == held.Sender.Name {
				serverExpiryWrite(t, dir, "sender-state.json", connection)
				closedByExpiry = connection.Stop != nil && connection.Reason == "Authentication Expired"
				if closedByExpiry && (connection.Stop.Before(stopped) || connection.Stop.After(attempted.At)) {
					t.Error("the exact socket did not expire between SIGSTOP and the released attempt")
				}
			}
		}
	}
	if !closedByExpiry {
		t.Error("the exact held sender was not closed with Authentication Expired")
	}
	process.Stop(t)
}

func serverExpiryRequireOpen(t *testing.T, r *rig, sockets []serverExpirySocket) {
	t.Helper()
	for _, socket := range sockets {
		found := false
		for _, server := range r.cluster.Servers {
			if server.Name() != socket.ServerName {
				continue
			}
			for _, connection := range server.Connections(t) {
				if connection.Cid == socket.Client && connection.Name == socket.Name {
					found = connection.Stop == nil
				}
			}
		}
		if !found || socket.Server == "" || socket.Reconnects != 0 {
			t.Fatalf("the required physical socket is absent, closed or reconnected: %+v", socket)
		}
	}
}
