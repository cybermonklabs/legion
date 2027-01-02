package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

const (
	sidesRole  = "INFRA.reviewer"
	sidesSmall = "INFRA.small"
)

type keyAnswer struct {
	read rolestore.GroupRead
	err  error
}

type routerRig struct {
	*roleSides
	clock   *clocktest.Fake
	logs    *logtest.Buffer
	answers map[string]keyAnswer
	others  bool
	asking  sync.Mutex
	asked   []string
}

func groupRead(group roles.Group, said ...roles.GroupSaid) rolestore.GroupRead {
	read := rolestore.GroupRead{Group: group, Stores: [2]rolestore.GroupStoreRead{{Said: roles.GroupGood, Number: group.Number}, {Said: roles.GroupGood, Number: group.Number}}}
	for i, word := range said {
		read.Stores[i].Said = word
	}
	return read
}

func nobodyRead(stop roles.GroupStop, said ...roles.GroupSaid) rolestore.GroupRead {
	read := groupRead(roles.Group{}, said...)
	read.Stop = stop
	return read
}

func noCutoff(context.Context, string, string) (bus.StreamValue, error) {
	return bus.StreamValue{}, nil
}

func oneConnection() rolePassLifetime { return rolePassLifetime{} }

func newRouterRig(t *testing.T, small, rest keyAnswer) *routerRig {
	t.Helper()
	rig := &routerRig{
		clock: clocktest.New(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC)), logs: &logtest.Buffer{},
		answers: map[string]keyAnswer{bus.RoleGroupSmall: small, bus.RoleGroupRest: rest},
	}
	rig.roleSides = &roleSides{
		read: func(_ context.Context, key string) (rolestore.GroupRead, error) {
			rig.asking.Lock()
			defer rig.asking.Unlock()
			rig.asked = append(rig.asked, key)
			return rig.answers[key].read, rig.answers[key].err
		},
		others:   func(context.Context) (bool, error) { return rig.others, nil },
		last:     noCutoff,
		link:     oneConnection,
		clk:      rig.clock,
		logger:   logging.NewWithWriter("test", rig.logs),
		tryAgain: metrics.New().NewCounter("test_try_again_total", "for the test"),
		keys:     map[string]roleKey{},
		atOnce:   map[string]chan struct{}{bus.RoleGroupSmall: make(chan struct{}, 1), bus.RoleGroupRest: make(chan struct{}, 1)},
	}
	return rig
}

func (r *routerRig) says(key string, answer keyAnswer) {
	r.asking.Lock()
	defer r.asking.Unlock()
	r.answers[key] = answer
}

func (r *routerRig) lookAll(t *testing.T) {
	t.Helper()
	for _, key := range roleKeys {
		_ = r.look(t.Context(), key)
	}
}

func (r *routerRig) require(t *testing.T, when, role string, side roles.GroupSide, away roleAway) {
	t.Helper()
	if got := r.of(role); got.side != side || got.away != away {
		t.Errorf("%s: role %s is on %q (%q), want %q (%q)", when, role, got.side, got.away, side, away)
	}
}

func onSide(side roles.GroupSide, number uint64, names ...string) keyAnswer {
	return keyAnswer{read: groupRead(roles.Group{Side: side, Number: number, Roles: names})}
}

