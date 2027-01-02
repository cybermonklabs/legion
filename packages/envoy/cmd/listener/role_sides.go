package main

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/store"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	roleKeyServes      = 10 * time.Second
	roleKeyPause       = 2 * time.Second
	roleKeyPauseMoving = 200 * time.Millisecond
	roleKeyPauseNone   = 3 * time.Second
	roleKeyReadWait    = 2 * time.Second
	roleAwayRetry      = 5 * time.Second
	roleHolderAskWait  = time.Second
	cutoffUnreadHolds  = 5 * time.Minute
)

type roleAway string

const (
	roleMoves        roleAway = "moving"
	roleKeyMissing   roleAway = "key_missing"
	roleKeyUnread    roleAway = "key_unreadable"
	roleKeyOlder     roleAway = "older_value"
	roleKeyNewer     roleAway = "newer_version"
	roleKeysDiffer   roleAway = "values_contradict"
	roleStoresLost   roleAway = "stores_lost"
	roleAtService    roleAway = "service"
	roleServiceMutes roleAway = "service_silent"
	roleDispatchLate roleAway = "dispatch_through_listener"
	roleCutOff       roleAway = "cut_off"
	roleCutoffUnread roleAway = "cutoff_unreadable"
)

var errRoleStoresLost = errors.New("the hub has, or had, a role service, and the two stores that say who serves a role are gone")

type roleSide struct {
	side, from roles.GroupSide
	away       roleAway
	number     uint64
	leasesLost time.Time
}

func (s roleSide) listener() bool { return s.side == roles.GroupListener }
func (s roleSide) service() bool  { return s.side == roles.GroupService }

type roleAwayError struct {
	role        string
	why         roleAway
	retry       time.Duration
	cause       error
	maybeDone   bool
	unnamed     bool
	sideChanged uint64
	counted     *metrics.Counter
}

func (e *roleAwayError) Unwrap() error { return e.cause }

func (e *roleAwayError) Is(target error) bool {
	switch target {
	case store.ErrServedElsewhere:
		return e.why == roleAtService
	case store.ErrRoleMoved:
		return e.moved()
	}
	return false
}

func (e *roleAwayError) moved() bool {
	return !e.maybeDone && (e.why == roleMoves || e.why == roleAtService || errors.Is(e.cause, errRoleSideChanged))
}

func (e *roleAwayError) Error() string {
	switch {
	case e.unnamed:
		return store.ErrUnnamedRole.Error()
	case e.cause != nil:
		return e.what() + ": " + e.cause.Error()
	}
	return e.what()
}

func (e *roleAwayError) what() string {
	switch e.why {
	case roleMoves:
		return fmt.Sprintf("role %s is moving between the listener and the role service, so nobody serves it for a moment", e.role)
	case roleAtService:
		return fmt.Sprintf("role %s is served by the role service, not by this listener", e.role)
	case roleServiceMutes:
		if e.role == "" {
			return "the role service did not say who holds its roles"
		}
		return fmt.Sprintf("the role service, which serves role %s, did not say what this listener asked", e.role)
	case roleKeyMissing:
		return fmt.Sprintf("no record that counts says who serves role %s", e.role)
	case roleKeyOlder:
		return fmt.Sprintf("the records that say who serves role %s are older than what this listener has read before", e.role)
	case roleKeyNewer:
		return fmt.Sprintf("a record of a newer version says who serves role %s, and this listener cannot read it", e.role)
	case roleKeysDiffer:
		return fmt.Sprintf("the two records that say who serves role %s contradict each other", e.role)
	case roleDispatchLate:
		return fmt.Sprintf("this listener does not serve role %s, and Dispatch asks the listener for it and not the role service itself", e.role)
	case roleCutOff:
		return fmt.Sprintf("the record that says who serves role %s is older than the last move of its group", e.role)
	case roleCutoffUnread:
		return fmt.Sprintf("this listener cannot read now whether role %s has moved", e.role)
	}
	return fmt.Sprintf("this listener cannot read now who serves role %s", e.role)
}

