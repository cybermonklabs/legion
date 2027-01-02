package intakelogs

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/iotest"
	"testing/synctest"
	"time"

	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/internal/intake/delivery"
	"github.com/sjawhar/envoy/internal/intake/intaketest"
	"github.com/sjawhar/envoy/internal/intake/queue"
	"github.com/sjawhar/envoy/internal/intake/reader"
	"github.com/sjawhar/envoy/internal/intake/receiver"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/stretchr/testify/require"
)

type testQueue struct {
	items chan queue.Taken
	err   error
}

func (q testQueue) Put(context.Context, delivery.Message) error { return q.err }

func (q testQueue) Take(ctx context.Context, _ int) ([]queue.Taken, error) {
	select {
	case item := <-q.items:
		return []queue.Taken{item}, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

type taken struct {
	message delivery.Message
	settled chan string
}

func (m taken) Message() delivery.Message  { return m.message }
func (m taken) Keep(context.Context) error { return nil }
func (m taken) Confirm(context.Context) error {
	m.settled <- "confirmed"
	return nil
}
func (m taken) GiveBack(context.Context, time.Duration) error {
	m.settled <- "returned"
	return nil
}

// Reader returns the records for a failing delivery's hour warning and a refused set-aside.
func Reader(t *testing.T) (hourWarning, failedWrite map[string]string) {
	t.Helper()
	const retryID = "still-failing"
	const setAsideID = "cannot-set-aside"
	logs := &logtest.Buffer{}
	clock := clocktest.New(time.Unix(1_900_000_000, 0))
	work := testQueue{items: make(chan queue.Taken, 1)}
	r := reader.New(reader.Config{
		Other:    reader.Lane{Queue: work, InHand: 1},
		Failed:   testQueue{err: errors.New("provider refused the failed write")},
		SetAside: []string{setAsideID},
		Clock:    clock,
		Logger:   slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelWarn})),
		Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusInternalServerError)
		}),
	})
	ctx, cancel := context.WithCancel(testwait.Context(t))
	done := make(chan struct{})
	go func() {
		defer close(done)
		r.Run(ctx)
	}()
	t.Cleanup(func() {
		cancel()
		testwait.Receive(t, "reader fixture stop", done)
	})
	send := func(id string) {
		msg := delivery.Stored{Route: delivery.GitHub, Body: []byte(`{}`), Received: clock.Now(),
			Header: http.Header{"X-Github-Delivery": {id}, "X-Github-Event": {"push"}}}
		item := taken{message: msg.Message(), settled: make(chan string, 1)}
		work.items <- item
		require.Equal(t, "returned", testwait.Receive(t, id+" settlement", item.settled))
	}
	send(retryID)
	require.Empty(t, logs.String(), "the first failed attempt is quiet")
	clock.Advance(time.Hour)
	send(retryID)
	hourLog := logs.String()
	hourWarning = record(t, hourLog)
	require.Equal(t, retryID, hourWarning["id"])
	send(setAsideID)
	newLog, ok := strings.CutPrefix(logs.String(), hourLog)
	require.True(t, ok)
	failedWrite = record(t, newLog)
	require.Equal(t, setAsideID, failedWrite["id"])
	return hourWarning, failedWrite
}

// Receiver returns the application log for an actual webhook refusal.
func Receiver(t *testing.T, route delivery.Route, reason receiver.Reason) map[string]string {
	t.Helper()
	var row map[string]string
	synctest.Test(t, func(t *testing.T) {
		row = receiverRefusalLog(t, route, reason)
	})
	return row
}

func receiverRefusalLog(t *testing.T, route delivery.Route, reason receiver.Reason) map[string]string {
	t.Helper()
	logs := &logtest.Buffer{}
	config := receiver.Config{
		GitHubSecret: intaketest.GitHubSecret,
		SlackSecret:  intaketest.SlackSecret,
		Logger:       slog.New(slog.NewJSONHandler(logs, nil)),
	}
	store := testQueue{}
	if reason == receiver.StoreTimeout {
		config.GitHubBound, config.SlackBound = 20*time.Millisecond, 20*time.Millisecond
		store.err = context.DeadlineExceeded
	}
	if reason == receiver.NoRoom {
		config.BodyBudget = 1
		config.RoomWait = time.Millisecond
	}
	config.CI, config.Other = store, store
	r, err := receiver.New(config)
	require.NoError(t, err)
	var request *http.Request
	if route == delivery.Slack {
		body := []byte(`{"type":"event_callback","event_id":"EvAlarmControl","event":{"type":"app_mention"}}`)
		request = intaketest.SlackRequest(t, "/webhook/slack", body, time.Now())
	} else {
		request = intaketest.GitHubRequest(t, "/webhook/github", "push", "alarm-control", []byte(`{}`), nil)
	}
	switch reason {
	case receiver.StoreError:
		request.Body = io.NopCloser(iotest.ErrReader(errors.New("cannot read request body")))
	case receiver.BadSignature:
		request.Header.Del("X-Hub-Signature-256")
		request.Header.Del("X-Slack-Signature")
	case receiver.StoreTimeout, receiver.NoRoom:
	default:
		t.Fatalf("no webhook stimulus for %q", reason)
	}
	answer := httptest.NewRecorder()
	r.Handler().ServeHTTP(answer, request)
	if reason == receiver.BadSignature {
		require.Equal(t, http.StatusUnauthorized, answer.Code)
	} else {
		require.Equal(t, http.StatusServiceUnavailable, answer.Code)
	}
	row := record(t, logs.String())
	require.Equal(t, string(route), row["route"])
	require.Equal(t, string(reason), row["reason"])
	return row
}

func record(t *testing.T, logs string) map[string]string {
	t.Helper()
	var raw map[string]any
	require.NoError(t, json.Unmarshal([]byte(strings.TrimSpace(logs)), &raw), "expected one structured log record")
	row := make(map[string]string, len(raw))
	for key, value := range raw {
		if value, ok := value.(string); ok {
			row[key] = value
		}
	}
	require.NotEmpty(t, row["msg"])
	return row
}