func TestAGroupsRecordServesForTenSecondsFromTheMomentItsReadWasSent(t *testing.T) {
	t.Parallel()
	rig := newRouterRig(t, onSide(roles.GroupListener, 1), onSide(roles.GroupListener, 1))
	inner := rig.read
	rig.read = func(ctx context.Context, key string) (rolestore.GroupRead, error) {
		read, err := inner(ctx, key)
		rig.clock.Advance(500 * time.Millisecond)
		return read, err
	}
	rig.lookAll(t)
	rig.read = inner
	rig.answers = map[string]keyAnswer{bus.RoleGroupSmall: {err: errors.New("the store does not answer")}, bus.RoleGroupRest: {err: errors.New("the store does not answer")}}
	rig.lookAll(t)
	rig.require(t, "after a failed read", sidesRole, roles.GroupListener, "")
	rig.clock.Advance(roleKeyServes - time.Second - time.Millisecond)
	rig.require(t, "just before the ten seconds end", sidesRole, roles.GroupListener, "")
	rig.clock.Advance(time.Millisecond)
	rig.require(t, "ten seconds after the small group's read was sent", sidesRole, roles.GroupMoving, roleKeyUnread)
	if err := rig.serves(sidesRole); err == nil {
		t.Error("the guard lets an act pass on a record that is ten seconds old")
	}
	rig.answers = map[string]keyAnswer{bus.RoleGroupSmall: onSide(roles.GroupListener, 1), bus.RoleGroupRest: onSide(roles.GroupService, 2)}
	rig.lookAll(t)
	rig.require(t, "once the stores answer again", sidesRole, roles.GroupService, roleAtService)
}

func TestTheSmallGroupNamesItsOwnRoles(t *testing.T) {
	t.Parallel()
	rig := newRouterRig(t, onSide(roles.GroupService, 3, sidesSmall), onSide(roles.GroupListener, 1))
	rig.lookAll(t)
	rig.require(t, "a role of the small group", sidesSmall, roles.GroupService, roleAtService)
	rig.require(t, "any other role", sidesRole, roles.GroupListener, "")
}

func TestWhatTheHubHasDecidesWhoServesARole(t *testing.T) {
	t.Parallel()
	missing := keyAnswer{read: nobodyRead(roles.StopMissing, roles.GroupAbsent, roles.GroupAbsent)}
	none := keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: rolestore.ErrNoRoleService}
	for _, row := range []struct {
		name        string
		small, rest keyAnswer
		others      bool
		inSmall     roleSide
		outside     roleSide
	}{
		{"no role service", none, none, false, roleSide{side: roles.GroupListener}, roleSide{side: roles.GroupListener}},
		{"stores of the service without the two of the groups", none, none, true, roleSide{side: roles.GroupMoving, away: roleStoresLost}, roleSide{side: roles.GroupMoving, away: roleStoresLost}},
		{"the small group's record is missing", missing, onSide(roles.GroupListener, 1), false, roleSide{side: roles.GroupMoving, away: roleKeyMissing}, roleSide{side: roles.GroupMoving, away: roleKeyMissing}},
		{"the other group's record is missing", onSide(roles.GroupListener, 1, sidesSmall), missing, false, roleSide{side: roles.GroupListener}, roleSide{side: roles.GroupMoving, away: roleKeyMissing}},
		{"a value of a newer version in one store", onSide(roles.GroupListener, 1, sidesSmall), keyAnswer{read: nobodyRead(roles.StopNewer, roles.GroupGood, roles.GroupNewer)}, false, roleSide{side: roles.GroupListener}, roleSide{side: roles.GroupMoving, away: roleKeyNewer}},
		{"two good values that contradict each other", onSide(roles.GroupListener, 1, sidesSmall), keyAnswer{read: nobodyRead(roles.StopContradicted)}, false, roleSide{side: roles.GroupListener}, roleSide{side: roles.GroupMoving, away: roleKeysDiffer}},
		{"an older value in both stores", onSide(roles.GroupListener, 1, sidesSmall), keyAnswer{read: nobodyRead(roles.StopOlder, roles.GroupOlder, roles.GroupOlder)}, false, roleSide{side: roles.GroupListener}, roleSide{side: roles.GroupMoving, away: roleKeyOlder}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRouterRig(t, row.small, row.rest)
			rig.roleSides.others = func(context.Context) (bool, error) { return row.others, nil }
			rig.lookAll(t)
			rig.require(t, "a role of the small group", sidesSmall, row.inSmall.side, row.inSmall.away)
			rig.require(t, "any other role", sidesRole, row.outside.side, row.outside.away)
		})
	}
}