func awayOf(err error) (*roleAwayError, bool) {
	away, is := errors.AsType[*roleAwayError](err)
	if is && errors.Is(err, store.ErrUnnamedRole) {
		told := *away
		told.unnamed = true
		return &told, true
	}
	return away, is
}

type roleKey struct {
	group  roles.Group
	none   bool
	asked  time.Time
	on     rolePassLifetime
	answer bool
	why    roleAway
	stores [2]rolestore.GroupStoreRead

	stop       roles.GroupStop
	remembered uint64

	doubted, ended time.Time
	saidToGoOn     bool
}

type roleSides struct {
	service *roleService

	read   func(ctx context.Context, key string) (rolestore.GroupRead, error)
	others func(ctx context.Context) (bool, error)
	last   func(ctx context.Context, stream, subject string) (bus.StreamValue, error)
	logged func(ctx context.Context, sequence uint64) (bus.StoredMessage, error)
	link   func() rolePassLifetime
	clk    clock.Clock
	logger *logging.Logger
	ends   func(error)

	tryAgain  *metrics.Counter
	elsewhere *metrics.Counter
	atOnce    map[string]chan struct{}

	mu      sync.Mutex
	keys    map[string]roleKey
	looks   map[string]*roleLooks
	changed chan struct{}
	kept    map[*time.Time]struct{}
	unread  map[string]unreadCutoff

	stores roleStores

	emptied  sync.Map
	cameBack func()
}

type unreadCutoff struct{ since, last time.Time }

var roleKeys = []string{bus.RoleGroupSmall, bus.RoleGroupRest}

func (s *roleSides) look(ctx context.Context, key string) error {
	_, err := s.lookAt(ctx, key)
	return err
}

func (s *roleSides) lookAt(ctx context.Context, key string) (roleKey, error) {
	asked, on := s.clk.Now(), s.link()
	ctx, cancel := clock.WithShownTimeout(s.clk, ctx, roleKeyReadWait)
	defer cancel()
	read, err := s.read(ctx, key)
	next := roleKey{group: read.Group, asked: asked, on: on, answer: true, stores: read.Stores, stop: read.Stop, remembered: read.Remembered}
	switch {
	case errors.Is(err, rolestore.ErrNoRoleService):
		if err = s.lostOrNever(ctx, read); err == nil && key == bus.RoleGroupSmall {
			err = s.neverMoved(ctx)
		}
		next.none = err == nil
	case bus.BucketMissing(read.Stores[0].Why) && bus.BucketMissing(read.Stores[1].Why):
		err = fmt.Errorf("%w: %w", errRoleStoresLost, err)
	}
	if next.why = next.whyNobody(err); err != nil {
		next.answer = false
	}
	s.note(key, next, err)
	return next, err
}

func (k roleKey) whyNobody(err error) roleAway {
	switch {
	case errors.Is(err, errRoleStoresLost):
		return roleStoresLost
	case err != nil:
		return roleKeyUnread
	case k.none:
		return ""
	}
	return k.nobody()
}

func (s *roleSides) lookAtAll(ctx context.Context) error {
	var looks sync.WaitGroup
	failed := make([]error, len(roleKeys))
	for i, key := range roleKeys {
		looks.Go(func() { failed[i] = s.look(ctx, key) })
	}
	looks.Wait()
	return errors.Join(failed...)
}

func (s *roleSides) lostOrNever(ctx context.Context, read rolestore.GroupRead) error {
	if errors.Is(read.Stores[0].Why, rolestore.ErrGroupsUnwritten) {
		return nil
	}
	others, err := s.others(ctx)
	if others {
		return errRoleStoresLost
	}
	return err
}

