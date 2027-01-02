//go:build testhooks

package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/logging"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/rolemailbox/jsstore"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/roleservice"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/rolelease"
)

func (r *sidesRig) storedFor(t *testing.T, session string) []contracts.Envelope {
	t.Helper()
	stored, err := readStored(testwait.Context(t), r.harness.client, contracts.LegacyAgentSubject(session))
	if err != nil {
		t.Fatal(err)
	}
	items := make([]contracts.Envelope, len(stored))
	for i, message := range stored {
		if err := json.Unmarshal(message.Data, &items[i]); err != nil {
			t.Fatalf("decode the message at %d of %s: %v", message.Sequence, message.Subject, err)
		}
	}
	return items
}

func (r *sidesRig) keepAtListener(t *testing.T, key string) contracts.Envelope {
	t.Helper()
	item := passEnvelope(sidesRole, "agent", sidesOther, key, "a text that waits")
	if _, err := keepRoleMessage(*r.deps.delivery, sidesRole, item, bus.Keep{}); err != nil {
		t.Fatalf("keep a message for %s: %v", sidesRole, err)
	}
	return item
}

func TestTheListenerLeavesTheKeptMessagesOfARoleThatItDoesNotServe(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name  string
		group roles.Group
	}{{"service", onService()}, {"moving", movingFrom(roles.GroupListener)}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), onListener())
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			rig.register(t, sidesOther, "epoch-1", "INFRA")
			rig.takes(t, token, sidesHolder, sidesRole)
			rig.awaitHandoverIdle(t, sidesRole)
			claimed := rig.claimAtListener(t, sidesRole)
			rig.keepAtListener(t, "own-work-"+row.name)
			rig.serve(t, onListener(sidesSmall), row.group)
			wakes := len(sweptRoleWakes(t, rig.harness.client, sidesRole))

			rig.heartbeat(t, token, sidesHolder, "epoch-1")
			if after := rig.claimAtListener(t, sidesRole); after.Revision != claimed.Revision {
				t.Errorf("a heartbeat moved the old claim from revision %d to %d", claimed.Revision, after.Revision)
			}
			if failure, failed := rig.deps.registry.RenewalFailedWithin(sidesRole, sidesHolder, time.Hour); failed != (row.name == "moving") {
				t.Errorf("a heartbeat recorded a failed renewal of the old claim: %t (%+v)", failed, failure)
			}

			swept, logs := *rig.deps.delivery, &logtest.Buffer{}
			swept.logger = logging.NewWithWriter("test", logs)
			sweepOnce(testwait.Context(t), swept)
			if said := logs.String(); strings.Contains(said, "between the listener and the role service") || strings.Contains(said, "served by the role service, not by this listener") {
				t.Errorf("a sweep looked for the holder of a role that the listener does not serve:\n%s", said)
			}
			if handed := rig.storedFor(t, sidesHolder); len(handed) != 0 {
				t.Errorf("a sweep handed %+v to the holder of the old claim", handed)
			}
			if told := rig.storedFor(t, sidesOther); len(told) != 0 {
				t.Errorf("a sweep told the sender %+v before the hour ended", told)
			}
			if after := len(sweptRoleWakes(t, rig.harness.client, sidesRole)); after != wakes {
				t.Errorf("a sweep sent %d wakes for the role", after-wakes)
			}
			if after := rig.claimAtListener(t, sidesRole); after.Revision != claimed.Revision {
				t.Errorf("a sweep moved the old claim from revision %d to %d", claimed.Revision, after.Revision)
			}

			late := *rig.deps.delivery
			late.now = func() time.Time { return time.Now().Add(roleKeepWindow + time.Minute) }
			sweepOnce(testwait.Context(t), late)
			told := rig.storedFor(t, sidesOther)
			if row.name == "moving" {
				if len(told) != 0 {
					t.Errorf("at the end of its hour, in a move, the sender is told %+v, want no word", told)
				}
			} else if len(told) != 1 || !strings.Contains(told[0].PayloadSummary+told[0].Payload, "Nobody read this copy of the message in its hour.") ||
				strings.Contains(told[0].PayloadSummary+told[0].Payload, "no live session") {
				t.Errorf("at the end of its hour the sender is told %+v, want one letter that says that nobody read this copy", told)
			}
			if handed := rig.storedFor(t, sidesHolder); len(handed) != 0 {
				t.Errorf("the end of the hour handed %+v to the holder of the old claim", handed)
			}
		})
	}
}

