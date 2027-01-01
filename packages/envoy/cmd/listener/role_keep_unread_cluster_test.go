package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus/bustest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/session"
	"github.com/cybermonklabs/legion/packages/envoy/internal/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
)

const (
	hubWhole, hubSpoiled   = 0, 2
	hubFirst, hubSecond    = "hub-first", "hub-second"
	hubNone, hubAged       = "hub-none", "hub-aged"
	hubServed, hubOutgoing = "hub-served", "ses_hub_sender"

	hubStreamBytes, hubFillerBytes = 120_000, 10_000
)

type hubListener struct {
	lane  *keptLaneUnderClaim
	cfg   listenerDeliveryHandlerConfig
	sweep *keptRoleSweep
}

type spoiledHub struct {
	cluster   *testnats.Cluster
	met       *metrics.Registry
	counter   *metrics.Counter
	direct    *bus.Client
	listeners []*hubListener
	stopped   []*hubListener
	later     atomic.Int64
	mu        sync.Mutex
	handed    map[string][]string
	msgs      string
	keys      map[string]map[string]string
	at        map[string]map[string]uint64
}

func startHub(t *testing.T) *spoiledHub {
	t.Helper()
	h := &spoiledHub{cluster: testnats.StartClusterPart(t, 3, 3), met: metrics.New(), handed: map[string][]string{},
		keys: map[string]map[string]string{}, at: map[string]map[string]uint64{}}
	h.counter = bus.RegisterUnreadableSubjects(h.met)
	h.direct = h.connect(t, h.cluster.URLs()[hubWhole])
	h.msgs = filepath.Join(h.cluster.Servers[hubSpoiled].StoreDir(), "jetstream", "$G", "streams", bus.Stream, "msgs")
	return h
}

func (h *spoiledHub) connect(t *testing.T, url string, options ...bus.ConnectOption) *bus.Client {
	t.Helper()
	client, err := bus.ConnectOwningStream([]string{url}, heldClient(t, append([]bus.ConnectOption{bus.WithReplicas(3), bus.WithStreamMaxBytes(hubStreamBytes)}, options...)...)...)
	if err != nil {
		t.Fatalf("connect to the hub: %v", err)
	}
	t.Cleanup(client.Close)
	return client
}

func (h *spoiledHub) listen(t *testing.T, url string) *hubListener {
	t.Helper()
	client := h.connect(t, url, bus.WithUnreadableSubjects(h.counter, "listener"))
	harness := newListenerDeliveryHarnessAt(t, client, clocktest.New(time.Now()).Now, []store.OpenOption{store.WithReplicas(3)}, session.WithSessionReplicas(3))
	lane := newKeptLaneUnderClaim(t, harness, func(_ int, holder string, item contracts.Envelope) error {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.handed[holder] = append(h.handed[holder], item.DedupeKey)
		return nil
	})
	l := &hubListener{lane: lane, cfg: *lane.deps.delivery, sweep: newKeptRoleSweep()}
	l.cfg.now = func() time.Time { return time.Now().Add(time.Duration(h.later.Load())) }
	h.listeners = append(h.listeners, l)
	return l
}

func (h *spoiledHub) listenTwice(t *testing.T) {
	t.Helper()
	for range 2 {
		h.listen(t, h.cluster.URLs()[hubWhole])
	}
}

func (h *spoiledHub) keep(t *testing.T, role, words string) {
	t.Helper()
	h.keepItem(t, role, words, listenerTestEnvelope(contracts.RoleTopicPrefix+role, role+"-"+words))
}

func (h *spoiledHub) keepItem(t *testing.T, role, words string, item contracts.Envelope) {
	t.Helper()
	ack, err := h.direct.PublishStoredAckKeptFor(testwait.Context(t), bus.KeptRoleSubject(role), item, bus.KeptMsgID(bus.MsgIDKey(item).String(), role), bus.Keep{})
	if err != nil {
		t.Fatalf("keep %s for role %s: %v", words, role, err)
	}
	if h.keys[role] == nil {
		h.keys[role], h.at[role] = map[string]string{}, map[string]uint64{}
	}
	h.keys[role][words], h.at[role][words] = roleForwardDedupePrefix+item.DedupeKey, ack.Sequence
}

func (h *spoiledHub) hold(t *testing.T, roles ...string) {
	t.Helper()
	for _, role := range roles {
		claimRoleWith(t, h.listeners[0].lane.harness, keptHolderOf(role), role, liveRoleActEntry)
	}
}

func (h *spoiledHub) rollTo(t *testing.T, block string) {
	t.Helper()
	for range 8 {
		h.cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, streamLastSeq(t, h.direct))
		if _, err := os.Stat(filepath.Join(h.msgs, block)); err == nil {
			return
		}
		if _, err := h.direct.JS().Publish("notifications.team.filler", make([]byte, hubFillerBytes)); err != nil {
			t.Fatalf("store a filler: %v", err)
		}
	}
	t.Fatalf("the stream has not rolled to %s", block)
}