func TestAListenerThatHasReadARecordNeverAgainTakesTheHubForOneWithoutARoleService(t *testing.T) {
	t.Parallel()
	rig := newRouterRig(t, onSide(roles.GroupListener, 1), onSide(roles.GroupListener, 1))
	rig.lookAll(t)
	gone := keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: errors.New("neither store has the record")}
	gone.read.Stores[0].Why, gone.read.Stores[1].Why = natsgo.ErrBucketNotFound, natsgo.ErrStreamNotFound
	rig.answers = map[string]keyAnswer{bus.RoleGroupSmall: gone, bus.RoleGroupRest: gone}
	rig.clock.Advance(roleKeyServes)
	rig.lookAll(t)
	rig.require(t, "after every store vanished", sidesRole, roles.GroupMoving, roleStoresLost)
}

func TestAnInstallationThatIsNotFinishedIsNoRoleServiceYet(t *testing.T) {
	t.Parallel()
	unwritten := keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: rolestore.ErrNoRoleService}
	unwritten.read.Stores[0].Why = fmt.Errorf("the first store: %w", rolestore.ErrGroupsUnwritten)
	rig := newRouterRig(t, unwritten, unwritten)
	rig.others = true
	rig.lookAll(t)
	rig.require(t, "while the installation is not finished", sidesRole, roles.GroupListener, "")
	rig.answers = map[string]keyAnswer{bus.RoleGroupSmall: onSide(roles.GroupListener, 1), bus.RoleGroupRest: onSide(roles.GroupService, 1)}
	rig.lookAll(t)
	rig.require(t, "once it is finished", sidesRole, roles.GroupService, roleAtService)
}

func TestNoRoleServiceCountsForASmallGroupOnlyWhileTheOtherGroupHasNoRecord(t *testing.T) {
	t.Parallel()
	gone := keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: rolestore.ErrNoRoleService}
	rig := newRouterRig(t, gone, gone)
	servesAll := func(when string, want bool) {
		t.Helper()
		if got := rig.listenerServesAll(); got != want {
			t.Errorf("%s the listener serves every role: %t, want %t", when, got, want)
		}
	}
	rig.lookAll(t)
	servesAll("on a hub without a role service", true)
	rig.clock.Advance(roleKeyServes)
	rig.require(t, "ten seconds after the last look", sidesRole, roles.GroupMoving, roleKeyUnread)
	servesAll("ten seconds after the last look", true)
	rig.lookAll(t)

	rig.answers = map[string]keyAnswer{bus.RoleGroupSmall: onSide(roles.GroupListener, 1, sidesSmall), bus.RoleGroupRest: onSide(roles.GroupService, 2)}
	_ = rig.look(t.Context(), bus.RoleGroupRest)
	for _, role := range []string{sidesSmall, sidesRole} {
		rig.require(t, "once the record of the other group is back", role, roles.GroupMoving, roleKeyMissing)
	}
	servesAll("once the record of the other group is back", false)
	rig.lookAll(t)
	rig.require(t, "once both records are back", sidesSmall, roles.GroupListener, "")
	rig.require(t, "once both records are back", sidesRole, roles.GroupService, roleAtService)
}

func TestARecordOfTheOtherGroupHasTheSmallGroupLookedAtOnceMoreWithoutThePause(t *testing.T) {
	t.Parallel()
	gone := keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: rolestore.ErrNoRoleService}
	rig := newRouterRig(t, gone, gone)
	rig.lookAll(t)
	var looks atomic.Int32
	rig.read = func(_ context.Context, key string) (rolestore.GroupRead, error) {
		switch {
		case key == bus.RoleGroupRest:
			return onSide(roles.GroupService, 2).read, nil
		case looks.Add(1) == 1:
			return gone.read, gone.err
		}
		return onSide(roles.GroupListener, 1, sidesSmall).read, nil
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := rig.follow(ctx)
	defer func() {
		cancel()
		testwait.Receive(t, "the end of the looks", done)
	}()
	testwait.Eventually(t, "the listener to read the small group's record while the clock stands still", func() bool {
		return rig.of(sidesSmall).listener() && rig.of(sidesRole).service()
	})
	rig.clock.AwaitArmed(t, "the listener to wait for its next look at each group", len(roleKeys))
	if got := looks.Load(); got != 2 {
		t.Errorf("the listener looked at the small group %d times, want its own look and one more", got)
	}
}