func TestAnActThatIsHeldBetweenItsLookAndItsWriteWritesNothingOnceTheKeyIsLost(t *testing.T) {
	t.Parallel()
	start := func(t *testing.T) (*sidesRig, string) {
		rig := newSidesRig(t, onListener(sidesSmall), onListener())
		return rig, rig.register(t, sidesHolder, "epoch-1", "INFRA")
	}
	t.Run("a claim", func(t *testing.T) {
		t.Parallel()
		rig, token := start(t)
		rig.afterGuards(t, 1, rig.loseKeys)
		answer := rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole, "soft": true})
		requireTryAgain(t, answer, "the held claim", listenerwire.CodeRoleClaimNotWritten, "", "cannot read now who serves role")
		if claim := rig.claimAtListener(t, sidesRole); claim.HolderSessionID != "" {
			t.Errorf("the held claim wrote %+v", claim)
		}
	})
	t.Run("a send", func(t *testing.T) {
		t.Parallel()
		rig, token := start(t)
		rig.takes(t, token, sidesHolder, sidesRole)
		rig.afterGuards(t, 1, rig.loseKeys)
		answer := rig.publish(t, token, sidesHolder, sidesRole, "held-send")
		requireTryAgain(t, answer, "the held send", listenerwire.CodeNotSent, notSentPrefix, "cannot read now who serves role")
		if stored := rig.storedFor(t, sidesHolder); len(stored) != 0 {
			t.Errorf("the held send stored %+v", stored)
		}
	})
	t.Run("a sweep", func(t *testing.T) {
		t.Parallel()
		rig, token := start(t)
		rig.takes(t, token, sidesHolder, sidesRole)
		awaitKeptHandoversIdle(t, rig.deps.delivery, sidesRole)
		rig.keepAtListener(t, "held-sweep")
		rig.afterGuards(t, 2, rig.loseKeys)
		sweepOnce(testwait.Context(t), *rig.deps.delivery)
		if stored := rig.storedFor(t, sidesHolder); len(stored) != 0 {
			t.Errorf("the held sweep handed over %+v", stored)
		}
	})
}

func TestTheLossOfOneStoreOfTheGroupsStopsNoRole(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		lose func(t *testing.T, rig *sidesRig, bucket string)
	}{
		{"deleted", func(t *testing.T, rig *sidesRig, bucket string) {
			rolestoretest.Delete(t, rig.admin, "KV_"+bucket)
			testwait.Eventually(t, "the listener's metrics to say that the store is missing", func() bool {
				return strings.Contains(rig.metrics(), fmt.Sprintf(`envoy_listener_role_group_store{group=%q,store=%q,said="missing"} 1`, bus.RoleGroupRest, bucket))
			})
		}},
		{"spoiled", func(t *testing.T, rig *sidesRig, bucket string) {
			testwait.Until(t, "the service to leave the spoiled records until the listener has read them", func() (string, bool) {
				for _, key := range roleKeys {
					rolestoretest.Put(t, rig.admin, bucket, key, []byte("no record"))
					if err := rig.deps.sides.look(t.Context(), key); err != nil {
						return err.Error(), false
					}
				}
				metrics := rig.metrics()
				return metrics, strings.Contains(metrics, fmt.Sprintf(`envoy_listener_role_group_store{group=%q,store=%q,said="spoiled"} 1`, bus.RoleGroupRest, bucket))
			})
		}},
	} {
		for _, bucket := range []string{bus.RoleGroupsBucket, bus.RoleGroupsCopyBucket} {
			t.Run(row.name+" "+bucket, func(t *testing.T) {
				t.Parallel()
				rig := onlyService(t)
				token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
				epoch := rig.takes(t, token, sidesHolder, sidesRole)
				row.lose(t, rig, bucket)
				for _, key := range roleKeys {
					if err := rig.deps.sides.look(t.Context(), key); err != nil {
						t.Errorf("the read of %s with one store %s: %v", key, row.name, err)
					}
				}
				requireStatus(t, rig.call(t, http.MethodGet, token, "/v1/roles/"+sidesRole, ""), http.StatusOK, "a lookup")
				requireStatus(t, rig.publish(t, token, sidesHolder, sidesRole, "one-store"), http.StatusOK, "a send")
				if again := rig.takes(t, token, sidesHolder, sidesRole); again != epoch {
					t.Errorf("a claim got epoch %d, want %d", again, epoch)
				}
			})
		}
	}
}