func (h *spoiledHub) leaderName(t *testing.T) string {
	t.Helper()
	held := testwait.Context(t)
	return testwait.Until(t, "the stream's leader to give its name", func() (string, bool) {
		ctx, cancel := context.WithTimeout(held, time.Second)
		defer cancel()
		leader, err := h.direct.StreamLeader(ctx)
		if err != nil {
			return err.Error(), false
		}
		return leader.Name, true
	})
}

func (h *spoiledHub) lead(t *testing.T, member int) {
	t.Helper()
	before := h.leaderName(t)
	h.cluster.MoveStreamLeader(t, bus.Stream, member)
	after := h.leaderName(t)
	t.Logf("%s led the stream, and %s leads it now; the server with the damage is %s", before, after, h.cluster.Name(hubSpoiled))
	if after != h.cluster.Name(member) {
		t.Fatalf("%s leads the stream, want %s", after, h.cluster.Name(member))
	}
}

func (h *spoiledHub) spoil(t *testing.T, blocks ...string) {
	t.Helper()
	h.cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, streamLastSeq(t, h.direct))
	h.cluster.Servers[hubSpoiled].Stop(t)
	for _, block := range blocks {
		path := filepath.Join(h.msgs, block)
		if err := os.Remove(path); err != nil {
			t.Fatal(err)
		}
		if err := os.Mkdir(path, 0o750); err != nil {
			t.Fatal(err)
		}
	}
	h.cluster.Servers[hubSpoiled].Start(t)
	h.cluster.AwaitReady(t)
	for _, stream := range []string{bus.Stream, "KV_" + bus.InterestBucket, "KV_" + bus.RoleClaimBucket, "KV_" + bus.SessionBucket} {
		h.cluster.AwaitAgreedStreamLeader(t, stream)
	}
}

func (h *spoiledHub) requireLeaderReads(t *testing.T, role, words string, reads bool) {
	t.Helper()
	seq := h.at[role][words]
	stored, err := h.direct.StoredMessageAt(testwait.Context(t), bus.KeptRoleSubject(role), seq)
	if reads && (err != nil || stored.Sequence != seq) || !reads && !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the leader %s answers the message at %d with the one at %d (%v), want it read: %t", h.leaderName(t), seq, stored.Sequence, err, reads)
	}
	t.Logf("the leader %s reads the message at %d: %t (%v)", h.leaderName(t), seq, reads, err)
}

func (h *spoiledHub) sweepAll(t *testing.T) {
	t.Helper()
	for _, l := range h.listeners {
		sweepAgain(t, l.cfg, l.sweep)
	}
}

