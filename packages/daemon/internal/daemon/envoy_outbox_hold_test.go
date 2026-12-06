package daemon

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func TestTheOutboxKeepsAListenerPublicationUntilAStateReadPermitsIt(t *testing.T) {
	t.Parallel()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	registerProjectControllerAs(t, pool.Config().ConnString(), "priv", envoyCaptureSession)
	var requests, publishes atomic.Int64
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests.Add(1)
		if r.Header.Get("Authorization") != "Bearer rotated-platform" {
			t.Error("the recovered row did not present the current platform credential")
		}
		switch r.URL.Path {
		case "/v1/roles/" + envoyCaptureRole:
			io.WriteString(w, `{"holder":"ses_daemon_capture","last_seen":1}`)
		case "/v1/messages/publish":
			publishes.Add(1)
			io.WriteString(w, `{"holder":"ses_daemon_capture"}`)
		default:
			t.Errorf("unlisted listener request %s %s", r.Method, r.URL)
		}
	}))
	defer server.Close()
	state := dispatch.PrivacyPublic
	gate := privacy.New("PRIV", privacyStateReader(func(context.Context, string) (dispatch.Privacy, error) {
		return dispatch.Privacy{Project: "PRIV", State: state}, nil
	}), privacy.Options{})
	file := filepath.Join(t.TempDir(), "platform")
	cfg := config.Config{DispatchURL: "https://dispatch.invalid", EnvoyURL: server.URL, EnvoyDaemonTokenFile: file}
	p := plan{project: "priv", privacy: gate, secrets: map[string]string{"ENVOY_TOKEN": "shared"}}
	clock := time.Now().UTC()
	runner := &outbox{pool: pool, records: records, project: "priv", dispatchProject: "PRIV", notices: p.envoyPublisher(cfg, quietLogger()), log: quietLogger(), now: func() time.Time { return clock }}
	row := mustOutboxRow(t, "PRIV-2", record.ControllerNotice{Kind: "held", Role: claim.RolePlanner, Phase: phase.Planning}, clock)
	enqueueOutbox(t, pool, records, row)
	attempt := func() {
		t.Helper()
		if err := runner.RunOnce(t.Context()); err != nil {
			t.Fatal(err)
		}
		if got := outboxRows(t, pool); got != 1 {
			t.Fatalf("held row count = %d, want the original row kept", got)
		}
		if got := requests.Load(); got != 0 {
			t.Fatalf("held row sent %d listener requests", got)
		}
		clock = clock.Add(record.RetryBackoffMost + time.Second)
	}
	attempt() // Before the first answer, even the controller role read must not consume the row.
	state = dispatch.PrivacyPrivate
	gate.Refresh(t.Context())
	attempt() // The state is known, but the named file does not exist yet.
	if err := os.WriteFile(file, []byte("rotated-platform\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := runner.RunOnce(t.Context()); err != nil {
		t.Fatal(err)
	}
	if got := outboxRows(t, pool); got != 0 {
		t.Fatalf("delivered row count = %d, want no row", got)
	}
	if got := publishes.Load(); got != 1 {
		t.Fatalf("recovered row published %d times, want once", got)
	}
}

// A held row must not reach an executor that would expire or finish an old message. An invalid
// payload also proves the state hold precedes payload decoding, not merely the final HTTP call.
func TestTheUnreadListenerHoldPrecedesEveryPublicationExecutor(t *testing.T) {
	t.Parallel()
	gate := privacy.New("PRIV", privacyStateReader(func(context.Context, string) (dispatch.Privacy, error) {
		return dispatch.Privacy{}, errors.New("unavailable")
	}), privacy.Options{})
	p := plan{privacy: gate}
	runner := &outbox{notices: p.envoyPublisher(config.Config{DispatchURL: "https://dispatch.invalid"}, quietLogger())}
	for _, kind := range []record.OutboxKind{record.OutboxKindNotice, record.OutboxKindControllerNotice, record.OutboxKindRoleMessage,
		record.OutboxKindPhaseEnded, record.OutboxKindHookPrompt, record.OutboxKindUpdateAsk, record.OutboxKindMergeQueueRemoval,
		record.OutboxKindMergeForward, record.OutboxKindStateChange, record.OutboxKindStateAdmission, record.OutboxKindStateBoot} {
		t.Run(string(kind), func(t *testing.T) {
			row := record.OutboxRow{Kind: kind, CreatedAt: time.Now().Add(-24 * time.Hour)}
			err := runner.execute(t.Context(), row)
			if !errors.Is(err, notify.ErrPublishHeld) || !errors.Is(err, wait.ErrWaiting) || errors.Is(err, notify.ErrNoHolder) || permanentRefusal(row, err) {
				t.Fatalf("old publication row = %v, want a retryable hold", err)
			}
		})
	}
}
