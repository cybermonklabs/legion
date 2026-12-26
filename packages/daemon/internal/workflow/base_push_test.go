package workflow

import (
	"context"
	"fmt"
	"slices"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

var basePushPhases = map[string]phase.Phase{
	"LEGION-208": phase.Reviewing, "LEGION-209": phase.Testing, "LEGION-210": phase.Testing, "LEGION-211": phase.Testing,
}

func basesMoved(t *testing.T, pool *pgxpool.Pool) map[string]string {
	t.Helper()
	rows, err := pool.Query(t.Context(), "select issue, base_moved from pull_requests order by issue")
	if err != nil {
		t.Fatalf("read the moved bases: %v", err)
	}
	defer rows.Close()
	moved := map[string]string{}
	for rows.Next() {
		var issue, base string
		if err := rows.Scan(&issue, &base); err != nil {
			t.Fatalf("read the moved bases: %v", err)
		}
		moved[issue] = base
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the moved bases: %v", err)
	}
	return moved
}

func assertBasesMoved(t *testing.T, pool *pgxpool.Pool, want map[string]string) {
	t.Helper()
	got := basesMoved(t, pool)
	if len(got) != len(want) {
		t.Fatalf("moved bases = %v, want %v", got, want)
	}
	for issue, moved := range want {
		if got[issue] != moved {
			t.Fatalf("moved bases = %v, want %v", got, want)
		}
	}
}

func assertPhasesLeftAsThey(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	for issue, want := range basePushPhases {
		var got string
		if err := pool.QueryRow(t.Context(), "select phase from issues where key = $1", issue).Scan(&got); err != nil {
			t.Fatalf("read the phase of %s: %v", issue, err)
		}
		if phase.Phase(got) != want {
			t.Fatalf("%s is in %s after the push to a base, want it left in %s", issue, got, want)
		}
	}
	assertOutboxKinds(t, pool, []string{})
}

func seedBasePushTree(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	root := "LEGION-208"
	seedAt(t, pool, record.Issue{Key: root, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root, Project: "LEGION",
		Title: "root", Phase: basePushPhases[root], Generation: 1, Status: "needs_review", Rank: "U"}, basePushPhases[root])
	for _, child := range []string{"LEGION-209", "LEGION-210", "LEGION-211"} {
		parent := root
		seedAt(t, pool, record.Issue{Key: child, Repo: "sjawhar/legion", DefaultBranch: "main", GitHubRepo: "sjawhar/legion", Tree: root, Project: "LEGION",
			Title: "child", Parent: &parent, Phase: basePushPhases[child], Generation: 1, Status: "testing", Rank: "V", LastDispatchSeq: 1}, basePushPhases[child])
	}
	for _, pr := range []record.PullRequest{
		{Issue: root, Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: "head-208", Failing: []string{}, State: record.PullRequestOpen},
		{Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 43, Branch: "legion/LEGION-209", Base: "main", HeadSHA: "head-209", Failing: []string{}, State: record.PullRequestOpen},
		{Issue: "LEGION-210", Repo: "sjawhar/legion", Number: 44, Branch: "legion/LEGION-210", Base: "release/1.0", HeadSHA: "head-210", Failing: []string{}, State: record.PullRequestOpen},
		{Issue: "LEGION-211", Repo: "sjawhar/legion", Number: 45, Branch: "legion/LEGION-211", Base: "main", HeadSHA: "head-211", Failing: []string{}, State: record.PullRequestClosed},
	} {
		seedPR(t, pool, pr)
	}
}

func TestABasePushMarksEveryOpenPullRequestOnThatBase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBasePushTree(t, pool)

	applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil),
		intake.BasePush{Repo: "sjawhar/legion", Branch: "main", After: "main-moved"})

	assertBasesMoved(t, pool, map[string]string{"LEGION-208": "main-moved", "LEGION-209": "main-moved", "LEGION-210": "", "LEGION-211": ""})
	assertPhasesLeftAsThey(t, pool)
}

