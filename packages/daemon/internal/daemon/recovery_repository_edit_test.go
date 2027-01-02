package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/multitracer"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheNextBootReclaimsAnAbandonedDispatchRecovery(t *testing.T) {
	t.Parallel()
	const hidden = "CAPTURE-101"
	pool := isolatedOutboxPool(t)
	before := copyRuntime(t, pool, &copyBoard{}, 1)
	generation, err := before.stageRecoveryListing(t.Context(), []dispatch.IssueSummary{{Key: hidden, Status: "done", LastSeq: 7}})
	if err != nil {
		t.Fatal(err)
	}
	var staged int
	if err := pool.QueryRow(t.Context(), `select count(*) from dispatch_recovery_rows where generation = $1 and key = $2`,
		generation, hidden).Scan(&staged); err != nil || staged != 1 {
		t.Fatalf("the first process left %d staged observations (%v), want one", staged, err)
	}
	next := copyRuntime(t, pool, &copyBoard{listing: []map[string]any{
		boardSummary(hidden, "backlog", 8, nil, "A"),
	}}, 1)
	next.consumers = bootClaimConsumers(t, pool)
	if err := next.reconcile(t.Context()); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(t.Context(), `select count(*) from dispatch_recovery_generations where id = $1`,
		generation).Scan(&staged); err != nil || staged != 0 {
		t.Fatalf("the next boot left %d abandoned generations (%v), want none", staged, err)
	}
	if got := copied(t, pool, hidden); got.status != "backlog" || got.statusSeq != 8 {
		t.Errorf("the next boot recorded %q at %d, want its own listing's backlog at 8", got.status, got.statusSeq)
	}
}

func TestAControllerTickCannotStartARootFromAnIncompleteRecoveryMirror(t *testing.T) {
	t.Parallel()
	const root, first, second = "CAPTURE-100", "CAPTURE-101", "CAPTURE-102"
	pool := isolatedOutboxPool(t)
	w := copyRuntime(t, pool, &copyBoard{noWorkflowRoute: true}, 1)
	w.consumers = bootClaimConsumers(t, pool)
	seedWaitingRoot(t, pool, root, "A")
	seedTickMirror(t, pool, root, "todo", 1, first, second)
	seedTickMirror(t, pool, first, "backlog", 1)
	seedTickMirror(t, pool, second, "done", 1)
	applyCopyFact(t, w, "controller", "before-recovery", intake.ControllerTick{})
	if got := tickSlotted(t, pool); len(got) != 0 {
		t.Fatalf("the original mirror admitted %v, want the root blocked", got)
	}

	listing := []dispatch.IssueSummary{{Key: first, Status: "done", LastSeq: 3}}
	for n := range 1023 {
		listing = append(listing, dispatch.IssueSummary{Key: fmt.Sprintf("CAPTURE-7%04d", n), Status: "done", LastSeq: 1})
	}
	listing = append(listing, dispatch.IssueSummary{Key: second, Status: "backlog", LastSeq: 2})
	sawTick := false
	w.records = &recoveryThenTick{Store: w.records, first: first, tick: func() {
		sawTick = true
		applyCopyFact(t, w, "controller", "between-recovery-batches", intake.ControllerTick{})
		if got := tickSlotted(t, pool); len(got) != 0 {
			t.Errorf("the ordinary admission tick started %v from a partially published recovery listing", got)
		}
		if started := rowCount(t, w, `select count(*) from outbox where issue = 'CAPTURE-100' and kind = 'supervise'
			and payload->>'op' = 'start' and payload->>'role' = 'architect'`); started != 0 {
			t.Errorf("the ordinary admission tick queued %d starts for the blocked root's architect", started)
		}
	}}
	if _, _, err := w.reconcileListingWithOptions(t.Context(), listing, nil, listingOptions{repositoryRecovery: true}); err != nil {
		t.Fatal(err)
	}
	if !sawTick {
		t.Fatal("the control did not run an admission tick after the first recovery batch")
	}
	if got := tickSlotted(t, pool); len(got) != 0 {
		t.Errorf("the complete listing still blocks %s, but it retained slot(s) %v", root, got)
	}
}

