package workflow

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/sjawhar/envoy/lockwaittest"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// Durable comparisons include full rows, not only the fields a successful join changes.
func sameReadDurable(t *testing.T, rig *waitRig) map[string][]string {
	t.Helper()
	got := map[string][]string{}
	for table, query := range map[string]string{
		"issues":            `select to_jsonb(t)::text from issues t where key = $1`,
		"defects":           `select to_jsonb(t)::text from defects t where issue = $1 order by id`,
		"close_reads":       `select to_jsonb(t)::text from close_reads t where issue = $1`,
		"production_checks": `select to_jsonb(t)::text from production_checks t where issue = $1 order by opened_at`,
		"outbox":            `select to_jsonb(t)::text from outbox t where issue = $1 order by id`,
		"phases":            `select to_jsonb(t)::text from phases t where issue = $1 order by role, step_task, step_place`,
		"plan_tasks":        `select to_jsonb(t)::text from plan_tasks t where issue = $1 order by generation, task`,
		"step_starts":       `select to_jsonb(t)::text from step_starts t where issue = $1 order by task, kind, place`,
	} {
		got[table] = outboxStrings(t, rig.pool, query, waitRoot)
	}
	return got
}

func sameReadDuplicateEvent(t *testing.T) {
	rig := sameReadRig(t, true)
	before := rig.issue(waitRoot)
	rig.now = rig.now.Add(time.Minute)
	answer := answerOf(waitRoot, nil, failing("c-after", waitRootMerge), failing("c-other", waitRootMerge))
	fact := intake.CloseChecksRead{Issue: waitRoot, Generation: changeGeneration, ReadAt: rig.now, Answer: &answer}
	const id = "same-close-read"
	mustTake(t, "the first delivery", rig.apply(id, fact))
	sameReadReason(t, rig, "c-other", changeGeneration)
	sameReadOpen(t, rig, before)
	state := sameReadDurable(t, rig)
	rig.now = rig.now.Add(time.Minute)
	if result := rig.apply(id, fact); !result.Duplicate || result.Refusal != nil || result.Unspent {
		t.Errorf("the second delivery = %+v, want only Duplicate", result)
	}
	if got := sameReadDurable(t, rig); !reflect.DeepEqual(got, state) {
		t.Errorf("the duplicate changed durable state: got %v, want %v", got, state)
	}
}

// Faults become eligible only after the real write named by after succeeds.
// Write failures are returned after the real write, so the rollback must undo it too.
type sameReadFaultStore struct {
	record.Store
	after, call string
	armed       bool
	fired       bool
	carried     bool
	noticed     bool
	err         error
}

func (s *sameReadFaultStore) fails(call string) bool {
	if s.armed && !s.fired && call == s.call {
		s.fired = true
		return true
	}
	return false
}

func (s *sameReadFaultStore) wrote(call string) {
	if s.after == call {
		s.armed = true
	}
}

func (s *sameReadFaultStore) PutCheckRead(ctx context.Context, tx pgx.Tx, read record.CheckRead) (bool, error) {
	kept, err := s.Store.PutCheckRead(ctx, tx, read)
	if err == nil && kept && read.Issue == waitRoot {
		s.wrote("PutCheckRead")
	}
	return kept, err
}

func (s *sameReadFaultStore) LifecycleIssues(ctx context.Context, tx pgx.Tx, tree string) ([]record.Issue, error) {
	if tree == waitRoot && s.fails("LifecycleIssues") {
		return nil, s.err
	}
	return s.Store.LifecycleIssues(ctx, tx, tree)
}

func (s *sameReadFaultStore) NewestCheckRead(ctx context.Context, tx pgx.Tx, issue string) (*record.CheckRead, error) {
	if issue == waitRoot && s.fails("NewestCheckRead") {
		return nil, s.err
	}
	return s.Store.NewestCheckRead(ctx, tx, issue)
}

