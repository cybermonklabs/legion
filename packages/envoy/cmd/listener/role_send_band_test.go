package main

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/google/uuid"
	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire/native"
)

const (
	bandRoutePrincipal = "system:serviceaccount:dispatch:band-route"
	bandRouteSender    = "ses_band_route_sender"
	bandRouteHolder    = "ses_band_route_holder"
	bandRouteTarget    = "ses_band_route_target"
	bandRouteCounter   = "test_role_send_too_large"
)

type bandRoute struct {
	rig  *senderLimitRig
	path string
}

func newBandRoute(t *testing.T, path string) bandRoute {
	t.Helper()
	rig := newSenderLimitRig(t, bus.WithMaxPayloadCap(copyEndCap))
	useDispatchPrincipal(rig.deps, bandRoutePrincipal)
	rig.live(t, bandRouteSender, nil)
	rig.deps.delivery.roleSendTooLarge = rig.harness.metrics.NewCounter(bandRouteCounter, "test")
	return bandRoute{rig: rig, path: path}
}

func (r bandRoute) send(t *testing.T, fields map[string]any) limitedAnswer {
	t.Helper()
	body, err := json.Marshal(fields)
	if err != nil {
		t.Fatal(err)
	}
	request := postJSON(r.path, string(body))
	if fields["source"] == "dispatch" {
		request = request.WithContext(withVerifiedPrincipal(request.Context(), bandRoutePrincipal))
	}
	return serveLimited(t, r.rig.mux, r.rig.harness.logs.String, request)
}

func (r bandRoute) stored(t *testing.T, subject string) []storedEnvelope {
	t.Helper()
	return storedEnvelopes(t, r.rig.harness.client, subject)
}

func (r bandRoute) counted(t *testing.T, reason string) int64 {
	t.Helper()
	route := strings.TrimPrefix(r.path, "/v1/messages/")
	return max(0, counterValue(t, metricsBody(t, r.rig.harness), bandRouteCounter+`{route="`+route+`",reason="`+reason+`"}`))
}

func (r bandRoute) overhead(t *testing.T, subject, text string) (int, int, int) {
	t.Helper()
	raw, err := r.rig.harness.client.LastStoredMessage(testwait.Context(t), subject)
	if err != nil {
		t.Fatalf("read the calibration on %s: %v", subject, err)
	}
	stored, err := r.rig.harness.client.JS().GetMsg(bus.Stream, raw.Sequence)
	if err != nil {
		t.Fatal(err)
	}
	origin := stored.Header.Get(native.HeaderOriginSubject)
	if origin == "" {
		t.Fatalf("UNKNOWN: the calibration on %s carries no origin header", subject)
	}
	originBytes := storedBytes(natsgo.Header{native.HeaderOriginSubject: {origin}}, nil) - storedBytes(natsgo.Header{}, nil)
	return storedBytes(stored.Header, stored.Data) - len(text), originBytes, storedBytes(stored.Header, nil)
}

func bandMessage(n int) string { return strings.Repeat("m", n) }

func requireBandAnswer(t *testing.T, what string, answer limitedAnswer, status int, names string) {
	t.Helper()
	if answer.status != status {
		t.Fatalf("%s: status %d %.400s, want %d", what, answer.status, answer.raw, status)
	}
	if status == http.StatusRequestEntityTooLarge {
		if answer.retryAfter != "" || answer.line["outcome"] != "too_large" {
			t.Fatalf("%s: Retry-After %q and record outcome %v, want none and too_large", what, answer.retryAfter, answer.line["outcome"])
		}
		if names != "" != strings.Contains(answer.raw, native.HeaderOriginSubject) {
			t.Fatalf("%s: the 413 reads %.400s; naming the origin header is %t, want %t", what, answer.raw, !(names != ""), names != "")
		}
	}
}