type recoveryThenTick struct {
	record.Store
	first string
	tick  func()
}

func (m *recoveryThenTick) StageDispatchRecovery(ctx context.Context, tx pgx.Tx, generation int64, observations []record.DispatchReading) error {
	err := m.Store.StageDispatchRecovery(ctx, tx, generation, observations)
	if err == nil && len(observations) > 0 && observations[0].Key == m.first {
		pg.OnCommit(ctx, m.tick)
	}
	return err
}

func TestARecoveryPublishesAfterWorkflowReadsLongerThanItsPublicationBound(t *testing.T) {
	t.Parallel()
	const first, second, listed = "CAPTURE-110", "CAPTURE-111", "CAPTURE-112"
	const bound, delay = 5 * time.Second, 3 * time.Second
	pool := isolatedOutboxPool(t)
	board := &copyBoard{noWorkflowRoute: true, workflowDelay: delay}
	w := copyRuntime(t, pool, board, 1)
	w.consumers = bootClaimConsumers(t, pool)
	calls := productionAppCalls()
	calls.attempt = bound
	w.appCalls = &calls
	seedWaitingRoot(t, pool, first, "A")
	seedWaitingRoot(t, pool, second, "B")
	listing := []dispatch.IssueSummary{{Key: listed, Status: "done", LastSeq: 1}}
	if _, _, err := w.reconcileListingWithOptions(t.Context(), listing, nil, listingOptions{repositoryRecovery: true}); err != nil {
		t.Fatalf("a recovery whose workflow reads took %s each, against a publication bound of %s, failed: %v", delay, bound, err)
	}
	if reads := board.workflowReads.Load(); reads < 2 {
		t.Fatalf("the recovery read %d workflows, want both waiting roots read so the reads outlast the bound", reads)
	}
	if published := rowCount(t, w, `select count(*) from dispatch_recovery_generations
		where project = 'CAPTURE' and state = 'published'`); published != 1 {
		t.Errorf("the recovery left %d published generations, want its listing published once", published)
	}
}

