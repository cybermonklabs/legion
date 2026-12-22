package record_test

import (
	"context"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/phase"
	. "github.com/sjawhar/legion/daemon/internal/record"
)

// A root's wait round-trips whole, and leaving awaiting_person takes it with the phase. The two
// sequences the decision rests on are StartHandout's, Declare's and ClearDeclared's alone: an
// issue written from a copy read before any of them keeps what the record holds.
func TestAWaitRoundTripsAndOnlyItsOwnWritersMoveTheSequences(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 9, 23, 12, 0, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		putRoot(t, ctx, records, tx, "LEGION-1")
		must(t, records.PutDispatchIssue(ctx, tx, DispatchReading{Key: "LEGION-1", Project: "LEGION", Seq: 3,
			Status: Carry("in_progress"), Parent: Carry(""), Blockers: Carry[[]string](nil),
			ClaimedBy: "session:ses_architect", ClaimSeq: 9}))
		must(t, records.PutRootAsk(ctx, tx, RootAsk{Issue: "LEGION-1", Ask: "ask-q", Kind: AskQuestion, Open: true, Seq: 11,
			WaitingOn: "human", WaitingOnSeq: 11, ByTree: true}))
		// A gate's request only a version's turn reached holds its highest sequence in its turn.
		must(t, records.PutRootAsk(ctx, tx, RootAsk{Issue: "LEGION-1", Ask: "ask-approval", Kind: AskApproval, Artifact: "artifact-1",
			WaitingOn: "agent", WaitingOnSeq: 12}))

		// The newest hand-back's time is kept: an older one, or the same one read again with no
		// time, leaves it.
		must(t, records.Declare(ctx, tx, "LEGION-1", EventMark{Seq: 11, At: at}))
		must(t, records.Declare(ctx, tx, "LEGION-1", EventMark{Seq: 7, At: at.Add(-time.Hour)}))
		must(t, records.Declare(ctx, tx, "LEGION-1", EventMark{Seq: 11}))
		stored, err := records.Issue(ctx, tx, "LEGION-1")
		must(t, err)
		if stored.DeclaredSeq != 11 || !stored.DeclaredAt.Equal(at) {
			t.Fatalf("declared = %d at %s, want the newest hand-back 11 at %s", stored.DeclaredSeq, stored.DeclaredAt, at)
		}

		waiting := *stored
		waiting.Awaiting = &Awaiting{Ask: "ask-q", AnsweredAt: &at, AnsweredBy: AnsweredByAsk, AnsweredDetail: "ask-q",
			Since: EventMark{Seq: 11, At: at}}
		waiting = seedAt(t, tx, waiting, phase.AwaitingPerson)
		read, err := records.Issue(ctx, tx, "LEGION-1")
		must(t, err)
		if read.Awaiting == nil || read.Awaiting.Ask != "ask-q" || read.Awaiting.AnsweredBy != AnsweredByAsk ||
			read.Awaiting.AnsweredDetail != "ask-q" || read.Awaiting.Since.Seq != 11 {
			t.Fatalf("awaiting = %+v, want the wait as it was written", read.Awaiting)
		}
		if read.Awaiting.AnsweredAt == nil || !read.Awaiting.AnsweredAt.Equal(at) || !read.Awaiting.Since.At.Equal(at) {
			t.Fatalf("awaiting times = %+v, want %s", read.Awaiting, at)
		}
		if !read.AwaitingPerson() || !read.Answered() {
			t.Fatalf("issue %+v, want it an answered awaiting root", read)
		}

		// The handout takes the highest sequence the record holds of the issue, every fence of its
		// asks included, and clears what the architect handed back; a stale copy written over it,
		// as the daemon writes an issue (PutStanding, at the awaiting_person its wait stands it in),
		// moves neither.
		must(t, records.StartHandout(ctx, tx, "LEGION-1"))
		after, err := records.Issue(ctx, tx, "LEGION-1")
		must(t, err)
		if after.HandoutSeq != 12 || after.DeclaredSeq != 0 {
			t.Fatalf("handout_seq = %d, declared_seq = %d, want 12 and nothing declared", after.HandoutSeq, after.DeclaredSeq)
		}
		must(t, records.PutStanding(ctx, tx, waiting, PhaseCopy{Phase: phase.AwaitingPerson}))
		kept, err := records.Issue(ctx, tx, "LEGION-1")
		must(t, err)
		if kept.HandoutSeq != 12 || kept.DeclaredSeq != 0 {
			t.Fatalf("handout_seq = %d, declared_seq = %d after a stale copy, want them kept", kept.HandoutSeq, kept.DeclaredSeq)
		}
		// A newer claim the claims mirror holds is the highest the record holds at the next handout.
		must(t, records.PutDispatchClaim(ctx, tx, "LEGION-1", "user:alice", 15))
		must(t, records.StartHandout(ctx, tx, "LEGION-1"))
		if claimed, err := records.Issue(ctx, tx, "LEGION-1"); err != nil || claimed.HandoutSeq != 15 {
			t.Fatalf("handout after a claim at 15 = %+v, %v; want 15", claimed, err)
		}
		// The claim Unresumable reads is the claims mirror's, a claim seen before the issue's first
		// mirrored row included.
		must(t, records.PutDispatchClaim(ctx, tx, "LEGION-2", "user:alice", 4))
		if holder, err := records.DispatchClaim(ctx, tx, "LEGION-2"); err != nil || holder != "user:alice" {
			t.Fatalf("claim of an issue with no mirrored row = %q, %v; want user:alice", holder, err)
		}

		must(t, records.Declare(ctx, tx, "LEGION-1", EventMark{Seq: 13, At: at}))
		must(t, records.ClearDeclared(ctx, tx, "LEGION-1"))
		cleared, err := records.Issue(ctx, tx, "LEGION-1")
		must(t, err)
		if cleared.DeclaredSeq != 0 || !cleared.DeclaredAt.IsZero() {
			t.Fatalf("declared = %d at %s, want it cleared", cleared.DeclaredSeq, cleared.DeclaredAt)
		}

		// A design-changes notice takes in the hand-backs at or before its review, and keeps a
		// newer one applied first.
		must(t, records.Declare(ctx, tx, "LEGION-1", EventMark{Seq: 20, At: at}))
		must(t, records.TakeInThrough(ctx, tx, "LEGION-1", 18))
		kept20, err := records.Issue(ctx, tx, "LEGION-1")
		must(t, err)
		if kept20.DeclaredSeq != 20 || !kept20.DeclaredAt.Equal(at) || kept20.HandoutSeq != 18 {
			t.Fatalf("after a notice of a review at 18: declared %d at %s, handout %d; want 20 kept, handout 18",
				kept20.DeclaredSeq, kept20.DeclaredAt, kept20.HandoutSeq)
		}
		must(t, records.TakeInThrough(ctx, tx, "LEGION-1", 20))
		if taken, err := records.Issue(ctx, tx, "LEGION-1"); err != nil || taken.DeclaredSeq != 0 || !taken.DeclaredAt.IsZero() || taken.HandoutSeq != 20 {
			t.Fatalf("after a notice of a review at 20: %+v, %v; want nothing declared and handout 20", taken, err)
		}
		must(t, records.ClearDeclared(ctx, tx, "LEGION-1"))

		// Leaving the phase takes the wait with it.
		admitted := *cleared
		admitted.Awaiting = nil
		seedAt(t, tx, admitted, phase.Admitted)
		gone, err := records.Issue(ctx, tx, "LEGION-1")
		must(t, err)
		if gone.Awaiting != nil || gone.AwaitingPerson() {
			t.Fatalf("awaiting = %+v, want it gone with the phase", gone.Awaiting)
		}
	})
}

