package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/runtime"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestStateFlowRunsFromOneSnapshot(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	ctx := t.Context()
	const key, project = "LEGION-301", "LEGION"
	const before, after = "acme/widgets", "acme/corrected"
	at := observedAt.Add(-time.Hour)
	var id int64
	r.commit(t, r.scoped, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return tx.QueryRow(ctx, `insert into flow_runs (project, issue, began_at, began_by, delivered_at, delivery_repo, delivery_pr_repo, delivery_pr_number)
			values ($1, $2, $3, 'admission', $3, $4, $4, 11) returning id`, project, key, at, before).Scan(&id)
	})
	tx, err := r.claims.Pool().BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = tx.Rollback(ctx) }()
	var original string
	if err := tx.QueryRow(ctx, `select repo from issues where key=$1`, key).Scan(&original); err != nil || original != before {
		t.Fatalf("repository in the first snapshot: got %q (%v), want %q", original, err, before)
	}
	r.commit(t, r.scoped, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		_, err := tx.Exec(ctx, `update issues set repo=$2 where key=$1`, key, after)
		return err
	})
	assert := func(tx pgx.Tx, wantRepo string) {
		t.Helper()
		state, _, err := r.src.State(ctx, tx)
		if err != nil {
			t.Fatal(err)
		}
		body, err := json.Marshal(state)
		if err != nil {
			t.Fatal(err)
		}
		var served struct {
			Admission struct {
				Flow struct {
					Runs []struct {
						ID           int64
						Repo         string
						DeliveryRepo string
					}
					Repositories []struct {
						Repo      string
						InFlight  int
						Delivered int
					}
				}
			}
		}
		if err := json.Unmarshal(body, &served); err != nil {
			t.Fatal(err)
		}
		flow := served.Admission.Flow
		if len(flow.Runs) != 1 || flow.Runs[0].ID != id || flow.Runs[0].Repo != wantRepo || flow.Runs[0].DeliveryRepo != before {
			t.Fatalf("snapshot's flow runs: got %+v, want ID %d with repo %s and deliveryRepo %s", flow.Runs, id, wantRepo, before)
		}
		inFlight, delivered := map[string]int{}, map[string]int{}
		for _, reading := range flow.Repositories {
			inFlight[reading.Repo], delivered[reading.Repo] = reading.InFlight, reading.Delivered
		}
		if inFlight[wantRepo] != 1 || delivered[before] != 1 || delivered[after] != 0 || (wantRepo == after && inFlight[before] != 0) {
			t.Fatalf("snapshot's flow readings: got in-flight %v and delivered %v, want one in-flight in %s and one delivered in %s",
				inFlight, delivered, wantRepo, before)
		}
	}
	assert(tx, before)
	r.readOnly(t, func(_ context.Context, fresh pgx.Tx) { assert(fresh, after) })
}

func TestStateFlowSnapshotRetriesAcrossFollowCommit(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	const key, project, before, after = "LEGION-301", "LEGION", "acme/widgets", "acme/corrected"
	r.commit(t, r.scoped, func(ctx context.Context, tx pgx.Tx, _ record.Store) error {
		_, err := tx.Exec(ctx, `insert into flow_runs (project, issue, began_at, began_by) values ($1, $2, $3, 'admission')`,
			project, key, observedAt.Add(-time.Hour))
		return err
	})
	d := flowBlockedListing{
		started: make(chan struct{}), release: make(chan struct{}),
		finish: func() {
			r.commit(t, r.scoped, func(ctx context.Context, tx pgx.Tx, records record.Store) error {
				_, err := records.CorrectIssueRepository(ctx, tx, key, after, "main", after, observedAt)
				return err
			})
		},
	}
	w := &workflowRuntime{pool: r.claims.Pool(), records: r.scoped, dispatchProject: project, dispatch: d, log: quietLogger()}
	w.requestFollowOf(key)
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan struct{})
	go func() {
		defer close(done)
		w.followRecorded(ctx)
	}()
	testwait.Receive(t, "the follow entered its listing", d.started)
	r.src.flowReasons = w.flowReadingReasons
	r.src.flowVersion = w.flowSnapshotVersion
	var boundary sync.Once
	r.src.now = func() time.Time {
		boundary.Do(func() {
			close(d.release)
			testwait.Receive(t, "the follow committed the correction and cleared its marker", done)
		})
		return observedAt
	}
	server := api.NewServer("127.0.0.1", 0, api.Options{
		State: r.src, StateTransactions: r.claims.Pool(), OperatorToken: testOperatorToken, Log: quietLogger(),
	}).Handler
	req := httptest.NewRequest(http.MethodGet, "/legion/v1/state", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, req)
	if response.Code != http.StatusOK {
		t.Fatalf("flow state: got HTTP %d, want 200: %s", response.Code, response.Body)
	}
	var state api.State
	if err := json.Unmarshal(response.Body.Bytes(), &state); err != nil {
		t.Fatal(err)
	}
	flow := state.Admission.Flow
	if flow == nil || len(flow.Runs) != 1 || flow.Runs[0].Repo != after {
		t.Fatalf("run after the follow committed %s → %s: got %+v, want a fresh snapshot in %s", before, after, flow, after)
	}
	for _, reading := range flow.Repositories {
		if reading.Repo == after && reading.InFlight == 1 && len(reading.Reasons) == 0 {
			return
		}
	}
	t.Fatalf("reading after the follow commit: got %+v, want one known in-flight run in %s", flow.Repositories, after)
}

type recordReadCounter struct {
	*source
	reads int
}

func (s *recordReadCounter) Record(ctx context.Context, tx pgx.Tx, key string, caller *runtime.CallerPod) (api.State, []supervise.Claim, error) {
	s.reads++
	return s.source.Record(ctx, tx, key, caller)
}

func TestIssueRecordDoesNotRetryForChangingFlowReasons(t *testing.T) {
	t.Parallel()
	r := newObservedRig(t)
	src := &recordReadCounter{source: r.src}
	var version uint64
	src.flowVersion = func() [2]uint64 {
		version++
		return [2]uint64{version}
	}
	server := api.NewServer("127.0.0.1", 0, api.Options{
		State: src, StateTransactions: r.claims.Pool(), OperatorToken: testOperatorToken, Log: quietLogger(),
	}).Handler
	req := httptest.NewRequest(http.MethodGet, "/legion/v1/issues/LEGION-301/record", nil).WithContext(t.Context())
	req.Header.Set("Authorization", "Bearer "+testOperatorToken)
	response := httptest.NewRecorder()
	server.ServeHTTP(response, req)
	if response.Code != http.StatusOK || src.reads != 1 {
		t.Fatalf("record during flow reason changes: got HTTP %d, %d reads; want HTTP 200, one read: %s", response.Code, src.reads, response.Body)
	}
}