func (r *sidesRig) metrics() string {
	recorder := httptest.NewRecorder()
	r.met.Handler().ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	return recorder.Body.String()
}

func TestTheLargestMessageThatIsNotCountedIsTakenByTheServiceWhichItselfRefusesOneByteMore(t *testing.T) {
	t.Parallel()
	const hubDefault = 1 << 20
	for _, row := range []struct {
		binds, unit, source string
		hub                 int64
	}{
		{"the stored message", "a", sidesHolder, hubDefault},
		{"the page that hands the copy out", `"`, "", hubDefault},
		{"the request", "a", sidesHolder, 8 * hubDefault},
	} {
		t.Run(row.binds, func(t *testing.T) {
			t.Parallel()
			rig := newSidesRigOn(t, fmt.Sprintf("max_payload: %d\n", row.hub), onListener(sidesSmall), onService())
			rig.private.stale = time.Hour
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			rig.takes(t, token, sidesHolder, sidesRole)
			service := rig.deps.sides.service
			send := func(key string, units int) *httptest.ResponseRecorder {
				t.Helper()
				return rig.claimRole(t, token, "/v1/messages/publish", map[string]any{
					"topic": contracts.RoleTopicPrefix + sidesRole, "source_session": row.source, "message": strings.Repeat(row.unit, units), "idempotency_key": key,
				})
			}
			calls := rig.watchActs(t)
			requireStatus(t, send("tiny", 1), http.StatusOK, "a small send")
			request, err := native.DecodeRoleSendRequest(testwait.Receive(t, "the small send", calls).Data)
			if err != nil {
				t.Fatal(err)
			}
			caller := *request.Authority.Delegated
			of := func(units int) native.RoleSendRequest {
				var item contracts.Envelope
				if err := json.Unmarshal(request.Envelope, &item); err != nil {
					t.Fatal(err)
				}
				item.Payload = strings.Repeat(row.unit, units)
				item.PayloadSummary = contracts.OneLineSummary(item.Payload)
				envelope, err := json.Marshal(item)
				if err != nil {
					t.Fatal(err)
				}
				large := request
				large.Envelope = envelope
				return large
			}
			fits, over := 0, 2*native.RoleServiceRequestMaxBytes
			for over-fits > 1 {
				if middle := (fits + over) / 2; service.tooLarge(caller, of(middle), rig.private.public) {
					over = middle
				} else {
					fits = middle
				}
			}
			counted := func(side roles.GroupSide) string {
				return strings.Join(metricSamples(rig.metrics(), fmt.Sprintf("%s{caller_kind=%q,side=%q}", roleSendsTooLargeMetric, native.RoleCallerSession, side)), "")
			}
			requireStatus(t, send("fits", fits), http.StatusOK, fmt.Sprintf("the largest message that is not counted, %d units,", fits))
			if said := counted(roles.GroupService); said != "" {
				t.Errorf("a message that the service takes is counted: %s", said)
			}
			rig.heard(t, calls)
			refused := send("over", over)
			requireStatus(t, refused, http.StatusRequestEntityTooLarge, fmt.Sprintf("%d units", over))
			goesOut := row.binds != "the request"
			if asked, own := len(rig.heard(t, calls)) == 1, strings.Contains(refused.Body.String(), "larger than the role service keeps"); asked != goesOut || own != goesOut {
				t.Errorf("%d units reached the service: %t, and its own refusal is the answer: %t, want both %t: %s", over, asked, own, goesOut, refused.Body)
			}
			if said := counted(roles.GroupService); !strings.HasSuffix(said, " 1") {
				t.Errorf("one message that the service refuses for its size is counted as %q", said)
			}

			rig.serve(t, onListener(sidesSmall), onListener())
			rig.takes(t, token, sidesHolder, sidesRole)
			send("fits", fits)
			if said := counted(roles.GroupListener); said != "" {
				t.Errorf("a message that the service would take is counted on the listener: %s", said)
			}
			send("over", over)
			if said := counted(roles.GroupListener); !strings.HasSuffix(said, " 1") {
				t.Errorf("one message that the service would refuse is counted on the listener as %q", said)
			}
			if fits*len(row.unit) < roleSendMeasuredFrom {
				t.Errorf("a message of %d bytes is too large for the service, and the listener measures only from %d", over, roleSendMeasuredFrom)
			}

			large := of(over)
			origin, err := native.RoleSendSubject(native.RoleCallerListener, service.identity, service.contextID)
			if err != nil {
				t.Fatal(err)
			}
			stored, err := roleservice.CopyOf(rolelease.Caller{Kind: rolelease.CallerSession, Principal: roleservice.PrincipalOf(caller.Scope), Session: caller.Session},
				roleservice.SendRequest{Role: large.Role, Project: large.Project, ID: large.PublicationID, Origin: origin, Mode: large.DeliveryMode, Envelope: large.Envelope, FromListener: true}, rig.private.public)
			if err != nil {
				t.Fatal(err)
			}
			large.Authority = service.authority(&caller)
			var binds []string
			for _, limit := range []struct {
				name  string
				bytes int64
				most  int64
			}{
				{"the stored message", int64(jsstore.CopyBytes(stored.Meta, stored.Body)), row.hub},
				{"the page that hands the copy out", int64(roleservice.PageBytes(stored)), row.hub},
				{"the request", int64(native.RoleSendRequestBytes(large)), native.RoleServiceRequestMaxBytes},
			} {
				if limit.bytes > limit.most {
					binds = append(binds, limit.name)
				}
			}
			if !slices.Equal(binds, []string{row.binds}) {
				t.Errorf("UNKNOWN: at %d units %v is over its limit, want %s alone", over, binds, row.binds)
			}
		})
	}
}

