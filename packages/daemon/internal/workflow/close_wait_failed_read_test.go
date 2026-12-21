package workflow

import (
	"bytes"
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// readTermsAnswer is a counted read with each term only a read gives: an unpassed check, an open
// Dispatch child outside the workflow, and a check reworded since its approval.
func readTermsAnswer() record.CheckReadAnswer {
	answer := answerOf(waitRoot, []dispatch.IssueChild{{Key: "LEGION-300", Status: "backlog"}}, noResult("c-after", waitRootMerge))
	answer.Approval = &record.CheckApproval{Version: 1,
		Approved: []dispatch.DocumentBlock{{ID: "c-after", Type: "check", Text: "The response holds the result."}},
		Current:  []dispatch.DocumentBlock{{ID: "c-after", Type: "check", Text: "The response holds the newest result."}}}
	return answer
}

// failRead applies a failed read begun a minute and 500 ns after the clock stood, beyond the
// store's microsecond precision. Its fact can be judged again under a new fact id without changing
// when the read began.
func (r *waitRig) failRead() intake.CloseChecksRead {
	r.t.Helper()
	r.now = r.now.Add(time.Minute + 500*time.Nanosecond)
	fact := intake.CloseChecksRead{Issue: waitRoot, Generation: waitGeneration, ReadAt: r.now,
		Failure: "call Dispatch GET /api/v1/issues/LEGION-208/results: context deadline exceeded"}
	r.fact(fact)
	return fact
}

// keptReadTerms holds the shown terms, their states and their since to the counted read, with
// no Unread term in their place.
func keptReadTerms(t *testing.T, got, want record.StoredWait) {
	t.Helper()
	if got.Unread != nil || !reflect.DeepEqual(got.Checks, want.Checks) ||
		!reflect.DeepEqual(got.OpenChildren, want.OpenChildren) || !reflect.DeepEqual(got.Unapproved, want.Unapproved) {
		t.Fatalf("the shown read terms = checks %+v, children %+v, unapproved %+v, unread %+v; want checks %+v, children %+v, unapproved %+v and no Unread",
			got.Checks, got.OpenChildren, got.Unapproved, got.Unread, want.Checks, want.OpenChildren, want.Unapproved)
	}
}

// One failed read after a counted read writes no version of close-wait.md. The same answer read
// after it restores the full stored wait, including each since.
func TestOneFailedCloseReadWritesNoVersion(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	answer := readTermsAnswer()
	rig.read(waitRoot, answer)
	before := rig.issue(waitRoot).CloseWait
	counted := rig.stored(waitRoot)
	if len(counted.Checks) != 1 || len(counted.OpenChildren) != 1 || counted.Unapproved == nil {
		t.Fatalf("the counted wait = %+v, want a check, an open child and an unapproved set", counted)
	}
	rig.ranOut(waitRoot, "close_wait_publish")

	rig.failRead()
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
		t.Fatalf("close_wait_publish rows after one failed read = %d, want none", got)
	}
	keptReadTerms(t, rig.stored(waitRoot), counted)
	rig.read(waitRoot, answer)
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
		t.Fatalf("close_wait_publish rows after recovery = %d, want none", got)
	}
	if after := rig.issue(waitRoot).CloseWait; !bytes.Equal(after, before) {
		t.Fatalf("the recovered wait = %s, want the full wait before the failure %s", after, before)
	}
}

// A refused older failed read changes no stored wait and captures nothing. The next real failure
// still keeps all counted read terms without publishing a version.
func TestAnOlderFailedCloseReadKeepsTheStoredWait(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	answer := readTermsAnswer()
	rig.read(waitRoot, answer)
	counted := rig.stored(waitRoot)
	if len(counted.Checks) != 1 || len(counted.OpenChildren) != 1 || counted.Unapproved == nil {
		t.Fatalf("the counted wait = %+v, want a check, an open child and an unapproved set", counted)
	}
	before := rig.issue(waitRoot).CloseWait
	rig.ranOut(waitRoot, "close_wait_publish")

	rig.fact(intake.CloseChecksRead{Issue: waitRoot, Generation: waitGeneration,
		ReadAt: rig.now.Add(-2 * time.Second), Failure: "the older read failed"})
	if after := rig.issue(waitRoot).CloseWait; !bytes.Equal(after, before) {
		t.Fatalf("the wait after an older failed read = %s, want the full counted wait %s", after, before)
	}
	if failed := rig.stored(waitRoot).Failed; failed != nil {
		t.Fatalf("the capture after an older failed read = %+v, want none", failed)
	}
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
		t.Fatalf("close_wait_publish rows after an older failed read = %d, want none", got)
	}

	rig.failRead()
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
		t.Fatalf("close_wait_publish rows after the first real failure = %d, want none", got)
	}
	keptReadTerms(t, rig.stored(waitRoot), counted)
}