func TestARecoveryResumesAfterItsLaterMirrorTransactionTimesOut(t *testing.T) {
	t.Parallel()
	w, client, _, _, _ := bootingRepositoryRig(t, &installations{})
	var logs testlog.Buffer
	w.log = slog.New(slog.NewTextHandler(&logs, nil))
	w.recovering = map[string]bool{"acme/widgets": true, "zeta/tools": true}
	var want []string
	for n := range 1026 {
		key := fmt.Sprintf("LEGION-85%04d", n)
		want = append(want, key)
		seq := int64(1)
		if n == 0 {
			seq = 2
		}
		client.show(issue(key, "zeta/tools", "done", true, "", seq))
	}
	const eligible = "LEGION-86000"
	client.show(issue(eligible, "acme/widgets", "todo", true, "", 1))
	ctx := t.Context()
	if _, err := w.pool.Exec(ctx, `
		create table recovery_timeout_control (running boolean not null);
		insert into recovery_timeout_control values (true);
		create function interrupt_later_recovery_mirror() returns trigger language plpgsql as $$
		begin
			if new.key = 'LEGION-851025' and (select running from recovery_timeout_control) then
				raise exception 'planted recovery statement timeout' using errcode = '57014';
			end if;
			if new.key like 'LEGION-85%' and exists (
				select 1 from dispatch_recovery_rows where generation = new.generation and key = new.key and seq >= new.seq
			) then
				raise exception 'recovery tried to write a committed observation again: %', new.key;
			end if;
			return new;
		end
		$$;
		create trigger recovery_timeout_control before insert on dispatch_recovery_rows
		for each row execute function interrupt_later_recovery_mirror();
	`); err != nil {
		t.Fatal(err)
	}
	keys := func(staged bool) []string {
		t.Helper()
		query := `select key from dispatch_issues where key like 'LEGION-85%' order by key`
		if staged {
			query = `select key from dispatch_recovery_rows where key like 'LEGION-85%' order by key`
		}
		rows, err := w.pool.Query(ctx, query)
		if err != nil {
			t.Fatal(err)
		}
		got, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	w.recoverRepositories(ctx)
	if !strings.Contains(logs.String(), "planted recovery statement timeout") {
		t.Fatalf("the recovery did not reach the planted timeout:\n%s", logs.String())
	}
	if got := keys(true); !slices.Equal(got, want[:1024]) {
		t.Fatalf("the timeout left %d staged history keys; want the exact first 1024 committed and the failed batch rolled back", len(got))
	}
	if got := keys(false); len(got) != 0 {
		t.Fatalf("an incomplete first generation made history keys visible: %v", got)
	}
	if pending := w.recoveringReasons(); len(pending) != 2 {
		t.Fatalf("the interrupted pass left %v to recover, want both repositories", pending)
	}
	if _, err := w.pool.Exec(ctx, `update recovery_timeout_control set running = false`); err != nil {
		t.Fatal(err)
	}
	client.show(issue(want[0], "zeta/tools", "backlog", true, "", 1))
	w.recoverRepositories(ctx)
	if got := keys(false); len(got) != 0 {
		t.Fatalf("a listing older than a staged issue published %d historical keys", len(got))
	}
	client.show(issue(want[0], "zeta/tools", "done", true, "", 3))
	w.recoverRepositories(ctx)
	if got := keys(false); !slices.Equal(got, want) {
		t.Errorf("retry left %d history keys, want the entire listing", len(got))
	}
	if got := keys(true); len(got) != 0 {
		t.Errorf("the completed generation still has %d staged history keys after folding", len(got))
	}
	var seq int64
	if err := w.pool.QueryRow(ctx, `select status_seq from dispatch_issues where key = $1`, want[0]).Scan(&seq); err != nil || seq != 3 {
		t.Errorf("retry read history sequence %d (%v), want the newer observation at 3", seq, err)
	}
	if pending := w.recoveringReasons(); len(pending) != 0 {
		t.Errorf("retry left %v to recover:\n%s", pending, logs.String())
	}
	if row := recordedIssue(t, w, eligible); row == nil {
		t.Errorf("retry did not record %s", eligible)
	}
	w.recoverRepositories(ctx)
	if count := client.listingCount(); count != 3 {
		t.Errorf("recovery listed Dispatch %d times, want one interrupted pass, one stale pass, and one completed retry", count)
	}
}

func TestARecoveryWithClosedHistoryFinishesWithoutAnotherListing(t *testing.T) {
	t.Parallel()
	w, client, _, _, _ := bootingRepositoryRig(t, &installations{})
	var logs testlog.Buffer
	w.log = slog.New(slog.NewTextHandler(&logs, nil))
	w.recovering = map[string]bool{"acme/widgets": true, "zeta/tools": true}
	var wantKeys []string
	for n := range 128 {
		key := fmt.Sprintf("LEGION-81%03d", n)
		wantKeys = append(wantKeys, key)
		client.show(issue(key, "zeta/tools", "done", true, "", 1))
	}
	const first, second = "LEGION-82000", "LEGION-82001"
	client.show(issue(first, "acme/widgets", "done", true, "", 1),
		issue("LEGION-82002", "zeta/tools", "triage", true, "", 1),
		issue(second, "zeta/tools", "todo", true, "", 1))

	original := w.pool
	var recordedWhilePreparing bool
	w.dispatch = &recoveryWithConcurrentRecord{repositoryDispatch: client, record: func(ctx context.Context) error {
		recordedWhilePreparing = true
		return store.Transact(pg.InClass(ctx, pg.ClassFacts), original, func(ctx context.Context, tx pgx.Tx) error {
			row := anchorOn(first, "acme/widgets")
			row.LastDispatchSeq = 2
			if _, err := seedIssueAt(ctx, tx, w.records, row, row.Phase); err != nil {
				return err
			}
			return openTreeTx(ctx, tx, "LEGION", first)
		})
	}}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	cfg := w.pool.Config()
	budget := &recoveryQueryBudget{cancel: cancel}
	cfg.ConnConfig.Tracer = multitracer.New(cfg.ConnConfig.Tracer, budget)
	raw, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(raw.Close)
	project := w.pool.Project()
	w.pool = store.NewPool(raw)
	w.pool.UseProject(project)

	w.recoverRepositories(ctx)
	if !recordedWhilePreparing {
		t.Fatal("the listing never reached the event-log read that records the concurrent issue before the gate")
	}
	if pending := w.recoveringReasons(); len(pending) != 0 {
		t.Fatalf("the recovery left %v after %d statements addressed to individual historical issues:\n%s", pending, budget.used, logs.String())
	}
	if row := recordedIssue(t, w, first); row == nil || row.LastDispatchSeq != 2 {
		t.Errorf("the recovery lost the freshly recorded issue at sequence 2: %+v", row)
	}
	if row := recordedIssue(t, w, second); row == nil {
		t.Errorf("the recovery did not record %s", second)
	}
	rows, err := w.pool.Query(t.Context(), `select key from dispatch_issues where key like 'LEGION-81%' and status = 'done' order by key`)
	if err != nil {
		t.Fatal(err)
	}
	mirrored, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(mirrored, wantKeys) {
		t.Errorf("the recovery mirrored %v, want %v", mirrored, wantKeys)
	}
	w.recoverRepositories(ctx)
	if reads := client.listingCount(); reads != 1 {
		t.Errorf("the recovery listed Dispatch %d times, want one listing", reads)
	}
}

func TestARecoveryRetriesOnlyTheRepositoryOfAStaleClosedSummary(t *testing.T) {
	t.Parallel()
	w, client, _, _, _ := bootingRepositoryRig(t, &installations{})
	const stale, eligible = "LEGION-81000", "LEGION-82000"
	if err := store.Transact(pg.InClass(t.Context(), pg.ClassFacts), w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.records.PutDispatchIssue(ctx, tx, record.DispatchReading{
			Key: stale, Project: "LEGION", Seq: 2, Status: record.Carry("backlog"), Applied: true,
		})
	}); err != nil {
		t.Fatal(err)
	}
	w.recovering = map[string]bool{"acme/widgets": true, "zeta/tools": true}
	client.show(issue(stale, "zeta/tools", "done", true, "", 1),
		issue(eligible, "acme/widgets", "todo", true, "", 1))
	w.recoverRepositories(t.Context())

	if reasons := w.recoveringReasons(); len(reasons) != 1 || !strings.HasPrefix(reasons[0], "zeta/tools:") {
		t.Fatalf("the first listing left %v to recover, want only zeta/tools", reasons)
	}
	if row := recordedIssue(t, w, eligible); row == nil {
		t.Errorf("the fresh listing did not record %s", eligible)
	}
	var status string
	if err := w.pool.QueryRow(t.Context(), `select status from dispatch_issues where key = $1`, stale).Scan(&status); err != nil || status != "backlog" {
		t.Fatalf("the mirror after a stale listing has status %q (%v), want backlog from the later event", status, err)
	}

	client.show(issue(stale, "zeta/tools", "backlog", true, "", 2))
	w.recoverRepositories(t.Context())
	if reads, pending := client.listingCount(), w.recoveringReasons(); reads != 2 || len(pending) != 0 {
		t.Errorf("after the fresh listing the recovery listed Dispatch %d times and left %v, want two listings and nothing left to recover", reads, pending)
	}
}

