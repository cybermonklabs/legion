package api

import (
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/dispatch/podview"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/logtest"
)

func TestPodSeriesFailureKeepsItsCanaryOutOfBothVersionsAndTheServerLog(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	failure := errors.New(canary)
	reader := &fakePodReader{bindings: map[string]podview.Binding{"pod": {Pod: "example-pod-a"}}, err: failure}
	if _, err := reader.Read(t.Context(), nil); err == nil || !strings.Contains(err.Error(), canary) {
		t.Fatal("the telemetry reader's failure does not carry the canary")
	}
	logs := new(logtest.Recorder)
	database := storetest.Open(t)
	mux := http.NewServeMux()
	served := register(mux, t.Context(), Deps{Store: database, Identity: headerIdentity(database),
		AgentTokens: sharedAgentTokens(t, "agent-token"), Envoy: envoy.New(podsListener(t)), PodView: reader,
		Logger: slog.New(logs)})
	t.Cleanup(func() { waitBackgroundOf(t, served) })
	for _, version := range []string{"v1", "v2"} {
		before := len(logs.Records())
		path := "/api/" + version + "/agents/pods"
		response := dispatchRequest(t, mux, http.MethodGet, path+"?id=pod", nil, "alice")
		code, message := refusalOf(t, response)
		if response.Code != http.StatusServiceUnavailable || code != "POD_VIEW_UNAVAILABLE" ||
			message != "the pods' series could not be read from Cloud Monitoring" || strings.Contains(response.Body.String(), canary) {
			t.Fatalf("GET %s = %d %s, want the safe telemetry refusal", path, response.Code, response.Body)
		}
		requireOwnConversionLog(t, logs.Records()[before:], canary, "dispatch: cannot read the bound pods' series", code, http.StatusServiceUnavailable, "GET "+path)
	}
}

func TestBrokerVerificationFailureKeepsItsCanaryOutOfBothVersionsAndTheServerLog(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	failure := fmt.Errorf("broker client: %s: %w", canary, ciphertoken.ErrBrokerUnreachable)
	if !strings.Contains(failure.Error(), canary) {
		t.Fatal("the verification failure does not carry the canary")
	}
	for _, version := range []apiVersion{apiV1, apiV2} {
		logs := new(logtest.Recorder)
		served := &server{deps: Deps{Logger: slog.New(logs)}}
		request := httptest.NewRequest(http.MethodGet, "/api/broker-probe", nil)
		response := httptest.NewRecorder()
		withMount(&mount{version: version, name: "GET /api/broker-probe"}, func(w http.ResponseWriter, r *http.Request) {
			served.writeHandlerError(w, r, served.verifyRefusal(r, failure))
		})(response, request)
		code, message := refusalOf(t, response)
		if response.Code != http.StatusServiceUnavailable || code != "BROKER_UNAVAILABLE" ||
			message != "the secrets broker cannot be reached; try again in a minute" || strings.Contains(response.Body.String(), canary) {
			t.Fatalf("v%d broker verification refusal = %d %s, want the safe 503", version, response.Code, response.Body)
		}
		requireOwnConversionLog(t, logs.Records(), canary, "dispatch: the secrets broker could not be reached to check an access token", code, http.StatusServiceUnavailable, "GET /api/broker-probe")
	}
}

func TestSocketBrokerCheckKeepsItsCanaryOutOfTheAnswerAndTheServerLog(t *testing.T) {
	t.Parallel()
	canary := plantedCanary()
	failure := fmt.Errorf("broker client: %s: %w", canary, ciphertoken.ErrBrokerUnreachable)
	if !strings.Contains(failure.Error(), canary) {
		t.Fatal("the socket check's failure does not carry the canary")
	}
	logs := new(logtest.Recorder)
	served := &server{deps: Deps{Logger: slog.New(logs)}}
	request := httptest.NewRequest(http.MethodGet, liveSocketPattern, nil)
	response := httptest.NewRecorder()
	served.writeAuthenticationError(response, request, served.socketCheckRefusal(request, failure))
	code, message := refusalOf(t, response)
	if response.Code != http.StatusServiceUnavailable || code != "BROKER_UNAVAILABLE" ||
		message != "the secrets broker cannot be reached; try again in a minute" || strings.Contains(response.Body.String(), canary) {
		t.Fatalf("socket check refusal = %d %s, want the safe 503", response.Code, response.Body)
	}
	requireOwnConversionLog(t, logs.Records(), canary, "dispatch: the secrets broker could not be reached to check an access token", code, http.StatusServiceUnavailable, "")
}
