package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
)

const silenceLook = 2 * time.Second

var (
	errStoreTimedOut    = nobodyAnswered(context.DeadlineExceeded)
	errStoreUnavailable = fmt.Errorf("open a bucket: %w", &natsgo.APIError{Code: 503, ErrorCode: 10008, Description: "JetStream system temporarily unavailable"})
	errStoreMissing     = fmt.Errorf("open a bucket: %w", natsgo.ErrStreamNotFound)
	errStoreUnwritten   = fmt.Errorf("the first store: %w", rolestore.ErrGroupsUnwritten)
	errStoreNobody      = fmt.Errorf("open a bucket: %w", natsgo.ErrNoResponders)
	errStoreOffline     = fmt.Errorf("open a bucket: %w", &jetstream.APIError{Code: 500, ErrorCode: 10118, Description: "stream is offline"})
)

func nobodyAnswered(cause error) error {
	return fmt.Errorf("open a bucket: %w: %w", bus.ErrUnanswered, cause)
}

func storesSay(first, second error) keyAnswer {
	read := nobodyRead(roles.StopUnread, roles.GroupUnread, roles.GroupUnread)
	read.Stores[0].Why, read.Stores[1].Why = first, second
	return keyAnswer{read: read, err: fmt.Errorf("read a group: %w", errors.Join(first, second))}
}

func noRoleService(first, second error) keyAnswer {
	answer := storesSay(first, second)
	answer.err = fmt.Errorf("%w: %w", rolestore.ErrNoRoleService, answer.err)
	return answer
}

var (
	noSuchStore = noRoleService(errStoreMissing, errStoreMissing)
	silence     = storesSay(errStoreTimedOut, errStoreTimedOut)
)

type silenceRig struct {
	*routerRig
	served   *metrics.Registry
	othersIs error
}

func newSilenceRig(t *testing.T, small, rest keyAnswer) *silenceRig {
	t.Helper()
	rig := &silenceRig{routerRig: newRouterRig(t, small, rest), served: metrics.New()}
	rig.roleSides.others = func(context.Context) (bool, error) { return rig.others, rig.othersIs }
	rig.registerSeries(rig.served)
	rig.lookAll(t)
	return rig
}

func (r *silenceRig) hears(t *testing.T, small, rest keyAnswer) {
	t.Helper()
	r.answers[bus.RoleGroupSmall], r.answers[bus.RoleGroupRest] = small, rest
	r.clock.Advance(silenceLook)
	r.lookAll(t)
}

func (r *silenceRig) silentFor(t *testing.T, lasts time.Duration, each func(since time.Duration)) {
	t.Helper()
	for since := silenceLook; since <= lasts && !t.Failed(); since += silenceLook {
		r.hears(t, silence, silence)
		each(since)
	}
}

func (r *silenceRig) servesEveryRole(t *testing.T, when string) {
	t.Helper()
	for _, role := range []string{sidesRole, sidesSmall} {
		r.require(t, when, role, roles.GroupListener, "")
		if err := r.serves(role); err != nil {
			t.Errorf("%s the guard of role %s says: %v", when, role, err)
		}
	}
	if !r.listenerServesAll() {
		t.Errorf("%s the lists ask the role service, on a hub that has none", when)
	}
	r.showsStopped(t, when, 0)
}

func (r *silenceRig) servesNoRole(t *testing.T, when string) {
	t.Helper()
	for _, role := range []string{sidesRole, sidesSmall} {
		if side := r.of(role); side.side != roles.GroupMoving {
			t.Errorf("%s role %s is on %q (%q), want it on no side", when, role, side.side, side.away)
		}
		if r.serves(role) == nil {
			t.Errorf("%s the guard lets an act on role %s pass", when, role)
		}
	}
	r.showsStopped(t, when, 1)
}

