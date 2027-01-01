package admit

import (
	"bytes"
	"cmp"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testpg"
)

type orderRig struct {
	t         *testing.T
	pool      *pgxpool.Pool
	admission *Admission
	logged    *bytes.Buffer
	revision  int64
	unread    string
}

func newOrderRig(t *testing.T, cap int) *orderRig {
	t.Helper()
	r := &orderRig{t: t, pool: migratedPool(t), logged: &bytes.Buffer{}, revision: 1}
	r.admission = newAdmission(t, cap, slog.New(slog.NewJSONHandler(r.logged, nil)))
	r.admission.UseTaskAdmission(func(ctx context.Context, key string) (dispatch.WorkflowSnapshot, error) {
		if key == r.unread {
			return dispatch.WorkflowSnapshot{}, &dispatch.Error{Status: http.StatusServiceUnavailable}
		}
		recorded, err := store.ReadOnly(ctx, r.pool, "read the status that Dispatch shows", func(ctx context.Context, tx pgx.Tx) (*record.Issue, error) {
			return record.NewStore().Issue(ctx, tx, key)
		})
		if err != nil {
			return dispatch.WorkflowSnapshot{}, err
		}
		return dispatch.WorkflowSnapshot{Issue: key, Project: testProject, Revision: max(2, recorded.LastDispatchSeq), Open: true, Labeled: true,
			Status: recorded.Status, Admission: dispatch.WorkflowAdmission{Eligible: true}}, nil
	}, func(string) {})
	return r
}

func (r *orderRig) apply(ctx context.Context, fact intake.Fact) error {
	return store.TransactAdmission(ctx, r.pool, func(ctx context.Context, tx pgx.Tx) error {
		_, err := r.admission.Apply(ctx, tx, fact)
		return err
	})
}

func (r *orderRig) commit(keys ...string) error {
	r.revision++
	return r.apply(r.t.Context(), intake.RankOrder{Project: testProject, Revision: r.revision, Keys: keys})
}

func (r *orderRig) tick(ctx context.Context) error { return r.apply(ctx, intake.ControllerTick{}) }

func (r *orderRig) known(keys ...string) context.Context {
	return r.admission.ReadTaskAdmission(r.t.Context(), keys)
}

func TestAPassGivesASlotByTheOrderThatItReads(t *testing.T) {
	t.Parallel()
	const holder, second, a, b, c = "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4", "LEGION-5"
	type read struct {
		keys         []string
		frees        string
		fails, hangs bool
	}
	for _, tc := range []struct {
		name  string
		event bool
		holds []string
		limit time.Duration
		reads []read
		given []string
		warns int
	}{
		{name: "a free slot", holds: []string{holder}, reads: []read{{keys: []string{b, a, c}}}, given: []string{holder, b}},
		{name: "no free slot", holds: []string{holder, second}, given: []string{holder, second}},
		{name: "another slot that comes free while the order is read", holds: []string{holder},
			reads: []read{{keys: []string{b, a, c}, frees: holder}, {keys: []string{c, b, a}}}, given: []string{c, b}},
		{name: "a read that fails", holds: []string{holder}, reads: []read{{fails: true, frees: holder}}, given: []string{a, b}, warns: 1},
		{name: "a read past the limit of the pass", holds: []string{holder}, limit: 20 * time.Millisecond,
			reads: []read{{keys: []string{b, a, c}, frees: holder}, {hangs: true}}, given: []string{b, a}, warns: 1},
		{name: "an event that has read the issue", event: true, holds: []string{holder}, given: []string{holder}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOrderRig(t, 2)
			for _, key := range tc.holds {
				seedSlotted(t, r.pool, key, "A")
			}
			for _, key := range []string{a, b, c} {
				seedWaiting(t, r.pool, key, key)
			}
			if err := r.commit(append([]string{a, b, c}, tc.holds...)...); err != nil {
				t.Fatal(err)
			}
			reads := 0
			var deadline time.Time
			r.admission.UseOrderRead(cmp.Or(tc.limit, time.Hour), func(ctx context.Context) error {
				if reads == len(tc.reads) {
					t.Fatalf("the order was read more than %d times", reads)
				}
				next := tc.reads[reads]
				reads++
				if until, bounded := ctx.Deadline(); !bounded || reads > 1 && !until.Equal(deadline) {
					t.Errorf("read %d may take until %v, want one limit for the pass, until %v", reads, until, deadline)
				} else {
					deadline = until
				}
				if next.frees != "" {
					inTx(t, r.pool, func(tx pgx.Tx) {
						if _, err := tx.Exec(t.Context(), `with closed as (update issues set status = 'done', phase = 'done' where key = $1)
							delete from slots where issue = $1`, next.frees); err != nil {
							t.Fatal(err)
						}
					})
				}
				switch {
				case next.fails:
					return errors.New("unavailable")
				case next.hangs:
					<-ctx.Done()
					return ctx.Err()
				}
				return r.commit(append(slices.Clone(next.keys), tc.holds...)...)
			})
			known := r.known(append([]string{a, b, c}, tc.holds...)...)
			before, _, _ := r.admission.OwedPasses()
			var err error
			if tc.event {
				err = r.tick(known)
			} else {
				err = r.admission.GiveByReadOrder(known, r.tick)
			}
			if err != nil {
				t.Fatal(err)
			}
			if got := slottedKeys(t, r.pool); !slices.Equal(got, tc.given) {
				t.Errorf("the slots are at %v, want %v", got, tc.given)
			}
			if reads != len(tc.reads) {
				t.Errorf("the order was read %d times, want %d", reads, len(tc.reads))
			}
			if owed, _, _ := r.admission.OwedPasses(); tc.event && owed == before {
				t.Error("the event left the free slot and owes no pass that gives it")
			}
			if got := loggedAs(t, r.logged, "could not read Dispatch's committed order before a slot was given, so the slot goes by the order the daemon has"); len(got) != tc.warns {
				t.Errorf("warnings about the order = %v, want %d", got, tc.warns)
			}
		})
	}
}

