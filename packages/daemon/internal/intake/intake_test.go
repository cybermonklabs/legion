package intake

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/lockwaittest"
	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/record/recordtest"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testlog"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testpg/testdb"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

type handlerFunc func(context.Context, pgx.Tx, Fact) (Result, error)

func (f handlerFunc) Apply(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
	return f(ctx, tx, fact)
}

func filtersTake(filters []string, subject string) bool {
	return slices.ContainsFunc(filters, func(filter string) bool { return server.SubjectMatchesFilter(subject, filter) })
}

func TestApplyFactCommitsRefusalAndLaterHandlers(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	createWrites(t, pool)
	ctx := context.Background()
	refusal := &Refusal{Status: 409, Code: "DESIGN_GATE_CLOSED", Message: "approve version 3"}

	result, err := ApplyFact(ctx, counted, "dispatch", "event-refusal", DispatchIssue{Key: "LEGION-208"},
		writeHandler("first", refusal),
		writeHandler("later", nil),
	)
	if err != nil {
		t.Fatalf("ApplyFact: %v", err)
	}
	if !reflect.DeepEqual(result.Refusal, refusal) {
		t.Fatalf("refusal = %#v, want %#v", result.Refusal, refusal)
	}
	if got := writeCount(t, pool); got != 2 {
		t.Fatalf("committed writes = %d, want 2", got)
	}
	if got, want := writeHandlers(t, pool), []string{"first", "later"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("handler order = %#v, want %#v", got, want)
	}
}

func TestApplyFactDeduplicatesBeforeHandlers(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	createWrites(t, pool)
	ctx := context.Background()

	if _, err := ApplyFact(ctx, counted, "dispatch", "event-duplicate", DispatchIssue{Key: "LEGION-208"}, writeHandler("first", nil)); err != nil {
		t.Fatalf("first ApplyFact: %v", err)
	}
	result, err := ApplyFact(ctx, counted, "dispatch", "event-duplicate", DispatchIssue{Key: "LEGION-208"}, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		return Result{}, errors.New("duplicate reached a handler")
	}))
	if err != nil {
		t.Fatalf("duplicate ApplyFact: %v", err)
	}
	if result.Duplicate != true || result.Refusal != nil {
		t.Fatalf("duplicate result = %#v, want a duplicate with no refusal", result)
	}
	if got := writeCount(t, pool); got != 1 {
		t.Fatalf("writes after duplicate = %d, want 1", got)
	}
}

func TestAppliedNamesOnlyTheFactsApplyFactAppliedFromTheSource(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	ctx := context.Background()
	for _, event := range []struct{ source, id string }{{"supervise", "ready-1"}, {"supervise", "failed-2"}, {"dispatch", "ready-3"}} {
		if _, err := ApplyFact(ctx, counted, event.source, event.id, DispatchIssue{Key: "LEGION-208"}); err != nil {
			t.Fatalf("apply %s/%s: %v", event.source, event.id, err)
		}
	}
	applied, err := Applied(ctx, pool, "supervise", []string{"ready-1", "failed-2", "ready-3", "never-4"})
	if err != nil {
		t.Fatalf("Applied: %v", err)
	}
	if want := map[string]bool{"ready-1": true, "failed-2": true}; !reflect.DeepEqual(applied, want) {
		t.Fatalf("Applied = %v, want %v", applied, want)
	}
	if none, err := Applied(ctx, pool, "supervise", nil); err != nil || len(none) != 0 {
		t.Fatalf("Applied of no ids = %v, %v; want none and no error", none, err)
	}
}

func TestAppliedAnswersAnIDHoldingNULThatApplyFactRecordedAsApplied(t *testing.T) {
	t.Parallel()
	pool := testpg.ForProject(migratedPool(t))
	ctx := context.Background()
	const id = "handoff:LEGION-208:1:1:1:implementer:implementing:1:commit\x00sha:"
	if _, err := ApplyFact(ctx, pool, "api", id, DispatchIssue{Key: "LEGION-208"}); err != nil {
		t.Fatalf("apply %q: %v", id, err)
	}
	applied, err := Applied(ctx, pool, "api", []string{id, "never\x00applied", "never-applied"})
	if err != nil {
		t.Fatalf("Applied: %v", err)
	}
	if want := map[string]bool{id: true}; !reflect.DeepEqual(applied, want) {
		t.Fatalf("Applied = %#v, want %#v", applied, want)
	}
	if result, err := ApplyFact(ctx, pool, "api", id, DispatchIssue{Key: "LEGION-208"}); err != nil || !result.Duplicate {
		t.Fatalf("ApplyFact of %q again = %+v, %v; want the duplicate it is", id, result, err)
	}
}

func TestApplyFactRollsBackHandlerAndDeduplicationOnError(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	createWrites(t, pool)
	ctx := context.Background()

	_, err := ApplyFact(ctx, counted, "dispatch", "event-rollback", DispatchIssue{Key: "LEGION-208"},
		writeHandler("rolled-back", nil),
		handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errors.New("handler failed") }),
	)
	if err == nil || !strings.Contains(err.Error(), "handler failed") {
		t.Fatalf("ApplyFact error = %v, want handler error", err)
	}
	if got := writeCount(t, pool); got != 0 {
		t.Fatalf("writes after rollback = %d, want 0", got)
	}

	if _, err := ApplyFact(ctx, counted, "dispatch", "event-rollback", DispatchIssue{Key: "LEGION-208"}, writeHandler("retry", nil)); err != nil {
		t.Fatalf("retry ApplyFact: %v", err)
	}
	if got := writeCount(t, pool); got != 1 {
		t.Fatalf("writes after retry = %d, want 1", got)
	}
}

func TestApplyFactSettlesAViewByWhetherItsIssueIsRecorded(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	ctx := context.Background()
	var seen []DispatchIssue
	recorder := handlerFunc(func(_ context.Context, _ pgx.Tx, fact Fact) (Result, error) {
		seen = append(seen, fact.(DispatchIssue))
		return Result{}, nil
	})
	apply := func(id string, fact Fact) {
		t.Helper()
		if _, err := ApplyFact(ctx, counted, "test", id, fact, recorder); err != nil {
			t.Fatalf("ApplyFact %s: %v", id, err)
		}
	}
	event := DispatchIssue{Key: "LEGION-208", Seq: 5, Status: "todo", HandedOver: true, ActorSession: "session", ResolvedRepo: "acme/widgets"}
	reread := map[string][]string{"LEGION-214": nil}
	ancestry := []string{"LEGION-169", "LEGION-168"}
	view := DispatchIssue{Key: "LEGION-208", Seq: 7, Status: "backlog", ResolvedRepo: "acme/widgets", Ancestry: ancestry, Reread: reread, Observed: true, Delivered: &event}
	apply("unrecorded", view)
	if want := (DispatchIssue{Key: "LEGION-208", Seq: 7, Status: "backlog", ResolvedRepo: "acme/widgets", Ancestry: ancestry, Reread: reread}); len(seen) != 1 || !reflect.DeepEqual(seen[0], want) {
		t.Fatalf("the handlers saw %+v for an unrecorded issue's view, want only %+v", seen, want)
	}
	if err := pgx.BeginFunc(ctx, pool, func(tx pgx.Tx) error {
		return recordtest.WriteIssue(ctx, tx, record.NewStore(), record.Issue{Key: "LEGION-208", Tree: "LEGION-208", Project: "LEGION", Title: "root", Phase: phase.Admitted,
			Generation: 1, Status: "in_progress", Rank: "U", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})

	}); err != nil {
		t.Fatalf("record LEGION-208: %v", err)
	}
	seen = nil
	apply("recorded", view)
	apply("recorded-release", DispatchIssue{Key: "LEGION-208", Seq: 8, Status: "todo", HandedOver: true, ResolvedRepo: "acme/widgets", Observed: true})
	delivered := event
	delivered.Ancestry, delivered.Reread = ancestry, reread
	if len(seen) != 1 || !reflect.DeepEqual(seen[0], delivered) {
		t.Fatalf("the handlers saw %+v once the issue was recorded, want only the delivered event %+v", seen, delivered)
	}
}

func TestOnCommitRunsOnlyAfterTheFactCommits(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	createWrites(t, pool)
	ctx := context.Background()
	var ran []string
	hooked := func(name string) Handler {
		return handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
			if _, err := writeHandler(name, nil).Apply(ctx, tx, fact); err != nil {
				return Result{}, err
			}
			pg.OnCommit(ctx, func() { ran = append(ran, fmt.Sprintf("%s saw %d", name, writeCount(t, pool))) })
			return Result{}, nil
		})
	}

	if _, err := ApplyFact(ctx, counted, "dispatch", "event-hooks-rolled-back", DispatchIssue{Key: "LEGION-208"},
		hooked("first"),
		handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errors.New("handler failed") }),
	); err == nil {
		t.Fatal("ApplyFact with a failing handler succeeded")
	}
	if len(ran) != 0 {
		t.Fatalf("hooks %v ran for a fact that rolled back", ran)
	}

	for range 2 {
		if _, err := ApplyFact(ctx, counted, "dispatch", "event-hooks", DispatchIssue{Key: "LEGION-208"}, hooked("first"), hooked("second")); err != nil {
			t.Fatalf("ApplyFact: %v", err)
		}
	}
	if fmt.Sprint(ran) != "[first saw 2 second saw 2]" {
		t.Fatalf("hooks ran %v; want both once, in order, each seeing both committed writes", ran)
	}
}

func TestACancelAtCommitStillCommitsTheFactAndRunsItsHooks(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	createWrites(t, pool)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ran []string
	hooked := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if _, err := writeHandler("first", nil).Apply(ctx, tx, fact); err != nil {
			return Result{}, err
		}
		pg.OnCommit(ctx, func() { ran = append(ran, fmt.Sprintf("saw %d", writeCount(t, pool))) })
		return Result{}, nil
	})

	if _, err := ApplyFact(ctx, cancelAtCommit{TxPool: counted, cancel: cancel}, "dispatch", "event-cancel-at-commit", DispatchIssue{Key: "LEGION-208"}, hooked); err != nil {
		t.Fatalf("ApplyFact with its context canceled at commit: %v", err)
	}
	if ctx.Err() == nil {
		t.Fatal("the caller's context was not canceled at commit, so this proves nothing")
	}
	if fmt.Sprint(ran) != "[saw 1]" {
		t.Fatalf("hooks ran %v; want one, seeing the committed write", ran)
	}
}

func TestAFactWhoseContextEndedBeforeItsCommitDoesNotCommit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	createWrites(t, pool)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ran []string
	cutWhileRunning := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if _, err := writeHandler("first", nil).Apply(ctx, tx, fact); err != nil {
			return Result{}, err
		}
		pg.OnCommit(ctx, func() { ran = append(ran, "hook") })
		cancel()
		return Result{}, nil
	})

	if _, err := ApplyFact(ctx, counted, "dispatch", "event-cut-before-commit", DispatchIssue{Key: "LEGION-208"}, cutWhileRunning); !errors.Is(err, context.Canceled) {
		t.Fatalf("ApplyFact with its context canceled before its commit = %v, want context.Canceled", err)
	}
	if len(ran) != 0 {
		t.Fatalf("hooks %v ran for a fact whose context ended before its commit", ran)
	}
	if got := writeCount(t, pool); got != 0 {
		t.Fatalf("%d writes committed for a fact whose context ended before its commit, want none", got)
	}
}

func TestAFactCancelledAfterItsIDReadDoesNotCommit(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	createWrites(t, pool)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	var ran atomic.Int32
	cut := testdb.CancelAfterScan(counted, "pg_current_xact_id_if_assigned", cancel)

	if _, err := ApplyFact(ctx, cut, "dispatch", "event-cancel-after-id", DispatchIssue{Key: "LEGION-208"}, hooked(&ran)); !errors.Is(err, context.Canceled) {
		t.Fatalf("ApplyFact cancelled after its id read = %v, want context.Canceled", err)
	}
	if n := cut.Commits(); n != 0 {
		t.Errorf("%d commits reached the fact's transaction, want none", n)
	}
	if n := writeCount(t, pool); n != 0 {
		t.Errorf("%d writes committed for a fact cancelled before its commit, want none", n)
	}
	if n := ran.Load(); n != 0 {
		t.Errorf("the fact's hook ran %d times, want none: nothing committed", n)
	}

	retry, err := ApplyFact(context.Background(), counted, "dispatch", "event-cancel-after-id", DispatchIssue{Key: "LEGION-208"}, hooked(&ran))
	if err != nil {
		t.Fatalf("the retry = %v, want nil", err)
	}
	if retry.Duplicate {
		t.Errorf("the retry = %+v, want it applied: the first never committed", retry)
	}
	if n := ran.Load(); n != 1 {
		t.Errorf("the hook ran %d times after the retry, want once", n)
	}
}

type cancelAtCommit struct {
	store.TxPool
	cancel context.CancelFunc
}

func (p cancelAtCommit) BeginTx(ctx context.Context, options pgx.TxOptions) (pgx.Tx, error) {
	tx, err := p.TxPool.BeginTx(ctx, options)
	if err != nil {
		return nil, err
	}
	return cancelingTx{Tx: tx, cancel: p.cancel}, nil
}

func (p cancelAtCommit) Project() string { return pg.ProjectOf(p.TxPool) }

type cancelingTx struct {
	pgx.Tx
	cancel context.CancelFunc
}

func (tx cancelingTx) Unwrap() pgx.Tx { return tx.Tx }

func (tx cancelingTx) Commit(ctx context.Context) error {
	tx.cancel()
	return tx.Tx.Commit(ctx)
}