func TestABasePushDoesNotMakeAnUnrelatedFactWaitForSettlementPerPullRequest(t *testing.T) {
	t.Parallel()
	const openPullRequests = 754
	const controlBase = "release/1.0"
	pool := migratedPool(t)
	push := intake.BasePush{Repo: "sjawhar/legion", Branch: "main", Before: headOne, After: headTwo}
	seedRecord(t, pool, func(tx pgx.Tx) error {
		_, err := tx.Exec(t.Context(), `
			with fixture as (
				select n, 'LEGION-' || n as issue from generate_series(1, $1::integer + 1) n
			), seeded as (
				insert into issues (key, tree, project, title, phase, generation, status, rank, last_dispatch_seq, repo, github_repo, default_branch)
				select issue, issue, 'LEGION', issue, 'reviewing', 1, 'needs_review', n::text, 1, $2, $2, $3
				from fixture returning key
			)
			insert into pull_requests (issue, repo, number, branch, base, head_sha, head_updated_at, failing, check_runs,
				generation, snapshot, fix_attempts, blocked_attempts, head_counted, merge_state)
			select issue, $2, n, 'legion/' || issue, case when n <= $1 then $3 else $4 end, $5, now(), '[]', '[]',
				1, '', 0, 0, '', $6
			from fixture join seeded on seeded.key = fixture.issue`,
			openPullRequests, push.Repo, push.Branch, controlBase, headThree, record.MergeStateClean)
		return err
	})

	cfg := pool.Config()
	batchTracer, ok := cfg.ConnConfig.Tracer.(pgx.BatchTracer)
	if !ok {
		t.Fatalf("the fixture's tracer %T cannot observe PostgreSQL batches", cfg.ConnConfig.Tracer)
	}
	trace := &basePushWorkTrace{QueryTracer: cfg.ConnConfig.Tracer, BatchTracer: batchTracer}
	cfg.ConnConfig.Tracer = trace
	ctx, cancel := context.WithCancel(testwait.Context(t))
	defer cancel()
	counted, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(counted.Close)
	facts := &basePushFactPool{Pool: testpg.ForProject(counted).(*store.Pool)}
	release, err := facts.FactGate(ctx, true)
	if err != nil {
		t.Fatal(err)
	}
	defer release()

	startFact := func(ctx context.Context, source, id string, fact intake.Fact, handler intake.Handler) <-chan error {
		done := make(chan error, 1)
		go func() {
			result, err := intake.ApplyFact(ctx, facts, source, id, fact, handler, admissionStub{})
			if err == nil && (result.Refusal != nil || result.Duplicate || result.Unspent || result.OutdatedBy != 0) {
				err = fmt.Errorf("unexpected result: %+v", result)
			}
			done <- err
		}()
		return done
	}
	waitForQueue := func(id string, queued int, done <-chan error) {
		t.Helper()
		testwait.Eventually(t, id+" to queue on the fact gate", func() bool {
			select {
			case err := <-done:
				t.Fatalf("%s returned before queuing on the fact gate: %v", id, err)
			default:
			}
			return facts.FactGateWaiting() == queued
		})
	}

	engine := testEngine(config.DesignGateRootIssues, nil)
	var owed []BaseRead
	var wrongTarget string
	engine.cfg.ReadBaseMergeStates = func(repo, base string, reads []BaseRead) {
		if repo != push.Repo || base != push.Branch {
			wrongTarget = repo + " " + base
		}
		owed = append(owed, reads...)
	}
	pushDone := startFact(context.WithValue(ctx, basePushWorkTraceKey{}, facts), "github", "base-push", push, basePushSettler{engine})
	waitForQueue("the base push", 1, pushDone)
	peer := intake.DispatchIssue{Key: "LEGION-9000", Type: "issue.updated", Seq: 1, Status: "backlog"}
	peerDone := startFact(ctx, "dispatch", "unrelated-issue", peer, testEngine(config.DesignGateRootIssues, nil))
	waitForQueue("the Dispatch fact for "+peer.Key, 2, peerDone)
	release()

	if err := testwait.Receive(t, "the base push to finish", pushDone); err != nil {
		t.Fatalf("apply the base push: %v", err)
	}
	if err := testwait.Receive(t, "the unrelated fact to finish", peerDone); err != nil {
		t.Fatalf("apply the Dispatch fact for %s: %v", peer.Key, err)
	}
	if jobs := drainBaseRechecks(t, pool, engine); jobs != 1 {
		t.Fatalf("the base push persisted %d recheck discovery jobs, want 1", jobs)
	}
	var updated, control, total, processed int
	err = pool.QueryRow(ctx, `
		select count(*) filter (where repo = $1 and base = $2 and state = 'open'
					and number between 1 and $5 - 1 and base_moved = $3 and merge_read_fence = $6),
		       count(*) filter (where repo = $1 and number = $5 and base = $4 and state = 'open'
					and base_moved = '' and merge_read_fence = $7),
		       count(*),
		       (select count(*) from processed_events where source = 'dispatch' and event_id = 'unrelated-issue')
		from pull_requests`,
		push.Repo, push.Branch, push.After, controlBase, openPullRequests+1, engine.Now(), time.Time{}).
		Scan(&updated, &control, &total, &processed)
	if err != nil {
		t.Fatalf("read the committed base updates and unrelated fact: %v", err)
	}
	if updated != openPullRequests || control != 1 || total != openPullRequests+1 || processed != 1 {
		t.Fatalf("after pushing %s to %s, got %d pull requests at the new base and fence, %d unchanged on %s, %d total rows and %d processed unrelated facts; want %d, 1, %d and 1",
			push.After, push.Branch, updated, control, controlBase, total, processed, openPullRequests, openPullRequests+1)
	}
	if wrongTarget != "" {
		t.Fatalf("the base push requested a recheck for %s, want %s %s", wrongTarget, push.Repo, push.Branch)
	}
	if len(owed) != openPullRequests {
		t.Fatalf("the base push requested %d rechecks, want %d", len(owed), openPullRequests)
	}
	seen := make([]bool, openPullRequests+1)
	for _, read := range owed {
		if read.Repo != push.Repo || read.Number < 1 || read.Number > openPullRequests {
			t.Fatalf("the base push requested a recheck for %s#%d, outside the open pull requests on %s", read.Repo, read.Number, push.Branch)
		}
		if seen[read.Number] {
			t.Fatalf("the base push requested multiple rechecks for %s#%d", read.Repo, read.Number)
		}
		if read.Once {
			t.Fatalf("the base push limited the recheck for reviewing pull request %s#%d to one attempt", read.Repo, read.Number)
		}
		seen[read.Number] = true
	}
	if trace.sent.Load() == 0 {
		t.Fatal("the traced pool saw no database calls for the base push")
	}
	t.Logf("verified %d updated base rows and rechecks, one unchanged release row and the committed fact for %s", updated, peer.Key)
	inGate := trace.inGate.Load()
	t.Logf("the base push held the fact gate for %s across %d PostgreSQL calls", facts.hold, inGate)
	if facts.hold <= 0 || inGate == 0 {
		t.Fatal("the fixture did not observe the base push acquire, use and release the fact gate")
	}
	if inGate >= openPullRequests {
		t.Errorf("the base push made %d PostgreSQL calls under the fact gate, want fewer than one per open pull request (%d)", inGate, openPullRequests)
	}
	if got := trace.settlingWhileWaiting.Load(); got >= openPullRequests {
		t.Errorf("settling the base push made %d PostgreSQL calls while the Dispatch fact for %s waited on the fact gate, want fewer than one settlement call per open pull request (%d)",
			got, peer.Key, openPullRequests)
	}
}