func TestTheSlotThatAnEventFreesGoesByTheOrderOfThePass(t *testing.T) {
	t.Parallel()
	const tree, moved, a, b = "LEGION-1", "LEGION-2", "LEGION-3", "LEGION-4"
	for _, tc := range []struct {
		name  string
		event func(*testing.T, *orderRig) intake.Fact
		order []string
	}{
		{"a worker that starts to wait", func(t *testing.T, r *orderRig) intake.Fact {
			seedStarted(t, r.pool, moved, phase.Implementing, nil)
			worker := putWorkerClaim(t, r.pool, moved, moved, claim.RoleImplementer, 1, supervise.StateIdle)
			run, found, err := record.Run{}, false, error(nil)
			inTx(t, r.pool, func(tx pgx.Tx) { run, found, err = record.NewStore().RunOfClaim(t.Context(), tx, moved, 1, worker) })
			if err != nil || !found {
				t.Fatalf("the run of %s: found %t, %v", worker, found, err)
			}
			return intake.WaitDeclared{Run: run.Ref, Claim: worker, Generation: 1, Session: pnSession(t, r.pool, worker),
				ID: "ci-wait", WaitingOn: ciWait, At: fixedNow, WakeAt: fixedNow.Add(time.Hour), TakenEntry: run.Entry.Entry}
		}, []string{b, a, moved}},
		{"an issue that leaves its tree", func(t *testing.T, r *orderRig) intake.Fact {
			seedWaiting(t, r.pool, tree, tree)
			parent := tree
			putIssue(t, r.pool, record.Issue{Key: b, Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets", Project: testProject, Title: b,
				Tree: tree, Parent: &parent, Phase: phase.Admitted, Generation: 1, Status: "todo", Rank: b, HandedOver: true})
			return intake.TreeLeave{Issue: intake.DispatchIssue{Key: b, ResolvedRepo: "acme/widgets", Seq: 3, Type: "issue.updated", Title: b,
				Status: "todo", Rank: b, HandedOver: true, ParentKnown: true, AncestorsKnown: true}}
		}, []string{b, a, tree}},
		{"a handover", func(t *testing.T, r *orderRig) intake.Fact {
			seedFinishedChildUnderLingeringRoot(t, r.pool, tree, b)
			return intake.Handover{Issue: b, Tree: tree, Generation: 1}
		}, []string{b, a}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			r := newOrderRig(t, 1)
			event := tc.event(t, r)
			seedWaiting(t, r.pool, a, a)
			if _, waits := event.(intake.WaitDeclared); waits {
				seedWaiting(t, r.pool, b, b)
			}
			old := slices.Clone(tc.order)
			old[0], old[1] = old[1], old[0]
			if err := r.commit(old...); err != nil {
				t.Fatal(err)
			}
			r.admission.UseOrderRead(time.Hour, func(context.Context) error { return r.commit(tc.order...) })
			applyUnsettled(t, r.pool, "test", tc.name, event, r.admission.engine, r.admission)
			if err := r.admission.GiveByReadOrder(r.known(tc.order...), func(ctx context.Context) error {
				_, err := intake.ApplyFact(ctx, testpg.ForProject(r.pool), "test", "pass", intake.ControllerTick{}, r.admission.engine, r.admission)
				return err
			}); err != nil {
				t.Fatal(err)
			}
			if got := slottedKeys(t, r.pool); !slices.Equal(got, []string{b}) {
				t.Errorf("after %s the only slot is at %v, want %s, which is first in the order that the pass reads", tc.name, got, b)
			}
		})
	}
}

