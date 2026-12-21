package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/synctest"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/githubrest"
	"github.com/sjawhar/legion/daemon/internal/githubtest"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime/fake"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestBlockersWaitForDoneUntilDeployCutoverLive(t *testing.T) {
	t.Parallel()
	premature := os.Getenv("LEGION_BLOCKER_MERGE_BEFORE_CUTOVER") == "1"
	r := newBlockerCutoverLive(t, premature)
	b1, d1 := r.pair(t, "deploy-only", 1)
	b2, d2 := r.pair(t, "ledger reconciliation", 2)
	r.tick(t)
	r.wantHeld(t, d1, b1)
	r.wantHeld(t, d2, b2)

	r.mergeAttributed(t, 1)
	r.mergeAttributed(t, 2)
	r.tick(t)
	if premature {
		r.wantStarted(t, d1)
		r.wantStarted(t, d2)
	}
	t.Run("deploy-dependent-still-held-at-merge", func(t *testing.T) { r.wantHeld(t, d1, b1) })
	t.Run("code-dependent-still-held-at-merge", func(t *testing.T) { r.wantHeld(t, d2, b2) })
	if t.Failed() {
		return
	}
	if got := r.github.pullReads.Load(); got != 0 {
		t.Fatalf("read %d pull requests before the cutover", got)
	}

	setDispatchStatus(t, r.base, b1, "done")
	setDispatchStatus(t, r.base, b2, "done")
	r.tick(t)
	t.Run("deploy-dependent-starts-at-done", func(t *testing.T) { r.wantStarted(t, d1) })
	t.Run("code-dependent-starts-at-done", func(t *testing.T) { r.wantStarted(t, d2) })

	client := dispatch.New(r.base, dispatch.BearerTransport(r.token, nil))
	before, err := client.IssueRow(t.Context(), d1)
	if err != nil || before.LastSeq == 0 || !slices.Equal(before.BlockedBy, []string{b1}) {
		t.Fatalf("read before deploy-only link removal: %+v, %v", before, err)
	}
	dispatchCall(t, r.base, http.MethodPatch, "/api/v1/issues/"+d1, map[string]any{
		"blocked_by": []string{}, "expected_sequence": before.LastSeq,
	}, nil)
	after, err := client.IssueRow(t.Context(), d1)
	if err != nil || len(after.BlockedBy) != 0 {
		t.Fatalf("read after deploy-only link removal: %+v, %v", after, err)
	}
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)
	r.boot(true)
	b3, d3 := r.pair(t, "shipping manifest", 3)
	r.tick(t)
	r.wantHeld(t, d3, b3)
	r.mergeAttributed(t, 3)
	r.tick(t)
	t.Run("code-dependent-starts-within-one-tick-of-merge", func(t *testing.T) {
		r.wantStarted(t, d3)
		issue, err := client.IssueRow(t.Context(), b3)
		if err != nil || issue.Status != "in_progress" {
			t.Fatalf("blocker at the dependent's start: status %q, %v", issue.Status, err)
		}
	})
	setDispatchStatus(t, r.base, b3, "done")
}

func TestBlockerMergeUnstartedPlanTaskHoldsDespiteAttributedPullLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker, dependent := r.pair(t, "selected plan", 11)
	r.putPlan(t, blocker)
	r.mergeAttributed(t, 11)
	r.tick(t)
	r.wantHeld(t, dependent, blocker)
}

func TestBlockerMergeBoundPlanPullStartsDependentLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker, dependent := r.pair(t, "selected plan", 11)
	r.putPlan(t, blocker)
	r.mergeAttributed(t, 11)
	r.tick(t)
	r.wantHeld(t, dependent, blocker)
	r.bindMerge(t, blocker, 12)
	r.tick(t)
	r.wantHeld(t, dependent, blocker)
	r.github.merge(12, r.dispatchTime(t))
	r.tick(t)
	r.wantStarted(t, dependent)
	r.wantBlockerOpen(t, blocker)
	if r.github.conditionalBranchReads.Load() == 0 {
		t.Fatal("the next tick did not revalidate the branch listing with its ETag")
	}
}

