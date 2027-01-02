//go:build testhooks

package main

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"regexp"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/rolelease"
)

const noMetaLeader = `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":503,"err_code":10008,"description":"JetStream system temporarily unavailable"}}`

type silentHubRig struct {
	*sidesRig
	clk            *clocktest.Fake
	relays         []*testnats.UnansweredRelay
	holder, sender string
}

func newSilentHubRig(t *testing.T) *silentHubRig {
	t.Helper()
	_, hub := testnats.StartConfig(t, "", []string{"-js"}, true)
	rig, url := &silentHubRig{clk: clocktest.New(time.Now())}, hub
	for _, bucket := range groupStores {
		relay := testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bucket)
		rig.relays, url = append(rig.relays, relay), relay.URL()
	}
	rig.sidesRig = &sidesRig{
		privateRig:  newPrivateRigWith(t, privateRigOptions{url: url, connect: []bus.ConnectOption{bus.WithReconnectWait(10 * time.Millisecond)}}),
		serviceLogs: &logtest.Buffer{}, admin: testnats.Connect(t, hub),
	}
	rig.url = hub
	rig.followSidesOn(t, rig.clk)
	rig.holder, rig.sender = rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	return rig
}

func (r *silentHubRig) infoOfTheStores(says func(relay *testnats.UnansweredRelay)) {
	for _, relay := range r.relays {
		says(relay)
	}
}

func noAnswer(relay *testnats.UnansweredRelay) { relay.Arm(1 << 30) }

func answersFrom(subject string) func(*testnats.UnansweredRelay) {
	return func(relay *testnats.UnansweredRelay) { relay.Misdirect(0, 1<<30, subject) }
}

func (r *silentHubRig) bothLook(t *testing.T) {
	t.Helper()
	if err := r.deps.sides.lookAtAll(testwait.Context(t)); err == nil {
		t.Error("UNKNOWN: a look at the silent stores got an answer")
	}
}

func (r *silentHubRig) passes(t *testing.T, by time.Duration) {
	t.Helper()
	for end := r.clk.Now().Add(by); r.clk.Now().Before(end); {
		r.timePasses(r.clk)
		r.clk.AwaitArmed(t, "the listener to note each look that has ended, and to wait again", len(roleKeys))
	}
}

func (r *silentHubRig) acts(t *testing.T, when string, want int) {
	t.Helper()
	for _, act := range []struct {
		name string
		does func() *httptest.ResponseRecorder
	}{
		{"a claim", func() *httptest.ResponseRecorder {
			return r.claimRole(t, r.holder, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole})
		}},
		{"a lookup", func() *httptest.ResponseRecorder {
			return r.call(t, http.MethodGet, r.sender, "/v1/roles/"+sidesRole, "")
		}},
		{"a send", func() *httptest.ResponseRecorder { return r.publish(t, r.sender, sidesOther, sidesRole, id.New()) }},
		{"a release", func() *httptest.ResponseRecorder {
			return r.claimRole(t, r.holder, "/v1/interests/unsubscribe", map[string]any{
				"session_id": sidesHolder, "topics": []string{contracts.RoleTopicPrefix + sidesRole}, "client_instance_id": "epoch-1",
			})
		}},
	} {
		if answer := act.does(); answer.Code != want {
			t.Errorf("%s %s was answered %d %s, want %d", act.name, when, answer.Code, strings.TrimSpace(answer.Body.String()), want)
		}
	}
}

func TestASendAClaimAReleaseAndALookupWorkThroughAMinuteOfSilenceOnAHubWithoutARoleService(t *testing.T) {
	t.Parallel()
	rig := newSilentHubRig(t)
	rig.infoOfTheStores(noAnswer)
	for began := rig.clk.Now(); rig.clk.Now().Sub(began) < time.Minute && !t.Failed(); rig.passes(t, 8*time.Second) {
		rig.acts(t, fmt.Sprintf("%s into the silence", rig.clk.Now().Sub(began)), http.StatusOK)
	}
	if tried := rig.triedAgain(); len(tried) != 0 {
		t.Errorf("calls heard \"try again\": %v", tried)
	}
}

