//go:build unix

package natscallout

import (
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/topology"
)

const operatorToken = string(config.NATSOperator) + "-token"

// storeHub is a server with every store account that the containment step declares, each with
// JetStream and an observer of the test that may do everything in that account alone. CLIENTS, the
// callout account, imports from JETSTREAM the two calls that this file sends from there, and
// $JS.API.INFO, without which the server answers an account that has no JetStream itself.
type storeHub struct {
	url       string
	keys      testnats.CalloutKeys
	observers map[string]string
}

// startStoreHub starts a storeHub whose server carries tags.
func startStoreHub(t *testing.T, tags ...string) *storeHub {
	t.Helper()
	h := &storeHub{keys: testnats.NewCalloutKeys(t), observers: map[string]string{}}
	crossings := []string{"$JS.API.INFO", "$JS.API.STREAM.INFO.ENVOY_NOTIFICATIONS", "$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.>"}
	var exports, imports []string
	for _, subject := range crossings {
		exports = append(exports, fmt.Sprintf("{ service: %q }", subject))
		imports = append(imports, fmt.Sprintf("{ service: { account: \"JETSTREAM\", subject: %q } }", subject))
	}
	static := []string{fmt.Sprintf("%q", h.keys.ServicePublic)}
	var accounts strings.Builder
	for _, account := range declaredLayout(t, natslayout.StepContainment).StoreAccounts() {
		seed, public := testnats.User(t)
		h.observers[account.Name] = seed
		static = append(static, fmt.Sprintf("%q", public))
		fmt.Fprintf(&accounts, "  %q {\n    jetstream: enabled\n    users: [ { nkey: %q } ]\n", account.Name, public)
		if account.Name == "JETSTREAM" {
			fmt.Fprintf(&accounts, "    exports: [ %s ]\n", strings.Join(exports, ", "))
		}
		accounts.WriteString("  }\n")
	}
	quoted := mapped(tags, func(tag string) string { return fmt.Sprintf("%q", tag) })
	text := fmt.Sprintf(`jetstream {}
server_tags: [ %s ]
accounts {
%s  "CLIENTS" {
    users: [ { nkey: %q, permissions: { publish: { allow: ["$SYS._INBOX.>"] }, subscribe: { allow: ["$SYS.REQ.USER.AUTH"] } } } ]
    imports: [ %s ]
  }
}
authorization {
  timeout: %d
  auth_callout {
    issuer: %q
    account: "CLIENTS"
    auth_users: [ %s ]
    xkey: %q
  }
}
`, strings.Join(quoted, ", "), accounts.String(), h.keys.ServicePublic, strings.Join(imports, ", "),
		testnats.CalloutAuthTimeout, h.keys.IssuerPublic, strings.Join(static, ", "), h.keys.XKeyPublic)
	_, h.url = testnats.StartConfig(t, text, []string{"-js"}, false, testnats.AwaitSeed(h.keys.ServiceSeed))
	return h
}

// answeredBy starts the auth service of the hub at url, which decides as r does.
func answeredBy(t *testing.T, r *placementRig, url string, keys testnats.CalloutKeys) {
	t.Helper()
	settings := serviceSettings(t, url, keys)
	settings.Services = r.services
	settings.Account = config.GlobalNATSAccount
	startServiceWith(t, settings, r.deps, Decide)
}

func (h *storeHub) observer(t *testing.T, account string) *nats.Conn {
	t.Helper()
	conn, err := testnats.ConnectSeed(t, h.url, h.observers[account])
	require.NoError(t, err, "the observer of %s", account)
	t.Cleanup(conn.Close)
	testnats.AwaitJetStream(t, conn)
	return conn
}

func (h *storeHub) operator(t *testing.T, account string) *operatorConn {
	t.Helper()
	conn := connectWith(t, h.url, nats.UserInfo(natslayout.OperatorUser(account), operatorToken), natsgrant.OperatorInbox)
	require.Equal(t, account, testnats.ConnAccount(t, conn.Conn))
	return conn
}

// refusedSignIn requires the server to refuse the sign-in of user with password.
func refusedSignIn(t *testing.T, url, user, password string) {
	t.Helper()
	conn, err := nats.Connect(url, nats.UserInfo(user, password), nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())
	if err == nil {
		conn.Close()
	}
	require.ErrorIs(t, err, nats.ErrAuthorization, "the sign-in of %s", user)
}

// seedStream makes stream with subjects under lane and stores count messages on lane.fixture, each
// with its own number as its text.
func seedStream(t *testing.T, observer *nats.Conn, stream, lane string, count int) {
	t.Helper()
	js, err := observer.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	_, err = js.AddStream(&nats.StreamConfig{Name: stream, Subjects: []string{lane + ".>"}, Storage: nats.MemoryStorage})
	require.NoError(t, err)
	for number := 1; number <= count; number++ {
		ack, err := js.Publish(lane+".fixture", []byte(fmt.Sprint(number)))
		require.NoError(t, err)
		require.EqualValues(t, number, ack.Sequence)
	}
}

func consumerAt(name, filter string, start uint64) nats.ConsumerConfig {
	return nats.ConsumerConfig{Durable: name, FilterSubject: filter, AckPolicy: nats.AckExplicitPolicy, AckWait: time.Hour, MaxAckPending: 17,
		DeliverPolicy: nats.DeliverByStartSequencePolicy, OptStartSeq: start}
}

func createBody(stream string, config nats.ConsumerConfig) map[string]any {
	return map[string]any{"stream_name": stream, "config": config}
}