func (h *spoiledHub) requireHanded(t *testing.T, when, role string, words ...string) {
	t.Helper()
	var want []string
	for _, word := range words {
		want = append(want, h.keys[role][word])
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if got := h.handed[keptHolderOf(role)]; !slices.Equal(got, want) {
		t.Errorf("%s the holder of %s has %v, want %v", when, role, got, want)
	}
}

func (h *spoiledHub) lines(line, role string) []map[string]any {
	var found []map[string]any
	for _, l := range slices.Concat(h.stopped, h.listeners) {
		found = append(found, linesIn(l.lane.harness.logs.String(), line, map[string]any{"role": role, "level": "ERROR"})...)
	}
	return found
}

func (h *spoiledHub) requireLines(t *testing.T, when, line, role string, want int) {
	t.Helper()
	if found := h.lines(line, role); len(found) != want {
		t.Errorf("%s the listeners wrote %d ERROR lines %.60q for role %s, want %d: %v", when, len(found), line, role, want, found)
	}
}

func (h *spoiledHub) requireCount(t *testing.T, when string, want int) {
	t.Helper()
	reply := httptest.NewRecorder()
	h.met.Handler().ServeHTTP(reply, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if counted, _ := bodySeriesValue(reply.Body.String(), `envoy_unreadable_subject_total{stream="ENVOY_NOTIFICATIONS",writer="listener_role"}`); int(counted) != want {
		t.Errorf("%s the listeners counted %v unreadable subjects, want %d", when, counted, want)
	}
}

func (h *spoiledHub) gaps(t *testing.T, role string) []bus.KeptGap {
	t.Helper()
	stored, err := h.direct.ReadKeptRoleCursor(testwait.Context(t), role)
	if err != nil {
		t.Fatalf("read role %s's cursor: %v", role, err)
	}
	return stored.Cursor.Gaps
}

func (h *spoiledHub) requireGapOver(t *testing.T, when, role, words string) {
	t.Helper()
	if gaps := h.gaps(t, role); len(gaps) != 1 || !gaps[0].Holds(h.at[role][words]) {
		t.Errorf("%s role %s's cursor names the gaps %+v, want one over the message at %d", when, role, gaps, h.at[role][words])
	}
}

func (h *spoiledHub) requireNoGap(t *testing.T, when, role string) {
	t.Helper()
	if gaps := h.gaps(t, role); len(gaps) != 0 {
		t.Errorf("%s role %s's cursor names the gaps %+v, want none", when, role, gaps)
	}
}

func (h *spoiledHub) notices(t *testing.T, role string) func() []uint64 {
	t.Helper()
	told, err := h.direct.Conn.SubscribeSync(bus.KeptExpiredSubject(role))
	if err != nil {
		t.Fatalf("listen for the expiry notices of role %s: %v", role, err)
	}
	var sequences []uint64
	return func() []uint64 {
		t.Helper()
		if err := h.direct.Conn.Flush(); err != nil {
			t.Fatalf("wait for the expiry notices of role %s: %v", role, err)
		}
		for {
			if waiting, _, err := told.Pending(); err != nil || waiting == 0 {
				return sequences
			}
			message, err := told.NextMsgWithContext(testwait.Context(t))
			if err != nil {
				t.Fatalf("take an expiry notice of role %s: %v", role, err)
			}
			var notice bus.KeptCopyExpiry
			if err := json.Unmarshal(message.Data, &notice); err != nil {
				t.Fatalf("decode an expiry notice of role %s: %v", role, err)
			}
			sequences = append(sequences, notice.Sequence)
		}
	}
}

func (h *spoiledHub) requireNotices(t *testing.T, when string, got []uint64, role string, words ...string) {
	t.Helper()
	var want []uint64
	for _, word := range words {
		want = append(want, h.at[role][word])
	}
	if !slices.Equal(got, want) {
		t.Errorf("%s Dispatch was told of the ends of the messages at %v of role %s, want those at %v", when, got, role, want)
	}
}

func startHubWithASpoiledBlock(t *testing.T) *spoiledHub {
	t.Helper()
	h := startHub(t)
	h.listenTwice(t)
	for _, role := range []string{hubFirst, hubSecond, hubNone} {
		h.keep(t, role, "before")
	}
	h.rollTo(t, "2.blk")
	h.keep(t, hubFirst, "inside")
	h.keepItem(t, hubAged, "inside", outboxCopy(hubAged, hubOutgoing, "an event in the block"))
	h.keep(t, hubSecond, "inside")
	h.rollTo(t, "3.blk")
	for i := range 2 {
		for _, role := range []string{hubFirst, hubSecond, hubNone} {
			h.keep(t, role, fmt.Sprintf("behind-%d", i))
		}
	}
	h.keepItem(t, hubAged, "behind", outboxCopy(hubAged, hubOutgoing, "an event behind the block"))
	h.hold(t, hubFirst, hubSecond, hubNone)
	h.spoil(t, "2.blk")
	h.lead(t, hubSpoiled)
	h.requireLeaderReads(t, hubFirst, "inside", false)
	h.requireLeaderReads(t, hubFirst, "behind-0", true)
	return h
}

func TestOnThreeServersOneLineAndOneCountTellOfEachGapBehindWhichMessagesGoOut(t *testing.T) {
	t.Parallel()
	h := startHubWithASpoiledBlock(t)

	sweepAgain(t, h.listeners[0].cfg, h.listeners[0].sweep)
	for _, role := range []string{hubFirst, hubSecond, hubNone} {
		h.requireHanded(t, "after one pass of one listener", role, "before", "behind-0", "behind-1")
	}
	h.sweepAll(t)
	h.sweepAll(t)

	for _, role := range []string{hubFirst, hubSecond, hubNone} {
		h.requireHanded(t, "after more passes of both", role, "before", "behind-0", "behind-1")
	}
	for _, role := range []string{hubFirst, hubSecond} {
		h.requireGapOver(t, "behind the block", role, "inside")
		h.requireLines(t, "behind the block", keptGapLine, role, 1)
		for _, line := range h.lines(keptGapLine, role) {
			from, _ := line["from_sequence"].(float64)
			through, _ := line["through_sequence"].(float64)
			if inside := float64(h.at[role]["inside"]); from == 0 || from > inside || through < inside || !strings.Contains(fmt.Sprint(line["msg"]), "another server leads the stream") {
				t.Errorf("the line of role %s's gap is %v, want it to name a range over %v and to say that another leader brings the messages back", role, line, inside)
			}
		}
	}
	h.requireNoGap(t, "with nothing in the block", hubNone)
	h.requireLines(t, "with nothing in the block", keptGapLine, hubNone, 0)
	h.requireCount(t, "after all passes, with three gaps", 3)
}

func TestOnThreeServersTwoDrainsAtOneGapAtTheSameMomentTellOfItOnce(t *testing.T) {
	t.Parallel()
	h := startHubWithASpoiledBlock(t)
	ctx, lane := testwait.Context(t), keptLane{role: hubFirst}
	writeCursor(t, h.direct, hubFirst, bus.KeptRoleCursor{Kept: h.at[hubFirst]["before"]}, 0)
	for _, l := range h.listeners {
		if _, walked := walkKeptRoles(ctx, l.cfg, l.sweep); !walked {
			t.Fatal("a listener's walk of the kept messages did not end")
		}
	}
	head, err := readKeptLaneHead(ctx, h.direct, lane)
	if err != nil {
		t.Fatalf("read the head that both drains start from: %v", err)
	}

	for i, want := range []roleKeepDrainEnd{roleKeepLaneDrained, roleKeepLaneBusy} {
		result, err := walkKeptRole(ctx, h.listeners[i].cfg, lane, keptHolderOf(hubFirst), liveRoleActEntry, head, time.Now, reportsInline)
		if err != nil || result.end != want {
			t.Errorf("drain %d from the one head ended as %v (%v), want %v", i+1, result.end, err, want)
		}
		h.requireLines(t, fmt.Sprintf("after drain %d", i+1), keptGapLine, hubFirst, 1)
		h.requireCount(t, fmt.Sprintf("after drain %d", i+1), 1)
	}

	h.requireHanded(t, "after both drains", hubFirst, "behind-0", "behind-1")
	h.requireGapOver(t, "after both drains", hubFirst, "inside")
}

func TestOnThreeServersAGapEndsOnceItsMessagesArriveOrLeave(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		ends    func(t *testing.T, h *spoiledHub)
		arrives []string
	}{
		{name: "a server that can read them leads", ends: func(t *testing.T, h *spoiledHub) {
			h.lead(t, hubWhole)
			h.requireLeaderReads(t, hubFirst, "inside", true)
		}, arrives: []string{"inside"}},
		{name: "the stream of the server that leads next no longer holds their numbers", ends: func(t *testing.T, h *spoiledHub) {
			h.lead(t, hubWhole)
			t.Cleanup(func() { h.cluster.Servers[hubSpoiled].Stop(t) })
			if err := h.direct.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: h.at[hubFirst]["behind-0"]}); err != nil {
				t.Fatalf("let the stream drop the block and what lies before it: %v", err)
			}
		}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHubWithASpoiledBlock(t)
			h.sweepAll(t)
			for _, role := range []string{hubFirst, hubSecond} {
				h.requireGapOver(t, "before the end of the gap", role, "inside")
			}

			row.ends(t, h)
			h.sweepAll(t)
			h.sweepAll(t)

			for _, role := range []string{hubFirst, hubSecond} {
				h.requireHanded(t, "after the end of the gap", role, slices.Concat([]string{"before", "behind-0", "behind-1"}, row.arrives)...)
				h.requireNoGap(t, "after the end of the gap", role)
				h.requireLines(t, "after the end of the gap", keptGapLine, role, 1)
			}
			h.requireHanded(t, "after the end of the gap", hubNone, "before", "behind-0", "behind-1")
		})
	}
}

