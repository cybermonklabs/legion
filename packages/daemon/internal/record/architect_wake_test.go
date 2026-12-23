package record

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

// New reports go to the architect, and rows left by an older build still decode for retirement.
func TestAnArchitectStallNoticeAndItsHistoricalControllerCopyDecode(t *testing.T) {
	if class, classed := ControllerNoticeClass(ArchitectStalledNotice); !classed || class != ClassWake {
		t.Fatalf("historical controller row class = %q (%t), want wake", class, classed)
	}
	at := time.Date(2026, 11, 12, 9, 0, 0, 0, time.UTC)
	reason := ArchitectTookNothing.Words() + ": the task of phase entry 3 was first queued to the architect's claim of LEGION-208"
	row, err := NewOutboxRow("LEGION-208", ControllerNotice{Kind: ArchitectStalledNotice, Role: claim.RoleArchitect, Reason: reason}, at)
	if err != nil {
		t.Fatalf("encode the historical controller row: %v", err)
	}
	if _, err := DecodeOutboxPayload(row); err != nil {
		t.Fatalf("decode the historical controller row: %v", err)
	}
	if _, err := NewOutboxRow("LEGION-208", ControllerNotice{Kind: ArchitectStalledNotice, Role: claim.RoleArchitect}, at); err == nil {
		t.Fatalf("a wake carrying no reason is taken, and a controller reading it would learn nothing of which arm raised it")
	}
	if _, err := NewOutboxRow("LEGION-208", Notice{Kind: ArchitectStalledNotice, Role: claim.RoleArchitect, Reason: reason}, at); err != nil {
		t.Fatalf("the new architect notice is refused: %v", err)
	}
}

// State names the three distinct arms in words.
func TestEachArchitectWakeArmSaysWordsOfItsOwn(t *testing.T) {
	said := map[string]ArchitectStallArm{}
	for _, arm := range []ArchitectStallArm{ArchitectTookNothing, ArchitectClaimUnreachable, ArchitectSlowBeforeGate} {
		words := arm.Words()
		if words == "" || words == string(arm) {
			t.Fatalf("the %s arm says %q, want words a person reads rather than the value the mark is keyed by", arm, words)
		}
		if strings.ContainsAny(words, ":;") {
			t.Fatalf("the %s arm says %q, which carries the punctuation the reason puts after it", arm, words)
		}
		if other, twice := said[words]; twice {
			t.Fatalf("the %s arm says what the %s arm says, %q: two arms a controller cannot tell apart", arm, other, words)
		}
		said[words] = arm
	}
}

// The batched read of the architects' phases rows carries the moment each entry was raised and
// whether a resume raised it beside its number (ArchitectEntries): the admission pass weighs the
// number, reads how long the architect has been owed its work from the moment, and reads whether a
// resume raised it to tell which roots past admitted its architect reach keeps, in the one
// statement it makes for the whole pass. A row no entry has been raised on reads as the zero entry
// at the zero moment, no resume's.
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
		seedAt(t, tx, raised, raised.Phase)
		seedAt(t, tx, unraised, unraised.Phase)
		seedAt(t, tx, resumed, resumed.Phase)
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: raised.Key, Role: claim.RoleArchitect, Claim: "architect",
			Entry: 4, EntryTask: "Carry the tree on.", EntryRaisedAt: at}))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: unraised.Key, Role: claim.RoleArchitect, Claim: "architect"}))
		must(t, records.PutPhase(ctx, tx, PhaseRow{Issue: resumed.Key, Role: claim.RoleArchitect, Claim: "architect",
			Entry: 5, EntryTask: "A person answered your ask ask-q; read it.", EntryRaisedAt: at,
			EntryAwaiting: &Awaiting{Ask: "ask-q", AnsweredBy: AnsweredByAsk, Since: EventMark{Seq: 4}}}))
	})
	inTx(t, st, func(tx pgx.Tx) {
		entries, err := records.ArchitectEntries(ctx, tx, []string{raised.Key, unraised.Key, resumed.Key})
		must(t, err)
		got := entries[raised.Key]
		if got.Entry != 4 || !got.RaisedAt.Equal(at) || got.Resumed {
			t.Fatalf("the architect's entry of %s = %+v, want entry 4 raised at %s, no resume's", raised.Key, got, at)
		}
		if empty := entries[unraised.Key]; empty.Entry != 0 || !empty.RaisedAt.IsZero() || empty.Resumed {
			t.Fatalf("the architect's entry of the row nothing raised = %+v, want the zero entry at the zero moment, no resume's", empty)
		}
		if mark := entries[resumed.Key]; mark.Entry != 5 || !mark.Resumed {
			t.Fatalf("the architect's entry of %s = %+v, want entry 5 read as a resume's, as the resume raises it", resumed.Key, mark)
		}
	})
}