func drainBaseRechecks(t *testing.T, pool *pgxpool.Pool, engine *Engine) int {
	t.Helper()
	ctx := t.Context()
	now := engine.Now()
	rows, err := store.ReadOnly(ctx, pool, "list base recheck jobs", func(ctx context.Context, tx pgx.Tx) ([]record.OutboxRow, error) {
		return engine.store.DueRows(ctx, tx, engine.Project(), "", []record.OutboxKind{record.OutboxKindBaseRecheck}, now)
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, due := range rows {
		var job record.OutboxRow
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			var err error
			var claimed bool
			job, claimed, err = engine.store.ClaimRow(ctx, tx, due.ID, now, time.Minute)
			if err == nil && !claimed {
				return fmt.Errorf("did not claim base recheck job %d", due.ID)
			}
			return err
		}); err != nil {
			t.Fatal(err)
		}
		payload, err := record.DecodeOutboxPayload(job)
		if err != nil {
			t.Fatal(err)
		}
		work, ok := payload.(record.BaseRecheck)
		if !ok {
			t.Fatalf("base recheck job %d decoded as %T", job.ID, payload)
		}
		pulls, err := store.ReadOnly(ctx, pool, "discover the pull requests due a mergeability read", func(ctx context.Context, tx pgx.Tx) ([]record.BaseReadTarget, error) {
			return engine.DiscoverBaseRechecks(ctx, tx, work)
		})
		if err != nil {
			t.Fatal(err)
		}
		if err := store.Transact(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
			return engine.store.FinishLeasedOutbox(ctx, tx, job.ID, job.LeaseToken)
		}); err != nil {
			t.Fatal(err)
		}
		var reads []BaseRead
		for _, pr := range pulls {
			reads = append(reads, BaseRead{PullRequestKey: PullRequestKey{Repo: pr.Repo, Number: pr.Number}, Once: pr.Once})
		}
		if len(reads) > 0 {
			engine.cfg.ReadBaseMergeStates(work.Repo, work.Branch, reads)
		}
	}
	return len(rows)
}

