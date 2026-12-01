// packages/envoy/internal/cipher/proxy/way/swap_test.go
//
// The header swap through Inject, on a Call each test builds: the swap's headers and the request's
// query for an unlimited name, and a Limited name held to a post to a channel on its list.
package way

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// swapCall is a Call of a JSON post to Slack's chat.postMessage with body, whose swap answered
// swapped.
func swapCall(body string, swapped http.Header) *Call {
	request := httptest.NewRequest(http.MethodPost, "https://slack.example.com"+slackPostPath, strings.NewReader(body))
	request.Header.Set("Content-Type", "application/json; charset=utf-8")
	return &Call{Request: request, Slot: "value", Swapped: swapped}
}

// TestAnUnlimitedCallLeavesWithTheSwappedHeaders: a name that is not Limited leaves with the
// decision's swap and the request's own query, and its own body.
func TestAnUnlimitedCallLeavesWithTheSwappedHeaders(t *testing.T) {
	swapped := http.Header{"Authorization": {"Bearer the-real-value"}}
	request := httptest.NewRequest(http.MethodGet, "https://api.example.com/v1/things?page=2&tag=a", nil)
	c := &Call{Request: request, Slot: "value", Swapped: swapped}
	out, refusal := headerSwap{}.Inject(context.Background(), c)
	if refusal != nil {
		t.Fatalf("Inject refused %+v; want the swap", refusal)
	}
	if out.Header.Get("Authorization") != "Bearer the-real-value" || len(out.Header) != 1 {
		t.Errorf("Out.Header = %v; want the swap's headers", out.Header)
	}
	if out.Body != nil {
		t.Errorf("Out.Body = %q; want nil, the request's own body", out.Body)
	}
	if out.RawQuery != "page=2&tag=a" {
		t.Errorf("Out.RawQuery = %q; want the request's own query", out.RawQuery)
	}
	if slot, answers := (headerSwap{}).Claims(c); slot != "value" || answers {
		t.Errorf("Claims = %q, %v; want the call's slot, unclaimed", slot, answers)
	}
	if refusal := (headerSwap{}).Admit(c); refusal != nil {
		t.Errorf("Admit = %+v; want nil", refusal)
	}
}

// TestALimitedPostToAChannelOffTheListIsRefused: a Limited name's post to a channel its project's
// owner did not name is refused 403 CHANNEL_NOT_ALLOWED in the swap's words.
func TestALimitedPostToAChannelOffTheListIsRefused(t *testing.T) {
	c := swapCall(`{"channel":"C2","text":"t"}`, http.Header{"Authorization": {"Bearer v"}})
	c.Secret = Secret{Limited: true, Channels: []string{"C1"}}
	_, refusal := headerSwap{}.Inject(context.Background(), c)
	if refusal == nil {
		t.Fatal("Inject carried a Limited post to C2, which the list does not name; want a refusal")
	}
	if refusal.Status != http.StatusForbidden || refusal.Code != CodeChannelNotAllowed || !strings.HasPrefix(refusal.Reason, ChannelNotAllowed+": ") {
		t.Errorf("Inject refused %+v; want 403 %s with the reason opening %q", refusal, CodeChannelNotAllowed, ChannelNotAllowed+": ")
	}
}

// TestALimitedPostToAListedChannelCarriesTheBytesItRead: a Limited name's post to a listed channel
// leaves with the body the check read, byte for byte.
func TestALimitedPostToAListedChannelCarriesTheBytesItRead(t *testing.T) {
	const body = `{"channel":"C1","thread_ts":"1.2","text":"the release notes are out"}`
	c := swapCall(body, http.Header{"Authorization": {"Bearer v"}})
	c.Secret = Secret{Limited: true, Channels: []string{"C1"}}
	out, refusal := headerSwap{}.Inject(context.Background(), c)
	if refusal != nil {
		t.Fatalf("Inject refused %+v; want the post to C1 carried", refusal)
	}
	if string(out.Body) != body {
		t.Errorf("Out.Body = %q; want %q, the bytes the check read", out.Body, body)
	}
}

// TestTheSharedCodesAreTheProxysWords: every code a row refuses with is the string proxy/record.go
// held for it at the series' base, byte for byte: the four a row and the proxy's shared code both
// refuse with, and the seven only one row refuses with (the exchange row's five, the sign row's
// and the dpop row's). The refusal a Limited name gets reads as proxy/slack.go wrote it. The other
// tests compare a refusal with these constants, so this table is what holds the strings a log
// reader and a client branch on.
func TestTheSharedCodesAreTheProxysWords(t *testing.T) {
	for _, row := range []struct{ got, want string }{
		{CodeProtocolSwitch, "PROTOCOL_SWITCH_REFUSED"},
		{CodeNoValue, "NO_VALUE_RELEASED"},
		{CodeNotAllowed, "REQUEST_NOT_ALLOWED"},
		{CodeChannelNotAllowed, "CHANNEL_NOT_ALLOWED"},
		{CodeTokenRequest, "TOKEN_REQUEST_INVALID"},
		{CodeTokenAssertion, "TOKEN_ASSERTION_REFUSED"},
		{CodeTokenApplication, "TOKEN_APPLICATION_REFUSED"},
		{CodeExchangeFailed, "TOKEN_EXCHANGE_FAILED"},
		{CodeExchangeRefused, "TOKEN_EXCHANGE_REFUSED"},
		{CodeAWSSignature, "AWS_SIGNATURE_REFUSED"},
		{CodeNoPlaceholder, "NO_PLACEHOLDER"},
		{ChannelNotAllowed, "a private project's grant of this secret posts only with POST /api/chat.postMessage, carrying channel, thread_ts and text, to a Slack channel its project's owner named"},
	} {
		if row.got != row.want {
			t.Errorf("a shared word is %q; want %q", row.got, row.want)
		}
	}
}