func TestOnThreeServersARestartOfTheListenersForgetsNoGap(t *testing.T) {
	t.Parallel()
	h := startHubWithASpoiledBlock(t)
	h.sweepAll(t)
	for _, l := range h.listeners {
		l.lane.harness.client.Close()
	}
	h.stopped, h.listeners = h.listeners, nil
	h.listenTwice(t)
	for _, role := range []string{hubFirst, hubSecond} {
		h.requireHanded(t, "before the leader changes", role, "before", "behind-0", "behind-1")
	}

	h.lead(t, hubWhole)
	h.requireLeaderReads(t, hubFirst, "inside", true)
	h.sweepAll(t)
	h.sweepAll(t)

	for _, role := range []string{hubFirst, hubSecond} {
		h.requireHanded(t, "after the restart and the change of the leader", role, "before", "behind-0", "behind-1", "inside")
		h.requireNoGap(t, "after the restart and the change of the leader", role)
		h.requireLines(t, "after the restart and the change of the leader", keptGapLine, role, 1)
	}
}

func TestOnThreeServersALaterWriteKeepsTheGapAndAnEndedHourIsToldOnce(t *testing.T) {
	t.Parallel()
	h := startHubWithASpoiledBlock(t)
	told := h.notices(t, hubAged)
	h.sweepAll(t)

	h.keep(t, hubFirst, "late")
	h.sweepAll(t)
	h.requireHanded(t, "after a later message", hubFirst, "before", "behind-0", "behind-1", "late")
	h.requireGapOver(t, "after a later message", hubFirst, "inside")

	h.later.Store(int64(roleKeepWindow + time.Minute))
	h.sweepAll(t)
	h.sweepAll(t)
	h.requireNotices(t, "while the leader cannot read the block", told(), hubAged, "behind")
	h.requireGapOver(t, "after a notice behind the block", hubAged, "inside")

	h.lead(t, hubWhole)
	h.requireLeaderReads(t, hubAged, "inside", true)
	h.sweepAll(t)
	h.sweepAll(t)

	h.requireNotices(t, "once the leader can read the block", told(), hubAged, "behind", "inside")
	h.requireNoGap(t, "once the leader can read the block", hubAged)
}