// The document the act that answered a wait was of, the step whose row held it and the version
// of the review are recorded beside the answer as one (Awaiting.AnsweredDocument) and read back as
// written. A daemon of an earlier release names none of their columns, so its write of a later
// answer leaves the old version, document and step beside a moment that is no longer the
// answer's, and that answer reads as one with no document rather than with the review before it.
// An answer that is of no document records none.
func TestAnAnswersReviewedVersionIsReadOnlyBesideTheAnswerItWasWrittenWith(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	at := time.Date(2026, 11, 13, 9, 0, 0, 123456789, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		putRoot(t, ctx, records, tx, "LEGION-1")
		stored, err := records.Issue(ctx, tx, "LEGION-1")
		must(t, err)
		waiting := *stored
		reviewed := AnsweredDocument{Version: 3, Artifact: "artifact-1", Step: DesignStepCriteria}
		waiting.Awaiting = &Awaiting{Ask: "ask-q", AnsweredAt: &at, AnsweredBy: AnsweredByChanges, AnsweredDetail: `version 3: "say more"`,
			AnsweredDocument: &reviewed, Since: EventMark{Seq: 11, At: at}}
		waiting = seedAt(t, tx, waiting, phase.AwaitingPerson)
		read, err := records.Issue(ctx, tx, "LEGION-1")
		must(t, err)
		if read.Awaiting == nil || read.Awaiting.AnsweredDocument == nil || *read.Awaiting.AnsweredDocument != reviewed {
			t.Fatalf("awaiting = %+v, want the reviewed version 3 of artifact-1 on the criteria step read back", read.Awaiting)
		}

		// The earlier release's write of a later answer: every awaiting column it names, and
		// none of the version's, the document's and the step's.
		_, err = tx.Exec(ctx, `update issues set awaiting_answered_at = $2, awaiting_answered_detail = 'version 5: "again"' where key = $1`,
			"LEGION-1", at.Add(time.Hour))
		must(t, err)
		read, err = records.Issue(ctx, tx, "LEGION-1")
		must(t, err)
		if read.Awaiting == nil || read.Awaiting.AnsweredDocument != nil {
			t.Fatalf("awaiting after an earlier release's answer = %+v, want no document: the stored one is the answer before it", read.Awaiting)
		}

		waiting.Awaiting = &Awaiting{Ask: "ask-q", AnsweredAt: &at, AnsweredBy: AnsweredByAsk, AnsweredDetail: "ask-q", Since: EventMark{Seq: 11, At: at}}
		must(t, records.PutStanding(ctx, tx, waiting, PhaseCopy{Phase: phase.AwaitingPerson}))
		read, err = records.Issue(ctx, tx, "LEGION-1")
		must(t, err)
		if read.Awaiting == nil || read.Awaiting.AnsweredDocument != nil {
			t.Fatalf("awaiting answered by an ask = %+v, want no document", read.Awaiting)
		}
	})
}

