package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/privacy"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
		clock = clock.Add(fault.BackoffMost + time.Second)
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
	t.Run("sendsAfterTheFirstRead", testEveryHeldPublicationExecutorSendsAfterTheFirstRead)
	publicationCredentialRows(t)
}

func testEveryHeldPublicationExecutorSendsAfterTheFirstRead(t *testing.T) {
	t.Parallel()
	rows := []struct {
		kind  record.OutboxKind
		queue func(*testing.T, *listenerStandIn) (*outbox, int64, string)
	}{
		{record.OutboxKindNotice, func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
			return queueNotice(t, listener, supervise.StateWorking, "ses_live")
		}},
		{record.OutboxKindControllerNotice, queueControllerNotice},
		{record.OutboxKindRoleMessage, queueRoleMessage},
		{record.OutboxKindPhaseEnded, queuePhaseEnded},
		{record.OutboxKindHookPrompt, queueHookPrompt},
		{record.OutboxKindUpdateAsk, queueUpdateAsk},
		{record.OutboxKindMergeQueueRemoval, queueMergeQueueRemoval},
		{record.OutboxKindMergeForward, queueMergeForward},
	}
	for _, payload := range []record.OutboxPayload{
		record.StateChange{Project: "LEGION", Run: stateTestRun, Issue: "LEGION-208", Changes: []record.StateFieldChange{{Field: record.StateFieldSlot, Old: json.RawMessage(`null`), New: json.RawMessage(`0`)}}},
		record.StateAdmission{Project: "LEGION", Run: stateTestRun, Admission: json.RawMessage(`{}`)},
		record.StateBoot{Project: "LEGION", Run: stateTestRun, Settings: json.RawMessage(`{}`), SchemaVersion: 20261126163320},
	} {
		rows = append(rows, struct {
			kind  record.OutboxKind
			queue func(*testing.T, *listenerStandIn) (*outbox, int64, string)
		}{payload.OutboxKind(), func(t *testing.T, listener *listenerStandIn) (*outbox, int64, string) {
			r := newStateRig(t)
			r.runner.notices = listener.publisher
			ids := r.commit(t, r.records, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				row, err := record.NewOutboxRow("LEGION", payload, time.Now())
				if err != nil {
					return err
				}
				return records.Enqueue(ctx, tx, row)
			})
			if len(ids) != 1 {
				t.Fatalf("state fixture queued %d rows, want one", len(ids))
			}
			return r.runner, ids[0], notify.StateTopic("legion")
		}})
	}
	for _, row := range rows {
		t.Run(string(row.kind), func(t *testing.T) {
			answer := `{"holder":"ses_live"}`
			switch row.kind {
			case record.OutboxKindMergeQueueRemoval, record.OutboxKindMergeForward:
				answer = `{"holder":"ses-merger"}`
			}
			listener := newListenerStandIn(t, http.StatusOK, answer)
			runner, id, _ := row.queue(t, listener)
			gate := privacy.New("LEGION", privacyStateReader(func(context.Context, string) (dispatch.Privacy, error) {
				return dispatch.Privacy{Project: "LEGION", State: dispatch.PrivacyPublic}, nil
			}), privacy.Options{})
			p := plan{privacy: gate, secrets: map[string]string{"ENVOY_TOKEN": "shared"}}
			listener.publisher.AuthenticatesWith(p.envoyCredential(config.Config{DispatchURL: "https://dispatch.invalid"}, quietLogger()))
			at := runner.now()
			runner.now = func() time.Time { return at }
			queued, found := outboxRowOf(t, runner.pool, id)
			if !found || queued.Kind != row.kind {
				t.Fatalf("queued row = %+v, found %v; want %s", queued, found, row.kind)
			}
			if err := runner.runRow(t.Context(), queued); err != nil {
				t.Fatal(err)
			}
			if _, kept := outboxRowOf(t, runner.pool, id); !kept || len(listener.publishes()) != 0 {
				t.Fatal("the pre-first-read hold dropped or published its row")
			}
			gate.Refresh(t.Context())
			at = at.Add(fault.BackoffMost + time.Second)
			if err := runner.runRow(t.Context(), queued); err != nil {
				t.Fatal(err)
			}
			if _, kept := outboxRowOf(t, runner.pool, id); kept || len(listener.publishes()) != 1 {
				t.Fatalf("released row kept %v, publishes %+v; want one delivery", kept, listener.publishes())
			}
		})
	}
}

func publicationCredentialRows(t *testing.T) {
	for _, name := range []string{"failedReadAfterTheFirstReadPublishes", "updateAskPublishesDuringClosing"} {
		t.Run(name, func(t *testing.T) {
			listener := newListenerStandIn(t, http.StatusOK, `{"holder":"ses_live"}`)
			queue := queueControllerNotice
			state := dispatch.PrivacyPublic
			if name == "updateAskPublishesDuringClosing" {
				queue, state = queueUpdateAsk, dispatch.PrivacyClosing
			}
			runner, id, _ := queue(t, listener)
			var readErr error
			since := time.Now().UTC()
			gate := privacy.New("LEGION", privacyStateReader(func(context.Context, string) (dispatch.Privacy, error) {
				return dispatch.Privacy{Project: "LEGION", State: state, ClosingSince: &since}, readErr
			}), privacy.Options{})
			gate.Refresh(t.Context())
			if name == "failedReadAfterTheFirstReadPublishes" {
				readErr = errors.New("state read unavailable")
				gate.Refresh(t.Context())
			}
			if gate.LaunchHold(t.Context()) == "" {
				t.Fatal("the control did not hold new work")
			}
			file := writeSecret(t, "platform-token", "platform")
			p := plan{privacy: gate, secrets: map[string]string{"ENVOY_TOKEN": "shared"}}
			listener.publisher.AuthenticatesWith(p.envoyCredential(config.Config{DispatchURL: "https://dispatch.invalid", EnvoyDaemonTokenFile: file}, quietLogger()))
			queued, found := outboxRowOf(t, runner.pool, id)
			if !found {
				t.Fatal("the publication fixture queued no row")
			}
			if err := runner.runRow(t.Context(), queued); err != nil {
				t.Fatal(err)
			}
			if _, kept := outboxRowOf(t, runner.pool, id); kept || len(listener.publishes()) != 1 {
				t.Fatalf("a work hold held a credentialed publication: kept %v, publishes %+v", kept, listener.publishes())
			}
		})
	}
}
