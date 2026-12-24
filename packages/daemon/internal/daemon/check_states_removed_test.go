package daemon

import (
	"context"
	"encoding/json"
	"net/http"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/testwait"
	"github.com/sjawhar/legion/daemon/internal/treelock"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

func TestTheDaemonBecomesReadyWithoutReadingTheCheckStateBacklog(t *testing.T) {
	t.Parallel()
	const backlog = 40_000
	status := workflow.PhaseStatus(phase.Testing)
	atCatchUp := make(chan time.Time, 1)
	serving := make(chan struct{})
	type historyRead struct {
		at          time.Time
		query       string
		beforeReady bool
		err         error
	}
	history := make(chan historyRead, 1)
	var board *liveDispatch
	var holdBarrier func() error
	cfg := workflowConfigOn(t, workflowNATS(t), func(t *testing.T, project string) string {
		key := project + "-1"
		path := "/api/v1/issues/" + key + "/events"
		board = newLiveDispatch(t, project)
		board.listing()
		board.show(key, status)
		board.sequence(key, "U", backlog)
		board.logEvents(key, unreadCheckStateEvents(t, key, backlog)...)
		board.startCountingReads()
		return dispatchBoard(t, func(w http.ResponseWriter, req *http.Request) {
			if req.Method != http.MethodGet || req.URL.Path != path {
				board.ServeHTTP(w, req)
				return
			}
			read := historyRead{at: time.Now(), query: req.URL.RawQuery, beforeReady: true}
			select {
			case <-serving:
				read.beforeReady = false
			default:
			}
			read.err = holdBarrier()
			board.ServeHTTP(w, req)
			select {
			case history <- read:
			default:
			}
		})
	})
	key := cfg.Project + "-1"
	path := "/api/v1/issues/" + key + "/events"
	pool := isolatedOutboxPool(t)
	cfg.PostgresDSN = pool.Config().ConnString()
	holdBarrier = sync.OnceValue(func() error {
		ctx := testwait.Context(t)
		tx, err := pool.BeginTx(pg.InClass(ctx, pg.ClassFacts), pgx.TxOptions{})
		if err != nil {
			return err
		}
		t.Cleanup(func() { _ = tx.Rollback(context.Background()) })
		return treelock.HoldExclusiveForTests(ctx, tx, cfg.Project)
	})
	ctx := testwait.Context(t)
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		issue := record.Issue{
			Key: key, Tree: key, Project: cfg.Project, Title: key, Generation: 1,
			Status: status, DispatchStatus: status, Rank: "U", HandedOver: true,
			Repo: liveRepo, DefaultBranch: "main", GitHubRepo: liveRepo, LastDispatchSeq: backlog,
		}
		if _, err := seedIssueAt(ctx, tx, records, issue, phase.Testing); err != nil {
			return err
		}
		if err := records.PutSlot(ctx, tx, record.Slot{Issue: key, Index: 0, AdmittedAt: time.Now().UTC()}); err != nil {
			return err
		}
		if err := openTreeTx(ctx, tx, cfg.Project, key); err != nil {
			return err
		}
		return records.SetCaughtUp(ctx, tx, key, backlog)
	})

	o := fakeRuntime(fake.NewRuntime(), &built{})
	o.workflowTokens = &workflowTokenRecorder{}
	o.githubAPI = repositoriesGitHub(t)
	o.owedRest = testOwedPassRest
	o.holdCatchUp = func(context.Context) { atCatchUp <- time.Now() }
	o.beforeServingLatched = func(context.Context) { close(serving) }
	cancel, done, logs := runLogging(t, cfg, o)
	exited := false
	t.Cleanup(func() {
		if !exited {
			stopRun(t, cancel, done, logs, stopHangGuard(stopBudget))
		}
		if t.Failed() {
			t.Logf("the daemon's log:\n%s", logs.String())
		}
	})
	var began time.Time
	select {
	case began = <-atCatchUp:
	case err := <-done:
		exited = true
		t.Fatalf("daemon exited before boot catch-up: %v", err)
	case <-ctx.Done():
		t.Fatalf("daemon never reached boot catch-up: %v", ctx.Err())
	}

	probe, cancelProbe := context.WithDeadline(ctx, began.Add(bootTimeout))
	defer cancelProbe()
	t.Logf("Dispatch issue %s has %d check-state events", key, backlog)
	select {
	case read := <-history:
		if read.err != nil {
			t.Fatalf("hold the real PostgreSQL fact barrier for the history reader: %v", read.err)
		}
		select {
		case <-serving:
			t.Fatalf("daemon started serving with its check-state fact unable to enter the held PostgreSQL barrier")
		case <-probe.Done():
			t.Fatalf("not Ready after %s: daemon requested %s?%s after %s (before Ready: %t); %d history reads for %d fixture events",
				time.Since(began).Round(time.Millisecond), path, read.query, read.at.Sub(began).Round(time.Millisecond), read.beforeReady, board.pathReads(path), backlog)
		}
	case <-serving:
	case err := <-done:
		exited = true
		t.Fatalf("daemon exited %s after the boot catch-up gate: %v", time.Since(began).Round(time.Millisecond), err)
	case <-probe.Done():
		t.Fatalf("daemon did not reach Ready by the boot catch-up deadline (%s elapsed, %d history reads): %v",
			time.Since(began).Round(time.Millisecond), board.pathReads(path), probe.Err())
	}

	transport := &http.Transport{}
	defer transport.CloseIdleConnections()
	d := &daemon{base: cfg.DaemonURL, client: &http.Client{Transport: transport}}
	deadline, _ := probe.Deadline()
	if !testwait.Holds(time.Until(deadline), testwait.Poll, func() bool {
		return getStatus(probe, d, "/readyz") == http.StatusOK
	}) {
		t.Fatalf("GET /readyz did not answer 200 by the boot catch-up deadline (%s elapsed, %d history reads)",
			time.Since(began).Round(time.Millisecond), board.pathReads(path))
	}
	reads := board.pathReads(path)
	t.Logf("GET /readyz answered 200 %s after the boot catch-up gate; %d fixture events, %d history reads",
		time.Since(began).Round(time.Millisecond), backlog, reads)
	if reads != 0 {
		t.Fatalf("daemon read the event history of %s before the readiness check completed; want no history reads", key)
	}
}

func unreadCheckStateEvents(t *testing.T, issue string, count int) []json.RawMessage {
	t.Helper()
	encoded, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "dispatch-events", "check-state-changed.json"))
	if err != nil {
		t.Fatalf("read the shared check-state event fixture: %v", err)
	}
	var fixture struct {
		Type      string         `json:"type"`
		Actor     dispatch.Actor `json:"actor"`
		CheckForm map[string]any `json:"check_form"`
	}
	if err := json.Unmarshal(encoded, &fixture); err != nil {
		t.Fatalf("decode the shared check-state event fixture: %v", err)
	}
	if fixture.Type != "check.state_changed" || fixture.CheckForm == nil {
		t.Fatal("the shared check-state event fixture does not contain a check.state_changed check form")
	}
	payload := fixture.CheckForm
	payload["issue"], payload["repo"] = issue, liveRepo
	events := make([]json.RawMessage, count)
	for i := range events {
		seq := int64(i + 1)
		payload["serial"] = seq
		if seq%2 == 0 {
			payload["state"], payload["reason"] = "yes", ""
		} else {
			payload["state"], payload["reason"] = "no", "fail"
		}
		events[i] = issueEvent(issue, seq, fixture.Type, fixture.Actor, payload)
	}
	return events
}
