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
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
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

func TestCapturedIssueUpdatedEnvelopeDecodes(t *testing.T) {
	t.Parallel()
	data := capturedIssueUpdatedEnvelope(t)
	if _, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", data, nil); err != nil {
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
	want, err := decodeMessage(subject, "CAPTURE", []byte(original), nil)
	if err != nil {
		t.Fatalf("decode captured issue.created: %v", err)
	}
	got, err := decodeMessage(subject, "CAPTURE", []byte(widened), nil)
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

func TestADispatchIssueEventCarriesTheKeysItIsBlockedBy(t *testing.T) {
	t.Parallel()
	subject := "notifications.dispatch.issue.CAPTURE-3.issue.updated"
	original := string(capturedIssueUpdatedEnvelope(t))
	blocked := strings.Replace(original, `\"labels\":[]`, `\"blocked_by\":[\"CAPTURE-9\",\"CAPTURE-2\"],\"labels\":[]`, 1)
	if blocked == original {
		t.Fatal("captured issue.updated fixture has no empty labels field to widen")
	}
	got, err := decodeMessage(subject, "CAPTURE", []byte(blocked), nil)
	if err != nil {
		t.Fatalf("decode issue.updated with blocked_by: %v", err)
	}
	want := []string{"CAPTURE-9", "CAPTURE-2"}
	if blockers := got.Fact.(DispatchIssue).Blockers; !reflect.DeepEqual(blockers, want) {
		t.Fatalf("blockers = %#v, want %#v in Dispatch's own order", blockers, want)
	}
	got, err = decodeMessage(subject, "CAPTURE", []byte(original), nil)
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
	got, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", []byte(data), nil)
	if err != nil {
		t.Fatalf("decode labeled issue.updated envelope: %v", err)
	}
	issue, ok := got.Fact.(DispatchIssue)
	if !ok || !issue.HandedOver {
		t.Fatalf("fact = %#v, want a Dispatch issue with HandedOver true (labels included Legion)", got.Fact)
	}
}

func TestADispatchIssueEventReadsANullParentAsNoneOnlyWhereTheEventMovedIt(t *testing.T) {
	t.Parallel()
	original := string(capturedIssueUpdatedEnvelope(t))
	for _, tc := range []struct {
		name   string
		data   string
		parent string
		known  bool
	}{
		{name: "a null parent on an event that did not move it", data: original, parent: "", known: false},
		{name: "a null parent on the event that moved it", data: strings.Replace(original, `\"parent\":null`, `\"changed\":[\"parent\"],\"parent\":null`, 1), parent: "", known: true},
		{name: "a null parent on an event that moved something else", data: strings.Replace(original, `\"parent\":null`, `\"changed\":[\"title\"],\"parent\":null`, 1), parent: "", known: false},
		{name: "a parent key", data: strings.Replace(original, `\"parent\":null`, `\"parent\":\"CAPTURE-1\"`, 1), parent: "CAPTURE-1", known: true},
		{name: "no parent field on an event that moved it", data: strings.Replace(original, `\"parent\":null,`, `\"changed\":[\"parent\"],`, 1), parent: "", known: false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name != "a null parent on an event that did not move it" && tc.data == original {
				t.Fatal("the captured issue.updated fixture carries no null parent to change")
			}
			decoded, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", []byte(tc.data), nil)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			issue, ok := decoded.Fact.(DispatchIssue)
			if !ok || issue.Parent != tc.parent || issue.ParentKnown != tc.known {
				t.Fatalf("fact = %#v, want parent %q known %v", decoded.Fact, tc.parent, tc.known)
			}
		})
	}
}