type recoveryWithConcurrentRecord struct {
	*repositoryDispatch
	record func(context.Context) error
}

func (d *recoveryWithConcurrentRecord) EventsAfter(ctx context.Context, key string, after int64) ([]json.RawMessage, error) {
	if key == "LEGION-82002" {
		if err := d.record(ctx); err != nil {
			return nil, err
		}
	}
	return d.repositoryDispatch.EventsAfter(ctx, key, after)
}

type recoveryQueryBudget struct {
	cancel context.CancelFunc
	used   int
}

func (b *recoveryQueryBudget) TraceQueryStart(ctx context.Context, _ *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	if len(data.Args) != 0 {
		if key, ok := data.Args[0].(string); ok && strings.HasPrefix(key, "LEGION-81") {
			b.used++
			if b.used == 96 {
				b.cancel()
			}
		}
	}
	return ctx
}

func (*recoveryQueryBudget) TraceQueryEnd(context.Context, *pgx.Conn, pgx.TraceQueryEndData) {}

func TestAnEditOfAnUnrecordedIssuesRepositoryDuringARecoveryIsApplied(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1800"
	h := newHeldEditRecovery(t, key)
	h.edit(t, key, "orbit/gadgets", 2)
	h.letGo(t)
	if got := recordedIssue(t, h.w, key); got != nil {
		t.Fatalf("%s is %s once the held recovery ended, want it unrecorded: the recovery's listing showed it on zeta/tools at sequence 1, "+
			"and its pass took its set while GitHub had not answered for zeta/tools, so it deferred the issue (deferUnreadIssues)",
			key, recordedAs(t, h.w, key))
	}
	listed := h.client.listingCount()
	testwait.Eventually(t, "a recovery that listed the edit ended", func() bool { return h.client.listingCount() > listed })
	if got := recordedIssue(t, h.w, key); got != nil {
		t.Fatalf("%s is %s once a recovery that listed the edit ended, want it unrecorded while GitHub does not answer for orbit/gadgets",
			key, recordedAs(t, h.w, key))
	}
	h.installs.setFailing(nil, "implement orbit/gadgets")
	testwait.Eventually(t, key+" recorded once GitHub answers for orbit/gadgets", func() bool { return recordedIssue(t, h.w, key) != nil })
	if got := recordedIssue(t, h.w, key); got.Repo != "orbit/gadgets" || got.LastDispatchSeq != 2 || repoNoteOf(t, h.w, key) != nil {
		t.Fatalf("%s is %s, want it recorded on orbit/gadgets at sequence 2, the edit, with no repository note", key, recordedAs(t, h.w, key))
	}
}

