package record

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/store"
)

func TestDesignOpeningPublishesTheWholeTreeOrRollsBack(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	records := NewStore()
	now := time.Now().UTC()
	seed := func(key, member string) Issue {
		t.Helper()
		root := issueFixture(key)
		root.Parent = nil
		root.Status, root.DispatchStatus = "in_progress", "in_progress"
		child := root
		child.Key, child.Parent, child.Rank = member, &key, member
		inTx(t, st, func(tx pgx.Tx) {
			must(t, records.PutStanding(ctx, tx, root, PhaseCopy{Phase: phase.Admitted}))
			must(t, records.PutStanding(ctx, tx, child, PhaseCopy{Phase: phase.Admitted}))
		})
		return root
	}
	var mark bool
	counts := func(root, member string) (rootRows, memberRows int, bothOpen bool) {
		t.Helper()
		inTx(t, st, func(tx pgx.Tx) {
			opened, err := records.DesignOpenings(ctx, tx, []string{root, member})
			must(t, err)
			if opened[member] {
				t.Fatal("the member acquired its own opening instead of inheriting the root verdict")
			}
			mark = opened[root]
		})
		_, a, rootRows := gatePublication(t, st, root)
		_, b, memberRows := gatePublication(t, st, member)
		return rootRows, memberRows, a.Open != nil && *a.Open && b.Open != nil && *b.Open
	}
	const bareRoot, bareMember = "LEGION-851", "LEGION-852"
	bare := seed(bareRoot, bareMember)
	inTx(t, st, func(tx pgx.Tx) {
		changed, err := records.MarkDesignOpen(ctx, tx, bare)
		must(t, err)
		if !changed {
			t.Fatal("control did not record an opening")
		}
	})
	if rootRows, memberRows, bothOpen := counts(bareRoot, bareMember); !mark || rootRows != 0 || memberRows != 0 || bothOpen {
		t.Fatalf("mark-only control: mark=%t root=%d member=%d both open=%t", mark, rootRows, memberRows, bothOpen)
	}

	const rootKey, memberKey = "LEGION-861", "LEGION-862"
	root := seed(rootKey, memberKey)
	refused := errors.New("member publication failed")
	fault := failMemberOpening{Store: records, member: memberKey, err: refused}
	if err := store.Transact(ctx, st.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		return PublishChangedGates(ctx, fault, tx, root, now)
	}); !errors.Is(err, refused) {
		t.Fatalf("the failing member did not abort the transaction: %v", err)
	}
	if rootRows, memberRows, bothOpen := counts(rootKey, memberKey); mark || rootRows != 0 || memberRows != 0 || bothOpen {
		t.Fatalf("aborted opening: mark=%t root=%d member=%d both open=%t", mark, rootRows, memberRows, bothOpen)
	}

	inTx(t, st, func(tx pgx.Tx) {
		must(t, PublishChangedGates(ctx, records, tx, root, now))
	})
	if rootRows, memberRows, bothOpen := counts(rootKey, memberKey); !mark || rootRows != 1 || memberRows != 1 || !bothOpen {
		t.Fatalf("committed opening: mark=%t root=%d member=%d both open=%t", mark, rootRows, memberRows, bothOpen)
	}

	const later = "LEGION-863"
	inTx(t, st, func(tx pgx.Tx) {
		child := issueFixture(later)
		child.Tree, child.Parent, child.DispatchStatus = root.Key, &root.Key, "todo"
		must(t, records.PutStanding(ctx, tx, child, PhaseCopy{Phase: phase.Admitted}))
		must(t, QueueGatePublication(ctx, records, tx, child, now))
	})
	if _, payload, rows := gatePublication(t, st, later); rows != 1 || payload.Open == nil || !*payload.Open {
		t.Fatalf("later member published %v from %d rows, want its already-open root", payload.Open, rows)
	}
}