// A counted read whose one read term is its Unread, its check's basis naming no merge commit of
// the newest merge, keeps that Unread with its since through one failed read, which writes no
// version of close-wait.md. The same answer read after it restores the full stored wait.
func TestAFailedReadAfterAnUnreadOnlyCountedReadWritesNoVersion(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	answer := answerOf(waitRoot, nil, noResult("c-not-yet-placed", headOne))
	rig.read(waitRoot, answer)
	counted := rig.stored(waitRoot)
	if counted.Unread == nil || len(counted.Checks) != 0 || len(counted.OpenChildren) != 0 || counted.Unapproved != nil {
		t.Fatalf("the counted wait = %+v, want its Unread alone among the read terms", counted)
	}
	before := rig.issue(waitRoot).CloseWait
	rig.ranOut(waitRoot, "close_wait_publish")

	rig.failRead()
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
		t.Fatalf("close_wait_publish rows after one failed read = %d, want none", got)
	}
	if got := rig.stored(waitRoot).Unread; !reflect.DeepEqual(got, counted.Unread) {
		t.Fatalf("the Unread after one failed read = %+v, want the counted read's %+v", got, counted.Unread)
	}
	rig.read(waitRoot, answer)
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
		t.Fatalf("close_wait_publish rows after recovery = %d, want none", got)
	}
	if after := rig.issue(waitRoot).CloseWait; !bytes.Equal(after, before) {
		t.Fatalf("the recovered wait = %s, want the full wait before the failure %s", after, before)
	}
}

// A changed production check or issue beneath is shown at once during a suppressed failed read,
// beside the kept read terms rather than an Unread term.
func TestOtherCloseFactsChangeDuringOneFailedRead(t *testing.T) {
	t.Parallel()
	t.Run("the production check", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, claim.RoleTester)
		rig.seedRoot(phase.Merging, "retro")
		rig.mergeRoot()
		rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, record.CheckRecorded)
		rig.read(waitRoot, readTermsAnswer())
		counted := rig.stored(waitRoot)
		if counted.Production != nil {
			t.Fatalf("the production term before the failure = %+v, want none after a recorded check", counted.Production)
		}
		rig.ranOut(waitRoot, "close_wait_publish")
		failed := rig.failRead()
		if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
			t.Fatalf("close_wait_publish rows after one failed read = %d, want none", got)
		}

		rig.seedCheck(waitRoot, waitGeneration, waitRootMerge, "")
		rig.fact(failed)
		stored := rig.stored(waitRoot)
		if got := rig.rows(waitRoot, "close_wait_publish"); got != 1 {
			t.Fatalf("close_wait_publish rows after the production check changed = %d, want one", got)
		}
		if stored.Production == nil || stored.Production.State != record.ProductionOpen || len(stored.ProductionChecks) != 1 {
			t.Fatalf("the production terms after the change = %+v, %+v, want the open check", stored.Production, stored.ProductionChecks)
		}
		keptReadTerms(t, stored, counted)
	})
	t.Run("the issues beneath", func(t *testing.T) {
		t.Parallel()
		rig := newWaitRig(t, "")
		rig.seedRoot(phase.Merging, "retro")
		rig.seedChild(waitChild, phase.Implementing, "in_progress")
		rig.mergeRoot()
		rig.read(waitRoot, readTermsAnswer())
		counted := rig.stored(waitRoot)
		if len(counted.Beneath) != 1 || counted.Beneath[0].Key != waitChild {
			t.Fatalf("the issues beneath before the failure = %+v, want %s", counted.Beneath, waitChild)
		}
		rig.ranOut(waitRoot, "close_wait_publish")
		rig.failRead()
		if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
			t.Fatalf("close_wait_publish rows after one failed read = %d, want none", got)
		}

		rig.fact(intake.DispatchIssue{Key: waitChild, Seq: 2, Type: "issue.updated", Status: "backlog", Title: waitChild, Parent: waitRoot, Rank: "V"})
		stored := rig.stored(waitRoot)
		if got := rig.rows(waitRoot, "close_wait_publish"); got != 1 {
			t.Fatalf("close_wait_publish rows after the issue beneath left = %d, want one", got)
		}
		if len(stored.Beneath) != 0 {
			t.Fatalf("the issues beneath after the child left = %+v, want none", stored.Beneath)
		}
		keptReadTerms(t, stored, counted)
	})
}