func TestOnThreeServersOneDamagedMessageIsToldOnceAndNeverHandedOver(t *testing.T) {
	t.Parallel()
	const damaged, leaves, ended = "hub-damaged", "hub-leaves", "hub-ended"
	h := startHub(t)
	reads := bustest.StartUnreadableReads(t, h.cluster.URLs()[hubWhole])
	h.keep(t, leaves, "expires")
	h.keep(t, leaves, "stays")
	h.keep(t, ended, "one")
	h.keep(t, ended, "two")
	writeCursor(t, h.direct, ended, bus.KeptRoleCursor{Kept: h.at[ended]["two"]}, 0)
	h.keep(t, damaged, "before")
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+damaged, damaged+"-spoiled")
	item.PayloadSummary = "the one with a changed byte 5c81e7"
	h.keepItem(t, damaged, "spoiled", item)
	h.keep(t, damaged, "behind")
	h.cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, streamLastSeq(t, h.direct))
	h.cluster.Servers[hubSpoiled].FlipStored(t, bus.Stream, []byte(item.PayloadSummary))
	h.cluster.AwaitReady(t)
	h.lead(t, hubSpoiled)
	h.requireLeaderReads(t, damaged, "spoiled", false)
	h.requireLeaderReads(t, damaged, "behind", true)

	l := h.listen(t, reads.URL())
	h.hold(t, damaged, leaves, ended)
	var expires sync.Once
	reads.Before(func(read bustest.StoredRead) {
		if read.Kind == bustest.LastRead && read.Subject == bus.KeptFilter() {
			expires.Do(func() {
				if err := h.direct.JS().PurgeStream(bus.Stream, &natsgo.StreamPurgeRequest{Sequence: h.at[leaves]["expires"] + 1}); err != nil {
					t.Errorf("let the message at %d leave: %v", h.at[leaves]["expires"], err)
				}
			})
		}
	})

	sweepAgain(t, l.cfg, l.sweep)
	h.requireHanded(t, "past the damaged message", damaged, "before", "behind")
	h.requireHanded(t, "after a message that expired", leaves, "stays")
	for _, role := range []string{damaged, leaves, ended} {
		h.requireLines(t, "after one pass", keptMissingLine, role, 0)
	}
	h.requireCount(t, "after one pass", 0)
	for range 3 {
		h.sweepAll(t)
	}
	h.requireLines(t, "after four passes", keptMissingLine, damaged, 1)
	h.requireLines(t, "after four passes", keptMissingLine, leaves, 0)
	h.requireLines(t, "after four passes", keptMissingLine, ended, 0)
	h.requireCount(t, "after four passes", 1)

	h.lead(t, hubWhole)
	h.requireLeaderReads(t, damaged, "spoiled", true)
	h.sweepAll(t)
	h.sweepAll(t)

	h.requireHanded(t, "once the leader can read it", damaged, "before", "behind")
	h.requireHanded(t, "through all of it", ended)
	h.requireLines(t, "once the leader can read it", keptMissingLine, damaged, 1)
	h.requireCount(t, "once the leader can read it", 1)
}

func TestOnThreeServersARoleWhoseRecordLiesInTheBlockLosesAndRepeatsNothing(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.listenTwice(t)
	h.keep(t, hubServed, "done")
	h.keep(t, hubServed, "owed")
	h.keepItem(t, hubAged, "done", outboxCopy(hubAged, hubOutgoing, "an event that was handed over"))
	h.keepItem(t, hubAged, "owed", outboxCopy(hubAged, hubOutgoing, "an event that nobody has"))
	h.rollTo(t, "2.blk")
	record := writeCursor(t, h.direct, hubServed, bus.KeptRoleCursor{Kept: h.at[hubServed]["done"]}, 0)
	writeCursor(t, h.direct, hubAged, bus.KeptRoleCursor{Kept: h.at[hubAged]["done"]}, 0)
	h.keep(t, hubServed, "inside")
	h.rollTo(t, "3.blk")
	h.keep(t, hubServed, "behind-0")
	h.keep(t, hubServed, "behind-1")
	h.keepItem(t, hubAged, "behind", outboxCopy(hubAged, hubOutgoing, "an event behind the block"))
	h.hold(t, hubServed)
	told := h.notices(t, hubAged)
	h.spoil(t, "2.blk")
	h.lead(t, hubSpoiled)
	h.requireLeaderReads(t, hubServed, "inside", false)
	h.requireLeaderReads(t, hubServed, "done", true)
	if stored, err := h.direct.ReadKeptRoleCursor(testwait.Context(t), hubServed); !errors.Is(err, bus.ErrUnreadableSubject) {
		t.Fatalf("the leader reads the record at %d as %+v (%v), want bus.ErrUnreadableSubject", record, stored, err)
	}

	h.sweepAll(t)
	h.sweepAll(t)
	h.requireHanded(t, "while the leader cannot read the record", hubServed, "behind-0", "behind-1")
	h.requireLines(t, "while the leader cannot read the record", keptCursorGapLine, hubServed, 1)
	h.requireCount(t, "with two roles whose record lies in the block", 2)
	last := streamLastSeq(t, h.direct)
	h.cluster.AwaitStreamStored(t, "$G", bus.Stream, 3, last)
	h.later.Store(int64(roleKeepWindow + time.Minute))
	h.sweepAll(t)
	h.sweepAll(t)
	h.requireNotices(t, "while the leader cannot read the record", told(), hubAged, "behind")

	h.later.Store(0)
	written := h.gaps(t, hubServed)
	h.lead(t, hubWhole)
	h.requireLeaderReads(t, hubServed, "inside", true)
	if gaps := h.gaps(t, hubServed); len(written) != 1 || !slices.Equal(gaps, written) {
		t.Errorf("the next leader holds a record of role %s with the gaps %+v, want the %+v that the listener wrote under the former one", hubServed, gaps, written)
	}
	h.sweepAll(t)
	h.sweepAll(t)
	h.requireHanded(t, "once the leader can read the record", hubServed, "behind-0", "behind-1", "owed", "inside")
	h.requireNoGap(t, "once the leader can read the record", hubServed)

	h.later.Store(int64(roleKeepWindow + time.Minute))
	h.sweepAll(t)
	h.sweepAll(t)
	h.requireNotices(t, "once the leader can read the record", told(), hubAged, "behind", "owed")
	h.requireNoGap(t, "once the leader can read the record", hubAged)
}