// granted is the answer to a request that o's grant allows. A refusal of its subject fails the test at
// once and names it, since the server sends no answer to a request that it refuses.
func (o *operatorConn) granted(t *testing.T, subject string, body any) apiAnswer {
	t.Helper()
	payload := encoded(t, body)
	var msg *nats.Msg
	o.answers(t, subject, func(ctx context.Context) (err error) {
		msg, err = o.RequestWithContext(ctx, subject, payload)
		return err
	})
	answer := apiAnswer{raw: msg.Data}
	require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s answered %q", subject, msg.Data)
	require.Nil(t, answer.Error, "%s was answered: %s", subject, answer.raw)
	return answer
}

// consumerState is what the observer reads of a consumer, as comparableInfo gives it.
func consumerState(t *testing.T, observer *nats.Conn, stream, name string) server.ConsumerInfo {
	t.Helper()
	return stateIn(t, succeeds(t, observer, "$JS.API.CONSUMER.INFO."+stream+"."+name, nil), name)
}

// consumerState is what the operator reads of a consumer, as comparableInfo gives it.
func (o *operatorConn) consumerState(t *testing.T, stream, name string) server.ConsumerInfo {
	t.Helper()
	return stateIn(t, o.granted(t, "$JS.API.CONSUMER.INFO."+stream+"."+name, nil), name)
}

func stateIn(t *testing.T, answer apiAnswer, name string) server.ConsumerInfo {
	t.Helper()
	var info server.ConsumerInfo
	require.NoError(t, json.Unmarshal(answer.raw, &info))
	require.Equal(t, name, info.Name)
	return comparableInfo(info)
}

// comparableInfo is info without what differs between two reads of one unchanged consumer: the time and
// the remaining pause, and the server's own version and level, which an info names and a list does not.
func comparableInfo(info server.ConsumerInfo) server.ConsumerInfo {
	info.TimeStamp, info.PauseRemaining = time.Time{}, 0
	delete(info.Config.Metadata, "_nats.ver")
	delete(info.Config.Metadata, "_nats.level")
	return info
}

func requireNoConsumer(t *testing.T, observer *nats.Conn, stream, name string) {
	t.Helper()
	answer := answered(t, observer, "$JS.API.CONSUMER.INFO."+stream+"."+name, nil)
	require.NotNil(t, answer.Error, "%s still has %s: %s", stream, name, answer.raw)
	require.Equal(t, 10014, answer.Error.ErrCode, "%s", answer.raw)
}

func pullOne(t *testing.T, conn *nats.Conn, stream, name string) *nats.Msg {
	t.Helper()
	msg, err := conn.RequestWithContext(testnats.Context(t), "$JS.API.CONSUMER.MSG.NEXT."+stream+"."+name, []byte(`{"batch":1}`))
	require.NoError(t, err)
	require.Empty(t, msg.Header.Get("Status"), "%s of %s: %v", name, stream, msg.Header)
	return msg
}

// oneOfTwoAcknowledged pulls two messages of a consumer and acknowledges the first, so that its
// delivered position, its floor and its count of pending messages all differ, and returns the second.
func oneOfTwoAcknowledged(t *testing.T, observer *nats.Conn, stream, name string) *nats.Msg {
	t.Helper()
	first := pullOne(t, observer, stream, name)
	_, err := observer.RequestWithContext(testnats.Context(t), first.Reply, []byte("+ACK"))
	require.NoError(t, err)
	second := pullOne(t, observer, stream, name)
	state := consumerState(t, observer, stream, name)
	require.Equal(t, 1, state.NumAckPending)
	require.Equal(t, state.AckFloor.Stream+1, state.Delivered.Stream)
	return second
}