func TestStoresThatCannotBeAskedForAreNotAbsent(t *testing.T) {
	t.Parallel()
	gone := keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: rolestore.ErrNoRoleService}
	rig := newRouterRig(t, gone, gone)
	rig.roleSides.others = func(context.Context) (bool, error) { return false, errors.New("no answer") }
	rig.lookAll(t)
	rig.require(t, "where nobody can say whether the hub has the other stores", sidesRole, roles.GroupMoving, roleKeyUnread)
}

func TestTheReadOfARecordGoesOnAtThePaceThatItsStateWants(t *testing.T) {
	t.Parallel()
	started := roles.Group{Side: roles.GroupListener, Number: 2, StartedAt: time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)}
	for _, row := range []struct {
		name   string
		answer keyAnswer
		want   time.Duration
	}{
		{"a group at rest", onSide(roles.GroupListener, 1), roleKeyPause},
		{"a group that moves", keyAnswer{read: groupRead(roles.Group{Side: roles.GroupMoving, From: roles.GroupListener, Number: 2})}, roleKeyPauseMoving},
		{"a record that names the start of a move", keyAnswer{read: groupRead(started)}, roleKeyPauseMoving},
		{"no role service", keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: rolestore.ErrNoRoleService}, roleKeyPauseNone},
	} {
		rig := newRouterRig(t, row.answer, row.answer)
		rig.lookAll(t)
		if got := rig.pause(bus.RoleGroupRest); got != row.want {
			t.Errorf("%s: the next read comes after %s, want %s", row.name, got, row.want)
		}
	}
	if roleKeyPauseMoving >= time.Second || roleKeyPauseNone > 10*time.Second {
		t.Error("a move is followed within a second, and new stores within ten")
	}
}

func TestOneFailedReadStopsNoRoleOnAHubWithoutARoleService(t *testing.T) {
	t.Parallel()
	gone, silent := keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: rolestore.ErrNoRoleService}, keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: errors.New("no answer")}
	rig := newRouterRig(t, gone, gone)
	rig.lookAll(t)
	began := rig.clock.Now()
	next := func(when string, answer keyAnswer, takes time.Duration) {
		t.Helper()
		const step = 100 * time.Millisecond
		for range rig.untilTheNextLook(bus.RoleGroupRest, began) / step {
			rig.clock.Advance(step)
			rig.require(t, when, sidesRole, roles.GroupListener, "")
		}
		began = rig.clock.Now()
		rig.answers = map[string]keyAnswer{bus.RoleGroupSmall: answer, bus.RoleGroupRest: answer}
		inner := rig.read
		rig.read = func(ctx context.Context, key string) (rolestore.GroupRead, error) {
			if key == roleKeys[0] {
				rig.clock.Advance(takes)
			}
			return inner(ctx, key)
		}
		rig.lookAll(t)
		rig.read = inner
		rig.require(t, when, sidesRole, roles.GroupListener, "")
	}
	next("while the first answer counts", silent, roleKeyReadWait)
	next("after a read that nobody answered", gone, roleKeyReadWait-100*time.Millisecond)
	for range 3 {
		next("while nobody answers for seven seconds", silent, roleKeyReadWait)
	}
	next("after them", gone, 0)
	next("after the next one", gone, 0)
}