type basePushSettlingKey struct{}

type basePushSettler struct{ *Engine }

func (settler basePushSettler) SettleFact(ctx context.Context, tx pgx.Tx) error {
	return settler.Engine.SettleFact(context.WithValue(ctx, basePushSettlingKey{}, true), tx)
}

type basePushWorkTraceKey struct{}

type basePushFactPool struct {
	*store.Pool
	held atomic.Bool
	hold time.Duration
}

func (pool *basePushFactPool) FactGate(ctx context.Context, exclusive bool) (func(), error) {
	release, err := pool.Pool.FactGate(ctx, exclusive)
	if err != nil || ctx.Value(basePushWorkTraceKey{}) != pool {
		return release, err
	}
	acquired := time.Now()
	pool.held.Store(true)
	return func() {
		if pool.held.Swap(false) {
			pool.hold += time.Since(acquired)
		}
		release()
	}, nil
}

type basePushWorkTrace struct {
	pgx.QueryTracer
	pgx.BatchTracer
	sent                 atomic.Int64
	inGate               atomic.Int64
	settlingWhileWaiting atomic.Int64
}

func (trace *basePushWorkTrace) count(ctx context.Context) {
	if facts, ok := ctx.Value(basePushWorkTraceKey{}).(*basePushFactPool); ok {
		trace.sent.Add(1)
		if facts.held.Load() {
			trace.inGate.Add(1)
		}
		if ctx.Value(basePushSettlingKey{}) == true && facts.FactGateWaiting() > 0 {
			trace.settlingWhileWaiting.Add(1)
		}
	}
}

func (trace *basePushWorkTrace) TraceQueryStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceQueryStartData) context.Context {
	trace.count(ctx)
	return trace.QueryTracer.TraceQueryStart(ctx, conn, data)
}