func (s *roleSides) note(key string, next roleKey, err error) {
	why := next.why
	s.mu.Lock()
	before := s.keys[key]
	if !next.follows(before) {
		s.mu.Unlock()
		return
	}
	stays := before.answer && (err != nil || why == roleKeyMissing || why == roleKeyOlder)
	doubted := before.doubted
	if next.doubts(err) && next.asked.After(doubted) {
		doubted = next.asked
	}
	if err != nil || stays {
		stores, remembered := next.stores, next.remembered
		next = before
		next.stores, next.why, next.remembered = stores, why, remembered
	}
	next.doubted, next.ended = doubted, s.clk.Now()
	next.saidToGoOn = s.with(key, next).goesOn()
	s.keys[key] = next
	if before.why != why || before.group.Number != next.group.Number || before.group.Side != next.group.Side || before.answer != next.answer {
		s.tellWaiting()
	}
	cameBack := s.cameBack
	other := s.withoutService()
	s.mu.Unlock()
	if cameBack != nil && next.answer && next.group.Side == roles.GroupListener && next.group.Number != before.group.Number {
		cameBack()
	}
	if err == nil && !stays && !next.none && other != "" {
		s.lookAtOnce(other)
	}
	switch {
	case why != "" && (before.why != why || before.saidToGoOn != next.saidToGoOn):
		attrs := []slog.Attr{slog.String("group", key), slog.String("cause", string(why)), slog.Uint64("highest_number_read", next.remembered)}
		if err != nil {
			attrs = append(attrs, slog.String("error", err.Error()))
		}
		level, then := slog.LevelError, "it answers each call for such a role with \"try again\""
		switch {
		case next.saidToGoOn:
			level, then = slog.LevelWarn, "it goes on as on a hub without a role service, and asks again"
		case stays && next.ended.Sub(next.asked) < roleKeyServes:
			then = "it goes by what it read last for 10 seconds, and then answers each call for such a role with \"try again\""
		}
		s.logger.LogEvent(level, "listener has no record that says who serves a group of roles: "+then, attrs...)
	case why == "" && (!before.answer || before.why != "" || before.none != next.none || before.group.Side != next.group.Side || before.group.Number != next.group.Number):
		s.logger.Info("listener read who serves a group of roles",
			slog.String("group", key), slog.String("side", string(next.group.Side)), slog.Uint64("number", next.group.Number),
			slog.Bool("role_service", !next.none))
	}
}

func (s *roleSides) onWayBack(cameBack func()) {
	if s == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cameBack = cameBack
}

func (s *roleSides) withoutService() string {
	small, rest := s.keys[bus.RoleGroupSmall], s.keys[bus.RoleGroupRest]
	switch {
	case small.none && rest.answer && !rest.none:
		return bus.RoleGroupSmall
	case rest.none && small.answer && !small.none:
		return bus.RoleGroupRest
	}
	return ""
}

func (s *roleSides) lookAtOnce(key string) {
	select {
	case s.atOnce[key] <- struct{}{}:
	default:
	}
}

func (k roleKey) follows(before roleKey) bool {
	if k.why == "" && !k.none && before.answer && !before.none && before.nobody() == "" && k.group.Number != before.group.Number {
		return k.group.Number > before.group.Number
	}
	return !k.asked.Before(before.asked)
}

func (s *roleSides) pause(key string) time.Duration {
	s.mu.Lock()
	defer s.mu.Unlock()
	switch now := s.keys[key]; {
	case now.none && now.why == "":
		return roleKeyPauseNone
	case now.group.Side == roles.GroupMoving || !now.group.StartedAt.IsZero() || now.nobody() != "":
		return roleKeyPauseMoving
	}
	return roleKeyPause
}

func (s *roleSides) untilTheNextLook(key string, began time.Time) time.Duration {
	return max(s.pause(key)-s.clk.Now().Sub(began), roleKeyPauseMoving)
}

func (s *roleSides) start(ctx context.Context) error {
	since := s.clk.Now()
	for _, key := range roleKeys {
		for {
			err := s.look(ctx, key)
			if errors.Is(err, rolestore.ErrGroupsDenied) {
				return fmt.Errorf("this listener may not read who serves a group of roles, so it cannot know whether a role has moved: %w", err)
			}
			if err == nil || s.clk.Now().Sub(since) >= roleKeyServes || s.clk.Sleep(ctx, roleKeyPauseMoving) != nil {
				break
			}
		}
	}
	return ctx.Err()
}

