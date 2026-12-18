package daemon

import (
	"bytes"
	"testing"
	"time"

	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/intake"
)

// This file holds the tests of the stream budget a snapshot answer's parts are counted against
// (snapshotLedger.ReserveStateSnapshotParts) and their rig, budgetRig.

// budgetRig is a rig whose answers serve one body and whose stream budget holds one answer of it
// and not two: the answer's parts take stored on the stream (snapshotPartStored).
func budgetRig(t *testing.T) (r *snapshotRig, body []byte, stored int64) {
	t.Helper()
	read := observedBody(t, 17, randomText(t, 3000))
	body = read.Body
	r = newSnapshotRig(t, servingBody(read))
	compressed, err := gzipped(body)
	if err != nil {
		t.Fatalf("gzip the body: %v", err)
	}
	parts, err := r.snapshots.bodyParts(snapshotAnswer{request: r.request(), stateID: snapshotTestStore}, r.clock.now(), len(body), 17, compressed)
	if err != nil {
		t.Fatalf("cut the body into parts: %v", err)
	}
	for _, part := range parts {
		stored += snapshotPartStored(part)
	}
	r.snapshots.budget = stored + stored/2
	return r, body, stored
}

// requireBudgetAnswer fails the test unless request was answered part 0 and the error `budget`,
// with no body part.
func requireBudgetAnswer(t *testing.T, r *snapshotRig, s *stateSnapshots, request intake.StateRequest) {
	t.Helper()
	messages := r.answered(s, request.ID)
	requireAccepted(t, messages, request.ID)
	if len(messages) != 2 || messages[1].Snapshot.Error != subjectforms.LegionStateSnapshotBudget || messages[1].Snapshot.Part != nil {
		t.Fatalf("the answer = %+v, want part 0 and the error %q, with no body part", messages, subjectforms.LegionStateSnapshotBudget)
	}
}

// requireBodyAnswer fails the test unless request was answered part 0 and parts that carry body.
func requireBodyAnswer(t *testing.T, r *snapshotRig, s *stateSnapshots, request intake.StateRequest, body []byte) {
	t.Helper()
	messages := r.answered(s, request.ID)
	requireAccepted(t, messages, request.ID)
	if len(messages) < 2 || messages[len(messages)-1].Snapshot.Error != "" {
		t.Fatalf("the answer = %+v, want part 0 and the body's parts", messages)
	}
	if got, _, _ := bodyOf(t, messages); !bytes.Equal(got, body) {
		t.Fatalf("the answer carries %d bytes, want the body's %d", len(got), len(body))
	}
}

// An answer whose parts would take the project's snapshots past what is left of the stream budget
// is the error `budget`, with no body part, and counts nothing: the first answer fits and is
// published whole, and the second, which would pass the budget beside it, is refused.
func TestAnAnswerPastTheRemainingBudgetIsTheErrorBudget(t *testing.T) {
	t.Parallel()
	r, body, stored := budgetRig(t)
	first := r.request()
	r.snapshots.Answer(t.Context(), first)
	requireBodyAnswer(t, r, r.snapshots, first, body)
	if spent := r.spent(r.st); spent != stored {
		t.Fatalf("the stream budget spent after one answer = %d, want its parts' %d", spent, stored)
	}
	second := r.request()
	r.snapshots.Answer(t.Context(), second)
	requireBudgetAnswer(t, r, r.snapshots, second)
	if spent := r.spent(r.st); spent != stored {
		t.Fatalf("the stream budget spent after the refused answer = %d, want the first answer's %d alone", spent, stored)
	}
}

// The count of the stream budget is the daemon's store's, so it survives a restart: a daemon on a
// new store over the same database finds the parts its earlier run published and refuses an
// answer they leave no room for.
func TestTheBudgetCountSurvivesARestartOfTheDaemon(t *testing.T) {
	t.Parallel()
	r, body, _ := budgetRig(t)
	first := r.request()
	r.snapshots.Answer(t.Context(), first)
	requireBodyAnswer(t, r, r.snapshots, first, body)
	r.snapshots.wait()
	r.st.Close()

	restarted := r.openStore()
	s := r.answer(restarted, r.snapshots.observed)
	s.budget = r.snapshots.budget
	second := r.request()
	s.Answer(t.Context(), second)
	requireBudgetAnswer(t, r, s, second)
}

// A part leaves the count once the stream has surely dropped it: still counted when its window,
// the stream's 72 hours, has passed by the clock but its publish could still have landed later, and
// gone once the window and the request age after the part was counted have passed, when an answer
// it left no room for is published whole.
func TestPartsOlderThanTheBudgetWindowLeaveTheCount(t *testing.T) {
	t.Parallel()
	r, body, stored := budgetRig(t)
	counted := r.clock.now()
	first := r.request()
	r.snapshots.Answer(t.Context(), first)
	requireBodyAnswer(t, r, r.snapshots, first, body)

	r.clock.set(counted.Add(stateSnapshotBudgetWindow))
	second := r.request()
	r.snapshots.Answer(t.Context(), second)
	requireBudgetAnswer(t, r, r.snapshots, second)

	r.clock.set(counted.Add(stateSnapshotBudgetWindow + subjectforms.LegionStateRequestMaxAge + time.Second))
	third := r.request()
	r.snapshots.Answer(t.Context(), third)
	requireBodyAnswer(t, r, r.snapshots, third, body)
	if spent := r.spent(r.st); spent != stored {
		t.Fatalf("the stream budget spent once the first answer's parts left = %d, want the third answer's %d alone", spent, stored)
	}
}