func TestTwoEditsOfAnUnrecordedIssuesRepositoryDuringARecoveryRecordItAtTheNewer(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1802"
	h := newHeldEditRecovery(t, key)
	h.edit(t, key, "orbit/gadgets", 2)
	h.edit(t, key, "zeta/tools", 3)
	h.letGo(t)
	testwait.Eventually(t, key+" recorded once GitHub answers for zeta/tools", func() bool { return recordedIssue(t, h.w, key) != nil })
	if got := recordedIssue(t, h.w, key); got.Repo != "zeta/tools" || got.LastDispatchSeq != 3 || repoNoteOf(t, h.w, key) != nil {
		t.Fatalf("%s is %s, want it recorded on zeta/tools at sequence 3, the second edit, with no repository note", key, recordedAs(t, h.w, key))
	}
}

func TestAnEditOfARecoveredIssuesRepositoryIsFollowedOnceGitHubAnswers(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools", "implement orbit/gadgets")
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads)
	const key = "LEGION-1801"
	deliver(t, w, client, issue(key, "zeta/tools", "todo", true, "", 1))
	serveAndRecover(t, w, installs)
	if got := recordedIssue(t, w, key); got == nil || got.Repo != "zeta/tools" || got.LastDispatchSeq != 1 {
		t.Fatalf("%s is %s, want it recovered on zeta/tools at sequence 1", key, recordedAs(t, w, key))
	}
	deliver(t, w, client, issue(key, "orbit/gadgets", "todo", true, "", 2))
	if got := recordedIssue(t, w, key); got.Repo != "zeta/tools" || got.LastDispatchSeq != 2 || repoNoteOf(t, w, key) != nil {
		t.Fatalf("%s is %s, want it on zeta/tools at sequence 2 with no repository note while GitHub does not answer for orbit/gadgets",
			key, recordedAs(t, w, key))
	}
	installs.setFailing(nil, "implement orbit/gadgets")
	testwait.Eventually(t, key+" on orbit/gadgets once GitHub answers for it", func() bool {
		got := recordedIssue(t, w, key)
		return got != nil && got.Repo == "orbit/gadgets"
	})
	if got := recordedIssue(t, w, key); got.LastDispatchSeq != 2 || repoNoteOf(t, w, key) != nil {
		t.Fatalf("%s is %s, want it on orbit/gadgets at sequence 2, the edit, with no repository note", key, recordedAs(t, w, key))
	}
}

