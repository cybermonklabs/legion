//go:build natslive && testhooks

package catchup_test

import (
	"fmt"
	"regexp"
	"strconv"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/catchup"
	"github.com/sjawhar/envoy/internal/catchup/stores"
	"github.com/sjawhar/envoy/internal/kvpublish"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsversion"
)

type refused struct{ call, cause string }

var refusalSamples = regexp.MustCompile(`(?m)^envoy_catchup_calls_total\{call="(.+?)",outcome="unavailable",cause="(.+?)"\} (\S+)$`)

func (r *replica) refusals(t *testing.T) map[refused]int {
	t.Helper()
	_, body := r.get("/metrics")
	counts := map[refused]int{}
	for _, sample := range refusalSamples.FindAllStringSubmatch(body, -1) {
		count, err := strconv.Atoi(sample[3])
		require.NoError(t, err)
		counts[refused{sample[1], sample[2]}] = count
	}
	return counts
}

func TestEachRefusalIsCountedByItsCause(t *testing.T) {
	const (
		list, mail, receipt, read = native.SessionCallVerbList, native.SessionCallVerbMail, native.SessionCallVerbReceipt, native.SessionCallVerbRead

		hears, writes, full, moves, early = "ses_a", "ses_b", "ses_c", "ses_d", "ses_e"
	)
	h := startMailHubWith(t, natsgrant.CatchupStore(), []string{moveToolUser()}, everyone)
	synced := testnats.LastSequence(t, h.admin, bus.PrivateProjectsBucket, bus.PrivateProjectsSyncedKey)
	require.NoError(t, kvpublish.Delete(testnats.Context(t), h.admin, privateKeys+bus.PrivateProjectsSyncedKey, synced))
	network := testnats.StartProxy(t, h.store.URLs()[0])
	r := h.run(runsAs{url: network.URL(), prepare: func(s *catchup.Service) {
		s.LimitChanges(catchup.ListRoom{AtOnce: 1, Calls: 1, Bytes: 1 << 20})
	}})
	r.waits.limits.Store(nil)
	l := h.login(everyone)
	sessions, bases := map[string]*mailSession{}, map[string]*native.SessionListBase{}
	for _, id := range []string{hears, writes, full, moves, early} {
		sessions[id] = l.of(id)
	}
	for _, id := range []string{hears, writes, full, early} {
		bases[id] = baseOf(sessions[id].signIn(ownTopic))
	}
	h.fanoutReads(hears)
	place := h.holds(hears)
	changes := func(id string) (answer func() listed) {
		return sessions[id].send(follows(bases[id], otherTopic), fullScope)
	}
	confirms := func() (answer func() placed) { return sessions[hears].asksToConfirm(sessions[hears].upTo(place)) }
	awaitHeld := func(what string, want int) {
		t.Helper()
		testwait.Until(t, what, func() (int, bool) {
			held, _ := r.service.ListsHeld()
			return held, held == want
		})
	}

	shown := map[string]bool{}
	counts := func(calls func(), want ...refused) {
		t.Helper()
		awaitHeld("the calls before to have given back their room", 0)
		before := r.refusals(t)
		calls()
		require.ElementsMatch(t, want, testwait.Until(t, fmt.Sprintf("%v to be counted", want), func() (more []refused, all bool) {
			for each, count := range r.refusals(t) {
				for range count - before[each] {
					more = append(more, each)
				}
			}
			return more, len(more) >= len(want)
		}))
		for _, each := range want {
			shown[each.cause] = true
		}
	}

	counts(func() {
		wider := fullScope
		wider.Projects = []string{"ALPHA", "BETA"}
		sessions[hears].send(follows(bases[hears], otherTopic), wider)()
	}, refused{list, "rights"})
	var waits func() listed
	counts(func() {
		defer r.service.FillChanges()()
		waits = changes(early)
		awaitHeld("the first change to wait for its turn", 1)
		changes(hears)()
	}, refused{list, "too_many"})
	require.Nil(t, waits().Refusal)
	counts(func() {
		defer r.service.FillChanges()()
		waits = changes(hears)
		awaitHeld("the change to wait for its turn", 1)
		r.clock.Advance(time.Second)
		waits()
	}, refused{list, "no_turn"})
	counts(func() {
		defer r.service.FillReads(t.Context(), stores.Receipt)()
		confirms()()
	}, refused{receipt, "no_store_place"})
	counts(func() {
		open := h.movedHere(1, h.lastNumber(), ownTopic)
		open.State, open.Step, open.StepSince, open.PathLink, open.Delete = native.TransferOpen, native.TransferStepDelete, open.OpenedAt, open.Change.Link, true
		h.moved(moves, open)
		sessions[moves].call(startOn(nil))
	}, refused{list, "move"})
	counts(func() {
		held := network.Withhold(native.SessionListPrefix+writes, "")
		defer held.Drop()
		answer := changes(writes)
		testwait.Receive(t, "the change to write its entry", held.Held())
		sessions[writes].call(startOn(bases[writes]))
		answer()
	}, refused{list, "other_writer"}, refused{list, "no_answer"})
	counts(func() {
		sessions[hears].asksRead(native.SessionReadRequest{Topic: publicTopic, Limit: 1})
	}, refused{read, "private_projects"})
	counts(func() {
		limit := func(messages int64) {
			h.changes(bus.Stream, func(config *jetstream.StreamConfig) { config.MaxMsgs, config.Discard = messages, jetstream.DiscardNew })
		}
		limit(int64(h.lastNumber()))
		defer limit(-1)
		changes(full)()
	}, refused{list, "store_refused"})
	counts(func() {
		held := network.Withhold(valueRead+recordsStream, "session."+hears)
		defer held.Release()
		answer := confirms()
		testwait.Receive(t, "the receipt to read the session's record", held.Held())
		r.clock.Advance(callLimit)
		answer()
	}, refused{receipt, "out_of_time"})
	counts(func() {
		h.put(t, recordsKey+"session."+hears, []byte("{"))
		confirms()()
	}, refused{receipt, "other"})
	counts(func() {
		h.fanoutPasses(h.lastNumber() + 1)
		changes(full)()
	}, refused{list, "other_identity"})
	counts(func() {
		h.names(bus.Stream, "log-b", false)
		subject, err := native.CatchupMoveEndSubject(full)
		require.NoError(t, err)
		request, err := native.EncodeMoveEndRequest(native.MoveEndRequest{RequestID: newRequestID(), Move: 1})
		require.NoError(t, err)
		h.store.AwaitInterest(t, subject)
		tool := connectAs(t, h.url, natsgo.UserInfo(natscred.ServiceUser, "tool"))
		require.NoError(t, tool.PublishRequest(subject, natsgrant.CatchupSessionMoveInbox+".any", request))
		require.NoError(t, tool.FlushWithContext(testnats.Context(t)))
	}, refused{"move_end", "not_compared"})
	counts(func() {
		r.service.GateNow(bus.NewHubGateForTest(natsversion.ServiceCatchUp, refusesEachBuild, r.service.StorageLogin))
		sessions[hears].asksForMail(native.SessionMailRequest{})()
	}, refused{mail, "build"})

	every := map[string]bool{}
	for each := range r.refusals(t) {
		every[each.cause] = true
	}
	require.Equal(t, every, shown)
}