func TestBlockerMergePublishedMergeStepStartsDependentLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker, dependent := r.pair(t, "daemon merge step", 0)
	r.putPlan(t, blocker)
	r.tick(t)
	r.wantHeld(t, dependent, blocker)

	// The boot sweep discovers the queued row without a wake from the live writer.
	r.d.stop()
	rebindHeldPorts(t, &r.cfg)

	const number = 12
	r.github.open(number, blocker, r.dispatchTime(t))
	started := r.dispatchTime(t)
	step := record.StepRecord{ID: uuid.NewString(), Task: "ship", Kind: record.PlaceMerge,
		Role: "merger", Agent: "legion-test-merger", Generation: 1, StartedAt: &started}
	row := mustOutboxRow(t, blocker, step, r.clock.Now())
	ctx := cutoverContext(t)
	err := store.Transact(ctx, r.st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, `
			insert into step_starts (issue, generation, task, kind, place, starts, claim, started_at,
				run, record, entry, branch, pr_repo, pr_number, role)
			values ($1, 1, 'ship', 'merge', 0, 1, $2, $3,
				'open', $4, 1, $5, 'acme/widgets', $6, 'merger')
		`, blocker, step.Agent, started, row.Payload, "legion/"+blocker, number); err != nil {
			return err
		}
		return record.NewStore().Enqueue(ctx, tx, row)
	})
	if err != nil {
		t.Fatalf("queue %s's merge start: %v", blocker, err)
	}
	r.boot(true)
	testwait.WithinPolling(t, blockerCutoverWait, testwait.Poll, "the daemon's merge step in Dispatch", func() bool {
		status, body := dispatchAnswerAs(t, r.base, http.MethodGet, "/api/v1/issues/"+blocker+"/steps", nil, asPerson)
		if status != http.StatusOK {
			t.Fatalf("read %s's steps: %d %s", blocker, status, body)
		}
		var steps struct {
			Tasks []struct {
				Steps []struct {
					ID          string `json:"id"`
					Repo        string `json:"repo"`
					PullRequest int    `json:"pull_request"`
				} `json:"steps"`
			} `json:"tasks"`
		}
		if err := json.Unmarshal(body, &steps); err != nil {
			t.Fatal(err)
		}
		for _, task := range steps.Tasks {
			for _, read := range task.Steps {
				if read.ID != step.ID {
					continue
				}
				if read.Repo != "acme/widgets" || read.PullRequest != number {
					t.Fatalf("Dispatch step %s: repo=%q pull_request=%d; want repo=%q pull_request=%d",
						step.ID, read.Repo, read.PullRequest, "acme/widgets", number)
				}
				return true
			}
		}
		return false
	})

	r.github.merge(number, r.dispatchTime(t))
	r.tick(t)
	r.wantStarted(t, dependent)
	r.wantBlockerOpen(t, blocker)
}

func TestBlockerMergeReadsShareOneTickDeadline(t *testing.T) {
	ctx, pool := t.Context(), isolatedOutboxPool(t)
	const maxAge = 2 * time.Minute
	now := time.Unix(1000, 0).UTC()
	records := record.NewStoreWithBlockerMerges("CODE", maxAge, func() time.Time { return now })
	keys := []string{"CODE-1", "CODE-2", "CODE-3", "CODE-4"}
	blockers := make(map[string][]string, len(keys))
	for _, key := range keys {
		blockers[key] = nil
	}
	if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
		for _, key := range keys {
			if err := records.PutDispatchIssue(ctx, tx, record.DispatchReading{
				Key: key, Project: "CODE", Seq: 1, Status: record.Carry("in_progress"),
			}); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		t.Fatal(err)
	}
	load := func(keys []string) []record.DispatchIssueRow {
		t.Helper()
		rows, err := store.ReadOnly(ctx, pool, "read blocker observations", func(ctx context.Context, tx pgx.Tx) ([]record.DispatchIssueRow, error) {
			return records.DispatchIssuesOf(ctx, tx, keys)
		})
		if err != nil {
			t.Fatal(err)
		}
		return rows
	}
	save := func(reads []record.BlockerMerge) {
		t.Helper()
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return records.PutBlockerMergeReads(ctx, tx, reads)
		}); err != nil {
			t.Fatal(err)
		}
	}
	prior := record.BlockerMerge{Issue: "CODE-4", Seq: 1, ReadAt: now.Add(-time.Second), Known: true}
	save([]record.BlockerMerge{prior})

	scan := func(wantKeys []string) {
		t.Helper()
		order, err := store.ReadOnly(ctx, pool, "order the tick's blocker reads", func(ctx context.Context, tx pgx.Tx) ([]string, error) {
			return records.BlockerMergeReadOrder(ctx, tx, keys)
		})
		if err != nil {
			t.Fatal(err)
		}
		var reads []record.BlockerMerge
		synctest.Test(t, func(t *testing.T) {
			start := time.Now()
			var attempted []string
			w := workflowRuntime{
				log: quietLogger(),
				now: func() time.Time { return now.Add(time.Since(start)) },
				blockerEvidence: func(ctx context.Context, key string) (dispatch.BlockerEvidence, error) {
					attempted = append(attempted, key)
					if key == "CODE-3" || key == "CODE-4" {
						return dispatch.BlockerEvidence{Issue: dispatch.Issue{Key: key, Project: "CODE", LastSeq: 1, HandedOver: true}}, nil
					}
					<-ctx.Done()
					return dispatch.BlockerEvidence{}, ctx.Err()
				},
			}
			reads = w.readBlockerMerges(t.Context(), order, blockers, func(dispatch.Issue) {})
			if elapsed := time.Since(start); elapsed != time.Minute {
				t.Errorf("scan took %s, want one minute for the tick", elapsed)
			}
			if !slices.Equal(attempted, wantKeys) {
				t.Errorf("attempted %v, want %v", attempted, wantKeys)
			}
			if len(reads) != len(wantKeys) {
				t.Fatalf("observations = %+v, want one per attempted read and none for skipped keys", reads)
			}
		})
		save(reads)
	}

	scan([]string{"CODE-1", "CODE-2"})
	now = now.Add(time.Minute)
	if rows := load([]string{prior.Issue}); len(rows) != 1 || rows[0].Merge == nil ||
		!rows[0].Merge.Known || !rows[0].Merge.ReadAt.Equal(prior.ReadAt) {
		t.Fatalf("skipped blocker lost its prior observation: %+v", rows)
	}
	scan([]string{"CODE-3", "CODE-4", "CODE-1", "CODE-2"})
	now = now.Add(time.Minute)
	rows := load(keys)
	if len(rows) != len(keys) {
		t.Fatalf("read %d mirror rows, want %d", len(rows), len(keys))
	}
	for i, row := range rows {
		if row.Key != keys[i] || row.Merge == nil || row.Merge.Known != (i >= 2) {
			t.Errorf("row %d = %+v, want %s with a recent observation (known = %t)", i, row, keys[i], i >= 2)
		}
	}
}