func TestDesignApprovalSupersedesOnlyTheCitedReview(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	const issue, document = "LEGION-851", "spec-851"
	earlier, later := time.Unix(10, 0).UTC(), time.Unix(20, 0).UTC()
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(issue), phase.Admitted)
		check := func(doc string, step DesignStep, version int, mark EventMark, want int) {
			t.Helper()
			got, err := records.SupersedingDesignApproval(ctx, tx, issue, doc, step, version, mark)
			if err != nil || got != want {
				t.Fatalf("approval superseding %s %s v%d at %+v = %d, %v; want %d", doc, step, version, mark, got, err, want)
			}
		}
		recordApproval := func(mark EventMark, fresh bool) {
			t.Helper()
			got, err := records.RecordDesignApproval(ctx, tx, issue, document, DesignStepSpec, 4, mark)
			if err != nil || got != fresh {
				t.Fatalf("record approval at %+v = fresh %t, %v; want %t", mark, got, err, fresh)
			}
		}
		review := EventMark{Seq: 5, At: later}
		recordApproval(EventMark{}, true)
		check(document, DesignStepSpec, 4, review, 0)
		recordApproval(EventMark{Seq: 4, At: later}, false)
		check(document, DesignStepSpec, 4, review, 0)
		recordApproval(EventMark{Seq: 6, At: earlier}, false)
		recordApproval(EventMark{Seq: 4, At: later}, false)
		check(document, DesignStepSpec, 4, review, 4)
		check(document, DesignStepSpec, 4, EventMark{Seq: 6}, 4)
		check(document, DesignStepSpec, 4, EventMark{At: later}, 0)
		check(document, DesignStepSpec, 4, EventMark{At: earlier}, 4)
		check(document, DesignStepSpec, 3, EventMark{}, 4)
		check(document, DesignStepCriteria, 3, review, 0)
		check("other-spec", DesignStepSpec, 3, review, 0)
		check("", DesignStepSpec, 3, review, 0)
		check(document, DesignStepSpec, 0, review, 0)
		must(t, records.PutGate(ctx, tx, DesignGate{Issue: issue, Step: DesignStepSpec, ArtifactID: document,
			LatestVersion: 4, ApprovedVersion: new(4), ApprovedMark: EventMark{Seq: 5, At: later}}))
		_, err := ImportLegacyDesignApprovals(ctx, tx, issueFixture(issue).Project)
		must(t, err)
		check(document, DesignStepSpec, 4, EventMark{Seq: 6}, 4)
	})
}

func TestDesignApprovalEventMarkTakesPrecedenceOverSnapshotsOfTheSameVersion(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st, records := migratedStore(t), NewStore()
	const issue = "LEGION-851"
	snapshotAt := time.Unix(20, 0).UTC()
	inTx(t, st, func(tx pgx.Tx) {
		seedAt(t, tx, issueFixture(issue), phase.Admitted)
		for _, tc := range []struct {
			document string
			eventAt  time.Time
		}{
			{"equal-time", snapshotAt},
			{"older-event-time", time.Unix(10, 0).UTC()},
		} {
			t.Run(tc.document, func(t *testing.T) {
				recordApproval := func(mark EventMark, fresh bool) {
					t.Helper()
					got, err := records.RecordDesignApproval(ctx, tx, issue, tc.document, DesignStepSpec, 4, mark)
					if err != nil || got != fresh {
						t.Fatalf("record approval at %+v = fresh %t, %v; want %t", mark, got, err, fresh)
					}
				}
				requireMark := func(want EventMark) {
					t.Helper()
					var got EventMark
					err := tx.QueryRow(ctx, `select approval_seq, approval_at from design_approvals
						where issue = $1 and document = $2 and version = 4`, issue, tc.document).Scan(&got.Seq, &got.At)
					if err != nil || got.Seq != want.Seq || !got.At.Equal(want.At) {
						t.Fatalf("stored approval mark = %+v, %v; want %+v", got, err, want)
					}
				}
				snapshot := EventMark{At: snapshotAt}
				recordApproval(snapshot, true)
				requireMark(snapshot)
				event := EventMark{Seq: 5, At: tc.eventAt}
				recordApproval(event, false)
				requireMark(event)
				recordApproval(EventMark{At: snapshotAt.Add(time.Second)}, false)
				requireMark(event)
			})
		}
	})
}

type failMemberOpening struct {
	Store
	member string
	err    error
}

func (s failMemberOpening) EnqueueDesignGates(ctx context.Context, tx pgx.Tx, publication DesignGatesPublish, at time.Time) error {
	if publication.Issue == s.member {
		return s.err
	}
	return s.Store.EnqueueDesignGates(ctx, tx, publication, at)
}