// TestADispatchIssueEventReadsItsAncestorsOnlyWhereItCarriesThem: an event carries a known ancestry
// only where it writes a list of issue keys, an empty one included. An event without ancestors, a null,
// and a list with a null, a key that is no issue key or an entry that is no string carry none known,
// and the decode names an unreadable one, so no move out of a tree reads it as proof.
func TestADispatchIssueEventReadsItsAncestorsOnlyWhereItCarriesThem(t *testing.T) {
	t.Parallel()
	original := string(capturedIssueUpdatedEnvelope(t))
	with := func(fields string) string {
		return strings.Replace(original, `\"parent\":null`, fields+`,\"parent\":null`, 1)
	}
	for _, tc := range []struct {
		name        string
		data        string
		ancestors   []string
		known       bool
		parentKnown bool
		unreadable  bool
	}{
		{name: "an event stored before Dispatch wrote ancestors", data: original},
		{name: "null ancestors", data: with(`\"ancestors\":null`)},
		{name: "a root's empty ancestors", data: with(`\"ancestors\":[]`), ancestors: []string{}, known: true},
		{name: "a parent chain", data: with(`\"ancestors\":[\"CAPTURE-2\",\"CAPTURE-1\"]`), ancestors: []string{"CAPTURE-2", "CAPTURE-1"}, known: true},
		{name: "a hidden parent Dispatch writes as null on its move, with its visible ancestor kept",
			data: with(`\"changed\":[\"parent\"],\"ancestors\":[\"CAPTURE-1\"]`), ancestors: []string{"CAPTURE-1"}, known: true, parentKnown: true},
		{name: "a null entry, which names no ancestor", data: with(`\"ancestors\":[null]`), unreadable: true},
		{name: "a parent chain with a null entry", data: with(`\"ancestors\":[\"CAPTURE-2\",null]`), unreadable: true},
		{name: "an entry that is no issue key", data: with(`\"ancestors\":[\"CAPTURE-2\",\"not a key\"]`), unreadable: true},
		{name: "an entry that is no string", data: with(`\"ancestors\":[1]`), unreadable: true},
		{name: "ancestors that are no list", data: with(`\"ancestors\":\"CAPTURE-2\"`), unreadable: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if tc.name != "an event stored before Dispatch wrote ancestors" && tc.data == original {
				t.Fatal("the captured issue.updated fixture carries no null parent to write the ancestors beside")
			}
			decoded, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", []byte(tc.data), nil)
			if err != nil {
				t.Fatalf("decode: %v", err)
			}
			issue, ok := decoded.Fact.(DispatchIssue)
			if !ok || issue.AncestorsKnown != tc.known || !slices.Equal(issue.Ancestors, tc.ancestors) || (issue.Ancestors == nil) != (tc.ancestors == nil) ||
				issue.Parent != "" || issue.ParentKnown != tc.parentKnown {
				t.Fatalf("fact = %#v, want ancestors %#v known %v, no parent, parent known %v", decoded.Fact, tc.ancestors, tc.known, tc.parentKnown)
			}
			if named := slices.ContainsFunc(decoded.Unread, func(line string) bool { return strings.HasPrefix(line, "ancestors ") }); named != tc.unreadable {
				t.Fatalf("the decode names unreadable ancestors = %v in %q, want %v", named, decoded.Unread, tc.unreadable)
			}
		})
	}
}