func TestAFailedFirstLookLeavesNoGroupStoppedOnAHubWithoutARoleService(t *testing.T) {
	t.Parallel()
	gone, silent := keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: rolestore.ErrNoRoleService}, keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: errors.New("no answer")}
	rig, served := newRouterRig(t, silent, silent), metrics.New()
	rig.registerSeries(served)
	stopped := func(when string, want int) {
		t.Helper()
		text := string(served.Text("envoy_listener_role_group_stopped"))
		for _, group := range roleKeys {
			if line := fmt.Sprintf("envoy_listener_role_group_stopped{group=%q} %d\n", group, want); !strings.Contains(text, line) {
				t.Errorf("%s the metrics say %q, want %q", when, text, line)
			}
		}
	}
	rig.lookAll(t)
	stopped("after a first look that failed", 1)
	rig.answers = map[string]keyAnswer{bus.RoleGroupSmall: gone, bus.RoleGroupRest: gone}
	rig.lookAll(t)
	stopped("once the hub has answered that it has no role service", 0)
}

func claimStream(replicas int) natsgo.StreamConfig {
	return natsgo.StreamConfig{Name: roleClaimStream, Subjects: []string{"$KV." + bus.RoleClaimBucket + ".>"}, AllowDirect: true, Replicas: replicas}
}

