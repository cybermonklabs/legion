package admit

import (
	"context"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/treelock"
)

// recoverCaller is the transaction a caller opens around Admission.Recover.
type recoverCaller struct {
	name string
	run  func(ctx context.Context, pool *pgxpool.Pool, write func(context.Context, pgx.Tx) error) error
}

// The daemon's reconcile of current task admission (reconcileTaskAdmission) runs Recover
// in store.TransactAdmission: the admission lock, and not the tree barrier. The workflow
// engine reads an issue under the barrier and writes the whole row back. So a barrier
// write that answers the wait after Recover's read must not be lost: Recover locks the
// row before it reads it, and the barrier write then reads the row Recover committed.
var recoverCallers = []recoverCaller{{
	name: "in store.TransactAdmission",
	run: func(ctx context.Context, pool *pgxpool.Pool, write func(context.Context, pgx.Tx) error) error {
		return store.TransactAdmission(ctx, pool, write)
	},
}}

type recoverReadHook struct {
	record.Store
	key   string
	armed atomic.Bool
	once  sync.Once
	after func()
}

func (s *recoverReadHook) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	issue, err := s.Store.Issue(ctx, tx, key)
	if err == nil && key == s.key && s.armed.Load() {
		s.once.Do(s.after)
	}
	return issue, err
}

// answerUnderTheBarrier is a barrier writer as the workflow engine writes: it reads the
// issue (record.Postgres.Issue), then writes the whole row back with the wait answered.
func answerUnderTheBarrier(ctx context.Context, pool *pgxpool.Pool, key string, read chan<- string) error {
	return store.TransactScoped(ctx, testpg.ForProject(pool), "the test's barrier write", treelock.Exclusive(),
		func(ctx context.Context, tx pgx.Tx) error {
			current, err := record.NewStore().Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			if current == nil || current.Awaiting == nil {
				return fmt.Errorf("%s has no wait to answer", key)
			}
			read <- current.Title
			answered := *current
			waiting := *current.Awaiting
			waiting.AnsweredAt, waiting.AnsweredBy, waiting.AnsweredDetail = new(fixedNow), record.AnsweredByAsk, waiting.Ask
			answered.Awaiting = &waiting
			return seedPut(ctx, tx, record.NewStore(), answered)
		})
}

func TestRecoverKeepsABarrierWriteCommittedAfterItsRead(t *testing.T) {
	for _, caller := range recoverCallers {
		for _, tc := range []struct {
			name     string
			injected bool
		}{
			{name: "control: no barrier write"},
			{name: "injected: a barrier write answers the wait after Recover's read", injected: true},
		} {
			t.Run(caller.name+"/"+tc.name, func(t *testing.T) {
				const root = "LEGION-100"
				pool := migratedPool(t)
				awaitingRoot(t, pool, record.Awaiting{Ask: "ask-old", Since: seqMark(10)})
				seedNoRankRoute(t, pool)
				admission := quiet(t, 2)
				before := issue(t, pool, root)
				titles := make(chan string, 1)
				done := make(chan error, 1)
				finished, read := false, false
				var injectedErr error
				hook := &recoverReadHook{Store: admission.store, key: root}
				hook.after = func() {
					read = true
					if !tc.injected {
						return
					}
					go func() { done <- answerUnderTheBarrier(t.Context(), pool, root, titles) }()
					select {
					case injectedErr = <-done:
						finished = true
					case <-time.After(3 * time.Second):
						t.Log("the barrier write waits behind Recover's transaction")
					}
				}
				admission.store = hook
				summary := intake.DispatchIssue{
					Key: root, Title: "renamed", Status: before.Status, HandedOver: true,
					Rank: before.Rank, Seq: before.LastDispatchSeq + 1,
				}
				attempts := 0
				if err := caller.run(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
					attempts++
					hook.armed.Store(true)
					_, err := admission.Recover(ctx, tx, []intake.DispatchIssue{summary}, 0, intake.DispatchConsumerPosition{})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				if !read {
					t.Fatal("Recover did not read the stored issue")
				}
				if tc.injected {
					if !finished {
						select {
						case injectedErr = <-done:
						case <-time.After(30 * time.Second):
							t.Fatal("the barrier write did not finish once Recover committed")
						}
					}
					if injectedErr != nil {
						t.Fatalf("the barrier write: %v", injectedErr)
					}
					t.Logf("the barrier write read the title %q", <-titles)
				}
				got := issue(t, pool, root)
				t.Logf("Recover ran %d time(s); the row ends in phase %s with awaiting %+v", attempts, got.Phase, got.Awaiting)
				if got.Title != "renamed" {
					t.Errorf("the listing's title is lost: title=%q", got.Title)
				}
				// Recover may act on the answer once it reads it (the wait then ends), but it
				// must not write back its copy of the wait from before the answer.
				if tc.injected && got.Awaiting != nil && !got.Answered() {
					t.Errorf("the barrier write's answer is lost: awaiting=%+v", got.Awaiting)
				}
			})
		}
	}
}
