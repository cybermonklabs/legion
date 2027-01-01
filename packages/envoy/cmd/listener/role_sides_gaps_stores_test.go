//go:build testhooks

package main

import (
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

func TestAListenerThatStartsWithoutTheRecordsServesNoRoleWhileTheHubHasAnotherStoreOfTheService(t *testing.T) {
	t.Parallel()
	rig := newLateSidesRig(t, straight, func(admin *natsgo.Conn) {
		rolestoretest.Serve(t, admin, onListener(sidesSmall), onListener())
	})
	startsAnew := func() (*roleSides, string) {
		t.Helper()
		met := metrics.New()
		sides, err := newRoleSides(rig.harness.client, "test-machine", nil, met, rig.harness.config.logger, func(err error) { t.Errorf("the router ends the listener: %v", err) })
		if err != nil {
			t.Fatal(err)
		}
		for _, key := range roleKeys {
			_ = sides.look(testwait.Context(t), key)
		}
		return sides, registryBody(t, met)
	}
	others := []string{}
	for _, stream := range natsgrant.RoleServiceStores() {
		if slices.Contains(groupStores, strings.TrimPrefix(stream, "KV_")) {
			rolestoretest.Delete(t, rig.admin, stream)
		} else {
			others = append(others, stream)
			if _, err := rig.harness.client.JS().StreamInfo(stream); errors.Is(err, natsgo.ErrStreamNotFound) {
				testnats.CreateStreamOn(t, rig.admin, natsgo.StreamConfig{Name: stream, Subjects: []string{"test." + stream}})
			}
		}
	}
	if len(others) == 0 {
		t.Fatal("UNKNOWN: the service has no store but the two of the records")
	}
	for i, stream := range others {
		sides, told := startsAnew()
		for _, group := range roleKeys {
			for _, bucket := range groupStores {
				if sample := fmt.Sprintf("envoy_listener_role_group_store{group=%q,store=%q,said=\"missing\"} 1\n", group, bucket); !strings.Contains(told, sample) {
					t.Errorf("the metrics of a listener that starts anew lack %s", sample)
				}
			}
		}
		for _, role := range []string{sidesSmall, sidesRole} {
			if side := sides.of(role); side.side != roles.GroupMoving || side.away != roleStoresLost {
				t.Errorf("beside %v a listener that starts anew has the role %s on %q (%q), want it on no side (%q)", others[i:], role, side.side, side.away, roleStoresLost)
			}
			if err := sides.serves(role); err == nil {
				t.Errorf("beside %v the guard of a listener that starts anew lets an act on %s pass", others[i:], role)
			}
		}
		rolestoretest.Delete(t, rig.admin, stream)
	}
	sides, _ := startsAnew()
	if side := sides.of(sidesRole); !side.listener() {
		t.Errorf("on a hub with no store of the service a role is on %q (%q), want the listener", side.side, side.away)
	}
}

func TestOneStoreThatFallsBackOrFallsSilentStopsNoRoleAndGetsNothingFromTheListener(t *testing.T) {
	t.Parallel()
	older := func(t *testing.T, admin *natsgo.Conn, bucket string) {
		t.Helper()
		rolestoretest.PutGroup(t, admin, bucket, bus.RoleGroupSmall, numbered(onListener(sidesSmall), 1))
		rolestoretest.PutGroup(t, admin, bucket, bus.RoleGroupRest, numbered(onListener(), 1))
	}
	spoiled := func(t *testing.T, admin *natsgo.Conn, bucket string) {
		t.Helper()
		for range rolestore.KeptValues {
			for _, key := range roleKeys {
				rolestoretest.Put(t, admin, bucket, key, []byte("no record"))
			}
		}
	}
	spoiledOnce := func(t *testing.T, admin *natsgo.Conn, bucket string) {
		t.Helper()
		rolestoretest.PutGroup(t, admin, bucket, bus.RoleGroupSmall, numbered(onListener(sidesSmall), 2))
		rolestoretest.PutGroup(t, admin, bucket, bus.RoleGroupRest, numbered(onService(), 2))
		for _, key := range roleKeys {
			rolestoretest.Put(t, admin, bucket, key, []byte("no record"))
		}
	}
	deleted := func(t *testing.T, admin *natsgo.Conn, bucket string) {
		t.Helper()
		rolestoretest.Delete(t, admin, "KV_"+bucket)
	}
	for _, row := range []struct {
		fault   string
		said    string
		atStart bool
		harm    func(t *testing.T, admin *natsgo.Conn, bucket string)
	}{
		{"older", "older", false, older},
		{"older", "older", true, older},
		{"silent", "unread", false, nil},
		{"silent", "unread", true, nil},
		{"spoiled", "spoiled", true, spoiled},
		{"spoiled over a good record", "spoiled", false, spoiledOnce},
		{"deleted", "missing", true, deleted},
	} {
		for _, bucket := range groupStores {
			when := "while the listener runs"
			if row.atStart {
				when = "at its start"
			}
			t.Run(row.fault+" "+bucket+" "+when, func(t *testing.T) {
				t.Parallel()
				var relay *testnats.UnansweredRelay
				harm := func(admin *natsgo.Conn) {
					if relay != nil {
						relay.Arm(1 << 30)
						return
					}
					row.harm(t, admin, bucket)
				}
				via := straight
				if row.harm == nil {
					via = func(url string) string {
						relay = testnats.StartUnansweredRelayOn(t, url, "$JS.API.STREAM.INFO.KV_"+bucket)
						return relay.URL()
					}
				}
				began := time.Now()
				rig := newLateSidesRig(t, via, func(admin *natsgo.Conn) {
					rolestoretest.Serve(t, admin, onListener(sidesSmall), onListener())
					rolestoretest.Serve(t, admin, onListener(sidesSmall), onService())
					if row.atStart {
						harm(admin)
					}
					began = time.Now()
				})
				if took := time.Since(began); took >= roleKeyServes {
					t.Errorf("the start took %s, want less than the %s for which a record serves", took.Round(time.Second), roleKeyServes)
				}
				named := func() (string, bool) {
					return strings.Join(metricSamples(rig.metrics(), "envoy_listener_role_group_store{"), "\n"),
						rig.storeSays(bus.RoleGroupSmall, bucket, row.said) && rig.storeSays(bus.RoleGroupRest, bucket, row.said)
				}
				if said, right := named(); row.atStart && !right {
					t.Errorf("after the start the listener's metrics do not say that %s is %q for both groups:\n%s", bucket, row.said, said)
				}
				rig.startService(t)
				token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
				epoch := rig.takes(t, token, sidesHolder, sidesRole)
				if !row.atStart {
					testwait.Until(t, "the listener's metrics to name the store and what is wrong with it", func() (string, bool) {
						harm(rig.admin)
						for _, key := range roleKeys {
							rig.looksAgain(t, key)
						}
						return named()
					})
				}
				served := func(when string) {
					t.Helper()
					requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/roles/"+sidesRole, ""), http.StatusOK, "a lookup "+when)
					requireStatus(t, rig.publish(t, token, sidesHolder, sidesRole, id.New()), http.StatusOK, "a send "+when)
					if again := rig.takes(t, token, sidesHolder, sidesRole); again != epoch {
						t.Errorf("a claim %s got epoch %d, want %d", when, again, epoch)
					}
				}
				served("beside the harmed store")
				if relay != nil {
					silentSince := time.Now()
					for time.Since(silentSince) < roleKeyServes+roleKeyPause {
						requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/roles/"+sidesRole, ""), http.StatusOK,
							fmt.Sprintf("a lookup %s after the store fell silent", time.Since(silentSince).Round(time.Second)))
						testwait.Pause(250 * time.Millisecond)
					}
					served("after all that time")
				}
				if tried := rig.triedAgain(); len(tried) != 0 {
					t.Errorf("calls heard \"try again\": %v", tried)
				}

				rig.stopService(t)
				if row.fault != "deleted" {
					harm(rig.admin)
				}
				written := func() (now [2]string) {
					for i, store := range groupStores {
						now[i] = lastOf(t, rig.admin, "KV_"+store)
					}
					return now
				}
				before := written()
				for _, key := range roleKeys {
					rig.looksAgain(t, key)
				}
				if after := written(); after != before {
					t.Errorf("the listener's reads moved the stores from %v to %v, want nothing written", before, after)
				}
			})
		}
	}
}

