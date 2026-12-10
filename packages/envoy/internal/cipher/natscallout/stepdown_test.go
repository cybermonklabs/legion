//go:build unix

package natscallout

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnkeys"
)

// The durable consumer the admin gives the notification stream on the step-down cluster, the
// subject of the one message it stores there, and the notification subject the step-down client
// publishes to and is refused.
const (
	stepdownDurable = "example-stepdown-durable"
	stepdownStored  = "notifications.example.stored"
	stepdownRefused = "notifications.example.stepdown"
)

// stepDownWait bounds one preferred leader step-down request. Only the current leader of the
// stream's or consumer's group acts on it, and success follows StepDown, not the election
// (nats-server v2.15.1, jsStreamLeaderStepDownRequest and jsConsumerLeaderStepDownRequest). A
// member that counts the meta group or the stream's or consumer's group as having no leader
// answers error 503/10008, which fails the row immediately, so each send first waits for a
// settled three-copy group (not merely one online, current replica). That reported-state check
// does not guarantee that no replica is leaderless, that no election happens between the read and
// the send, or that error 503/10008 cannot occur. A member that knows the group has a leader and
// is not that leader answers nothing. A request sent across a leader change can draw no answer and
// is sent again.
const stepDownWait = 5 * time.Second

// consumerInfoWait bounds one stream or consumer info read in stepsDown's shared election loop.
// A member that still counts the gone leader can answer nothing (jsStreamInfoRequest and
// jsConsumerInfoRequest), so the loop reads again. This 250 ms per-read limit is separate from the
// settled three-copy group predicate and guards one read, not the whole election: a settled group
// answers within a few milliseconds, and each unanswered read costs the whole bound. testnats
// keeps its longer bound for its own reads (readWait).
const consumerInfoWait = 250 * time.Millisecond

// stepDownGroupSettled matches testnats's settled predicate for a three-copy group (a named leader
// with LeaderSince set, two replicas, and every replica current and online), with an additional
// nil guard on each replica entry. Choosing a preferred member and bounding each info read by
// consumerInfoWait (250 ms) stay separate from this predicate.
func stepDownGroupSettled(group *nats.ClusterInfo) bool {
	return group != nil && group.Leader != "" && group.LeaderSince != nil && len(group.Replicas) == 2 &&
		!slices.ContainsFunc(group.Replicas, func(peer *nats.PeerInfo) bool {
			return peer == nil || !peer.Current || peer.Offline
		})
}

// describeStepDownGroup formats group with the leader, LeaderSince, and every replica's name,
// current, offline, active, and lag fields so a give-up names any copy that was not settled.
func describeStepDownGroup(group *nats.ClusterInfo) string {
	peers := make([]string, 0, len(group.Replicas))
	for _, peer := range group.Replicas {
		if peer == nil {
			peers = append(peers, "a nil peer")
			continue
		}
		peers = append(peers, fmt.Sprintf("%s current=%t offline=%t active=%s lag=%d",
			peer.Name, peer.Current, peer.Offline, peer.Active, peer.Lag))
	}
	since := "none"
	if group.LeaderSince != nil {
		since = group.LeaderSince.UTC().Format(time.RFC3339Nano)
	}
	return fmt.Sprintf("%d copies reported, leader %q since %s, replicas [%s]",
		testnats.Copies(group), group.Leader, since, strings.Join(peers, "; "))
}

