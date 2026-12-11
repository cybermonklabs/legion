package daemon

//ci:reads packages/daemon/internal/notify/testdata/publish/*.json readCapturedPublishAnswer replays the captured answers of the publish route for TestAnOwnerStepTheListenerMayHaveStoredIsRetriedUnderItsKey

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

// capturedPublishAnswers is where the captured answers of the listener's publish route to the
// owner-step's request are (internal/notify/testdata/publish/README.md).
const capturedPublishAnswers = "../notify/testdata/publish"

// capturedPublishAnswer is the answer the fixture of id captured: its status, its headers and its
// body, as the listener wrote them.
type capturedPublishAnswer struct {
	Status  int               `json:"status"`
	Headers map[string]string `json:"headers"`
	Body    string            `json:"body"`
}

func readCapturedPublishAnswer(t *testing.T, id string) capturedPublishAnswer {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join(capturedPublishAnswers, id+".json"))
	if err != nil {
		t.Fatalf("read the captured answer %s: %v", id, err)
	}
	var fixture struct {
		Response capturedPublishAnswer `json:"response"`
	}
	if err := json.Unmarshal(raw, &fixture); err != nil {
		t.Fatalf("decode the captured answer %s: %v", id, err)
	}
	return fixture.Response
}

// replayListener is a stand-in listener that answers each publish with the next captured answer
// of its list, as the listener wrote it, and records the dedupe key of each publish it took.
type replayListener struct {
	mu      sync.Mutex
	answers []capturedPublishAnswer
	keys    []string
}

func (l *replayListener) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	var body struct {
		DedupeKey string `json:"dedupe_key"`
	}
	raw, err := io.ReadAll(r.Body)
	if err != nil || r.URL.Path != "/v1/messages/publish" || json.Unmarshal(raw, &body) != nil {
		http.Error(w, "the stand-in takes a publish alone", http.StatusTeapot)
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if len(l.answers) == 0 {
		http.Error(w, "the stand-in has no answer left", http.StatusTeapot)
		return
	}
	answer := l.answers[0]
	l.answers = l.answers[1:]
	l.keys = append(l.keys, body.DedupeKey)
	for name, value := range answer.Headers {
		if name != "Content-Length" {
			w.Header().Set(name, value)
		}
	}
	w.WriteHeader(answer.Status)
	_, _ = io.WriteString(w, answer.Body)
}

func (l *replayListener) published() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]string(nil), l.keys...)
}

// An owner-step row whose publish meets an answer that says the message may be stored is not
// finished: the row stays queued, marks no run told and is published again under the same dedupe
// key. A stand-in listener replays, from the captured fixtures, 503-maybe-stored-in-process,
// 503-stored-copy-unreadable, 503-stored-copy-unreadable-maybe-stored, 503-bus-unanswered and
// 504-delivery-failed, one to each run of the row by the real publisher (notify.HTTPPublisher), and
// each run is a failure the row retries on its backoff, neither finished nor held for its
// architect. The next answer, 200-duplicate, the stream's own verdict on the key it already
// stored, finishes the row and marks the run told to the holder it names. The mark is read from the
// step's latest run (record.Store.LatestRun), whose record holds whom its owner-step reached.
//
// The control: the parser that reads every refusal that names no holder as notify.ErrNoHolder
// holds the row for its architect at the first 503, which is a wait, not a failure retried.
func TestAnOwnerStepTheListenerMayHaveStoredIsRetriedUnderItsKey(t *testing.T) {
	t.Parallel()
	base := time.Now().UTC().Truncate(time.Second)
	r := newOwnersStepRig(t, ownerAt{state: supervise.StateIdle, stepped: base.Add(-3 * time.Hour), started: base.Add(-2 * time.Hour)})
	enqueueOutbox(t, r.pool, r.records, mustOutboxRow(t, r.issue.Key, ownersStepOf(), base))
	mayBeStored := []string{"503-maybe-stored-in-process", "503-stored-copy-unreadable", "503-stored-copy-unreadable-maybe-stored",
		"503-bus-unanswered", "504-delivery-failed"}
	listener := &replayListener{}
	for _, id := range append(mayBeStored, "200-duplicate") {
		listener.answers = append(listener.answers, readCapturedPublishAnswer(t, id))
	}
	server := httptest.NewServer(listener)
	t.Cleanup(server.Close)
	publisher := notify.New(server.URL, "", dispatch.DaemonSession("LEGION"))

	told := func() record.OwnerTold {
		t.Helper()
		var run record.Run
		if err := store.TransactWith(r.ctx, r.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			var found bool
			if run, found, err = r.records.LatestRun(ctx, tx, r.issue.Key, ownersStepPlace); err == nil && !found {
				err = errors.New("the store holds no run of the owner's step")
			}
			return err
		}); err != nil {
			t.Fatalf("read whom the owner-step reached: %v", err)
		}
		return run.OwnerTold
	}
	// run claims the due owner-step row at at and runs it as the outbox's lane does: the executor,
	// then the settle of what it came to. It answers the executor's error and the row's id.
	run := func(at time.Time) (int64, error) {
		t.Helper()
		row := claimDueOutboxRow(t, r.pool, r.records, at)
		runner := r.runner(&heldClock{at: at}, publisher)
		err := runner.execute(r.ctx, row)
		runner.settle(r.ctx, row, err)
		return row.ID, err
	}

	at := base
	var key string
	for i, id := range mayBeStored {
		rowID, err := run(at)
		if i == 0 {
			key = record.OutboxKey(rowID)
		}
		if err == nil || errors.Is(err, wait.ErrWaiting) {
			t.Fatalf("the publish that met %s came to %v, want a failure the row retries, not a finish or a wait for its architect", id, err)
		}
		if queued, _ := r.told(); queued != 1 {
			t.Fatalf("after %s %d owner-steps are queued, want the row still queued", id, queued)
		}
		if mark := told(); mark != (record.OwnerTold{}) {
			t.Fatalf("after %s the run is marked told to %+v, want no mark", id, mark)
		}
		at = at.Add(time.Hour)
	}
	if _, err := run(at); err != nil {
		t.Fatalf("the publish that met 200-duplicate = %v, want it told", err)
	}
	if queued, _ := r.told(); queued != 0 {
		t.Fatalf("after 200-duplicate %d owner-steps are queued, want the row finished", queued)
	}
	if mark := told(); mark.Session != "ses_capture_holder" {
		t.Fatalf("after 200-duplicate the run is marked told to %+v, want the holder the answer names", mark)
	}
	keys := listener.published()
	if len(keys) != len(mayBeStored)+1 {
		t.Fatalf("the row was published %d times, want %d", len(keys), len(mayBeStored)+1)
	}
	for i, published := range keys {
		if published != key {
			t.Fatalf("publish %d went under the key %q, want the row's own %q every time: %v", i+1, published, key, keys)
		}
	}
}