func TestBlockerMergeOpenLinkedPullWithoutHeadHoldsLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker, dependent := r.pair(t, "open linked pull", 61)
	r.wantHeld(t, dependent, blocker)
	r.github.open(62, "another-branch", r.dispatchTime(t))
	seq := r.patchIssue(t, blocker, map[string]any{
		"external_links": []map[string]string{{"url": "https://github.com/acme/widgets/pull/62"}},
	})
	r.awaitMirrored(t, blocker, seq)
	r.mergeAttributed(t, 61)
	r.tick(t)

	ctx := cutoverContext(t)
	var cached bool
	err := r.dispatchDB.QueryRow(ctx, `select exists (
		select 1 from pull_request_heads where lower(repo) = 'acme/widgets' and number = 62
	)`).Scan(&cached)
	if err != nil || cached {
		t.Fatalf("linked pull #62 must have no cached head: exists=%v, %v", cached, err)
	}
	wantKnown := func(want bool) {
		t.Helper()
		var known bool
		err := r.st.Pool().QueryRow(ctx, `
			select (evidence->>'known')::boolean from blocker_merge_reads
			where project = $1 and issue = $2 and dispatch_seq >= $3
		`, r.cfg.Project, blocker, seq).Scan(&known)
		if err != nil || known != want {
			t.Fatalf("blocker evidence for %s is known=%v, %v; want %v", blocker, known, err, want)
		}
	}
	wantKnown(true)
	r.wantHeld(t, dependent, blocker)

	r.github.unreadablePull.Store(62)
	r.tick(t)
	wantKnown(false)
	r.wantHeld(t, dependent, blocker)
	r.github.unreadablePull.Store(0)

	r.github.finish(62, r.dispatchTime(t), false)
	r.tick(t)
	r.wantStarted(t, dependent)
	r.wantBlockerOpen(t, blocker)
}

func TestBlockerMergeBusyBlockerStillStartsDependentLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker, dependent := r.pair(t, "busy blocker", 21)
	r.tick(t)
	r.wantHeld(t, dependent, blocker)
	var count int
	err := r.dispatchDB.QueryRow(cutoverContext(t), `
		with held as (select last_seq from issues where key = $1 for update),
		appended as (
			insert into events (issue_key, seq, type, actor, payload, notify, published_at)
			select $1, held.last_seq + i, 'comment.created', '{"kind":"person","id":"smoke"}', '{}', false, now()
			from held cross join generate_series(1, 4001) as n(i)
			returning seq, created_at
		),
		updated as (
			update issues set last_seq = appended.seq, last_event_at_seq = appended.seq, last_event_at = appended.created_at
			from appended where key = $1 and appended.seq = (select max(seq) from appended)
			returning key
		)
		select count(*) from appended cross join updated
	`, blocker).Scan(&count)
	if err != nil || count != 4001 {
		t.Fatalf("append a dense log to %s: %d events, %v", blocker, count, err)
	}
	r.mergeAttributed(t, 21)
	r.tick(t)
	r.wantStarted(t, dependent)
	r.wantBlockerOpen(t, blocker)
}

func TestBlockerMergeConfirmsProvisionalSlotAfterReopenLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker, dependent := r.startAtDoneAndReopen(t, 31)
	r.tick(t)
	r.wantSlot(t, dependent)
	r.wantAcceptance(t, dependent, blocker, "merge")
}

func TestBlockerMergeRefutesProvisionalSlotAfterReopenLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker, dependent := r.startAtDoneAndReopen(t, 0)
	r.tick(t)
	r.wantWaiting(t, dependent, blocker)
	r.wantAcceptance(t, dependent, blocker, "")
}

func (r *blockerCutoverLive) startAtDoneAndReopen(t *testing.T, number int) (blocker, dependent string) {
	t.Helper()
	blocker, dependent = r.pair(t, "provisional slot", number)
	r.tick(t)
	r.wantHeld(t, dependent, blocker)
	if number != 0 {
		r.mergeAttributed(t, number)
	}
	r.patchIssue(t, blocker, map[string]any{"status": "done"})
	r.wantStarted(t, dependent)
	r.openDesign(t, dependent)
	reopened := r.patchIssue(t, blocker, map[string]any{"status": "in_progress"})
	r.awaitMirrored(t, blocker, reopened)
	// The mirror can commit before its owed pass.
	// Starting another root proves admission has judged the reopen without a controller tick.
	witness := r.dependent(t, "admission after reopen", nil)
	r.wantStarted(t, witness)
	r.wantSlot(t, dependent)
	r.wantAcceptance(t, dependent, blocker, "done")
	return blocker, dependent
}

func TestBlockerMergeStartedDependentRegainsSlotAfterMissedWindowLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker := r.blocker(t, "missed merge", 41)
	dependent := r.startUnblocked(t, "missed merge")
	r.linkStarted(t, dependent, blocker)
	r.tick(t)
	reopened := r.missDoneAndReopen(t, blocker, func() { r.mergeAttributed(t, 41) })
	r.wantWaiting(t, dependent, blocker)
	r.wantAcceptance(t, dependent, blocker, "")
	r.tick(t)
	r.awaitMirrored(t, blocker, reopened)
	r.wantSlot(t, dependent)
	r.wantAcceptance(t, dependent, blocker, "merge")
}