// An unknown check keeps its since through a failed read. The outbox retries that failure, and
// the next counted read queues its read again on the backoff measured from the kept since.
func TestAnUnknownChecksReadAgainKeepsSinceAcrossAFailedRead(t *testing.T) {
	t.Parallel()
	for _, reason := range []string{dispatch.PassStandsReasonNotPlaced, dispatch.PassStandsReasonReadFailed} {
		t.Run(reason, func(t *testing.T) {
			t.Parallel()
			rig := newWaitRig(t, "")
			rig.seedRoot(phase.Merging, "retro")
			rig.mergeRoot()
			answer := answerOf(waitRoot, nil, check("c-after", waitRootMerge, dispatch.PassStandsUnknown, reason))
			rig.read(waitRoot, answer)
			since := rig.stored(waitRoot).Checks[0].Since
			rig.ranOut(waitRoot, "close_read")
			rig.now = rig.now.Add(10 * time.Minute)
			rig.failRead()
			if got := rig.rows(waitRoot, "close_read"); got != 0 {
				t.Fatalf("close_read rows after a failed read = %d, want none: the outbox retries its row", got)
			}

			rig.read(waitRoot, answer)
			if got := rig.stored(waitRoot).Checks[0].Since; !got.Equal(since) {
				t.Fatalf("the unknown check stands since %s, want the counted read's %s", got, since)
			}
			rows := issueOutboxOf(t, rig.pool, waitRoot, "close_read")
			if want := closeReadAgain(rig.now, since).Truncate(time.Microsecond); len(rows) != 1 || !rows[0].nextAt.Equal(want) {
				t.Fatalf("close_read rows after recovery = %+v, want one due at %s from the kept since %s", rows, want, since)
			}
		})
	}
}

// Judging the same failed read again writes nothing. A later failure shows the ordinary Unread
// document, and recovery restores each read term with the since it had before either failure.
func TestASecondFailedCloseReadShowsUnreadAndRecoveryKeepsSince(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	answer := readTermsAnswer()
	rig.read(waitRoot, answer)
	counted := rig.stored(waitRoot)
	rig.ranOut(waitRoot, "close_wait_publish")
	failed := rig.failRead()
	for attempt := range 2 {
		if attempt > 0 {
			rig.fact(failed)
		}
		if got := rig.rows(waitRoot, "close_wait_publish"); got != 0 {
			t.Fatalf("close_wait_publish rows after judging the first failure %d times = %d, want none", attempt+1, got)
		}
		keptReadTerms(t, rig.stored(waitRoot), counted)
	}

	second := rig.failRead()
	stored := rig.stored(waitRoot)
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 1 {
		t.Fatalf("close_wait_publish rows after the second failure = %d, want one", got)
	}
	if stored.Unread == nil || stored.Unread.Cause != readFailedCause(second.Failure) ||
		len(stored.Checks) != 0 || len(stored.OpenChildren) != 0 || stored.Unapproved != nil {
		t.Fatalf("the wait after the second failure = %+v, want Unread with its cause and no shown read terms", stored)
	}
	if stored.ChildWaitSince == nil || counted.ChildWaitSince == nil || !stored.ChildWaitSince.Equal(*counted.ChildWaitSince) {
		t.Fatalf("child wait since after two failed reads = %v, want the counted child's original wait since %v", stored.ChildWaitSince, counted.ChildWaitSince)
	}
	issue := rig.issue(waitRoot)
	gotDocument, err := record.CloseWaitDocument(issue)
	if err != nil {
		t.Fatal(err)
	}
	issue.CloseWait, err = json.Marshal(record.StoredWait{Entered: counted.Entered,
		Unread: &record.WaitUnread{Cause: readFailedCause(second.Failure), Since: rig.now}})
	if err != nil {
		t.Fatal(err)
	}
	wantDocument, err := record.CloseWaitDocument(issue)
	if err != nil {
		t.Fatal(err)
	}
	if gotDocument != wantDocument {
		t.Fatalf("the second failure's document = %q, want the ordinary Unread document %q", gotDocument, wantDocument)
	}

	rig.ranOut(waitRoot, "close_wait_publish")
	rig.read(waitRoot, answer)
	if got := rig.rows(waitRoot, "close_wait_publish"); got != 1 {
		t.Fatalf("close_wait_publish rows after recovery = %d, want one", got)
	}
	keptReadTerms(t, rig.stored(waitRoot), counted)
	if got := rig.stored(waitRoot).ChildWaitSince; got == nil || !got.Equal(*counted.ChildWaitSince) {
		t.Fatalf("child wait since after recovery = %v, want %v", got, counted.ChildWaitSince)
	}
}

// After a counted read whose check's basis names no merge commit of the newest merge, a second
// failed read shows the failed read's Unread, and the same answer read after it restores the
// counted read's Unread with the since it had before either failure.
func TestALastingFailureKeepsTheSinceOfACountedReadsUnread(t *testing.T) {
	t.Parallel()
	rig := newWaitRig(t, "")
	rig.seedRoot(phase.Merging, "retro")
	rig.mergeRoot()
	answer := answerOf(waitRoot, nil, noResult("c-not-yet-placed", headOne))
	rig.read(waitRoot, answer)
	counted := rig.stored(waitRoot)
	rig.failRead()
	second := rig.failRead()
	if got := rig.stored(waitRoot).Unread; got == nil || got.Cause != readFailedCause(second.Failure) {
		t.Fatalf("the Unread after the second failure = %+v, want the failed read's cause %q", got, readFailedCause(second.Failure))
	}
	rig.read(waitRoot, answer)
	if got := rig.stored(waitRoot).Unread; !reflect.DeepEqual(got, counted.Unread) {
		t.Fatalf("the Unread after recovery = %+v, want the counted read's %+v", got, counted.Unread)
	}
}