func TestADispatchIssueEventWithoutResolvedRepoDecodesWithItsRepositoryMissing(t *testing.T) {
	t.Parallel()
	original := string(capturedIssueUpdatedEnvelope(t))
	older := strings.Replace(original, `\"repo\":null,\"resolved_repo\":\"sjawhar/legion\",`, "", 1)
	if older == original {
		t.Fatal("captured issue.updated fixture carries no resolved_repo to remove")
	}
	decoded, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", []byte(older), nil)
	if err != nil {
		t.Fatalf("decode of an event without resolved_repo = %v, want it decoded", err)
	}
	want := DispatchIssue{Key: "CAPTURE-3", Seq: 2, Type: "issue.updated", Status: "todo", Title: "Captured workflow issue", Rank: "UUU", ResolvedRepoMissing: true, Labels: []string{},
		CreatedAt: time.Date(2026, 9, 23, 0, 45, 31, 292611000, time.UTC), PersonActor: "smoke", LinksKnown: true}
	if !reflect.DeepEqual(decoded.Fact, want) {
		t.Fatalf("fact = %#v, want %#v", decoded.Fact, want)
	}
	none := strings.Replace(original, `\"resolved_repo\":\"sjawhar/legion\"`, `\"resolved_repo\":null`, 1)
	decoded, err = decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", []byte(none), nil)
	if err != nil || decoded.Fact.(DispatchIssue).ResolvedRepoMissing || decoded.Fact.(DispatchIssue).ResolvedRepo != "" {
		t.Fatalf("decode of an event resolving to none = %#v, %v; want an empty repository, not missing", decoded.Fact, err)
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

func TestADispatchServerStartedMessageIsNoFact(t *testing.T) {
	t.Parallel()
	const build = "0f1e2d3c4b5a69788796a5b4c3d2e1f00f1e2d3c"
	decoded, err := decodeMessage("notifications.dispatch.server.started", "CAPTURE", envelopeJSON(t, "dispatch-server-started-1", "dispatch", `{"commit":"`+build+`","started_at":"2026-10-19T06:00:00Z"}`), nil)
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
	decoded, err := decodeMessage("notifications.dispatch.issue.CAPTURE-4.issue.deployed", "CAPTURE", envelopeJSON(t, "dispatch-31", "dispatch", deployedEvent("CAPTURE-4", payload)), nil)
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
	want := fixedNames(spec.Project)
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
	recordCaptureIssue(t, pool, "CAPTURE-208")
	createWrites(t, pool)
	js, stream := testJetStream(t)
	logs := &lockedBuffer{}
	spec := consumerSpec(logs)
	spec.HandlerLimit, _ = HandlerLimitFor(spec.AckWait)
	spec.AckWait = testwait.Remaining(t)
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

func TestAnInvalidDispatchIssueNotificationRequestsRecovery(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	spec.AckWait = time.Minute
	recovering := make(chan struct{}, 1)
	release := make(chan struct{})
	releaseRecovery := sync.OnceFunc(func() { close(release) })
	var opened atomic.Bool
	spec.DispatchGap = func() {
		if !opened.Load() {
			return
		}
		select {
		case recovering <- struct{}{}:
		default:
		}
		select {
		case <-release:
		case <-ctx.Done():
		}
	}
	hints := make(chan IssueHint, 2)
	spec.HandoffIssue = func(_ context.Context, hint IssueHint, done func(error)) bool {
		hints <- hint
		done(nil)
		return true
	}
	consumers := openIntake(t, js, pool, spec)
	opened.Store(true)
	defer consumers.Close()
	defer releaseRecovery()
	if err := consumers.StartDispatch(ctx); err != nil {
		t.Fatal(err)
	}
	select {
	case <-recovering:
		t.Fatal("the issue receiver requested recovery before the malformed delivery")
	default:
	}

	const issue = "CAPTURE-3"
	subject := replayIssueSubject(issue)
	bad := publish(t, js, subject, []byte(`{`))
	dispatch := dispatchConsumerName(spec.Project)
	testwait.Receive(t, "the malformed delivery requesting Dispatch recovery", recovering)
	info := consumerInfo(t, stream, dispatch)
	if info.Delivered.Stream != bad.Sequence || info.AckFloor.Stream >= bad.Sequence || info.NumAckPending != 1 {
		t.Fatalf("while recovery is held for stream sequence %d, delivered = %d, ack floor = %d, awaiting ack = %d",
			bad.Sequence, info.Delivered.Stream, info.AckFloor.Stream, info.NumAckPending)
	}
	releaseRecovery()
	assertAcknowledgedThrough(t, stream, dispatch, bad)
	if failure, found := intakeRecordOf(t, pool, dispatch, bad.Sequence); found {
		t.Errorf("invalid notification left failure %+v, want recovery from current Dispatch facts", failure)
	}
	select {
	case hint := <-hints:
		t.Errorf("invalid notification reached the issue worker as %+v", hint)
	default:
	}

	const event = 7003
	good := publish(t, js, subject, replayIssueEnvelope(t, newDispatchFeed(), issue, event))
	hint := testwait.Receive(t, "the next valid Dispatch notification", hints)
	if hint.Issue != issue || hint.Event != event {
		t.Fatalf("the valid notification reached the issue worker as %+v, want %s at event %d", hint, issue, event)
	}
	assertAcknowledgedThrough(t, stream, dispatch, good)
}

func TestAnInvalidDispatchIssueNotificationRequestsRecoveryBeforeCallingAck(t *testing.T) {
	t.Parallel()
	spec := consumerSpec(&lockedBuffer{})
	var calls []string
	spec.DispatchGap = func() { calls = append(calls, "recover") }
	spec.HandoffIssue = func(context.Context, IssueHint, func(error)) bool {
		t.Error("the invalid notification reached the issue worker")
		return false
	}
	consumers := Consumers{spec: spec}
	delivery := newDelivery(t, dispatchConsumerName(spec.Project), replayIssueSubject("CAPTURE-3"), []byte(`{`), 1, spec.Clock.Now())
	watched := &ackWatch{fakeDelivery: delivery, onAck: func() { calls = append(calls, "ack") }}

	if !consumers.handoffIssue(t.Context(), watched, &delivery.metadata, consumerRun{spec: spec, remade: &remadeFailures{}}) {
		t.Fatal("the native receiver did not take the invalid owned notification")
	}
	if want := []string{"recover", "ack"}; !slices.Equal(calls, want) {
		t.Fatalf("the invalid notification called %v, want %v", calls, want)
	}
}

func TestAnIssueNotificationTheWorkerCannotTakeNowNamesItsIssueWhenItReturnsToJetStream(t *testing.T) {
	t.Parallel()
	const returned = "the issue worker cannot take the Dispatch notification now"
	for _, takes := range []bool{false, true} {
		logs := &lockedBuffer{}
		spec := consumerSpec(logs)
		spec.HandoffIssue = func(context.Context, IssueHint, func(error)) bool { return takes }
		consumers := Consumers{spec: spec}
		delivery := newDelivery(t, dispatchConsumerName(spec.Project), "notifications.dispatch.issue.CAPTURE-3.issue.updated",
			capturedIssueUpdatedEnvelope(t), 1, spec.Clock.Now())

		if !consumers.handoffIssue(t.Context(), delivery, &delivery.metadata, consumerRun{spec: spec, remade: &remadeFailures{}}) {
			t.Fatal("the native receiver did not take the owned notification")
		}
		logged := logs.String()
		if takes {
			if len(delivery.naks) != 0 || strings.Contains(logged, returned) {
				t.Fatalf("the notification the worker took was returned %v times and logged %q", delivery.naks, logged)
			}
			continue
		}
		if !slices.Equal(delivery.naks, []time.Duration{spec.NakDelay}) {
			t.Fatalf("the notification the worker could not take was returned with delays %v, want one return after %v", delivery.naks, spec.NakDelay)
		}
		if !strings.Contains(logged, returned) || !strings.Contains(logged, "issue=CAPTURE-3") {
			t.Fatalf("returning the notification logged %q, want a line that names issue CAPTURE-3", logged)
		}
	}
}

func TestAnIssueEventThatTheWorkerSettledIsAcknowledgedOnceItsOpenFailureIsDeleted(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	dispatch := dispatchConsumerName(spec.Project)
	stop := startConsume(t, js, spec, pool, handlerFunc(func(context.Context, pgx.Tx, Fact) (Result, error) { return Result{}, errAlwaysFails }))
	sent := publish(t, js, "notifications.dispatch.issue.CAPTURE-3.issue.updated", capturedIssueUpdatedEnvelope(t))
	failedWith := func(text string) func() bool {
		return func() bool {
			failure, found := intakeRecordOf(t, pool, dispatch, sent.Sequence)
			return found && strings.Contains(failure.LastError, text)
		}
	}
	testwait.Eventually(t, "the open failure from before the worker", failedWith(errAlwaysFails.Error()))
	stop()

	accept := refuseFailureDeletes(t, pool)
	spec.HandoffIssue = func(_ context.Context, _ IssueHint, done func(error)) bool {
		done(nil)
		return true
	}
	defer startConsume(t, js, spec, pool)()
	testwait.Eventually(t, "the settled event put back while the store refuses the delete", failedWith("the store refuses the delete"))
	if info := consumerInfo(t, stream, dispatch); info.AckFloor.Stream >= sent.Sequence {
		t.Fatalf("the event was acknowledged through %d while its open failure stood", info.AckFloor.Stream)
	}
	accept()
	assertAcknowledgedThrough(t, stream, dispatch, sent)
	if failure, found := intakeRecordOf(t, pool, dispatch, sent.Sequence); found {
		t.Errorf("the settled event was acknowledged with its open failure left, which the sweep gives up: %+v", failure)
	}
}

func TestNoIntakeConsumerHearsAGitHubPullRequestNotification(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	js, stream := testJetStream(t)
	openIntake(t, js, pool, consumerSpec(&lockedBuffer{}))
	const subject = "notifications.github.sjawhar.legion.pr.42"
	publish(t, js, subject, envelopeJSON(t, "github-pull-request-opened", "github", `{"action":"opened","number":42}`))
	names := consumerNames(t, stream)
	if len(names) == 0 {
		t.Fatal("the stream holds no consumer after the open, so no consumer was read")
	}
	for _, name := range names {
		consumer, err := stream.Consumer(t.Context(), name)
		if err != nil {
			t.Fatalf("read the consumer %s: %v", name, err)
		}
		info := consumer.CachedInfo()
		for _, filter := range append(slices.Clone(info.Config.FilterSubjects), info.Config.FilterSubject) {
			if filter != "" && filterHears(filter, subject) {
				t.Errorf("the consumer %s filters %s, which hears the GitHub notification %s", name, filter, subject)
			}
		}
		if info.NumPending != 0 || info.NumAckPending != 0 {
			t.Errorf("the consumer %s holds %d pending and %d unacknowledged after the GitHub notification, want none", name, info.NumPending, info.NumAckPending)
		}
	}
}

func filterHears(filter, subject string) bool {
	filters, subjects := strings.Split(filter, "."), strings.Split(subject, ".")
	for i, token := range filters {
		switch {
		case token == ">":
			return len(subjects) > i
		case i >= len(subjects) || token != "*" && token != subjects[i]:
			return false
		}
	}
	return len(filters) == len(subjects)
}

func consumerSpec(logs *lockedBuffer) ConsumerSpec {
	return ConsumerSpec{
		Project:                  "CAPTURE",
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
	got, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", byAgent, nil)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	if issue, ok := got.Fact.(DispatchIssue); !ok || issue.ActorSession != "ses-impl" {
		t.Fatalf("fact = %#v, want the session actor ses-impl", got.Fact)
	}
	human, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", data, nil)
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
	daemon, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", byDaemon, nil)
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
	otherDaemon, err := decodeMessage("notifications.dispatch.issue.CAPTURE-3.issue.updated", "CAPTURE", byOtherDaemon, nil)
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
	elsewhere, err := decodeMessage("notifications.dispatch.issue.OTHER-3.issue.updated", "CAPTURE", ofOther, nil)
	if err != nil {
		t.Fatalf("decode the daemon's write on another project's issue: %v", err)
	}
	if elsewhere.Fact != nil {
		t.Fatalf("fact = %#v, want no fact for an event of another project's issue", elsewhere.Fact)
	}
}