func TestAListenerFarFromAHubWithoutARoleServiceServesEveryRole(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	testnats.CreateStreamOn(t, testnats.Connect(t, url), claimStream(1))
	client, err := bus.Connect([]string{testnats.StartProxy(t, url, testnats.ProxyLatency(400*time.Millisecond)).URL()})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	sides, err := newRoleSides(client, "machine-1", nil, metrics.New(), logging.New("test"), func(err error) { t.Errorf("the listener ends: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	if err := sides.lookAtAll(testwait.Context(t)); err != nil {
		t.Errorf("a look over a round trip of 400 ms fails: %v", err)
	}
	for _, role := range []string{sidesRole, sidesSmall} {
		if side := sides.of(role); !side.listener() {
			t.Errorf("role %s is on %q (%q), want it at the listener", role, side.side, side.away)
		}
	}
}

func TestAListenerLooksAgainAsSoonAsItIsConnectedAgain(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	client, err := bus.Connect([]string{url}, bus.WithReconnectWait(10*time.Millisecond))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(client.Close)
	sides, err := newRoleSides(client, "machine-1", nil, metrics.New(), logging.New("test"), func(err error) { t.Errorf("the listener ends: %v", err) })
	if err != nil {
		t.Fatal(err)
	}
	looks := make(chan string, 16)
	sides.clk = clocktest.New(time.Date(2026, 12, 31, 12, 0, 0, 0, time.UTC))
	sides.read = func(_ context.Context, key string) (rolestore.GroupRead, error) {
		looks <- key
		return onSide(roles.GroupListener, 1).read, nil
	}
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := sides.follow(ctx)
	defer func() {
		cancel()
		testwait.Receive(t, "the end of the looks", done)
	}()
	bothLook := func(when string) {
		t.Helper()
		both := []string{testwait.Receive(t, "a look "+when, looks), testwait.Receive(t, "the other look "+when, looks)}
		if slices.Sort(both); !slices.Equal(both, slices.Sorted(slices.Values(roleKeys))) {
			t.Errorf("%s the listener looks at %v, want one look at each group", when, both)
		}
	}
	bothLook("at the start")
	if err := client.Connection().ForceReconnect(); err != nil {
		t.Fatal(err)
	}
	bothLook("after the reconnect")
}

func TestTheAnswerToALaterReadCountsWhicheverComesFirst(t *testing.T) {
	t.Parallel()
	for name, early := range map[string]keyAnswer{
		"the earlier one finds an older record":             onSide(roles.GroupListener, 1),
		"the earlier one finds a record of a later release": {read: nobodyRead(roles.StopNewer, roles.GroupGood, roles.GroupNewer)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newRouterRig(t, onSide(roles.GroupListener, 1), onSide(roles.GroupListener, 1))
			rig.lookAll(t)
			inner := rig.read
			rig.read = func(ctx context.Context, key string) (rolestore.GroupRead, error) {
				rig.read = inner
				rig.clock.Advance(time.Second)
				rig.answers[key] = onSide(roles.GroupService, 2)
				_ = rig.look(ctx, key)
				return early.read, early.err
			}
			rig.clock.Advance(time.Second)
			_ = rig.look(t.Context(), bus.RoleGroupRest)
			rig.require(t, "once the earlier read is answered too", sidesRole, roles.GroupService, roleAtService)
		})
	}
}

func TestTheHigherNumberOfTwoReadsAtOnceStands(t *testing.T) {
	t.Parallel()
	noted := time.Date(2026, 12, 31, 11, 0, 0, 0, time.UTC)
	for _, row := range []struct {
		name  string
		later roles.Group
		want  uint64
	}{
		{"the later question finds an older record", roles.Group{Side: roles.GroupListener, Number: 4}, 5},
		{"the later question finds a loss under a lower number", roles.Group{Side: roles.GroupListener, Number: 3, LeasesLostAt: noted}, 5},
		{"the later question finds a loss under a higher number", roles.Group{Side: roles.GroupListener, Number: 6, LeasesLostAt: noted}, 6},
	} {
		for _, order := range [][]int{{0, 1}, {1, 0}} {
			t.Run(fmt.Sprintf("%s, answered in the order %v", row.name, order), func(t *testing.T) {
				t.Parallel()
				rig := newRouterRig(t, onSide(roles.GroupListener, 1), onSide(roles.GroupListener, 1))
				rig.lookAll(t)
				found := []roles.Group{{Side: roles.GroupService, Number: 5}, row.later}
				for _, i := range order {
					rig.note(bus.RoleGroupRest, roleKey{group: found[i], asked: rig.clock.Now().Add(time.Duration(i+1) * time.Second), answer: true, stores: groupRead(found[i]).Stores}, nil)
				}
				if now := rig.now().rest; now.group.Number != row.want || now.why != "" {
					t.Errorf("after both answers the group goes by the record %d (%q), want %d", now.group.Number, now.why, row.want)
				}
			})
		}
	}
}

func TestTheListLooksAtBothGroupsAtOnce(t *testing.T) {
	t.Parallel()
	rig := newRouterRig(t, keyAnswer{}, keyAnswer{})
	began := map[string]chan struct{}{bus.RoleGroupSmall: make(chan struct{}), bus.RoleGroupRest: make(chan struct{})}
	waits := testwait.Context(t)
	rig.read = func(_ context.Context, key string) (rolestore.GroupRead, error) {
		close(began[key])
		for _, other := range roleKeys {
			select {
			case <-began[other]:
			case <-waits.Done():
				return rolestore.GroupRead{}, errors.New("the look at the other group had not begun")
			}
		}
		return onSide(roles.GroupListener, 1).read, nil
	}
	if err := rig.lookAtAll(t.Context()); err != nil {
		t.Errorf("a look that waits for the other one ended with %v", err)
	}
}

func TestTheReadGoesOnAtOnceWhereTheStartTookLong(t *testing.T) {
	t.Parallel()
	rig := newRouterRig(t, onSide(roles.GroupListener, 1), onSide(roles.GroupListener, 1))
	if err := rig.start(t.Context()); err != nil {
		t.Fatal(err)
	}
	rig.clock.Advance(2 * roleKeyServes)
	rig.require(t, "after a long start", sidesRole, roles.GroupMoving, roleKeyUnread)
	ctx, stop := context.WithCancel(t.Context())
	inner, reads := rig.read, make(chan struct{}, 8)
	var one sync.Mutex
	rig.read = func(ctx context.Context, key string) (rolestore.GroupRead, error) {
		one.Lock()
		defer one.Unlock()
		defer func() { reads <- struct{}{} }()
		return inner(ctx, key)
	}
	followed := rig.follow(ctx)
	for range roleKeys {
		testwait.Receive(t, "a read before the clock moves on", reads)
	}
	stop()
	<-followed
	rig.require(t, "once the reads go on", sidesRole, roles.GroupListener, "")
}

func TestTheErrorLineSaysWhetherTheLastGoodRecordStillServes(t *testing.T) {
	t.Parallel()
	const serves = "it goes by what it read last for 10 seconds"
	for _, row := range []struct {
		name   string
		read   bool
		answer keyAnswer
		want   bool
	}{
		{"no answer after a good record", true, keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: errors.New("no answer")}, true},
		{"no answer from the start", false, keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: errors.New("no answer")}, false},
		{"older in both stores", true, keyAnswer{read: nobodyRead(roles.StopOlder, roles.GroupOlder, roles.GroupOlder)}, true},
		{"a newer version", true, keyAnswer{read: nobodyRead(roles.StopNewer, roles.GroupGood, roles.GroupNewer)}, false},
		{"two that contradict", true, keyAnswer{read: nobodyRead(roles.StopContradicted)}, false},
	} {
		rig := newRouterRig(t, onSide(roles.GroupListener, 4), onSide(roles.GroupListener, 4))
		if row.read {
			rig.lookAll(t)
		}
		rig.answers[bus.RoleGroupRest] = row.answer
		_ = rig.look(t.Context(), bus.RoleGroupRest)
		line, _, _ := strings.Cut(rig.logs.String()[max(0, strings.Index(rig.logs.String(), "listener has no record")):], "\n")
		if !strings.Contains(line, "listener has no record") || strings.Contains(line, serves) != row.want {
			t.Errorf("%s: the line is %q, want that the last record serves: %t", row.name, line, row.want)
		}
	}
}