func TestAnEditPreparedBeforeARecoveryRecordedTheIssueIsFollowed(t *testing.T) {
	t.Parallel()
	const key = "LEGION-1803"
	h := newHeldEditRecovery(t, key)
	releaseNext := h.client.holdListing()
	t.Cleanup(releaseNext)
	h.installs.setFailing(nil, "implement zeta/tools")
	h.release()
	testwait.Eventually(t, "the next recovery's listing held", func() bool { return h.client.heldListingCount() == 2 })
	if got := recordedIssue(t, h.w, key); got != nil {
		t.Fatalf("%s is %s once the held recovery ended, want it unrecorded: its listing showed it on zeta/tools while GitHub "+
			"had not answered for zeta/tools as the pass took its set, so the pass deferred it", key, recordedAs(t, h.w, key))
	}
	h.installs.setFailing(nil, "implement orbit/gadgets")
	edit := issue(key, "orbit/gadgets", "todo", true, "", 2)
	prepared := prepareEvent(t, h.w, h.client, edit)
	if prepared.PreparedAgainst != "" || prepared.RepositoryRead != nil {
		t.Fatalf("the edit prepared while %s had no record = %+v, want no stamp of a record and no read for a correction", key, prepared)
	}
	releaseNext()
	testwait.Eventually(t, key+" recorded by the next recovery's listing", func() bool { return recordedIssue(t, h.w, key) != nil })
	if got := recordedIssue(t, h.w, key); got.Repo != "zeta/tools" || got.LastDispatchSeq != 1 {
		t.Fatalf("%s is %s, want the next recovery's listing, read before the edit, to record it on zeta/tools at sequence 1",
			key, recordedAs(t, h.w, key))
	}
	applyEvent(t, h.w, edit, prepared)
	testwait.Eventually(t, key+" on orbit/gadgets with no further event of it and no boot", func() bool {
		got := recordedIssue(t, h.w, key)
		return got != nil && got.Repo == "orbit/gadgets"
	})
	if got := recordedIssue(t, h.w, key); got.LastDispatchSeq != 2 || repoNoteOf(t, h.w, key) != nil {
		t.Fatalf("%s is %s, want it on orbit/gadgets at sequence 2, the edit, with no repository note", key, recordedAs(t, h.w, key))
	}
}

func TestAChildARecoveryFoundNewerThanItsListingIsRecordedByTheNextPass(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools")
	refresher := &heldRefresher{gate: make(chan struct{})}
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads, refresher.hold, heldUntilLetGo(t))
	const root, parent, child = "LEGION-1809", "LEGION-1810", "LEGION-1811"
	liveRoot(t, w, client, root)
	deliver(t, w, client, issue(child, "zeta/tools", "todo", false, parent, 1))
	if got := recordedIssue(t, w, child); got != nil {
		t.Fatalf("%s is %s while its parent is unrecorded and GitHub does not answer for zeta/tools, want it unrecorded", child, recordedAs(t, w, child))
	}
	refresher.park(t, w)
	installs.setFailing(nil, "implement zeta/tools")
	release := client.holdListing()
	t.Cleanup(release)
	refresher.release(t, w)
	testwait.Eventually(t, "the recovery's listing held", func() bool { return client.heldListingCount() == 1 })
	listed := client.listingCount()
	deliver(t, w, client, issue(child, "zeta/tools", "todo", false, parent, 2))
	deliver(t, w, client, issue(parent, "acme/widgets", "todo", false, root, 1))
	if got := recordedIssue(t, w, parent); got == nil || got.Tree != root {
		t.Fatalf("%s is %s, want it recorded in %s's tree by its own event", parent, recordedAs(t, w, parent), root)
	}
	if got := recordedIssue(t, w, child); got != nil {
		t.Fatalf("%s is %s after its event at 2, applied while its parent was unrecorded, want it unrecorded", child, recordedAs(t, w, child))
	}
	releaseNext := client.holdListing()
	t.Cleanup(releaseNext)
	release()
	testwait.Eventually(t, "the held recovery ended", func() bool {
		return len(w.recoveringReasons()) == 0 || client.listingCount() > listed
	})
	if len(w.recoveringReasons()) == 0 && recordedIssue(t, w, child) == nil {
		t.Fatalf("the held recovery let zeta/tools go with %s unrecorded: its listing, at 1, was older than the child's event at 2, and no later pass lists it", child)
	}
	releaseNext()
	testwait.Eventually(t, child+" recorded by a later recovery", func() bool { return recordedIssue(t, w, child) != nil })
	if got := recordedIssue(t, w, child); got.Repo != "zeta/tools" || got.Tree != root || got.LastDispatchSeq != 2 {
		t.Fatalf("%s is %s in tree %s, want it recorded on zeta/tools in %s's tree at sequence 2", child, recordedAs(t, w, child), got.Tree, root)
	}
}