func (trace *basePushWorkTrace) TraceBatchStart(ctx context.Context, conn *pgx.Conn, data pgx.TraceBatchStartData) context.Context {
	trace.count(ctx)
	return trace.BatchTracer.TraceBatchStart(ctx, conn, data)
}

func TestAPushToABaseNothingIsRecordedOnChangesNothing(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBasePushTree(t, pool)

	applyRefusingNothing(t, pool, testEngine(config.DesignGateRootIssues, nil),
		intake.BasePush{Repo: "sjawhar/legion", Branch: "bot/nightly-sweep-7", After: "sweep-head"},
		intake.BasePush{Repo: "sjawhar/legion", Branch: "release/2.0", After: "release-head"})

	assertBasesMoved(t, pool, map[string]string{"LEGION-208": "", "LEGION-209": "", "LEGION-210": "", "LEGION-211": ""})
	assertPhasesLeftAsThey(t, pool)
}

func TestEachBasePushIsToldWithTheCommitsItMovedItsBranchBetween(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	seedBasePushTree(t, pool)
	engine := testEngine(config.DesignGateRootIssues, nil)
	var told []string
	engine.cfg.BasePushed = func(repo, branch, before, after string) {
		told = append(told, repo+" "+branch+" "+before+".."+after)
	}

	applyRefusingNothing(t, pool, engine,
		intake.BasePush{Repo: "sjawhar/legion", Branch: "main", Before: "main-before", After: "main-moved"},
		intake.BasePush{Repo: "sjawhar/legion", Branch: "bot/nightly-sweep-7", Before: "sweep-before", After: "sweep-head"})

	if want := []string{"sjawhar/legion main main-before..main-moved", "sjawhar/legion bot/nightly-sweep-7 sweep-before..sweep-head"}; !slices.Equal(told, want) {
		t.Fatalf("the base pushes told %q, want %q", told, want)
	}
}

func TestAPushOfALinkedHeadMovesTheBaseOfEachPullRequestOnIt(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), stepEngine(nil)
	var reads []string
	engine.cfg.ReadBaseMergeStates = func(_, base string, owed []BaseRead) {
		for _, read := range owed {
			reads = append(reads, base+": "+prName(read.Repo, read.Number))
		}
	}
	var told []string
	engine.cfg.BasePushed = func(repo, branch, before, after string) {
		told = append(told, repo+" "+branch+" "+before+".."+after)
	}
	root := stepRoot(t, pool, phase.Implementing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), Base: "main", HeadSHA: "head", Failing: []string{}})
	release := intake.PullRequestLink{Repo: "sjawhar/legion", Number: 7000}
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of sjawhar/legion#7000", apply("linked", linkEvent(t, pool, root.Key, "", 2, release)))
	read := linkRead(root.Key, release.Repo, release.Number, record.PullRequestOpen, "main")
	read.Base = "release/1.0"
	mustSpend(t, "the read of sjawhar/legion#7000", apply("read", read))
	if linked := storedPullRequest(t, pool, release.Repo, release.Number); linked == nil || !linked.Linked || linked.Branch != "main" {
		t.Fatalf("premise: sjawhar/legion#7000 is %+v, want it recorded as linked with its head on main", linked)
	}

	mustSpend(t, "the push onto main", apply("push", intake.Push{Repo: "sjawhar/legion", Branch: "main", Before: read.HeadSHA, After: "main-2",
		Pusher: "someone", Sender: "someone"}))

	if linked := storedPullRequest(t, pool, release.Repo, release.Number); !holdsPush(*linked, read.HeadSHA, "main-2") || linked.BaseMoved != "" {
		t.Fatalf("after the push onto main sjawhar/legion#7000 holds the pushes %+v and its base moved to %q, want the push %s..main-2 held and its base, release/1.0, unmoved",
			linked.Pushes, linked.BaseMoved, read.HeadSHA)
	}
	if own := storedPullRequest(t, pool, "sjawhar/legion", 42); own.BaseMoved != "main-2" {
		t.Fatalf("after the push onto main #42 records its base moved to %q, want main-2: main is #42's base as well as #7000's head", own.BaseMoved)
	}
	if want := []string{"main: sjawhar/legion#42"}; !slices.Equal(reads, want) {
		t.Fatalf("the push onto main asked for the base reads %q, want %q", reads, want)
	}
	pushed := "sjawhar/legion main " + read.HeadSHA + "..main-2"
	if want := []string{pushed}; !slices.Equal(told, want) {
		t.Fatalf("the push onto main told the base pushes %q, want exactly %q", told, want)
	}
}