// Before the hold, on a closed hub, the operator user of each store account makes every store that
// the step moves there, changes a setting of it and reads the change back, as the account's observer
// does. It deletes a store, restores it from a backup and reads every message of the copy by a snapshot,
// as it does for each store. It reaches no store of another account: the create, the update, the snapshot
// and the read of a message of one are refused by name, and its delete of one, whose subject is every
// store's, finds none in its own account. The server sends a snapshot to any address that the request
// names, and the user may subscribe to none but its own replies. On a hub in use the same users under a hold are refused the
// create, the update and the snapshot of a store that the held grant names none for, and the read of a
// message of the CI stream, and keep those of the notification stream.
func TestClosedOperatorCreatesAndUpdatesEachDestinationStore(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSOperator)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	closed := startStoreHub(t, containmentTag, closedTag)
	answeredBy(t, r, closed.url, closed.keys)
	storeOf := func(stream, storage string) map[string]any {
		return map[string]any{"name": stream, "subjects": []string{"fixture." + stream}, "storage": storage, "num_replicas": 1}
	}
	operators := map[string]*operatorConn{}
	for _, account := range declaredLayout(t, natslayout.StepContainment).StoreAccounts() {
		operator := closed.operator(t, account.Name)
		operators[account.Name] = operator
		js, err := closed.observer(t, account.Name).JetStream(testnats.MaxWait(t))
		require.NoError(t, err)
		for _, stream := range account.JetStream.Streams {
			settings := storeOf(stream, "file")
			operator.granted(t, "$JS.API.STREAM.CREATE."+stream, settings)
			settings["max_msgs"] = 7
			operator.granted(t, "$JS.API.STREAM.UPDATE."+stream, settings)
			info, err := js.StreamInfo(stream)
			require.NoError(t, err, "%s in %s", stream, account.Name)
			require.EqualValues(t, 7, info.Config.MaxMsgs, "%s in %s", stream, account.Name)
			_, err = snapshotStream(t, operator.Conn, stream)
			require.NoError(t, err, "%s in %s; the server sent:\n%s", stream, account.Name, operator.errs)
		}
		var listed struct {
			Streams []struct {
				Config struct {
					Name    string `json:"name"`
					MaxMsgs int64  `json:"max_msgs"`
				} `json:"config"`
			} `json:"streams"`
		}
		require.NoError(t, json.Unmarshal(operator.granted(t, "$JS.API.STREAM.LIST", nil).raw, &listed))
		var names []string
		for _, stream := range listed.Streams {
			names = append(names, stream.Config.Name)
			require.EqualValues(t, 7, stream.Config.MaxMsgs, "%s as the operator reads it", stream.Config.Name)
		}
		require.ElementsMatch(t, account.JetStream.Streams, names, "the stores of %s as its operator reads them", account.Name)
	}

	const mailboxes = "ENVOY_MAILBOXES"
	mover, observer := operators["MAILBOXES"], closed.observer(t, "MAILBOXES")
	mover.granted(t, "$JS.API.STREAM.DELETE."+mailboxes, nil)
	createsAfterDelete(t, mover.Conn, "$JS.API.STREAM.CREATE."+mailboxes, storeOf(mailboxes, "file"))
	js, err := observer.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	for number := range 3 {
		_, err := js.Publish("fixture."+mailboxes, []byte(fmt.Sprint(number)))
		require.NoError(t, err)
	}
	backup, err := backupStream(t, observer, mailboxes)
	require.NoError(t, err)
	mover.granted(t, "$JS.API.STREAM.DELETE."+mailboxes, nil)
	restored, err := restoreStream(t, mover.Conn, backup)
	require.NoError(t, err, "the server sent:\n%s", mover.errs)
	require.EqualValues(t, 3, restored)
	copied, err := snapshotStream(t, mover.Conn, mailboxes)
	require.NoError(t, err, "the server sent:\n%s", mover.errs)
	mover.granted(t, "$JS.API.STREAM.DELETE."+mailboxes, nil)
	restored, err = restoreStream(t, mover.Conn, copied)
	require.NoError(t, err, "the server sent:\n%s", mover.errs)
	require.EqualValues(t, 3, restored, "the messages of the operator's own snapshot of the copy")

	const interests = "KV_envoy_interests"
	mover.refused(t, "$JS.API.STREAM.CREATE."+interests, storeOf(interests, "memory"))
	mover.refused(t, "$JS.API.STREAM.UPDATE."+interests, storeOf(interests, "memory"))
	copyOf := func(operator *operatorConn) map[string]any {
		return map[string]any{"deliver_subject": operator.NewRespInbox()}
	}
	mover.refused(t, "$JS.API.STREAM.SNAPSHOT."+interests, copyOf(mover))
	mover.refused(t, "$JS.SNAPSHOT.ACK."+interests+".example", nil)
	const elsewhere = "fixture.elsewhere"
	_, err = mover.SubscribeSync(elsewhere)
	require.NoError(t, err)
	mover.errs.await(t, `Permissions Violation for Subscription to "`+elsewhere+`"`)
	for _, stream := range []string{mailboxes, interests, "ENVOY_CI_EVENTS"} {
		mover.refused(t, "$JS.API.STREAM.MSG.GET."+stream, map[string]any{"seq": 1})
	}
	missing := answered(t, mover.Conn, "$JS.API.STREAM.DELETE."+interests, nil)
	require.NotNil(t, missing.Error, "MAILBOXES' operator deleted %s: %s", interests, missing.raw)
	require.Equal(t, 10059, missing.Error.ErrCode, "%s", missing.raw)
	succeeds(t, closed.observer(t, "LEGACY"), "$JS.API.STREAM.INFO."+interests, nil)

	serving := startStoreHub(t, containmentTag)
	answeredBy(t, r, serving.url, serving.keys)
	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	for account, stream := range map[string]string{"MAILBOXES": mailboxes, "STORE": "ENVOY_CI_EVENTS"} {
		operator := serving.operator(t, account)
		operator.refused(t, "$JS.API.STREAM.CREATE."+stream, storeOf(stream, "memory"))
		operator.refused(t, "$JS.API.STREAM.UPDATE."+stream, storeOf(stream, "memory"))
		operator.refused(t, "$JS.API.STREAM.SNAPSHOT."+stream, copyOf(operator))
		operator.refused(t, "$JS.API.STREAM.MSG.GET."+stream, map[string]any{"seq": 1})
	}
	notifications := serving.operator(t, "JETSTREAM")
	notifications.granted(t, "$JS.API.STREAM.CREATE."+bus.Stream, storeOf(bus.Stream, "memory"))
	notifications.granted(t, "$JS.API.STREAM.UPDATE."+bus.Stream, storeOf(bus.Stream, "memory"))
}

// makeBarrierStores makes each of streams that takes the hold's barrier and returns the barrier of each.
// A bucket has its declared settings, or the ones of a bucket that no row declares, and holds the message
// "kept" on a key of its own.
func makeBarrierStores(t *testing.T, observer *nats.Conn, streams []string) map[string]string {
	t.Helper()
	js, err := observer.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	marks, err := topology.SessionMarks("fixture")
	require.NoError(t, err)
	declared := append(topology.Declared(), marks)
	barriers := map[string]string{}
	for _, stream := range streams {
		barrier := holdBarrierOf(stream)
		if barrier == "" {
			continue
		}
		barriers[stream] = barrier
		settings := nats.StreamConfig{Name: stream, Subjects: []string{barrier}}
		bucket, isBucket := strings.CutPrefix(stream, "KV_")
		if isBucket {
			settings = nats.StreamConfig{Name: stream, Subjects: []string{"$KV." + bucket + ".>"}, MaxMsgsPerSubject: 1, DenyDelete: true}
		}
		if index := slices.IndexFunc(declared, func(store topology.Store) bool { return store.Name() == stream }); index >= 0 {
			settings = declared[index].Config()
		}
		settings.Storage, settings.Replicas, settings.MaxBytes = nats.MemoryStorage, 1, -1
		_, err := js.AddStream(&settings)
		require.NoError(t, err, stream)
		if isBucket {
			_, err := js.Publish("$KV."+bucket+".kept", []byte("kept"))
			require.NoError(t, err, stream)
		}
	}
	return barriers
}

