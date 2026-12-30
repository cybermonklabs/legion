package cipherclient

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
)

// spendWindowBroker answers refreshes as the broker's machine login does: a replaced refresh
// token still works for five minutes, and spent after that it is a reuse, which ends the login.
type spendWindowBroker struct {
	mu                  sync.Mutex
	now                 time.Time
	current, replaced   string
	replacedAt          time.Time
	rotations           int
	ended               bool
	refreshes, trades   int
	presentedAfterEnded int
}

func (b *spendWindowBroker) advance(d time.Duration) {
	b.mu.Lock()
	defer b.mu.Unlock()
	b.now = b.now.Add(d)
}

func (b *spendWindowBroker) counts() (refreshes, trades int, ended bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.refreshes, b.trades, b.ended
}

func (b *spendWindowBroker) afterEnded() (current string, presented int) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.current, b.presentedAfterEnded
}

func (b *spendWindowBroker) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	b.mu.Lock()
	defer b.mu.Unlock()
	w.Header().Set("Content-Type", "application/json")
	if r.ParseForm() != nil {
		w.WriteHeader(http.StatusBadRequest)
		return
	}
	refuse := func(code, description string) {
		w.WriteHeader(http.StatusBadRequest)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": code, "error_description": description})
	}
	if r.PostForm.Get("grant_type") == "refresh_token" {
		b.refreshes++
		presented := r.PostForm.Get("refresh_token")
		switch {
		case b.ended:
			b.presentedAfterEnded++
			refuse("invalid_grant", "The refresh token is not active.")
			return
		case presented == b.current:
		case presented == b.replaced && b.now.Sub(b.replacedAt) <= 5*time.Minute:
		case presented == b.replaced:
			b.ended = true
			refuse("invalid_grant", "The refresh token was reused.")
			return
		default:
			refuse("invalid_grant", "The refresh token is not known.")
			return
		}
		b.rotations++
		b.replaced, b.replacedAt = presented, b.now
		b.current = "fixture-refresh-" + string(rune('a'+b.rotations))
		_ = json.NewEncoder(w).Encode(map[string]any{
			"token_type": "DPoP", "refresh_token": b.current, "access_token": "fixture-login-access-" + string(rune('a'+b.rotations)),
			"credential_id": "fixture-login", "credential_expires_at": "2040-01-03T00:00:00Z", "expires_in": 600, "scope": "machine",
		})
		return
	}
	b.trades++
	if b.ended {
		refuse("invalid_grant", "The machine login the subject token belongs to has ended.")
		return
	}
	_ = json.NewEncoder(w).Encode(map[string]any{
		"access_token": "fixture-broker-access", "issued_token_type": "urn:ietf:params:oauth:token-type:access_token",
		"token_type": "DPoP", "expires_in": 600,
	})
}

// answerLosingTransport lets the broker act on the first refreshes and then loses their answers.
type answerLosingTransport struct {
	base http.RoundTripper
	mu   sync.Mutex
	lose int
}

