//go:build unix

package natscallout

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/config"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/natscred"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

// The durable consumer the admin gives the notification stream on the step-down cluster, the
// subject of the one message it stores there, and the notification subject the step-down client
// publishes to and is refused.
const (
	stepdownDurable = "example-stepdown-durable"
	stepdownStored  = "notifications.example.stored"
	stepdownRefused = "notifications.example.stepdown"
)

// stepDownWait bounds one leader step-down request. Only the current leader of the stream's or the
// consumer's group answers it with the step-down, and it answers at once, with no proposal to wait
// for (nats-server v2.15.1, jsStreamLeaderStepDownRequest and jsConsumerLeaderStepDownRequest). A
// member that counts the meta group or the stream's or consumer's group as having no leader
// answers error 503/10008, which fails the row, so each send waits for a settled group first; a
// member that knows the group has a leader and is not that leader answers nothing. So a request
// sent across a leader change can draw no answer at all, and it is sent again.
const stepDownWait = 5 * time.Second

// consumerInfoWait bounds one read of the consumer's info while the test waits for its leader to
// move. A member that still counts the gone leader answers nothing for that read
// (jsConsumerInfoRequest), so the read draws no answer, and the wait sends it again. The bound is
// short because it guards against one read that hangs and is no span the row needs: a read to a
// settled group is answered within a few milliseconds, and each read that draws no answer costs
// the row the whole bound. testnats keeps its longer bound for its own reads (readWait).
const consumerInfoWait = 250 * time.Millisecond

// stepsDown sends subject, a leader step-down, as client until one send is answered, each send to
// the group whose leader leader reads just before it, and returns the member that led when the
// answered send went out. Each send carries no body, as the deployment's step-down command sends
// it, so the leader hands its group to any current peer. A send that draws no answer within
// stepDownWait crossed a leader change, and is sent again to the leader read again. A send the
// server refused, a publish of subject or the subscribe of the client's inbox that its grant does
// not hold, fails the row at once and names the refusal; an answer that carries an error, or no
// success, fails the row and names the answer.
func stepsDown(t *testing.T, client *operatorConn, subject string, leader func() string) string {
	t.Helper()
	refusals := []string{
		`Permissions Violation for Publish to "` + subject + `"`,
		`Permissions Violation for Subscription to "` + natsgrant.StepDownInbox,
	}
	sends := 0
	var led string
	testwait.Until(t, subject+": an answer to one of its sends", func() (string, bool) {
		sends++
		led = leader()
		msg, err := client.Request(subject, nil, stepDownWait)
		if errors.Is(err, nats.ErrTimeout) {
			for _, refusal := range refusals {
				if client.errs.seen(refusal) {
					t.Fatalf("%s was refused: %s", subject, client.errs)
				}
			}
			t.Logf("%s, sent while %s led, drew no answer within %s; sending it again", subject, led, stepDownWait)
			return fmt.Sprintf("%d sends drew no answer, the last sent while %s led", sends, led), false
		}
		require.NoError(t, err, "%s", subject)
		var answer struct {
			apiAnswer
			Success bool `json:"success"`
		}
		require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s answered %q", subject, msg.Data)
		require.Nil(t, answer.Error, "%s, sent while %s led, was answered with an error: %s", subject, led, msg.Data)
		require.True(t, answer.Success, "%s, sent while %s led, was answered with no success: %s", subject, led, msg.Data)
		return "", true
	})
	return led
}

