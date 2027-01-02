package apitest

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"iter"
	"maps"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/sjawhar/envoy/envoybus"
	"github.com/sjawhar/envoy/internal/dispatch/envoy"
	"github.com/sjawhar/envoy/internal/testcleanup"
	"github.com/sjawhar/envoy/listenertest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
	"github.com/sjawhar/envoy/presence"
)

// StartListener runs the real listener on the NATS server at natsURL until t ends, with its endpoints for
// Dispatch and the shared agent token token, and returns its address once it is ready.
func StartListener(t testing.TB, natsURL, token string) string {
	t.Helper()
	listener := listenertest.Start(t, listenertest.Options{
		NATSURL: natsURL, MachineID: "removal", Token: token, Env: []string{"ENVOY_DISPATCH_ENDPOINTS=on"},
	})
	listener.WaitForOutput(t, `"msg":"envoy-listener ready (NATS connected)"`)
	return listener.URL
}

// SessionsFront passes each question of a server on to the real listener, but for a change of the record of a
// session that the test refuses or holds. URL is its address for a built Dispatch with
// DISPATCH_TEST_SESSIONS_AT_ENVOY_URL, and takes no message to a session.
type SessionsFront struct {
	envoy.SessionsClient
	URL string

	mu      sync.Mutex
	refused map[string]bool
	held    map[string]chan struct{}
}

// NewSessionsFront is a front of sessions until t ends.
func NewSessionsFront(t testing.TB, sessions envoy.SessionsClient) *SessionsFront {
	t.Helper()
	front := &SessionsFront{SessionsClient: sessions, refused: map[string]bool{}, held: map[string]chan struct{}{}}
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		answer, err := front.answer(r)
		if err != nil {
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": err.Error(), "reason": listenerwire.DispatchUnavailableFailed})
			return
		}
		_ = json.NewEncoder(w).Encode(answer)
	}))
	testcleanup.Add(t, server.Close)
	front.URL = server.URL
	return front
}

func (f *SessionsFront) answer(r *http.Request) (any, error) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		return nil, err
	}
	var asked struct {
		SessionID  string   `json:"session_id"`
		SessionIDs []string `json:"session_ids"`
		Subject    string   `json:"subject"`
		Topics     []string `json:"topics"`
	}
	if err := json.Unmarshal(body, &asked); err != nil {
		return nil, err
	}
	switch question := strings.TrimPrefix(r.URL.Path, "/__envoy/"); question {
	case "unfollow":
		return f.Unfollow(r.Context(), asked.SessionID, asked.Topics, listenerwire.UnfollowAsker{Kind: listenerwire.UnfollowAskerPerson})
	case "follows":
		return f.Follows(r.Context(), asked.Subject)
	case "roles":
		return f.Roles(r.Context())
	case "read":
		var request listenerwire.SendsResolveReadRequest
		if err := json.Unmarshal(body, &request); err != nil {
			return nil, err
		}
		return f.Read(r.Context(), request)
	case "present":
		held, err := f.Present(r.Context(), asked.SessionIDs)
		if err != nil {
			return nil, err
		}
		return presenceRows(maps.Values(held))
	case "every-session":
		held, err := f.EverySession(r.Context())
		if err != nil {
			return nil, err
		}
		return presenceRows(slices.Values(held))
	default:
		return nil, fmt.Errorf("the front answers no question %q", question)
	}
}

func presenceRows(held iter.Seq[presence.SessionPresence]) ([]map[string]any, error) {
	rows := []map[string]any{}
	for session := range held {
		for _, entry := range session.Entries {
			if entry.Record == nil {
				continue
			}
			record, err := native.EncodePresence(*entry.Record)
			if err != nil {
				return nil, fmt.Errorf("encode the presence record of session %s: %w", session.SessionID, err)
			}
			rows = append(rows, map[string]any{
				"session_id": session.SessionID, "stored_at": entry.StoredAt.UnixMilli(), "record": json.RawMessage(record),
			})
		}
	}
	return rows, nil
}

// Refuse answers each change of session's record with an error, and the listener gets none.
func (f *SessionsFront) Refuse(session string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.refused[session] = true
}

// Hold keeps the next change of session's record from the listener until its caller is gone, and
// returns a channel that tells when it arrived.
func (f *SessionsFront) Hold(session string) <-chan struct{} {
	f.mu.Lock()
	defer f.mu.Unlock()
	held := make(chan struct{}, 1)
	f.held[session] = held
	return held
}

func (f *SessionsFront) Unfollow(ctx context.Context, session string, topics []string, asker listenerwire.UnfollowAsker) ([]string, error) {
	f.mu.Lock()
	refused, held := f.refused[session], f.held[session]
	f.mu.Unlock()
	switch {
	case refused:
		return nil, &envoybus.ErrUnavailable{Reason: listenerwire.DispatchUnavailableFailed, Err: errors.New("the test refuses the change")}
	case held != nil:
		held <- struct{}{}
		<-ctx.Done()
		return nil, ctx.Err()
	}
	return f.SessionsClient.Unfollow(ctx, session, topics, asker)
}