func TestASendAClaimAReleaseAndALookupWorkWhileTheHubSaysThatItHasNoMetaLeader(t *testing.T) {
	t.Parallel()
	rig := newSilentHubRig(t)
	testnats.RespondOn(t, rig.admin, "test.no-meta-leader", noMetaLeader)
	rig.infoOfTheStores(answersFrom("test.no-meta-leader"))
	for since := time.Duration(0); since < time.Minute && !t.Failed(); since += roleKeyServes - time.Second {
		rig.acts(t, fmt.Sprintf("%s after the meta leader went", since), http.StatusOK)
		rig.clk.Advance(roleKeyServes - time.Second)
		rig.bothLook(t)
	}
}

func TestASendAClaimAReleaseAndALookupWorkInTheSilenceAfterTheConnectionBroke(t *testing.T) {
	t.Parallel()
	rig := newSilentHubRig(t)
	rig.infoOfTheStores(noAnswer)
	outer := rig.relays[len(rig.relays)-1]
	outer.Cut()
	looked := make(chan error, 1)
	go func() { looked <- rig.deps.sides.lookAtAll(testwait.Context(t)) }()
	testwait.Until(t, "the looks without a connection to end", func() (string, bool) {
		rig.clk.Advance(time.Second)
		select {
		case err := <-looked:
			if err == nil {
				t.Error("UNKNOWN: a look without a connection got an answer")
			}
			return "", true
		default:
			return "they wait", false
		}
	})
	outer.Restore()
	testwait.Eventually(t, "the listener to be connected again", rig.harness.client.Connection().IsConnected)
	for began := rig.clk.Now(); rig.clk.Now().Sub(began) < 30*time.Second && !t.Failed(); rig.passes(t, 8*time.Second) {
		rig.acts(t, fmt.Sprintf("%s after the connection came back", rig.clk.Now().Sub(began)), http.StatusOK)
	}
}

func newReconnectedRig(t *testing.T, small, rest keyAnswer) *silenceRig {
	t.Helper()
	rig := newSilenceRig(t, noSuchStore, noSuchStore)
	rig.answers[bus.RoleGroupSmall], rig.answers[bus.RoleGroupRest] = small, rest
	rig.link = func() rolePassLifetime { return rolePassLifetime{reconnects: 1} }
	rig.asked = nil
	return rig
}

var actsOfAListener = []rolelease.Act{rolelease.ActClaim, rolelease.ActRenewal, rolelease.ActRelease, rolelease.ActReadHolder, rolelease.ActGiveOut, rolelease.ActAnswer}

func TestAllCallsOverANewSilentConnectionShareOneLookAtEachGroup(t *testing.T) {
	t.Parallel()
	rig := newReconnectedRig(t, silence, silence)
	var calls sync.WaitGroup
	for range 3 {
		for _, act := range actsOfAListener {
			calls.Go(func() {
				if err := rig.stillServes(t.Context(), act, sidesRole); err != nil {
					t.Errorf("the act %q hears %v, want it done as on a hub without a role service", act, err)
				}
			})
		}
	}
	calls.Wait()
	if _, err := rig.storeCondition(t.Context(), sidesRole); err != nil {
		t.Errorf("a send hears %v, want it stored", err)
	}
	if _, err := (storeMoves{rig.roleSides}).Notes(t.Context())(sidesRole); err != nil {
		t.Errorf("the look after a write hears %v, want that the listener serves the role", err)
	}
	if len(rig.asked) != len(roleKeys) {
		t.Errorf("the calls looked at %q, want one look at each group over the new connection", rig.asked)
	}
}

