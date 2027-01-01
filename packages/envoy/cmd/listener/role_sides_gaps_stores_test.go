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

	"github.com/cybermonklabs/legion/packages/envoy/clock/clocktest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/bus"
	"github.com/cybermonklabs/legion/packages/envoy/internal/contracts"
	"github.com/cybermonklabs/legion/packages/envoy/internal/id"
	"github.com/cybermonklabs/legion/packages/envoy/internal/metrics"
	"github.com/cybermonklabs/legion/packages/envoy/internal/roles"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/rolestore/rolestoretest"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testnats"
	"github.com/cybermonklabs/legion/packages/envoy/internal/testwait"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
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

func TestOneStoreThatFallsBackOrIsLostStopsNoRoleAndGetsNothingFromTheListener(t *testing.T) {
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
				began := time.Now()
				rig := newLateSidesRig(t, straight, func(admin *natsgo.Conn) {
					rolestoretest.Serve(t, admin, onListener(sidesSmall), onListener())
					rolestoretest.Serve(t, admin, onListener(sidesSmall), onService())
					if row.atStart {
						row.harm(t, admin, bucket)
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
						row.harm(t, rig.admin, bucket)
						for _, key := range roleKeys {
							rig.looksAgain(t, key)
						}
						return named()
					})
				}
				requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/roles/"+sidesRole, ""), http.StatusOK, "a lookup beside the harmed store")
				requireStatus(t, rig.publish(t, token, sidesHolder, sidesRole, id.New()), http.StatusOK, "a send beside the harmed store")
				if again := rig.takes(t, token, sidesHolder, sidesRole); again != epoch {
					t.Errorf("a claim beside the harmed store got epoch %d, want %d", again, epoch)
				}
				if tried := rig.triedAgain(); len(tried) != 0 {
					t.Errorf("calls heard \"try again\": %v", tried)
				}

				rig.stopService(t)
				if row.fault != "deleted" {
					row.harm(t, rig.admin, bucket)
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

func TestWhileTheReadsOfTheRecordsHangForAMinuteOnlyAStoreThatAnswersKeepsARoleGoing(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name    string
		buckets []string
	}{{"both stores", groupStores}, {groupStores[0], groupStores[:1]}, {groupStores[1], groupStores[1:]}} {
		for _, atStart := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s, from the listener's start: %t", row.name, atStart), func(t *testing.T) {
				t.Parallel()
				var hang func(bool)
				rig := newStillSidesRig(t, func(url string) string {
					url, hang = silent(t, url, row.buckets)
					return url
				}, func(admin *natsgo.Conn) { rolestoretest.Serve(t, admin, onListener(sidesSmall), onService()) })
				began := time.Now()
				clk := clocktest.New(began)
				step := func() {
					rig.timePasses(clk)
					clk.AwaitArmed(t, "the listener to note each look that has ended, and to wait again", len(roleKeys))
				}
				storesAreNamed := func(when string) {
					t.Helper()
					named := func(bucket string) bool {
						said := map[bool]string{true: "unread", false: "good"}[slices.Contains(row.buckets, bucket)]
						return rig.storeSays(bus.RoleGroupSmall, bucket, said) && rig.storeSays(bus.RoleGroupRest, bucket, said)
					}
					for range 8 {
						if named(groupStores[0]) && named(groupStores[1]) {
							return
						}
						step()
					}
					t.Errorf("%s the metrics do not say for both groups that %v give no answer, and no other store:\n%s", when, row.buckets, strings.Join(metricSamples(rig.metrics(), "envoy_listener_role_group_store{"), "\n"))
				}
				start := func() { rig.followSidesOn(t, clk) }
				hang(atStart)
				if atStart {
					rig.whileTimePasses(clk, start)
					storesAreNamed("after the start")
				} else {
					start()
				}
				token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
				rig.startService(t)
				epoch := rig.claimsDirectly(t, sidesHolder, sidesRole)
				hang(true)
				written := func() [2]string {
					return [2]string{lastOf(t, rig.admin, "KV_"+groupStores[0]), lastOf(t, rig.admin, "KV_"+groupStores[1])}
				}
				before, lookup := written(), func() *httptest.ResponseRecorder {
					return rig.call(t, http.MethodGet, token, "/v1/roles/"+sidesRole, "")
				}
				for since := clk.Now(); clk.Now().Sub(since) < time.Minute; step() {
					when := fmt.Sprintf("a lookup %s after the clock began", clk.Now().Sub(began))
					if len(row.buckets) == 1 || !atStart && clk.Now().Sub(began) < roleKeyServes {
						requireStatus(t, lookup(), http.StatusOK, when)
					} else {
						requireTryAgain(t, lookup(), when, listenerwire.CodeBusUnanswered, "", "cannot read now who serves role")
					}
				}
				storesAreNamed("after the minute")
				if len(row.buckets) == 1 {
					requireStatus(t, rig.publish(t, token, sidesHolder, sidesRole, id.New()), http.StatusOK, "a send after the minute")
					if again := rig.takes(t, token, sidesHolder, sidesRole); again != epoch {
						t.Errorf("a claim after the minute got epoch %d, want %d", again, epoch)
					}
					if tried := rig.triedAgain(); len(tried) != 0 {
						t.Errorf("calls heard \"try again\": %v", tried)
					}
				} else {
					for act, answer := range eachRoleAct(t, rig, token) {
						requireStatus(t, answer, http.StatusServiceUnavailable, act+" after the minute")
					}
					requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/roles/"+sidesSmall, ""), http.StatusServiceUnavailable, "a lookup of a role of the listener after the minute")
				}
				hang(false)
				testwait.Until(t, "the listener to follow the stores that answer again", func() (string, bool) {
					rig.timePasses(clk)
					answer := lookup()
					return answer.Body.String(), answer.Code == http.StatusOK && strings.Contains(answer.Body.String(), fmt.Sprintf(`"holder_epoch":%d`, epoch))
				})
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
			staysAway := func(when string, side roles.GroupSide, last uint64) {
				t.Helper()
				rig.looksAgain(t, bus.RoleGroupRest)
				sideIs(when, side, last)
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
			staysAway("with an older record in both stores", roles.GroupService, 10)

			noted := numbered(onListener(), 5)
			row.note(&noted, time.Now().Truncate(time.Millisecond))
			putRest(t, rig.admin, noted)
			staysAway("with "+row.name+" under a lower number", roles.GroupMoving, 0)
			before := rig.harness.client.Connection()
			before.Close()
			testwait.Eventually(t, "the listener to have another connection", func() bool {
				now := rig.harness.client.Connection()
				return now != before && now.IsConnected()
			})
			rig.deps.known = openKnownSessionsOn(t, rig.harness.client.Connection(), time.Now)
			rig.deps.delivery.known = rig.deps.known
			staysAway("on the next connection", roles.GroupMoving, 0)

			back := noted
			back.Number = 11
			putRest(t, rig.admin, back)
			rig.looksAgain(t, bus.RoleGroupRest)
			sideIs("with "+row.name+" under a higher number", roles.GroupListener, 11)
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
			stopped := 1
			if row.cause == roleMoves || row.cause == roleServiceMutes {
				stopped = 0
			}
			if got := counterValue(t, rig.metrics(), fmt.Sprintf("envoy_listener_role_group_stopped{group=%q}", bus.RoleGroupRest)); got != int64(stopped) {
				t.Errorf("the metrics say %d for a group that is stopped, want %d", got, stopped)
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
