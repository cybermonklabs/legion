package cipherclient

import (
	"bytes"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"strings"
	"testing"
	"time"

	"golang.org/x/oauth2"
)

const markedBrokerAnswer = "fixture.credential.296be70614384aa79291e28d054ad1c3"

func markedTokenAnswer() map[string]any {
	return map[string]any{"access_token": markedBrokerAnswer, "token_type": "DPoP", "expires_in": 3600}
}

func TestBrokerClientWithholdsMalformedAnswerValues(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		field string
		value any
	}{
		{"access_token", map[string]string{"unexpected": markedBrokerAnswer}},
		{"token_type", markedBrokerAnswer},
		{"issued_token_type", map[string]string{"unexpected": markedBrokerAnswer}},
		{"refresh_token", markedBrokerAnswer},
		{"expires_in", markedBrokerAnswer},
		{"expires_in", json.Number("100000000000000000000000000000000000000000000000000001")},
		{"credential_id", map[string]string{"unexpected": markedBrokerAnswer}},
		{"credential_expires_at", markedBrokerAnswer},
		{"scope", map[string]string{"unexpected": markedBrokerAnswer}},
		{"envoy_path", map[string]string{"unexpected": markedBrokerAnswer}},
		{"envoy_path_place", markedBrokerAnswer},
		{"envoy_path_problem", map[string]string{"unexpected": markedBrokerAnswer}},
		{"envoy_list_differs", map[string]string{"unexpected": markedBrokerAnswer}},
		{"approve_request.state", map[string]string{"state": markedBrokerAnswer}},
		{"approve_request.expires_at", map[string]string{"state": "pending", "expires_at": markedBrokerAnswer}},
		{"approve_request.code", map[string]any{"state": "pending", "code": map[string]string{"unexpected": markedBrokerAnswer}}},
		{"approve_request.verification_uri", map[string]any{"state": "pending", "verification_uri": map[string]string{"unexpected": markedBrokerAnswer}}},
	} {
		t.Run(row.field, func(t *testing.T) {
			t.Parallel()
			broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
				answer := markedTokenAnswer()
				field, _, _ := strings.Cut(row.field, ".")
				answer[field] = row.value
				return http.StatusOK, answer
			})
			var log bytes.Buffer
			client := redactionClient(t, broker, &log, nil)
			if token, err := client.Token(t.Context()); token != nil || err == nil {
				t.Error("the malformed broker answer returned a token or no error")
			} else {
				rejectBrokerMarker(t, err, markedBrokerAnswer)
				if number, ok := row.value.(json.Number); ok {
					rejectBrokerMarker(t, err, number.String())
				}
				if !strings.Contains(err.Error(), row.field) {
					t.Error("the diagnostic does not name the malformed answer field")
				}
			}
			if strings.Contains(log.String(), markedBrokerAnswer) {
				t.Error("the log sink received the marked broker value")
			}
		})
	}
}

func TestBrokerClientWithholdsRefusalValues(t *testing.T) {
	t.Parallel()
	const unknownCode = "unknown_oauth_error_this_is_not_a_registered_code"
	broker := newStubBroker(t, func(int, url.Values) (int, map[string]any) {
		return http.StatusBadRequest, map[string]any{
			"error": unknownCode, "error_description": "refused: " + markedBrokerAnswer,
			"error_uri": "https://example.com/" + markedBrokerAnswer,
		}
	})
	var log bytes.Buffer
	_, err := redactionClient(t, broker, &log, nil).Token(t.Context())
	var refusal *RefusedError
	var retrieved *oauth2.RetrieveError
	if !errors.As(err, &refusal) || !errors.As(err, &retrieved) {
		t.Fatal("the HTTP 400 answer did not return a typed OAuth refusal")
	}
	rejectBrokerMarker(t, err, markedBrokerAnswer)
	rejectBrokerMarker(t, err, unknownCode)
	if refusal.Status != http.StatusBadRequest || refusal.Code != "" {
		t.Error("the refusal did not preserve the status and withhold the unknown code")
	}
	if refusal.Description == "" || strings.Contains(refusal.Description, markedBrokerAnswer) {
		t.Error("the refusal description did not replace the marked broker value")
	}
	if len(retrieved.Body) != 0 || retrieved.ErrorURI != "" || retrieved.ErrorCode != "" ||
		strings.Contains(retrieved.ErrorDescription, markedBrokerAnswer) {
		t.Error("the unwrapped OAuth refusal retained raw broker fields")
	}
	if strings.Contains(log.String(), markedBrokerAnswer) || strings.Contains(log.String(), unknownCode) {
		t.Error("the log sink received the marked broker value or the unknown code")
	}
}

