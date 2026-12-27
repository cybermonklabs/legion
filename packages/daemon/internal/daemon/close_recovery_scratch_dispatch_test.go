package daemon

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/http/httputil"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/workflow"
	"github.com/sjawhar/legion/daemon/internal/workflow/workflowtest"
)

func TestAHeldCloseSurvivesALostFirstRefusal(t *testing.T) {
	t.Parallel()
	for _, fault := range []string{"lost refusal", "stopped after decode"} {
		t.Run(fault, func(t *testing.T) {
			ctx := t.Context()
			d := startScratchDispatchOn(t, scratchDispatchOptions{env: []string{"DISPATCH_EXACT_EDIT_OFFERS=on"}})
			issue := scratchExactIssue(t, d, "LEGION", nil)
			key := issue.Key
			ask := scratchExactOffer(t, d.base, key)
			guard := closeRecoveryBasis(t, d, key, ask)
			client := closeRecoveryClient(d.base, d.token)
			pool, records := isolatedOutboxPool(t), record.NewStore()
			engine := workflow.New(records, workflow.Config{Project: "LEGION", Repositories: testRepositories, Linger: time.Hour}, quietLogger(), workflowtest.Core)
			architectClosesTheRoot(t, pool, records, engine, key, d.base)
			var row record.OutboxRow
			if err := pool.QueryRow(ctx, `select id from outbox where issue=$1 and kind='dispatch_status'`, key).Scan(&row.ID); err != nil {
				t.Fatal(err)
			}
			generation := recordOf(t, pool, records, key).Generation
			before, err := client.Approval(ctx, issue.PrimaryArtifactID)
			if err != nil || !before.Stands() {
				t.Fatalf("read the original approved specification: %v", err)
			}
			proxy, writes := closeRecoveryProxy(t, d.base, key, pool, row.ID, fault == "lost refusal")
			now := time.Now().UTC()
			newRunner := func() *outbox {
				worker := closeRecoveryWorker(pool, records, proxy.URL, d.token)
				worker.handlers = []intake.Handler{engine}
				worker.now, worker.coreNow = func() time.Time { return now }, func() time.Time { return now }
				return worker
			}
			var child closeRecoveryChildReport
			if fault == "lost refusal" {
				if err := newRunner().runRow(ctx, row); err != nil {
					t.Fatal(err)
				}
			} else {
				child = stopCloseRecoveryChild(t, pool, proxy.URL, d.token, row.ID, guard)
			}
			first := writes()
			if len(first) != 1 || first[0].reply != http.StatusConflict || first[0].code != dispatch.ExactOfferOpen ||
				first[0].guard != guard || first[0].lease == "" || first[0].sequence == 0 || first[0].guarded || first[0].status != "done" ||
				first[0].dropped != (fault == "lost refusal") {
				t.Fatalf("first real Dispatch write did not establish the planted boundary: %+v", first)
			}
			var saved bool
			var lease string
			var due time.Time
			var attempts int
			if err := pool.QueryRow(ctx, `select payload ? 'exactClose', lease_token, next_at, attempts from outbox where id=$1`, row.ID).
				Scan(&saved, &lease, &due, &attempts); err != nil {
				t.Fatalf("read the original owed close after the fault: %v", err)
			}
			if saved || len(closeRecoveryCloseEvents(t, client, key)) != 0 {
				t.Fatal("the planted fault left a saved hold or a Dispatch close")
			}
			if fault == "lost refusal" {
				if lease != "" || attempts != 1 || !due.After(now) {
					t.Fatalf("the transport error did not release the lease and schedule a retry: lease held=%t attempts=%d", lease != "", attempts)
				}
				now = due.Add(time.Microsecond)
			} else if lease != child.Lease || first[0].lease != child.Lease || attempts != 0 {
				t.Fatal("the child did not leave the same unsettled lease it held at the first Dispatch write")
			}
			t.Logf("%s reached upstream 409 EXACT_OFFER_OPEN for %s, ask %s, sequence %d; original row %d has no saved hold", fault, key, ask, first[0].sequence, row.ID)

			answerCloseRecoveryOffer(t, d, ask)
			after, err := client.Approval(ctx, issue.PrimaryArtifactID)
			if err != nil || !after.Stands() || after.LatestVersion <= before.LatestVersion {
				t.Fatalf("the exact edit did not advance the approved specification: %d to %d, %v", before.LatestVersion, after.LatestVersion, err)
			}
			reading, err := client.IssueRow(ctx, key)
			if err != nil || reading.Status != "in_progress" || reading.LastSeq <= first[0].sequence ||
				recordOf(t, pool, records, key).Generation != generation || len(closeRecoveryCloseEvents(t, client, key)) != 0 {
				t.Fatalf("the edit must advance Dispatch while the issue stays open in the same workflow generation: status=%s seq=%d generation=%d, %v", reading.Status, reading.LastSeq, generation, err)
			}
			if child.Lease != "" {
				now = time.Now().UTC()
				expired, err := pool.Exec(ctx, `update outbox set lease_until=$3 where id=$1 and lease_token=$2`, row.ID, child.Lease, now.Add(-time.Second))
				if err != nil || expired.RowsAffected() != 1 {
					t.Fatalf("expire only the killed child's lease: %v", err)
				}
			}
			replacement := newRunner()
			if err := replacement.runRow(ctx, row); err != nil {
				t.Fatal(err)
			}
			closed := closeRecoveryCloseEvents(t, client, key)
			if len(closed) == 0 {
				if got := dispatchStatusOf(t, d.base, d.token, key); got != "in_progress" {
					t.Fatalf("the takeover changed Dispatch to %s without a close event", got)
				}
				return
			}
			landed := writes()
			if len(landed) != 2 || landed[1].sequence != reading.LastSeq || landed[1].reply != http.StatusOK ||
				landed[1].status != "done" || landed[1].guarded || landed[1].lease == "" || landed[1].lease == landed[0].lease ||
				len(closed) != 1 || closed[0].seq <= landed[1].sequence || dispatchStatusOf(t, d.base, d.token, key) != "done" {
				t.Fatalf("close event did not match the baseline takeover's unguarded PATCH under a new lease: replies=%+v events=%+v", landed, closed)
			}
			t.Fatalf("%s: the takeover closed %s %d time(s) after the planted fault; want 0", fault, key, len(closed))
		})
	}
}