func TestASendThatIsTooLargeForTheServiceIsCountedOnBothSidesAndRefusedOnOne(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		side   roles.Group
		status int
	}{{onListener(), http.StatusOK}, {onService(), http.StatusRequestEntityTooLarge}} {
		t.Run(string(row.side.Side), func(t *testing.T) {
			t.Parallel()
			rig := newSidesRig(t, onListener(sidesSmall), row.side)
			token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
			rig.takes(t, token, sidesHolder, sidesRole)
			send := func(kind, field string, quotes int) *httptest.ResponseRecorder {
				fields := map[string]any{"topic": contracts.RoleTopicPrefix + sidesRole, "message": "a text", "idempotency_key": fmt.Sprintf("size-%s-%s-%d", kind, field, quotes)}
				fields[field] = strings.Repeat(`"`, quotes)
				if kind == native.RoleCallerSession {
					fields["source_session"] = sidesHolder
				}
				body, err := json.Marshal(fields)
				if err != nil {
					t.Fatal(err)
				}
				if kind == native.RoleCallerSession {
					return rig.call(t, http.MethodPost, token, "/v1/messages/publish", string(body))
				}
				return rig.callShared(t, http.MethodPost, "/v1/messages/publish", string(body))
			}
			for _, kind := range []string{native.RoleCallerSession, native.RoleCallerUnnamed} {
				counted := fmt.Sprintf(`%s{caller_kind=%q,side=%q} `, roleSendsTooLargeMetric, kind, row.side.Side)
				requireStatus(t, send(kind, "message", 200_000), http.StatusOK, "a send of "+kind+" that fits")
				if strings.Contains(rig.metrics(), counted) {
					t.Errorf("a send of %s that fits is counted as too large", kind)
				}
				requireStatus(t, send(kind, "message", 300_000), row.status, "a send of "+kind+" that the service cannot take")
				if !strings.Contains(rig.metrics(), counted+"1") {
					t.Errorf("a send of %s that the service cannot take is not counted once as %s1:\n%s", kind, counted, rig.metrics())
				}
			}
			for i, field := range []string{"in_reply_to", "supersedes"} {
				requireStatus(t, send(native.RoleCallerSession, field, 300_000), row.status, "a send whose "+field+" the service cannot take")
				if counted := fmt.Sprintf("%s{caller_kind=%q,side=%q} %d\n", roleSendsTooLargeMetric, native.RoleCallerSession, row.side.Side, i+2); !strings.Contains(rig.metrics(), counted) {
					t.Errorf("a send whose %s the service cannot take is not counted as %s", field, counted)
				}
			}
		})
	}
}