func TestBlockerMergeWindowBeforeLinkKeepsStartedDependentWaitingLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker := r.blocker(t, "merge before link", 42)
	dependent := r.startUnblocked(t, "merge before link")
	r.tick(t)
	reopened := r.missDoneAndReopen(t, blocker, func() { r.mergeAttributed(t, 42) })
	r.linkStarted(t, dependent, blocker)
	r.wantWaiting(t, dependent, blocker)
	r.wantAcceptance(t, dependent, blocker, "")
	r.tick(t)
	r.awaitMirrored(t, blocker, reopened)
	r.wantWaiting(t, dependent, blocker)
	r.wantAcceptance(t, dependent, blocker, "")
}

func TestBlockerMergeMissedWindowKeepsUnstartedDependentWaitingLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker, dependent := r.pair(t, "missed merge", 43)
	r.wantHeld(t, dependent, blocker)
	r.tick(t)
	reopened := r.missDoneAndReopen(t, blocker, func() { r.mergeAttributed(t, 43) })
	r.wantWaiting(t, dependent, blocker)
	r.wantAcceptance(t, dependent, blocker, "")
	r.tick(t)
	r.awaitMirrored(t, blocker, reopened)
	r.wantHeld(t, dependent, blocker)
}

func TestBlockerMergePullOpenThroughReopenPreventsWindowLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker := r.blocker(t, "branch also open", 0)
	r.putPlan(t, blocker)
	r.bindMerge(t, blocker, 44)
	r.github.open(45, "selected-"+blocker, r.dispatchTime(t))
	dependent := r.startUnblocked(t, "branch also open")
	r.linkStarted(t, dependent, blocker)
	r.tick(t)
	reopened := r.missDoneAndReopen(t, blocker, func() { r.github.merge(44, r.dispatchTime(t)) })
	r.github.finish(45, r.dispatchTime(t), false)
	r.wantWaiting(t, dependent, blocker)
	r.wantAcceptance(t, dependent, blocker, "")
	r.tick(t)
	r.awaitMirrored(t, blocker, reopened)
	var known bool
	err := r.st.Pool().QueryRow(cutoverContext(t), `
		select (evidence->>'known')::boolean from blocker_merge_reads
		where project = $1 and issue = $2 and dispatch_seq = $3
	`, r.cfg.Project, blocker, reopened).Scan(&known)
	if err != nil || !known {
		t.Fatalf("no complete merge evidence for %s at reopen %d: known=%v, %v", blocker, reopened, known, err)
	}
	r.wantWaiting(t, dependent, blocker)
	r.wantAcceptance(t, dependent, blocker, "")
}

func TestBlockerMergeBlockerEditDoesNotMarkAcceptedHolderWaitingLive(t *testing.T) {
	t.Parallel()
	r := newBlockerCutoverLive(t, true)
	blocker, dependent := r.pair(t, "holder after merge", 51)
	r.tick(t)
	r.wantHeld(t, dependent, blocker)
	r.mergeAttributed(t, 51)
	r.tick(t)
	r.wantStarted(t, dependent)
	r.wantAcceptance(t, dependent, blocker, "merge")

	var readSeq int64
	if err := r.st.Pool().QueryRow(cutoverContext(t), `
		select dispatch_seq from blocker_merge_reads where project = $1 and issue = $2
	`, r.cfg.Project, blocker).Scan(&readSeq); err != nil {
		t.Fatalf("read the evidence that admitted %s: %v", dependent, err)
	}
	seq := r.patchIssue(t, blocker, map[string]any{"title": "Blocker renamed after merge"})
	if seq <= readSeq {
		t.Fatalf("the edit of %s did not make its evidence stale: edit at %d, read at %d", blocker, seq, readSeq)
	}
	r.awaitMirrored(t, blocker, seq)
	if slot := r.wantSlot(t, dependent); slot.State == "" || slot.State == "issue" {
		t.Fatalf("%s has holder state %q after an edit to %s; want a state other than issue", dependent, slot.State, blocker)
	}
	var waiting bool
	err := r.st.Pool().QueryRow(cutoverContext(t), `select exists(select 1 from slot_waits where issue = $1)`, dependent).Scan(&waiting)
	if err != nil || waiting {
		t.Fatalf("slot_waits row for %s after an edit to %s: exists=%v, %v; want no row", dependent, blocker, waiting, err)
	}
}

type blockerCutoverLive struct {
	t          *testing.T
	base       string
	token      string
	cfg        config.Config
	clock      *waveClock
	ticks      chan time.Time
	st         *store.Store
	d          *daemon
	o          overrides
	rt         *fake.Runtime
	github     *cutoverGitHub
	logs       syncBuffer
	dispatchDB *pgx.Conn
	missed     sync.Map
}

const (
	blockerCutoverWait = time.Minute
	// blockerCutoverRead bounds one state read, so a wait that runs out reports what it waited
	// for rather than the read its deadline cut short.
	blockerCutoverRead = 10 * time.Second
)

func cutoverContext(t *testing.T) context.Context {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), blockerCutoverWait)
	t.Cleanup(cancel)
	return ctx
}

