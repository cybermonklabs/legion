package record

import (
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
)

const (
	withdrawnRoot      = "LEGION-220"
	withdrawnChild     = "LEGION-221"
	withdrawnDocument  = "artifact-220"
	withdrawnArchitect = "legion-legion-220-architect"
)

var withdrawnNow = time.Date(2026, 12, 31, 9, 0, 0, 0, time.UTC)

type withdrawnRig struct {
	t       *testing.T
	tx      pgx.Tx
	records *Postgres
}

func newWithdrawnRig(t *testing.T, tx pgx.Tx, records *Postgres) withdrawnRig {
	t.Helper()
	seedAt(t, tx, issueFixture(withdrawnRoot), phase.Implementing)
	member, parent := issueFixture(withdrawnChild), withdrawnRoot
	member.Tree, member.Parent = withdrawnRoot, &parent
	seedAt(t, tx, member, phase.Implementing)
	return withdrawnRig{t: t, tx: tx, records: records}
}

// approve records a person's approval of version of the document at the moment at, answering ask, as the gate and
// the intake of the approval hold it.
func (r withdrawnRig) approve(version int, seq int64, at time.Time, ask string) {
	r.t.Helper()
	must(r.t, r.records.PutGate(r.t.Context(), r.tx, DesignGate{Issue: withdrawnRoot, Step: DesignStepSpec, ArtifactID: withdrawnDocument,
		LatestVersion: version + 1, ApprovedVersion: new(version), ApprovedMark: EventMark{Seq: seq, At: at}}))
	must(r.t, RecordApprovalAnswer(r.t.Context(), r.tx, withdrawnRoot, withdrawnDocument, version, EventMark{Seq: seq, At: at}, ask, ""))
}

func (r withdrawnRig) keep(version int) KeptApproval {
	r.t.Helper()
	must(r.t, r.records.KeepReadmittedApproval(r.t.Context(), r.tx, withdrawnRoot,
		KeptApproval{Step: DesignStepSpec, Artifact: withdrawnDocument, Approved: version, Latest: version + 1}))
	_, approval, err := r.records.UnclaimedKept(r.t.Context(), r.tx, withdrawnRoot)
	must(r.t, err)
	return approval
}

func (r withdrawnRig) owed() int {
	r.t.Helper()
	approved, _, err := r.records.ReadmittedApproval(r.t.Context(), r.tx, withdrawnRoot)
	must(r.t, err)
	return approved
}

func (r withdrawnRig) withdrawn(approval KeptApproval) bool {
	r.t.Helper()
	got, err := r.records.KeptApprovalWithdrawn(r.t.Context(), r.tx, approval)
	must(r.t, err)
	return got
}

// tell records a read catch-up under key that named approval and was received by session.
func (r withdrawnRig) tell(key, session string, approval KeptApproval) {
	r.t.Helper()
	opened, err := TellTakenBackOfCatchUp(r.t.Context(), r.tx, r.records, withdrawnRoot, key, withdrawnArchitect, session,
		KeptDecisions{KeptApproval: approval}, withdrawnNow)
	must(r.t, err)
	if opened.Approved != 0 {
		r.t.Fatalf("the catch-up under %s told %+v taken back at once, want nothing taken back yet", key, opened)
	}
}

func (r withdrawnRig) takeBack(issue, ask string, documents []string, at time.Time) ApprovalWithdrawal {
	r.t.Helper()
	withdrawal, err := r.records.ForgetWithdrawnApproval(r.t.Context(), r.tx, issue, ask, documents, at, nil)
	must(r.t, err)
	for _, document := range documents {
		must(r.t, TellTakenBack(r.t.Context(), r.tx, r.records, ApprovalTakeBackSubject(document), withdrawnNow))
	}
	return withdrawal
}

// corrections answers the session of each role message queued for the root that says an approval no longer stands.
func (r withdrawnRig) corrections() []string {
	r.t.Helper()
	rows, err := r.tx.Query(r.t.Context(), `select coalesce(payload->>'session', '') from outbox where kind = $1 and issue = $2
		and payload->>'body' like '%approval that your catch-up names no longer stands%' order by id`,
		string(OutboxKindRoleMessage), withdrawnRoot)
	must(r.t, err)
	sessions, err := pgx.CollectRows(rows, pgx.RowTo[string])
	must(r.t, err)
	return sessions
}