// A hand-back with no sequence cannot be placed, and is refused rather than recorded.
func TestDeclareRefusesAHandBackWithNoSequence(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	inTx(t, st, func(tx pgx.Tx) {
		putRoot(t, ctx, records, tx, "LEGION-1")
		if err := records.Declare(ctx, tx, "LEGION-1", EventMark{At: time.Now()}); err == nil {
			t.Fatal("a hand-back with no sequence was recorded, want it refused")
		}
	})
}

// The waiting line puts every root a person answered ahead of every root that never ran, oldest
// answer first, and leaves out a root still waiting on a person, whatever Dispatch shows it as.
func TestAnAnsweredRootWaitsAheadOfEveryRootThatNeverRan(t *testing.T) {
	early := time.Date(2026, 9, 23, 10, 0, 0, 0, time.UTC)
	late := early.Add(time.Hour)
	waiting := func(key, rank string, answered *time.Time, awaiting bool) Issue {
		issue := Issue{Key: key, Tree: key, Project: "LEGION", Title: key, Phase: phase.Admitted, Generation: 1,
			Status: "todo", Rank: rank, HandedOver: true}
		if awaiting {
			issue.Phase, issue.Status = phase.AwaitingPerson, "in_progress"
			issue.Awaiting = &Awaiting{Ask: "ask-q", AnsweredAt: answered, Since: EventMark{Seq: 5}}
		}
		return issue
	}
	issues := []Issue{
		waiting("LEGION-1", "A", nil, false),
		waiting("LEGION-2", "B", &late, true),
		waiting("LEGION-3", "C", &early, true),
		waiting("LEGION-4", "D", nil, true),
	}
	var got []string
	line, _ := Waiting(issues, nil, LineFacts{})
	for _, issue := range WaitingIssues(line) {
		got = append(got, issue.Key)
	}
	want := []string{"LEGION-3", "LEGION-2", "LEGION-1"}
	if len(got) != len(want) {
		t.Fatalf("waiting = %v, want %v", got, want)
	}
	for i := range want {
		if got[i] != want[i] {
			t.Fatalf("waiting = %v, want %v", got, want)
		}
	}
}