func TestDecodeCapturedProducerEnvelopes(t *testing.T) {
	t.Parallel()
	updatedAt := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	mark := func(seq int64, at string) record.EventMark {
		created, err := time.Parse(time.RFC3339Nano, at)
		if err != nil {
			t.Fatalf("parse captured created_at %q: %v", at, err)
		}
		return record.EventMark{Seq: seq, At: created}
	}
	cases := []struct {
		name    string
		subject string
		file    string
		want    Fact
	}{
		{
			name:    "Dispatch issue created",
			subject: "notifications.dispatch.issue.CAPTURE-4.issue.created",
			file:    "dispatch/issue-created.json",
			want: DispatchIssue{Key: "CAPTURE-4", Seq: 1, Type: "issue.created", Status: "triage", Title: "Captured approval issue", Rank: "UUUU", Labels: []string{},
				CreatedAt: time.Date(2026, 9, 23, 0, 46, 14, 704977000, time.UTC), PersonActor: "smoke", LinksKnown: true},
		},
		{
			name:    "Dispatch issue updated",
			subject: "notifications.dispatch.issue.CAPTURE-3.issue.updated",
			file:    "dispatch/issue-updated.json",
			want: DispatchIssue{Key: "CAPTURE-3", Seq: 2, Type: "issue.updated", Status: "todo", Title: "Captured workflow issue", Rank: "UUU", ResolvedRepo: "sjawhar/legion",
				CreatedAt: time.Date(2026, 9, 23, 0, 45, 31, 292611000, time.UTC), Labels: []string{}, PersonActor: "smoke", LinksKnown: true},
		},
		{
			name:    "Dispatch issue closed",
			subject: "notifications.dispatch.issue.CAPTURE-4.issue.closed",
			file:    "dispatch/issue-closed.json",
			want: DispatchIssue{Key: "CAPTURE-4", Seq: 6, Type: "issue.closed", Status: "done", Title: "Captured approval issue", Rank: "UUUU", ResolvedRepo: "sjawhar/legion",
				CreatedAt: time.Date(2026, 9, 23, 0, 46, 14, 704977000, time.UTC), Labels: []string{}, PersonActor: "smoke", LinksKnown: true, StatusChanged: true},
		},
		{
			name:    "Dispatch artifact version",
			subject: "notifications.dispatch.issue.CAPTURE-4.artifact.version",
			file:    "dispatch/artifact-version.json",
			want: DispatchArtifact{Key: "CAPTURE-4", ArtifactID: "0544d460-0931-4374-b20b-790408519edd", Kind: DispatchArtifactVersion, Version: 2,
				Mark: mark(2, "2026-09-23T00:46:19.000081Z"), Actor: dispatch.Actor{Kind: "user", ID: "smoke"}},
		},
		{
			name:    "Dispatch artifact approved",
			subject: "notifications.dispatch.issue.CAPTURE-4.artifact.approved",
			file:    "dispatch/artifact-approved.json",
			want: DispatchArtifact{Key: "CAPTURE-4", ArtifactID: "0544d460-0931-4374-b20b-790408519edd", Kind: DispatchArtifactApproved, Version: 2,
				Actor: dispatch.Actor{Kind: "user", ID: "smoke"}, Mark: mark(5, "2026-09-23T00:46:26.997872Z")},
		},
		{
			name:    "Dispatch artifact changes requested",
			subject: "notifications.dispatch.issue.CAPTURE-3.artifact.changes_requested",
			file:    "dispatch/artifact-changes-requested.json",
			want: DispatchArtifact{Key: "CAPTURE-3", ArtifactID: "e7860036-ca1a-4ec6-8bd0-51d5f1b6fbd8", Kind: DispatchArtifactChangesRequested, Version: 2, Reason: "Captured reviewer reason",
				Actor: dispatch.Actor{Kind: "user", ID: "smoke"}, Mark: mark(7, "2026-09-23T00:45:50.37209Z")},
		},
		{
			name:    "Dispatch ask opened (hand-built)",
			subject: "notifications.dispatch.issue.CAPTURE-4.ask.opened",
			file:    "dispatch/ask-opened.json",
			want:    DispatchAskOpened{Key: "CAPTURE-4", Ask: "6c83cb7f-8f4e-4820-9e05-7c94fa725007", Kind: "question", AuthorSession: "session-architect", Mark: mark(6, "2026-09-23T00:46:31Z")},
		},
		{
			name:    "Dispatch ask answered (hand-built)",
			subject: "notifications.dispatch.issue.CAPTURE-4.ask.answered",
			file:    "dispatch/ask-answered.json",
			want: DispatchAskClosed{Key: "CAPTURE-4", Ask: "6c83cb7f-8f4e-4820-9e05-7c94fa725007", Kind: "question", State: "answered", Actor: dispatch.Actor{Kind: "user", ID: "human"},
				Mark: mark(9, "2026-09-23T00:46:34Z")},
		},
		{
			name:    "Dispatch ask resolved (hand-built)",
			subject: "notifications.dispatch.issue.CAPTURE-4.ask.resolved",
			file:    "dispatch/ask-resolved.json",
			want: DispatchAskClosed{Key: "CAPTURE-4", Ask: "6c83cb7f-8f4e-4820-9e05-7c94fa725007", Kind: "question", State: "resolved", Actor: dispatch.Actor{Kind: "session", ID: "session-architect"},
				Mark: mark(10, "2026-09-23T00:46:35Z")},
		},
		{
			name:    "Dispatch ask handed to another person (hand-built)",
			subject: "notifications.dispatch.issue.CAPTURE-4.ask.asked_of",
			file:    "dispatch/ask-asked-of.json",
			want:    nil,
		},
		{
			name:    "Dispatch ask resolved as a person's decline (hand-built)",
			subject: "notifications.dispatch.issue.CAPTURE-4.ask.resolved",
			file:    "dispatch/ask-resolved-declined.json",
			want: DispatchAskClosed{Key: "CAPTURE-4", Ask: "9f2b7c41-6d0a-4e3b-8c57-1ab2d3e4f506", Kind: "question", State: "resolved",
				Decline: &record.AskDecline{Note: "The vendor owns that date; I do not.", Words: declineDispatchWords},
				Actor:   dispatch.Actor{Kind: "user", ID: "human"}, Mark: mark(13, "2026-09-23T00:46:38Z")},
		},
		{
			name:    "Dispatch ask reply returning the turn to the agent (hand-built)",
			subject: "notifications.dispatch.issue.CAPTURE-4.comment.created",
			file:    "dispatch/comment-ask-agent.json",
			want: DispatchAskReply{Key: "CAPTURE-4", Ask: "6c83cb7f-8f4e-4820-9e05-7c94fa725007", WaitingOn: "agent", Actor: dispatch.Actor{Kind: "user", ID: "human"},
				Mark: mark(7, "2026-09-23T00:46:32Z"), Comment: "4c4b2a5f-93df-4aeb-a2ca-b5c74187c8bf"},
		},
		{
			name:    "Dispatch ask reply leaving the turn with the human (hand-built)",
			subject: "notifications.dispatch.issue.CAPTURE-4.comment.created",
			file:    "dispatch/comment-ask-human.json",
			want: DispatchAskReply{Key: "CAPTURE-4", Ask: "6c83cb7f-8f4e-4820-9e05-7c94fa725007", WaitingOn: "human", Actor: dispatch.Actor{Kind: "session", ID: "session-architect"},
				Mark: mark(8, "2026-09-23T00:46:33Z"), Comment: "65f690c1-bd91-4a42-81aa-aaf136fcc51c"},
		},
		{
			name:    "Dispatch issue claimed (hand-built)",
			subject: "notifications.dispatch.issue.CAPTURE-4.issue.claimed",
			file:    "dispatch/issue-claimed.json",
			want:    DispatchClaim{Key: "CAPTURE-4", Seq: 11, ClaimedBy: "user:human"},
		},
		{
			name:    "Dispatch issue released (hand-built)",
			subject: "notifications.dispatch.issue.CAPTURE-4.issue.released",
			file:    "dispatch/issue-released.json",
			want:    DispatchClaim{Key: "CAPTURE-4", Seq: 12},
		},
		{
			name:    "Dispatch issue updated in its resolved priority alone (captured payload)",
			subject: "notifications.dispatch.issue.CAPTURE-12.issue.updated",
			file:    "dispatch/issue-updated-resolved-only.json",
			want: DispatchIssue{Key: "CAPTURE-12", Seq: 3, Type: "issue.updated", Status: "todo", Title: "Captured child issue", Parent: "CAPTURE-7", Rank: "f",
				Resolved: record.Resolved{Priority: record.P0, From: "OTHER-5", Known: true}, ResolvedOnly: true, Labels: []string{}, ResolvedRepo: "sjawhar/legion",
				CreatedAt: time.Date(2026, 11, 27, 19, 11, 36, 909798000, time.UTC), Blockers: []string{}, ClaimKnown: true, PersonActor: "alice", LinksKnown: true},
		},
		{
			name:    "pull request opened",
			subject: "notifications.github.sjawhar.legion.pr.42",
			file:    "github/pr-opened.json",
			want: PullRequestOpened{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Base: "main", HeadSHA: "head-captured", Body: "Dispatch: LEGION-208",
				URL: "https://github.com/sjawhar/legion/pull/42", UpdatedAt: updatedAt},
		},
		{
			name:    "pull request synchronized",
			subject: "notifications.github.sjawhar.legion.pr.42",
			file:    "github/pr-synchronized.json",
			want: PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", Before: "head-before", Sender: "legion-implementer[bot]",
				HeadSHA: "head-captured", Base: "main", Body: "Dispatch: LEGION-208", UpdatedAt: updatedAt},
		},
		{
			name:    "pull request closed",
			subject: "notifications.github.sjawhar.legion.pr.42",
			file:    "github/pr-closed.json",
			want:    PullRequestClosed{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head-captured", UpdatedAt: updatedAt},
		},
		{
			name:    "pull request merged",
			subject: "notifications.github.sjawhar.legion.pr.42",
			file:    "github/pr-merged.json",
			want:    PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-captured", HeadSHA: "head-captured", Base: "main"},
		},
		{
			name:    "pull request review",
			subject: "notifications.github.sjawhar.legion.pr.42.review",
			file:    "github/review.json",
			want:    PullRequestReview{Repo: "sjawhar/legion", Number: 42, State: "approved", CommitID: "head-captured", HeadSHA: "head-captured", Author: "reviewer", Body: "Captured review"},
		},
		{
			name:    "checks settlement",
			subject: "notifications.github.sjawhar.legion.pr.42.checks",
			file:    "github/checks.json",
			want:    PullRequestChecks{Repo: "sjawhar/legion", Number: 42, HeadSHA: "abcdef1234567890abcdef1234567890abcdef12", CheckRuns: []CheckRun{{Name: "unit", ID: 73}}, Snapshot: "ed3e3bafc46f498bca65fe879fcd1765a90fecbb1fcd62579e46a94707c0bacd", Failing: []string{"unit"}, Cancelled: []string{}},
		},
		{
			name:    "branch push",
			subject: "notifications.github.sjawhar.legion.push.branch.legion/LEGION-208",
			file:    "github/push.json",
			want:    Push{Repo: "sjawhar/legion", Branch: "legion/LEGION-208", Before: "before-captured", After: "head-captured", Pusher: "author", Sender: "author"},
		},
		{
			name:    "base branch push",
			subject: "notifications.github.sjawhar.legion.push.branch.main",
			file:    "github/push-base.json",
			want:    BasePush{Repo: "sjawhar/legion", Branch: "main", Before: "base-before", After: "base-captured"},
		},
		{
			name:    "comment",
			subject: "notifications.github.sjawhar.legion.pr.42.comment",
			file:    "github/comment.json",
			want:    nil,
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			data, err := os.ReadFile("testdata/" + tc.file)
			if err != nil {
				t.Fatalf("read captured envelope: %v", err)
			}
			got, err := decodeMessage(tc.subject, "CAPTURE", capturedRepositories, nil, data, nil)
			if err != nil {
				t.Fatalf("decode captured envelope: %v", err)
			}
			if !reflect.DeepEqual(got.Fact, tc.want) {
				t.Fatalf("fact = %#v, want %#v", got.Fact, tc.want)
			}
		})
	}
}

func TestCapturedIssueUpdatedEnvelopeDecodes(t *testing.T) {
	t.Parallel()
	data := capturedIssueUpdatedEnvelope(t)
	if _, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", capturedRepositories, nil, data, nil); err != nil {
		t.Fatalf("decode captured issue.updated envelope: %v", err)
	}
}

func TestIssueEventIgnoresFieldsTheDaemonDoesNotConsume(t *testing.T) {
	t.Parallel()
	original := string(capturedIssueCreatedEnvelope(t))
	filled := strings.Replace(original, `\"priority\":null`, `\"priority\":1`, 1)
	if filled == original {
		t.Fatal("captured issue.created fixture has no priority field to fill")
	}
	widened := strings.Replace(filled, `\"labels\":[]`, `\"some_future_field\":1,\"labels\":[]`, 1)
	if widened == filled {
		t.Fatal("captured issue.created fixture has no empty labels field to widen beside")
	}
	subject := "notifications.dispatch.issue.CAPTURE-4.issue.created"
	want, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, []byte(original), nil)
	if err != nil {
		t.Fatalf("decode captured issue.created: %v", err)
	}
	got, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, []byte(widened), nil)
	if err != nil {
		t.Fatalf("decode issue.created with a priority and a field the fixture lacks: %v", err)
	}
	carried, ok := want.Fact.(DispatchIssue)
	if !ok {
		t.Fatalf("captured issue.created decodes to %#v, want a Dispatch issue", want.Fact)
	}
	carried.Priority = record.P1
	if !reflect.DeepEqual(got.Fact, carried) {
		t.Fatalf("widened fact = %#v, want %#v", got.Fact, carried)
	}
}

func TestASynchronizeFromAListenerWithoutBeforeNamesNoMove(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/github/pr-synchronized.json")
	if err != nil {
		t.Fatalf("read captured envelope: %v", err)
	}
	noSender := strings.Replace(string(data), `\"sender\":\"legion-implementer[bot]\",`, "", 1)
	older := strings.Replace(noSender, `\"before\":\"head-before\",`, "", 1)
	if older == noSender || noSender == string(data) {
		t.Fatal("captured synchronize fixture carries no before or no sender to take out")
	}
	updated := time.Date(2026, 9, 23, 0, 0, 0, 0, time.UTC)
	want := PullRequestSynchronized{Repo: "sjawhar/legion", Number: 42, Branch: "legion/LEGION-208", HeadSHA: "head-captured", Base: "main", Body: "Dispatch: LEGION-208",
		UpdatedAt: updated}
	for _, tc := range []struct {
		name, data string
		before     string
	}{{"neither", older, ""}, {"before alone", noSender, "head-before"}} {
		got, err := decodeMessage("notifications.github.sjawhar.legion.pr.42", "CAPTURE", capturedRepositories, nil, []byte(tc.data), nil)
		if err != nil {
			t.Fatalf("%s: decode: %v", tc.name, err)
		}
		want.Before = tc.before
		if !reflect.DeepEqual(got.Fact, want) {
			t.Fatalf("%s: fact = %#v, want %#v", tc.name, got.Fact, want)
		}
	}
	push, err := os.ReadFile("testdata/github/push.json")
	if err != nil {
		t.Fatalf("read captured push: %v", err)
	}
	unsent := strings.Replace(string(push), `,\"sender\":\"author\"`, "", 1)
	if unsent == string(push) {
		t.Fatal("captured push fixture carries no sender to take out")
	}
	got, err := decodeMessage("notifications.github.sjawhar.legion.push", "CAPTURE", capturedRepositories, nil, []byte(unsent), nil)
	if err != nil {
		t.Fatalf("decode a push without sender: %v", err)
	}
	if p, ok := got.Fact.(Push); !ok || p.Sender != "" || p.Pusher != "author" {
		t.Fatalf("push fact = %#v, want one with no sender and its pusher", got.Fact)
	}
}

