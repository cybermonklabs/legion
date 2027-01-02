//go:build natslive

package catchup_test

import (
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

func (h *mailHub) keepsSaying(subject string) (last func() uint64, stop func()) {
	h.t.Helper()
	var newest atomic.Uint64
	ended := make(chan struct{})
	var speaks sync.WaitGroup
	speaks.Go(func() {
		for {
			select {
			case <-ended:
				return
			default:
			}
			ack, err := h.stored.Publish(subject, []byte("{}"))
			if err != nil {
				h.t.Errorf("publish on %s: %v", subject, err)
				return
			}
			newest.Store(ack.Sequence)
		}
	})
	stop = sync.OnceFunc(func() { close(ended); speaks.Wait() })
	h.t.Cleanup(stop)
	return newest.Load, stop
}

func (h *mailHub) requireNamesTheLast(session string) {
	h.t.Helper()
	copied, last := h.copyOf(session), h.lastEntry(session)
	require.Nil(h.t, copied.Writing)
	require.Equal(h.t, last.seq, copied.Newest.Seq, "the copy names the last list of the log")
	require.Equal(h.t, last.Write, copied.Newest.Write)
	require.Empty(h.t, h.gaps(session), "no refusal alone tells of a loss")
}

func TestAFollowCountsFromItsAnswer(t *testing.T) {
	const session = "ses_a"
	h := startMailHub(t, session)
	h.run(runsAs{})
	h.run(runsAs{})
	program, other := h.session(session), h.session(session)
	base := program.signIn(thirdTopic).SessionListBase
	last, stop := h.keepsSaying("notifications.dispatch.issue.ALPHA-7.comment")
	next := func() uint64 {
		t.Helper()
		from := last()
		return testwait.Until(t, "one more message", func() (uint64, bool) { newest := last(); return newest, newest > from })
	}
	type span struct{ from, to uint64 }
	var has, lacks []span
	begins := next()
	for range 8 {
		before := next()
		base = program.insists(native.SessionListStatusStored, follows(&base, otherTopic)).List.SessionListBase
		lacks = append(lacks, span{begins, before})
		begins = next()
		before = next()
		base = program.insists(native.SessionListStatusStored, leaves(&base, otherTopic)).List.SessionListBase
		has = append(has, span{begins, before})
		begins = next()
	}
	stop()
	copied := map[uint64]bool{}
	for _, seq := range h.delivers(session) {
		copied[seq] = true
	}
	for i := range has {
		for seq := has[i].from; seq <= has[i].to; seq++ {
			require.True(t, copied[seq], "message %d came after the answer to follow and before the end of it", seq)
		}
		for seq := lacks[i].from; seq <= lacks[i].to; seq++ {
			require.False(t, copied[seq], "message %d came after the answer to leave", seq)
		}
	}

	wants := []string{otherTopic, ownTopic}
	first := program.send(follows(&base, wants[0]), fullScope)
	second := other.send(follows(&base, wants[1]), fullScope)
	stored := 0
	for i, got := range []listed{first(), second()} {
		if got.Result != nil && got.Result.Status == native.SessionListStatusStored {
			stored++
			continue
		}
		loser := []*mailSession{program, other}[i]
		changed := loser.insists(native.SessionListStatusChanged, follows(&base, wants[i]))
		require.NotContains(t, changed.List.Topics, wants[i])
		loser.insists(native.SessionListStatusStored, follows(&changed.List.SessionListBase, wants[i]))
	}
	require.Equal(t, 1, stored, "one of two changes on one base stands")
	require.ElementsMatch(t, append(wants, thirdTopic), h.lastEntry(session).List.Topics)
	h.requireNamesTheLast(session)
}

func TestALateRequestUndoesNoNewerOne(t *testing.T) {
	const session = "ses_a"
	h := startMailHub(t, session)
	network := testnats.StartProxy(t, h.store.URLs()[0])
	first := h.run(runsAs{url: network.URL()})
	program, other := h.session(session), h.session(session)
	base := &program.signIn(ownTopic).SessionListBase
	newer := other.ask(native.SessionListStatusStored, follows(base, otherTopic)).List
	for _, late := range []native.SessionListRequest{leaves(base, ownTopic), follows(base, thirdTopic), startOn(base)} {
		require.Equal(t, newer, program.ask(native.SessionListStatusChanged, late).List)
	}
	h.requireNamesTheLast(session)

	held := network.Withhold(native.SessionListPrefix+session, "")
	late := program.send(leaves(&newer.SessionListBase, ownTopic, otherTopic), fullScope)
	testwait.Receive(t, "the replica to stand still before it sends the entry", held.Held())
	require.NoError(t, first.service.LeaveQueues())
	second := h.run(runsAs{})
	second.clock.Advance(writerHas + time.Second)
	finished := other.insists(native.SessionListStatusChanged, startOn(nil), second)
	require.Empty(t, finished.List.Topics, "another replica finishes what the first one began")
	again := other.insists(native.SessionListStatusStored, follows(&finished.List.SessionListBase, thirdTopic), second).List
	held.Release()
	if got := late(); got.Refusal == nil {
		require.NotEqual(t, native.SessionListStatusNoList, got.Result.Status)
	}
	require.Equal(t, []string{thirdTopic}, h.lastEntry(session).List.Topics)
	require.Equal(t, again.ListSeq, h.lastEntry(session).seq)
	require.Len(t, h.entries(session), 4, "the older entry that comes late is refused")
	h.requireNamesTheLast(session)
}

func TestTheCopyOfAListIsNeverBehindTheLog(t *testing.T) {
	t.Parallel()
	for _, stop := range []struct {
		name    string
		writing bool
		holds   func(h *mailHub, network *testnats.Proxy, s *mailSession, request string) *testnats.Withheld
	}{
		{"after the copy has it as being written", true, func(_ *mailHub, network *testnats.Proxy, s *mailSession, _ string) *testnats.Withheld {
			return network.Withhold(native.SessionListPrefix+s.id, "")
		}},
		{"after the log has it", true, func(h *mailHub, network *testnats.Proxy, _ *mailSession, _ string) *testnats.Withheld {
			return network.WithholdPublishAck(bus.Stream, h.lastNumber()+1)
		}},
		{"after the copy has it as finished", false, func(_ *mailHub, network *testnats.Proxy, s *mailSession, request string) *testnats.Withheld {
			return network.Withhold(native.SessionInboxPrefix+s.id+"."+s.context+"."+native.CatchupReplyToken+"."+request, "")
		}},
	} {
		t.Run(stop.name, func(t *testing.T) {
			sessions := []string{"ses_a", "ses_b"}
			h := startMailHub(t, sessions...)
			for i, session := range sessions {
				network := testnats.StartProxy(t, h.store.URLs()[0])
				first := h.run(runsAs{url: network.URL()})
				program, other := h.session(session), h.session(session)
				base := &program.signIn(ownTopic).SessionListBase
				change := follows(base, otherTopic)
				change.RequestID = newRequestID()
				held := stop.holds(h, network, program, change.RequestID)
				answer := program.send(change, fullScope)
				testwait.Receive(t, "the first replica to stand still", held.Held())
				require.NoError(t, first.service.LeaveQueues())
				second := h.run(runsAs{})

				tellsNoOlder := func() native.HeartbeatMail {
					t.Helper()
					mail := program.beats(native.HeartbeatMailRequest{})
					if mail.State == native.HeartbeatMailStateKnown {
						last := h.lastEntry(session)
						require.Equal(t, last.seq, *mail.ListSeq, "the answer names the last list of the log")
						require.Equal(t, last.Write, mail.ListWrite)
					}
					return mail
				}
				atOnce := tellsNoOlder()
				require.Equal(t, stop.writing, atOnce.State == native.HeartbeatMailStateUnknown, "%+v", atOnce)
				second.clock.Advance(writerHas + time.Second)
				require.Equal(t, native.HeartbeatMailStateKnown, tellsNoOlder().State)
				require.Equal(t, []string{ownTopic, otherTopic}, h.lastEntry(session).List.Topics)
				if i == 1 {
					stands := h.lastEntry(session)
					other.ask(native.SessionListStatusStored, follows(&native.SessionListBase{LogID: h.logName(), ListSeq: stands.seq, Write: stands.Write}, thirdTopic))
				}
				count := len(h.entries(session))
				held.Release()
				if got := answer(); got.Refusal == nil {
					require.Contains(t, []string{native.SessionListStatusStored, native.SessionListStatusChanged}, got.Result.Status)
				}
				require.Equal(t, native.HeartbeatMailStateKnown, tellsNoOlder().State)
				require.Len(t, h.entries(session), count)
				require.Equal(t, i == 1, len(h.lastEntry(session).List.Topics) == 3)
				h.requireNamesTheLast(session)
				require.NoError(t, first.stop(t))
				require.NoError(t, second.stop(t))
			}
		})
	}
	t.Run("the log refuses", theLogRefuses)
}

func theLogRefuses(t *testing.T) {
	const answers = "test.answers"
	store := natsgrant.CatchupStore()
	store.Publish = append(store.Publish, answers)
	foreign := map[string]natsgrant.Permissions{
		"a-listener": natsgrant.FamilyDeny(natsgrant.Listener("machine-a", natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener),
		"a-host":     natsgrant.FamilyDeny(natsgrant.Host("machine-a"), natsgrant.FamilyGrantHost),
		"a-dispatch": natsgrant.FamilyDeny(natsgrant.Dispatch("machine-a", natslayout.StoreAccountWords()), natsgrant.FamilyGrantListener),
	}
	var users []string
	for name, grant := range foreign {
		users = append(users, userEntry(name, "foreign", grant))
	}
	sessions := []string{"ses_a", "ses_b", "ses_e", "ses_c", "ses_d"}
	h := startMailHubWith(t, store, users, sessions...)
	wrong := func(description string) string {
		return fmt.Sprintf(`{"error":{"code":400,"err_code":10071,"description":%q}}`, description)
	}
	answer := make(chan string, 4)
	_, err := h.admin.Subscribe(answers, func(msg *natsgo.Msg) { _ = msg.Respond([]byte(<-answer)) })
	require.NoError(t, err)
	h.store.AwaitInterest(t, answers)

	for i, at := range []struct {
		subject string
		refusal func(before logged) string
	}{
		{native.SessionListPrefix, func(logged) string { return wrong("wrong last sequence") }},
		{native.SessionListPrefix, func(before logged) string { return wrong(fmt.Sprintf("wrong last sequence: %d", before.seq)) }},
		{recordsKey + "list.", func(logged) string { return wrong("wrong last sequence") }},
	} {
		session := sessions[i]
		relay := testnats.StartUnansweredRelayOn(t, h.store.URLs()[0], at.subject+session)
		r := h.run(runsAs{url: relay.URL()})
		program := h.session(session)
		first := program.signIn(ownTopic)
		older := h.lastEntry(session)
		second := program.ask(native.SessionListStatusStored, follows(&first.SessionListBase, otherTopic)).List
		answer <- at.refusal(older)
		relay.Misdirect(0, 1, answers)
		third := program.ask(native.SessionListStatusStored, follows(&second.SessionListBase, thirdTopic)).List
		require.NotZero(t, relay.Sent())
		require.Equal(t, []string{ownTopic, otherTopic, thirdTopic}, h.lastEntry(session).List.Topics)
		require.Len(t, h.entries(session), 3)
		h.requireNamesTheLast(session)
		for range 4 {
			answer <- at.refusal(older)
		}
		relay.Misdirect(0, 5, answers)
		program.waits(leaves(&third.SessionListBase, thirdTopic))
		require.Equal(t, 4, relay.Sent(), "one write and three more")
		require.NoError(t, r.stop(t))
	}

	network := testnats.StartProxy(t, h.store.URLs()[0])
	r := h.run(runsAs{url: network.URL()})
	landed := h.session("ses_c")
	base := &landed.signIn(ownTopic).SessionListBase
	lost := network.WithholdPublishAck(bus.Stream, h.lastNumber()+1)
	got := landed.send(follows(base, otherTopic), fullScope)
	testwait.Receive(t, "the write to land without an answer", lost.Held())
	lost.Drop()
	if got().Refusal != nil {
		r.clock.Advance(writerHas + time.Second)
	}
	require.Equal(t, []string{ownTopic, otherTopic}, landed.insists(native.SessionListStatusChanged, startOn(nil), r).List.Topics)
	require.Len(t, h.entries("ses_c"), 2, "a write that had landed is not made again")
	h.requireNamesTheLast("ses_c")

	full := h.session("ses_d")
	base = &full.signIn(ownTopic).SessionListBase
	h.fanoutReads("ses_d")
	waiting := h.holds("ses_d")
	limit := func(messages int64) {
		t.Helper()
		h.changes(bus.Stream, func(config *jetstream.StreamConfig) {
			config.MaxMsgs, config.Discard = messages, jetstream.DiscardNew
		})
	}
	limit(int64(h.lastNumber()))
	full.waits(follows(base, otherTopic))
	require.Equal(t, base.ListSeq, *full.stands().ListSeq, "the list before stays in force")
	h.requireNamesTheLast("ses_d")
	require.Equal(t, []uint64{waiting.Seq}, numbersOf(full.mail(nil)), "waiting mail still comes")
	require.Equal(t, waiting, full.confirms(full.upTo(waiting))["ses_d"], "and its receipt counts")
	held := network.Withhold(native.SessionListPrefix+"ses_d", "")
	late := full.send(follows(base, otherTopic), fullScope)
	testwait.Receive(t, "the first writer to stand still", held.Held())
	require.NoError(t, r.service.LeaveQueues())
	second := h.run(runsAs{})
	second.clock.Advance(writerHas + time.Second)
	full.waits(startOn(base))
	require.NotNil(t, h.copyOf("ses_d").Writing.TakenUp, "the second replica has taken the entry up")
	limit(-1)
	held.Release()
	late()
	second.clock.Advance(writerHas + time.Second)
	require.Equal(t, []string{ownTopic, otherTopic}, full.insists(native.SessionListStatusChanged, startOn(nil), second).List.Topics)
	require.Len(t, h.entries("ses_d"), 2)
	h.requireNamesTheLast("ses_d")

	for name := range foreign {
		conn := connectAs(t, h.url, natsgo.UserInfo(name, "foreign"))
		before := h.lastNumber()
		require.NoError(t, conn.Publish(native.SessionListPrefix+"ses_d", []byte("{}")))
		require.NoError(t, conn.FlushWithContext(testnats.Context(t)))
		require.Error(t, kvpublish.GrantRefusal(conn, nil, native.SessionListPrefix+"ses_d"), name)
		require.Equal(t, before, h.lastNumber(), "%s writes no list", name)
	}
}

func TestAWriteOutlivesTheLossOfItsLeader(t *testing.T) {
	const session = "ses_a"
	for _, write := range []struct{ stream, subject string }{
		{bus.Stream, native.SessionListPrefix + session}, {recordsStream, recordsKey + "list." + session},
	} {
		for _, loss := range []struct {
			name  string
			takes func(t *testing.T, cluster *testnats.Cluster, held *testnats.Withheld)
		}{
			{"another server leads", func(t *testing.T, cluster *testnats.Cluster, _ *testnats.Withheld) {
				cluster.MoveStreamLeader(t, write.stream, 2)
			}},
			{"the server is lost", func(t *testing.T, cluster *testnats.Cluster, _ *testnats.Withheld) { cluster.Servers[1].Stop(t) }},
			{"the write is lost", func(_ *testing.T, _ *testnats.Cluster, held *testnats.Withheld) { held.Drop() }},
		} {
			t.Run(write.stream+", "+loss.name, func(t *testing.T) {
				h := startMailHub(t, session)
				h.staysOn(0)
				network := testnats.StartProxy(t, h.store.URLs()[0])
				r := h.run(runsAs{url: network.URL()})
				program := h.session(session)
				base := &program.signIn(ownTopic).SessionListBase
				h.store.MoveStreamLeader(t, write.stream, 1)
				held := network.Withhold(write.subject, "")
				answer := program.send(follows(base, otherTopic), fullScope)
				testwait.Receive(t, "the replica to stand still before its write", held.Held())
				loss.takes(t, h.store, held)
				held.Release()
				if answer().Refusal != nil {
					r.clock.Advance(writerHas + time.Second)
				} else {
					require.Len(t, h.entries(session), 2, "what is answered stands in the log")
				}
				got := program.rests(startOn(nil), r).List
				if !slices.Contains(got.Topics, otherTopic) {
					got = program.rests(follows(&got.SessionListBase, otherTopic), r).List
				}
				require.Equal(t, []string{ownTopic, otherTopic}, got.Topics)
				require.Len(t, h.entries(session), 2, "the change stands once")
				h.requireNamesTheLast(session)
			})
		}
	}
}

func TestAListAboveTheLimit(t *testing.T) {
	const limit = 64_000
	for _, shape := range []struct {
		name  string
		topic func(i int) string
	}{
		{"many short topics", func(i int) string { return fmt.Sprintf("notifications.dispatch.issue.ALPHA-%d.>", i+1) }},
		{"few long topics", func(i int) string {
			topic := fmt.Sprintf("notifications.dispatch.issue.ALPHA-%d.", i+1)
			return topic + strings.Repeat("x", native.SubjectMaxBytes-len(topic))
		}},
	} {
		t.Run(shape.name, func(t *testing.T) {
			var fit, over []string
			for bytes := 2; len(over) < 3; {
				topic := shape.topic(len(fit) + len(over))
				bytes += len(topic) + len(`"",`)
				if bytes-1 <= limit {
					fit = append(fit, topic)
				} else {
					over = append(over, topic)
				}
			}
			const below, above = "ses_a", "ses_b"
			h := startMailHub(t, below, above)
			h.run(runsAs{})
			a, b := h.session(below), h.session(above)
			none := a.ask(native.SessionListStatusNoList, startOn(nil))
			full := a.ask(native.SessionListStatusStored, wholeAfter(none, nil, fit...))
			require.Empty(t, full.Refused)
			require.Equal(t, fit, full.List.Topics, "%d topics fit", len(fit))
			copied := h.value("list." + below)
			got := a.call(follows(&full.List.SessionListBase, over[0]))
			require.Nil(t, got.Result)
			require.Equal(t, &native.SessionCallRefusal{Code: native.SessionCallRefusalListTooLarge}, got.Refusal)
			require.Equal(t, copied, h.value("list."+below))
			require.Equal(t, full.List.ListSeq, h.lastEntry(below).seq)
			swapped := follows(&full.List.SessionListBase, over[0])
			swapped.Remove = fit[len(fit)-2:]
			require.Len(t, a.ask(native.SessionListStatusStored, swapped).List.Topics, len(fit)-1, "a list that gets room is changed again")

			none = b.ask(native.SessionListStatusNoList, startOn(nil))
			whole := b.ask(native.SessionListStatusStored, wholeAfter(none, nil, append(fit[:len(fit):len(fit)], over...)...))
			require.Equal(t, fit, whole.List.Topics)
			var refused []native.SessionTopicRefusal
			for _, topic := range over {
				refused = append(refused, native.SessionTopicRefusal{Topic: topic, Reason: native.SessionTopicReasonListFull})
			}
			require.Equal(t, refused, whole.Refused, "each topic without room is named")
			require.Equal(t, fit, h.lastEntry(above).List.Topics)
		})
	}
	t.Run("names that a list cannot hold", aListNamesWhatItCannotHold)
}

func TestARunningReplicaHearsThatAProjectBecamePrivateBesideHangingSignIns(t *testing.T) {
	const session, signsIn, signIns = "ses_a", "ses_in", 120
	h := startMailHub(t, everyone)
	h.private()
	network := testnats.StartProxy(t, h.store.URLs()[0])
	r := h.run(runsAs{url: network.URL(), oneClock: true})
	l := h.login(everyone)
	program := l.of(session)
	require.Equal(t, []string{ownTopic, publicTopic}, program.signIn(ownTopic, publicTopic).Topics)
	held := network.Withhold(valueRead+recordsStream, "list."+signsIn)
	var hanging []<-chan []byte
	for i := range signIns {
		_, answered := l.of(fmt.Sprint(signsIn, i)).sends(startOn(nil), fullScope)
		hanging = append(hanging, answered)
	}
	testwait.Until(t, "each sign-in to wait for its first read", func() (int, bool) { return held.Count(), held.Count() == signIns })

	h.private("BETA")
	written := time.Now()
	for range 3 {
		r.clock.Advance(time.Second)
	}
	takenOff := testwait.Until(t, "a heartbeat to say that the topic is taken off", func() (map[string][]string, bool) {
		got := program.comesToStand(r).TakenOff
		return got, len(got) != 0
	})
	took, hang := time.Since(written), 0
	for _, answered := range hanging {
		if len(answered) == 0 {
			hang++
		}
	}
	t.Logf("the topic was taken off %s after the key was stored, while %d of %d sign-ins hung", took, hang, signIns)
	require.Equal(t, map[string][]string{native.SessionTopicReasonPrivateProject: {publicTopic}}, takenOff)
	held.Release()
	for _, answered := range hanging {
		testwait.Receive(t, "the answer to a sign-in", answered)
	}
}

func aListNamesWhatItCannotHold(t *testing.T) {
	const own, stranger = "ses_a", "ses_b"
	h := startMailHub(t, own)
	h.private("SECRET")
	h.run(runsAs{})
	program := h.session(own)
	subagentOf := func(session string) string {
		return "notifications.agent.subagent~" + base64.RawURLEncoding.EncodeToString([]byte(session)) + "~child"
	}
	const secret, lane = "notifications.dispatch.issue.SECRET.>", native.NoticePrefix + "ACME." + stranger
	const repository, issues = "notifications.github.owner.repo.>", "notifications.dispatch.issue.*.>"
	none := program.ask(native.SessionListStatusNoList, startOn(nil))
	got := program.ask(native.SessionListStatusStored, wholeAfter(none, nil, ownTopic, secret, lane, repository, issues, subagentOf(own), subagentOf(stranger)))
	require.ElementsMatch(t, []native.SessionTopicRefusal{
		{Topic: secret, Reason: native.SessionTopicReasonPrivateProject},
		{Topic: lane, Reason: native.SessionTopicReasonPrivateLane},
		{Topic: repository, Reason: native.SessionTopicReasonLimitedMember},
		{Topic: subagentOf(stranger), Reason: native.SessionTopicReasonNameOfAnotherSession},
	}, got.Refused, "the session's own subagent is left out without a word")
	require.ElementsMatch(t, []string{ownTopic, issues}, got.List.Topics)
	require.Equal(t, []native.SessionTopicGap{{Topic: issues, What: []string{native.SessionTopicGapPrivateProjects, native.SessionTopicGapNoProject}}}, got.List.LeavesOut)
	require.ElementsMatch(t, got.List.Topics, h.lastEntry(own).List.Topics)

	again := program.ask(native.SessionListStatusStored, follows(baseOf(got.List), subagentOf(own), subagentOf(stranger)))
	require.Equal(t, []native.SessionTopicRefusal{{Topic: subagentOf(stranger), Reason: native.SessionTopicReasonNameOfAnotherSession}}, again.Refused)
	require.ElementsMatch(t, got.List.Topics, again.List.Topics)
}