// stepsDown sends subject as client and waits for a completed election on a different member.
// Before each send, inside this single testwait.Until loop, it waits for a settled three-copy
// group (not merely one online, current replica); separately, it guards against nil replica
// entries, selects a preferred member distinct from the leader from those replicas, and bounds
// each info read by consumerInfoWait (250 ms). Unlike the deployment command's empty body, the
// fixture supplies that preferred body; subject-based permission checks stay unchanged. In
// nats-server v2.15.1, Current is the leader's reported replication-progress view (raft.Peers),
// populated through success-response and catch-up-response paths; it proves neither a current-term
// live acknowledgement nor the follower's local apply/catch-up state, which can still let
// processAppendEntry ignore a transfer. The restored settled predicate does not guarantee that no
// replica is leaderless, that no election occurs between the read and the send, or that error
// 503/10008 cannot occur, and preferred selection does not prevent every ignored transfer. The
// completed-election check and resend repair the cause: a completed same-member election is
// recorded, waits for a settled three-copy group again, and sends again; success without a newer
// LeaderSince only waits. Readiness, sends and elections share one give-up and its history, with
// per-replica diagnostics in the last read. A timeout or the exact already-leader (10005) or
// not-leader (10041) answer reads the group again before another send. Permission refusals, error
// 503/10008, and every other error fail immediately.
func stepsDown(t *testing.T, client *operatorConn, subject string, info func() (*nats.ClusterInfo, error)) {
	t.Helper()
	refusals := []string{
		`Permissions Violation for Publish to "` + subject + `"`,
		`Permissions Violation for Subscription to "` + natsgrant.StepDownInbox,
	}
	type electionState struct {
		LastRead string
		History  []string
	}
	var state electionState
	sends := 0
	var oldLeader string
	var electionSentAt time.Time
	waitingForElection := false
	testwait.Until(t, subject+": a completed election on a different member", func() (electionState, bool) {
		group, err := info()
		switch {
		case err != nil:
			state.LastRead = fmt.Sprintf("the read failed: %v", err)
			return state, false
		case group == nil:
			state.LastRead = "the server reported no cluster for it"
			return state, false
		}
		state.LastRead = describeStepDownGroup(group)
		if waitingForElection {
			if group.Leader == "" || group.LeaderSince == nil || !group.LeaderSince.After(electionSentAt) {
				state.LastRead += "; waiting for the answered send's completed election"
				return state, false
			}
			elected := fmt.Sprintf("send at %s while %s led completed an election: leader %s, LeaderSince %s",
				electionSentAt.Format(time.RFC3339Nano), oldLeader, group.Leader, group.LeaderSince.UTC().Format(time.RFC3339Nano))
			state.History = append(state.History, elected)
			if group.Leader != oldLeader {
				t.Logf("%s: %s; the leader moved to a different member", subject, elected)
				return state, true
			}
			t.Logf("%s: %s; the same member won, so wait for a settled three-copy group and send again", subject, elected)
			waitingForElection = false
			return state, false
		}
		if !stepDownGroupSettled(group) {
			state.LastRead += "; waiting for a settled three-copy group"
			return state, false
		}
		var preferred string
		for _, peer := range group.Replicas {
			if peer.Name != "" && peer.Name != group.Leader {
				preferred = peer.Name
				break
			}
		}
		if preferred == "" {
			state.LastRead += "; waiting for a preferred replica on another member"
			return state, false
		}
		body := encoded(t, map[string]any{"placement": map[string]string{"preferred": preferred}})
		sends++
		led := group.Leader
		sentAt := time.Now().UTC()
		msg, err := client.Request(subject, body, stepDownWait)
		state.History = append(state.History, fmt.Sprintf("send %d at %s while %s led, preferred %s",
			sends, sentAt.Format(time.RFC3339Nano), led, preferred))
		for _, refusal := range refusals {
			if client.errs.seen(refusal) {
				t.Fatalf("%s was refused: %s", subject, client.errs)
			}
		}
		if errors.Is(err, nats.ErrTimeout) {
			state.History = append(state.History, fmt.Sprintf("send %d drew no answer within %s", sends, stepDownWait))
			t.Logf("%s, sent while %s led, drew no answer within %s; sending it again", subject, led, stepDownWait)
			return state, false
		}
		require.NoError(t, err, "%s", subject)
		var answer struct {
			apiAnswer
			Success bool `json:"success"`
		}
		require.NoError(t, json.Unmarshal(msg.Data, &answer), "%s answered %q", subject, msg.Data)
		if answer.Error != nil {
			topologyChanged := (answer.Error.ErrCode == 10005 && answer.Error.Description == fmt.Sprintf("preferred server %q is already leader", preferred)) ||
				(answer.Error.ErrCode == 10041 && answer.Error.Description == "raft: not leader")
			if topologyChanged {
				state.History = append(state.History, fmt.Sprintf("send %d met a topology change: %d %s",
					sends, answer.Error.ErrCode, answer.Error.Description))
				return state, false
			}
			t.Fatalf("%s, sent while %s led, was answered with an error: %s", subject, led, msg.Data)
		}
		require.True(t, answer.Success, "%s, sent while %s led, was answered with no success: %s", subject, led, msg.Data)
		state.History = append(state.History, fmt.Sprintf("send %d answered with success; waiting for its completed election", sends))
		oldLeader, electionSentAt = led, sentAt
		waitingForElection = true
		return state, false
	})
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
// rows: the stream's leader step-down and the consumer's leader step-down each wait for a settled
// three-copy group (not merely one online, current replica) before sending, and supply a preferred
// replica in the request body rather than the deployment command's empty body. Subject-based
// permission checks stay unchanged. Each row requires an answered success and a later completed
// election on a different member; a completed same-member election waits for a settled three-copy
// group again and is sent again. A publish to a
// notifications.> subject is refused by the server, by name; requests for the stream's and
// consumer's info get no answer and are refused, by name. The control is the same cluster with the
// stepdown entry left out of BROKER_NATS_SERVICES: its replica closed and a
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
// connection's /connz, which names jsread/<account>, the account's first entry). A server that
// answers success without stepping down fails the movement wait with its election history.
func TestAStepDownServiceMovesTheNotificationLeadersOnACluster(t *testing.T) {
	t.Parallel()
	listed, err := config.ParseNATSServices("jsread/-/*="+stepdownAccount+" stepdown/-/*="+stepdownAccount, boot.Settings{})
	require.NoError(t, err)
	keys := testnats.NewCalloutKeys(t)
	adminSeed, adminKey := testnkeys.User(t)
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
		stepsDown(t, client, "$JS.API.STREAM.LEADER.STEPDOWN."+bus.Stream, func() (*nats.ClusterInfo, error) {
			info, err := js.StreamInfo(bus.Stream, nats.MaxWait(consumerInfoWait))
			if err != nil {
				return nil, err
			}
			return info.Cluster, nil
		})
	})
	t.Run("the consumer's leader step-down moves its leader", func(t *testing.T) {
		stepsDown(t, client, "$JS.API.CONSUMER.LEADER.STEPDOWN."+bus.Stream+"."+stepdownDurable, func() (*nats.ClusterInfo, error) {
			info, err := js.ConsumerInfo(bus.Stream, stepdownDurable, nats.MaxWait(consumerInfoWait))
			if err != nil {
				return nil, err
			}
			return info.Cluster, nil
		})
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
	t.Run("refused: the consumer's info", func(t *testing.T) {
		client.refused(t, "$JS.API.CONSUMER.INFO."+bus.Stream+"."+stepdownDurable, nil)
	})

	t.Run("control: the stepdown entry left out of BROKER_NATS_SERVICES", func(t *testing.T) {
		first.Close()
		jsreadAlone, err := config.ParseNATSServices("jsread/-/*="+stepdownAccount, boot.Settings{})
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