func TestDecodeADequeuedPullRequest(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.sjawhar.legion.pr.42"
	mergedAt := time.Date(2026, 9, 23, 0, 0, 1, 0, time.UTC)
	envelope := func(branch, head string, reason json.RawMessage, merged bool) []byte {
		t.Helper()
		fields := map[string]any{
			"kind": "pr", "action": "dequeued", "repo": "sjawhar/legion", "number": "42", "title": "Captured GitHub event",
			"author": "author", "url": "https://github.com/sjawhar/legion/pull/42", "head_sha": head, "before": "",
			"sender": "github-merge-queue[bot]", "head_ref": branch, "head_repo": "sjawhar/legion", "base_ref": "main",
			"merged": "false", "merge_commit_sha": "", "merged_by": "", "updated_at": "2026-09-23T00:00:00Z",
			"body": "Dispatch: LEGION-208",
		}
		if merged {
			fields["merged"], fields["merge_commit_sha"], fields["merged_by"] = "true", "merge-captured", "github-merge-queue[bot]"
			fields["merged_at"] = mergedAt.Format(time.RFC3339)
		}
		if reason != nil {
			fields["reason"] = reason
		}
		payload, err := json.Marshal(fields)
		if err != nil {
			t.Fatalf("marshal the dequeued payload: %v", err)
		}
		data, err := json.Marshal(map[string]any{
			"event_id": "dequeued-event", "source": "github", "source_event_id": "dequeued-delivery", "topic": subject,
			"dedupe_key": "github.dequeued-delivery", "issued_at": int64(1_790_124_795_391),
			"payload_summary": "pr dequeued: sjawhar/legion#42 Captured GitHub event", "payload": string(payload),
			"trace_id": "dequeued-trace",
		})
		if err != nil {
			t.Fatalf("marshal the dequeued envelope: %v", err)
		}
		return data
	}
	dequeued := func(reason string) PullRequestDequeued {
		return PullRequestDequeued{Repo: "sjawhar/legion", Number: 42, HeadSHA: "head-captured", Reason: reason}
	}
	byItsMerge := dequeued("MERGE")
	byItsMerge.Merge = &PullRequestMerged{Repo: "sjawhar/legion", Number: 42, MergeSHA: "merge-captured", HeadSHA: "head-captured",
		Base: "main", MergedAt: mergedAt}
	for _, tc := range []struct {
		name, branch, head string
		reason             json.RawMessage
		merged             bool
		want               Fact
	}{
		{name: "on an issue's branch, with its head and its reason", branch: "legion/LEGION-208", head: "head-captured",
			reason: json.RawMessage(`"MANUAL"`), want: dequeued("MANUAL")},
		{name: "on an issue's branch, by its merge", branch: "legion/LEGION-208", head: "head-captured",
			reason: json.RawMessage(`"MERGE"`), want: dequeued("MERGE")},
		{name: "on an issue's branch, by its merge, with the merge it reports", branch: "legion/LEGION-208", head: "head-captured",
			reason: json.RawMessage(`"MERGE"`), merged: true, want: byItsMerge},
		{name: "from a listener that relays no reason", branch: "legion/LEGION-208", head: "head-captured", want: dequeued("")},
		{name: "with a null reason", branch: "legion/LEGION-208", head: "head-captured", reason: json.RawMessage(`null`), want: dequeued("")},
		{name: "with an empty reason", branch: "legion/LEGION-208", head: "head-captured", reason: json.RawMessage(`""`), want: dequeued("")},
		{name: "with a reason that is no string", branch: "legion/LEGION-208", head: "head-captured", reason: json.RawMessage(`7`), want: dequeued("")},
		{name: "on an issue's branch, with no head", branch: "legion/LEGION-208", reason: json.RawMessage(`"MERGE"`), merged: true},
		{name: "on a branch that is no issue's", branch: "feature/faster-builds", head: "head-captured", reason: json.RawMessage(`"MERGE"`), merged: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, envelope(tc.branch, tc.head, tc.reason, tc.merged), nil)
			if err != nil {
				t.Fatalf("decode the dequeued event: %v", err)
			}
			if !reflect.DeepEqual(got.Fact, tc.want) {
				t.Fatalf("fact = %#v, want %#v", got.Fact, tc.want)
			}
		})
	}
}

func TestAPullRequestEventFromATasksBranchIsAFactOfItsIssue(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.sjawhar.legion.pr.42"
	issueBranch := []byte(`\"head_ref\":\"legion/LEGION-208\"`)
	for _, tc := range []struct {
		file, fact string
		branchOf   func(Fact) (string, bool)
	}{
		{file: "pr-opened.json", fact: "PullRequestOpened", branchOf: func(fact Fact) (string, bool) {
			opened, ok := fact.(PullRequestOpened)
			return opened.Branch, ok
		}},
		{file: "pr-synchronized.json", fact: "PullRequestSynchronized", branchOf: func(fact Fact) (string, bool) {
			pushed, ok := fact.(PullRequestSynchronized)
			return pushed.Branch, ok
		}},
	} {
		captured := capturedGitHubEnvelope(t, tc.file)
		if !bytes.Contains(captured, issueBranch) {
			t.Fatalf("%s names no head_ref legion/LEGION-208 to replace", tc.file)
		}
		onIssue, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, captured, nil)
		if err != nil || onIssue.Fact == nil {
			t.Fatalf("%s on the issue's own branch decoded %#v, %v; want its fact, the row's own premise", tc.file, onIssue.Fact, err)
		}
		for _, branch := range []string{"legion/LEGION-208.b", "legion/LEGION-208.b.2"} {
			onTask := bytes.ReplaceAll(captured, issueBranch, []byte(`\"head_ref\":\"`+branch+`\"`))
			got, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, onTask, nil)
			if err != nil {
				t.Fatalf("decode %s from %s: %v", tc.file, branch, err)
			}
			if got.Fact == nil {
				t.Fatalf("%s from the task's branch %s decoded no fact, want the fact of LEGION-208 on that branch: its task's pull request would go unrecorded", tc.file, branch)
			}
			decoded, ok := tc.branchOf(got.Fact)
			if !ok {
				t.Fatalf("%s from the task's branch %s decoded %#v, want a %s", tc.file, branch, got.Fact, tc.fact)
			}
			if issue, isIssueBranch := claim.BranchIssue(decoded); issue != "LEGION-208" || !isIssueBranch {
				t.Fatalf("the %s from %s names the issue %q, %t (claim.BranchIssue of %q), want LEGION-208, true", tc.fact, branch, issue, isIssueBranch, decoded)
			}
			if decoded != branch {
				t.Fatalf("%s from the task's branch %s decoded a %s on %q, want %q exactly: the pull request would be recorded for another task's branch", tc.file, branch, tc.fact, decoded, branch)
			}
		}
	}
}

func TestADispatchIssueEventCarriesTheKeysItIsBlockedBy(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	original := string(capturedIssueUpdatedEnvelope(t))
	blocked := strings.Replace(original, `\"labels\":[]`, `\"blocked_by\":[\"CAPTURE-9\",\"CAPTURE-2\"],\"labels\":[]`, 1)
	if blocked == original {
		t.Fatal("captured issue.updated fixture has no empty labels field to widen")
	}
	got, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, []byte(blocked), nil)
	if err != nil {
		t.Fatalf("decode issue.updated with blocked_by: %v", err)
	}
	want := []string{"CAPTURE-9", "CAPTURE-2"}
	if blockers := got.Fact.(DispatchIssue).Blockers; !reflect.DeepEqual(blockers, want) {
		t.Fatalf("blockers = %#v, want %#v in Dispatch's own order", blockers, want)
	}
	got, err = decodeMessage(subject, "CAPTURE", capturedRepositories, nil, []byte(original), nil)
	if err != nil {
		t.Fatalf("decode captured issue.updated: %v", err)
	}
	if blockers := got.Fact.(DispatchIssue).Blockers; len(blockers) != 0 {
		t.Fatalf("blockers = %#v, want none: the payload carries no blocked_by", blockers)
	}
}

func TestADispatchIssueEventResolvesHandedOverFromItsLabels(t *testing.T) {
	t.Parallel()
	data := strings.Replace(string(capturedIssueUpdatedEnvelope(t)), `\"labels\":[]`, `\"labels\":[\"frontend\",\"Legion\"]`, 1)
	got, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", capturedRepositories, nil, []byte(data), nil)
	if err != nil {
		t.Fatalf("decode labeled issue.updated envelope: %v", err)
	}
	issue, ok := got.Fact.(DispatchIssue)
	if !ok || !issue.HandedOver {
		t.Fatalf("fact = %#v, want a Dispatch issue with HandedOver true (labels included Legion)", got.Fact)
	}
}

func TestADispatchIssueEventWithoutResolvedRepoDecodesWithItsRepositoryMissing(t *testing.T) {
	t.Parallel()
	original := string(capturedIssueUpdatedEnvelope(t))
	older := strings.Replace(original, `\"repo\":null,\"resolved_repo\":\"sjawhar/legion\",`, "", 1)
	if older == original {
		t.Fatal("captured issue.updated fixture carries no resolved_repo to remove")
	}
	decoded, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", capturedRepositories, nil, []byte(older), nil)
	if err != nil {
		t.Fatalf("decode of an event without resolved_repo = %v, want it decoded", err)
	}
	want := DispatchIssue{Key: "CAPTURE-3", Seq: 2, Type: "issue.updated", Status: "todo", Title: "Captured workflow issue", Rank: "UUU", ResolvedRepoMissing: true, Labels: []string{},
		CreatedAt: time.Date(2026, 9, 23, 0, 45, 31, 292611000, time.UTC), PersonActor: "smoke", LinksKnown: true}
	if !reflect.DeepEqual(decoded.Fact, want) {
		t.Fatalf("fact = %#v, want %#v", decoded.Fact, want)
	}
	none := strings.Replace(original, `\"resolved_repo\":\"sjawhar/legion\"`, `\"resolved_repo\":null`, 1)
	decoded, err = decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", capturedRepositories, nil, []byte(none), nil)
	if err != nil || decoded.Fact.(DispatchIssue).ResolvedRepoMissing || decoded.Fact.(DispatchIssue).ResolvedRepo != "" {
		t.Fatalf("decode of an event resolving to none = %#v, %v; want an empty repository, not missing", decoded.Fact, err)
	}
}

func TestAGitHubEventOfAHeardRepositoryInAnotherCaseIsDecoded(t *testing.T) {
	t.Parallel()
	heard := []ghrepo.Repository{ghrepo.MustParse("SJawhar/Legion")}
	decoded, err := decodeMessage("notifications.github.sjawhar.legion.pr.42", "CAPTURE", heard, nil, capturedGitHubEnvelope(t, "pr-opened.json"), nil)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	opened, ok := decoded.Fact.(PullRequestOpened)
	if !ok || opened.Repo != "SJawhar/Legion" {
		t.Fatalf("fact = %#v, want a PullRequestOpened on SJawhar/Legion", decoded.Fact)
	}
}

func settingsSubject(project string) string {
	return "notifications.dispatch.project." + project + ".settings.repo_project.updated"
}

func TestTheBootNarrowsTheDispatchConsumerToTheIssueEvents(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	backlog := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	if _, err := stream.CreateConsumer(testwait.Context(t), jetstream.ConsumerConfig{
		Durable:        dispatchConsumerName(spec.Project),
		FilterSubjects: []string{"notifications.dispatch.issue.>", settingsSubject(spec.Project)},
		AckPolicy:      jetstream.AckExplicitPolicy, AckWait: spec.AckWait,
	}); err != nil {
		t.Fatalf("create the earlier daemon's consumer: %v", err)
	}
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers over the earlier daemon's consumer: %v", err)
	}
	narrowed := consumerInfo(t, stream, dispatchConsumerName(spec.Project))
	if want := []string{"notifications.dispatch.issue.>", "notifications.dispatch.project.CAPTURE.project.updated", "notifications.dispatch.project.CAPTURE.project.access_changed"}; narrowed.Config.FilterSubject != "" || !slices.Equal(narrowed.Config.FilterSubjects, want) {
		t.Fatalf("Dispatch consumer filters = %q %v, want exactly %v", narrowed.Config.FilterSubject, narrowed.Config.FilterSubjects, want)
	}
	if narrowed.NumPending != 1 || narrowed.Delivered.Stream != 0 {
		t.Fatalf("the narrowed consumer has %d pending and delivered through stream sequence %d, want its backlog of 1 (stream sequence %d) kept and nothing delivered: the boot updates the consumer in place",
			narrowed.NumPending, narrowed.Delivered.Stream, backlog.Sequence)
	}
	stop := runConsumers(t, consumers, writeHandler("dispatch", nil))
	defer stop()

	settings := envelopeJSON(t, "dispatch-70-"+spec.Project, "dispatch", fmt.Sprintf(`{"id":70,"issue_key":null,"artifact_id":null,"project":%q,"seq":0,"type":"settings.repo_project.updated","actor":{"kind":"user","id":"smoke"},"notify":true,"created_at":"2026-10-16T18:00:00Z","payload":{"mapping":{"repo":"acme/widgets","project":%q,"default":false},"deleted":false}}`, spec.Project, spec.Project))
	publish(t, js, settingsSubject(spec.Project), settings)
	last := publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), last)
	if info := consumerInfo(t, stream, dispatchConsumerName(spec.Project)); info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("the Dispatch consumer has %d pending and %d awaiting acknowledgement, want none", info.NumPending, info.NumAckPending)
	}
	if got := writeCount(t, pool); got != 2 {
		t.Fatalf("%d facts applied, want the two issue events alone", got)
	}
	rows, err := pool.Query(context.Background(), `select event_id from processed_events where source = 'dispatch' order by event_id`)
	if err != nil {
		t.Fatalf("read processed_events: %v", err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read processed_events: %v", err)
	}
	if want := []string{"dispatch-15", "dispatch-24"}; !slices.Equal(marks, want) {
		t.Fatalf("processed_events = %q, want the two issue events alone, %q, and no row for the settings event", marks, want)
	}
}

