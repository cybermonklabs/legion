package admit

import (
	"context"
	"fmt"
	"net/http"
	"reflect"
	"sync"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/dispatch"
	"github.com/cybermonklabs/legion/packages/daemon/internal/intake"
	"github.com/cybermonklabs/legion/packages/daemon/internal/platform/pg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testwait"
)

func TestConcurrentFactsKeepAdmissionPassStateSeparate(t *testing.T) {
	t.Parallel()
	pool := migratedPool(t)
	counted := testpg.ForProject(pool)
	seedNoRankRoute(t, pool)
	admission := newAdmission(t, 2, nil)
	timer := timed(admission)
	ctx := context.Background()
	var wg sync.WaitGroup
	errs := make(chan error, 3)
	for _, worker := range []struct {
		name string
		n    int
		fact intake.Fact
	}{
		{"tick", 20, intake.ControllerTick{}},
		{"deadline", 20, intake.SignalDeadline{}},
		{"linger", 20, intake.LingerDeadline{}},
	} {
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer func() {
				if value := recover(); value != nil {
					errs <- fmt.Errorf("%s panicked: %v", worker.name, value)
				}
			}()
			for range worker.n {
				err := store.Transact(pg.InClass(ctx, pg.ClassFacts), counted, func(ctx context.Context, tx pgx.Tx) error {
					_, err := admission.Apply(ctx, tx, worker.fact)
					return err
				})
				if err != nil {
					errs <- fmt.Errorf("%s apply: %w", worker.name, err)
					return
				}
			}
		}()
	}
	testwait.Returns(t, "the three workers' transactions to end", wg.Wait)
	close(errs)
	for err := range errs {
		t.Error(err)
	}
	_, reports := timer.told()
	got := make(map[string]int)
	for _, report := range reports {
		got[report.Fact]++
	}
	want := map[string]int{"intake.ControllerTick": 20, "intake.SignalDeadline": 20}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("committed pass reports = %v, want %v", got, want)
	}
	t.Run("the issue records a different wait during an admission pass", testAdmissionDoesNotResumeASupersededPersonWait)
	t.Run("Dispatch can park the root before the local issue notification arrives", testAdmissionHonorsCurrentWaitEligibility)
}

type admissionReadBarrier struct {
	record.Store
	once      sync.Once
	afterRead func()
}

func (s *admissionReadBarrier) LiveIssues(ctx context.Context, tx pgx.Tx, project string) ([]record.Issue, error) {
	issues, err := s.Store.LiveIssues(ctx, tx, project)
	if err == nil {
		s.once.Do(s.afterRead)
	}
	return issues, err
}

func testAdmissionDoesNotResumeASupersededPersonWait(t *testing.T) {
	for _, tc := range []struct {
		name        string
		replacement bool
	}{
		{name: "the answered wait is current"},
		{name: "a new wait commits between the read and the lock", replacement: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root = "LEGION-100"
			pool := migratedPool(t)
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-old", Since: seqMark(10),
				AnsweredAt: new(fixedNow), AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-old"})
			held := slots(t, pool)
			seedNoRankRoute(t, pool)
			admission := quiet(t, 2)
			replacement := issue(t, pool, root)
			replacement.Awaiting = &record.Awaiting{Ask: "ask-current", Since: seqMark(12)}
			read := false
			admission.store = &admissionReadBarrier{Store: admission.store, afterRead: func() {
				read = true
				if tc.replacement {
					putIssue(t, pool, replacement)
				}
			}}
			if err := store.TransactAdmission(t.Context(), pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !read {
				t.Fatal("the pass did not reach the issue read before the row lock")
			}
			assertSlots(t, pool, held)
			got := issue(t, pool, root)
			if tc.replacement {
				if !got.AwaitingPerson() || got.Answered() || got.Awaiting.Ask != "ask-current" {
					t.Fatalf("the old answer cleared the current wait: %+v", got)
				}
				if starts := architectStarts(t, pool, root); starts != 0 {
					t.Fatalf("the obsolete answer queued %d architect starts, want none", starts)
				}
			} else {
				assertResumed(t, pool, "ask-old")
				if starts := architectStarts(t, pool, root); starts != 1 {
					t.Fatalf("the current answer queued %d architect starts, want one", starts)
				}
			}
		})
	}
}