func (s *roleSides) follow(ctx context.Context) <-chan struct{} {
	done := make(chan struct{})
	var loops sync.WaitGroup
	for _, key := range roleKeys {
		loops.Go(func() {
			for {
				began := s.clk.Now()
				if err := s.look(ctx, key); errors.Is(err, rolestore.ErrGroupsDenied) && !s.answered() {
					s.ends(err)
				}
				next := s.clk.NewTimer(s.untilTheNextLook(key, began))
				select {
				case <-ctx.Done():
					next.Stop()
					return
				case <-s.atOnce[key]:
					next.Stop()
				case <-next.C():
				}
			}
		})
	}
	go func() {
		defer close(done)
		loops.Wait()
	}()
	return done
}

func (s *roleSides) answered() bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.ContainsFunc(roleKeys, func(key string) bool { return s.keys[key].answer })
}

type roleKeysNow struct {
	small, rest roleKey
	at          time.Time
}

func (s *roleSides) now() roleKeysNow {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := roleKeysNow{small: s.keys[bus.RoleGroupSmall], rest: s.keys[bus.RoleGroupRest], at: s.clk.Now()}
	if s.withoutService() == bus.RoleGroupSmall {
		now.small.none, now.small.stop = false, roles.StopMissing
	}
	return now
}

func (s *roleSides) with(key string, next roleKey) roleKeysNow {
	now := roleKeysNow{small: s.keys[bus.RoleGroupSmall], rest: s.keys[bus.RoleGroupRest], at: next.ended}
	if key == bus.RoleGroupSmall {
		now.small = next
	} else {
		now.rest = next
	}
	return now
}

func (s *roleSides) of(role string) roleSide {
	if s == nil {
		return roleSide{side: roles.GroupListener}
	}
	return s.now().side(role)
}

func (s *roleSides) listenerServesAll() bool {
	if s == nil {
		return true
	}
	now := s.now()
	return now.small.none && !now.rest.read() || now.unfit(now.small) == "" && now.unfit(now.rest) == "" &&
		now.small.group.Side == roles.GroupListener && now.rest.group.Side == roles.GroupListener
}

func (n roleKeysNow) goesOn() bool {
	return n.small.none && n.small.onlySilence(n.at) && n.rest.onlySilence(n.at)
}

func (k roleKey) onlySilence(now time.Time) bool {
	doubtful := !k.doubted.IsZero() && !k.doubted.Before(k.asked)
	return !k.read() && !doubtful && now.Sub(k.ended) < roleKeyServes
}

func (n roleKeysNow) unfit(key roleKey) roleAway {
	if n.goesOn() {
		return ""
	}
	return key.unfitByAge(n.at)
}

func (k roleKey) read() bool { return k.answer && !k.none }

func (k roleKey) doubts(err error) bool {
	if k.remembered > 0 {
		return true
	}
	if err == nil {
		return !k.none || errors.Is(k.stores[0].Why, rolestore.ErrGroupsUnwritten)
	}
	missing := 0
	for _, store := range k.stores {
		switch {
		case store.Said == roles.GroupUnread && bus.BucketMissing(store.Why):
			missing++
		case store.Said != roles.GroupUnread || !rolestore.Silent(store.Why):
			return true
		}
	}
	return missing == len(k.stores) && !rolestore.Silent(err)
}

func (n roleKeysNow) stated(small, rest native.RoleGroupState) bool {
	same := func(key roleKey, state native.RoleGroupState) bool {
		return !key.none && key.unfitByAge(n.at) == "" && string(key.group.Side) == state.Side && key.group.Number == state.Number
	}
	return same(n.small, small) && same(n.rest, rest)
}

func (n roleKeysNow) keyOf(role string) (key roleKey, of contracts.CutoffGroup, why roleAway) {
	why = n.unfit(n.small)
	switch {
	case why != "" || n.small.none:
		return n.small, contracts.CutoffRest, why
	case slices.Contains(n.small.group.Roles, role):
		return n.small, contracts.CutoffSmall, ""
	}
	if why = n.rest.unfitByAge(n.at); why == "" && n.rest.none {
		why = roleKeyMissing
	}
	return n.rest, contracts.CutoffRest, why
}