func TestAnySignOfARoleServiceOverANewConnectionStopsEachCall(t *testing.T) {
	t.Parallel()
	nobody, record := storesSay(errStoreNobody, errStoreNobody), onSide(roles.GroupService, 3)
	for name, row := range map[string]struct {
		small, rest keyAnswer
		cutoffOf    contracts.CutoffGroup
		unread      error
	}{
		"a cutoff of the small group":       {small: silence, rest: silence, cutoffOf: contracts.CutoffSmall},
		"a cutoff of every other role":      {small: silence, rest: silence, cutoffOf: contracts.CutoffRest},
		"cutoffs that nobody can read":      {small: silence, rest: silence, unread: errors.New("no answer")},
		"a record of the small group":       {small: record, rest: silence},
		"a record of every other role":      {small: silence, rest: record},
		"no responders for the small group": {small: nobody, rest: silence},
		"no responders for the other group": {small: silence, rest: nobody},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newReconnectedRig(t, row.small, row.rest)
			rig.last = func(_ context.Context, _, subject string) (bus.StreamValue, error) {
				if row.cutoffOf != "" && subject == holderCutoffSubject(row.cutoffOf) {
					return bus.StreamValue{Data: contracts.CutoffValue(7)}, nil
				}
				return bus.StreamValue{}, row.unread
			}
			for _, act := range actsOfAListener {
				if rig.stillServes(t.Context(), act, sidesRole) == nil {
					t.Errorf("the act %q goes on by what the listener read over the old connection", act)
				}
			}
			if _, err := rig.storeCondition(t.Context(), sidesRole); err == nil {
				t.Error("a send goes on by what the listener read over the old connection")
			}
		})
	}
}

func TestASendAClaimAReleaseAndALookupStopTenSecondsAfterAServerHadNobodyForTheStores(t *testing.T) {
	t.Parallel()
	rig := newSilentHubRig(t)
	rig.infoOfTheStores(answersFrom("test.nobody-listens-here"))
	rig.bothLook(t)
	rig.infoOfTheStores(noAnswer)
	rig.acts(t, "within ten seconds", http.StatusOK)
	rig.passes(t, roleKeyServes)
	rig.acts(t, "ten seconds after the last answer", http.StatusServiceUnavailable)
	rig.passes(t, time.Minute)
	rig.acts(t, "after a minute of silence more", http.StatusServiceUnavailable)
}

type leaderlessHub struct {
	*testnats.Cluster
	follower int
	others   []int
}

func startLeaderlessHub(t *testing.T) *leaderlessHub {
	t.Helper()
	cluster := testnats.StartCluster(t, 3)
	leader := cluster.MetaLeader()
	if leader < 0 {
		t.Fatal("UNKNOWN: the hub has no meta leader from the start")
	}
	testnats.CreateStreamOn(t, testnats.Connect(t, cluster.Servers[leader].URL()), claimStream(3))
	return &leaderlessHub{Cluster: cluster, follower: (leader + 1) % 3, others: []int{leader, (leader + 2) % 3}}
}

