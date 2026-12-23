package api

// broker_fixed_messages_test.go holds the messages /api/v1 and /api/v2 answer a refusal of the
// secrets broker with (brokerFixedMessages) to the codes the broker's calls declare.

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
)

// Every refusal a brokerCall declares, the code of each of its Refusals, of brokerAccountRefusals,
// which every call makes, and of its Missing, is answered with a fixed message: a refusal the
// broker answers under it is answered at its status under its code, on /api/v2 as the call
// declares it and on /api/v1 as the broker's own, with one nonempty message whatever words the
// broker gave, and that message holds none of them. /api/v1 answers the message /api/v2 does, but
// for the broker's 404 NOT_FOUND, an object no /api/v1 route names.
func TestEveryDeclaredBrokerCodeHasAFixedMessage(t *testing.T) {
	t.Parallel()
	declared := make(map[apicode.Code]bool)
	for _, call := range brokerCalls {
		// answered is each refusal the broker answers this call with: its status, its code and the
		// code /api/v2 answers it under.
		type answered struct {
			status int
			name   string
			code   apicode.Code
		}
		var answers []answered
		for _, refusal := range call.Refusals {
			answers = append(answers, answered{refusal.Code.Status(), refusal.Code.Name(), refusal.Code})
		}
		for _, account := range brokerAccountRefusals {
			answers = append(answers, answered{account.BrokerStatus, account.Refusal.Code.Name(), account.Refusal.Code})
		}
		if !call.Missing.Code.IsZero() {
			answers = append(answers, answered{http.StatusNotFound, apicode.NotFound.Name(), call.Missing.Code})
		}
		for _, answer := range answers {
			declared[answer.code] = true
			v2 := relayedBrokerMessage(t, call, apiV2, answer.status, answer.name, answer.code.Status(), answer.code.Name())
			v1 := relayedBrokerMessage(t, call, apiV1, answer.status, answer.name, answer.status, answer.name)
			if v1 != v2 && answer.code != call.Missing.Code {
				t.Errorf("%q: the broker's %d %s is answered %q on /api/v1 and %q on /api/v2, want one message", call.Routes, answer.status, answer.name, v1, v2)
			}
		}
	}
	for code := range brokerFixedMessages {
		if !declared[code] {
			t.Errorf("brokerFixedMessages holds %s, which no brokerCall declares", code)
		}
	}
	t.Run("the calls of every /api/v2 credential route are listed", func(t *testing.T) {
		for _, calls := range v2BrokerCalls {
			for _, call := range calls {
				if !slices.ContainsFunc(brokerCalls, func(listed brokerCall) bool { return slices.Equal(listed.Routes, call.Routes) }) {
					t.Errorf("brokerCalls does not hold the call of %q", call.Routes)
				}
			}
		}
	})
}

// relayedBrokerMessage is the message version answers a refusal of call with that the broker
// answered at brokerStatus under brokerName, which it holds to status and name, to one nonempty
// message whether the broker's words held planted text or other words, and to none of those
// words.
func relayedBrokerMessage(t *testing.T, call brokerCall, version apiVersion, brokerStatus int, brokerName string, status int, name string) string {
	t.Helper()
	var messages []string
	for _, words := range []string{plantedUpstreamText, "other words of the broker's own"} {
		body, err := json.Marshal(map[string]string{"code": brokerName, "error": words})
		if err != nil {
			t.Fatal(err)
		}
		refused := &cipher.Error{Status: brokerStatus, Code: brokerName, Body: body}
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/", nil)
		if version == apiV2 {
			withAPIVersion(apiV2, func(w http.ResponseWriter, r *http.Request) { relayBrokerRefusalV2(w, r, refused, call) })(response, request)
		} else {
			relayBrokerResponse(response, request, nil, refused)
		}
		code, message := refusalOf(t, response)
		if response.Code != status || code != name {
			t.Errorf("%q, /api/v%d: the broker's %d %s is answered %d %s, want %d %s", call.Routes, version, brokerStatus, brokerName, response.Code, code, status, name)
		}
		if message == "" || strings.Contains(response.Body.String(), words) || strings.Contains(response.Body.String(), plantedCredential) {
			t.Errorf("%q, /api/v%d: the broker's %d %s worded %q is answered %s, want a nonempty message of none of its words", call.Routes, version, brokerStatus, brokerName, words, response.Body)
		}
		messages = append(messages, message)
	}
	if messages[0] != messages[1] {
		t.Errorf("%q, /api/v%d: the broker's %d %s is answered %q, then %q for other words, want one fixed message", call.Routes, version, brokerStatus, brokerName, messages[0], messages[1])
	}
	return messages[0]
}