// TestAStepDownServiceMovesTheNotificationLeadersOnACluster: on three members of a cluster behind
// the auth service (testnats.StartClusterWithCallout, as the operator's rig runs them), where an
// admin static user made ENVOY_NOTIFICATIONS with three copies, stored one message on it and gave
// it one durable consumer, which follows the stream's three copies, and waited for both to settle
// with every copy current, BROKER_NATS_SERVICES names one account in a jsread entry and in a
// stepdown entry, and each connection of that account holds the grant of one entry, the one its
// CONNECT user asks for. The leader step-down service's connection, presenting the account's
// platform token as the user stepdown (natscred.StepDown), with its inbox prefix set to
// natsgrant.StepDownInbox, is admitted as stepdown/<account> (/connz of the member it is connected
// to). A second connection of the account, presenting the same token as the user service
// (natscred.Service), with its inbox prefix set to natsgrant.JSReadInbox, is admitted as
// jsread/<account> (/connz of its own member), and its stream's leader step-down gets no answer
// and is refused by the server, by name, before any step-down is sent. The step-down connection's
// rows: the stream's leader step-down and the consumer's leader step-down, each sent alone with no
// body as the deployment's command sends it, are each answered with success and no error, and the
// stream's leader and the consumer's leader each move off the member that led when the answered
// step-down went out; a publish to a notifications.> subject is refused by the server, by name;
// and a request for the stream's info gets no answer and is refused, by name. The control is the
// same cluster with the stepdown entry left out of BROKER_NATS_SERVICES: its replica closed and a
// second one started that lists the jsread entry alone, which refuses the step-down connection
// service_not_listed and still admits the account's user service as jsread/<account>.
//
// A lone server answers every leader step-down with the error that JetStream is not clustered, so
// only a cluster shows a leader move. On a failure each member's log lines that name a leader are
// printed, as the operator's rig prints them, so a row that waited for an answer or for a move is
// read against the elections that came meanwhile.
//
// Run by hand, each of these fails a row: StepDown() without the consumer's step-down subject (the
// consumer row, which names the refused publish), StepDown() with the stream's STREAM.INFO in its
// publish (the stream info row, which names the answer), a stepdown entry answered with JSRead()
// (both step-down rows, each naming the refused subscribe of its inbox and the refused publish,
// and the stream info row, whose answer reaches no inbox), the user service answered from the
// stepdown entry (the second connection's row, whose /connz names stepdown/<account>), and an
// entry picked by the token's account alone, whatever user the connection sent (the step-down
// connection's /connz, which names jsread/<account>, the account's first entry).
func TestAStepDownServiceMovesTheNotificationLeadersOnACluster(t *testing.T) {
	t.Parallel()
	listed, err := config.ParseNATSServices("jsread/-/*=" + stepdownAccount + " stepdown/-/*=" + stepdownAccount)
	require.NoError(t, err)
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnats.User(t)
	cluster := startCalloutCluster(t, keys, adminKey)
	first := startReplica(t, cluster, keys, listed, Deps{ServiceToken: readUnsignedToken, Metrics: NewMetrics(metrics.New())}, Decide)

	admin, err := testnats.ConnectSeed(t, cluster.URL(), adminSeed)
	require.NoError(t, err)
	t.Cleanup(admin.Close)
	js, err := admin.JetStream(nats.MaxWait(answerWait))
	require.NoError(t, err)
	// The stream's three copies are placed only on members whose JetStream statistics the meta
	// leader holds (testnats.Cluster.AwaitStatistics says why the cluster's start does not wait).
	cluster.AwaitStatistics(t)
	testnats.CreateStreamOn(t, admin, nats.StreamConfig{Name: bus.Stream, Subjects: []string{"notifications.>"}, Storage: nats.FileStorage, Replicas: 3})
	writeWhenRouted(t, "the admin's publish of "+stepdownStored, func() error {
		_, err := js.Publish(stepdownStored, []byte("stored"))
		return err
	})
	// A consumer's create, as a stream's, can land while its answer is lost, and the same create
	// sent again is answered with the consumer it made.
	create := "$JS.API.CONSUMER.CREATE." + bus.Stream + "." + stepdownDurable
	require.NoError(t, testnats.SendCreate(t, admin, "create consumer "+stepdownDurable, answerWait, []string{create}, func() error {
		_, err := js.AddConsumer(bus.Stream, &nats.ConsumerConfig{Durable: stepdownDurable, AckPolicy: nats.AckExplicitPolicy})
		return err
	}))
	// Every copy current, so the leader of each group has a current peer to hand it to.
	testnats.AwaitSettledStream(t, js, bus.Stream)
	testnats.AwaitConsumerCopies(t, js, bus.Stream, stepdownDurable, 3)

	option, _ := natscred.StepDown(hourLong(stepdownAccount))
	client := connectWith(t, cluster.URL(), option, natsgrant.StepDownInbox)
	cid, err := client.GetClientID()
	require.NoError(t, err)
	member := cluster.Member(client.ConnectedServerName())
	require.GreaterOrEqual(t, member, 0, "the step-down client is connected to %q, which names no member", client.ConnectedServerName())
	require.Equal(t, "stepdown/"+stepdownAccount, authorizedUser(t, cluster.Servers[member], cid))

	// Before any step-down is sent, so the refused one moves no leader the rows below wait on.
	t.Run("the user service of the same account holds the jsread grant, which refuses a leader step-down", func(t *testing.T) {
		reader := connectService(t, cluster.URL(), hourLong(stepdownAccount), natsgrant.JSReadInbox)
		cid, err := reader.GetClientID()
		require.NoError(t, err)
		member := cluster.Member(reader.ConnectedServerName())
		require.GreaterOrEqual(t, member, 0, "the user service is connected to %q, which names no member", reader.ConnectedServerName())
		require.Equal(t, "jsread/"+stepdownAccount, authorizedUser(t, cluster.Servers[member], cid))
		reader.refused(t, "$JS.API.STREAM.LEADER.STEPDOWN."+bus.Stream, nil)
	})

	t.Run("the stream's leader step-down moves its leader", func(t *testing.T) {
		led := stepsDown(t, client, "$JS.API.STREAM.LEADER.STEPDOWN."+bus.Stream, func() string {
			return testnats.AwaitSettledStream(t, js, bus.Stream).Cluster.Leader
		})
		moved := testnats.AwaitStreamLeader(t, js, bus.Stream, led)
		t.Logf("the stream's leader moved from %s to %s", led, moved.Cluster.Leader)
	})
	t.Run("the consumer's leader step-down moves its leader", func(t *testing.T) {
		led := stepsDown(t, client, "$JS.API.CONSUMER.LEADER.STEPDOWN."+bus.Stream+"."+stepdownDurable, func() string {
			return testnats.AwaitConsumerCopies(t, js, bus.Stream, stepdownDurable, 3).Cluster.Leader
		})
		moved := testwait.Until(t, fmt.Sprintf("consumer %s to have a leader other than %s that takes writes", stepdownDurable, led), func() (string, bool) {
			info, err := js.ConsumerInfo(bus.Stream, stepdownDurable, nats.MaxWait(consumerInfoWait))
			switch {
			case err != nil:
				return fmt.Sprintf("the read failed: %v", err), false
			case info.Cluster == nil:
				return "the server reported no cluster for it", false
			}
			return info.Cluster.Leader, info.Cluster.Leader != "" && info.Cluster.Leader != led && info.Cluster.LeaderSince != nil
		})
		t.Logf("the consumer's leader moved from %s to %s", led, moved)
	})

	t.Run("refused: a publish to a notifications subject", func(t *testing.T) {
		require.NoError(t, client.Publish(stepdownRefused, []byte("refused")))
		require.NoError(t, client.Flush())
		want := `Permissions Violation for Publish to "` + stepdownRefused + `"`
		testwait.Eventually(t, want, func() bool { return client.errs.seen(want) })
	})
	t.Run("refused: the stream's info", func(t *testing.T) {
		client.refused(t, "$JS.API.STREAM.INFO."+bus.Stream, nil)
	})

	t.Run("control: the stepdown entry left out of BROKER_NATS_SERVICES", func(t *testing.T) {
		first.Close()
		jsreadAlone, err := config.ParseNATSServices("jsread/-/*=" + stepdownAccount)
		require.NoError(t, err)
		registry := metrics.New()
		second := startReplica(t, cluster, keys, jsreadAlone, Deps{ServiceToken: readUnsignedToken, Metrics: NewMetrics(registry)}, Decide)
		// Each client connects to the member the second replica is connected to, so its
		// authorization request reaches that replica with no route between them, past any interest
		// in the closed replica's subscription another member has yet to drop.
		at := cluster.Member(second.conn.ConnectedServerName())
		require.GreaterOrEqual(t, at, 0, "the second replica is connected to %q, which names no member", second.conn.ConnectedServerName())
		option, _ := natscred.StepDown(hourLong(stepdownAccount))
		nc, err := nats.Connect(cluster.Servers[at].URL(), option, nats.CustomInboxPrefix(natsgrant.StepDownInbox), nats.NoReconnect(), nats.Timeout(5*time.Second))
		if err == nil {
			nc.Close()
		}
		require.ErrorIs(t, err, nats.ErrAuthorization, "the cluster admitted the step-down client with no stepdown entry listed")
		testwait.Eventually(t, "the step-down client's refusal counted "+labelServiceNotListed, func() bool {
			return refusedFor(t, registry, labelServiceNotListed) == 1
		})
		// The refusal is the stepdown entry's alone: the account's user service is still admitted
		// from its jsread entry.
		reader := connectService(t, cluster.Servers[at].URL(), hourLong(stepdownAccount), natsgrant.JSReadInbox)
		cid, err := reader.GetClientID()
		require.NoError(t, err)
		require.Equal(t, "jsread/"+stepdownAccount, authorizedUser(t, cluster.Servers[at], cid))
	})
}