type heldEditRecovery struct {
	w        *workflowRuntime
	client   *repositoryDispatch
	installs *installations
	release  func()
}

func newHeldEditRecovery(t *testing.T, key string) heldEditRecovery {
	t.Helper()
	installs := &installations{}
	installs.setFailing(errors.New("GitHub answered 502"), "implement zeta/tools", "implement orbit/gadgets")
	w, client, installs, _ := repositoryRigWith(t, installs, quickInstallReads, heldUntilLetGo(t))
	release := client.holdListing()
	t.Cleanup(release)
	deliver(t, w, client, issue(key, "zeta/tools", "todo", true, "", 1))
	if got := recordedIssue(t, w, key); got != nil {
		t.Fatalf("%s is %s while GitHub does not answer for zeta/tools, want it unrecorded", key, recordedAs(t, w, key))
	}
	testwait.Eventually(t, "the recovery's listing held", func() bool { return client.heldListingCount() == 1 })
	return heldEditRecovery{w: w, client: client, installs: installs, release: release}
}

func heldUntilLetGo(t *testing.T) func(*workflowRuntime) {
	t.Helper()
	calls := productionAppCalls()
	calls.attempt = testwait.Remaining(t)
	return func(w *workflowRuntime) { w.appCalls = &calls }
}

func (h heldEditRecovery) edit(t *testing.T, key, repo string, seq int64) {
	t.Helper()
	deliver(t, h.w, h.client, issue(key, repo, "todo", true, "", seq))
	if got := recordedIssue(t, h.w, key); got != nil {
		t.Fatalf("%s is %s after the edit to %s while GitHub does not answer for it, want it unrecorded", key, recordedAs(t, h.w, key), repo)
	}
}

func (h heldEditRecovery) letGo(t *testing.T) {
	t.Helper()
	h.installs.setFailing(nil, "implement zeta/tools")
	listed := h.client.listingCount()
	h.release()
	testwait.Eventually(t, "the held recovery ended", func() bool { return h.client.listingCount() > listed })
}

func recordedAs(t *testing.T, w *workflowRuntime, key string) string {
	t.Helper()
	got := recordedIssue(t, w, key)
	if got == nil {
		return "unrecorded"
	}
	said := "no repository note"
	if note := repoNoteOf(t, w, key); note != nil {
		said = fmt.Sprintf("the repository note at %s %q", note.ResolvedRepo, note.Note)
	}
	return fmt.Sprintf("recorded on %s at sequence %d, with %s", got.Repo, got.LastDispatchSeq, said)
}

func repoNoteOf(t *testing.T, w *workflowRuntime, key string) *record.RepoNote {
	t.Helper()
	var note *record.RepoNote
	if err := store.TransactWith(context.Background(), w.pool, pgx.TxOptions{AccessMode: pgx.ReadOnly}, func(ctx context.Context, tx pgx.Tx) error {
		var err error
		note, err = w.records.RepoNote(ctx, tx, key)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return note
}