func (r *silenceRig) showsStopped(t *testing.T, when string, want int) {
	t.Helper()
	text := string(r.served.Text("envoy_listener_role_group_stopped"))
	for _, group := range roleKeys {
		if line := fmt.Sprintf("envoy_listener_role_group_stopped{group=%q} %d\n", group, want); !strings.Contains(text, line) {
			t.Errorf("%s the metrics say %q, want %q", when, text, line)
		}
	}
}

func (r *silenceRig) showsNoNumber(t *testing.T, when string) {
	t.Helper()
	for _, name := range []string{"envoy_listener_role_group_number", "envoy_listener_role_group_read_age_seconds"} {
		if text := string(r.served.Text(name)); strings.Contains(text, name+"{") {
			t.Errorf("%s the metrics have a sample of a record that nobody has read:\n%s", when, text)
		}
	}
}

func (r *silenceRig) linesAt(level, word string) int {
	found := 0
	for line := range strings.Lines(r.logs.String()) {
		if strings.Contains(line, fmt.Sprintf("\"level\":%q", level)) && strings.Contains(line, word) {
			found++
		}
	}
	return found
}

func TestAMinuteOfSilenceStopsNoRoleOnAHubWithoutARoleService(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name   string
		hears  keyAnswer
		others error
	}{
		{"neither store answers in time", silence, nil},
		{"the bus ends the wait and does not say why", storesSay(nobodyAnswered(context.Canceled), nobodyAnswered(context.Canceled)), nil},
		{"each server answers that it knows no meta leader", storesSay(errStoreUnavailable, errStoreUnavailable), nil},
		{"the same answer in the other client's form", storesSay(&jetstream.APIError{Code: 503, ErrorCode: 10008}, &jetstream.APIError{Code: 503, ErrorCode: 10008}), nil},
		{"the listener's own connection is down", storesSay(nobodyAnswered(bus.ErrReconnecting), nobodyAnswered(bus.ErrReconnecting)), nil},
		{"the question went down with the connection", storesSay(nobodyAnswered(bus.ErrRequestLostWithConnection), nobodyAnswered(bus.ErrRequestLostWithConnection)), nil},
		{"the connection is closed", storesSay(nobodyAnswered(natsgo.ErrConnectionClosed), nobodyAnswered(natsgo.ErrConnectionClosed)), nil},
		{"one store is missing and the other one does not answer", storesSay(errStoreMissing, errStoreTimedOut), nil},
		{"one store does not answer and the other one is missing", storesSay(errStoreUnavailable, errStoreMissing), nil},
		{"both are missing and the other stores do not answer", noSuchStore, errStoreTimedOut},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSilenceRig(t, noSuchStore, noSuchStore)
			rig.servesEveryRole(t, "once the hub has said that it has no role service")
			answered := rig.now()
			rig.othersIs = row.others
			for since := silenceLook; since <= time.Minute && !t.Failed(); since += silenceLook {
				rig.hears(t, row.hears, row.hears)
				when := fmt.Sprintf("after %s of silence", since)
				rig.servesEveryRole(t, when)
				rig.showsNoNumber(t, when)
			}
			if now := rig.now(); now.small.asked != answered.small.asked || now.rest.asked != answered.rest.asked {
				t.Errorf("the silence made the last answer younger: from %s and %s to %s and %s", answered.small.asked, answered.rest.asked, now.small.asked, now.rest.asked)
			}
			if strings.Contains(rig.logs.String(), "try again") || rig.linesAt("WARN", "it goes on as on a hub without a role service, and asks again") != len(roleKeys) {
				t.Errorf("want one line at WARN for each group that says that the listener goes on, and none of \"try again\":\n%s", rig.logs)
			}
		})
	}
}

