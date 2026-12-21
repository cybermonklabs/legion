package workflow

import (
	"fmt"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// C reviews A and B and implements nothing. Its reviewer completed with its verdict fail, its report
// naming A and B failed. Then C's own pull request merged, so the report alone decides C's step
// (githubDecides), and the base holds A's passed head: A's work is on main, B's is not. A
// maintainer's comment settles the round. The fail names work off main, so it returns that work,
// and only that: no return can take back work already on main, which records its defect instead
// (the workflow core's returnAttested and revocable, core/workflow/attest.go:1042-1058, and
// recordMergedDefects). So one defect of the issue is recorded, for A; A is not started again; and
// B goes back to its implementer once. The control keeps A off main too: both go back, and nothing
// is recorded.
//
// The fault it catches is the return of a mixed fail's every failed input whatever holds its work
// (returnAttested reading only the input's state), which starts work on main again.
func TestAMixedFailReturnsOnlyTheInputsOffMain(t *testing.T) {
	t.Parallel()
	for _, aOnMain := range []bool{true, false} {
		name := "a on main, b off main"
		if !aOnMain {
			name = "control: a and b off main"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := attesterReport{verdict: "fail", failed: []string{"a", "b"}, ownMerged: true}
			if aOnMain {
				r.onMain = []string{"a"}
			}
			f, pr := attesterReported(t, r, "a", "b")
			before := tasksOf(t, f.pool, f.engine, f.issue.Key)
			run := taskRoleRun(t, f.pool, f.engine, f.issue.Key, "c", claim.RoleReviewer)
			mustTake(t, "a maintainer's comment", applyFactsRaw(t, f.pool, f.engine)("note", aNoteOn(pr)))
			after := tasksOf(t, f.pool, f.engine, f.issue.Key)
			returned := func(id string) bool {
				return after[id].State == record.TaskRunning && after[id].Counts.Pass == before[id].Counts.Pass+1
			}
			if !returned("b") {
				t.Fatalf("B after the comment = state %s, pass %d (was %d); want it back with its implementer once: its work is off main",
					after["b"].State, after["b"].Counts.Pass, before["b"].Counts.Pass)
			}
			if !aOnMain {
				if !returned("a") {
					t.Fatalf("with A off main, A after the comment = state %s, pass %d (was %d); want it back with its implementer once",
						after["a"].State, after["a"].Counts.Pass, before["a"].Counts.Pass)
				}
				wantDefects(t, f.pool, f.issue.Key)
				return
			}
			if a := after["a"]; a.State != before["a"].State || a.Place != before["a"].Place || a.Counts.Pass != before["a"].Counts.Pass {
				t.Fatalf("with A on main, A after the comment = state %s, place %+v, pass %d; want it as it was (state %s, place %+v, pass %d): "+
					"no return can take back work on main", a.State, a.Place, a.Counts.Pass, before["a"].State, before["a"].Place, before["a"].Counts.Pass)
			}
			source := "record c-review"
			if run.Entry.Entry == 0 {
				source += ", no run of the step was open"
			}
			wantDefects(t, f.pool, f.issue.Key, mergedDefect{kind: record.DefectKindDefect, role: claim.RoleReviewer, head: headOne,
				text: fmt.Sprintf("Step 1 (reviewer) of task c of %s failed task a, whose work is already on main, so no return can take it back. Its report (%s): a breaks",
					f.issue.Key, source)})
			// The return keeps the answer that it was made on the fail of the input it sends back, and
			// on the other the answer that its fail returned nothing: A's work is on main, which no
			// return takes back (record.Attestation.ReturnedFor, record.Receipt).
			want := map[string]string{"a": receiptOf(t, f, "a", "c", false), "b": receiptOf(t, f, "b", "c", true)}
			if got := receiptsOf(t, f, "c"); !reflect.DeepEqual(got, want) {
				t.Fatalf("the receipts C's fails keep = %v, want %v: a return made on B's fail and none on A's", got, want)
			}
		})
	}
}

// receiptsOf is the receipt each fail of attester on f's issue keeps
// (record.Attestation.ReturnedFor), by the input it fails.
func receiptsOf(t *testing.T, f *attestationFixture, attester string) map[string]string {
	t.Helper()
	receipts := map[string]string{}
	for _, a := range evidenceOn(t, f) {
		if a.Attester == attester && a.Verdict == "fail" {
			receipts[a.Task] = a.ReturnedFor
		}
	}
	return receipts
}

// receiptOf is the receipt the fail of input by attester keeps where its return was made or not:
// that fail's entry and join attempt as the record holds them, the answer, and the input's count of
// returns as it stands now (record.Receipt), which is the count a receipt of this release answers.
func receiptOf(t *testing.T, f *attestationFixture, input, attester string, returned bool) string {
	t.Helper()
	for _, a := range evidenceOn(t, f) {
		if a.Task == input && a.Attester == attester {
			return record.Receipt(a.Entry, a.Attempt, returned, tasksOf(t, f.pool, f.engine, f.issue.Key)[input].Counts.Pass)
		}
	}
	t.Fatalf("%s holds no evidence of %s by %s", f.issue.Key, input, attester)
	return ""
}

// evidenceOn is every attestation of f's issue.
func evidenceOn(t *testing.T, f *attestationFixture) []record.Attestation {
	t.Helper()
	var evidence []record.Attestation
	seedRecord(t, f.pool, func(tx pgx.Tx) error {
		var err error
		evidence, err = f.engine.store.Attestations(t.Context(), tx, f.issue.Key, f.issue.Generation)
		return err
	})
	return evidence
}