func TestAPushOfARenamedLinksHeadMovesTheBaseUnderTheRepositoryGitHubPushedTo(t *testing.T) {
	t.Parallel()
	pool, engine := migratedPool(t), stepEngine(nil)
	var reads []string
	engine.cfg.ReadBaseMergeStates = func(repo, base string, owed []BaseRead) {
		for _, read := range owed {
			reads = append(reads, repo+" "+base+": "+prName(read.Repo, read.Number))
		}
	}
	var told []string
	engine.cfg.BasePushed = func(repo, branch, before, after string) {
		told = append(told, repo+" "+branch+" "+before+".."+after)
	}
	root := stepRoot(t, pool, phase.Implementing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: root.Key, Repo: "sjawhar/legion", Number: 42,
		Branch: claim.IssueBranch(root.Key), Base: "main", HeadSHA: "head", Failing: []string{}})
	legacy := intake.PullRequestLink{Repo: "sjawhar/legion-legacy", Number: 7000}
	legacyIssue := record.Issue{Key: "LEGION-209", Tree: "LEGION-209", Project: "LEGION", Repo: legacy.Repo,
		GitHubRepo: legacy.Repo, DefaultBranch: "main", Title: "still recorded under the old name",
		Generation: 1, Status: "testing", Rank: "V"}
	seedAt(t, pool, legacyIssue, phase.Testing)
	seedPR(t, pool, record.PullRequest{State: record.PullRequestOpen, Issue: legacyIssue.Key, Repo: legacy.Repo, Number: 43,
		Branch: claim.IssueBranch(legacyIssue.Key), Base: "main", HeadSHA: "legacy-head", Failing: []string{}})
	apply := applyFacts(t, pool, engine)
	mustSpend(t, "the link of sjawhar/legion-legacy#7000", apply("linked", linkEvent(t, pool, root.Key, "", 2, legacy)))
	read := linkRead(root.Key, legacy.Repo, legacy.Number, record.PullRequestOpen, "main")
	read.HeadRepo, read.BaseRepo, read.Base = "sjawhar/legion", "sjawhar/legion", "release/1.0"
	mustSpend(t, "the read of sjawhar/legion-legacy#7000", apply("read", read))
	if linked := storedPullRequest(t, pool, legacy.Repo, legacy.Number); linked == nil || !linked.Linked || linked.Branch != "main" {
		t.Fatalf("premise: sjawhar/legion-legacy#7000 is %+v, want it recorded as linked with its head on main", linked)
	}

	mustSpend(t, "the push onto main", apply("push", intake.Push{Repo: legacy.Repo, Branch: "main", BaseRepo: "sjawhar/legion", Before: read.HeadSHA,
		After: "main-2", Pusher: "someone", Sender: "someone"}))

	if linked := storedPullRequest(t, pool, legacy.Repo, legacy.Number); !holdsPush(*linked, read.HeadSHA, "main-2") || linked.BaseMoved != "" {
		t.Fatalf("after the push onto main sjawhar/legion-legacy#7000 holds the pushes %+v and its base moved to %q, want the push %s..main-2 held and its base, release/1.0, unmoved",
			linked.Pushes, linked.BaseMoved, read.HeadSHA)
	}
	if own := storedPullRequest(t, pool, "sjawhar/legion", 42); own.BaseMoved != "main-2" {
		t.Fatalf("after the push onto main #42 records its base moved to %q, want main-2: GitHub pushed main of sjawhar/legion, the repository #42 is recorded in", own.BaseMoved)
	}
	if old := storedPullRequest(t, pool, legacy.Repo, 43); old == nil || old.BaseMoved != "main-2" {
		t.Fatalf("after the push onto main the old-spelling pull request #43 is %+v, want its base moved to main-2", old)
	}
	if want := []string{"sjawhar/legion main: sjawhar/legion#42", "sjawhar/legion main: sjawhar/legion-legacy#43"}; !slices.Equal(reads, want) {
		t.Fatalf("the push onto main asked for the base reads %q, want %q", reads, want)
	}
	if want := []string{"sjawhar/legion main " + read.HeadSHA + "..main-2"}; !slices.Equal(told, want) {
		t.Fatalf("the push onto main told the base pushes %q, want exactly %q", told, want)
	}
}