func TestAnOlderRecordInBothStoresGivesNoRoleBackAlsoRightAfterAChangeOfTheConnection(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		note func(group *roles.Group, at time.Time)
	}{
		{"a later loss", func(group *roles.Group, at time.Time) { group.LeasesLostAt = at }},
		{"a later restore", func(group *roles.Group, at time.Time) { group.RestoredAt = at }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newLateSidesRig(t, straight, func(admin *natsgo.Conn) {
				rolestoretest.Serve(t, admin, onListener(sidesSmall), onListener())
				putRest(t, admin, numbered(onService(), 10))
			})
			rig.startService(t)
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			rig.takes(t, token, sidesHolder, sidesRole)
			sideIs := func(when string, side roles.GroupSide, number uint64) {
				t.Helper()
				if now := rig.deps.sides.of(sidesRole); now.side != side || now.number != number {
					t.Errorf("%s the role is on %q by the record %d (%q), want %q by %d", when, now.side, now.number, now.away, side, number)
				}
			}
			refused := 0
			staysAway := func(when string, last uint64) {
				t.Helper()
				rig.looksAgain(t, bus.RoleGroupRest)
				sideIs(when, roles.GroupService, last)
				for _, bucket := range groupStores {
					if !rig.storeSays(bus.RoleGroupRest, bucket, "older") {
						t.Errorf("%s the metrics do not say that %s has an older record:\n%s", when, bucket, strings.Join(metricSamples(rig.metrics(), "envoy_listener_role_group_store{"), "\n"))
					}
				}
				rig.ages(bus.RoleGroupRest, roleKeyServes)
				for act, answer := range eachRoleAct(t, rig, token) {
					refused++
					if answer.Code != http.StatusServiceUnavailable || !strings.Contains(answer.Body.String(), "are older than what this listener has read before") {
						t.Errorf("%s, once the last good record is ten seconds old, %s answered %d %s, want \"try again\"", when, act, answer.Code, answer.Body)
					}
				}
				if want := []string{fmt.Sprintf(`envoy_listener_role_try_again_total{cause="older_value"} %d`, refused)}; !slices.Equal(rig.triedAgain(), want) {
					t.Errorf("%s the metrics count %v, want %v", when, rig.triedAgain(), want)
				}
				if claim := rig.claimAtListener(t, sidesRole); claim.Revision != 0 {
					t.Errorf("%s the listener has the claim %+v, want none", when, claim)
				}
			}

			putRest(t, rig.admin, numbered(onListener(), 9))
			staysAway("with an older record in both stores", 10)

			noted := numbered(onService(), 5)
			row.note(&noted, time.Now().Truncate(time.Millisecond))
			putRest(t, rig.admin, noted)
			rig.looksAgain(t, bus.RoleGroupRest)
			sideIs("after "+row.name+" under a lower number", roles.GroupService, 5)

			putRest(t, rig.admin, numbered(onListener(), 4))
			before := rig.harness.client.Connection()
			before.Close()
			testwait.Eventually(t, "the listener to have another connection", func() bool {
				now := rig.harness.client.Connection()
				return now != before && now.IsConnected()
			})
			rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Connection(), time.Now)
			rig.deps.delivery.known = rig.deps.known
			staysAway("on the next connection", 5)

			back := noted
			back.Side, back.Number = roles.GroupListener, 6
			putRest(t, rig.admin, back)
			rig.looksAgain(t, bus.RoleGroupRest)
			sideIs("with a later record", roles.GroupListener, 6)
		})
	}
}

