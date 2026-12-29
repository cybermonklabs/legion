package api

import (
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/cipher"
	"github.com/sjawhar/envoy/internal/logtest"
)

const canary = "ghs_PLANTED00canary0123456789abcdef"

const brokerCanaryText = "upstream-only diagnostic: " + canary

// TestEveryDeclaredBrokerCodeHasAFixedMessage holds each declared broker refusal to one fixed
// message on both API versions and one live-conversion log containing only safe upstream fields.
//
//nolint:paralleltest // It captures the default logger used by the live broker conversion.
func TestEveryDeclaredBrokerCodeHasAFixedMessage(t *testing.T) {
	declared := make(map[apicode.Code]bool)
	for _, call := range brokerCalls {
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

func relayedBrokerMessage(t *testing.T, call brokerCall, version apiVersion, brokerStatus int, brokerName string, status int, name string) string {
	t.Helper()
	logs := new(logtest.Recorder)
	logtest.SetDefault(t, logs)
	var messages []string
	for _, words := range []string{brokerCanaryText, "other words of the broker's own"} {
		body, err := json.Marshal(map[string]string{"code": brokerName, "error": words})
		if err != nil {
			t.Fatal(err)
		}
		refused := &cipher.Error{Status: brokerStatus, Code: brokerName, Body: body}
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/broker-probe", nil)
		before := len(logs.Records())
		withMount(&mount{version: version, name: "GET /api/broker-probe"}, func(w http.ResponseWriter, r *http.Request) {
			if version == apiV2 {
				relayBrokerRefusalV2(w, r, refused, call)
			} else {
				relayBrokerResponse(w, r, nil, refused)
			}
		})(response, request)
		code, message := refusalOf(t, response)
		if response.Code != status || code != name {
			t.Errorf("%q, /api/v%d: the broker's %d %s is answered %d %s, want %d %s", call.Routes, version, brokerStatus, brokerName, response.Code, code, status, name)
		}
		if message == "" || strings.Contains(response.Body.String(), words) || strings.Contains(response.Body.String(), canary) {
			t.Errorf("%q, /api/v%d: the broker's %d %s worded %q is answered %s, want a nonempty message of none of its words", call.Routes, version, brokerStatus, brokerName, words, response.Body)
		}
		requireBrokerConversionLog(t, logs.Records()[before:], status, name, brokerStatus, brokerName, canary)
		messages = append(messages, message)
	}
	if messages[0] != messages[1] {
		t.Errorf("%q, /api/v%d: the broker's %d %s is answered %q, then %q for other words, want one fixed message", call.Routes, version, brokerStatus, brokerName, messages[0], messages[1])
	}
	return messages[0]
}

func requireBrokerConversionLog(t *testing.T, records []slog.Record, status int, code string, upstreamStatus int, upstreamCode, canary string) {
	t.Helper()
	if len(records) != 1 {
		t.Fatalf("live conversion logged %d lines, want one: %v", len(records), records)
	}
	fields := map[string]slog.Value{}
	records[0].Attrs(func(attr slog.Attr) bool {
		fields[attr.Key] = attr.Value
		return true
	})
	if fields["code"].String() != code || fields["status"].String() != fmt.Sprint(status) ||
		fields["operation"].String() != "GET /api/broker-probe" ||
		fields["upstream_status"].String() != fmt.Sprint(upstreamStatus) || fields["upstream_code"].String() != upstreamCode ||
		!strings.Contains(fields["error_types"].String(), "*cipher.Error") || fields["site"].String() == "" {
		t.Errorf("conversion fields = %v, want code %s, status %d, operation and broker status/code %d %s", fields, code, status, upstreamStatus, upstreamCode)
	}
	if strings.Contains(records[0].Message+fmt.Sprint(fields), canary) {
		t.Errorf("conversion log holds the upstream canary: %v", fields)
	}
}

//nolint:paralleltest // It captures the default logger used by the live broker conversion.
func TestAMalformedBrokerCodeKeepsItsRichMembersAndLogsItsConversion(t *testing.T) {
	logs := new(logtest.Recorder)
	logtest.SetDefault(t, logs)
	const canary = "ghs_MalformedCanaryNotForClients00001"
	refusal := &cipher.Error{
		Status: http.StatusConflict, Code: "invalid-code",
		Body: json.RawMessage(`{"code":"invalid-code","error":"` + canary + `","answer_id":"answer-malformed","approve_url":"https://secrets.example.com/approve/answer-malformed"}`),
	}
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/broker-probe", nil)
	withMount(&mount{version: apiV1, name: "GET /api/broker-probe"}, func(w http.ResponseWriter, r *http.Request) {
		relayBrokerResponse(w, r, nil, refusal)
	})(response, request)
	body := decodeBody[brokerRefusalV2](t, response)
	if response.Code != http.StatusConflict || body.Code != "AGENT_SECRETS_UNAVAILABLE" ||
		body.Error != "the secrets broker returned an unreadable error" || body.AnswerID != "answer-malformed" ||
		body.ApproveURL != "https://secrets.example.com/approve/answer-malformed" || strings.Contains(response.Body.String(), canary) {
		t.Fatalf("malformed broker refusal = %d %s, want its status and rich members with Dispatch's code and words", response.Code, response.Body)
	}
	requireBrokerConversionLog(t, logs.Records(), http.StatusConflict, "AGENT_SECRETS_UNAVAILABLE", http.StatusConflict, "invalid-code", canary)
}

//nolint:paralleltest // It captures the default logger to distinguish replay from a live conversion.
func TestBrokerReplayWritesNoLiveConversionLog(t *testing.T) {
	logs := new(logtest.Recorder)
	logtest.SetDefault(t, logs)
	replayedBody(apirefusal.V1, keyedRoute{brokerRelay: true}, http.StatusConflict,
		[]byte(`{"code":"GRANT_MOVING","error":"old broker words","answer_id":"answer-log"}`))
	if records := logs.Records(); len(records) != 0 {
		t.Fatalf("replay logged %d live conversions, want none: %v", len(records), records)
	}
}

//nolint:paralleltest // It captures the default logger used by the live broker conversion.
func TestAnUnansweredBrokerLogsItsSafeCauseAndOperation(t *testing.T) {
	const canary = "ghs_UnansweredCanaryNotForClients0001"
	logs := new(logtest.Recorder)
	logtest.SetDefault(t, logs)
	for _, version := range []apiVersion{apiV1, apiV2} {
		before := len(logs.Records())
		response := httptest.NewRecorder()
		request := httptest.NewRequest(http.MethodGet, "/api/broker-probe", nil)
		withMount(&mount{version: version, name: "GET /api/broker-probe"}, func(w http.ResponseWriter, r *http.Request) {
			writeBrokerUnanswered(w, r, errors.New(canary))
		})(response, request)
		if response.Code != http.StatusServiceUnavailable || strings.Contains(response.Body.String(), canary) {
			t.Fatalf("unanswered broker = %d %s, want a safe 503", response.Code, response.Body)
		}
		records := logs.Records()[before:]
		if len(records) != 1 {
			t.Fatalf("unanswered broker logged %d lines, want one", len(records))
		}
		fields := map[string]slog.Value{}
		records[0].Attrs(func(attr slog.Attr) bool {
			fields[attr.Key] = attr.Value
			return true
		})
		code, _ := refusalOf(t, response)
		if fields["code"].String() != code || fields["operation"].String() != "GET /api/broker-probe" ||
			fields["status"].String() != "503" || fields["error_types"].String() == "" || fields["site"].String() == "" ||
			strings.Contains(records[0].Message+fmt.Sprint(fields), canary) {
			t.Errorf("unanswered broker fields = %v, want its code, operation and safe cause without the canary", fields)
		}
	}
}

//nolint:paralleltest // It captures the default logger used by the live broker conversion.
func TestAnUnreadableBrokerAccountTokenLogsItsSafeCauseAndOperation(t *testing.T) {
	const canary = "ghs_AccountFileCanaryNotForClients001"
	logs := new(logtest.Recorder)
	logtest.SetDefault(t, logs)
	response := httptest.NewRecorder()
	request := httptest.NewRequest(http.MethodGet, "/api/broker-probe", nil)
	withMount(&mount{version: apiV1, name: "GET /api/broker-probe"}, func(w http.ResponseWriter, r *http.Request) {
		writeBrokerUnanswered(w, r, &cipher.AccountTokenError{Setting: "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE", Path: canary, Err: errors.New(canary)})
	})(response, request)
	records := logs.Records()
	if len(records) != 1 {
		t.Fatalf("account-token failure logged %d lines, want one", len(records))
	}
	fields := map[string]slog.Value{}
	records[0].Attrs(func(attr slog.Attr) bool {
		fields[attr.Key] = attr.Value
		return true
	})
	if response.Code != http.StatusInternalServerError || fields["code"].String() != "AGENT_SECRETS_ACCOUNT_TOKEN_UNREADABLE" ||
		fields["operation"].String() != "GET /api/broker-probe" || fields["setting"].String() != "DISPATCH_AGENT_SECRETS_ACCOUNT_TOKEN_FILE" ||
		fields["error_types"].String() == "" || fields["site"].String() == "" ||
		strings.Contains(response.Body.String()+records[0].Message+fmt.Sprint(fields), canary) {
		t.Errorf("account-token refusal = %d %s, fields = %v; want its setting and safe cause without the canary", response.Code, response.Body, fields)
	}
}