func (n roleKeysNow) side(role string) roleSide {
	group, _, why := n.keyOf(role)
	switch {
	case why != "":
		return roleSide{side: roles.GroupMoving, away: why}
	case group.none:
		return roleSide{side: roles.GroupListener}
	}
	side := roleSide{side: group.group.Side, number: group.group.Number, leasesLost: group.group.LeasesLostAt}
	switch {
	case side.service():
		side.away = roleAtService
	case !side.listener():
		side.away, side.from = roleMoves, group.group.From
	}
	return side
}

func (k roleKey) unfitByAge(now time.Time) roleAway {
	switch {
	case !k.answer || now.Sub(k.asked) >= roleKeyServes:
		return cmp.Or(k.why, roleKeyUnread)
	case k.none:
		return ""
	}
	return k.nobody()
}

func (k roleKey) nobody() roleAway { return roleStops[k.stop] }

var roleStops = map[roles.GroupStop]roleAway{
	roles.StopMissing: roleKeyMissing, roles.StopOlder: roleKeyOlder, roles.StopContradicted: roleKeysDiffer, roles.StopNewer: roleKeyNewer, roles.StopUnread: roleKeyUnread,
}

func (s *roleSides) serves(role string) error {
	if side := s.of(role); !side.listener() {
		return s.away(role, side.away)
	}
	return nil
}

func newRoleSides(client *bus.Client, machineID string, projects []string, met *metrics.Registry, logger *logging.Logger, ends func(error)) (*roleSides, error) {
	service, err := newRoleService(client.Connection, machineID, projects)
	if err != nil {
		return nil, err
	}
	s := &roleSides{
		service: service, read: rolestore.NewGroupReader(client.Connection).ReadGroup, clk: clock.Real(), logger: logger, ends: ends,
		others: func(ctx context.Context) (bool, error) { return rolestore.HasOtherStores(ctx, client.Connection()) },
		last: func(ctx context.Context, stream, subject string) (bus.StreamValue, error) {
			return bus.LastValue(ctx, bus.JetStreamAPI{Requests: client.APIRequester()}, stream, subject, "role_cutoff")
		},
		logged: func(ctx context.Context, sequence uint64) (bus.StoredMessage, error) {
			return client.StoredMessageAt(ctx, contracts.RoleTopicPrefix+">", sequence)
		},
		link: func() rolePassLifetime { return rolePassLifetimeOf(client) },
		keys: map[string]roleKey{}, atOnce: map[string]chan struct{}{},
	}
	for _, key := range roleKeys {
		s.atOnce[key] = make(chan struct{}, 1)
	}
	client.AddReconnectHook(func(context.Context, *nats.Conn) error {
		for _, key := range roleKeys {
			s.lookAtOnce(key)
		}
		return nil
	})
	s.tryAgain, s.elsewhere = s.registerSeries(met)
	return s, nil
}