func TestARefusedRightEndsTheStartAndAnOutageDoesNot(t *testing.T) {
	t.Parallel()
	denied := keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: rolestore.ErrGroupsDenied}
	rig := newRouterRig(t, denied, denied)
	if err := rig.start(t.Context()); !errors.Is(err, rolestore.ErrGroupsDenied) {
		t.Errorf("the start without the right to read answered %v, want it refused", err)
	}
	silent := keyAnswer{read: nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread), err: errors.New("no answer")}
	rig = newRouterRig(t, silent, silent)
	started := make(chan error, 1)
	go func() { started <- rig.start(t.Context()) }()
	for {
		select {
		case err := <-started:
			if err != nil {
				t.Errorf("the start in an outage answered %v, want the listener up", err)
			}
			rig.require(t, "after a start in an outage", sidesRole, roles.GroupMoving, roleKeyUnread)
			return
		default:
			rig.clock.Advance(roleKeyPauseMoving)
		}
	}
}

func TestOneLineIsLoggedForEachChangeOfASide(t *testing.T) {
	t.Parallel()
	rig := newRouterRig(t, onSide(roles.GroupListener, 1), onSide(roles.GroupListener, 1))
	for range 3 {
		rig.lookAll(t)
		_ = rig.serves(sidesRole)
	}
	rig.answers[bus.RoleGroupRest] = onSide(roles.GroupService, 2)
	for range 3 {
		rig.lookAll(t)
	}
	lines := slices.DeleteFunc(strings.Split(rig.logs.String(), "\n"), func(line string) bool { return !strings.Contains(line, "listener read who serves a group of roles") })
	if len(lines) != 3 {
		t.Errorf("%d lines for two first reads and one change of side, want 3:\n%s", len(lines), rig.logs)
	}
}