func TestATakeBackForgetsOnlyTheKeptApprovalItsAnswerGave(t *testing.T) {
	t.Parallel()
	given := time.Date(2026, 12, 30, 9, 0, 0, 123456000, time.UTC)
	st, records := migratedStore(t), NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		r := newWithdrawnRig(t, tx, records)
		r.approve(3, 7, given, "ask-3")
		kept := r.keep(3)
		want := KeptApproval{Step: DesignStepSpec, Artifact: withdrawnDocument, Approved: 3, Latest: 4, AnswerAt: given, Ask: "ask-3"}
		if kept != want {
			t.Fatalf("the approval kept = %+v, want it to name the answer that gave it, %+v", kept, want)
		}
		for _, miss := range []struct {
			name, issue, ask string
			documents        []string
			at               time.Time
		}{
			{"another document's answer", withdrawnRoot, "ask-3", []string{"artifact-other"}, given},
			{"an answer at another moment", withdrawnRoot, "ask-3", []string{withdrawnDocument}, given.Add(time.Microsecond)},
			{"an answer on another approval request at the same moment", withdrawnRoot, "ask-other", []string{withdrawnDocument}, given},
			{"an answer on an issue the daemon does not record", "LEGION-999", "ask-3", []string{withdrawnDocument}, given},
			{"an answer that names no document", withdrawnRoot, "ask-3", nil, given},
		} {
			withdrawal := r.takeBack(miss.issue, miss.ask, miss.documents, miss.at)
			if withdrawal.Forgotten != (KeptApproval{}) || len(withdrawal.Unmatched) != 0 || r.owed() != 3 || r.withdrawn(kept) {
				t.Fatalf("the take-back of %s did %+v and leaves %d owed (withdrawn %t); want nothing forgotten and version 3 owed",
					miss.name, withdrawal, r.owed(), r.withdrawn(kept))
			}
		}

		withdrawal := r.takeBack(withdrawnChild, "ask-3", []string{"artifact-other", withdrawnDocument}, given.In(time.FixedZone("UTC-5", -5*60*60)))
		if withdrawal.Forgotten != kept || len(withdrawal.Unmatched) != 0 || r.owed() != 0 || !r.withdrawn(kept) {
			t.Fatalf("the take-back of the answer that gave version 3 did %+v and leaves %d owed (withdrawn %t), want %+v forgotten and nothing owed",
				withdrawal, r.owed(), r.withdrawn(kept), kept)
		}
		must(t, records.OweApprovalAgain(t.Context(), tx, withdrawnRoot, kept))
		if r.owed() != 0 {
			t.Fatalf("the approval taken back is owed again at version %d, want nothing owed", r.owed())
		}
		r.keep(3)
		if r.owed() != 0 {
			t.Fatalf("a keep over the gate that still holds the approval taken back owes version %d, want nothing owed", r.owed())
		}
	})
}

// Two answers approve the same version of the document, each kept in turn, and a catch-up tells the architect the
// first. A take-back of the first answer reaches the session that received that catch-up and leaves the second
// approval owed. A take-back of the second instead forgets the second and tells that session nothing.
func TestATakeBackOfTheFirstOfTwoApprovalsOfOneVersionWithdrawsThatApprovalOnly(t *testing.T) {
	t.Parallel()
	first := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	second := first.Add(time.Hour)
	for _, tc := range []struct {
		name        string
		at          time.Time
		ask         string
		toldFirst   bool
		secondStays bool
	}{
		{name: "the first answer", at: first, ask: "ask-first", toldFirst: true, secondStays: true},
		{name: "the second answer", at: second, ask: "ask-second"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, records := migratedStore(t), NewStore()
			inTx(t, st, func(tx pgx.Tx) {
				r := newWithdrawnRig(t, tx, records)
				r.approve(7, 7, first, "ask-first")
				approval1 := r.keep(7)
				r.tell("legion-outbox:1", "ses-first", approval1)
				r.approve(7, 9, second, "ask-second")
				approval2 := r.keep(7)
				if approval1.AnswerAt.Equal(approval2.AnswerAt) || approval2.Ask != "ask-second" {
					t.Fatalf("the two approvals kept are %+v and %+v, want each to name its own answer", approval1, approval2)
				}

				withdrawal := r.takeBack(withdrawnRoot, tc.ask, []string{withdrawnDocument}, tc.at)
				wantTold := []string(nil)
				if tc.toldFirst {
					wantTold = []string{"ses-first"}
				}
				if told := r.corrections(); len(told) != len(wantTold) || len(told) == 1 && told[0] != wantTold[0] {
					t.Errorf("after the take-back of %s the corrections go to %q, want %q", tc.name, told, wantTold)
				}
				if r.withdrawn(approval1) != tc.toldFirst || r.withdrawn(approval2) == tc.secondStays {
					t.Errorf("after the take-back of %s the first approval reads withdrawn %t and the second %t, want %t and %t",
						tc.name, r.withdrawn(approval1), r.withdrawn(approval2), tc.toldFirst, !tc.secondStays)
				}
				wantForgotten, wantOwed := approval2, 0
				if tc.secondStays {
					wantForgotten, wantOwed = KeptApproval{}, 7
				}
				if withdrawal.Forgotten != wantForgotten || len(withdrawal.Unmatched) != 0 || r.owed() != wantOwed {
					t.Errorf("the take-back of %s did %+v and leaves version %d owed, want %+v forgotten and version %d owed",
						tc.name, withdrawal, r.owed(), wantForgotten, wantOwed)
				}
			})
		})
	}
}