func TestOnThreeServersAHolderWhoComesLateGetsEachMessageOfTheBlockOnce(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		hours bool
	}{
		{name: "the role is held in time"},
		{name: "the hour ends first", hours: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.listenTwice(t)
			h.keep(t, hubNone, "before")
			h.rollTo(t, "2.blk")
			h.keep(t, hubNone, "inside")
			h.keep(t, hubFirst, "inside-0")
			h.keepItem(t, hubAged, "inside", outboxCopy(hubAged, hubOutgoing, "an event in the block"))
			letter := listenerCopy(hubAged, hubOutgoing, "a message in the block")
			h.keepItem(t, hubAged, "message", letter)
			h.keep(t, hubFirst, "inside-1")
			h.rollTo(t, "3.blk")
			h.keep(t, hubFirst, "behind")
			h.keepItem(t, hubAged, "behind", outboxCopy(hubAged, hubOutgoing, "an event behind the block"))
			h.hold(t, hubNone)
			told := h.notices(t, hubAged)
			h.spoil(t, "2.blk")
			h.lead(t, hubSpoiled)
			h.requireLeaderReads(t, hubFirst, "inside-0", false)
			h.sweepAll(t)
			h.requireGapOver(t, "with nobody in the role", hubFirst, "inside-0")

			h.lead(t, hubWhole)
			h.requireLeaderReads(t, hubFirst, "inside-0", true)
			h.sweepAll(t)
			h.sweepAll(t)
			if row.hours {
				h.later.Store(int64(roleKeepWindow + time.Minute))
				h.sweepAll(t)
				h.sweepAll(t)
				h.requireNotices(t, "once the hour has ended", told(), hubAged, "inside", "behind")
				if letters := deadLettersOf(h.envelopes(t, deadLetterSubject(hubOutgoing)), letter.EventID); len(letters) != 1 {
					t.Errorf("once the hour has ended the sender of the message in the block has %d dead letters, want one", len(letters))
				}
				h.requireNoGap(t, "once the hour has ended", hubAged)
				return
			}
			h.hold(t, hubFirst)
			h.sweepAll(t)
			h.sweepAll(t)
			h.requireHanded(t, "once the role is held", hubFirst, "inside-0", "inside-1", "behind")
			h.requireNoGap(t, "once the role is held", hubFirst)
		})
	}
}

func (h *spoiledHub) envelopes(t *testing.T, subject string) []contracts.Envelope {
	t.Helper()
	stored, err := readStored(testwait.Context(t), h.direct, subject)
	if err != nil {
		t.Fatalf("read %s: %v", subject, err)
	}
	items := make([]contracts.Envelope, len(stored))
	for i, message := range stored {
		if err := json.Unmarshal(message.Data, &items[i]); err != nil {
			t.Fatalf("decode the message at %d: %v", message.Sequence, err)
		}
	}
	return items
}