// putsAndRemovesBarriers puts the barriers of two holds, one after the other, on each store of barriers,
// and takes the second away from each bucket. The acknowledgement of each put names the store and the
// sequence at which the observer then reads that hold's id. The purge of the barrier's key, and in the
// store of marks the delete of the message that the operator reads there, take the barrier alone. The
// other call is refused to the operator, and to the observer, who may send it, by the bucket itself. A
// stream that is no bucket refuses the operator both.
func (o *operatorConn) putsAndRemovesBarriers(t *testing.T, observer *nats.Conn, barriers map[string]string) {
	t.Helper()
	js, err := observer.JetStream(testnats.MaxWait(t))
	require.NoError(t, err)
	refusedByTheStore := func(subject string, body any, reason string) {
		t.Helper()
		answer := answered(t, observer, subject, body)
		require.NotNil(t, answer.Error, "%s was answered: %s", subject, answer.raw)
		require.Contains(t, answer.Error.Description, reason, subject)
	}
	for stream, barrier := range barriers {
		var ack nats.PubAck
		for _, hold := range []string{"hold-1", "hold-2"} {
			before := ack.Sequence
			require.NoError(t, json.Unmarshal(o.granted(t, barrier, []byte(hold)).raw, &ack))
			require.Equal(t, stream, ack.Stream, barrier)
			require.Greater(t, ack.Sequence, before, barrier)
			stored, err := js.GetLastMsg(stream, barrier)
			require.NoError(t, err, barrier)
			require.Equal(t, ack.Sequence, stored.Sequence, barrier)
			require.Equal(t, hold, string(stored.Data), barrier)
		}
		purge, remove := "$JS.API.STREAM.PURGE."+stream, "$JS.API.STREAM.MSG.DELETE."+stream
		oneKey, oneMessage := map[string]any{"filter": barrier}, map[string]any{"seq": ack.Sequence}
		switch {
		case !strings.HasPrefix(stream, "KV_"):
			o.refused(t, purge, oneKey)
			o.refused(t, remove, oneMessage)
			continue
		case stream == "KV_envoy_session_marks":
			o.refused(t, purge, oneKey)
			refusedByTheStore(purge, oneKey, "stream purge not permitted")
			var read struct {
				Message struct {
					Sequence uint64 `json:"seq"`
					Data     []byte `json:"data"`
				} `json:"message"`
			}
			require.NoError(t, json.Unmarshal(o.granted(t, "$JS.API.STREAM.MSG.GET."+stream, map[string]any{"last_by_subj": barrier}).raw, &read))
			require.Equal(t, ack.Sequence, read.Message.Sequence, barrier)
			require.Equal(t, "hold-2", string(read.Message.Data), barrier)
			o.granted(t, remove, map[string]any{"seq": read.Message.Sequence})
		default:
			o.refused(t, remove, oneMessage)
			refusedByTheStore(remove, oneMessage, "message delete not permitted")
			o.granted(t, purge, oneKey)
		}
		_, err := js.GetLastMsg(stream, barrier)
		require.ErrorIs(t, err, nats.ErrMsgNotFound, "%s after its removal", barrier)
		info, err := js.StreamInfo(stream)
		require.NoError(t, err)
		require.EqualValues(t, 1, info.State.Msgs, "the messages of %s after the removal", stream)
		kept, err := js.GetLastMsg(stream, strings.TrimSuffix(barrier, "hold.barrier")+"kept")
		require.NoError(t, err)
		require.Equal(t, "kept", string(kept.Data), stream)
	}
}

// refusedBarriers requires the server to refuse o each barrier and each call that takes one away.
func (o *operatorConn) refusedBarriers(t *testing.T, barriers map[string]string) {
	t.Helper()
	for stream, barrier := range barriers {
		o.refused(t, barrier, []byte("hold-1"))
		o.refused(t, "$JS.API.STREAM.PURGE."+stream, map[string]any{"filter": barrier})
		o.refused(t, "$JS.API.STREAM.MSG.DELETE."+stream, map[string]any{"seq": 1})
	}
}

