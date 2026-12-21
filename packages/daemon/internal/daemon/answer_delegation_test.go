package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/testlog"
)

// This test uses the boot credential path on both main and the changed daemon. On main the
// only Dispatch transport is the daemon's and the test detects it at the remote boundary.
func TestAnswerDelegationScopesAndRenewsSessionWrites(t *testing.T) {
	upstream := newCredentialDispatch(t, daemonWhoami("EXAMPLE"))
	cfg := brokerConfig(upstream.URL)
	cfg.Answers = &config.Answers{}
	var trades atomic.Int64
	broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !checkAnswerTrade(t, r) {
			status, token := mintsTheDaemonsToken(0)
			w.WriteHeader(status)
			_ = json.NewEncoder(w).Encode(token)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{
			"access_token": fmt.Sprintf("session-token-%s-%d", r.Form.Get("subject_token"), trades.Add(1)),
			"token_type":   "DPoP", "expires_in": 1, "issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		})
	}))
	defer broker.Close()
	creds, err := settleCredentials(t.Context(), cfg, "", "", getenvOf(podIdentity(t, broker.URL)), quietLogger())
	if err != nil {
		t.Fatal(err)
	}
	var afterExpiry time.Duration
	for _, tc := range []struct{ route, session, want string }{
		{"comment", "ses_a", "session-token-ses_a-1"},
		{"message", "ses_a", "session-token-ses_a-1"},
		{"ask", "ses_a", "session-token-ses_a-1"},
		{"thread", "ses_a", "session-token-ses_a-1"},
		{"envoy", "ses_a", "session-token-ses_a-1"},
		{"message", "ses_b", "session-token-ses_b-2"},
		{"after expiry", "ses_a", "session-token-ses_a-3"},
	} {
		if tc.route == "after expiry" {
			time.Sleep(afterExpiry)
		}
		t.Run(tc.route+"/"+tc.session, func(t *testing.T) {
			transport := answerTransportOnMainAndHead(creds, tc.session)
			client := dispatch.New(cfg.DispatchURL, transport)
			ctx := t.Context()
			switch tc.route {
			case "comment":
				err = client.ReplyToComment(ctx, "comment-id", "EXAMPLE-1", 1, tc.session, "answer")
			case "ask":
				err = client.ReplyOnAsk(ctx, "EXAMPLE-1", "ask-id", tc.session, "answer")
			case "thread":
				err = client.ReplyInThread(ctx, "EXAMPLE-1", "comment-id", tc.session, "answer")
			case "envoy":
				err = notify.NewWithTransport(cfg.DispatchURL, transport).Send(ctx, notify.Message{Target: "ses_asker", SourceSession: tc.session, Text: "answer"})
			default:
				err = client.ReplyToMessage(ctx, "message-id", 1, tc.session, "answer")
			}
			if err != nil {
				t.Fatal(err)
			}
			writes := upstream.received()
			got := writes[len(writes)-1]
			if got.method != http.MethodPost || got.header.Get("Authorization") != "DPoP "+tc.want || got.header.Get("DPoP") == "" {
				t.Errorf("last request %s %s: want a POST with the delegation token and its proof, daemon token = %t", got.method, got.target, got.header.Get("Authorization") == "DPoP "+daemonBrokerToken)
			}
		})
		afterExpiry = time.Second + 10*time.Millisecond
	}
	if got := trades.Load(); got != 3 {
		t.Errorf("delegation trades = %d, want 3 (two sessions and one renewal)", got)
	}
}

func TestAnswerDelegationRefusalAndTimeoutSendNothing(t *testing.T) {
	const fixtureToken = "session-success-token"
	for _, tc := range []struct{ name, code string }{
		{"success", ""},
		{"refusal", "DELEGATION_SUBJECT_NOT_REGISTERED"},
		{"timeout", "BROKER_TRADE_TIMEOUT"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var logs testlog.Buffer
			upstream := newCredentialDispatch(t, daemonWhoami("EXAMPLE"))
			broker := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				if !checkAnswerTrade(t, r) {
					status, token := mintsTheDaemonsToken(0)
					w.WriteHeader(status)
					_ = json.NewEncoder(w).Encode(token)
					return
				}
				switch tc.name {
				case "timeout":
					<-r.Context().Done()
				case "refusal":
					w.WriteHeader(http.StatusBadRequest)
					_ = json.NewEncoder(w).Encode(map[string]string{"code": tc.code, "error": "invalid_grant", "error_description": "must not print " + daemonBrokerToken})
				default:
					_ = json.NewEncoder(w).Encode(map[string]any{"access_token": fixtureToken, "token_type": "DPoP", "expires_in": 60, "issued_token_type": "urn:ietf:params:oauth:token-type:access_token"})
				}
			}))
			defer broker.Close()
			cfg := brokerConfig(upstream.URL)
			cfg.Answers = &config.Answers{}
			creds, err := settleCredentials(t.Context(), cfg, "", "", getenvOf(podIdentity(t, broker.URL)), slog.New(slog.NewTextHandler(&logs, nil)))
			if err != nil {
				t.Fatal(err)
			}
			const session = "ses_stopped"
			client := dispatch.New(cfg.DispatchURL, answerTransportOnMainAndHead(creds, session))
			ctx, cancel := context.WithTimeout(t.Context(), 100*time.Millisecond)
			defer cancel()
			err = client.ReplyToMessage(ctx, "message-id", 1, session, "answer")
			requests := upstream.received()
			if tc.code == "" {
				if err != nil || len(requests) != 2 || requests[1].header.Get("Authorization") != "DPoP "+fixtureToken {
					t.Fatalf("the successful trade must produce one delegated write: requests=%d, error=%v", len(requests), err)
				}
				return
			}
			if err == nil || len(requests) != 1 {
				t.Errorf("refused trade: requests=%d, error=%v; want only the boot read and a reply error", len(requests), err)
			}
			if got := logs.String(); !strings.Contains(got, "session="+session+" code="+tc.code) || strings.Contains(got, daemonBrokerToken) {
				t.Error("trade failure must log the session and safe code but not token material")
			}
		})
	}
}

func checkAnswerTrade(t *testing.T, r *http.Request) bool {
	t.Helper()
	if err := r.ParseForm(); err != nil {
		t.Errorf("parse token form: %v", err)
		return false
	}
	if r.Form.Get("actor_token") == "" {
		return false
	}
	if r.Method != http.MethodPost || r.URL.Path != "/v1/oauth/token" || r.Header.Get("DPoP") == "" ||
		r.Form.Get("grant_type") != "urn:ietf:params:oauth:grant-type:token-exchange" ||
		r.Form.Get("actor_token") != daemonBrokerToken ||
		r.Form.Get("actor_token_type") != "urn:ietf:params:oauth:token-type:access_token" ||
		r.Form.Get("subject_token_type") != "urn:envoy:params:oauth:token-type:registered-session" ||
		r.Form.Get("requested_token_type") != "urn:ietf:params:oauth:token-type:access_token" || r.Form.Get("subject_token") == "" {
		t.Error("the delegation request does not match the broker's token exchange contract")
	}
	return true
}

func answerTransportOnMainAndHead(creds credentials, session string) http.RoundTripper {
	if scoped, ok := any(creds).(interface {
		answerTransport(string) http.RoundTripper
	}); ok {
		return scoped.answerTransport(session)
	}
	return creds.dispatch
}
