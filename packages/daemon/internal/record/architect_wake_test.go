package record

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/texts"
)

// The architect-stalled wake is a controller notice and no architect's. The architect is the
// role a notice would otherwise go to, and every arm of the wake is a reading that it did not
// take its work, is not there, or has not moved, so there is nobody inside the tree to tell. The
// list marks it controller-only and classes it a wake. Its arm is a field; legacy prose rows
// remain readable.
func TestTheArchitectStalledWakeIsOneOfTheControllerOnlyNoticeKinds(t *testing.T) {
	if class, classed := ControllerNoticeClass(ArchitectStalledNotice); !classed || class != ClassWake {
		t.Fatalf("the %s kind is classed %q (%t), want a wake", ArchitectStalledNotice, class, classed)
	}
	if !texts.IsControllerNotice(ArchitectStalledNotice) {
		t.Fatalf("%s is not controller-only", ArchitectStalledNotice)
	}
	at := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	wake, err := NoticeOf(texts.ArchitectStalledRecord{NoticeHead: texts.NoticeHead{Kind: texts.ArchitectStalled, Issue: "LEGION-208"},
		Role: claim.RoleArchitect, Arm: string(ArchitectTookNothing), Phase: "implementing", Entry: 3, QueuedAt: at.Add(-time.Hour), Bound: "30m0s"})
	if err != nil {
		t.Fatalf("the wake's record does not convert to a notice: %v", err)
	}
	if _, err := NewOutboxRow("LEGION-208", ControllerNotice(wake), at); err != nil {
		t.Fatalf("the wake the daemon writes is refused: %v", err)
	}
	older := ControllerNotice{Kind: ArchitectStalledNotice, Role: claim.RoleArchitect,
		Reason: ArchitectTookNothing.Words() + ": the task of phase entry 3 was first queued to the architect's claim of LEGION-208"}
	if _, err := NewOutboxRow("LEGION-208", older, at); err != nil {
		t.Fatalf("the wake an older daemon queued is refused: %v", err)
	}
	if _, err := NewOutboxRow("LEGION-208", ControllerNotice{Kind: ArchitectStalledNotice, Role: claim.RoleArchitect}, at); err == nil {
		t.Fatalf("a wake naming no arm is taken, and a controller reading it would learn nothing of which arm raised it")
	}
	if _, err := NewOutboxRow("LEGION-208", ControllerNotice{Kind: ArchitectStalledNotice, Role: claim.RoleArchitect, Arm: "took-everything"}, at); err == nil {
		t.Fatalf("a wake naming an arm the wake has not is taken")
	}
	if _, err := NewOutboxRow("LEGION-208", wake, at); err == nil {
		t.Fatalf("the wake is taken as an architect's notice, which is the one reader that cannot act on it")
	}
}

// Each arm says its own words, and no two arms say the same ones: `legion state`'s plain line
// prints them for each arm that holds for a root (cmd/legion's entrySummary), and the reason of a
// wake an earlier release queued began with them, so a reader of two arms of one root reads two
// different facts rather than one phrase twice.
func TestEachArchitectWakeArmSaysWordsOfItsOwn(t *testing.T) {
	said := map[string]ArchitectStallArm{}
	for _, arm := range []ArchitectStallArm{ArchitectTookNothing, ArchitectClaimUnreachable, ArchitectSlowBeforeGate} {
		words := arm.Words()
		if words == "" || words == string(arm) {
			t.Fatalf("the %s arm says %q, want words a person reads rather than the value the mark is keyed by", arm, words)
		}
		if strings.ContainsAny(words, ":;") {
			t.Fatalf("the %s arm says %q, which carries the punctuation the state's line and an earlier release's reason put after it", arm, words)
		}
		if other, twice := said[words]; twice {
			t.Fatalf("the %s arm says what the %s arm says, %q: two arms a controller cannot tell apart", arm, other, words)
		}
		said[words] = arm
	}
}