func TestOnThreeServersARoleWhoseOnlyMessagesLieInTheBlockIsToldOfOnce(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.listenTwice(t)
	h.keep(t, hubNone, "before")
	h.rollTo(t, "2.blk")
	h.keep(t, hubFirst, "inside-0")
	h.keep(t, hubFirst, "inside-1")
	h.rollTo(t, "3.blk")
	h.keep(t, hubNone, "behind")
	h.spoil(t, "2.blk")
	h.lead(t, hubSpoiled)
	h.requireLeaderReads(t, hubFirst, "inside-0", false)

	for range 3 {
		h.sweepAll(t)
	}

	h.requireLines(t, "after three sweeps of both listeners", keptGapLine, hubFirst, 1)
	h.requireLines(t, "after three sweeps of both listeners", keptMissingLine, hubFirst, 0)
	h.requireCount(t, "after three sweeps of both listeners", 1)
	h.requireGapOver(t, "after three sweeps of both listeners", hubFirst, "inside-0")

	h.lead(t, hubWhole)
	h.hold(t, hubFirst)
	h.sweepAll(t)
	h.sweepAll(t)
	h.requireHanded(t, "once the leader can read the block", hubFirst, "inside-0", "inside-1")
	h.requireNoGap(t, "once the leader can read the block", hubFirst)
}

func (h *spoiledHub) makeRoomForFiveBlocks(t *testing.T) {
	t.Helper()
	info, err := h.direct.JS().StreamInfo(bus.Stream)
	if err != nil {
		t.Fatal(err)
	}
	info.Config.MaxBytes = 2 * hubStreamBytes
	if _, err := h.direct.JS().UpdateStream(&info.Config); err != nil {
		t.Fatalf("make room for five blocks: %v", err)
	}
}

func TestOnThreeServersARoleIsToldOfThoughNoKeptMessageLiesBehindTheBlock(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.listenTwice(t)
	h.rollTo(t, "2.blk")
	h.keep(t, hubFirst, "inside")
	h.rollTo(t, "3.blk")
	h.spoil(t, "2.blk")
	h.lead(t, hubSpoiled)
	h.requireLeaderReads(t, hubFirst, "inside", false)

	for range 3 {
		h.sweepAll(t)
	}
	h.requireLines(t, "with nothing kept behind the block", keptGapLine, hubFirst, 1)
	h.requireCount(t, "with nothing kept behind the block", 1)

	h.lead(t, hubWhole)
	h.hold(t, hubFirst)
	h.sweepAll(t)
	h.sweepAll(t)
	h.requireHanded(t, "once the leader can read the block", hubFirst, "inside")
	h.requireNoGap(t, "once the leader can read the block", hubFirst)
}

func TestOnThreeServersADamagedMessageIsToldBesideAnotherRolesBlock(t *testing.T) {
	t.Parallel()
	const damaged = "hub-damaged"
	h := startHub(t)
	h.listen(t, h.cluster.URLs()[hubWhole])
	item := listenerTestEnvelope(contracts.RoleTopicPrefix+damaged, damaged+"-spoiled")
	item.PayloadSummary = "the one with a changed byte 5c81e7"
	h.keepItem(t, damaged, "spoiled", item)
	h.keep(t, hubFirst, "before")
	h.keep(t, damaged, "after")
	h.rollTo(t, "2.blk")
	h.keep(t, hubFirst, "inside")
	h.rollTo(t, "3.blk")
	h.cluster.Servers[hubSpoiled].FlipStored(t, bus.Stream, []byte(item.PayloadSummary))
	h.cluster.AwaitReady(t)
	h.spoil(t, "2.blk")
	h.lead(t, hubSpoiled)
	h.requireLeaderReads(t, damaged, "spoiled", false)
	h.requireLeaderReads(t, damaged, "after", true)
	h.requireLeaderReads(t, hubFirst, "inside", false)

	for i := range 2 {
		if i != 0 {
			h.listen(t, h.cluster.URLs()[hubWhole])
		}
		l := h.listeners[i]
		sweepAgain(t, l.cfg, l.sweep)
		h.requireLines(t, "after the first sweep of a listener", keptMissingLine, damaged, i)
		sweepAgain(t, l.cfg, l.sweep)
		h.requireLines(t, "after the second sweep of a listener", keptMissingLine, damaged, i+1)
		if warned := linesIn(l.lane.harness.logs.String(), keptPartLine, map[string]any{"level": "WARN"}); len(warned) == 0 {
			t.Errorf("listener %d wrote no warning on the block", i)
		}
	}

	h.hold(t, damaged, hubFirst)
	h.sweepAll(t)
	h.sweepAll(t)
	h.requireHanded(t, "once the roles are held", damaged, "after")
	h.requireHanded(t, "once the roles are held", hubFirst, "before")
	h.requireLines(t, "once the roles are held", keptMissingLine, damaged, 2)
	h.requireLines(t, "once the roles are held", keptGapLine, damaged, 0)
	h.requireLines(t, "once the roles are held", keptGapLine, hubFirst, 1)
	h.requireCount(t, "once the roles are held", 3)
}