// The held operator puts the hold's barrier on each store that takes one, the store acknowledges it, and
// the operator takes it away from each bucket: on a closed hub before the hold and on a hub in use under
// it, each account's user on the stores of its account, and on the old hub, whose one account holds every
// store, the user service. The user of another account is refused each of these calls by name, and so is
// the user service of the old hub before the hold and while one is prepared.
func TestTheHeldOperatorPutsAndRemovesTheBarrierOfItsOwnStoresAlone(t *testing.T) {
	t.Parallel()
	accounts := declaredLayout(t, natslayout.StepContainment).StoreAccounts()
	for _, row := range []struct {
		name  string
		phase natsgrant.OperatorPhase
		tags  []string
	}{
		{"closed-hub", natsgrant.OperatorPhaseReleased, []string{containmentTag, closedTag}},
		{"hub-in-use", natsgrant.OperatorPhaseHeld, []string{containmentTag}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSOperator)
			r.setPhase(t, row.phase)
			hub := startStoreHub(t, row.tags...)
			answeredBy(t, r, hub.url, hub.keys)
			for index, account := range accounts {
				observer := hub.observer(t, account.Name)
				barriers := makeBarrierStores(t, observer, account.JetStream.Streams)
				require.NotEmpty(t, barriers, account.Name)
				hub.operator(t, account.Name).putsAndRemovesBarriers(t, observer, barriers)
				hub.operator(t, accounts[(index+1)%len(accounts)].Name).refusedBarriers(t, barriers)
			}
		})
	}
	t.Run("old-hub", func(t *testing.T) {
		t.Parallel()
		r := newPlacementRig(t, config.NATSOperator)
		keys := testnats.NewCalloutKeys(t)
		seed, public := testnats.User(t)
		url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: public, Publish: []string{">"}, Subscribe: []string{">"}})
		answeredBy(t, r, url, keys)
		observer, err := testnats.ConnectSeed(t, url, seed)
		require.NoError(t, err)
		t.Cleanup(observer.Close)
		testnats.AwaitJetStream(t, observer)
		var streams []string
		for _, account := range accounts {
			streams = append(streams, account.JetStream.Streams...)
		}
		barriers := makeBarrierStores(t, observer, streams)
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare} {
			r.setPhase(t, phase)
			operator := connectWith(t, url, nats.UserInfo(natscred.ServiceUser, operatorToken), natsgrant.OperatorInbox)
			operator.refusedBarriers(t, barriers)
		}
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		connectWith(t, url, nats.UserInfo(natscred.ServiceUser, operatorToken), natsgrant.OperatorInbox).putsAndRemovesBarriers(t, observer, barriers)
	})
}

// Before the hold, on a closed hub, the operator makes a consumer of each mirrored stream at a
// position in the middle of the stream, sets it to a later one and deletes it: the one that fills
// ClickHouse, a listener's and a session's on the notification stream, and ClickHouse's on the CI
// stream, each by the plain create and by the one that names its filter. The account's observer reads
// each position, and the message that it pulls after the reset is the one at that position. The
// operator reads the same settings and position, and the last message on the consumer's filter.
func TestClosedOperatorCopiesReaderAtItsPosition(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSOperator)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	closed := startStoreHub(t, containmentTag, closedTag)
	answeredBy(t, r, closed.url, closed.keys)
	session, ok := bus.SessionConsumerName("ses_a")
	require.True(t, ok)
	for _, row := range []struct {
		account, stream, lane string
		names                 []string
	}{
		{"JETSTREAM", "ENVOY_NOTIFICATIONS", "notifications.dispatch", []string{"clickhouse-notifications", "listener-example-hub", session}},
		{"STORE", "ENVOY_CI_EVENTS", "notifications.ci", []string{"clickhouse-ci"}},
	} {
		observer, operator := closed.observer(t, row.account), closed.operator(t, row.account)
		seedStream(t, observer, row.stream, row.lane, 6)
		filter := row.lane + ".fixture"
		var last struct {
			Message struct {
				Sequence uint64 `json:"seq"`
				Data     []byte `json:"data"`
			} `json:"message"`
		}
		require.NoError(t, json.Unmarshal(operator.granted(t, "$JS.API.STREAM.MSG.GET."+row.stream, map[string]any{"last_by_subj": filter}).raw, &last))
		require.EqualValues(t, 6, last.Message.Sequence, "the last message of %s on %s", row.stream, filter)
		require.Equal(t, "6", string(last.Message.Data))
		for _, name := range row.names {
			for _, suffix := range []string{"", "." + filter} {
				consumer := row.stream + "." + name
				settings := consumerAt(name, filter, 3)
				operator.granted(t, "$JS.API.CONSUMER.CREATE."+consumer+suffix, createBody(row.stream, settings))
				made := consumerState(t, observer, row.stream, name)
				require.Equal(t, server.DeliverByStartSequence, made.Config.DeliverPolicy, consumer)
				require.EqualValues(t, 3, made.Config.OptStartSeq, consumer)
				require.Equal(t, filter, made.Config.FilterSubject, consumer)
				require.Equal(t, 17, made.Config.MaxAckPending, consumer)
				require.EqualValues(t, 2, made.Delivered.Stream, "the position before the first message of %s", consumer)
				require.EqualValues(t, 4, made.NumPending, "the messages from the position of %s", consumer)
				require.Equal(t, made, operator.consumerState(t, row.stream, name), "%s as the operator reads it", consumer)

				var reset struct {
					Sequence uint64 `json:"reset_seq"`
				}
				require.NoError(t, json.Unmarshal(operator.granted(t, "$JS.API.CONSUMER.RESET."+consumer, map[string]any{"seq": 5}).raw, &reset))
				require.EqualValues(t, 5, reset.Sequence, consumer)
				moved := consumerState(t, observer, row.stream, name)
				require.Equal(t, made.Config, moved.Config, consumer)
				require.EqualValues(t, 4, moved.Delivered.Stream, "the position of %s after the reset", consumer)
				require.EqualValues(t, 2, moved.NumPending, "the messages from the position of %s after the reset", consumer)
				require.Equal(t, "5", string(pullOne(t, observer, row.stream, name).Data), "the next message of %s", consumer)

				operator.granted(t, "$JS.API.CONSUMER.DELETE."+consumer, nil)
				requireNoConsumer(t, observer, row.stream, name)
			}
		}
	}
}