func newBlockerCutoverLive(t *testing.T, active bool) *blockerCutoverLive {
	t.Helper()
	natsURL := testnats.URL(t)
	scratch := startScratchDispatchOn(t, scratchDispatchOptions{natsURL: natsURL})
	base, token := scratch.base, scratch.token
	db, err := pgx.Connect(cutoverContext(t), scratch.database)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), blockerCutoverWait)
		defer cancel()
		_ = db.Close(ctx)
	})
	cfg := workflowConfig(t, natsURL)
	cfg.Project = "C" + randomSuffix(t)[:9]
	cfg.Projects = map[string]config.Project{cfg.Project: {}}
	cfg.PostgresDSN = blockersDatabase(t)
	cfg.DispatchURL = base
	cfg.AdmissionCap = 8
	cfg.Gates.Design = config.DesignGateOff.Steps()
	cfg.ControllerWakeInterval = time.Hour
	cfg.WorkerBootTimeout, cfg.ProbeInterval = 7*24*time.Hour, 7*24*time.Hour
	if err := os.WriteFile(cfg.DispatchTokenFile, []byte(token+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	scratchProject(t, base, cfg.Project, "acme/widgets")
	notices := newNoticeListener()
	listener := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method == http.MethodPost && req.URL.Path == "/v1/messages/publish" ||
			req.Method == http.MethodGet && strings.HasPrefix(req.URL.Path, "/v1/roles/") {
			notices.ServeHTTP(w, req)
			return
		}
		t.Errorf("unexpected listener request %s %s", req.Method, req.URL.Path)
		http.NotFound(w, req)
	}))
	t.Cleanup(listener.Close)
	cfg.EnvoyURL = listener.URL
	st, err := store.Open(cutoverContext(t), cfg.PostgresDSN)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	r := &blockerCutoverLive{t: t, base: base, token: token, cfg: cfg, clock: newWaveClock(), ticks: make(chan time.Time), st: st,
		dispatchDB: db, github: &cutoverGitHub{t: t, pulls: make(map[int]githubrest.PullRequest)}}
	t.Cleanup(func() {
		if t.Failed() {
			t.Log(r.logs.String())
		}
	})
	r.rt = fake.NewRuntime()
	r.rt.InPod = true
	r.o = fakeRuntime(r.rt, &built{})
	r.o.clock, r.o.controllerTicks = r.clock, r.ticks
	r.o.dropConsumedEvent = func(fact intake.Fact) bool {
		if issue, ok := fact.(intake.DispatchIssue); ok {
			_, missed := r.missed.Load(issue.Key)
			return missed
		}
		return false
	}
	r.o.workflowTokens = &workflowTokenRecorder{}
	r.o.githubAPI = githubtest.Server(t, githubtest.Spec{Handle: r.github.serveHTTP})
	r.boot(active)
	return r
}

func (r *blockerCutoverLive) boot(active bool) {
	r.t.Helper()
	r.cfg.BlockerMergeEndsWait = active
	r.d = startDaemonLogging(r.t, r.cfg, r.o, slog.New(slog.NewTextHandler(&r.logs, nil)))
}

func (r *blockerCutoverLive) pair(t *testing.T, kind string, number int) (blocker, dependent string) {
	t.Helper()
	blocker = r.blocker(t, kind, number)
	return blocker, r.dependent(t, kind, []string{blocker})
}

func (r *blockerCutoverLive) blocker(t *testing.T, kind string, number int) string {
	t.Helper()
	title := kind + " blocker"
	blocker := createDispatchIssue(t, r.base, title, map[string]any{"project": r.cfg.Project, "title": title, "force": true}, asPerson)
	setDispatchStatus(t, r.base, blocker, "in_progress")
	if number == 0 {
		return blocker
	}
	at := r.dispatchTime(t)
	r.github.open(number, blocker, at)
	url := fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number)
	_, err := r.dispatchDB.Exec(cutoverContext(t), `
		insert into pull_request_heads
			(repo, number, head_sha, head_ref, base_ref, state, issue_key, attribution_source, title, url, event_at, checked_at)
		values ('acme/widgets', $1, $2, $3, 'main', 'open', $4, 'title_body', $5, $6, $7, $7)
	`, number, cutoverHead, "legion/"+blocker, blocker, blocker+" changes", url, at)
	if err != nil {
		t.Fatalf("attribute pull request #%d to %s: %v", number, blocker, err)
	}
	return blocker
}

func (r *blockerCutoverLive) dependent(t *testing.T, kind string, blockers []string) string {
	t.Helper()
	// Case titles share words across issues, which Dispatch's duplicate check refuses without force.
	title := kind + " dependent"
	dependent := createDispatchIssue(t, r.base, title, map[string]any{
		"project": r.cfg.Project, "title": title, "labels": []string{"legion"}, "blocked_by": blockers, "force": true,
	}, asSession)
	setDispatchStatus(t, r.base, dependent, "todo")
	r.awaitState(t, "the dependent in the admission line or active set", func(state api.State) bool {
		return slices.Contains(state.Admission.Waiting, dependent) || slices.Contains(state.Admission.Active, dependent)
	})
	return dependent
}

func (r *blockerCutoverLive) startUnblocked(t *testing.T, kind string) string {
	t.Helper()
	dependent := r.dependent(t, kind, nil)
	r.wantStarted(t, dependent)
	r.openDesign(t, dependent)
	return dependent
}