func TestOnThreeServersWhatLiesBetweenTwoBlocksGoesOutAtOnce(t *testing.T) {
	t.Parallel()
	h := startHub(t)
	h.makeRoomForFiveBlocks(t)
	h.listenTwice(t)
	h.keep(t, hubFirst, "before")
	h.rollTo(t, "2.blk")
	h.keep(t, hubFirst, "inside-0")
	h.rollTo(t, "3.blk")
	h.keep(t, hubFirst, "between-0")
	for before := h.at[hubFirst]["before"]; streamLastSeq(t, h.direct)+1-before < 2*(h.at[hubFirst]["between-0"]-before); {
		if _, err := h.direct.JS().Publish("notifications.team.filler", []byte("x")); err != nil {
			t.Fatalf("store a filler: %v", err)
		}
	}
	h.keep(t, hubFirst, "between-1")
	h.rollTo(t, "4.blk")
	h.keep(t, hubFirst, "inside-1")
	h.rollTo(t, "5.blk")
	h.keep(t, hubFirst, "behind")
	h.hold(t, hubFirst)
	h.spoil(t, "2.blk", "4.blk")
	h.lead(t, hubSpoiled)
	h.requireLeaderReads(t, hubFirst, "inside-0", false)
	h.requireLeaderReads(t, hubFirst, "inside-1", false)

	for range 2 {
		h.sweepAll(t)
	}
	h.requireHanded(t, "with two blocks that cannot be read", hubFirst, "before", "between-0", "between-1", "behind")
	h.requireLines(t, "with two blocks that cannot be read", keptGapLine, hubFirst, 2)
	h.requireCount(t, "with two blocks that cannot be read", 2)

	h.lead(t, hubWhole)
	h.sweepAll(t)
	h.sweepAll(t)
	h.requireHanded(t, "once the leader can read both", hubFirst, "before", "between-0", "between-1", "behind", "inside-0", "inside-1")
	h.requireNoGap(t, "once the leader can read both", hubFirst)
}

func TestOnThreeServersAClaimWhileTheWalkStandsBetweenTwoBlocksRepeatsNothing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		behind bool
	}{
		{name: "the walk stands between the blocks"},
		{name: "the newest walk began behind both blocks", behind: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			h := startHub(t)
			h.makeRoomForFiveBlocks(t)
			h.listen(t, h.cluster.URLs()[hubWhole])
			h.keep(t, hubNone, "before")
			h.rollTo(t, "2.blk")
			h.keep(t, hubServed, "inside-0")
			h.rollTo(t, "3.blk")
			h.keep(t, hubServed, "between-0")
			h.keep(t, hubServed, "between-1")
			h.rollTo(t, "4.blk")
			writeCursor(t, h.direct, hubServed, bus.KeptRoleCursor{Kept: h.at[hubServed]["between-0"]}, 0)
			h.keep(t, hubServed, "inside-1")
			h.rollTo(t, "5.blk")
			h.keep(t, hubServed, "behind")
			h.hold(t, hubServed)
			h.spoil(t, "2.blk", "4.blk")
			h.lead(t, hubSpoiled)
			h.requireLeaderReads(t, hubServed, "between-0", true)
			ctx, l := testwait.Context(t), h.listeners[0]
			walks := &l.cfg.roleKeepDrains.walks
			end, leader, err := l.cfg.client.NewestKeptPosition(ctx)
			if err != nil {
				t.Fatal(err)
			}
			walk := walks.begin(0, end, leader)
			walkTo := func(until uint64) {
				t.Helper()
				for walk.through < until {
					stored, err := nextReadableKept(ctx, l.cfg, leader, walk.through+1, end.Sequence)
					if err != nil {
						t.Fatal(err)
					}
					walks.found(walk, stored)
				}
			}
			walkTo(h.at[hubServed]["between-0"])
			drain := func() error {
				claimed, cancel := context.WithTimeout(ctx, 3*time.Second)
				defer cancel()
				return drainKeptRole(claimed, l.cfg, hubServed, l.cfg.now)
			}

			if row.behind {
				walks.finish(walk)
				walk = walks.begin(h.at[hubServed]["behind"], end, leader)
				walkTo(end.Sequence)
				walks.finish(walk)
				if err := drain(); err != nil {
					t.Errorf("the claim's drain ended with %v, want it to read by itself what no walk has read", err)
				}
			} else {
				if err := drain(); err == nil {
					t.Error("the claim's drain ended with no error while the walk stands between the blocks, want it to wait for the walk")
				}
				h.requireHanded(t, "while the walk stands between the blocks", hubServed)
				if stored, err := h.direct.ReadKeptRoleCursor(ctx, hubServed); !errors.Is(err, bus.ErrUnreadableSubject) {
					t.Errorf("while the walk stands between the blocks the role's record is %+v at %d (%v), want no new one", stored.Cursor, stored.Sequence, err)
				}
				walkTo(end.Sequence)
				walks.finish(walk)
				h.sweepAll(t)
			}
			h.requireHanded(t, "once all behind the first block is read", hubServed, "behind")
			h.requireLines(t, "once all behind the first block is read", keptCursorGapLine, hubServed, 1)

			h.lead(t, hubWhole)
			h.sweepAll(t)
			h.sweepAll(t)
			h.requireHanded(t, "once the leader can read both", hubServed, "behind", "between-1", "inside-1")
			h.requireNoGap(t, "once the leader can read both", hubServed)
		})
	}
}