func TestSetRepositoriesChangesTheRepositoriesGitHubIntakeHears(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	stop := runConsumers(t, consumers, writeHandler("github", nil))
	defer stop()

	widgets := []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("acme/widgets")}
	if err := consumers.SetRepositories(testwait.Context(t), widgets); err != nil {
		t.Fatalf("SetRepositories: %v", err)
	}
	if got, want := consumerInfo(t, stream, githubConsumerName(spec.Project)).Config.FilterSubjects, githubFilters(widgets); !slices.Equal(got, want) {
		t.Fatalf("GitHub consumer filters = %v, want %v", got, want)
	}
	opened := strings.ReplaceAll(string(capturedGitHubEnvelope(t, "pr-opened.json")), "sjawhar/legion", "acme/widgets")
	publish(t, js, "notifications.github.acme.widgets.pr.42", []byte(opened))
	testwait.Eventually(t, "the newly listed repository's event applied", func() bool { return writeCount(t, pool) == 1 })

	if err := consumers.SetRepositories(testwait.Context(t), capturedRepositories); err != nil {
		t.Fatalf("SetRepositories: %v", err)
	}
	if decoded, err := decodeMessage("notifications.github.acme.widgets.pr.42", spec.Project, consumers.repositories(), nil, []byte(opened), nil); err != nil || decoded.Fact != nil {
		t.Fatalf("decode of an unlisted repository's event = %#v, %v; want no fact", decoded.Fact, err)
	}
	if err := consumers.SetRepositories(testwait.Context(t), nil); err != nil {
		t.Fatalf("SetRepositories of none: %v", err)
	}
	if got := consumerInfo(t, stream, githubConsumerName(spec.Project)).Config.FilterSubjects; !slices.Equal(got, []string{"notifications.github.-.-"}) {
		t.Fatalf("GitHub consumer filters hearing none = %v, want the one no repository publishes on", got)
	}
	if decoded, err := decodeMessage("notifications.github.sjawhar.legion.pr.42", spec.Project, consumers.repositories(), nil, capturedGitHubEnvelope(t, "pr-opened.json"), nil); err != nil || decoded.Fact != nil {
		t.Fatalf("decode while hearing none = %#v, %v; want no fact", decoded.Fact, err)
	}
}

func TestAFailedSetRepositoriesChangesNothing(t *testing.T) {
	t.Parallel()
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(migratedPool(t)), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	widgets := []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("acme/widgets")}
	if err := consumers.SetRepositories(canceled, widgets); err == nil {
		t.Fatal("SetRepositories with a failed consumer update reported no failure")
	}
	if got := consumers.repositories(); !slices.Equal(got, capturedRepositories) {
		t.Fatalf("the decoder's set after a failed update = %v, want it unchanged, %v", got, capturedRepositories)
	}
	if got, want := consumerInfo(t, stream, githubConsumerName(spec.Project)).Config.FilterSubjects, githubFilters(capturedRepositories); !slices.Equal(got, want) {
		t.Fatalf("GitHub consumer filters = %v, want them unchanged, %v", got, want)
	}
}

//nolint:paralleltest // its two preparations hold only while no copy is delivered again inside consumerSpec's 200 ms window, a margin the load of tests beside it can eat.
func TestConsumePreparesAnIssueEventsRepositoryBeforeApplyingIt(t *testing.T) {
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	var mu sync.Mutex
	var prepared []string
	var applied []DispatchIssue
	spec.PrepareRepository = func(_ context.Context, issue DispatchIssue) (DispatchIssue, error) {
		mu.Lock()
		defer mu.Unlock()
		prepared = append(prepared, issue.Key+" "+issue.ResolvedRepo)
		if len(prepared) == 1 {
			return issue, errors.New("GitHub is slow")
		}
		issue.ResolvedRepo = "acme/widgets"
		return issue, nil
	}
	record := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if issue, ok := fact.(DispatchIssue); ok {
			mu.Lock()
			applied = append(applied, issue)
			mu.Unlock()
		}
		return Result{}, nil
	})
	stop := startConsume(t, js, spec, pool, writeHandler("prepared", nil), record)
	defer stop()

	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	testwait.Eventually(t, "the event applied once its repository was prepared", func() bool { return writeCount(t, pool) == 1 })
	assertNoAckPending(t, stream, dispatchConsumerName(spec.Project))
	mu.Lock()
	defer mu.Unlock()
	if want := []string{"CAPTURE-3 sjawhar/legion", "CAPTURE-3 sjawhar/legion"}; !reflect.DeepEqual(prepared, want) {
		t.Fatalf("prepared %v, want %v (a failed preparation, then the retry)", prepared, want)
	}
	if len(applied) != 1 || applied[0].ResolvedRepo != "acme/widgets" {
		t.Fatalf("applied %#v, want the prepared fact", applied)
	}
}

func TestEnvoyGoldenSubjectsReachTheirRepositorysConsumer(t *testing.T) {
	t.Parallel()
	goldens, err := filepath.Glob(filepath.Join("..", "..", "..", "contracts", "fixtures", "github-envelopes", "*.json"))
	if err != nil || len(goldens) == 0 {
		t.Fatalf("Envoy golden envelopes: %v, %d found", err, len(goldens))
	}
	for _, path := range goldens {
		t.Run(filepath.Base(path), func(t *testing.T) {
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			var golden struct {
				Topic          string         `json:"topic"`
				PayloadSummary string         `json:"payload_summary"`
				Payload        map[string]any `json:"payload"`
			}
			if err := json.Unmarshal(data, &golden); err != nil {
				t.Fatalf("decode golden: %v", err)
			}
			repository := ghrepo.MustParse(golden.Payload["repo"].(string))
			decode := func() decodedMessage {
				t.Helper()
				payload, err := json.Marshal(golden.Payload)
				if err != nil {
					t.Fatal(err)
				}
				envelope, err := json.Marshal(map[string]any{
					"event_id": "golden", "source": "github", "source_event_id": "golden", "topic": golden.Topic,
					"dedupe_key": "golden", "issued_at": 1, "payload_summary": golden.PayloadSummary,
					"payload": string(payload), "trace_id": "golden",
				})
				if err != nil {
					t.Fatal(err)
				}
				decoded, err := decodeMessage(golden.Topic, "GOLDEN", []ghrepo.Repository{repository}, nil, envelope, nil)
				if err != nil {
					t.Fatalf("decode %s: %v", golden.Topic, err)
				}
				return decoded
			}
			decoded := decode()
			kind := golden.Payload["kind"]
			issueBranch := claim.IssueBranch("GOLDEN-1")
			switch kind {
			case "push":
				if base, ok := decoded.Fact.(BasePush); !ok || base.Branch != "main" {
					t.Fatalf("%s's push to %v decoded %#v, want the base push of main", repository, golden.Payload["ref"], decoded.Fact)
				}
				golden.Payload["ref"] = "refs/heads/" + issueBranch
				decoded = decode()
				if push, ok := decoded.Fact.(Push); !ok || push.Branch != claim.IssueBranch("GOLDEN-1") {
					t.Fatalf("%s's push to an issue's branch decoded %#v, want its push", repository, decoded.Fact)
				}
			case "pr":
				if decoded.Fact != nil {
					t.Fatalf("%s's pull request on %v decoded %#v, want no fact for a branch that is no issue's", repository, golden.Payload["head_ref"], decoded.Fact)
				}
				golden.Payload["head_ref"] = issueBranch
				decoded = decode()
			case "sub_issue":
				if decoded.Fact != nil {
					t.Fatalf("%s's sub-issue event decoded %#v, want no fact: the workflow reads no sub-issue", repository, decoded.Fact)
				}
			}
			if (kind == "pr" || kind == "review" || kind == "push") && decoded.Fact == nil {
				t.Fatalf("%s's %s event decoded no fact", repository, kind)
			}
			if filters := githubFilters([]ghrepo.Repository{repository}); decoded.Fact != nil && !filtersTake(filters, golden.Topic) {
				t.Fatalf("%s's consumer filters %q, none of which takes Envoy's %s, which decodes %#v", repository, filters, golden.Topic, decoded.Fact)
			}
			field := func(key string) string {
				t.Helper()
				value, ok := golden.Payload[key].(string)
				if !ok {
					t.Fatalf("the %s golden carries no string %q, which the daemon's decode reads", filepath.Base(path), key)
				}
				return value
			}
			if kind == "push" {
				want := Push{
					Repo:   repository.String(),
					Branch: issueBranch,
					Before: field("before"),
					After:  field("after"),
					Pusher: field("pusher"),
					Sender: field("sender"),
				}
				if got, ok := decoded.Fact.(Push); !ok || got != want {
					t.Fatalf("%s's push decoded %#v, want %#v from the golden's own payload", repository, decoded.Fact, want)
				}
			}
			if golden.Payload["action"] == "dequeued" {
				number, err := strconv.Atoi(field("number"))
				if err != nil {
					t.Fatalf("the dequeued golden's number: %v", err)
				}
				want := PullRequestDequeued{Repo: repository.String(), Number: number, HeadSHA: field("head_sha"), Reason: field("reason")}
				if field("merged") == "true" {
					mergedAt, err := time.Parse(time.RFC3339, field("merged_at"))
					if err != nil {
						t.Fatalf("the dequeued golden's merged_at: %v", err)
					}
					want.Merge = &PullRequestMerged{Repo: repository.String(), Number: number, MergeSHA: field("merge_commit_sha"),
						HeadSHA: field("head_sha"), Base: field("base_ref"), MergedAt: mergedAt.UTC()}
				}
				if got, ok := decoded.Fact.(PullRequestDequeued); !ok || !reflect.DeepEqual(got, want) {
					t.Fatalf("%s's dequeued decoded %#v, want %#v from the golden's own payload", repository, decoded.Fact, want)
				}
			}
		})
	}
}

func TestAWorkflowRunEnvelopeIsNoFact(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile(filepath.Join("..", "..", "..", "contracts", "fixtures", "github-envelopes", "workflow-run-completed.json"))
	if err != nil {
		t.Fatal(err)
	}
	var golden struct {
		Topic          string         `json:"topic"`
		PayloadSummary string         `json:"payload_summary"`
		Payload        map[string]any `json:"payload"`
	}
	if err := json.Unmarshal(data, &golden); err != nil {
		t.Fatalf("decode golden: %v", err)
	}
	text, err := json.Marshal(golden.Payload)
	if err != nil {
		t.Fatal(err)
	}
	for _, subject := range []string{
		golden.Topic,
		"notifications.github.sjawhar.legion.default_branch.workflow.release_yaml.completed.push",
	} {
		envelope, err := json.Marshal(map[string]any{
			"event_id": "golden", "source": "github", "source_event_id": "golden-delivery", "topic": subject,
			"dedupe_key": "github.golden-delivery", "issued_at": 1, "payload_summary": golden.PayloadSummary,
			"payload": string(text), "trace_id": "golden",
		})
		if err != nil {
			t.Fatal(err)
		}
		decoded, err := decodeMessage(subject, "GOLDEN", capturedRepositories, nil, envelope, nil)
		if err != nil {
			t.Fatalf("decode %s: %v, want no poison", subject, err)
		}
		if decoded.Fact != nil || decoded.EventID != "github.golden-delivery" {
			t.Fatalf("%s decodes fact %#v under id %q, want no fact under the dedupe key github.golden-delivery", subject, decoded.Fact, decoded.EventID)
		}
	}
}

func TestDecodeChecksForADottedRepository(t *testing.T) {
	t.Parallel()
	data := capturedGitHubEnvelope(t, "checks.json")
	data = bytes.ReplaceAll(data, []byte("sjawhar/legion"), []byte("sjawhar/legion.x"))
	data = bytes.ReplaceAll(data, []byte("sjawhar.legion."), []byte("sjawhar.legion_x."))
	decoded, err := decodeMessage("notifications.github.sjawhar.legion_x.pr.42.checks", "CAPTURE", []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion.x")}, nil, data, nil)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if checks, ok := decoded.Fact.(PullRequestChecks); !ok || checks.Repo != "sjawhar/legion.x" || checks.Number != 42 {
		t.Fatalf("fact = %#v, want sjawhar/legion.x#42's checks", decoded.Fact)
	}
}

func TestDecodeChecksIgnoresAMalformedSettledAt(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.sjawhar.legion.pr.42.checks"
	captured := capturedGitHubEnvelope(t, "checks.json")
	want, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, captured, nil)
	if err != nil || want.Fact == nil {
		t.Fatalf("decode the captured settlement: fact %#v, err %v", want.Fact, err)
	}
	for _, settledAt := range []string{`\"yesterday\"`, `-5`} {
		data := bytes.Replace(captured, []byte(`\"settled_at\":1790124840596`), []byte(`\"settled_at\":`+settledAt), 1)
		if bytes.Equal(data, captured) {
			t.Fatal("the captured settlement carries no settled_at to replace")
		}
		got, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, data, nil)
		if err != nil {
			t.Fatalf("settled_at %s: decode: %v", settledAt, err)
		}
		if !reflect.DeepEqual(got.Fact, want.Fact) {
			t.Fatalf("settled_at %s: fact = %#v, want %#v", settledAt, got.Fact, want.Fact)
		}
	}
}