// On a hub in use the held operator gains none of a closed hub's calls. The consumer that fills
// ClickHouse, which a listener makes there as ever, is refused to it for create, reset and delete, and
// so are the create and the reset of ClickHouse's consumer on the CI stream: each keeps its settings,
// its position, its floor and its pending message. On a closed hub the operator pulls, acknowledges
// and pauses no consumer of a mirrored stream, and changes no protected consumer of a stream that no
// mirror copies, which the held baseline's delete of every consumer would reach. Each refused call is
// one that the observer of the account then makes on the same consumer.
func TestServingOperatorCannotMutateCopiedProtectedReaders(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSOperator, config.NATSListener)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	const (
		clickHouse = "clickhouse-notifications"
		filter     = "notifications.dispatch.fixture"
	)
	serving := startStoreHub(t, containmentTag)
	answeredBy(t, r, serving.url, serving.keys)
	observer, storeObserver := serving.observer(t, "JETSTREAM"), serving.observer(t, "STORE")
	seedStream(t, observer, bus.Stream, "notifications.dispatch", 4)
	seedStream(t, storeObserver, "ENVOY_CI_EVENTS", "notifications.ci", 4)
	listener := connectWith(t, serving.url, nats.UserInfo(natscred.ServiceUser, string(config.NATSListener)+"-token"), "")
	require.Equal(t, "CLIENTS", testnats.ConnAccount(t, listener.Conn))
	settings := consumerAt(clickHouse, filter, 1)
	listener.granted(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+clickHouse, createBody(bus.Stream, settings))
	oneOfTwoAcknowledged(t, observer, bus.Stream, clickHouse)
	ciSettings := consumerAt("clickhouse-ci", "notifications.ci.fixture", 1)
	succeeds(t, storeObserver, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci", createBody("ENVOY_CI_EVENTS", ciSettings))
	oneOfTwoAcknowledged(t, storeObserver, "ENVOY_CI_EVENTS", "clickhouse-ci")

	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	before, ciBefore := consumerState(t, observer, bus.Stream, clickHouse), consumerState(t, storeObserver, "ENVOY_CI_EVENTS", "clickhouse-ci")
	changed := settings
	changed.InactiveThreshold = 24 * time.Hour
	held := serving.operator(t, "JETSTREAM")
	held.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+clickHouse, createBody(bus.Stream, changed))
	held.refused(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+clickHouse+"."+filter, createBody(bus.Stream, changed))
	held.refused(t, "$JS.API.CONSUMER.RESET."+bus.Stream+"."+clickHouse, map[string]any{"seq": 4})
	held.refused(t, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+clickHouse, nil)
	require.Equal(t, before, consumerState(t, observer, bus.Stream, clickHouse))
	ciChanged := ciSettings
	ciChanged.InactiveThreshold = 24 * time.Hour
	heldStore := serving.operator(t, "STORE")
	heldStore.refused(t, "$JS.API.CONSUMER.CREATE.ENVOY_CI_EVENTS.clickhouse-ci", createBody("ENVOY_CI_EVENTS", ciChanged))
	heldStore.refused(t, "$JS.API.CONSUMER.RESET.ENVOY_CI_EVENTS.clickhouse-ci", map[string]any{"seq": 4})
	require.Equal(t, ciBefore, consumerState(t, storeObserver, "ENVOY_CI_EVENTS", "clickhouse-ci"))
	succeeds(t, observer, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+clickHouse, createBody(bus.Stream, changed))
	succeeds(t, observer, "$JS.API.CONSUMER.RESET."+bus.Stream+"."+clickHouse, map[string]any{"seq": 4})
	require.EqualValues(t, 3, consumerState(t, observer, bus.Stream, clickHouse).Delivered.Stream)
	succeeds(t, observer, "$JS.API.CONSUMER.DELETE."+bus.Stream+"."+clickHouse, nil)

	closed := startStoreHub(t, containmentTag, closedTag)
	answeredBy(t, r, closed.url, closed.keys)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	observer, storeObserver = closed.observer(t, "JETSTREAM"), closed.observer(t, "STORE")
	seedStream(t, observer, bus.Stream, "notifications.dispatch", 4)
	operator := closed.operator(t, "JETSTREAM")
	operator.granted(t, "$JS.API.CONSUMER.CREATE."+bus.Stream+"."+clickHouse, createBody(bus.Stream, settings))
	pending := oneOfTwoAcknowledged(t, observer, bus.Stream, clickHouse)
	before = consumerState(t, observer, bus.Stream, clickHouse)
	pause := map[string]any{"pause_until": time.Now().Add(time.Hour)}
	operator.refused(t, "$JS.API.CONSUMER.MSG.NEXT."+bus.Stream+"."+clickHouse, map[string]any{"batch": 1, "no_wait": true})
	operator.refused(t, pending.Reply, []byte("+ACK"))
	operator.refused(t, "$JS.API.CONSUMER.PAUSE."+bus.Stream+"."+clickHouse, pause)
	require.Equal(t, before, consumerState(t, observer, bus.Stream, clickHouse))
	require.Equal(t, "3", string(pullOne(t, observer, bus.Stream, clickHouse).Data))
	_, err := observer.RequestWithContext(testnats.Context(t), pending.Reply, []byte("+ACK"))
	require.NoError(t, err)
	succeeds(t, observer, "$JS.API.CONSUMER.PAUSE."+bus.Stream+"."+clickHouse, pause)
	after := consumerState(t, observer, bus.Stream, clickHouse)
	require.EqualValues(t, 2, after.AckFloor.Stream)
	require.EqualValues(t, 3, after.Delivered.Stream)
	require.True(t, after.Paused)

	const copies, copiesReader = "ENVOY_CI_COPIES", "dispatch-ci"
	seedStream(t, storeObserver, copies, "envoy.cicopies", 4)
	copiesSettings := consumerAt(copiesReader, "envoy.cicopies.fixture", 1)
	succeeds(t, storeObserver, "$JS.API.CONSUMER.CREATE."+copies+"."+copiesReader, createBody(copies, copiesSettings))
	oneOfTwoAcknowledged(t, storeObserver, copies, copiesReader)
	before = consumerState(t, storeObserver, copies, copiesReader)
	copiesSettings.InactiveThreshold = 24 * time.Hour
	store := closed.operator(t, "STORE")
	store.refused(t, "$JS.API.CONSUMER.DELETE."+copies+"."+copiesReader, nil)
	store.refused(t, "$JS.API.CONSUMER.CREATE."+copies+"."+copiesReader, createBody(copies, copiesSettings))
	store.refused(t, "$JS.API.CONSUMER.RESET."+copies+"."+copiesReader, map[string]any{"seq": 4})
	require.Equal(t, before, consumerState(t, storeObserver, copies, copiesReader))
	succeeds(t, storeObserver, "$JS.API.CONSUMER.DELETE."+copies+"."+copiesReader, nil)
}