func TestAnOlderOrMissingValueLeavesTheLastGoodOneItsTenSeconds(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		stop roles.GroupStop
		away roleAway
	}{
		{"older in both stores", roles.StopOlder, roleKeyOlder},
		{"missing in both stores", roles.StopMissing, roleKeyMissing},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newRouterRig(t, onSide(roles.GroupListener, 4), onSide(roles.GroupService, 4))
			rig.lookAll(t)
			rig.clock.Advance(time.Second)
			gone := keyAnswer{read: nobodyRead(row.stop)}
			rig.answers = map[string]keyAnswer{bus.RoleGroupSmall: gone, bus.RoleGroupRest: gone}
			rig.lookAll(t)
			rig.require(t, "right after such a value", sidesRole, roles.GroupService, roleAtService)
			rig.clock.Advance(roleKeyServes - time.Second)
			rig.require(t, "ten seconds after the last good one", sidesRole, roles.GroupMoving, row.away)
		})
	}
}

func TestAValueThatOnlyALaterReleaseCanReadCountsAsAMoveAtOnce(t *testing.T) {
	t.Parallel()
	rig := newRouterRig(t, onSide(roles.GroupListener, 4), onSide(roles.GroupListener, 4))
	rig.lookAll(t)
	rig.answers[bus.RoleGroupRest] = keyAnswer{read: nobodyRead(roles.StopNewer, roles.GroupGood, roles.GroupNewer)}
	rig.lookAll(t)
	rig.require(t, "right after it", sidesRole, roles.GroupMoving, roleKeyNewer)
}

func TestACutoffThatStaysUnreadIsMeasuredFromItsFirstFailedReadToItsLast(t *testing.T) {
	t.Parallel()
	rig, served := newRouterRig(t, onSide(roles.GroupListener, 1), onSide(roles.GroupListener, 1)), metrics.New()
	rig.registerSeries(served)
	const broken, whole = "a cutoff that fails", "a cutoff that can be read"
	var answer error
	rig.last = func(_ context.Context, _, subject string) (bus.StreamValue, error) {
		if subject == whole {
			return bus.StreamValue{}, nil
		}
		return bus.StreamValue{}, answer
	}
	for _, step := range []struct {
		when  string
		later time.Duration
		err   error
		reads bool
		want  int
	}{
		{"at its first failed read", 0, natsgo.ErrTimeout, true, 0},
		{"a minute later", time.Minute, natsgo.ErrTimeout, true, 60},
		{"after a caller that did not wait for the answer", time.Minute, context.Canceled, true, 60},
		{"just before the 5 minutes without a read end", 4*time.Minute - time.Second, nil, false, 60},
		{"5 minutes after its last failed read", time.Second, nil, false, 0},
		{"where it fails again after that", 0, natsgo.ErrTimeout, true, 0},
		{"10 seconds later", 10 * time.Second, natsgo.ErrTimeout, true, 10},
		{"once a read succeeds", time.Second, nil, true, 0},
		{"where its header is none of ours", time.Second, bus.ErrBrokenHeader, true, 0},
	} {
		rig.clock.Advance(step.later)
		if answer = step.err; step.reads {
			for _, subject := range []string{broken, whole} {
				if _, err := rig.cutoff(t.Context(), bus.Stream, subject); (err != nil) != (subject == broken && step.err != nil && step.err != bus.ErrBrokenHeader) {
					t.Errorf("%s the read of %s ends with %v", step.when, subject, err)
				}
			}
		}
		if got, want := string(served.Text("envoy_listener_role_cutoff_unread_seconds")), fmt.Sprintf("envoy_listener_role_cutoff_unread_seconds %d\n", step.want); !strings.Contains(got, want) {
			t.Errorf("%s the metrics say %q, want %q", step.when, got, want)
		}
	}
	if lines := strings.Count(rig.logs.String(), "listener cannot read a cutoff"); lines != 2 || !strings.Contains(rig.logs.String(), broken) || strings.Contains(rig.logs.String(), whole) {
		t.Errorf("the log has %d lines, want one for each time that %s began to fail:\n%s", lines, broken, rig.logs)
	}
}