func TestSilenceAfterAnyOtherSignStopsEachRoleTenSecondsAfterTheLastAnswer(t *testing.T) {
	t.Parallel()
	spoiled := storesSay(bus.ErrNoGoodValue, errStoreTimedOut)
	spoiled.read.Stores[0].Said = roles.GroupSpoiled
	empty := storesSay(errStoreMissing, nil)
	empty.read.Stores[1].Said = roles.GroupAbsent
	gone := storesSay(errStoreMissing, errStoreTimedOut)
	gone.read.Remembered = 3
	denied := storesSay(bus.ErrPublishDenied, bus.ErrPublishDenied)
	denied.err = fmt.Errorf("%w: %w", rolestore.ErrGroupsDenied, denied.err)
	for _, row := range []struct {
		name     string
		hears    keyAnswer
		others   bool
		othersIs error
		answers  bool
	}{
		{name: "other stores of the service exist", hears: noSuchStore, others: true},
		{name: "a refused right", hears: denied},
		{name: "one store refuses and the other one is silent", hears: storesSay(bus.ErrPublishDenied, errStoreTimedOut)},
		{name: "no responders", hears: storesSay(errStoreNobody, errStoreNobody)},
		{name: "no responders for the second store alone", hears: storesSay(errStoreTimedOut, errStoreNobody)},
		{name: "no responders for the first store alone", hears: storesSay(errStoreNobody, errStoreTimedOut)},
		{name: "one store is silent and the other one refuses", hears: storesSay(errStoreTimedOut, bus.ErrPublishDenied)},
		{name: "one store is missing and the other one is empty", hears: empty},
		{name: "a record that was read before its store went away", hears: gone},
		{name: "no responders for the other stores", hears: noSuchStore, othersIs: errStoreNobody},
		{name: "a store that is offline", hears: storesSay(errStoreOffline, errStoreTimedOut)},
		{name: "an answer that is not the leader's", hears: storesSay(errStoreTimedOut, bus.ErrNotFromLeader)},
		{name: "no leader that answers", hears: storesSay(bus.ErrNoLeaderAnswered, errStoreTimedOut)},
		{name: "a store whose records are spoiled", hears: spoiled},
		{name: "a store with wrong settings", hears: storesSay(errors.New("the bucket lets a message end before its time"), errStoreMissing)},
		{name: "stores without a record", hears: keyAnswer{read: nobodyRead(roles.StopMissing, roles.GroupAbsent, roles.GroupAbsent)}},
		{name: "an error that nobody has thought of", hears: storesSay(errors.New("the moon is in the way"), errors.New("the moon is in the way"))},
		{name: "no connection at all", hears: storesSay(natsgo.ErrInvalidConnection, natsgo.ErrInvalidConnection)},
		{name: "a time that ran out, and nobody says at which question", hears: storesSay(context.DeadlineExceeded, errStoreTimedOut)},
		{name: "a store that gives no answer and no reason", hears: storesSay(nil, errStoreTimedOut)},
		{name: "a store whose records are not written yet", hears: noRoleService(errStoreUnwritten, errStoreMissing), answers: true},
	} {
		for heardBy, answers := range map[string][2]keyAnswer{
			"both groups": {row.hears, row.hears}, "the small group": {row.hears, silence}, "the other group": {silence, row.hears},
		} {
			t.Run(row.name+", heard by "+heardBy, func(t *testing.T) {
				t.Parallel()
				sign := func(rig *silenceRig) {
					rig.others, rig.othersIs = row.others, row.othersIs
					rig.hears(t, answers[0], answers[1])
					rig.others, rig.othersIs = false, nil
				}
				early := newSilenceRig(t, noSuchStore, noSuchStore)
				sign(early)
				answered := time.Duration(0)
				if row.answers && heardBy != "the other group" {
					answered = silenceLook
				}
				early.silentFor(t, 2*roleKeyServes, func(since time.Duration) {
					since += silenceLook
					when := fmt.Sprintf("%s after the last answer of the small group", since-answered)
					if since-answered < roleKeyServes {
						early.require(t, when, sidesRole, roles.GroupListener, "")
					} else if early.serves(sidesRole) == nil {
						t.Errorf("%s the guard lets an act on a role pass", when)
					}
					if since >= silenceLook+roleKeyServes {
						early.servesNoRole(t, when)
					}
				})

				late := newSilenceRig(t, noSuchStore, noSuchStore)
				late.silentFor(t, 30*time.Second, func(since time.Duration) { late.servesEveryRole(t, fmt.Sprintf("after %s of silence", since)) })
				sign(late)
				late.silentFor(t, 2*roleKeyServes, func(since time.Duration) {
					if since >= roleKeyServes {
						late.servesNoRole(t, fmt.Sprintf("%s after a sign that came late", since))
					}
				})
				if late.linesAt("ERROR", "try again") == 0 || late.linesAt("WARN", "try again") != 0 {
					t.Errorf("want a line at ERROR, and none at WARN, that says that calls hear \"try again\" once such a sign has come:\n%s", late.logs)
				}
			})
		}
	}
}