func TestAJobEnvelopeIsNoFact(t *testing.T) {
	t.Parallel()
	const subject = "notifications.github.sjawhar.legion.job.38230245571.completed"
	payload := `{"kind":"job","repo":"sjawhar/legion","run_id":"38230245571","job_id":"114758907253",` +
		`"name":"release","status":"completed","conclusion":"success","started_at":"2026-10-12T10:01:21Z",` +
		`"completed_at":"2026-10-12T10:02:02Z","head_sha":"f15b4562bb3b9ba82cf4c25a82ff0a312fc3e80b",` +
		`"url":"https://github.com/sjawhar/legion/actions/runs/38230245571/job/114758907253"}`
	if filters := githubFilters(capturedRepositories); filtersTake(filters, subject) {
		t.Fatalf("the repository's filters %q take the job subject %s, which decodes no fact", filters, subject)
	}
	decoded, err := decodeMessage(subject, "CAPTURE", capturedRepositories, nil, envelopeJSON(t, "job-1", "github", payload), nil)
	if err != nil {
		t.Fatalf("decode a job envelope: %v", err)
	}
	if decoded.Fact != nil || len(decoded.Unread) != 0 {
		t.Fatalf("decoded = %#v, want no fact and no unread field", decoded)
	}
}

func TestADispatchServerStartedMessageIsNoFact(t *testing.T) {
	t.Parallel()
	const build = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c"
	decoded, err := decodeMessage("notifications.dispatch.server.started", "CAPTURE", capturedRepositories, nil,
		envelopeJSON(t, "dispatch-server-started-1", "dispatch", `{"commit":"`+build+`","started_at":"2026-10-19T06:00:00Z"}`), nil)
	if decoded.Fact != nil {
		t.Fatalf("fact = %#v, want none", decoded.Fact)
	}
	if err == nil || !strings.Contains(err.Error(), "unsupported durable subject") {
		t.Fatalf("decode = %v, want the subject refused as one no durable reads", err)
	}
}

func deployedEvent(issue, payload string) string {
	return `{"id":31,"issue_key":"` + issue + `","seq":7,"type":"issue.deployed","actor":{"kind":"system","id":"delivery-timeline"},"notify":true,"payload":` + payload + `}`
}

func TestADispatchIssueDeployedEventIsNoFact(t *testing.T) {
	t.Parallel()
	const payload = `{"repo":"sjawhar/legion","number":1300,"run_id":38230245571,"completed_at":"2026-10-19T06:12:00Z"}`
	decoded, err := decodeMessage("notifications.dispatch.issue.CAPTURE-4.issue.deployed", "CAPTURE", capturedRepositories, nil,
		envelopeJSON(t, "dispatch-31", "dispatch", deployedEvent("CAPTURE-4", payload)), nil)
	if err != nil {
		t.Fatalf("decode issue.deployed: %v, want no poison", err)
	}
	if decoded.Fact != nil {
		t.Fatalf("fact = %#v, want none", decoded.Fact)
	}
}

func TestABootedDaemonOpensNoDispatchServerDurable(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	want := []string{dispatchConsumerName(spec.Project), githubConsumerName(spec.Project), WakeConsumerName(spec.Project)}
	if got := lagNames(consumers.Lag(testwait.Context(t))); !slices.Equal(got, want) {
		t.Fatalf("the boot's consumers = %q, want %q", got, want)
	}
	var opened []string
	names := stream.ConsumerNames(testwait.Context(t))
	for name := range names.Name() {
		opened = append(opened, name)
	}
	if err := names.Err(); err != nil {
		t.Fatalf("list the stream's durables: %v", err)
	}
	slices.Sort(opened)
	slices.Sort(want)
	if !slices.Equal(opened, want) {
		t.Fatalf("the stream's durables = %q, want %q: none carries notifications.dispatch.server.started", opened, want)
	}
}

func TestConsumeTermsPoisonMessagesOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	stop := startConsume(t, js, spec, pool, writeHandler("applied", nil))
	defer stop()

	publish(t, js, "notifications.dispatch.issue.CAPTURE-208.issue.updated", []byte(`{`))
	last := publish(t, js, "notifications.dispatch.issue.CAPTURE-208.issue.updated", envelopeJSON(t, "dispatch-poison", "dispatch", `{"id":1,"issue_key":"CAPTURE-208","seq":1,"notify":true,"type":"issue.updated","payload":{"key":"CAPTURE-999","status":"todo","title":"wrong key"}}`))
	const giveUp = "intake: a message was given up"
	testwait.Eventually(t, "two give-up lines", func() bool { return strings.Count(logs.String(), giveUp) == 2 })
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), last)
	if info := consumerInfo(t, stream, dispatchConsumerName(spec.Project)); info.Delivered.Consumer != 2 || info.NumRedelivered != 0 {
		t.Fatalf("the dispatch durable delivered %d times with %d redelivered, want each of the two messages delivered once", info.Delivered.Consumer, info.NumRedelivered)
	}
	if got := strings.Count(logs.String(), giveUp); got != 2 {
		t.Fatalf("give-up lines once the durable acknowledged through the last message = %d, want 2", got)
	}
	if got := strings.Count(logs.String(), "reason=undecodable"); got != 2 {
		t.Fatalf("%d give-up lines name the reason undecodable, want both:\n%s", got, logs)
	}
	records := intakeRecords(t, pool)
	if len(records) != 2 || !records[0].GivenUp() || !records[1].GivenUp() ||
		records[0].GiveUpReason != record.GiveUpUndecodable || records[1].GiveUpReason != record.GiveUpUndecodable {
		t.Fatalf("intake_failures = %+v, want one record of each message given up as undecodable", records)
	}
}

func TestConsumeTermsAGitHubEnvelopeWithNoPayloadAndAppliesTheNext(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	stop := startConsume(t, js, spec, pool, writeHandler("push", nil))
	defer stop()

	poison := publish(t, js, "notifications.github.sjawhar.legion.pr.42.comment", capturedGitHubEnvelope(t, "status-no-payload.json"))
	last := publish(t, js, "notifications.github.sjawhar.legion.push.branch.main", capturedGitHubEnvelope(t, "push-base.json"))
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), last)
	if info := consumerInfo(t, stream, githubConsumerName(spec.Project)); info.Delivered.Consumer != 2 || info.NumRedelivered != 0 {
		t.Fatalf("the GitHub durable delivered %d times with %d redelivered, want the poison and the push delivered once each", info.Delivered.Consumer, info.NumRedelivered)
	}
	if got := writeHandlers(t, pool); !slices.Equal(got, []string{"push"}) {
		t.Fatalf("handler writes = %q, want the push after the poison applied", got)
	}
	requireLogLine(t, logs, "level=ERROR", "intake: a message was given up", "reason=undecodable", "Envoy envelope payload is not JSON",
		"subject=notifications.github.sjawhar.legion.pr.42.comment", "stream_seq="+strconv.FormatUint(poison.Sequence, 10))
	if got := strings.Count(logs.String(), "intake: a message was given up"); got != 1 {
		t.Fatalf("give-up lines = %d, want 1", got)
	}
}

func TestConsumeAcknowledgesAnotherProjectsDispatchEventWithoutApplyingIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.Project = "LEGION"
	stop := startConsume(t, js, spec, pool, writeHandler("foreign", nil))
	defer stop()

	sent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	assertAcknowledgedThrough(t, stream, dispatchConsumerName(spec.Project), sent)
	if got := writeCount(t, pool); got != 0 {
		t.Fatalf("handler writes for another project's event = %d, want 0", got)
	}
}

func TestConsumeAcknowledgesAnotherRepositorysGitHubEventWithoutApplyingIt(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	stop := startConsume(t, js, spec, pool, writeHandler("foreign", nil))
	defer stop()

	foreign := bytes.ReplaceAll(capturedGitHubEnvelope(t, "pr-opened.json"), []byte("sjawhar/legion"), []byte("sjawhar/legion.x"))
	sent := publish(t, js, "notifications.github.sjawhar.legion.pr.42", foreign)
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), sent)
	if got := writeCount(t, pool); got != 0 {
		t.Fatalf("handler writes for another repository's pull request = %d, want 0", got)
	}
}

func TestConsumeAppliesAPushToAnIssuesBranchAndToABase(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	stop := startConsume(t, js, spec, pool, writeHandler("push", nil))
	defer stop()

	captured := capturedGitHubEnvelope(t, "push.json")
	tagged := bytes.ReplaceAll(captured, []byte("refs/heads/legion/LEGION-208"), []byte("refs/tags/v1.0.0"))
	tagged = bytes.ReplaceAll(tagged, []byte(`"task315-push"`), []byte(`"tag-push"`))
	publish(t, js, "notifications.github.sjawhar.legion.push.tag.v1.0.0", tagged)
	base := capturedGitHubEnvelope(t, "push-base.json")
	publish(t, js, "notifications.github.sjawhar.legion.push.branch.main", base)
	last := publish(t, js, "notifications.github.sjawhar.legion.push.branch.legion/LEGION-208", captured)
	assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), last)
	if got := writeHandlers(t, pool); !slices.Equal(got, []string{"push", "push"}) {
		t.Fatalf("handler writes = %q, want one for the push to the base and one for the push to the issue's branch", got)
	}
	rows, err := pool.Query(context.Background(), `select event_id from processed_events where source = 'github' order by event_id`)
	if err != nil {
		t.Fatalf("read processed_events: %v", err)
	}
	marks, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		t.Fatalf("read processed_events: %v", err)
	}
	if !slices.Equal(marks, []string{"github.task315-push", "github.task714-push-base"}) {
		t.Fatalf("processed_events = %q, want the push to the issue's branch and the push to the base marked, and the tag push unmarked", marks)
	}
}

func TestDecodeAPushIsAPushOnAnIssuesBranchAndABasePushOnAnyOther(t *testing.T) {
	t.Parallel()
	captured := capturedGitHubEnvelope(t, "push.json")
	for _, tc := range []struct {
		ref    string
		after  string
		branch string
		base   string
	}{
		{ref: "refs/heads/legion/LEGION-208", branch: "legion/LEGION-208"},
		{ref: "refs/heads/legion/ACME-19", branch: "legion/ACME-19"},
		{ref: "refs/heads/legion/LEGION-208.b", branch: "legion/LEGION-208.b"},
		{ref: "refs/heads/legion/LEGION-208.Wip", base: "legion/LEGION-208.Wip"},
		{ref: "refs/heads/main", base: "main"},
		{ref: "refs/heads/legion/main", base: "legion/main"},
		{ref: "refs/heads/legion/legion-208", base: "legion/legion-208"},
		{ref: "refs/heads/legion/LEGION-208/x", base: "legion/LEGION-208/x"},
		{ref: "refs/heads/bot/LEGION-208", base: "bot/LEGION-208"},
		{ref: "refs/tags/legion/LEGION-208"},
		{ref: "refs/heads/"},
		{ref: "refs/heads/legion/LEGION-208", after: strings.Repeat("0", 40)},
		{ref: "refs/heads/main", after: strings.Repeat("0", 40), base: "main"},
		{ref: "refs/heads/legion/LEGION-208", after: strings.Repeat("0", 64)},
		{ref: "refs/heads/main", after: strings.Repeat("0", 64), base: "main"},
	} {
		t.Run(strings.TrimSpace(tc.ref+" "+tc.after), func(t *testing.T) {
			data := bytes.ReplaceAll(captured, []byte("refs/heads/legion/LEGION-208"), []byte(tc.ref))
			after := "head-captured"
			if tc.after != "" {
				after = tc.after
				replaced := bytes.ReplaceAll(data, []byte(`\"after\":\"head-captured\"`), []byte(`\"after\":\"`+after+`\"`))
				if bytes.Equal(replaced, data) {
					t.Fatal("the captured push carries no after to replace")
				}
				data = replaced
			}
			decoded, err := decodeMessage("notifications.github.sjawhar.legion.push.branch.x", "CAPTURE", capturedRepositories, nil, data, nil)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			push, isPush := decoded.Fact.(Push)
			basePush, isBase := decoded.Fact.(BasePush)
			switch {
			case tc.branch == "" && tc.base == "" && decoded.Fact != nil:
				t.Fatalf("fact = %#v, want none for a ref that is no branch or a deletion of an issue's branch", decoded.Fact)
			case tc.branch != "" && (!isPush || push.Branch != tc.branch):
				t.Fatalf("fact = %#v, want a push to %s", decoded.Fact, tc.branch)
			case tc.base != "" && (!isBase || basePush.Branch != tc.base || basePush.After != after):
				t.Fatalf("fact = %#v, want a base push to %s at %s", decoded.Fact, tc.base, after)
			}
		})
	}
}

func TestConsumeDeduplicatesOneEventAcrossDeliveries(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	stop := startConsume(t, js, spec, pool, writeHandler("applied", nil))
	defer stop()

	message := capturedIssueUpdatedEnvelope(t)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", message)
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", message)
	testwait.Eventually(t, "one deduplicated write", func() bool { return writeCount(t, pool) == 1 })
	assertNoAckPending(t, stream, dispatchConsumerName(spec.Project))
}