func (r *blockerCutoverLive) openDesign(t *testing.T, key string) {
	t.Helper()
	project, err := claim.ProjectToken(r.cfg.Project)
	if err != nil {
		t.Fatal(err)
	}
	architect, err := claim.NewToken(project, key, claim.RoleArchitect)
	if err != nil {
		t.Fatal(err)
	}
	ctx := cutoverContext(t)
	issue, err := r.client().IssueRow(ctx, key)
	if err != nil || issue.PrimaryArtifactID == "" {
		t.Fatalf("read %s's design document: artifact=%q, %v", key, issue.PrimaryArtifactID, err)
	}
	grant := architectGrants(t, r.d, lastLaunch(t, r.rt, architect), key)
	status, body := r.d.requestUnder(ctx, http.MethodPost, "/legion/v1/gates/register", api.GateRegisterRequest{
		GrantID: grant(), Issue: key, ArtifactID: issue.PrimaryArtifactID, Version: 1,
	}, false)
	if status != http.StatusOK {
		t.Fatalf("register %s's design gate: %d %s", key, status, body)
	}
	// Even without an approval requirement, the root keeps its design slot until registration.
	r.awaitState(t, key+"'s design gate open", func(state api.State) bool {
		gate := state.Issues[key].DesignGate
		return gate != nil && gate.ApprovedVersion != nil
	})
}

func (r *blockerCutoverLive) linkStarted(t *testing.T, dependent, blocker string) {
	t.Helper()
	r.patchIssue(t, dependent, map[string]any{"blocked_by": []string{blocker}})
	r.awaitState(t, dependent+" to give back its slot while waiting on "+blocker, func(state api.State) bool {
		waits, listed := blockedOn(state, dependent)
		return listed && slices.Equal(waits, []string{blocker}) && state.Issues[dependent].Slot == nil
	})
}

func (r *blockerCutoverLive) missDoneAndReopen(t *testing.T, blocker string, merge func()) int64 {
	t.Helper()
	r.missed.Store(blocker, struct{}{})
	merge()
	done := r.patchIssue(t, blocker, map[string]any{"status": "done"})
	reopened := r.patchIssue(t, blocker, map[string]any{"status": "in_progress"})
	r.awaitMissed(t, blocker, done)
	r.awaitMissed(t, blocker, reopened)
	return reopened
}

func (r *blockerCutoverLive) awaitState(t *testing.T, what string, want func(api.State) bool) {
	t.Helper()
	testwait.WithinPolling(t, blockerCutoverWait, testwait.Poll, what, func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), blockerCutoverRead)
		defer cancel()
		return want(r.readState(ctx, t))
	})
}

func (r *blockerCutoverLive) readState(ctx context.Context, t *testing.T) api.State {
	t.Helper()
	status, body := r.d.requestUnder(ctx, http.MethodGet, "/legion/v1/state", nil, true)
	if status != http.StatusOK {
		t.Fatalf("GET the state = %d; body %s", status, body)
	}
	var state api.State
	if err := json.Unmarshal(body, &state); err != nil {
		t.Fatalf("decode the state %s: %v", body, err)
	}
	return state
}

func (r *blockerCutoverLive) dispatchTime(t *testing.T) time.Time {
	t.Helper()
	var at time.Time
	if err := r.dispatchDB.QueryRow(cutoverContext(t), "select clock_timestamp()").Scan(&at); err != nil {
		t.Fatal(err)
	}
	return at.UTC()
}

func (r *blockerCutoverLive) mergeAttributed(t *testing.T, number int) {
	t.Helper()
	at := r.dispatchTime(t)
	r.github.merge(number, at)
	tag, err := r.dispatchDB.Exec(cutoverContext(t), `
		update pull_request_heads set state = 'merged', merged_at = $2, event_at = $2, checked_at = $2
		where repo = 'acme/widgets' and number = $1
	`, number, at)
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("record the attributed merge of #%d: %d rows, %v", number, tag.RowsAffected(), err)
	}
}

func (r *blockerCutoverLive) client() *dispatch.HTTPClient {
	return dispatch.New(r.base, dispatch.BearerTransport(r.token, nil))
}

func (r *blockerCutoverLive) putPlan(t *testing.T, blocker string) {
	t.Helper()
	needs := []string{}
	err := r.client().PutPlan(cutoverContext(t), blocker, uuid.NewString(), dispatch.PlanWrite{
		Generation: 1, Source: "default", Tasks: []dispatch.PlanTask{{ID: "ship", Steps: []string{"implementer"}, Needs: &needs}},
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (r *blockerCutoverLive) bindMerge(t *testing.T, blocker string, number int) {
	t.Helper()
	at := r.dispatchTime(t)
	r.github.open(number, "selected-"+blocker, at)
	err := r.client().PutStep(cutoverContext(t), blocker, uuid.NewString(), dispatch.StepWrite{
		Task: "ship", Kind: "merge", Role: "merger", Agent: "legion-test-merger", Generation: 1,
		Repo: "acme/widgets", PullRequest: number, StartedAt: &at,
	})
	if err != nil {
		t.Fatal(err)
	}
}

func (r *blockerCutoverLive) patchIssue(t *testing.T, key string, patch map[string]any) int64 {
	t.Helper()
	var issue scratchIssue
	dispatchCall(t, r.base, http.MethodPatch, "/api/v1/issues/"+key, patch, &issue)
	if issue.Key != key || issue.LastSeq == 0 {
		t.Fatalf("Dispatch answered the patch of %s without its sequence: %+v", key, issue)
	}
	if status, changesStatus := patch["status"].(string); changesStatus && issue.Status != status {
		t.Fatalf("Dispatch shows %s at status %q after its patch; want %q", key, issue.Status, status)
	}
	return issue.LastSeq
}

func (r *blockerCutoverLive) awaitMirrored(t *testing.T, key string, seq int64) {
	t.Helper()
	testwait.WithinPolling(t, blockerCutoverWait, testwait.Poll, fmt.Sprintf("mirror %s at Dispatch sequence %d", key, seq), func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), blockerCutoverRead)
		defer cancel()
		var mirrored bool
		err := r.st.Pool().QueryRow(ctx, `select exists(
			select 1 from dispatch_issues where key = $1 and dispatch_seq >= $2)`, key, seq).Scan(&mirrored)
		if err != nil {
			t.Fatal(err)
		}
		return mirrored
	})
}