func TestARecordInOneGroupEndsTheTimeWithoutAnAnswerOfTheOther(t *testing.T) {
	t.Parallel()
	record := onSide(roles.GroupService, 3)
	for name, row := range map[string]struct{ small, rest keyAnswer }{
		"the other group has a record": {silence, record},
		"the small group has a record": {record, silence},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSilenceRig(t, noSuchStore, noSuchStore)
			rig.silentFor(t, 30*time.Second, func(since time.Duration) { rig.servesEveryRole(t, fmt.Sprintf("after %s of silence", since)) })
			rig.hears(t, row.small, row.rest)
			for since := time.Duration(0); since <= 2*roleKeyServes && !t.Failed(); since += silenceLook {
				when := fmt.Sprintf("%s after the record was read", since)
				if side := rig.of(sidesRole); side.listener() {
					t.Errorf("%s the listener serves the role itself: two servers", when)
				}
				if rig.serves(sidesRole) == nil {
					t.Errorf("%s the guard lets an act on the role pass", when)
				}
				if rig.listenerServesAll() {
					t.Errorf("%s the lists take the hub for one without a role service", when)
				}
				if since >= roleKeyServes {
					rig.servesNoRole(t, when)
				}
				rig.hears(t, silence, silence)
			}
		})
	}
}

func TestTheStoresThatStandAfterTheSilenceAreFollowedAtThatRead(t *testing.T) {
	t.Parallel()
	rig := newSilenceRig(t, noSuchStore, noSuchStore)
	rig.silentFor(t, time.Minute, func(time.Duration) {})
	rig.hears(t, onSide(roles.GroupListener, 1, sidesSmall), onSide(roles.GroupService, 2))
	rig.require(t, "at the read that finds the records", sidesSmall, roles.GroupListener, "")
	rig.require(t, "at the read that finds the records", sidesRole, roles.GroupService, roleAtService)

	still := newSilenceRig(t, noSuchStore, noSuchStore)
	still.silentFor(t, time.Minute, func(time.Duration) {})
	still.hears(t, noSuchStore, noSuchStore)
	still.servesEveryRole(t, "once the meta leader says again that there is no such store")
	still.silentFor(t, time.Minute, func(since time.Duration) {
		still.servesEveryRole(t, fmt.Sprintf("after %s of a second silence", since))
	})
}

func TestTheTimeWithoutAnAnswerCountsOnlyWhileTheListenerLooks(t *testing.T) {
	t.Parallel()
	for name, hangs := range map[string][]string{
		"both loops hang": roleKeys, "the loop of the small group hangs": {bus.RoleGroupSmall}, "the loop of the other group hangs": {bus.RoleGroupRest},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSilenceRig(t, noSuchStore, noSuchStore)
			rig.silentFor(t, time.Minute, func(time.Duration) {})
			for since := time.Second; since <= 2*roleKeyServes && !t.Failed(); since += time.Second {
				rig.clock.Advance(time.Second)
				for _, key := range roleKeys {
					if !slices.Contains(hangs, key) {
						_ = rig.look(t.Context(), key)
					}
				}
				if when := fmt.Sprintf("%s after the last look ended", since); since < roleKeyServes {
					rig.servesEveryRole(t, when)
				} else {
					rig.servesNoRole(t, when)
				}
			}
			rig.hears(t, silence, silence)
			rig.servesEveryRole(t, "once the loops go on")
		})
	}
}

