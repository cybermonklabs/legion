package fault_test

import (
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/fault"
)

func TestTheEnvoyPolicySortsEachListenerAnswer(t *testing.T) {
	t.Parallel()
	// This listener returns each status unchanged to the client, including a
	// redirect without a Location. The policy gets the status and body the
	// HTTP client actually receives.
	const deniedMessage = "envoy: the message bus denied the publish under this listener's own permissions: test topic"
	const denied = `{"error":"` + deniedMessage + `"}`
	const holder = `{"reason":"holder_lapsed","holder_state":"unresponsive","holder":"ses_a"}`
	type envoyCase struct {
		name   string
		op     fault.Op
		status int
		body   string
		answer fault.EnvoyAnswer
		class  fault.Class
		code   string
	}
	cases := []envoyCase{
		{"published", fault.EnvoyPublish, 200, `{"holder":"ses_a"}`, fault.EnvoyWithBody, 0, ""},
		{"delivered rather than kept", fault.EnvoyPublishKept, 200, `{"holder":"ses_a"}`, fault.EnvoyWithBody, 0, ""},
		{"kept on request", fault.EnvoyPublishKept, 202, `{}`, fault.EnvoyKept, 0, ""},
		{"unexpected accepted", fault.EnvoyPublish, 202, `{}`, 0, fault.Transient, "unknown"},
		{"unclaimed", fault.EnvoyPublish, 404, `{"reason":"unclaimed"}`, 0, fault.Gone, "no_holder"},
		{"old lapsed reason", fault.EnvoyPublish, 404, `{"reason":"holder_lapsed"}`, 0, fault.Gone, "no_holder"},
		{"unresponsive, not gone", fault.EnvoyPublishKept, 404, holder, 0, fault.Transient, "holder_unresponsive"},
		{"missing route", fault.EnvoyPublish, 404, `{"error":"not found"}`, 0, fault.Transient, "unknown"},
		{"missing page", fault.EnvoyPublish, 404, `<html>not found</html>`, 0, fault.Transient, "unknown"},
		{"no receipt", fault.EnvoyPublish, 504, `{"reason":"receipt_timeout","holder":"ses_a","event_id":"evt_1"}`, 0, fault.Transient, "receipt_timeout"},
		{"no delivery", fault.EnvoyPublish, 504, `{"reason":"delivery_failed","holder":"ses_a","event_id":"evt_1"}`, 0, fault.Transient, "delivery_failed"},
		{"proxy timed out", fault.EnvoyPublish, 504, `{"error":"timeout"}`, 0, fault.Transient, "unknown"},
		{"holder refused", fault.EnvoyPublish, 403, `{"reason":"capability","holder":"ses_a","error":"envoy: the message bus denied the publish under this listener's own permissions"}`, 0, fault.CallerFault, "holder_capability"},
		{"NATS denied publish", fault.EnvoyPublish, 403, denied, 0, fault.Permanent, "publish_denied"},
		{"bad capability shape does not hide grant denial", fault.EnvoyPublishKept, 403, `{"reason":"capability","holder":42,"error":"` + deniedMessage + `"}`, 0, fault.Permanent, "publish_denied"},
		{"bad grant shape does not hide capability refusal", fault.EnvoyPublish, 403, `{"reason":"capability","holder":"ses_a","expected":42,"error":"` + deniedMessage + `"}`, 0, fault.CallerFault, "holder_capability"},
		{"bearer refused", fault.EnvoyPublish, 403, `{"error":"forbidden"}`, 0, fault.Transient, "unknown"},
		{"bad message", fault.EnvoyPublish, 400, `{"error":"bad topic"}`, 0, fault.Permanent, "message_refused"},
		{"oversize message", fault.EnvoyPublish, 413, `{"error":"too large"}`, 0, fault.Permanent, "message_refused"},
		{"proxy size limit", fault.EnvoyPublish, 413, `<html>too large</html>`, 0, fault.Transient, "unknown"},
		{"no message error", fault.EnvoyPublish, 400, `{}`, 0, fault.Transient, "unknown"},
		{"bus unavailable to publish", fault.EnvoyPublish, 503, `{"error":"bus failed"}`, 0, fault.Transient, "unknown"},
		{"stream refused", fault.EnvoyPublish, 409, `{"error":"stream sealed","code":"stream_refused"}`, 0, fault.Permanent, "stream_refused"},
		{"conflict with no stream code", fault.EnvoyPublishKept, 409, `{"error":"conflict"}`, 0, fault.Transient, "unknown"},
		{"sender rate limited", fault.EnvoyPublish, 429, `{"reason":"sender_rate_limited","retry_after_seconds":3}`, fault.EnvoyRetryAfter, fault.Transient, "429"},
		{"proxy rate limited a kept publish", fault.EnvoyPublishKept, 429, `<html>slow down</html>`, fault.EnvoyRetryAfter, fault.Transient, "429"},
		{"registration", fault.EnvoyRegistrationGet, 200, `{}`, fault.EnvoyWithBody, 0, ""},
		{"registration gone", fault.EnvoyRegistrationGet, 404, `{}`, 0, fault.Gone, "404"},
		{"registration read refused", fault.EnvoyRegistrationGet, 401, `{}`, 0, fault.Transient, "unknown"},
		{"delete with report", fault.EnvoyRegistrationDelete, 200, `{"deleted":false}`, fault.EnvoyWithBody, 0, ""},
		{"delete with no content", fault.EnvoyRegistrationDelete, 204, "", fault.EnvoyNoContent, 0, ""},
		{"already gone", fault.EnvoyRegistrationDelete, 404, `{}`, 0, fault.Gone, "404"},
		{"delete refused", fault.EnvoyRegistrationDelete, 401, `{}`, 0, fault.Transient, "unknown"},
		{"role holder", fault.EnvoyRoleLookup, 200, `{"holder":"ses_a"}`, fault.EnvoyWithBody, 0, ""},
		{"role lookup no live holder", fault.EnvoyRoleLookup, 404, holder, fault.EnvoyRoleRefusal, fault.Transient, "404"},
		{"unreadable claim record", fault.EnvoyRoleLookup, 500, `{"error":"malformed record"}`, 0, fault.Permanent, "500"},
		{"lookup unauthorized", fault.EnvoyRoleLookup, 401, `{}`, 0, fault.Permanent, "401"},
		{"lookup forbidden", fault.EnvoyRoleLookup, 403, `{}`, 0, fault.Permanent, "403"},
		{"controller live answer", fault.EnvoyControllerProbe, 200, `{"holder":"ses_a"}`, fault.EnvoyWithBody, 0, ""},
		{"controller refusal body", fault.EnvoyControllerProbe, 404, holder, fault.EnvoyRoleRefusal, fault.Transient, "404"},
		{"controller redirect", fault.EnvoyControllerProbe, 307, `{}`, fault.EnvoyRedirect, fault.Transient, "307"},
		{"controller other refusal", fault.EnvoyControllerProbe, 500, `{}`, 0, fault.Transient, "unknown"},
		{"message sent", fault.EnvoyMessageSend, 200, `{}`, fault.EnvoyWithBody, 0, ""},
		{"message to no session", fault.EnvoyMessageSend, 404, `{"error":"no such session"}`, 0, fault.Permanent, "404"},
		{"message forbidden", fault.EnvoyMessageSend, 403, `{}`, 0, fault.Permanent, "403"},
		{"message listener fault", fault.EnvoyMessageSend, 500, `{}`, 0, fault.Transient, "500"},
	}
	for _, status := range []int{408, 429, 501, 502, 503, 504, 505} {
		cases = append(cases, envoyCase{"lookup outage " + strconv.Itoa(status), fault.EnvoyRoleLookup, status, `{}`, 0, fault.Transient, strconv.Itoa(status)})
	}
	for _, status := range []int{408, 429, 502, 503, 504} {
		cases = append(cases, envoyCase{"message outage " + strconv.Itoa(status), fault.EnvoyMessageSend, status, `{}`, 0, fault.Transient, strconv.Itoa(status)})
	}
	for _, row := range cases {
		t.Run(row.name, func(t *testing.T) {
			listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(row.status)
				if row.body != "" {
					_, _ = io.WriteString(w, row.body)
				}
			}))
			defer listener.Close()
			req, err := http.NewRequestWithContext(t.Context(), http.MethodGet, listener.URL, nil)
			if err != nil {
				t.Fatal(err)
			}
			response, err := listener.Client().Do(req)
			if err != nil {
				t.Fatal(err)
			}
			defer response.Body.Close()
			body, err := io.ReadAll(response.Body)
			if err != nil {
				t.Fatal(err)
			}
			answer, got := fault.EnvoyStatus(row.op, response.StatusCode)
			if answer != row.answer {
				t.Fatalf("answer = %v, want %v", answer, row.answer)
			}
			var cause error
			if answer == 0 && (row.op == fault.EnvoyPublish || row.op == fault.EnvoyPublishKept) {
				cause = errors.New("publish failed")
				delivery := fault.EnvoyPublishFailure(row.op, response.StatusCode, body, cause)
				got = delivery.Error
				var holder, eventID, message string
				switch row.code {
				case "receipt_timeout", "delivery_failed":
					holder, eventID = "ses_a", "evt_1"
				case "holder_capability":
					holder = "ses_a"
				case "publish_denied":
					message = deniedMessage
				case "message_refused":
					if row.status == http.StatusBadRequest {
						message = "bad topic"
					} else {
						message = "too large"
					}
				case "stream_refused":
					message = "stream sealed"
				}
				if delivery.Holder != holder || delivery.EventID != eventID || delivery.Message != message {
					t.Errorf("delivery fields = (%q, %q, %q), want (%q, %q, %q)", delivery.Holder, delivery.EventID, delivery.Message, holder, eventID, message)
				}
			}
			checkFault(t, &got, fault.EnvoyBoundary, row.op, row.class, row.code, cause)
		})
	}
	// An op with no row of envoyPublishRows is classified by no row of another op:
	// EnvoyStatePublish's denied 403 is Unknown here, never EnvoyPublish's publish_denied.
	refusal := errors.New("state publish failed")
	stray := fault.EnvoyPublishFailure(fault.EnvoyStatePublish, http.StatusForbidden, []byte(denied), refusal)
	checkFault(t, &stray.Error, fault.EnvoyBoundary, fault.EnvoyStatePublish, fault.Transient, fault.UnknownCode, refusal)
	// A publish's 429 sorts the same by its refusal as by its status, whatever its body says.
	limited := errors.New("publish rate limited")
	for _, op := range []fault.Op{fault.EnvoyPublish, fault.EnvoyPublishKept} {
		got := fault.EnvoyPublishFailure(op, http.StatusTooManyRequests, []byte(`{"reason":"sender_rate_limited"}`), limited)
		checkFault(t, &got.Error, fault.EnvoyBoundary, op, fault.Transient, "429", limited)
	}
	for status, final := range map[int]bool{
		200: false, 202: false, 307: false, 400: true, 401: true, 403: true, 404: true, 408: false,
		409: true, 413: true, 429: false, 500: false, 503: false, 504: false,
	} {
		if got := fault.EnvoyPublishFinal(status); got != final {
			t.Errorf("EnvoyPublishFinal(%d) = %v, want %v", status, got, final)
		}
	}
	if got, want := fault.EnvoyStatePublishFailure(nil), (fault.Error{Boundary: fault.EnvoyBoundary, Op: fault.EnvoyStatePublish}); got != want {
		t.Errorf("nil state publish error = %+v, want %+v", got, want)
	}
	// The state lane and the worker lane each publish a project's rows in order, so each ends a
	// row on the same refusals, under its own operation.
	for _, lane := range []struct {
		op       fault.Op
		classify func(error) fault.Error
	}{
		{fault.EnvoyStatePublish, fault.EnvoyStatePublishFailure},
		{fault.EnvoyWorkerPublish, fault.EnvoyWorkerPublishFailure},
	} {
		for _, row := range []struct {
			err   error
			class fault.Class
			code  string
		}{
			{fault.EnvoyPublishDenied{Message: "topic"}, fault.Permanent, "publish_denied"},
			{fault.EnvoyMessageRefused{Status: 413, Message: "size"}, fault.Permanent, "message_refused"},
			{errors.New("listener could not be reached"), fault.Transient, "unknown"},
		} {
			cause := fmt.Errorf("publish %s: %w", lane.op, row.err)
			got := lane.classify(cause)
			checkFault(t, &got, fault.EnvoyBoundary, lane.op, row.class, row.code, cause)
		}
	}
	// The boot asks again only where the lookup can clear while it waits; the listener's own 500
	// shows the credential passed, and every other answer refuses the boot.
	if got := fault.EnvoyBootLookup(http.StatusInternalServerError); got != nil {
		t.Errorf("the boot's lookup answered the listener's own 500 = %+v, want no failure", got)
	}
	for _, row := range []struct {
		status int
		class  fault.Class
	}{
		{429, fault.Transient}, {502, fault.Transient}, {503, fault.Transient}, {504, fault.Transient},
		{408, fault.Permanent}, {501, fault.Permanent}, {505, fault.Permanent}, {507, fault.Permanent}, {511, fault.Permanent},
		{200, fault.Permanent}, {401, fault.Permanent}, {403, fault.Permanent}, {404, fault.Permanent},
	} {
		got := fault.EnvoyBootLookup(row.status)
		if got == nil {
			t.Errorf("the boot's lookup answered %d = no failure, want %s", row.status, row.class)
			continue
		}
		checkFault(t, got, fault.EnvoyBoundary, fault.EnvoyBootRoleLookup, row.class, strconv.Itoa(row.status), nil)
	}
}