func (r *blockerCutoverLive) awaitMissed(t *testing.T, key string, seq int64) {
	t.Helper()
	var id int64
	if err := r.dispatchDB.QueryRow(cutoverContext(t), `select id from events where issue_key = $1 and seq = $2`, key, seq).Scan(&id); err != nil {
		t.Fatal(err)
	}
	testwait.WithinPolling(t, blockerCutoverWait, testwait.Poll, fmt.Sprintf("the daemon to consume and skip %s at Dispatch sequence %d", key, seq), func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), blockerCutoverRead)
		defer cancel()
		var consumed, mirrored bool
		err := r.st.Pool().QueryRow(ctx, `select
			exists(select 1 from processed_events where source = 'dispatch' and event_id = $1),
			exists(select 1 from dispatch_issues where key = $2 and dispatch_seq >= $3)
		`, intake.DispatchEventID(id), key, seq).Scan(&consumed, &mirrored)
		if err != nil {
			t.Fatal(err)
		}
		if mirrored {
			t.Fatalf("the daemon mirrored %s at Dispatch sequence %d before the tick", key, seq)
		}
		return consumed
	})
}

func (r *blockerCutoverLive) wantAcceptance(t *testing.T, dependent, blocker, want string) {
	t.Helper()
	var kind string
	err := r.st.Pool().QueryRow(cutoverContext(t), `
		select coalesce((select kind from blocker_merge_acceptances where dependent = $1 and blocker = $2), '')
	`, dependent, blocker).Scan(&kind)
	if err != nil || kind != want {
		t.Fatalf("%s's acceptance of %s = %q, %v; want %q", dependent, blocker, kind, err, want)
	}
}

func (r *blockerCutoverLive) wantBlockerOpen(t *testing.T, blocker string) {
	t.Helper()
	issue, err := r.client().IssueRow(cutoverContext(t), blocker)
	if err != nil || issue.Status != "in_progress" {
		t.Fatalf("%s at its dependent's start: status %q, %v; want in_progress", blocker, issue.Status, err)
	}
}

func (r *blockerCutoverLive) tick(t *testing.T) {
	t.Helper()
	// Merge windows compare GitHub's times with real Dispatch writes, including the link's creation.
	r.clock.advanceTo(r.dispatchTime(t))
	at := r.clock.Now()
	ctx := cutoverContext(t)
	select {
	case r.ticks <- at:
	case <-ctx.Done():
		t.Fatal("controller did not receive its tick")
	}
	id := fmt.Sprintf("controller-tick:%s:%%:%d", r.cfg.Project, at.UnixNano())
	testwait.WithinPolling(t, blockerCutoverWait, testwait.Poll, "controller tick committed", func() bool {
		ctx, cancel := context.WithTimeout(t.Context(), blockerCutoverRead)
		defer cancel()
		var applied bool
		if err := r.st.Pool().QueryRow(ctx, "select exists(select 1 from processed_events where source = 'controller' and event_id like $1)", id).Scan(&applied); err != nil {
			t.Fatal(err)
		}
		return applied
	})
}

func (r *blockerCutoverLive) wantHeld(t *testing.T, dependent, blocker string) {
	t.Helper()
	r.wantWaiting(t, dependent, blocker)
	for _, call := range r.rt.Calls() {
		if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == dependent {
			t.Fatalf("%s reached the runtime before its wait for %s ended", dependent, blocker)
		}
	}
}

func (r *blockerCutoverLive) wantWaiting(t *testing.T, dependent, blocker string) {
	t.Helper()
	state := r.readState(cutoverContext(t), t)
	waits, listed := blockedOn(state, dependent)
	if slices.Contains(state.Admission.Active, dependent) || state.Issues[dependent].Slot != nil || !listed || !slices.Equal(waits, []string{blocker}) {
		t.Fatalf("%s has a slot or lost its wait for %s: active=%v waiting=%v blocked=%v", dependent, blocker,
			state.Admission.Active, state.Admission.Waiting, state.Admission.Blocked)
	}
}

func (r *blockerCutoverLive) wantSlot(t *testing.T, dependent string) *api.SlotView {
	t.Helper()
	state := r.readState(cutoverContext(t), t)
	slot := state.Issues[dependent].Slot
	if slot == nil || !slices.Contains(state.Admission.Active, dependent) {
		t.Fatalf("%s has no active slot: %+v", dependent, state.Admission)
	}
	return slot
}