// Before the hold, the operator's user service on the old hub, which has no layout step, reads every
// consumer of both streams that a mirror copies: their names, and their settings, positions, floors
// and pending counts, in a list and one by one, as the hub's observer reads them, and the last number
// of each stream. It gains no other call there: it makes, resets and deletes no consumer of the CI
// stream, and it reads no message of it.
func TestReleasedOperatorReadsBothMirrorConsumerStates(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSOperator)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	keys := testnats.NewCalloutKeys(t)
	seed, public := testnats.User(t)
	url := testnats.StartWithCallout(t, keys, testnats.StaticUser{NKey: public, Publish: []string{">"}, Subscribe: []string{">"}})
	answeredBy(t, r, url, keys)
	observer, err := testnats.ConnectSeed(t, url, seed)
	require.NoError(t, err)
	t.Cleanup(observer.Close)
	testnats.AwaitJetStream(t, observer)
	session, ok := bus.SessionConsumerName("ses_a")
	require.True(t, ok)
	readers := map[string][]string{bus.Stream: {"clickhouse-notifications", "listener-example-hub", session}, "ENVOY_CI_EVENTS": {"clickhouse-ci", "ci-fixture"}}
	lanes := map[string]string{bus.Stream: "notifications.dispatch", "ENVOY_CI_EVENTS": "notifications.ci"}
	states := map[string]map[string]server.ConsumerInfo{}
	for stream, names := range readers {
		seedStream(t, observer, stream, lanes[stream], 6)
		states[stream] = map[string]server.ConsumerInfo{}
		for index, name := range names {
			start := uint64(index + 2)
			settings := consumerAt(name, lanes[stream]+".fixture", start)
			settings.InactiveThreshold = time.Duration(index+1) * time.Hour
			succeeds(t, observer, "$JS.API.CONSUMER.CREATE."+stream+"."+name, createBody(stream, settings))
			oneOfTwoAcknowledged(t, observer, stream, name)
			state := consumerState(t, observer, stream, name)
			require.Equal(t, start+1, state.Delivered.Stream, "%s of %s", name, stream)
			require.Equal(t, start, state.AckFloor.Stream, "%s of %s", name, stream)
			states[stream][name] = state
		}
	}

	operator := connectWith(t, url, nats.UserInfo(natscred.ServiceUser, operatorToken), natsgrant.OperatorInbox)
	require.Equal(t, "$G", testnats.ConnAccount(t, operator.Conn))
	for stream, names := range readers {
		var listed struct {
			Consumers []server.ConsumerInfo `json:"consumers"`
		}
		require.NoError(t, json.Unmarshal(operator.granted(t, "$JS.API.CONSUMER.LIST."+stream, nil).raw, &listed))
		require.Len(t, listed.Consumers, len(names), stream)
		for _, info := range listed.Consumers {
			require.Equal(t, states[stream][info.Name], comparableInfo(info), "%s of %s in the operator's list", info.Name, stream)
			require.Equal(t, states[stream][info.Name], operator.consumerState(t, stream, info.Name), "%s of %s as the operator reads it", info.Name, stream)
		}
		var named struct {
			Consumers []string `json:"consumers"`
		}
		require.NoError(t, json.Unmarshal(operator.granted(t, "$JS.API.CONSUMER.NAMES."+stream, nil).raw, &named))
		require.ElementsMatch(t, names, named.Consumers, stream)
		var info struct {
			State struct {
				LastSeq uint64 `json:"last_seq"`
			} `json:"state"`
		}
		require.NoError(t, json.Unmarshal(operator.granted(t, "$JS.API.STREAM.INFO."+stream, nil).raw, &info))
		require.EqualValues(t, 6, info.State.LastSeq, stream)
	}

	const ci = "ENVOY_CI_EVENTS"
	made := createBody(ci, consumerAt("made-by-the-operator", lanes[ci]+".fixture", 1))
	for _, call := range []struct {
		subject string
		body    any
	}{
		{"$JS.API.CONSUMER.CREATE." + ci + ".made-by-the-operator", made},
		{"$JS.API.CONSUMER.CREATE." + ci + ".made-by-the-operator." + lanes[ci] + ".fixture", made},
		{"$JS.API.CONSUMER.RESET." + ci + ".clickhouse-ci", map[string]any{"seq": 5}},
		{"$JS.API.CONSUMER.DELETE." + ci + ".clickhouse-ci", nil},
		{"$JS.API.CONSUMER.MSG.NEXT." + ci + ".clickhouse-ci", map[string]any{"batch": 1, "no_wait": true}},
		{"$JS.API.STREAM.MSG.GET." + ci, map[string]any{"seq": 1}},
		{"$JS.API.DIRECT.GET." + ci, map[string]any{"seq": 1}},
	} {
		operator.refused(t, call.subject, call.body)
	}
	requireNoConsumer(t, observer, ci, "made-by-the-operator")
	for name, state := range states[ci] {
		require.Equal(t, state, consumerState(t, observer, ci, name), name)
	}
}