func (l *answerLosingTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	body, err := io.ReadAll(r.Body)
	r.Body.Close()
	if err != nil {
		return nil, err
	}
	r.Body = io.NopCloser(bytes.NewReader(body))
	response, err := l.base.RoundTrip(r)
	if err != nil || !strings.Contains(string(body), "grant_type=refresh_token") {
		return response, err
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.lose == 0 {
		return response, nil
	}
	l.lose--
	response.Body.Close()
	return nil, errors.New("the connection closed before the answer arrived")
}

func TestARenewalOfADeviceLoginAcrossTheFiveMinuteSpendWindow(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name          string
		lost          int
		wantLanded    int
		wantRefreshes int
		wantTrades    int
		wantEnded     bool
	}{
		{name: "an answer lost once is sent again inside the five minutes", lost: 1, wantLanded: 1, wantRefreshes: 2, wantTrades: 1},
		{name: "a refresh token sent again after the five minutes ends the login and the renewal", lost: 2, wantRefreshes: 3, wantEnded: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			key := testKey(t)
			broker := &spendWindowBroker{now: time.Date(2040, 1, 2, 0, 0, 0, 0, time.UTC), current: "fixture-refresh-first"}
			server := httptest.NewServer(broker)
			t.Cleanup(server.Close)
			path := filepath.Join(t.TempDir(), "device-login.json")
			writeDeviceLoginSpendFile(t, path, key, deviceLoginCorpusFields{
				CredentialID: "fixture-login", RefreshToken: "fixture-refresh-first", ExpiresAt: time.Now().Add(time.Hour), Broker: server.URL,
			})
			refreshing := &http.Client{Transport: &answerLosingTransport{base: server.Client().Transport, lose: row.lost}}
			identity, err := NewDeviceLoginIdentity(path, cipheraddr.New(server.URL), refreshing)
			if err != nil {
				t.Fatalf("NewDeviceLoginIdentity: %v", err)
			}
			ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
			defer cancel()
			var waits int
			client, err := New(Config{
				BrokerURL: cipheraddr.New(server.URL), Key: key, Subject: identity, Session: "fixture-session", HTTP: server.Client(),
				After: func(time.Duration) <-chan time.Time {
					if ctx.Err() != nil {
						return make(chan time.Time)
					}
					waits++
					if waits > 1 {
						cancel()
						return make(chan time.Time)
					}
					broker.advance(6 * time.Minute)
					fired := make(chan time.Time, 1)
					fired <- time.Now()
					return fired
				},
			})
			if err != nil {
				t.Fatalf("New: %v", err)
			}
			landed := 0
			err = client.Run(ctx, func(context.Context, *Token) error {
				landed++
				cancel()
				return nil
			})
			refreshes, trades, ended := broker.counts()
			if landed != row.wantLanded || refreshes != row.wantRefreshes || trades != row.wantTrades || ended != row.wantEnded {
				t.Fatalf("Run handed over %d tokens after %d refreshes and %d trades, and the broker ended the login: %v; want %d, %d, %d and %v",
					landed, refreshes, trades, ended, row.wantLanded, row.wantRefreshes, row.wantTrades, row.wantEnded)
			}
			if !row.wantEnded {
				if err != nil {
					t.Fatalf("Run = %v, want no error once its caller stopped it", err)
				}
				current, _ := broker.afterEnded()
				kept, err := readDeviceLogin(path)
				if err != nil || kept.refreshToken != current {
					t.Fatalf("the login file does not hold the broker's current refresh token: %v", err)
				}
				return
			}
			if !errors.Is(err, ErrDeviceLoginEnded) || !IsFinalRefusal(err) || waits != 1 {
				t.Fatalf("Run = %v after %d waits; want the final ErrDeviceLoginEnded after the one wait before the refresh that ended the login", err, waits)
			}
			if token, err := client.Token(context.Background()); token != nil || !errors.Is(err, ErrDeviceLoginEnded) {
				t.Fatalf("Token after the login ended = %v, %v; want no token and ErrDeviceLoginEnded", token, err)
			}
			if _, presented := broker.afterEnded(); presented != 1 {
				t.Errorf("the client presented a refresh token %d times after the login ended, want only the one Token above", presented)
			}
		})
	}
}

func TestARenewalStopsOnceTheDeviceLoginFileHoldsAnotherLogin(t *testing.T) {
	t.Parallel()
	key := testKey(t)
	broker := &spendWindowBroker{now: time.Date(2040, 1, 2, 0, 0, 0, 0, time.UTC), current: "fixture-refresh-first"}
	server := httptest.NewServer(broker)
	t.Cleanup(server.Close)
	path := filepath.Join(t.TempDir(), "device-login.json")
	fields := deviceLoginCorpusFields{CredentialID: "fixture-login", RefreshToken: "fixture-refresh-first", ExpiresAt: time.Now().Add(time.Hour), Broker: server.URL}
	writeDeviceLoginSpendFile(t, path, key, fields)
	identity, err := NewDeviceLoginIdentity(path, cipheraddr.New(server.URL), server.Client())
	if err != nil {
		t.Fatalf("NewDeviceLoginIdentity: %v", err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var waits int
	client, err := New(Config{
		BrokerURL: cipheraddr.New(server.URL), Key: key, Subject: identity, Session: "fixture-session", HTTP: server.Client(),
		After: func(time.Duration) <-chan time.Time {
			if ctx.Err() != nil {
				return make(chan time.Time)
			}
			waits++
			if waits > 1 {
				cancel()
				return make(chan time.Time)
			}
			fired := make(chan time.Time, 1)
			fired <- time.Now()
			return fired
		},
	})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	landed := 0
	err = client.Run(ctx, func(context.Context, *Token) error {
		landed++
		writeDeviceLoginSpendFile(t, path, testKey(t), fields)
		return nil
	})
	if landed != 1 || !errors.Is(err, ErrDeviceLoginReplaced) || !IsFinalRefusal(err) || waits != 1 {
		t.Fatalf("Run = %v after %d tokens and %d waits; want the final ErrDeviceLoginReplaced after the first token and its one wait", err, landed, waits)
	}
}