func (r *blockerCutoverLive) wantStarted(t *testing.T, dependent string) {
	t.Helper()
	r.awaitState(t, dependent+" to take a slot", func(state api.State) bool {
		return slices.Contains(state.Admission.Active, dependent)
	})
	testwait.WithinPolling(t, blockerCutoverWait, testwait.Poll, dependent+" reaching the fake runtime", func() bool {
		for _, call := range r.rt.Calls() {
			if (call.Method == "Spawn" || call.Method == "Resume") && call.Spec.Issue == dependent {
				return true
			}
		}
		return false
	})
}

type cutoverGitHub struct {
	t                      *testing.T
	mu                     sync.Mutex
	pulls                  map[int]githubrest.PullRequest
	pullReads              atomic.Int32
	unreadablePull         atomic.Int32
	conditionalBranchReads atomic.Int32
}

const cutoverHead = "c0ffee0123456789abcdef0123456789abcdef01"

func (g *cutoverGitHub) open(number int, blocker string, at time.Time) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := githubrest.PullRequest{Number: number, State: "open", CreatedAt: at, UpdatedAt: at,
		HTMLURL: fmt.Sprintf("https://github.com/acme/widgets/pull/%d", number)}
	pull.Base.Ref, pull.Base.Repo = "main", &githubrest.Repo{FullName: "acme/widgets"}
	pull.Head.Ref, pull.Head.SHA, pull.Head.Repo = "legion/"+blocker, cutoverHead, &githubrest.Repo{FullName: "acme/widgets"}
	g.pulls[number] = pull
}

func (g *cutoverGitHub) merge(number int, at time.Time) {
	g.finish(number, at, true)
}

func (g *cutoverGitHub) finish(number int, at time.Time, merged bool) {
	g.mu.Lock()
	defer g.mu.Unlock()
	pull := g.pulls[number]
	pull.State, pull.ClosedAt, pull.UpdatedAt = "closed", &at, at
	if merged {
		pull.Merged, pull.MergedAt, pull.MergeCommitSHA = true, &at, cutoverHead
	}
	g.pulls[number] = pull
}

func (g *cutoverGitHub) serveHTTP(w http.ResponseWriter, req *http.Request) {
	path := strings.TrimPrefix(req.URL.Path, "/repos/acme/widgets")
	if path == req.URL.Path {
		githubtest.Unexpected(g.t, w, req)
		return
	}
	var answer any
	switch {
	case req.Method == http.MethodGet && path == "":
		answer = map[string]string{"full_name": "acme/widgets", "default_branch": "main"}
	case req.Method == http.MethodGet && path == "/git/ref/heads/main":
		answer = map[string]any{"ref": "refs/heads/main", "object": map[string]string{"sha": cutoverHead, "type": "commit"}}
	case req.Method == http.MethodGet && path == "/git/trees/"+cutoverHead:
		answer = map[string]any{"sha": cutoverHead, "tree": []any{}, "truncated": false}
	case req.Method == http.MethodPost && path == "/git/refs":
		var ref struct{ Ref, SHA string }
		if err := json.NewDecoder(req.Body).Decode(&ref); err != nil || ref.Ref == "" || ref.SHA != cutoverHead {
			g.t.Errorf("create branch = %+v, %v", ref, err)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusCreated)
		answer = map[string]any{"ref": ref.Ref, "object": map[string]string{"sha": cutoverHead}}
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/contents/"):
		http.NotFound(w, req)
		return
	case req.Method == http.MethodGet && path == "/pulls":
		g.pullReads.Add(1)
		branch, ok := strings.CutPrefix(req.URL.Query().Get("head"), "acme:")
		state := req.URL.Query().Get("state")
		if !ok || (state != "open" && state != "all") {
			githubtest.Unexpected(g.t, w, req)
			return
		}
		g.mu.Lock()
		listed := []githubrest.PullRequest{}
		var newest time.Time
		for _, pull := range g.pulls {
			if pull.Head.Ref == branch && (state == "all" || pull.State == "open") {
				listed = append(listed, pull)
				if pull.UpdatedAt.After(newest) {
					newest = pull.UpdatedAt
				}
			}
		}
		g.mu.Unlock()
		if state == "all" {
			etag := fmt.Sprintf(`"%d-%d"`, newest.UnixNano(), len(listed))
			w.Header().Set("ETag", etag)
			if sent := req.Header.Get("If-None-Match"); sent != "" {
				g.conditionalBranchReads.Add(1)
				if sent == etag {
					w.WriteHeader(http.StatusNotModified)
					return
				}
			}
		}
		answer = listed
	case req.Method == http.MethodGet && strings.HasPrefix(path, "/pulls/"):
		g.pullReads.Add(1)
		number, err := strconv.Atoi(strings.TrimPrefix(path, "/pulls/"))
		if number == int(g.unreadablePull.Load()) && number > 0 {
			http.NotFound(w, req)
			return
		}
		g.mu.Lock()
		pull, found := g.pulls[number]
		g.mu.Unlock()
		if err != nil || !found {
			githubtest.Unexpected(g.t, w, req)
			return
		}
		answer = pull
	default:
		githubtest.Unexpected(g.t, w, req)
		return
	}
	if err := json.NewEncoder(w).Encode(answer); err != nil {
		g.t.Error(err)
	}
}