func TestANewAnswerThatThereIsNoSuchStoreEndsAnEarlierSign(t *testing.T) {
	t.Parallel()
	nobody := storesSay(errStoreNobody, errStoreNobody)
	rig := newSilenceRig(t, noSuchStore, noSuchStore)
	rig.hears(t, nobody, nobody)
	rig.silentFor(t, 2*roleKeyServes, func(time.Duration) {})
	rig.servesNoRole(t, "after the sign and silence")
	rig.hears(t, noSuchStore, silence)
	rig.silentFor(t, 2*roleKeyServes, func(time.Duration) {})
	rig.servesNoRole(t, "while the sign of one group stands")
	rig.hears(t, noSuchStore, noSuchStore)
	rig.silentFor(t, time.Minute, func(since time.Duration) {
		rig.servesEveryRole(t, fmt.Sprintf("after %s of silence behind the new answer", since))
	})
}

func TestAListenerThatNeverHeardOfTheStoresStopsInTheSilence(t *testing.T) {
	t.Parallel()
	for name, row := range map[string]struct {
		small, rest keyAnswer
		serves      bool
	}{
		"neither group had an answer":      {silence, silence, false},
		"the small group never had one":    {silence, noSuchStore, false},
		"the other group never had one":    {noSuchStore, silence, true},
		"and its first look was a refusal": {noSuchStore, storesSay(errStoreNobody, errStoreNobody), false},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			rig := newSilenceRig(t, row.small, row.rest)
			rig.silentFor(t, time.Minute, func(since time.Duration) {
				switch when := fmt.Sprintf("after %s", since); {
				case row.serves:
					rig.servesEveryRole(t, when)
				case since >= roleKeyServes:
					rig.servesNoRole(t, when)
				}
			})
		})
	}
}

func TestOfTwoLooksAtOnceTheLaterQuestionSaysWhetherTheSilenceCounts(t *testing.T) {
	t.Parallel()
	nobody := storesSay(errStoreNobody, errStoreNobody)
	for _, row := range []struct {
		name           string
		earlier, later keyAnswer
		serves         bool
	}{
		{"the later one finds no such store", nobody, noSuchStore, true},
		{"the later one finds no responders", noSuchStore, nobody, false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSilenceRig(t, noSuchStore, noSuchStore)
			rig.clock.Advance(silenceLook)
			inner := rig.read
			rig.read = func(ctx context.Context, key string) (rolestore.GroupRead, error) {
				rig.read = inner
				rig.clock.Advance(time.Second)
				rig.answers[key] = row.later
				_ = rig.look(ctx, key)
				return row.earlier.read, row.earlier.err
			}
			_ = rig.look(t.Context(), bus.RoleGroupSmall)
			rig.silentFor(t, 2*roleKeyServes, func(since time.Duration) {
				switch when := fmt.Sprintf("%s later", since); {
				case row.serves:
					rig.servesEveryRole(t, when)
				case since >= roleKeyServes:
					rig.servesNoRole(t, when)
				}
			})
		})
	}
}

func TestASmallGroupWithNoStoreStaysAwayFromTheListenerThroughASilenceOnceTheOtherNamesTheService(t *testing.T) {
	t.Parallel()
	served := onSide(roles.GroupService, 3)
	rig := newSilenceRig(t, noSuchStore, served)
	requireAway := func(when string) {
		t.Helper()
		for _, role := range []string{sidesRole, sidesSmall} {
			if side := rig.of(role); side.listener() {
				t.Errorf("%s role %s is at the listener", when, role)
			}
			if rig.serves(role) == nil {
				t.Errorf("%s the guard lets an act on role %s pass", when, role)
			}
		}
		if rig.listenerServesAll() {
			t.Errorf("%s the lists leave the role service out", when)
		}
	}
	requireAway("once both were read")
	for since := silenceLook; since <= time.Minute; since += silenceLook {
		rig.hears(t, silence, served)
		requireAway(fmt.Sprintf("after %s in which the small group alone is silent", since))
	}
}