func (s *sameReadFaultStore) ProductionChecksOf(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]record.ProductionCheck, error) {
	if issue == waitRoot && s.fails("ProductionChecksOf") {
		return nil, s.err
	}
	return s.Store.ProductionChecksOf(ctx, tx, issue, generation)
}

func (s *sameReadFaultStore) OpenDefects(ctx context.Context, tx pgx.Tx, issue string) ([]record.Defect, error) {
	if issue == waitRoot && s.fails("OpenDefects") {
		return nil, s.err
	}
	return s.Store.OpenDefects(ctx, tx, issue)
}

const sameReadExternalChild = "LEGION-301"

func (s *sameReadFaultStore) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	if key == sameReadExternalChild && s.fails("external_child_Issue") {
		return nil, s.err
	}
	return s.Store.Issue(ctx, tx, key)
}

func (s *sameReadFaultStore) Defects(ctx context.Context, tx pgx.Tx, issue string) ([]record.Defect, error) {
	if issue == waitRoot && s.fails("Defects") {
		return nil, s.err
	}
	return s.Store.Defects(ctx, tx, issue)
}

func (s *sameReadFaultStore) PutDefect(ctx context.Context, tx pgx.Tx, defect record.Defect) (int64, error) {
	id, err := s.Store.PutDefect(ctx, tx, defect)
	if err == nil && defect.Issue == waitRoot {
		s.wrote("PutDefect")
		if s.fails("PutDefect") {
			return 0, s.err
		}
	}
	return id, err
}

func (s *sameReadFaultStore) CarryDefects(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, ids []int64) error {
	if err := s.Store.CarryDefects(ctx, tx, issue, generation, task, ids); err != nil {
		return err
	}
	if issue == waitRoot && len(ids) > 0 {
		s.carried = true
		s.wrote("CarryDefects")
		if s.fails("CarryDefects") {
			return s.err
		}
	}
	return nil
}

func (s *sameReadFaultStore) Enqueue(ctx context.Context, tx pgx.Tx, row record.OutboxRow) error {
	if err := s.Store.Enqueue(ctx, tx, row); err != nil {
		return err
	}
	if row.Issue == waitRoot && row.Kind == record.OutboxKindNotice {
		var notice record.Notice
		if err := json.Unmarshal(row.Payload, &notice); err != nil {
			return err
		}
		if notice.Kind == "next-change" && s.carried {
			s.noticed = true
			s.wrote("join_notice")
			if s.fails("join_notice") {
				return s.err
			}
		}
	}
	return nil
}