func TestABasePushOnlyUpdatesTheServedRepository(t *testing.T) {
	t.Parallel()
	const pushed = "acme/widgets"
	const partner = "acme/old-widgets"
	for _, tc := range []struct {
		name          string
		fact          intake.Fact
		partnerServed bool
		partnerBase   string
	}{
		{"ordinary base push", intake.BasePush{Repo: pushed, Branch: "main", After: headTwo}, true, ""},
		{"linked head with an old recorded name", intake.Push{Repo: partner, BaseRepo: pushed, Branch: "main", After: headTwo}, true, ""},
		{"both names serve the same repository", intake.BasePush{Repo: pushed, Branch: "main", After: headTwo}, false, headTwo},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			pool, engine := migratedPool(t), stepEngine(nil)
			engine.cfg.RepositoryRenames = ghrepo.MustRenames(ghrepo.MustRename(partner, pushed))
			repositories := fixedRepositories{served: map[string]string{pushed: "main"}}
			if tc.partnerServed {
				repositories.served[partner] = "main"
			}
			engine.cfg.Repositories = repositories
			engine.cfg.SameServingRepo = func(a, b ghrepo.Repository) bool {
				served := func(repo ghrepo.Repository) bool { return repositories.served[repo.String()] != "" }
				renames := engine.cfg.RepositoryRenames
				return renames.Serving(a, served) == renames.Serving(b, served)
			}
			var read []PullRequestKey
			engine.cfg.ReadBaseMergeStates = func(repo, _ string, owed []BaseRead) {
				if repo != pushed {
					t.Errorf("the recheck goes to %s, want %s", repo, pushed)
				}
				for _, pr := range owed {
					read = append(read, pr.PullRequestKey)
				}
			}
			for _, row := range []struct {
				issue  string
				repo   string
				number int
			}{{"LEGION-208", pushed, 42}, {"LEGION-209", partner, 43}} {
				seedAt(t, pool, record.Issue{Key: row.issue, Tree: row.issue, Project: "LEGION", Repo: row.repo,
					GitHubRepo: row.repo, DefaultBranch: "main", Title: row.repo, Generation: 1, Status: "testing", Rank: "U"}, phase.Testing)
				seedPR(t, pool, record.PullRequest{Issue: row.issue, Repo: row.repo, Number: row.number,
					Branch: claim.IssueBranch(row.issue), Base: "main", State: record.PullRequestOpen, HeadSHA: headOne})
			}
			applyRefusingNothing(t, pool, engine, tc.fact)
			assertBasesMoved(t, pool, map[string]string{"LEGION-208": headTwo, "LEGION-209": tc.partnerBase})
			want := []PullRequestKey{{Repo: pushed, Number: 42}}
			if tc.partnerBase != "" {
				want = append(want, PullRequestKey{Repo: partner, Number: 43})
			}
			if !slices.Equal(read, want) {
				t.Fatalf("rechecks %v, want %v", read, want)
			}
		})
	}
}
