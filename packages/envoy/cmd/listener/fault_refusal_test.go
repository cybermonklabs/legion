package main

import (
	"encoding/base64"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
)

// The build tags of the load harness: harnessRefusalTag the refusal build's (fault_refusal.go),
// harnessFaultTag the count_at_send fault's (fault_count_at_send.go).
const (
	harnessRefusalTag = "envoyharnessrefusal"
	harnessFaultTag   = "envoyharnessfault"
)

// Each refusal fault of the load harness is in the build with the tag envoyharnessrefusal and in no
// other, the count_at_send fault's build with the tag envoyharnessfault among them: on a listener
// process of the refusal build, a registration that names the cause in Envoy-Harness-Fault is
// refused with that cause at its site and counted once under it, and on a process of the fault
// build or the normal build the same registration is answered as it would be without the header,
// counting nothing under the cause. Each request is shaped so that the other builds' answer is
// another refusal, or a registration, never the cause's. The three listeners share one NATS server
// and run at once, so each build registers session ids of its own: two listeners registering one
// session at once would race over its known-session record and refuse it as answer_unrecorded.
func TestEachHarnessRefusalFaultIsPlantedOnlyInTheRefusalBuild(t *testing.T) {
	t.Parallel()
	part := func(s string) string { return base64.RawURLEncoding.EncodeToString([]byte(s)) }
	identityToken := part(`{"alg":"RS256","typ":"JWT"}`) + "." + part(`{"iss":"https://issuer.example","sub":"fault"}`) + "." + part("signature")
	portBody := func(sessionID string) string { return `{"session_id":"` + sessionID + `","port":1}` }
	unaskedBody := func(sessionID string) string {
		return `{"session_id":"` + sessionID + `","self_subscribed":true,"topics":[]}`
	}
	rows := []struct {
		cause         registrationRefusal
		body          func(sessionID string) string
		authorization string
		// faultStatus and faultText are the refusal build's answer; normalStatus every other build's.
		faultStatus  int
		faultText    string
		normalStatus int
	}{
		{refusedTokensOpening, portBody, "DPoP fault-token", http.StatusServiceUnavailable, "service starting", http.StatusUnauthorized},
		{refusedCallerAddressMissing, portBody, "Bearer " + listenerTestToken, http.StatusBadRequest, forwardedForHeader, http.StatusBadRequest},
		{refusedIdentityToken, portBody, "Bearer " + identityToken, http.StatusUnauthorized, "unauthorized", http.StatusUnauthorized},
		{refusedEdgeReleaseFailed, unaskedBody, "Bearer " + listenerTestToken, http.StatusServiceUnavailable, edgeReleaseFailedPrefix, http.StatusConflict},
		{refusedConsumerError, unaskedBody, "Bearer " + listenerTestToken, http.StatusServiceUnavailable, `"reason":"consumer_error"`, http.StatusConflict},
		{refusedConsumerLimit, unaskedBody, "Bearer " + listenerTestToken, http.StatusServiceUnavailable, `"reason":"consumer_limit"`, http.StatusConflict},
		{refusedInterestPlanConflict, unaskedBody, "Bearer " + listenerTestToken, http.StatusServiceUnavailable, "", http.StatusConflict},
		{refusedAnswerUnrecorded, func(sessionID string) string { return consumerRegistration(sessionID, "epoch-1") }, "Bearer " + listenerTestToken,
			http.StatusServiceUnavailable, "", http.StatusOK},
	}
	uri := testnats.URL(t)
	for _, build := range []struct {
		name string
		// session ends the session id of each of the build's registrations, unique to the build.
		session string
		tags    []string
	}{{"refusal build", "refusal", []string{harnessRefusalTag}}, {"fault build", "fault", []string{harnessFaultTag}}, {"normal build", "normal", nil}} {
		t.Run(build.name, func(t *testing.T) {
			t.Parallel()
			faulty := slices.Contains(build.tags, harnessRefusalTag)
			binary := listenertest.Binary(t, listenertest.Build{Tags: build.tags})
			listener := startListenerProcess(t, binary, uri, "fault-refusals-"+strings.ReplaceAll(build.name, " ", "-"))
			listener.waitHealthy(t)
			origin, metricsOf := listenerOrigin(listener.port), processMetrics(listener.port)
			for _, row := range rows {
				sessionID := "ses_fault_" + string(row.cause) + "_" + build.session
				before := refusalCounts(t, metricsOf(t))
				status, body := postRegistration(t, origin, http.MethodPost, row.body(sessionID), func(r *http.Request) {
					r.Header.Set("Authorization", row.authorization)
					r.Header.Set(faultRefusalHeader, string(row.cause))
				})
				after := refusalCounts(t, metricsOf(t))
				grew := after[row.cause] - before[row.cause]
				var total int64
				for cause, count := range after {
					total += count - before[cause]
				}
				switch {
				case faulty && (status != row.faultStatus || !strings.Contains(body, row.faultText) || grew != 1 || total != 1):
					t.Errorf("%s: the %s answered %d %s and counted %d under its cause, %d in all; want %d holding %q, counted once",
						row.cause, build.name, status, body, grew, total, row.faultStatus, row.faultText)
				case !faulty && (status != row.normalStatus || grew != 0):
					t.Errorf("%s: the %s answered %d %s and counted %d under the cause; want %d and none",
						row.cause, build.name, status, body, grew, row.normalStatus)
				}
			}
		})
	}
}

// A listener built with envoyharnessrefusal alone carries the refusal faults and no count_at_send
// fault: a copy a relay sends counts sent and nothing received, and only its receipt counts
// received. The same test runs under each of the four tag sets (`go test -run
// '^TestTheRefusalBuildCountsEachFrameAtItsReceipt$' ./cmd/listener/` with no tags, with `-tags
// envoyharnessfault`, with `-tags envoyharnessrefusal` and with both, the build of
// runs/controls/counters-count-at-send.yaml) and holds that the refusal faults are planted exactly
// under their own tag, and that only the count_at_send fault's tag counts a frame received at its
// send: the refusal build alone counts it at its receipt, whatever fault_count_at_send.go says.
func TestTheRefusalBuildCountsEachFrameAtItsReceipt(t *testing.T) {
	t.Parallel()
	r := httptest.NewRequest(http.MethodPost, "/v1/interests/subscribe", nil)
	r.Header.Set(faultRefusalHeader, string(refusedConsumerError))
	if planted := faultRefusalConsumerError(r, "ses_refusal_build") != nil; planted != refusalTagBuilt {
		t.Fatalf("the refusal faults are planted: %t, in a build with the tag %s: %t", planted, harnessRefusalTag, refusalTagBuilt)
	}
	met := metrics.New()
	o := newDeliveryOutcomes(met)
	o.sent(false)
	wantAtSend := 0.0
	if faultCountAtSendEnabled && !refusalAloneBuilt {
		wantAtSend = 1
	}
	if got := seriesValue(t, met, outcomeSeries(outcomeReceived)); got != wantAtSend {
		t.Errorf("%s = %g after one copy sent and no receipt, want %g (refusal build: %t, count_at_send build: %t)",
			outcomeSeries(outcomeReceived), got, wantAtSend, refusalTagBuilt, faultCountAtSendEnabled)
	}
	o.received(false)
	if got := seriesValue(t, met, outcomeSeries(outcomeReceived)); got != wantAtSend+1 {
		t.Errorf("%s = %g after its receipt, want %g (refusal build: %t, count_at_send build: %t)",
			outcomeSeries(outcomeReceived), got, wantAtSend+1, refusalTagBuilt, faultCountAtSendEnabled)
	}
}