// TestARouteAnswersARoleMessageTheOriginHeaderPushesPastTheMaxWith413 holds the routes' admission at
// the band's boundary: the publish route's keep and the send route's
// role keep for a role with no live holder, and the publish route's forward to a live holder, each
// take a message whose store with the origin header is exactly the max, answer its repeat as a
// duplicate (with the original's event id where the caller may read the stored copy, so not to
// Dispatch's send), and answer one byte past it with a 413 that names the origin
// header, store nothing and count it under origin_too_large. The
// forward's rows use a role name long enough that the forward's headers, the origin header among
// them, outgrow the relay frame's header room (bus.RelayFrameTooLarge: 264 bytes and the subject),
// so a forward whose store is exactly the max also fits its relay frame. Under a short role name the
// relay frame refuses a message one byte past the max with or without its origin header, so that
// 413 names the relay frame, with the size reason. A message past the max without the origin header
// answers 413 with the size reason, and the send route's direct message, which carries no origin
// header, has no band. A forward to a holder the caller is not shown keeps the origin-header reason
// and names no holder.
func TestARouteAnswersARoleMessageTheOriginHeaderPushesPastTheMaxWith413(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, path, role string
		live, send       bool
	}{
		{name: "the publish route's keep", path: publishRoute, role: "band-route-keep"},
		{name: "the publish route's forward", path: publishRoute, role: "band-route-" + strings.Repeat("r", 180), live: true},
		{name: "the send route's role keep", path: sendRoute, role: "band-route-send", send: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			route := newBandRoute(t, row.path)
			holdKeptDrain(t, route.rig.deps.delivery, row.role)
			topic := contracts.RoleTopicPrefix + row.role
			subject := bus.KeptRoleSubject(row.role)
			if row.send {
				subject = bus.KeptRoleForSubject(2*time.Hour, row.role)
			}
			if row.live {
				claimRole(t, route.rig.deps, bandRouteHolder, row.role)
				subject = contracts.LegacyAgentSubject(bandRouteHolder)
			}
			if row.send {
				route.rig.live(t, bandRouteTarget, nil)
			}
			fields := func(text, key string) map[string]any {
				f := map[string]any{"message": text, "idempotency_key": key}
				if row.send {
					f["target_session"], f["role"], f["source"], f["keep_for"] = bandRouteTarget, row.role, "dispatch", "2h"
				} else {
					f["topic"], f["source"], f["source_session"] = topic, "agent", bandRouteSender
				}
				return f
			}
			want := http.StatusAccepted
			if row.live {
				want = http.StatusOK
			}
			calibration := bandMessage(300)
			requireBandAnswer(t, "the calibration", route.send(t, fields(calibration, uuid.NewString())), want, "")
			overhead, originBytes, headerBytes := route.overhead(t, subject, calibration)
			if relay := bus.RelayFrameHeaderBytes(subject); row.live && relay >= headerBytes {
				t.Fatalf("UNKNOWN: the forward's headers take %d bytes, within the relay frame's header room of %d, so the relay frame refuses a forward whose store is the max", headerBytes, relay)
			}
			atMax := bandMessage(copyEndCap - overhead)
			before := len(route.stored(t, subject))

			atMaxKey := uuid.NewString()
			first := route.send(t, fields(atMax, atMaxKey))
			requireBandAnswer(t, "the message whose store is exactly the max", first, want, "")
			stored := route.stored(t, subject)
			if len(stored) != before+1 || stored[len(stored)-1].item.Payload != atMax {
				t.Fatalf("the message at the max stored %d copies on %s, want it once, whole", len(stored)-before, subject)
			}
			repeat := route.send(t, fields(atMax, atMaxKey))
			requireBandAnswer(t, "the repeat of the message at the max", repeat, want, "")
			sameEvent := repeat.EventID == first.EventID || row.send
			if !sameEvent || !repeat.Duplicate || len(route.stored(t, subject)) != before+1 {
				t.Fatalf("the repeat answered event %s, duplicate %t, and %s holds %d new copies; want event %s, duplicate, and one copy", repeat.EventID, repeat.Duplicate, subject, len(route.stored(t, subject))-before, first.EventID)
			}

			bandKey := uuid.NewString()
			band := fields(bandMessage(copyEndCap-overhead+1), bandKey)
			for _, what := range []string{"the message one byte past the max with its origin header", "its repeat"} {
				requireBandAnswer(t, what, route.send(t, band), http.StatusRequestEntityTooLarge, native.HeaderOriginSubject)
			}
			if got := len(route.stored(t, subject)); got != before+1 {
				t.Fatalf("the refused message stored %d copies on %s, want none", got-before-1, subject)
			}
			if got := route.counted(t, "origin_too_large"); got != 2 {
				t.Fatalf("the route counted %d refusals under origin_too_large, want 2; metrics:\n%s", got, metricsBody(t, route.rig.harness))
			}
			smaller := route.send(t, fields(bandMessage(64), bandKey))
			requireBandAnswer(t, "a smaller retry under the refused message's key", smaller, want, "")
			if stored := route.stored(t, subject); len(stored) != before+2 || stored[len(stored)-1].item.EventID != smaller.EventID {
				t.Fatalf("the smaller retry stored %v on %s, want it as a new message, event %s", eventsOf(stored[before:]), subject, smaller.EventID)
			}

			past := fields(bandMessage(copyEndCap-(overhead-originBytes)+1), uuid.NewString())
			requireBandAnswer(t, "the message past the max without its origin header", route.send(t, past), http.StatusRequestEntityTooLarge, "")
			if got := route.counted(t, "too_large"); got != 1 {
				t.Fatalf("the route counted %d refusals under too_large, want 1", got)
			}
			if notices := route.stored(t, bus.KeptExpiredSubjectPrefix+">"); len(notices) != 0 {
				t.Fatalf("the expiry lane holds %d notices of refused messages, want none", len(notices))
			}
		})
	}
	t.Run("the publish route's forward under a short role name", func(t *testing.T) {
		t.Parallel()
		const role = "band-route-short"
		route := newBandRoute(t, publishRoute)
		holdKeptDrain(t, route.rig.deps.delivery, role)
		claimRole(t, route.rig.deps, bandRouteHolder, role)
		holder := contracts.LegacyAgentSubject(bandRouteHolder)
		fields := func(text string) map[string]any {
			return map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": bandRouteSender, "message": text, "idempotency_key": uuid.NewString()}
		}
		calibration := bandMessage(300)
		requireBandAnswer(t, "the calibration", route.send(t, fields(calibration)), http.StatusOK, "")
		overhead, _, headerBytes := route.overhead(t, holder, calibration)
		if relay := bus.RelayFrameHeaderBytes(holder); relay < headerBytes {
			t.Fatalf("UNKNOWN: the forward's headers take %d bytes, past the relay frame's header room of %d", headerBytes, relay)
		}
		before := len(route.stored(t, holder))
		band := fields(bandMessage(copyEndCap - overhead + 1))
		answer := route.send(t, band)
		requireBandAnswer(t, "the message one byte past the max with its origin header, whose relay frame is past it too", answer, http.StatusRequestEntityTooLarge, "")
		if !strings.Contains(answer.raw, "which reaches a session in a relay frame") {
			t.Fatalf("the 413 reads %.400s, want the relay frame's answer, the bound the message is past without its origin header", answer.raw)
		}
		if got := len(route.stored(t, holder)); got != before {
			t.Fatalf("the refused message stored %d copies on %s, want none", got-before, holder)
		}
		if origin, size := route.counted(t, "origin_too_large"), route.counted(t, "too_large"); origin != 0 || size != 1 {
			t.Fatalf("the route counted %d refusals under origin_too_large and %d under too_large, want 0 and 1", origin, size)
		}
	})
	t.Run("the send route's direct message", func(t *testing.T) {
		t.Parallel()
		route := newBandRoute(t, sendRoute)
		route.rig.live(t, bandRouteTarget, nil)
		agent := contracts.LegacyAgentSubject(bandRouteTarget)
		fields := func(text string) map[string]any {
			return map[string]any{"target_session": bandRouteTarget, "source": "agent", "source_session": bandRouteSender, "message": text, "idempotency_key": uuid.NewString()}
		}
		calibration := bandMessage(300)
		requireBandAnswer(t, "the calibration", route.send(t, fields(calibration)), http.StatusOK, "")
		raw, err := route.rig.harness.client.LastStoredMessage(testwait.Context(t), agent)
		if err != nil {
			t.Fatal(err)
		}
		stored, err := route.rig.harness.client.JS().GetMsg(bus.Stream, raw.Sequence)
		if err != nil {
			t.Fatal(err)
		}
		if stored.Header.Get(native.HeaderOriginSubject) != "" {
			t.Fatalf("UNKNOWN: the direct message carries an origin header %v", stored.Header)
		}
		overhead := storedBytes(stored.Header, stored.Data) - len(calibration)
		requireBandAnswer(t, "the direct message one byte past the max", route.send(t, fields(bandMessage(copyEndCap-overhead+1))), http.StatusRequestEntityTooLarge, "")
		if got := route.counted(t, "too_large") + route.counted(t, "origin_too_large"); got != 0 {
			t.Fatalf("the route counted %d role refusals for a direct message, want none", got)
		}
	})
	t.Run("the publish route's forward to a holder its caller is not shown", func(t *testing.T) {
		t.Parallel()
		url := testnats.URL(t)
		client := setupPublishTestClientOn(t, url, bus.WithMaxPayloadCap(copyEndCap), bus.WithReplicas(1))
		rig := newEdgeRigServingOn(t, []string{"PRIV"}, newRelayRigUnownedOnAs(t, client, url, relayPauseFirst, relayPauseMax, nil))
		const sender, hidden, shown = "ses_band_edge_sender", "ses_band_edge_hidden", "ses_band_edge_shown"
		token := rig.namedToken(sender, "PRIV")
		requireStatus(t, rig.subscribe(t, token, sender), http.StatusOK, "the sender's registration")
		for _, holder := range []struct{ id, project string }{{hidden, "PUB"}, {shown, "PRIV"}} {
			role := "PRIV.band-" + strings.Repeat("r", 180) + "-" + strings.ToLower(holder.project)
			rig.placeElsewhere(t, holder.id, holder.project)
			if _, _, err := rig.deps.registry.SetRole(holder.id, "shared-listener", role, false); err != nil {
				t.Fatalf("claim %s for %s: %v", role, holder.id, err)
			}
			publish := func(text string) *httptest.ResponseRecorder {
				body, err := json.Marshal(map[string]any{"topic": contracts.RoleTopicPrefix + role, "source": "agent", "source_session": sender, "message": text, "idempotency_key": uuid.NewString()})
				if err != nil {
					t.Fatal(err)
				}
				return rig.call(t, http.MethodPost, token, publishRoute, string(body))
			}
			calibration := bandMessage(300)
			requireStatus(t, publish(calibration), http.StatusOK, "the calibration to "+holder.id)
			raw, err := client.LastStoredMessage(testwait.Context(t), contracts.LegacyAgentSubject(holder.id))
			if err != nil {
				t.Fatal(err)
			}
			stored, err := client.JS().GetMsg(bus.Stream, raw.Sequence)
			if err != nil {
				t.Fatal(err)
			}
			answer := publish(bandMessage(copyEndCap - (storedBytes(stored.Header, stored.Data) - len(calibration)) + 1))
			body := answer.Body.String()
			if answer.Code != http.StatusRequestEntityTooLarge || !strings.Contains(body, native.HeaderOriginSubject) || strings.Contains(body, hidden) {
				t.Fatalf("the forward to %s one byte past the max answered %d %.400s, want 413 naming %s and never holder %s", holder.id, answer.Code, body, native.HeaderOriginSubject, hidden)
			}
		}
	})
}

func holdKeptDrain(t *testing.T, cfg *listenerDeliveryHandlerConfig, role string) {
	t.Helper()
	release, held := cfg.roleKeepDrains.hold(testwait.Context(t), role)
	if !held {
		t.Fatalf("take role %s's drain guard", role)
	}
	t.Cleanup(release)
}