// An approval kept before the daemon recorded the answer that gave it names no answer. A take-back matches it only
// where the answer taken back approved its version and no other answer could have given it; otherwise it stays,
// owed, and the take-back answers it as unmatched. A catch-up that told such an approval is treated the same way.
func TestATakeBackMatchesAnApprovalKeptWithoutItsAnswerOnlyWhereNoOtherAnswerCouldHaveGivenIt(t *testing.T) {
	t.Parallel()
	given := time.Date(2026, 12, 30, 9, 0, 0, 0, time.UTC)
	legacy := KeptApproval{Step: DesignStepSpec, Artifact: withdrawnDocument, Approved: 3, Latest: 4}
	for _, tc := range []struct {
		name    string
		before  func(withdrawnRig)
		at      time.Time
		matched bool
	}{
		{name: "the one answer the gate holds for the version", at: given, matched: true,
			before: func(r withdrawnRig) { r.gate(3, given) }},
		{name: "an answer at another moment than the gate holds", at: given.Add(time.Microsecond),
			before: func(r withdrawnRig) { r.gate(3, given) }},
		{name: "one of two answers that approved the version", at: given,
			before: func(r withdrawnRig) {
				r.gate(3, given)
				must(r.t, RecordApprovalAnswer(r.t.Context(), r.tx, withdrawnRoot, withdrawnDocument, 3, EventMark{Seq: 5, At: given.Add(-time.Hour)}, "ask-earlier", ""))
			}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			st, records := migratedStore(t), NewStore()
			inTx(t, st, func(tx pgx.Tx) {
				r := newWithdrawnRig(t, tx, records)
				if kept := r.keep(3); kept != legacy {
					t.Fatalf("the approval kept with no gate = %+v, want %+v, naming no answer", kept, legacy)
				}
				r.tell("legion-outbox:1", "ses-first", legacy)
				tc.before(r)

				withdrawal := r.takeBack(withdrawnRoot, "ask-3", []string{withdrawnDocument}, tc.at)
				if tc.matched {
					if withdrawal.Forgotten != legacy || len(withdrawal.Unmatched) != 0 || r.owed() != 0 || !r.withdrawn(legacy) {
						t.Errorf("the take-back of %s did %+v and leaves version %d owed (withdrawn %t), want %+v forgotten and nothing owed",
							tc.name, withdrawal, r.owed(), r.withdrawn(legacy), legacy)
					}
					if told := r.corrections(); len(told) != 1 || told[0] != "ses-first" {
						t.Errorf("after the take-back of %s the corrections go to %q, want ses-first told", tc.name, told)
					}
					return
				}
				if withdrawal.Forgotten != (KeptApproval{}) || len(withdrawal.Unmatched) != 2 || withdrawal.Unmatched[0] != legacy ||
					withdrawal.Unmatched[1] != legacy || r.owed() != 3 || r.withdrawn(legacy) {
					t.Errorf("the take-back of %s did %+v and leaves version %d owed (withdrawn %t), want nothing forgotten, the kept and the "+
						"told approval unmatched, and version 3 owed", tc.name, withdrawal, r.owed(), r.withdrawn(legacy))
				}
				if told := r.corrections(); len(told) != 0 {
					t.Errorf("after the take-back of %s the corrections go to %q, want none", tc.name, told)
				}
			})
		})
	}
}

// gate records a person's approval of version at the moment at on the root's gate, with no recorded answer, as a
// daemon that did not record answers left it.
func (r withdrawnRig) gate(version int, at time.Time) {
	r.t.Helper()
	must(r.t, r.records.PutGate(r.t.Context(), r.tx, DesignGate{Issue: withdrawnRoot, Step: DesignStepSpec, ArtifactID: withdrawnDocument,
		LatestVersion: version + 1, ApprovedVersion: new(version), ApprovedMark: EventMark{Seq: 7, At: at}}))
}