func TestBrokerClientRecognizesOnlyBrokerRefusalDescriptions(t *testing.T) {
	t.Parallel()
	const (
		secret  = "garden lantern"
		session = "fixture-session"
	)
	podRefusal := func(name string) string {
		return "pod_session_not_registered: No registration says this pod may write under the session name '" + name +
			"'. A pod writes under a session name its deployment registered for it."
	}
	for _, row := range []struct {
		name, description, secret string
		keep                      bool
	}{
		{name: "description-only value", description: "The broker refused: " + secret, secret: secret},
		{name: "lookalike permission refusal", description: podRefusal("garden-lantern"), secret: "garden-lantern"},
		{name: "known pod refusal", description: podRefusal(session), keep: true},
		{name: "known fixed refusal", description: "The machine login the subject token belongs to has ended.", keep: true},
		{name: "empty description", keep: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			broker := newStubBroker(t, func(_ int, form url.Values) (int, map[string]any) {
				if form.Get("session") != session {
					t.Error("the trade did not send the session fixture")
				}
				return http.StatusBadRequest, map[string]any{
					"error": "invalid_grant", "error_description": row.description,
				}
			})
			client, err := New(Config{
				BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(),
				HTTP: ownHTTPClient(t), Session: session,
			})
			if err != nil {
				t.Fatal("could not create the broker client")
			}
			_, err = client.Token(t.Context())
			var refusal *RefusedError
			var retrieved *oauth2.RetrieveError
			if !errors.As(err, &refusal) || !errors.As(err, &retrieved) {
				t.Fatal("the broker answer did not return a typed OAuth refusal")
			}
			if refusal.Code != "invalid_grant" || retrieved.ErrorCode != refusal.Code {
				t.Error("the error did not keep the broker's OAuth code")
			}
			if row.keep {
				if refusal.Description != row.description || retrieved.ErrorDescription != row.description ||
					row.description != "" && !strings.Contains(err.Error(), row.description) {
					t.Error("the refusal did not preserve the broker's recognized description")
				}
				return
			}
			rejectBrokerMarker(t, err, row.secret)
			if refusal.Description == "" || strings.Contains(refusal.Description, row.secret) {
				t.Error("the structured broker refusal did not withhold the description")
			}
			if retrieved.ErrorDescription == "" || strings.Contains(retrieved.ErrorDescription, row.secret) {
				t.Error("the unwrapped OAuth refusal did not withhold the description")
			}
		})
	}
}

func TestBrokerClientLogsOnlyCredentialIDsOfTheBrokerForm(t *testing.T) {
	t.Parallel()
	const id = "01234567-89ab-4cde-8fab-0123456789ab"
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		answer := markedTokenAnswer()
		answer["credential_expires_at"] = "2050-01-01T00:30:00Z"
		if n == 0 {
			answer["credential_id"] = id
		} else {
			answer["credential_id"] = markedBrokerAnswer
		}
		return http.StatusOK, answer
	})
	var log bytes.Buffer
	for range 2 {
		if _, err := redactionClient(t, broker, &log, nil).Token(t.Context()); err != nil {
			t.Fatal("a valid exchange did not return its token")
		}
	}
	if !strings.Contains(log.String(), id) || strings.Contains(log.String(), markedBrokerAnswer) {
		t.Error("the log sink did not record just the ID of the broker's form")
	}
}

func TestBrokerClientDoesNotLogRawRenewalErrorsWhenFallingBack(t *testing.T) {
	t.Parallel()
	now := time.Date(2050, 1, 1, 0, 0, 0, 0, time.UTC)
	broker := newStubBroker(t, func(n int, _ url.Values) (int, map[string]any) {
		if n == 0 {
			answer := markedTokenAnswer()
			answer["credential_id"] = markedBrokerAnswer
			answer["credential_expires_at"] = "2050-01-01T00:20:00Z"
			return http.StatusOK, answer
		}
		return http.StatusBadRequest, map[string]any{"error": "invalid_dpop_proof", "error_description": markedBrokerAnswer}
	})
	var log bytes.Buffer
	client := redactionClient(t, broker, &log, func() time.Time { return now })
	first, err := client.Token(t.Context())
	if err != nil || first == nil {
		t.Fatal("the first exchange did not return a live token")
	}
	log.Reset()
	now = now.Add(11 * time.Minute)
	fallback, err := client.Token(t.Context())
	if err != nil || fallback != first || len(broker.Requests()) != 2 {
		t.Fatal("the client did not try renewing and keep the live token after the broker refused")
	}
	if !strings.Contains(log.String(), "the token in hand is still live") || !strings.Contains(log.String(), "invalid_dpop_proof") {
		t.Error("the log sink did not receive the safe renewal diagnostic")
	}
	if strings.Contains(log.String(), markedBrokerAnswer) || strings.Contains(log.String(), `"error":`) {
		t.Error("the renewal log retained the raw error or the malformed credential ID")
	}
}

func redactionClient(t *testing.T, broker *stubBroker, log *bytes.Buffer, now func() time.Time) *Client {
	t.Helper()
	client, err := New(Config{
		BrokerURL: broker.Address(), Key: testKey(t), Subject: projectedStub(), HTTP: ownHTTPClient(t),
		Log: slog.New(slog.NewJSONHandler(log, nil)), Now: now,
	})
	if err != nil {
		t.Fatal("could not create a broker client")
	}
	return client
}

func rejectBrokerMarker(t *testing.T, err error, marker string) {
	t.Helper()
	if err == nil {
		return
	}
	if strings.Contains(err.Error(), marker) {
		t.Errorf("a broker value is present in an error of type %T", err)
	}
	if joined, ok := err.(interface{ Unwrap() []error }); ok {
		for _, cause := range joined.Unwrap() {
			rejectBrokerMarker(t, cause, marker)
		}
	} else {
		rejectBrokerMarker(t, errors.Unwrap(err), marker)
	}
}