func TestAnsweredWorkUsesLifecycleRootsBeforeEnvironmentJoin(t *testing.T) {
	const old, receiver, worker, kept = "LEGION-21", "LEGION-22", "LEGION-23", "LEGION-24"
	answer := time.Now().UTC()
	at := func(minutes int) time.Time { return answer.Add(time.Duration(minutes) * time.Minute) }
	answered := func(key string) Issue {
		return Issue{Key: key, Tree: key, Project: "LEGION", Phase: phase.AwaitingPerson, Status: "in_progress",
			Generation: 1, HandedOver: true, Awaiting: &Awaiting{Ask: "ask-q", AnsweredAt: &answer}}
	}
	opened := func(minutes int) TreeGate {
		return TreeGate{Rows: map[DesignStep]DesignGate{
			DesignStepSpec: {LatestVersion: 1, ApprovedVersion: new(1), ApprovedMark: EventMark{At: at(minutes)}},
		}}
	}
	moved := answered(old)
	moved.Parent, moved.Managing, moved.ManagedAway = new(receiver), receiver, true
	keptParent := answered(kept)
	keptParent.Managing = receiver
	working := Issue{Key: worker, Tree: old, Parent: new(receiver), Managing: receiver, ManagedAway: true,
		Project: "LEGION", Phase: phase.Implementing, Status: "in_progress", Generation: 1}
	facts := LineFacts{
		Gates: map[string]TreeGate{old: opened(1), receiver: opened(2), kept: opened(4)},
		Owed:  map[string]OwedStart{worker: {Issue: worker, CreatedAt: at(3), ID: 1}},
	}
	line, _ := Waiting([]Issue{moved, answered(receiver), working, keptParent}, nil, facts)
	want := []struct {
		issue   string
		kind    LineKind
		minutes int
	}{
		{receiver, LineAnswered, 2},
		{worker, LineReturning, 3},
		{kept, LineAnswered, 4},
	}
	if len(line) != len(want) {
		t.Fatalf("returned work = %v, want %s, %s, %s; %s no longer has a standalone architect to resume",
			line, receiver, worker, kept, old)
	}
	for i, entry := range line {
		expected := want[i]
		if entry.Issue.Key != expected.issue || entry.Kind != expected.kind || entry.Part != PartReturned || !entry.Since.Equal(at(expected.minutes)) {
			t.Errorf("place %d = %s %v %v since %s, want %s %v %v since %s",
				i+1, entry.Issue.Key, entry.Part, entry.Kind, entry.Since, expected.issue, PartReturned, expected.kind, at(expected.minutes))
		}
	}
}