func closeRecoveryBasis(t *testing.T, d *scratchDispatch, key, ask string) dispatch.ExactCloseGuard {
	t.Helper()
	var read struct {
		Close struct {
			Guard dispatch.ExactCloseGuard `json:"guard"`
			State string                   `json:"state"`
		} `json:"exact_close"`
	}
	dispatchCall(t, d.base, http.MethodGet, "/api/v1/asks/"+ask+"?close_basis=true", nil, &read)
	if read.Close.State != "waiting" || read.Close.Guard.AskID != ask || read.Close.Guard.Issue != key || read.Close.Guard.Basis == "" {
		t.Fatal("Dispatch did not expose the original held ask and basis")
	}
	return read.Close.Guard
}

func answerCloseRecoveryOffer(t *testing.T, d *scratchDispatch, ask string) {
	t.Helper()
	dispatchCall(t, d.base, http.MethodPost, "/api/v1/asks/"+ask+"/answer", map[string]any{
		"selected": []string{"Split"}, "expected_edited_at": nil, "exact_edit_version": 1,
	}, nil)
}

func closeRecoveryClient(base, token string) *dispatch.HTTPClient {
	return dispatch.New(base, api.DaemonAPIVersion(), dispatch.BearerTransport(token, nil))
}

func closeRecoveryWorker(pool *store.Pool, records record.Store, base, token string) *outbox {
	return &outbox{dispatchProject: "LEGION", pool: pool, records: records,
		dispatch: closeRecoveryClient(base, token), now: time.Now, log: quietLogger(),
		owedDelivered: tellCoreNothing, corePoint: refuseCorePoint, coreNow: time.Now}
}

func closeRecoveryCloseEvents(t *testing.T, client *dispatch.HTTPClient, issue string) []loggedEvent {
	t.Helper()
	var result []loggedEvent
	for _, event := range loggedEventsAfter(t, client, issue, 0) {
		if event.kind == "issue.closed" {
			result = append(result, event)
		}
	}
	return result
}

type closeRecoveryWrite struct {
	status, code, lease string
	sequence            int64
	reply               int
	guard               dispatch.ExactCloseGuard
	guarded, dropped    bool
}

func closeRecoveryProxy(t *testing.T, base, issue string, pool *store.Pool, row int64, drop bool) (*httptest.Server, func() []closeRecoveryWrite) {
	t.Helper()
	upstream, err := url.Parse(base)
	if err != nil {
		t.Fatal(err)
	}
	proxy := httputil.NewSingleHostReverseProxy(upstream)
	var mu sync.Mutex
	var writes []closeRecoveryWrite
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if !(req.Method == http.MethodPatch && req.URL.Path == "/api/v1/issues/"+issue) &&
			!(req.Method == http.MethodPost && req.URL.Path == "/api/v2/issues/"+issue+"/status-writes") {
			proxy.ServeHTTP(w, req)
			return
		}
		body, err := io.ReadAll(req.Body)
		if err != nil {
			http.Error(w, "read fixture request", http.StatusBadGateway)
			return
		}
		_ = req.Body.Close()
		req.Body = io.NopCloser(bytes.NewReader(body))
		var input struct {
			Status   string          `json:"status"`
			Sequence int64           `json:"expected_sequence"`
			Guard    json.RawMessage `json:"exact_close"`
		}
		if json.Unmarshal(body, &input) != nil {
			http.Error(w, "decode fixture request", http.StatusBadGateway)
			return
		}
		write := closeRecoveryWrite{status: input.Status, sequence: input.Sequence, guarded: len(input.Guard) > 0}
		if err := pool.QueryRow(req.Context(), `select lease_token from outbox where id=$1`, row).Scan(&write.lease); err != nil {
			http.Error(w, "read fixture lease", http.StatusBadGateway)
			return
		}
		answer := httptest.NewRecorder()
		proxy.ServeHTTP(answer, req)
		write.reply = answer.Code
		if answer.Code == http.StatusConflict {
			var refusal struct {
				Code  string                   `json:"code"`
				Guard dispatch.ExactCloseGuard `json:"exact_offer"`
			}
			if json.Unmarshal(answer.Body.Bytes(), &refusal) == nil {
				write.code, write.guard = refusal.Code, refusal.Guard
			}
		}
		mu.Lock()
		write.dropped = len(writes) == 0 && drop && write.code == dispatch.ExactOfferOpen
		writes = append(writes, write)
		mu.Unlock()
		if write.dropped {
			breakConnection(w)
			return
		}
		for key, values := range answer.Header() {
			w.Header()[key] = values
		}
		w.WriteHeader(answer.Code)
		_, _ = w.Write(answer.Body.Bytes())
	}))
	t.Cleanup(server.Close)
	return server, func() []closeRecoveryWrite {
		mu.Lock()
		defer mu.Unlock()
		return append([]closeRecoveryWrite(nil), writes...)
	}
}