// eachRoleAct makes one call of each kind that asks who serves the role.
func eachRoleAct(t *testing.T, rig *sidesRig, token string) map[string]*httptest.ResponseRecorder {
	t.Helper()
	return map[string]*httptest.ResponseRecorder{
		"a send":       rig.publish(t, token, sidesHolder, sidesRole, id.New()),
		"a hard claim": rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole}),
		"a soft claim": rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole, "soft": true}),
		"a lookup":     rig.call(t, http.MethodGet, token, "/v1/roles/"+sidesRole, ""),
		"a release": rig.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{
			"session_id": sidesHolder, "topics": []string{contracts.RoleTopicPrefix + sidesRole}, "client_instance_id": "epoch-1",
		}),
	}
}

func TestEachCauseOfTryAgainIsCountedUnderItsOwnName(t *testing.T) {
	t.Parallel()
	serve := func(rest roles.Group) func(t *testing.T, admin *natsgo.Conn) {
		return func(t *testing.T, admin *natsgo.Conn) {
			t.Helper()
			rolestoretest.Serve(t, admin, onListener(sidesSmall), rest)
		}
	}
	smallAlone := func(t *testing.T, admin *natsgo.Conn) {
		t.Helper()
		for _, bucket := range groupStores {
			rolestoretest.PutGroup(t, admin, bucket, bus.RoleGroupSmall, numbered(onListener(sidesSmall), 1))
		}
	}
	bothLost := func(t *testing.T, admin *natsgo.Conn) {
		t.Helper()
		for _, bucket := range groupStores {
			rolestoretest.Delete(t, admin, "KV_"+bucket)
		}
	}
	tenSecondsLater := func(rig *sidesRig) { rig.ages(bus.RoleGroupRest, roleKeyServes) }
	for _, row := range []struct {
		cause  roleAway
		when   string
		before func(t *testing.T, admin *natsgo.Conn)
		then   func(t *testing.T, admin *natsgo.Conn)
		later  func(rig *sidesRig)
	}{
		{cause: roleMoves, before: serve(movingFrom(roles.GroupService))},
		{cause: roleKeyMissing, before: smallAlone},
		{cause: roleKeyOlder, before: func(t *testing.T, admin *natsgo.Conn) {
			serve(onListener())(t, admin)
			putRest(t, admin, numbered(onService(), 10))
		}, then: func(t *testing.T, admin *natsgo.Conn) {
			putRest(t, admin, numbered(onListener(), 9))
		}, later: tenSecondsLater},
		{cause: roleKeyNewer, before: serve(onService()), then: func(t *testing.T, admin *natsgo.Conn) {
			rolestoretest.Put(t, admin, bus.RoleGroupsCopyBucket, bus.RoleGroupRest, []byte(`{"v":2,"side":"listener"}`))
		}},
		{cause: roleKeysDiffer, before: func(t *testing.T, admin *natsgo.Conn) {
			serve(onListener())(t, admin)
			rolestoretest.PutGroup(t, admin, bus.RoleGroupsBucket, bus.RoleGroupRest, numbered(onListener(), 5))
			rolestoretest.PutGroup(t, admin, bus.RoleGroupsCopyBucket, bus.RoleGroupRest, numbered(onService(), 5))
		}},
		{cause: roleKeyUnread, before: serve(onService()), then: func(t *testing.T, admin *natsgo.Conn) {
			for range rolestore.KeptValues {
				for _, bucket := range groupStores {
					rolestoretest.Put(t, admin, bucket, bus.RoleGroupRest, []byte("no record"))
				}
			}
		}, later: tenSecondsLater},
		{cause: roleStoresLost, when: "before the start", before: func(t *testing.T, admin *natsgo.Conn) {
			serve(onListener())(t, admin)
			bothLost(t, admin)
		}},
		{cause: roleStoresLost, when: "while the listener runs", before: serve(onService()), then: bothLost, later: tenSecondsLater},
		{cause: roleStoresLost, when: "where the other group's record alone was read", before: smallAlone, then: bothLost, later: tenSecondsLater},
		{cause: roleServiceMutes, before: serve(onService())},
	} {
		t.Run(string(row.cause)+" "+row.when, func(t *testing.T) {
			t.Parallel()
			rig := newLateSidesRig(t, straight, func(admin *natsgo.Conn) { row.before(t, admin) })
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			if row.then != nil {
				row.then(t, rig.admin)
				_ = rig.deps.sides.look(testwait.Context(t), bus.RoleGroupRest)
			}
			if row.later != nil {
				row.later(rig)
			}
			acts := eachRoleAct(t, rig, token)
			for act, answer := range acts {
				if answer.Code != http.StatusServiceUnavailable || answer.Header().Get("Retry-After") == "" {
					t.Errorf("%s answered %d %s, want \"try again\" with a time", act, answer.Code, answer.Body)
				}
			}
			want := []string{fmt.Sprintf("envoy_listener_role_try_again_total{cause=%q} %d", row.cause, len(acts))}
			if counted := rig.triedAgain(); !slices.Equal(counted, want) {
				t.Errorf("the metrics count %v, want %v", counted, want)
			}
		})
	}
}

func TestTheMetricsSayHowLongAgoTheRecordOfAGroupWasLastRead(t *testing.T) {
	t.Parallel()
	rig := newLateSidesRig(t, straight, func(admin *natsgo.Conn) {
		rolestoretest.Serve(t, admin, onListener(sidesSmall), onListener())
		putRest(t, admin, numbered(onService(), 7))
	})
	rig.loseKeys()
	for _, group := range []struct {
		key, side string
		number    int
	}{{bus.RoleGroupSmall, "listener", 1}, {bus.RoleGroupRest, "service", 7}} {
		labels := fmt.Sprintf("{group=%q,side=%q}", group.key, group.side)
		metrics := rig.metrics()
		if number := counterValue(t, metrics, "envoy_listener_role_group_number"+labels); number != int64(group.number) {
			t.Errorf("the metrics give the record of %s the number %d, want %d", group.key, number, group.number)
		}
		if age := counterValue(t, metrics, "envoy_listener_role_group_read_age_seconds"+labels); age < int64(roleKeyServes/time.Second) || age > 60 {
			t.Errorf("ten seconds after its last good read the record of %s is %d seconds old by the metrics", group.key, age)
		}
	}
}