func TestReturnedByRankUsesTheGoverningRootsRank(t *testing.T) {
	const old, receiver, worker, other = "LEGION-21", "LEGION-22", "LEGION-23", "LEGION-24"
	now := time.Now().UTC()
	rule := MainRule
	rule.Order = LineReturnedByRank
	for _, tc := range []struct {
		name, oldRank, receivingRank string
		first, second                string
	}{
		{"receiving_root_ranks_first", "Z", "A", worker, other},
		{"old_environment_ranks_first", "A", "Z", other, worker},
	} {
		t.Run(tc.name, func(t *testing.T) {
			issues := []Issue{
				{Key: old, Tree: old, Parent: new(receiver), Managing: receiver, ManagedAway: true,
					Project: "LEGION", Phase: phase.Implementing, Status: "in_progress", Rank: tc.oldRank},
				{Key: receiver, Tree: receiver, Project: "LEGION", Phase: phase.AwaitingPerson, Status: "in_progress",
					Rank: tc.receivingRank, Awaiting: &Awaiting{Ask: "ask-receiver"}},
				{Key: worker, Tree: old, Parent: new(receiver), Managing: receiver, ManagedAway: true,
					Project: "LEGION", Phase: phase.Implementing, Status: "in_progress", Rank: "C"},
				{Key: other, Tree: other, Project: "LEGION", Phase: phase.AwaitingPerson, Status: "in_progress",
					Rank: "B", Awaiting: &Awaiting{Ask: "ask-other", AnsweredAt: &now}},
			}
			line, _ := Waiting(issues, nil, LineFacts{
				Rule: rule,
				Owed: map[string]OwedStart{worker: {Issue: worker, CreatedAt: now, ID: 1}},
			})
			if len(line) != 2 || line[0].Issue.Key != tc.first || line[1].Issue.Key != tc.second {
				t.Fatalf("returned work in rank order = %v, want %s then %s using receiver rank %q, not environment rank %q",
					WaitingIssues(line), tc.first, tc.second, tc.receivingRank, tc.oldRank)
			}
		})
	}
}

// A root waiting on a person keeps its slot (blockers.waitsOf) and, unanswered, is in no line, yet
// its tree stays live (TreeLive), so LiveRoots names it: a todo root whose Dispatch chain reaches
// it stays held under that tree's unreleased child (the ancestry hold) rather than taking a slot.
func TestARootWaitingOnAPersonKeepsTheAncestryHold(t *testing.T) {
	awaiting := Issue{Key: "LEGION-4", Tree: "LEGION-4", Project: "LEGION", Title: "LEGION-4", Phase: phase.AwaitingPerson, Generation: 1,
		Status: "in_progress", Rank: "A", HandedOver: true, Awaiting: &Awaiting{Ask: "ask-q", Since: EventMark{Seq: 5}}}
	parent := "LEGION-5"
	held := Issue{Key: "LEGION-6", Tree: "LEGION-6", Project: "LEGION", Title: "LEGION-6", Phase: phase.Admitted, Generation: 1,
		Status: "todo", Rank: "B", HandedOver: true, Parent: &parent, Ancestry: []string{parent, awaiting.Key}}
	issues := []Issue{awaiting, held}
	if _, live := LiveRoots(issues, LineFacts{})[awaiting.Key]; !live {
		t.Fatalf("live roots = %v, want %s's tree live while it waits on a person", LiveRoots(issues, LineFacts{}), awaiting.Key)
	}
	if waiting, _ := Waiting(issues, nil, LineFacts{}); len(waiting) != 0 {
		t.Fatalf("waiting = %v, want %s held under the tree of %s", waiting, held.Key, awaiting.Key)
	}
	until := time.Date(2026, 9, 23, 10, 0, 0, 0, time.UTC)
	awaiting.LingerUntil = &until
	if _, live := LiveRoots([]Issue{awaiting}, LineFacts{})[awaiting.Key]; live {
		t.Fatalf("a lingering root waiting on a person is live, want it not live, as TreeLive reads it")
	}
}