func (h *leaderlessHub) listener(t *testing.T, client *bus.Client, logs *logtest.Buffer) *roleSides {
	t.Helper()
	sides, err := newRoleSides(client, "test-machine", nil, metrics.New(), logging.NewWithWriter("test", logs), func(err error) { t.Errorf("the listener ends: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	return sides
}

func (h *leaderlessHub) connect(t *testing.T) *bus.Client {
	t.Helper()
	client, err := bus.Connect([]string{h.Servers[h.follower].URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	return client
}

func (h *leaderlessHub) loseTheMetaLeader(t *testing.T) {
	t.Helper()
	h.MoveMetaLeader(t, h.follower)
	for _, member := range h.others {
		h.Servers[member].Stop(t)
	}
	testwait.Until(t, "the server that stays to lead no longer, where the others elected it as they stopped", func() (string, bool) {
		leader := h.MetaLeader()
		return fmt.Sprintf("the meta leader is member %d", leader), leader < 0
	})
}

func TestARealHubWithoutAMetaLeaderStopsNoRole(t *testing.T) {
	t.Parallel()
	hub, logs, clk := startLeaderlessHub(t), &logtest.Buffer{}, clocktest.New(time.Now())
	sides := hub.listener(t, hub.connect(t), logs)
	sides.clk = clk
	if err := sides.lookAtAll(testwait.Context(t)); err != nil {
		t.Fatalf("a look at a hub with a meta leader: %v", err)
	}
	hub.loseTheMetaLeader(t)
	for since := time.Duration(0); since < time.Minute && !t.Failed(); since += roleKeyServes - time.Second {
		clk.Advance(roleKeyServes - time.Second)
		if err := sides.lookAtAll(testwait.Context(t)); err == nil {
			t.Errorf("UNKNOWN: a hub without a meta leader answered a look:\n%s", logs)
		}
		for _, role := range []string{sidesRole, sidesSmall} {
			if err := sides.serves(role); err != nil {
				t.Errorf("%s after the meta leader went: %v\n%s", since, err, logs)
			}
		}
	}
	for _, member := range hub.others {
		hub.Servers[member].Start(t)
	}
	hub.AwaitReady(t)
	testwait.Until(t, "the meta leader that is back to say that there is no such store", func() (string, bool) {
		err := sides.lookAtAll(testwait.Context(t))
		return fmt.Sprint(err), err == nil
	})
}

type heardKinds struct {
	mu                  sync.Mutex
	silent, signs, ends map[string]int
}

var heardNames = regexp.MustCompile(`"[^"]*"|KV_\w+|envoy_role\w*|ENVOY_ROLE\w*|group\.\w+`)

func (h *heardKinds) note(err error) {
	if err == nil || bus.BucketMissing(err) {
		return
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	if kind := heardNames.ReplaceAllString(err.Error(), "…"); rolestore.Silent(err) {
		h.silent[kind]++
	} else {
		h.signs[kind]++
	}
}

func (h *heardKinds) asks(ctx context.Context, part string, ask func() []error) {
	inTime := ctx.Err() == nil
	said := ask()
	ended := inTime && errors.Is(ctx.Err(), context.DeadlineExceeded)
	for _, err := range said {
		h.note(err)
	}
	if ended {
		h.mu.Lock()
		defer h.mu.Unlock()
		h.ends[part]++
	}
}

func TestStoresThatCameAndWentStopNoRoleWithoutAMetaLeader(t *testing.T) {
	t.Parallel()
	hub, logs, clk := startLeaderlessHub(t), &logtest.Buffer{}, clocktest.New(time.Now())
	admin := testnats.Connect(t, hub.Servers[hub.follower].URL())
	first, second := groupStores[:1], groupStores[1:]
	type seer struct {
		*roleSides
		saw []string
	}
	seers := []seer{{saw: first}, {saw: second}, {saw: groupStores}}
	for i := range seers {
		seers[i].roleSides = hub.listener(t, hub.connect(t), logs)
		seers[i].clk = clk
	}
	hears := func(s seer, what string, holds func(roleKey) bool) {
		t.Helper()
		testwait.Until(t, fmt.Sprintf("the listener that saw %v to hear %s", s.saw, what), func() (string, bool) {
			clk.Advance(time.Second)
			err := s.lookAtAll(testwait.Context(t))
			now := s.now()
			return fmt.Sprintf("%v, %+v, %+v", err, now.small, now.rest), holds(now.small) && holds(now.rest)
		})
	}
	hearsEmpty := func(s seer) {
		t.Helper()
		hears(s, "its stores without a record", func(key roleKey) bool {
			for i, bucket := range groupStores {
				if slices.Contains(s.saw, bucket) && key.stores[i].Said != roles.GroupAbsent {
					return false
				}
			}
			return true
		})
	}
	makes := func(buckets []string) {
		t.Helper()
		for _, bucket := range buckets {
			rolestoretest.Make(t, hub.Cluster, admin, rolestoretest.Configs()["KV_"+bucket])
		}
	}
	for _, s := range seers {
		makes(s.saw)
		hearsEmpty(s)
		for _, bucket := range s.saw {
			rolestoretest.Delete(t, admin, "KV_"+bucket)
		}
		hears(s, "that there are no such stores", func(key roleKey) bool { return key.none })
	}
	for _, s := range seers {
		hears(s, "once more that there are no such stores", func(key roleKey) bool { return key.none })
	}
	hub.loseTheMetaLeader(t)
	for since := roleKeyServes - time.Second; since < 3*roleKeyServes && !t.Failed(); since += roleKeyServes - time.Second {
		clk.Advance(roleKeyServes - time.Second)
		var looks sync.WaitGroup
		for _, s := range seers {
			looks.Go(func() {
				if err := s.lookAtAll(testwait.Context(t)); err == nil {
					t.Errorf("UNKNOWN: a hub without a meta leader answered a look:\n%s", logs)
				}
			})
		}
		looks.Wait()
		for _, s := range seers {
			for _, role := range []string{sidesRole, sidesSmall} {
				if err := s.serves(role); err != nil {
					t.Errorf("the listener that saw %v, %s after the last answer: %v\n%s", s.saw, since, err, logs)
				}
			}
			small := s.now().small
			t.Logf("the listener that saw %v hears %v, and %v", s.saw, small.stores[0].Why, small.stores[1].Why)
		}
	}
	for _, member := range hub.others {
		hub.Servers[member].Start(t)
	}
	hub.AwaitReady(t)
	makes(groupStores)
	for _, s := range seers {
		hearsEmpty(s)
		if s.now().goesOn() {
			t.Errorf("the listener that saw %v goes on as without a role service, and the stores are there again", s.saw)
		}
	}
}

func TestNoEndOfALooksTimeIsASignWhileARealHubHasNoMetaLeader(t *testing.T) {
	t.Parallel()
	const (
		away        = 14 * time.Second
		connections = 2
		listeners   = 5
		shortest    = 3 * time.Millisecond
		between     = 10 * time.Millisecond

		others, opening = "the question for other stores", "the opening of the two stores"
		short, long     = " within 3 ms", " within a whole look"
	)
	hub, logs, heard := startLeaderlessHub(t), &logtest.Buffer{}, &heardKinds{silent: map[string]int{}, signs: map[string]int{}, ends: map[string]int{}}
	ctx, stop := context.WithCancel(context.Background())
	var ends sync.WaitGroup
	defer ends.Wait()
	defer stop()
	var all []*roleSides
	gone := make(chan struct{})
	for range connections {
		client := hub.connect(t)
		for range listeners {
			sides := hub.listener(t, client, logs)
			inner := sides.read
			sides.read = func(ctx context.Context, key string) (rolestore.GroupRead, error) {
				read, err := inner(ctx, key)
				heard.note(read.Stores[0].Why)
				heard.note(read.Stores[1].Why)
				return read, err
			}
			if err := sides.start(testwait.Context(t)); err != nil {
				t.Fatal(err)
			}
			all = append(all, sides)
			followed := sides.follow(ctx)
			ends.Go(func() { <-followed })
		}
		sides := hub.listener(t, client, logs)
		ends.Go(func() {
			select {
			case <-gone:
			case <-ctx.Done():
			}
			for asked := 0; ctx.Err() == nil; asked++ {
				wait, sweep := time.Duration(asked)*7*time.Microsecond%shortest, short
				if asked%10 == 0 {
					wait, sweep = time.Duration(asked)*37*time.Millisecond%roleKeyReadWait, long
				}
				within, cancel := context.WithTimeout(ctx, wait)
				var both sync.WaitGroup
				both.Go(func() {
					heard.asks(within, others+sweep, func() []error {
						_, err := sides.others(within)
						return []error{err}
					})
				})
				both.Go(func() {
					heard.asks(within, opening+sweep, func() []error {
						read, _ := sides.read(within, bus.RoleGroupSmall)
						return []error{read.Stores[0].Why, read.Stores[1].Why}
					})
				})
				both.Wait()
				cancel()
				testwait.Pause(between)
			}
		})
	}
	hub.loseTheMetaLeader(t)
	close(gone)
	for began := time.Now(); time.Since(began) < away && !t.Failed(); testwait.Span(t, 200*time.Millisecond, "each listener has to serve at every moment of the outage, and nothing tells when a moment is over") {
		for i, sides := range all {
			if err := sides.serves(sidesRole); err != nil {
				t.Errorf("listener %d stopped its roles %s after the meta leader went: %v", i, time.Since(began).Round(time.Second), err)
			}
		}
	}
	heard.mu.Lock()
	defer heard.mu.Unlock()
	if len(heard.signs) != 0 {
		t.Errorf("while nobody could answer, looks took these for an answer: %v", heard.signs)
	}
	for _, part := range []string{others + short, others + long, opening + short, opening + long} {
		if heard.ends[part] == 0 {
			t.Errorf("no end of a look's time fell into %s, so this row does not cover it", part)
		}
	}
	t.Logf("the looks heard these kinds of silence: %v; ends of their time: %v", heard.silent, heard.ends)
}

func TestARecordThatWasReadBeforeItsStoreWentAwayStopsTheListener(t *testing.T) {
	t.Parallel()
	_, hub := testnats.StartConfig(t, "", []string{"-js"}, true)
	first := testnats.StartUnansweredRelayOn(t, hub, "$JS.API.STREAM.INFO.KV_"+groupStores[0])
	second := testnats.StartUnansweredRelayOn(t, first.URL(), "$JS.API.STREAM.INFO.KV_"+groupStores[1])
	admin := testnats.Connect(t, hub)
	testnats.CreateStreamOn(t, admin, claimStream(1))
	testnats.RespondOn(t, admin, "test.no-meta-leader", noMetaLeader)
	testnats.RespondOn(t, admin, "test.no-such-stream", `{"type":"io.nats.jetstream.api.v1.stream_info_response","error":{"code":404,"err_code":10059,"description":"stream not found"}}`)
	client, err := bus.Connect([]string{second.URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	sides, err := newRoleSides(client, "test-machine", nil, metrics.New(), logging.New("test"), func(err error) { t.Errorf("the listener ends: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.Now())
	sides.clk = clk
	if err := sides.lookAtAll(testwait.Context(t)); err != nil {
		t.Fatalf("a look at a hub without a role service: %v", err)
	}
	for _, relay := range []*testnats.UnansweredRelay{first, second} {
		answersFrom("test.no-meta-leader")(relay)
	}
	clk.Advance(roleKeyServes - time.Second)
	_ = sides.lookAtAll(testwait.Context(t))
	clk.Advance(2 * time.Second)
	if err := sides.serves(sidesRole); err != nil {
		t.Fatalf("UNKNOWN: the silence alone stops the role: %v", err)
	}

	for _, bucket := range groupStores {
		testnats.CreateStreamOn(t, admin, rolestoretest.Configs()["KV_"+bucket])
	}
	rolestoretest.Serve(t, admin, onListener(), onService())
	first.Misdirect(3, 1<<30, "test.no-such-stream")
	_ = sides.look(testwait.Context(t), bus.RoleGroupRest)
	if rest := sides.now().rest; rest.remembered == 0 || !bus.BucketMissing(rest.stores[0].Why) {
		t.Fatalf("UNKNOWN: the look gives %+v, want a record that was read and a store that is missing", rest)
	}
	if sides.serves(sidesRole) == nil {
		t.Error("the listener serves a role of the service, whose record it has read")
	}
}

func TestAListenerThatComesToAServerWithoutTheImportsOfTheStoresStops(t *testing.T) {
	t.Parallel()
	whole := startSplitHub(t, splitListener).signIn(t)
	deaf := startSplitHubWithout(t, func(subject string) bool { return strings.Contains(subject, "STREAM.INFO.KV_envoy_role_groups") }, splitListener).signIn(t)
	sides, err := newRoleSides(whole, "test-machine", nil, metrics.New(), logging.New("test"), func(err error) { t.Errorf("the listener ends: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	clk := clocktest.New(time.Now())
	sides.clk = clk
	if err := sides.lookAtAll(testwait.Context(t)); err != nil {
		t.Fatalf("a look through the imports: %v", err)
	}
	sides.read = rolestore.NewGroupReader(deaf.Connection).ReadGroup
	for since := time.Second; since <= 2*roleKeyServes; since += time.Second {
		clk.Advance(time.Second)
		if err := sides.lookAtAll(testwait.Context(t)); err == nil {
			t.Error("UNKNOWN: a look without the imports got an answer")
		}
		if err := sides.serves(sidesRole); (err == nil) != (since < roleKeyServes) {
			t.Errorf("%s after the last answer the guard says %v", since, err)
		}
	}
}