// The mark tells once for one issue, one tree, one run and one arm, and tells again for a second
// arm and for the run after it. It is what keeps the wake the admission pass raises to one
// however many facts, ticks and sweeps read the same root (admit's architectStalls), and the
// pass writes every mark of one pass in one call, so the call answers each stall at its own
// index: a mark that stands answers false, and so does a second copy of one stall in the same
// call. The read the entry sweep's gate makes before any of that (ArchitectStallsUntold) says
// whether any stall would still be told, and it changes nothing.
func TestTheArchitectWakeMarkTellsOncePerArmAndRun(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	root := issueFixture("LEGION-829")
	root.Parent = nil
	at := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	stall := func(arm ArchitectStallArm, generation uint64, at time.Time) ArchitectStall {
		return ArchitectStall{Issue: root.Key, Tree: root.Tree, Generation: generation, Arm: arm, At: at}
	}
	took := stall(ArchitectTookNothing, root.Generation, at)
	slow := stall(ArchitectSlowBeforeGate, root.Generation, at)
	nextRun := stall(ArchitectTookNothing, root.Generation+1, at)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, root))
		untold, err := records.ArchitectStallsUntold(ctx, tx, []ArchitectStall{took})
		must(t, err)
		if !untold {
			t.Fatalf("an arm no call has marked reads as told, so the sweep's gate would never open for it")
		}
		told, err := records.TellArchitectsStalled(ctx, tx, []ArchitectStall{took})
		must(t, err)
		if len(told) != 1 || !told[0] {
			t.Fatalf("the first call for an arm answers %v, want [true]: nothing would ever tell the controller", told)
		}
		if untold, err = records.ArchitectStallsUntold(ctx, tx, []ArchitectStall{took}); err != nil || untold {
			t.Fatalf("an arm marked told reads as untold (%v), so the sweep's gate would open for it on every period", err)
		}
		if untold, err = records.ArchitectStallsUntold(ctx, tx, []ArchitectStall{took, slow}); err != nil || !untold {
			t.Fatalf("a second arm of the same root reads as told (%v), so one arm would hide the other at the gate", err)
		}
		told, err = records.TellArchitectsStalled(ctx, tx, []ArchitectStall{stall(ArchitectTookNothing, root.Generation, at.Add(time.Minute)), slow, nextRun, slow})
		must(t, err)
		if want := []bool{false, true, true, false}; !slices.Equal(told, want) {
			t.Fatalf("the second call answers %v, want %v: the marked arm again tells nothing, a second arm and the run after a re-admission each tell, and a second copy of one stall in one call tells nothing",
				told, want)
		}
		if untold, err = records.ArchitectStallsUntold(ctx, tx, []ArchitectStall{took, slow, nextRun}); err != nil || untold {
			t.Fatalf("every stall marked reads as untold (%v), want none", err)
		}
		if untold, err = records.ArchitectStallsUntold(ctx, tx, nil); err != nil || untold {
			t.Fatalf("no stall at all reads as untold (%v), want nothing to tell", err)
		}
	})
}

// The batched read of the phases rows carries the moment each entry was raised and whether a
// resume raised it beside its number: the admission pass weighs the number, reads how long the
// role has been owed its work from the moment, and reads whether a resume raised it to tell which
// roots past admitted its architect reach keeps, in the one statement it makes for the whole
// pass. A row no entry has been raised on reads as the zero entry at the zero moment, no resume's.
func TestTheArchitectWakeReadsTheEntryAndTheMomentItWasRaised(t *testing.T) {
	ctx := context.Background()
	st := migratedStore(t)
	records := NewStore()
	raised := issueFixture("LEGION-830")
	raised.Parent = nil
	unraised := issueFixture("LEGION-831")
	unraised.Parent = nil
	resumed := issueFixture("LEGION-832")
	resumed.Parent = nil
	at := time.Date(2026, 11, 12, 8, 30, 0, 0, time.UTC)
	inTx(t, st, func(tx pgx.Tx) {
		must(t, records.PutIssue(ctx, tx, raised))
		must(t, records.PutIssue(ctx, tx, unraised))
		must(t, records.PutIssue(ctx, tx, resumed))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: raised.Key, Role: claim.RoleArchitect, Claim: "architect",
			Entry: 4, EntryTask: "Carry the tree on.", EntryRaisedAt: at}))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: unraised.Key, Role: claim.RoleArchitect, Claim: "architect"}))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: resumed.Key, Role: claim.RoleArchitect, Claim: "architect",
			Entry: 5, EntryTask: "A person answered your ask ask-q; read it.", EntryRaisedAt: at,
			EntryAwaiting: &Awaiting{Ask: "ask-q", AnsweredBy: AnsweredByAsk, Since: EventMark{Seq: 4}}}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		entries, err := records.PhaseEntries(ctx, tx, []string{raised.Key, unraised.Key, resumed.Key})
		must(t, err)
		got := entries[PhaseRole{Issue: raised.Key, Role: claim.RoleArchitect}]
		if got.Entry != 4 || !got.RaisedAt.Equal(at) || got.Resumed {
			t.Fatalf("the architect's entry of %s = %+v, want entry 4 raised at %s, no resume's", raised.Key, got, at)
		}
		if empty := entries[PhaseRole{Issue: unraised.Key, Role: claim.RoleArchitect}]; empty.Entry != 0 || !empty.RaisedAt.IsZero() || empty.Resumed {
			t.Fatalf("the architect's entry of the row nothing raised = %+v, want the zero entry at the zero moment, no resume's", empty)
		}
		if mark := entries[PhaseRole{Issue: resumed.Key, Role: claim.RoleArchitect}]; mark.Entry != 5 || !mark.Resumed {
			t.Fatalf("the architect's entry of %s = %+v, want entry 5 read as a resume's, as the resume raises it", resumed.Key, mark)
		}
	})
}