func TestConsumeNaksRollbackAndAppliesRedeliveryOnce(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	var calls atomic.Int32
	handler := handlerFunc(func(ctx context.Context, tx pgx.Tx, fact Fact) (Result, error) {
		if _, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ('retry')`); err != nil {
			return Result{}, err
		}
		if calls.Add(1) == 1 {
			return Result{}, errors.New("transient handler failure")
		}
		return Result{}, nil
	})
	stop := startConsume(t, js, spec, pool, handler)
	defer stop()

	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	testwait.Eventually(t, "redelivery committed once", func() bool { return calls.Load() >= 2 && writeCount(t, pool) == 1 })
	assertNoAckPending(t, stream, dispatchConsumerName(spec.Project))
}

func TestConsumeRestartResumesAfterAcknowledgedMessage(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, _ := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	stop := startConsume(t, js, spec, pool, writeHandler("restart", nil))

	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	testwait.Eventually(t, "first committed message", func() bool { return writeCount(t, pool) == 1 })
	stop()

	publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	stop = startConsume(t, js, spec, pool, writeHandler("restart", nil))
	defer stop()
	testwait.Eventually(t, "durable consumer resumes after ack", func() bool { return writeCount(t, pool) == 2 })
}

func TestAFreshConsumerStartsAtTheNextMessage(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	publish(t, js, "notifications.github.sjawhar.legion.pr.42", capturedGitHubEnvelope(t, "pr-opened.json"))

	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	for _, name := range []string{dispatchConsumerName(spec.Project), githubConsumerName(spec.Project)} {
		if pending := consumerInfo(t, stream, name).NumPending; pending != 0 {
			t.Errorf("%s was created with %d messages of history pending, want 0", name, pending)
		}
	}
	stop := runConsumers(t, consumers, writeHandler("fresh", nil))
	defer stop()
	publish(t, js, "notifications.dispatch.issue.CAPTURE-4.issue.created", capturedIssueCreatedEnvelope(t))
	testwait.Eventually(t, "the next message committed", func() bool { return writeCount(t, pool) >= 1 })
	assertNoAckPending(t, stream, dispatchConsumerName(spec.Project))
	if got := writeCount(t, pool); got != 1 {
		t.Errorf("%d facts committed, want only the message published after the consumers were created", got)
	}
}

func TestAnExistingConsumerKeepsItsPosition(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	publish(t, js, "notifications.github.sjawhar.legion.pr.42", capturedGitHubEnvelope(t, "pr-opened.json"))
	for _, config := range []jetstream.ConsumerConfig{
		{Durable: dispatchConsumerName(spec.Project), FilterSubject: "notifications.dispatch.issue.>", AckPolicy: jetstream.AckExplicitPolicy, AckWait: spec.AckWait},
		{Durable: githubConsumerName(spec.Project), FilterSubjects: githubFilters(spec.Repositories), AckPolicy: jetstream.AckExplicitPolicy, AckWait: spec.AckWait},
	} {
		if _, err := stream.CreateConsumer(testwait.Context(t), config); err != nil {
			t.Fatalf("create the earlier daemon's consumer %s: %v", config.Durable, err)
		}
	}

	spec.Repositories = []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion"), ghrepo.MustParse("acme/widgets")}
	if _, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec); err != nil {
		t.Fatalf("OpenConsumers over existing consumers: %v", err)
	}
	for _, name := range []string{dispatchConsumerName(spec.Project), githubConsumerName(spec.Project)} {
		if pending := consumerInfo(t, stream, name).NumPending; pending != 1 {
			t.Errorf("%s has %d messages pending after the boot, want its backlog of 1", name, pending)
		}
	}
	if got, want := consumerInfo(t, stream, githubConsumerName(spec.Project)).Config.FilterSubjects, githubFilters(spec.Repositories); !slices.Equal(got, want) {
		t.Errorf("GitHub consumer filters = %v, want the boot's %v", got, want)
	}

	stop := startConsume(t, js, spec, pool, writeHandler("existing", nil))
	defer stop()
	testwait.Eventually(t, "every backlog delivered and acknowledged", func() bool {
		for _, name := range []string{dispatchConsumerName(spec.Project), githubConsumerName(spec.Project)} {
			if info := consumerInfo(t, stream, name); info.NumPending != 0 || info.NumAckPending != 0 || info.Delivered.Consumer == 0 {
				return false
			}
		}
		return true
	})
	if writeCount(t, pool) == 0 {
		t.Error("the Dispatch backlog was acknowledged without being applied")
	}
}

func TestABootNarrowsAnEarlierReleasesGitHubFiltersInPlace(t *testing.T) {
	t.Parallel()
	ctx := testwait.Context(t)
	js, stream := testJetStream(t)
	pool := testpg.ForProject(migratedPool(t))
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = 2 * time.Second
	name, prefix := githubConsumerName(spec.Project), GitHubRepositoryPrefix(capturedRepositories[0])
	wide := githubConsumerConfig(spec, capturedRepositories)
	wide.FilterSubjects = append(subjectforms.GithubFiltersWithoutNamedOnly(prefix), prefix+".stream.>")
	wide.DeliverPolicy = jetstream.DeliverNewPolicy
	consumer, err := stream.CreateConsumer(ctx, wide)
	if err != nil {
		t.Fatalf("create the earlier release's GitHub consumer: %v", err)
	}
	send := func(kinds ...string) {
		t.Helper()
		for _, kind := range kinds {
			publish(t, js, prefix+"."+kind, []byte(`{}`))
		}
	}
	take := func(n int, acknowledge bool) []string {
		t.Helper()
		batch, err := consumer.Fetch(n, jetstream.FetchMaxWait(10*time.Second))
		if err != nil {
			t.Fatalf("fetch %d messages: %v", n, err)
		}
		var taken []string
		for message := range batch.Messages() {
			metadata, err := message.Metadata()
			if err != nil {
				t.Fatalf("read the metadata of %s: %v", message.Subject(), err)
			}
			taken = append(taken, fmt.Sprintf("%s delivery %d", strings.TrimPrefix(message.Subject(), prefix+"."), metadata.NumDelivered))
			if acknowledge {
				if err := message.DoubleAck(ctx); err != nil {
					t.Fatalf("acknowledge %s: %v", message.Subject(), err)
				}
			}
		}
		return taken
	}
	keepsItsPlace := func(when string, before *jetstream.ConsumerInfo, filters []string, pending uint64) {
		t.Helper()
		after := consumerInfo(t, stream, name)
		if !slices.Equal(after.Config.FilterSubjects, filters) {
			t.Fatalf("%s: the consumer filters on %q, want %q", when, after.Config.FilterSubjects, filters)
		}
		if !after.Created.Equal(before.Created) || after.Delivered.Consumer != before.Delivered.Consumer || after.Delivered.Stream != before.Delivered.Stream ||
			after.AckFloor.Stream != before.AckFloor.Stream || after.NumAckPending != before.NumAckPending {
			t.Fatalf("%s: the consumer is at %+v, want it where it was, at %+v", when, after, before)
		}
		if after.NumPending != pending {
			t.Fatalf("%s: %d messages wait, want %d of the %d before", when, after.NumPending, pending, before.NumPending)
		}
	}

	send("pr.1", "job.1.completed", "push.branch.main", "workflow.ci_yaml.completed", "pr.2", "job.2.completed", "pr.2.checks", "push.branch.a", "job.3.completed")
	if got, want := take(2, true), []string{"pr.1 delivery 1", "job.1.completed delivery 1"}; !slices.Equal(got, want) {
		t.Fatalf("the earlier release took %q, want %q", got, want)
	}
	if got, want := take(2, false), []string{"push.branch.main delivery 1", "workflow.ci_yaml.completed delivery 1"}; !slices.Equal(got, want) {
		t.Fatalf("the earlier release stopped with %q in its handlers, want %q", got, want)
	}

	before := consumerInfo(t, stream, name)
	if before.NumPending != 5 {
		t.Fatalf("%d messages wait for the earlier release, want 5", before.NumPending)
	}
	if _, err := OpenConsumers(ctx, js, pool, spec); err != nil {
		t.Fatalf("OpenConsumers over the earlier release's consumer: %v", err)
	}
	keepsItsPlace("after the boot", before, githubFilters(capturedRepositories), 3)
	send("job.4.completed", "pr.3")
	got := take(6, true)
	slices.Sort(got)
	if want := []string{"pr.2 delivery 1", "pr.2.checks delivery 1", "pr.3 delivery 1", "push.branch.a delivery 1",
		"push.branch.main delivery 2", "workflow.ci_yaml.completed delivery 2"}; !slices.Equal(got, want) {
		t.Fatalf("the narrowed consumer took %q, want each waiting subject it reads once and each unacknowledged one again, %q", got, want)
	}
	if info := consumerInfo(t, stream, name); info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("%d messages wait and %d are unacknowledged past the backlog, want none", info.NumPending, info.NumAckPending)
	}

	send("job.5.completed", "pr.4")
	before = consumerInfo(t, stream, name)
	if _, err := openConsumer(ctx, js, stream, pool, spec, nil, wide, false); err != nil {
		t.Fatalf("open the GitHub consumer as the earlier release does: %v", err)
	}
	keepsItsPlace("after the way back", before, wide.FilterSubjects, 2)
	send("workflow.ci_yaml.completed", "push.branch.b")
	if got, want := take(4, true), []string{"job.5.completed delivery 1", "pr.4 delivery 1", "workflow.ci_yaml.completed delivery 1",
		"push.branch.b delivery 1"}; !slices.Equal(got, want) {
		t.Fatalf("the earlier release took %q after the way back, want the messages after its place once each, %q", got, want)
	}
	if info := consumerInfo(t, stream, name); info.NumPending != 0 || info.NumAckPending != 0 {
		t.Fatalf("%d messages wait and %d are unacknowledged after the way back, want none", info.NumPending, info.NumAckPending)
	}
}

func consumerInfo(t *testing.T, stream jetstream.Stream, name string) *jetstream.ConsumerInfo {
	t.Helper()
	ctx := testwait.Context(t)
	consumer, err := stream.Consumer(ctx, name)
	if err != nil {
		t.Fatalf("look up consumer %s: %v", name, err)
	}
	info, err := consumer.Info(ctx)
	if err != nil {
		t.Fatalf("consumer %s info: %v", name, err)
	}
	return info
}

func capturedGitHubEnvelope(t *testing.T, name string) []byte {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "github", name))
	if err != nil {
		t.Fatalf("read captured GitHub envelope %s: %v", name, err)
	}
	return data
}

func TestConsumeCommitsRefusalAndAcknowledges(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	stop := startConsume(t, js, spec, pool, writeHandler("refusal", &Refusal{Status: 409, Code: "DESIGN_GATE_CLOSED", Message: "approve version 3"}))
	defer stop()

	publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	testwait.Eventually(t, "refusal committed", func() bool { return writeCount(t, pool) == 1 && strings.Count(logs.String(), "committed refusal") == 1 })
	assertNoAckPending(t, stream, dispatchConsumerName(spec.Project))
}

func TestOpenConsumersRefusesAZeroRepository(t *testing.T) {
	t.Parallel()
	spec := consumerSpec(&lockedBuffer{})
	spec.Repositories = append(spec.Repositories, ghrepo.Repository{})
	if _, err := normalizedSpec(spec); err == nil || err.Error() != "intake consumer repository is required" {
		t.Fatalf("normalizedSpec with a zero repository = %v, want \"intake consumer repository is required\"", err)
	}
}

var capturedRepositories = []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}

func consumerSpec(logs *lockedBuffer) ConsumerSpec {
	return ConsumerSpec{
		Project:                  "CAPTURE",
		Repositories:             capturedRepositories,
		AckWait:                  200 * time.Millisecond,
		NakDelay:                 25 * time.Millisecond,
		Logger:                   slog.New(slog.NewTextHandler(logs, nil)),
		ReadDispatchEvent:        readCapturedEvent,
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(nil, "the captured consumers"),
		Clock:                    clock.Real(),
	}
}

var capturedEvents = sync.OnceValues(func() (map[feedRead]json.RawMessage, error) {
	files, err := filepath.Glob(filepath.Join("testdata", "dispatch", "*.json"))
	if err != nil {
		return nil, err
	}
	events := map[feedRead]json.RawMessage{}
	for _, file := range files {
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		var envelope struct {
			EventID string `json:"event_id"`
			Payload string `json:"payload"`
		}
		var event struct {
			ID       int64  `json:"id"`
			IssueKey string `json:"issue_key"`
		}
		if json.Unmarshal(data, &envelope) != nil || json.Unmarshal([]byte(envelope.Payload), &event) != nil ||
			envelope.EventID != fmt.Sprintf("dispatch-%d", event.ID) {
			continue
		}
		events[feedRead{event.IssueKey, event.ID}] = json.RawMessage(envelope.Payload)
	}
	return events, nil
})

func readCapturedEvent(_ context.Context, key string, id int64) (json.RawMessage, bool, error) {
	events, err := capturedEvents()
	if err != nil {
		return nil, false, fmt.Errorf("read the captured Dispatch events: %w", err)
	}
	event, ok := events[feedRead{key, id}]
	return bytes.Clone(event), ok, nil
}

func capturedFeed(t *testing.T) *dispatchFeed {
	t.Helper()
	events, err := capturedEvents()
	if err != nil {
		t.Fatalf("read the captured Dispatch events: %v", err)
	}
	feed := newDispatchFeed()
	for read, event := range events {
		feed.store(read.key, read.id, event)
	}
	return feed
}

func startConsume(t *testing.T, js jetstream.JetStream, spec ConsumerSpec, pool *pgxpool.Pool, handlers ...Handler) func() {
	t.Helper()
	consumers, err := OpenConsumers(testwait.Context(t), js, testpg.ForProject(pool), spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	return runConsumers(t, consumers, handlers...)
}

func runConsumers(t *testing.T, consumers *Consumers, handlers ...Handler) func() {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- consumers.Run(ctx, handlers...) }()
	var once sync.Once
	stop := func() {
		once.Do(func() {
			cancel()
			if err := testwait.Receive(t, "the consumers' Run to end", done); err != nil {
				t.Errorf("Run: %v", err)
			}
		})
	}
	t.Cleanup(stop)
	return stop
}

func testJetStream(t *testing.T) (jetstream.JetStream, jetstream.Stream) {
	t.Helper()
	js := testnats.JetStream(t)
	return js, testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
}

func publish(t *testing.T, js jetstream.JetStream, subject string, data []byte) *jetstream.PubAck {
	t.Helper()
	ack, err := js.Publish(testwait.Context(t), subject, data)
	if err != nil {
		t.Fatalf("publish %s: %v", subject, err)
	}
	return ack
}

func assertAcknowledgedThrough(t *testing.T, stream jetstream.Stream, consumer string, last *jetstream.PubAck) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Eventually(t, fmt.Sprintf("%s has acknowledged through stream sequence %d", consumer, last.Sequence), func() bool {
		item, err := stream.Consumer(ctx, consumer)
		if err != nil {
			return false
		}
		info, err := item.Info(ctx)
		return err == nil && info.AckFloor.Stream == last.Sequence && info.NumPending == 0 && info.NumAckPending == 0
	})
}

func assertNoAckPending(t *testing.T, stream jetstream.Stream, consumer string) {
	t.Helper()
	ctx := testwait.Context(t)
	testwait.Eventually(t, consumer+" has no acknowledgement pending", func() bool {
		item, err := stream.Consumer(ctx, consumer)
		if err != nil {
			return false
		}
		info, err := item.Info(ctx)
		return err == nil && info.NumAckPending == 0
	})
}

func capturedIssueUpdatedEnvelope(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/dispatch/issue-updated.json")
	if err != nil {
		t.Fatalf("read captured issue.updated envelope: %v", err)
	}
	return data
}

func capturedIssueCreatedEnvelope(t *testing.T) []byte {
	t.Helper()
	data, err := os.ReadFile("testdata/dispatch/issue-created.json")
	if err != nil {
		t.Fatalf("read captured issue.created envelope: %v", err)
	}
	return data
}

func envelopeJSON(t *testing.T, eventID, source, payload string) []byte {
	t.Helper()
	out, err := json.Marshal(map[string]any{
		"event_id":        eventID,
		"source":          source,
		"source_event_id": eventID + "-source",
		"topic":           "test",
		"dedupe_key":      eventID,
		"issued_at":       1,
		"payload_summary": "test event",
		"payload":         payload,
		"trace_id":        eventID + "-trace",
	})
	if err != nil {
		t.Fatalf("marshal envelope: %v", err)
	}
	return out
}

func writeHandler(name string, refusal *Refusal) Handler {
	return handlerFunc(func(ctx context.Context, tx pgx.Tx, _ Fact) (Result, error) {
		if _, err := tx.Exec(ctx, `insert into intake_test_writes (handler) values ($1)`, name); err != nil {
			return Result{}, err
		}
		return Result{Refusal: refusal}, nil
	})
}

func createWrites(t *testing.T, pool *pgxpool.Pool) {
	t.Helper()
	if _, err := pool.Exec(context.Background(), `create table intake_test_writes (id bigserial primary key, handler text not null)`); err != nil {
		t.Fatalf("create write table: %v", err)
	}
}

func writeCount(t *testing.T, pool *pgxpool.Pool) int {
	t.Helper()
	var count int
	if err := pool.QueryRow(context.Background(), `select count(*) from intake_test_writes`).Scan(&count); err != nil {
		t.Fatalf("count writes: %v", err)
	}
	return count
}

func writeHandlers(t *testing.T, pool *pgxpool.Pool) []string {
	t.Helper()
	rows, err := pool.Query(context.Background(), `select handler from intake_test_writes order by id`)
	if err != nil {
		t.Fatalf("list handler writes: %v", err)
	}
	defer rows.Close()
	var handlers []string
	for rows.Next() {
		var handler string
		if err := rows.Scan(&handler); err != nil {
			t.Fatalf("scan handler write: %v", err)
		}
		handlers = append(handlers, handler)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("iterate handler writes: %v", err)
	}
	return handlers
}

func migratedPool(t *testing.T) *pgxpool.Pool {
	t.Helper()
	return testpg.ClonePool(t, "legion_intake_test")
}

type lockedBuffer = testlog.Buffer

func TestApplyFactSerializesConcurrentFacts(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	firstPool, secondPool := store.NewPool(pool), store.NewPool(pool)
	firstPool.UseProject(testpg.Project)
	secondPool.UseProject(testpg.Project)
	ctx := context.Background()
	if _, err := pool.Exec(ctx, `create table intake_test_counter (n integer not null); insert into intake_test_counter values (0)`); err != nil {
		t.Fatalf("create counter: %v", err)
	}
	increment := func(read, release chan struct{}) Handler {
		return handlerFunc(func(ctx context.Context, tx pgx.Tx, _ Fact) (Result, error) {
			var n int
			if err := tx.QueryRow(ctx, `select n from intake_test_counter`).Scan(&n); err != nil {
				return Result{}, err
			}
			if read != nil {
				close(read)
				<-release
			}
			_, err := tx.Exec(ctx, `update intake_test_counter set n = $1`, n+1)
			return Result{}, err
		})
	}
	read, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	letFirstFinish := func() { releaseOnce.Do(func() { close(release) }) }
	defer letFirstFinish()
	first := make(chan error, 1)
	go func() {
		_, err := ApplyFact(ctx, firstPool, "test", "first", DispatchIssue{Key: "LEGION-208"}, increment(read, release))
		first <- err
	}()
	testwait.Receive(t, "the first fact to read the counter", read)
	second := make(chan error, 1)
	go func() {
		_, err := ApplyFact(ctx, secondPool, "test", "second", DispatchIssue{Key: "LEGION-209"}, increment(nil, nil))
		second <- err
	}()
	testwait.Eventually(t, "the second fact to wait for the first", func() bool {
		var waiting int
		if err := pool.QueryRow(ctx, `select count(*) from pg_stat_activity where datname = current_database() and `+lockwaittest.WaitingOn("advisory")).Scan(&waiting); err != nil {
			return false
		}
		return waiting == 1
	})
	letFirstFinish()
	if err := testwait.Receive(t, "the first fact to commit", first); err != nil {
		t.Fatalf("first ApplyFact: %v", err)
	}
	if err := testwait.Receive(t, "the second fact to apply", second); err != nil {
		t.Fatalf("second ApplyFact: %v", err)
	}
	var n int
	if err := pool.QueryRow(ctx, `select n from intake_test_counter`).Scan(&n); err != nil {
		t.Fatalf("read counter: %v", err)
	}
	if n != 2 {
		t.Fatalf("counter = %d, want both facts applied in turn", n)
	}
}

func TestABurstOfFactsWaitingOnTheLockLeavesThePoolToOtherReads(t *testing.T) {
	t.Parallel()
	raw := migratedPool(t)
	pool := testpg.ForProject(raw).(*store.Pool)
	ctx := context.Background()
	inside, release := make(chan struct{}), make(chan struct{})
	var releaseOnce sync.Once
	letFirstFinish := func() { releaseOnce.Do(func() { close(release) }) }
	defer letFirstFinish()
	var applied sync.WaitGroup
	errs := make(chan error, 1+2*int(raw.Config().MaxConns))
	applied.Go(func() {
		_, err := ApplyFact(ctx, pool, "test", "burst-0", DispatchConsumerPosition{AckFloorStream: 0}, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
			close(inside)
			<-release
			return Result{}, nil
		}))
		errs <- err
	})
	testwait.Receive(t, "the first fact to enter its handler", inside)
	var asked sync.WaitGroup
	for i := range 2 * int(raw.Config().MaxConns) {
		asked.Add(1)
		applied.Go(func() {
			asked.Done()
			_, err := ApplyFact(ctx, pool, "test", fmt.Sprintf("burst-%d", i+1), DispatchConsumerPosition{AckFloorStream: int64(i + 1)})
			errs <- err
		})
	}
	asked.Wait()
	testwait.Holds(time.Second, testwait.Poll, func() bool { return raw.Stat().AcquiredConns() == raw.Config().MaxConns })
	read, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	var one int
	if err := pool.QueryRow(read, `select 1`).Scan(&one); err != nil {
		t.Fatalf("a read of the pool beside %d facts waiting on the barrier = %v, want it answered at once", 2*raw.Config().MaxConns, err)
	}
	letFirstFinish()
	testwait.Returns(t, "the burst's facts to apply", applied.Wait)
	close(errs)
	for err := range errs {
		if err != nil {
			t.Fatalf("a fact of the burst: %v", err)
		}
	}
}

func TestAFactWhoseContextEndsWhileItWaitsForItsTurnTakesNoConnection(t *testing.T) {
	t.Parallel()
	raw := migratedPool(t)
	pool := testpg.ForProject(raw).(*store.Pool)
	ctx := context.Background()
	held, err := pool.FactGate(ctx, true)
	if err != nil {
		t.Fatalf("take the pool's turn: %v", err)
	}
	ran := false
	handler := handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) {
		ran = true
		return Result{}, nil
	})
	acquired := raw.Stat().AcquireCount()
	waiting, cancel := context.WithTimeout(ctx, 100*time.Millisecond)
	defer cancel()
	_, err = ApplyFact(waiting, pool, "test", "turn-ends", DispatchConsumerPosition{AckFloorStream: 1}, handler)
	if !errors.Is(err, context.DeadlineExceeded) || !strings.Contains(err.Error(), "apply fact test/turn-ends (intake.DispatchConsumerPosition): wait for the pool's fact gate") {
		t.Fatalf("ApplyFact while another holds the turn = %v, want the wait for the turn ended by its context", err)
	}
	if got := raw.Stat().AcquireCount(); got != acquired || ran {
		t.Fatalf("the fact that left the line took %d connections and ran its handler %t, want none and false", got-acquired, ran)
	}
	held()
	if _, err := ApplyFact(ctx, pool, "test", "turn-ends", DispatchConsumerPosition{AckFloorStream: 1}, handler); err != nil || !ran {
		t.Fatalf("ApplyFact once the turn is free = %v, handler ran %t; want it applied", err, ran)
	}
}

func TestAFactsCommitHookHoldsUpNoOtherFact(t *testing.T) {
	t.Parallel()
	pool := testpg.ForProject(migratedPool(t))
	ctx := context.Background()
	second := make(chan error, 1)
	hooked := handlerFunc(func(ctx context.Context, _ pgx.Tx, _ Fact) (Result, error) {
		pg.OnCommit(ctx, func() {
			bounded, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_, err := ApplyFact(bounded, pool, "test", "after-the-commit", DispatchConsumerPosition{AckFloorStream: 2})
			second <- err
		})
		return Result{}, nil
	})
	if _, err := ApplyFact(ctx, pool, "test", "hooked", DispatchConsumerPosition{AckFloorStream: 1}, hooked); err != nil {
		t.Fatalf("the hooked fact: %v", err)
	}
	if err := <-second; err != nil {
		t.Fatalf("a fact applied from the first fact's commit hook = %v, want it applied: the turn was handed on at the first's COMMIT", err)
	}
}

func TestDecodeReopenedPullRequestAsOpened(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/github/pr-opened.json")
	if err != nil {
		t.Fatalf("read captured opened envelope: %v", err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("decode captured envelope: %v", err)
	}
	payload := envelope["payload"].(string)
	if !strings.Contains(payload, `"action":"opened"`) {
		t.Fatalf("captured payload %s has no opened action", payload)
	}
	envelope["payload"] = strings.Replace(payload, `"action":"opened"`, `"action":"reopened"`, 1)
	reopened, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeMessage("notifications.github.sjawhar.legion.pr.42", "CAPTURE", capturedRepositories, nil, reopened, nil)
	if err != nil {
		t.Fatalf("decode reopened: %v", err)
	}
	if opened, ok := got.Fact.(PullRequestOpened); !ok || opened.Number != 42 || opened.Branch != "legion/LEGION-208" || opened.HeadSHA != "head-captured" || !opened.Reopened {
		t.Fatalf("reopened fact = %#v, want the pull request opened again", got.Fact)
	}
}

func TestDecodeDispatchIssueNamesASessionActor(t *testing.T) {
	t.Parallel()
	data, err := os.ReadFile("testdata/dispatch/issue-updated.json")
	if err != nil {
		t.Fatalf("read captured issue.updated envelope: %v", err)
	}
	var envelope map[string]any
	if err := json.Unmarshal(data, &envelope); err != nil {
		t.Fatalf("decode captured envelope: %v", err)
	}
	payload := envelope["payload"].(string)
	if !strings.Contains(payload, `"actor":{"kind":"user","id":"smoke"}`) {
		t.Fatalf("captured payload %s has no user actor", payload)
	}
	envelope["payload"] = strings.Replace(payload, `"actor":{"kind":"user","id":"smoke"}`, `"actor":{"kind":"session","id":"ses-impl"}`, 1)
	byAgent, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	got, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", capturedRepositories, nil, byAgent, nil)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if issue, ok := got.Fact.(DispatchIssue); !ok || issue.ActorSession != "ses-impl" {
		t.Fatalf("fact = %#v, want the session actor ses-impl", got.Fact)
	}
	human, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", capturedRepositories, nil, data, nil)
	if err != nil {
		t.Fatalf("decode the captured event: %v", err)
	}
	if issue, ok := human.Fact.(DispatchIssue); !ok || issue.ActorSession != "" {
		t.Fatalf("fact = %#v, want no session actor for a user", human.Fact)
	}
	envelope["payload"] = strings.Replace(payload, `"actor":{"kind":"user","id":"smoke"}`, `"actor":{"kind":"session","id":"legion-daemon:CAPTURE"}`, 1)
	byDaemon, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	daemon, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", capturedRepositories, nil, byDaemon, nil)
	if err != nil {
		t.Fatalf("decode the daemon's own write: %v", err)
	}
	if issue, ok := daemon.Fact.(DispatchIssue); !ok || issue.ActorSession != "" || !issue.DaemonActor {
		t.Fatalf("fact = %#v, want the daemon's own actor", daemon.Fact)
	}
	envelope["payload"] = strings.Replace(payload, `"actor":{"kind":"user","id":"smoke"}`, `"actor":{"kind":"session","id":"legion-daemon:OTHER"}`, 1)
	byOtherDaemon, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	otherDaemon, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", capturedRepositories, nil, byOtherDaemon, nil)
	if err != nil {
		t.Fatalf("decode the write of another project's daemon: %v", err)
	}
	if issue, ok := otherDaemon.Fact.(DispatchIssue); !ok || issue.ActorSession != "legion-daemon:OTHER" || issue.DaemonActor {
		t.Fatalf("fact = %#v, want the session actor legion-daemon:OTHER", otherDaemon.Fact)
	}
	onOther := strings.ReplaceAll(payload, "CAPTURE", "OTHER")
	envelope["payload"] = strings.Replace(onOther, `"actor":{"kind":"user","id":"smoke"}`, `"actor":{"kind":"session","id":"legion-daemon:CAPTURE"}`, 1)
	envelope["topic"] = "notifications.dispatch.issue.OTHER-3.issue.updated"
	ofOther, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	elsewhere, err := decodeMessage("notifications.dispatch.issue.OTHER-3.issue.updated", "CAPTURE", capturedRepositories, nil, ofOther, nil)
	if err != nil {
		t.Fatalf("decode the daemon's write on another project's issue: %v", err)
	}
	if elsewhere.Fact != nil {
		t.Fatalf("fact = %#v, want no fact for an event of another project's issue", elsewhere.Fact)
	}
}

func TestDecodingCarriesTheReviewOrder(t *testing.T) {
	t.Parallel()
	withPayload := func(t *testing.T, name, subject string, set map[string]any) (decodedMessage, error) {
		t.Helper()
		var envelope map[string]any
		if err := json.Unmarshal(capturedGitHubEnvelope(t, name), &envelope); err != nil {
			t.Fatalf("parse %s: %v", name, err)
		}
		var payload map[string]any
		if err := json.Unmarshal([]byte(envelope["payload"].(string)), &payload); err != nil {
			t.Fatalf("parse %s's payload: %v", name, err)
		}
		for key, value := range set {
			payload[key] = value
		}
		text, err := json.Marshal(payload)
		if err != nil {
			t.Fatalf("encode %s's payload: %v", name, err)
		}
		envelope["payload"] = string(text)
		data, err := json.Marshal(envelope)
		if err != nil {
			t.Fatalf("encode %s: %v", name, err)
		}
		return decodeMessage(subject, "CAPTURE", capturedRepositories, nil, data, nil)
	}
	reviewSubject := "notifications.github.sjawhar.legion.pr.42.review"

	decoded, err := withPayload(t, "review.json", reviewSubject, map[string]any{"review_id": "5325101010",
		"submitted_at": "2026-09-26T12:03:00+02:00"})
	submitted := time.Date(2026, 9, 26, 10, 3, 0, 0, time.UTC)
	if review, ok := decoded.Fact.(PullRequestReview); err != nil || !ok || review.ID != 5325101010 ||
		!review.SubmittedAt.Equal(submitted) || len(decoded.Unread) != 0 {
		t.Fatalf("review with an id and a submission time = %#v, unread %q, %v", decoded.Fact, decoded.Unread, err)
	}
	decoded, err = withPayload(t, "review.json", reviewSubject, map[string]any{"action": "dismissed",
		"state": "approved", "review_id": "5325101010", "submitted_at": "2026-09-26T12:03:00+02:00"})
	if review, ok := decoded.Fact.(PullRequestReview); err != nil || !ok || review.State != "dismissed" ||
		review.ID != 5325101010 || !review.SubmittedAt.Equal(submitted) || len(decoded.Unread) != 0 {
		t.Fatalf("dismissed review = %#v, unread %q, %v; want the dismissed review's id and submission time", decoded.Fact, decoded.Unread, err)
	}
	if _, err := withPayload(t, "review.json", reviewSubject, map[string]any{"review_id": "not-a-number"}); err == nil {
		t.Fatal("a review id that is not a number decoded")
	}
	for _, unreadable := range []any{"yesterday", 1.72735218e+09, true, map[string]any{"t": "2026-09-26T12:03:00Z"}} {
		decoded, err = withPayload(t, "review.json", reviewSubject, map[string]any{"review_id": "5325101010", "submitted_at": unreadable})
		if review, ok := decoded.Fact.(PullRequestReview); err != nil || !ok || review.ID != 5325101010 || !review.SubmittedAt.IsZero() ||
			len(decoded.Unread) != 1 || !strings.Contains(decoded.Unread[0], "submitted_at") {
			t.Fatalf("review with the time %#v = %#v, unread %q, %v; want it untimed and the field reported", unreadable, decoded.Fact, decoded.Unread, err)
		}
	}
	for _, absent := range []any{nil, ""} {
		decoded, err = withPayload(t, "review.json", reviewSubject, map[string]any{"review_id": "5325101010", "submitted_at": absent})
		if review, ok := decoded.Fact.(PullRequestReview); err != nil || !ok || !review.SubmittedAt.IsZero() || len(decoded.Unread) != 0 {
			t.Fatalf("review with the time %#v = %#v, unread %q, %v; want it untimed and nothing reported", absent, decoded.Fact, decoded.Unread, err)
		}
	}
	decoded, err = withPayload(t, "review.json", reviewSubject, map[string]any{"body_truncated": "true"})
	if review, ok := decoded.Fact.(PullRequestReview); err != nil || !ok || !review.BodyTruncated {
		t.Fatalf("review with body_truncated true = %#v, %v; want BodyTruncated set", decoded.Fact, err)
	}
	decoded, err = withPayload(t, "review.json", reviewSubject, map[string]any{"body_truncated": "false"})
	if review, ok := decoded.Fact.(PullRequestReview); err != nil || !ok || review.BodyTruncated {
		t.Fatalf("review with body_truncated false = %#v, %v; want BodyTruncated clear", decoded.Fact, err)
	}
	decoded, err = withPayload(t, "review.json", reviewSubject, nil)
	if review, ok := decoded.Fact.(PullRequestReview); err != nil || !ok || review.BodyTruncated {
		t.Fatalf("review with no body_truncated field = %#v, %v; want BodyTruncated clear", decoded.Fact, err)
	}
}

func TestADecidingReviewCarriesItsAuthorsWriteAccessBeforeItIsApplied(t *testing.T) {
	t.Parallel()
	review := PullRequestReview{Repo: "acme/widgets", Number: 42, State: "approved", Author: "a-writer", CommitID: "head"}
	var asked []string
	answering := func(canWrite bool, err error) ConsumerSpec {
		return ConsumerSpec{AckWait: time.Second, ReadDispatchEvent: dispatchtest.NoStoredEventsReader(t, "the review permission's spec"),
			ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the review permission's spec"), ReviewPermission: func(_ context.Context, review PullRequestReview) (bool, error) {
				asked = append(asked, fmt.Sprintf("%s#%d %s", review.Repo, review.Number, review.Author))
				return canWrite, err
			}}
	}
	withAuthor := func(review PullRequestReview, author string) PullRequestReview {
		review.Author = author
		return review
	}
	for _, tc := range []struct {
		name     string
		fact     Fact
		spec     ConsumerSpec
		want     bool
		wantAsks []string
	}{
		{name: "an approval by an account with write access", fact: review, spec: answering(true, nil), want: true,
			wantAsks: []string{"acme/widgets#42 a-writer"}},
		{name: "an approval by an account without it", fact: review, spec: answering(false, nil),
			wantAsks: []string{"acme/widgets#42 a-writer"}},
		{name: "a request for changes", fact: withState(review, "changes_requested"), spec: answering(true, nil), want: true,
			wantAsks: []string{"acme/widgets#42 a-writer"}},
		{name: "a request for changes in upper case", fact: withState(review, "CHANGES_REQUESTED"), spec: answering(true, nil), want: true,
			wantAsks: []string{"acme/widgets#42 a-writer"}},
		{name: "a comment, which decides nothing whoever writes it", fact: withState(review, "commented"), spec: answering(true, nil),
			wantAsks: nil},
		{name: "an approval with no author", fact: withAuthor(review, ""), spec: answering(true, nil), wantAsks: nil},
		{name: "a daemon with no reader", fact: review, spec: ConsumerSpec{ReadDispatchEvent: dispatchtest.NoStoredEventsReader(t, "the review permission's spec"),
			ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the review permission's spec")}, wantAsks: nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			asked = nil
			got, err := resolveReviewPermission(context.Background(), tc.spec, tc.fact)
			if err != nil {
				t.Fatalf("resolve the review's permission: %v", err)
			}
			if resolved, ok := got.(PullRequestReview); !ok || resolved.AuthorCanWrite != tc.want {
				t.Fatalf("the review = %#v, want AuthorCanWrite %v", got, tc.want)
			}
			if !slices.Equal(asked, tc.wantAsks) {
				t.Fatalf("GitHub was asked %v, want %v", asked, tc.wantAsks)
			}
		})
	}

	if _, err := resolveReviewPermission(context.Background(), answering(false, errors.New("GitHub answered 502")), review); err == nil {
		t.Fatal("a failed permission read resolved; want the error, so the delivery is retried")
	}
	other := PullRequestChecks{Repo: "acme/widgets", Number: 42}
	if got, err := resolveReviewPermission(context.Background(), answering(true, nil), other); err != nil || !reflect.DeepEqual(got, Fact(other)) {
		t.Fatalf("a fact that is not a review = %#v, %v; want it unchanged", got, err)
	}
}

func TestPrepareArtifactReadiesAReviewEventBeforeItIsApplied(t *testing.T) {
	t.Parallel()
	approval := DispatchArtifact{Key: "LEGION-755", ArtifactID: "art-1", Kind: DispatchArtifactApproved, Version: 3, Actor: dispatch.Actor{Kind: "user", ID: "sami"}}
	view := dispatch.Issue{Key: "LEGION-755", Status: "backlog", HandedOver: true, PrimaryArtifactID: "art-1"}
	var asked []DispatchArtifact
	answering := func(issue *dispatch.Issue, err error) ConsumerSpec {
		return ConsumerSpec{AckWait: time.Second, ReadDispatchEvent: dispatchtest.NoStoredEventsReader(t, "the artifact preparation's spec"),
			ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the artifact preparation's spec"), PrepareArtifact: func(_ context.Context, artifact DispatchArtifact) (DispatchArtifact, error) {
				asked = append(asked, artifact)
				artifact.Issue = issue
				return artifact, err
			}}
	}
	t.Run("a review is the fact the preparer returns", func(t *testing.T) {
		asked = nil
		got, err := prepareArtifact(context.Background(), answering(&view, nil), approval)
		if err != nil {
			t.Fatalf("prepare the review's issue: %v", err)
		}
		prepared, ok := got.(DispatchArtifact)
		if !ok || prepared.Issue == nil || prepared.Issue.Key != view.Key || prepared.Issue.Status != view.Status {
			t.Fatalf("the review = %#v, want it carrying Dispatch's view of %s", got, view.Key)
		}
		if len(asked) != 1 || !reflect.DeepEqual(asked[0], approval) {
			t.Fatalf("the preparer was asked %#v, want once, with the decoded review", asked)
		}
	})
	t.Run("a daemon with no preparer applies the review as decoded", func(t *testing.T) {
		got, err := prepareArtifact(context.Background(), ConsumerSpec{AckWait: time.Second, ReadDispatchEvent: dispatchtest.NoStoredEventsReader(t, "the artifact preparation's spec"),
			ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "the artifact preparation's spec")}, approval)
		if err != nil || !reflect.DeepEqual(got, Fact(approval)) {
			t.Fatalf("with no preparer = %#v, %v; want the review unchanged", got, err)
		}
	})
	t.Run("a failed preparation naks the delivery", func(t *testing.T) {
		if _, err := prepareArtifact(context.Background(), answering(nil, errors.New("Dispatch answered 502")), approval); err == nil || !strings.Contains(err.Error(), "Dispatch answered 502") {
			t.Fatalf("a failed preparation = %v; want the preparer's error, so the delivery is retried", err)
		}
	})
	asked = nil
	for _, other := range []Fact{
		DispatchIssue{Key: "LEGION-755", Seq: 1, Type: "issue.updated", Status: "triage", HandedOver: true},
		PullRequestReview{Repo: "acme/widgets", Number: 42, State: "approved", Author: "a-writer"},
	} {
		if got, err := prepareArtifact(context.Background(), answering(&view, nil), other); err != nil || !reflect.DeepEqual(got, other) {
			t.Fatalf("a fact that is not a review = %#v, %v; want it unchanged", got, err)
		}
	}
	if len(asked) != 0 {
		t.Fatalf("the preparer was asked %#v for facts that are not reviews, want nothing", asked)
	}
}

func TestARateLimitedPermissionReadWaitsTheTimeGitHubNames(t *testing.T) {
	t.Parallel()
	const rateLimitWait = 2 * time.Second
	for _, tc := range []struct {
		name    string
		failure error
		limited bool
	}{
		{name: "a rate limit", failure: &RetryLater{After: rateLimitWait, Err: errors.New("GitHub answered 403: API rate limit exceeded")}, limited: true},
		{name: "a 502", failure: errors.New("GitHub answered 502")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pool := migratedPool(t)
			createWrites(t, pool)
			recordPullRequest(t, pool, "LEGION-208", 42)
			js, _ := testJetStream(t)
			logs := &lockedBuffer{}
			spec := consumerSpec(logs)
			spec.AckWait = testwait.Remaining(t)
			var mu sync.Mutex
			var asks []time.Time
			spec.ReviewPermission = func(context.Context, PullRequestReview) (bool, error) {
				mu.Lock()
				defer mu.Unlock()
				asks = append(asks, time.Now())
				if len(asks) == 1 {
					return false, tc.failure
				}
				return true, nil
			}
			stop := startConsume(t, js, spec, pool, writeHandler("applied", nil))
			defer stop()

			publish(t, js, "notifications.github.sjawhar.legion.pr.42.review", capturedGitHubEnvelope(t, "review.json"))
			testwait.WithinPolling(t, testwait.Remaining(t), testwait.Poll, "the review applied once its read passed", func() bool {
				return writeCount(t, pool) == 1
			})
			mu.Lock()
			defer mu.Unlock()
			if len(asks) != 2 {
				t.Fatalf("the permission was read %d times, want twice", len(asks))
			}
			want := spec.NakDelay
			if tc.limited {
				want = rateLimitWait
			}
			const failed = `msg="read the reviewer's repository permission"`
			written := logs.String()
			if naks, line := strings.Count(written, failed), logLine(written, "level=WARN", failed); naks != 1 || !strings.Contains(line, " retry_in="+want.String()+" ") {
				t.Fatalf("the intake logged %d naks of the failed permission read, the first %q, want one asking a delay of %s:\n%s", naks, line, want, written)
			}
			if gap := asks[1].Sub(asks[0]); gap < want {
				t.Fatalf("the failed read was made again after %s, sooner than the %s its nak asked", gap, want)
			}
		})
	}
}

func withState(review PullRequestReview, state string) PullRequestReview {
	review.State = state
	return review
}

func TestAMergeGroupEnvelopeIsNoFact(t *testing.T) {
	t.Parallel()
	message := []byte(`{"event_id":"merge-group-1","source":"github","source_event_id":"merge-group-1","dedupe_key":"github.merge-group-1","trace_id":"merge-group-1","issued_at":1795000000,"payload_summary":"merge_group checks_requested","topic":"notifications.github.sjawhar.legion.merge_group","payload":"{\"kind\":\"merge_group\",\"action\":\"checks_requested\",\"repo\":\"sjawhar/legion\",\"head_sha\":\"group\",\"head_ref\":\"queue\",\"base_sha\":\"base\",\"base_ref\":\"refs/heads/main\"}"}`)
	fact, err := decodeMessage("notifications.github.sjawhar.legion.merge_group", "CAPTURE", capturedRepositories, nil, message, nil)
	if err != nil || fact.Fact != nil || len(fact.Unread) != 0 {
		t.Fatalf("merge group became a daemon fact or unread state: %v, %v", fact, err)
	}
}