func sameReadFault(t *testing.T, after, call string) {
	t.Helper()
	rig := sameReadRig(t, true)
	// This child is outside the root's lifecycle membership, so the read also consults its Issue row.
	seedIssue(t, rig.pool, record.Issue{Key: sameReadExternalChild, Tree: sameReadExternalChild, Project: "LEGION", Repo: waitRepo,
		DefaultBranch: "main", GitHubRepo: waitRepo, Phase: phase.Done, Generation: 1, Status: "done", DispatchStatus: "done", Rank: "V"})
	beforeIssue, original := rig.issue(waitRoot), rig.defectRows(waitRoot)[0]
	notices := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))
	bootBefore(t, rig.pool, rig.engine)
	before := sameReadDurable(t, rig)
	sentinel := errors.New("the store refused " + call + " after " + after)
	fault := &sameReadFaultStore{Store: record.NewStore(), after: after, call: call, err: sentinel}
	rig.engine.store = fault
	rig.now = rig.now.Add(time.Minute)
	answer := answerOf(waitRoot, []dispatch.IssueChild{{Key: sameReadExternalChild, Status: "done"}},
		passing("c-after", waitRootMerge), failing("c-other", waitRootMerge))
	fact := intake.CloseChecksRead{Issue: waitRoot, Generation: changeGeneration, ReadAt: rig.now, Answer: &answer}
	const id = "retry-the-same-close-read"
	_, err := intake.ApplyFact(t.Context(), testpg.ForProject(rig.pool), "api", id, fact, rig.engine, admissionStub{})
	if !errors.Is(err, sentinel) {
		t.Errorf("ApplyFact = %v, want errors.Is the sentinel %v", err, sentinel)
	}
	if !fault.fired {
		t.Errorf("the fault %s after %s was not exercised", call, after)
	}
	if after == "PutDefect" && call != "PutDefect" && (fault.carried || fault.noticed) {
		t.Errorf("the pre-join refresh fault ran after carriage/notice: carried %t, noticed %t", fault.carried, fault.noticed)
	}
	if after == "join_notice" && (!fault.carried || !fault.noticed) {
		t.Errorf("the post-join read fault saw no complete join: carried %t, noticed %t", fault.carried, fault.noticed)
	}
	if got := sameReadDurable(t, rig); !reflect.DeepEqual(got, before) {
		t.Errorf("the failed fact committed partial durable state: got %v, want %v", got, before)
	}
	applied, readErr := intake.Applied(t.Context(), rig.pool, "api", []string{id})
	if readErr != nil {
		t.Fatal(readErr)
	}
	if applied[id] {
		t.Error("the failed fact is marked applied, so the identical event could not retry")
	}
	// Remove the fault, not the event identity or the result, for the successful retry.
	rig.engine.store = record.NewStore()
	result, err := intake.ApplyFact(t.Context(), testpg.ForProject(rig.pool), "api", id, fact, rig.engine, admissionStub{})
	if err != nil {
		t.Fatalf("retry ApplyFact: %v", err)
	}
	mustTake(t, "the same-event retry", result)
	sameReadJoined(t, rig, beforeIssue, original, notices, "c-other")
	applied, err = intake.Applied(t.Context(), rig.pool, "api", []string{id})
	if err != nil || !applied[id] {
		t.Errorf("the successful retry's applied mark = %v, %v; want true", applied[id], err)
	}
	var read *record.CheckRead
	seedRecord(t, rig.pool, func(tx pgx.Tx) error {
		var err error
		read, err = record.NewStore().NewestCheckRead(t.Context(), tx, waitRoot)
		return err
	})
	if read == nil || read.Generation != changeGeneration || !read.ReadAt.Equal(fact.ReadAt) || read.Failure != "" {
		t.Errorf("the retried read = %+v, want this event's read at %s", read, fact.ReadAt)
	}
	factLeft(t, rig.pool)
}

func sameReadInitialErrors(t *testing.T) {
	for _, tc := range []struct{ after, call string }{
		{"PutCheckRead", "NewestCheckRead"},
		{"PutCheckRead", "Defects"},
		{"PutDefect", "PutDefect"},
	} {
		t.Run(tc.call, func(t *testing.T) { sameReadFault(t, tc.after, tc.call) })
	}
}

func sameReadRefreshErrors(t *testing.T) {
	for _, call := range []string{"LifecycleIssues", "NewestCheckRead", "ProductionChecksOf", "OpenDefects", "external_child_Issue"} {
		t.Run(call, func(t *testing.T) { sameReadFault(t, "PutDefect", call) })
	}
}

func sameReadJoinErrors(t *testing.T) {
	for _, tc := range []struct{ after, call string }{
		{"CarryDefects", "CarryDefects"},
		{"CarryDefects", "join_notice"},
	} {
		t.Run(tc.call, func(t *testing.T) { sameReadFault(t, tc.after, tc.call) })
	}
}

func sameReadPostJoinError(t *testing.T) {
	sameReadFault(t, "join_notice", "OpenDefects")
}

// The first fact waits before COMMIT, while the second queues on intake's real fact lock.
type sameReadCommitGate struct {
	reached chan struct{}
	release chan struct{}
}

func (g sameReadCommitGate) Apply(ctx context.Context, _ pgx.Tx, _ intake.Fact) (intake.Result, error) {
	close(g.reached)
	select {
	case <-g.release:
		return intake.Result{}, nil
	case <-ctx.Done():
		return intake.Result{}, ctx.Err()
	}
}

