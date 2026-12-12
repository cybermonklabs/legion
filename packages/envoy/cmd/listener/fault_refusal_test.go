package main

import (
	"encoding/base64"
	"net/http"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/listenertest"
	"github.com/sjawhar/envoy/internal/testnats"
)

// harnessFaultTag is the build tag of the load harness's fault build (fault_refusal.go).
const harnessFaultTag = "envoyharnessfault"

// Each refusal fault of the load harness is in the build with the tag envoyharnessfault and in no
// other: on a listener process of the fault build, a registration that names the cause in
// Envoy-Harness-Fault is refused with that cause at its site and counted once under it, and on a
// process of the normal build the same registration is answered as it would be without the header,
// counting nothing under the cause. Each request is shaped so that the normal build's answer is
// another refusal, or a registration, never the cause's.
func TestEachHarnessRefusalFaultIsPlantedOnlyInTheFaultBuild(t *testing.T) {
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
		// faultStatus and faultText are the fault build's answer; normalStatus the normal build's.
		faultStatus  int
		faultText    string
		normalStatus int
	}{
		{refusedTokensOpening, portBody, "DPoP fault-token", http.StatusServiceUnavailable, "service starting", http.StatusUnauthorized},
		{refusedCallerAddressMissing, portBody, "Bearer " + listenerTestToken, http.StatusBadRequest, edgeForwardedFor, http.StatusBadRequest},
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
		tags []string
	}{{"fault build", []string{harnessFaultTag}}, {"normal build", nil}} {
		t.Run(build.name, func(t *testing.T) {
			t.Parallel()
			faulty := len(build.tags) > 0
			binary := listenertest.Binary(t, listenertest.Build{Tags: build.tags})
			listener := startListenerProcess(t, binary, uri, "fault-refusals-"+strings.ReplaceAll(build.name, " ", "-"))
			listener.waitHealthy(t)
			origin, metricsOf := listenerOrigin(listener.port), processMetrics(listener.port)
			for _, row := range rows {
				sessionID := "ses_fault_" + string(row.cause) + "_" + map[bool]string{true: "fault", false: "normal"}[faulty]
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
					t.Errorf("%s: the fault build answered %d %s and counted %d under its cause, %d in all; want %d holding %q, counted once",
						row.cause, status, body, grew, total, row.faultStatus, row.faultText)
				case !faulty && (status != row.normalStatus || grew != 0):
					t.Errorf("%s: the normal build answered %d %s and counted %d under the cause; want %d and none",
						row.cause, status, body, grew, row.normalStatus)
				}
			}
		})
	}
}