// One auth service process answers a hub in use and a closed one side by side, each connection by the
// tags of its own server. With the hold's row on released, the closed hub lets in the operator's user
// service, its user in each store account and the census user, and each of them reads what its grant
// names: a stream's info from CLIENTS, its own account's JetStream, and every server's connections in
// $SYS. It refuses a listener, a session and ClickHouse's reader, which the counter names hub_closed,
// and nobody becomes the operator by its CONNECT user: a listener's token, one of an account that no
// entry lists and a session's are refused as ever. The hub in use lets the listener, the session and
// the operator's user service in and refuses the other operator users, until the row reads held. A
// closed server whose step this release does not carry refuses the operator too.
func TestClosedHubAdmitsOnlyItsVerifiedOperator(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSOperator, config.NATSListener)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	registry := metrics.New()
	r.deps.Metrics = NewMetrics(registry)
	listenerToken := string(config.NATSListener) + "-token"
	verify := r.deps.ServiceToken
	r.deps.ServiceToken = func(ctx context.Context, raw string) (identity.Caller, error) {
		if raw != "unlisted-token" {
			return verify(ctx, raw)
		}
		caller, err := verify(ctx, operatorToken)
		caller.Account = inCluster("system:serviceaccount:example-placement:unlisted")
		return caller, err
	}
	serving, closed := startStoreHub(t, containmentTag), startStoreHub(t, containmentTag, closedTag)
	for _, hub := range []*storeHub{serving, closed} {
		answeredBy(t, r, hub.url, hub.keys)
		seedStream(t, hub.observer(t, "JETSTREAM"), bus.Stream, "notifications.dispatch", 1)
	}
	readsStream := func(hub *storeHub) {
		t.Helper()
		operator := connectWith(t, hub.url, nats.UserInfo(natscred.ServiceUser, operatorToken), natsgrant.OperatorInbox)
		require.Equal(t, "CLIENTS", testnats.ConnAccount(t, operator.Conn))
		operator.granted(t, "$JS.API.STREAM.INFO."+bus.Stream, nil)
	}
	readsConnections := func(hub *storeHub) {
		t.Helper()
		census := connectWith(t, hub.url, nats.UserInfo(natscred.HoldCensusUser, operatorToken), natsgrant.HoldCensusInbox)
		require.Equal(t, "$SYS", testnats.ConnAccount(t, census.Conn))
		answer, err := census.RequestWithContext(testnats.Context(t), natsgrant.HoldCensusConnz, []byte(`{}`))
		require.NoError(t, err)
		require.Contains(t, string(answer.Data), `"connections"`)
	}
	admits := func(hub *storeHub) {
		t.Helper()
		listener, err := connectWithServiceToken(t, hub.url, listenerToken)
		require.NoError(t, err)
		require.Equal(t, "CLIENTS", testnats.ConnAccount(t, listener))
		session, err := connectSession(t, hub.url, r.session, nil)
		require.NoError(t, err)
		require.Equal(t, "CLIENTS", testnats.ConnAccount(t, session))
	}
	counted := func(label string, want int) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("%d refusals counted %s", want, label), func() (int, bool) {
			refused := refusedFor(t, registry, label)
			return refused, refused == want
		})
	}

	for _, account := range slices.Sorted(maps.Keys(closed.observers)) {
		closed.operator(t, account).granted(t, "$JS.API.INFO", nil)
	}
	readsStream(closed)
	readsConnections(closed)
	refusedSignIn(t, closed.url, natscred.ServiceUser, listenerToken)
	refusedSignIn(t, closed.url, natscred.ClickHouseUser, r.clickHouse)
	_, err := connectSession(t, closed.url, r.session, nil)
	require.ErrorIs(t, err, nats.ErrAuthorization, "a session on the closed hub")
	counted(labelHubClosed, 3)

	readsStream(serving)
	admits(serving)
	refusedSignIn(t, serving.url, natscred.HoldCensusUser, operatorToken)
	refusedSignIn(t, serving.url, natslayout.OperatorUser("JETSTREAM"), operatorToken)
	counted(labelOperatorNotHeld, 2)
	for _, user := range []string{natslayout.OperatorUser("JETSTREAM"), natscred.HoldCensusUser} {
		refusedSignIn(t, closed.url, user, listenerToken)
		refusedSignIn(t, closed.url, user, "unlisted-token")
		refusedSignIn(t, closed.url, user, r.session.token)
	}
	counted(labelServiceNotListed, 4)
	counted(labelServiceToken, 2)

	unknown := startStoreHub(t, "envoy-layout-serving", closedTag)
	answeredBy(t, r, unknown.url, unknown.keys)
	refusedSignIn(t, unknown.url, natscred.ServiceUser, operatorToken)
	refusedSignIn(t, unknown.url, natslayout.OperatorUser("JETSTREAM"), operatorToken)
	counted(labelLayoutUnknown, 2)

	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	readsConnections(serving)
	serving.operator(t, "JETSTREAM").granted(t, "$JS.API.INFO", nil)
	refusedSignIn(t, closed.url, natscred.ServiceUser, listenerToken)
	counted(labelHubClosed, 4)
}