func testAdmissionHonorsCurrentWaitEligibility(t *testing.T) {
	for _, tc := range []struct {
		name, status string
		revision     int64
		eligible     bool
		blocked      bool
		slotless     bool
		unlabeled    bool
		err          error
		retry        bool
		starts       int
	}{
		{name: "the current Dispatch read confirms eligibility", status: "in_progress", revision: 11, eligible: true, starts: 1},
		{name: "the active root answers in its held slot despite an issue blocker", status: "in_progress", revision: 12, blocked: true, starts: 1},
		{name: "the blocked root cannot take a new slot", status: "in_progress", revision: 12, blocked: true, slotless: true},
		{name: "Dispatch removed the Legion label", status: "in_progress", revision: 12, unlabeled: true},
		{name: "the current Dispatch read shows a park", status: "backlog", revision: 12},
		{name: "Dispatch requeued the blocked root before lifecycle reconciliation", status: "todo", revision: 13, blocked: true},
		{name: "Dispatch requeued a root eligible for new admission before lifecycle reconciliation", status: "todo", revision: 13, eligible: true},
		{name: "a slotless root eligible for fresh admission cannot use the old answer", status: "todo", revision: 13, eligible: true, slotless: true},
		{name: "the eligible Dispatch read is older than the local record", status: "in_progress", revision: 9, eligible: true, retry: true},
		{name: "Dispatch could not serve the read yet", err: &dispatch.Error{Status: http.StatusServiceUnavailable}, retry: true},
		{name: "older Dispatch has no workflow route", err: &dispatch.Error{Status: http.StatusNotFound, Code: "NO_ROUTE"}, starts: 1},
		{name: "current Dispatch no longer has the issue", err: &dispatch.Error{Status: http.StatusNotFound, Code: "ISSUE_NOT_FOUND"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			const root = "LEGION-100"
			const blocker = "LEGION-777"
			pool := migratedPool(t)
			awaitingRoot(t, pool, record.Awaiting{Ask: "ask-before-park", Since: seqMark(10),
				AnsweredAt: new(fixedNow), AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "ask-before-park"})
			stored := issue(t, pool, root)
			stored.LastDispatchSeq = 10
			putIssue(t, pool, stored)
			if tc.slotless {
				if _, err := pool.Exec(t.Context(), `delete from slots where issue = $1`, root); err != nil {
					t.Fatal(err)
				}
			}
			if tc.blocked {
				seedMirror(t, pool, root, "in_progress", blocker)
				seedMirror(t, pool, blocker, "in_progress")
			}
			held := slots(t, pool)
			seedNoRankRoute(t, pool)
			admission := quiet(t, 2)
			var reads []string
			admission.UseTaskAdmission(func(_ context.Context, key string) (dispatch.WorkflowSnapshot, error) {
				reads = append(reads, key)
				facts := dispatch.WorkflowAdmission{Eligible: tc.eligible}
				if tc.blocked {
					facts.BlockedBy = []string{blocker}
				}
				return dispatch.WorkflowSnapshot{Issue: root, Project: testProject, Status: tc.status,
					Revision: tc.revision, Open: true, Labeled: !tc.unlabeled, Admission: facts}, tc.err
			}, func(string) {})
			ctx := admission.ReadTaskAdmission(t.Context(), []string{root})
			if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
				_, err := admission.Apply(ctx, tx, intake.ControllerTick{})
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(reads, []string{root}) {
				t.Fatalf("the pass used Dispatch reads %v, want the preloaded snapshot alone", reads)
			}
			if got := architectStarts(t, pool, root); got != tc.starts {
				t.Fatalf("the pass queued %d architect starts with Dispatch at %s revision %d, want %d", got, tc.status, tc.revision, tc.starts)
			}
			if tc.starts == 0 {
				if got := issue(t, pool, root); !got.Answered() || got.Awaiting.Ask != "ask-before-park" {
					t.Fatalf("the pass consumed the retained answer without a current eligible read: %+v", got)
				}
			} else {
				assertResumed(t, pool, "ask-before-park")
			}
			owed, paid, last := admission.OwedPasses()
			if tc.retry {
				if owed <= paid {
					t.Fatal("the incomplete Dispatch read left no admission pass owed")
				}
				tc.revision, tc.eligible, tc.status, tc.err = 12, true, "in_progress", nil
				ctx = admission.ReadTaskAdmission(t.Context(), []string{root})
				if err := store.TransactAdmission(ctx, pool, func(ctx context.Context, tx pgx.Tx) error {
					_, err := admission.Apply(ctx, tx, intake.OwedPass{Since: last.Began})
					return err
				}); err != nil {
					t.Fatal(err)
				}
				assertResumed(t, pool, "ask-before-park")
				if got := architectStarts(t, pool, root); got != 1 {
					t.Fatalf("the fresh Dispatch read queued %d architect starts, want one", got)
				}
			} else if owed != paid {
				t.Fatalf("the current Dispatch answer left %d passes owed with %d paid", owed, paid)
			}
			assertSlots(t, pool, held)
		})
	}
}