func sameReadCompetingEvent(t *testing.T) {
	rig := sameReadRig(t, true)
	before, original := rig.issue(waitRoot), rig.defectRows(waitRoot)[0]
	notices := len(noticesOfKind(t, rig.pool, waitRoot, "next-change"))
	bootBefore(t, rig.pool, rig.engine)
	rig.now = rig.now.Add(time.Minute)
	answer := answerOf(waitRoot, nil, failing("c-after", waitRootMerge), failing("c-other", waitRootMerge))
	fact := intake.CloseChecksRead{Issue: waitRoot, Generation: changeGeneration, ReadAt: rig.now, Answer: &answer}
	const id = "competing-close-read"
	gate := sameReadCommitGate{reached: make(chan struct{}), release: make(chan struct{})}
	var once sync.Once
	release := func() { once.Do(func() { close(gate.release) }) }
	type outcome struct {
		result intake.Result
		err    error
	}
	first, second := make(chan outcome, 1), make(chan outcome, 1)
	// Dedicated fact connections leave the observation pool free even with pool_max_conns=1.
	connect := func() (*pgxpool.Pool, uint32) {
		cfg := rig.pool.Config().Copy()
		cfg.MaxConns, cfg.MinConns, cfg.MinIdleConns = 1, 0, 0
		pool, err := pgxpool.NewWithConfig(t.Context(), cfg)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(pool.Close)
		var pid uint32
		if err := pool.QueryRow(t.Context(), "select pg_backend_pid()").Scan(&pid); err != nil {
			t.Fatal(err)
		}
		return pool, pid
	}
	firstConn, _ := connect()
	secondConn, pid := connect()
	ctx, cancel := context.WithCancel(t.Context())
	firstFinished, secondStarted, secondFinished := false, false, false
	defer func() {
		cancel()
		release()
		if !firstFinished {
			testwait.Receive(t, "the first read to stop during cleanup", first)
		}
		if secondStarted && !secondFinished {
			testwait.Receive(t, "the competing read to stop during cleanup", second)
		}
	}()
	go func() {
		result, err := intake.ApplyFact(ctx, testpg.ForProject(firstConn), "api", id, fact, rig.engine, gate, admissionStub{})
		first <- outcome{result, err}
	}()
	testwait.Eventually(t, "the first read to reach its commit barrier", func() bool {
		select {
		case <-gate.reached:
			return true
		case got := <-first:
			firstFinished = true
			t.Fatalf("the first read answered before its commit barrier: %+v, %v", got.result, got.err)
		default:
		}
		return false
	})
	secondStarted = true
	go func() {
		result, err := intake.ApplyFact(ctx, testpg.ForProject(secondConn), "api", id, fact, rig.engine, admissionStub{})
		second <- outcome{result, err}
	}()
	testwait.Eventually(t, "the second delivery's own backend to queue on the first fact", func() bool {
		var waiting bool
		if err := rig.pool.QueryRow(t.Context(), `select exists(select 1 from pg_stat_activity where pid = $1 and `+
			lockwaittest.WaitingOn("advisory")+`)`, pid).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		return waiting
	})
	release()
	one := testwait.Receive(t, "the first read to commit", first)
	firstFinished = true
	two := testwait.Receive(t, "the competing delivery to answer", second)
	secondFinished = true
	if one.err != nil || two.err != nil {
		t.Fatalf("competing ApplyFact errors = %v / %v, want neither", one.err, two.err)
	}
	mustTake(t, "the first read application", one.result)
	if !two.result.Duplicate || two.result.Refusal != nil || two.result.Unspent {
		t.Errorf("the serialized second delivery = %+v, want only Duplicate", two.result)
	}
	sameReadJoined(t, rig, before, original, notices, "c-other")
	factLeft(t, rig.pool)
}