// registerSeries is called on a nil s too: a listener that reads no records serves the same series, with no sample.
func (s *roleSides) registerSeries(met *metrics.Registry) (tryAgain, elsewhere *metrics.Counter) {
	groups := func(value func(key roleKey, now time.Time) int64) func() []metrics.GaugeSample {
		return func() []metrics.GaugeSample {
			if s == nil {
				return nil
			}
			now := s.now()
			var samples []metrics.GaugeSample
			for i, key := range []roleKey{now.small, now.rest} {
				if !key.answer || key.none {
					continue
				}
				samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"group", roleKeys[i]}, {"side", string(key.group.Side)}}, Value: value(key, now.at)})
			}
			return samples
		}
	}
	met.NewGaugeSetFunc("envoy_listener_role_group_number", "The number of the record that says who serves a group of roles, by group and side. Where no record says it, the highest number that this listener has read, with no side. None where the hub has no role service",
		groups(func(key roleKey, _ time.Time) int64 { return int64(cmp.Or(key.group.Number, key.remembered)) }))
	met.NewGaugeSetFunc("envoy_listener_role_group_read_age_seconds", "How long ago the read was sent whose answer says who serves a group of roles, by group and side; from 10 seconds on, a call for such a role hears \"try again\"",
		groups(func(key roleKey, now time.Time) int64 { return int64(now.Sub(key.asked) / time.Second) }))
	met.NewGaugeSetFunc("envoy_listener_role_group_stopped", "1 while no record says to this listener who serves a group of roles, so that a call for such a role hears \"try again\", 0 while one does, also where it says that the group moves, and where the last answer was that the hub has no role service and nothing but silence has come since, by group", func() []metrics.GaugeSample {
		if s == nil {
			return nil
		}
		now := s.now()
		var samples []metrics.GaugeSample
		for i, key := range []roleKey{now.small, now.rest} {
			if key.ended.IsZero() {
				continue
			}
			sample := metrics.GaugeSample{Labels: [][2]string{{"group", roleKeys[i]}}}
			if now.unfit(key) != "" {
				sample.Value = 1
			}
			samples = append(samples, sample)
		}
		return samples
	})
	met.NewGaugeSetFunc("envoy_listener_role_group_store", "1 for what each of the two stores last said of a group of roles, by group, store and word: good, absent (it has no record), older, newer, spoiled (its newest value is no record, whether or not an earlier one still counts), missing (the hub has no such store), refused (by the hub's rights), unwritten (its installation is not finished) or unread", func() []metrics.GaugeSample {
		if s == nil {
			return nil
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		var samples []metrics.GaugeSample
		for _, group := range roleKeys {
			key, looked := s.keys[group]
			if !looked {
				continue
			}
			for n, store := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
				samples = append(samples, metrics.GaugeSample{Labels: [][2]string{{"group", group}, {"store", store}, {"said", saidOf(key.stores[n], key.group.Number)}}, Value: 1})
			}
		}
		return samples
	})
	met.NewGaugeFunc("envoy_listener_role_calls_waiting", "Calls for a role that wait now for the end of their group's stop",
		func() int64 { calls, _ := s.keptNow(); return int64(calls) })
	met.NewGaugeFunc("envoy_listener_role_call_longest_wait_seconds", "How long the call that has waited longest for the end of its role's stop waits by now, 0 while none waits",
		func() int64 { _, longest := s.keptNow(); return int64(longest / time.Second) })
	met.NewGaugeFunc("envoy_listener_role_cutoff_unread_seconds", "For how long the cutoff of a move that fails longest has not been readable for this listener, from its first failed read to its last one, 0 where the last read of each succeeded or is more than 5 minutes old",
		func() int64 { return int64(s.cutoffUnread() / time.Second) })
	elsewhere = met.NewCounter("envoy_listener_role_calls_elsewhere_total",
		"Calls for a role that reached this listener while the role service served the role, by act: claim, release, message or read_holder")
	return met.NewCounter("envoy_listener_role_try_again_total",
		"Answers that a role is served by nobody for a moment, so that the caller tries again, by cause: its group moves, no record says who serves it, the record cannot be read, every store of the records is lost, the role service gave no answer, or Dispatch asked the listener for a role that it has to ask the role service for"), elsewhere
}

func saidOf(store rolestore.GroupStoreRead, counts uint64) string {
	switch {
	case store.Said == roles.GroupGood && store.Number < counts:
		return groupSaid[roles.GroupOlder]
	case errors.Is(store.Why, rolestore.ErrGroupCovered):
		return groupSaid[roles.GroupSpoiled]
	case store.Said != roles.GroupUnread:
		return groupSaid[store.Said]
	case bus.BucketMissing(store.Why):
		return "missing"
	case errors.Is(store.Why, bus.ErrPublishDenied):
		return "refused"
	case errors.Is(store.Why, rolestore.ErrGroupsUnwritten):
		return "unwritten"
	}
	return groupSaid[store.Said]
}

var groupSaid = map[roles.GroupSaid]string{
	roles.GroupAbsent: "absent", roles.GroupGood: "good", roles.GroupSpoiled: "spoiled", roles.GroupUnread: "unread", roles.GroupOlder: "older", roles.GroupNewer: "newer",
}