func TestAPassThatRunsAgainGivesTheSlotAlthoughATickRanMeanwhile(t *testing.T) {
	t.Parallel()
	const waiting = "LEGION-1"
	r := newOrderRig(t, 1)
	now := fixedNow
	r.admission.UseClock(func() time.Time { now = now.Add(time.Second); return now })
	seedWaiting(t, r.pool, waiting, waiting)
	if err := r.commit(waiting); err != nil {
		t.Fatal(err)
	}
	known := r.known(waiting)
	r.admission.UseOrderRead(time.Hour, func(context.Context) error { return r.tick(known) })
	if err := r.tick(known); err != nil {
		t.Fatal(err)
	}
	_, _, last := r.admission.OwedPasses()
	if err := r.admission.GiveByReadOrder(known, func(ctx context.Context) error {
		return r.apply(ctx, intake.OwedPass{Since: last.Began})
	}); err != nil {
		t.Fatal(err)
	}
	if got := slottedKeys(t, r.pool); !slices.Equal(got, []string{waiting}) {
		t.Errorf("the slots are at %v once the pass had the order, want %s", got, waiting)
	}
}

func TestAPassThatCannotGiveALeftSlotPaysNoDebtForIt(t *testing.T) {
	t.Parallel()
	const waiting = "LEGION-1"
	r := newOrderRig(t, 1)
	now := fixedNow
	r.admission.UseClock(func() time.Time { now = now.Add(time.Second); return now })
	r.admission.UseOrderRead(time.Hour, func(context.Context) error { return nil })
	seedWaiting(t, r.pool, waiting, waiting)
	if err := r.commit(waiting); err != nil {
		t.Fatal(err)
	}
	known := r.known(waiting)
	if err := r.tick(known); err != nil {
		t.Fatal(err)
	}
	_, _, left := r.admission.OwedPasses()
	if err := r.tick(t.Context()); err != nil {
		t.Fatal(err)
	}
	if owed, paid, _ := r.admission.OwedPasses(); owed <= paid {
		t.Fatalf("a tick that read no issue left the slot free and paid %d of %d owed passes, want one still owed", paid, owed)
	}
	if err := r.admission.GiveByReadOrder(known, func(ctx context.Context) error {
		return r.apply(ctx, intake.OwedPass{Since: left.Began})
	}); err != nil {
		t.Fatal(err)
	}
	if got := slottedKeys(t, r.pool); !slices.Equal(got, []string{waiting}) {
		t.Errorf("the slots are at %v once the owed pass ran, want %s: the tick that ran since gave it to nobody", got, waiting)
	}
	if owed, paid, _ := r.admission.OwedPasses(); owed != paid {
		t.Errorf("the pass that gave the slot left %d of %d owed passes unpaid", owed-paid, owed)
	}
}

func TestAPassThatRunsAgainCountsAFailedReadOfAnIssueOnce(t *testing.T) {
	t.Parallel()
	const answered, waiting = "LEGION-100", "LEGION-1"
	r := newOrderRig(t, 3)
	r.unread = answered
	awaitingRoot(t, r.pool, record.Awaiting{Ask: "an-ask", Since: seqMark(10),
		AnsweredAt: new(fixedNow), AnsweredBy: record.AnsweredByAsk, AnsweredDetail: "an-ask"})
	seedWaiting(t, r.pool, waiting, waiting)
	if err := r.commit(waiting, answered); err != nil {
		t.Fatal(err)
	}
	retries := &virtualRetries{}
	r.admission.answeredReadAfter = retries.after
	reads := 0
	r.admission.UseOrderRead(time.Hour, func(context.Context) error { reads++; return nil })
	if err := r.admission.GiveByReadOrder(r.known(answered, waiting), r.tick); err != nil {
		t.Fatal(err)
	}
	if got := slottedKeys(t, r.pool); reads != 1 || !slices.Contains(got, waiting) {
		t.Fatalf("after %d reads of the order the slots are at %v, want one read and a slot at %s", reads, got, waiting)
	}
	owed, paid := owedCounts(r.admission)
	if waits, _ := retries.armed(); owed <= paid || len(waits) != 0 {
		t.Errorf("one failed read of %s left owed %d, paid %d and the waits %v, want the next read owed at once", answered, owed, paid, waits)
	}
}
