package mailrules

import (
	"reflect"
	"testing"
)

func TestARetainedListAdoptsTheNewLogOnlyAfterItsRecordGap(t *testing.T) {
	for _, kind := range []string{"list", "session_end", "handover"} {
		t.Run(kind, func(t *testing.T) {
			old := ListEntry{LogID: "old", Number: 30, FirstNumber: 20, WriteID: "saved", Before: 10, BeforeID: "before", Count: 5, Kind: kind, OfList: 15}
			retained := old
			retained.LogID = "new"
			wanted := &WholeWanted{Above: LogPosition{"old", 40}, Since: 100}
			f := ListIdentityFacts{LogID: "new", RecordLogID: "old", Finished: old, AtFinished: &retained, WholeWanted: wanted}
			first := RecoverListIdentity(f)
			if first.Status != "record_gap" || first.RecordLogID != "new" || first.Entry != nil || first.WholeWanted == nil || !first.WholeWanted.Every || first.WholeWanted.Above != (LogPosition{}) {
				t.Fatalf("copy was exposed before its record gap: %+v", first)
			}
			if retry := RecoverListIdentity(f); !reflect.DeepEqual(retry, first) {
				t.Fatalf("unconfirmed record write changed the next action: %+v", retry)
			}
			f.RecordLogID, f.WholeWanted = "new", first.WholeWanted
			second := RecoverListIdentity(f)
			if second.Status != "adopt_copy" || second.RecordLogID != "" || second.Entry == nil || !reflect.DeepEqual(*second.Entry, retained) || second.WholeWanted == nil || !second.WholeWanted.Every {
				t.Fatalf("stop after record gap rewrote the log or repeated the gap: %+v", second)
			}
			f.Finished, f.WholeWanted = *second.Entry, second.WholeWanted
			if done := RecoverListIdentity(f); done.Status != "current" || done.Entry != nil || done.RecordLogID != "" {
				t.Fatalf("adoption repeated: %+v", done)
			}
			if old.LogID != "old" || wanted.Above != (LogPosition{"old", 40}) || wanted.Every {
				t.Fatal("adoption changed input facts")
			}
		})
	}
}

func TestListIdentityAdoptionRequiresTheSameEntryAtTheSameNumber(t *testing.T) {
	old := ListEntry{LogID: "old", Number: 30, WriteID: "saved", Count: 5, Kind: "list"}
	for _, entry := range []*ListEntry{nil, {LogID: "new", Number: 30, WriteID: "other", Count: 5}, {LogID: "new", Number: 31, WriteID: "saved", Count: 5}, {LogID: "old", Number: 30, WriteID: "saved", Count: 5}} {
		got := RecoverListIdentity(ListIdentityFacts{LogID: "new", RecordLogID: "new", Finished: old, AtFinished: entry})
		if got.Status != "repair" || got.Entry != nil || got.RecordLogID != "" {
			t.Fatalf("unproved retained entry was adopted: %+v", got)
		}
	}
}

func TestListReconciliationDoesNotRepeatTheRetainedEntrysRecordGap(t *testing.T) {
	for _, kind := range []string{"list", "session_end", "handover"} {
		t.Run(kind, func(t *testing.T) {
			saved := ListEntry{LogID: "old", Number: 30, FirstNumber: 20, WriteID: "saved", Count: 5, Kind: kind, OfList: 15}
			retained := saved
			retained.LogID = "new"
			facts := ReconcileFacts{LogID: "new", RecordLogID: "old", Finished: &saved, AtFinished: &retained, Newest: &retained, NewestRead: true, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true}
			first := ReconcileList(facts)
			if first.Status != "take_over" || !first.Gap || first.Entry == nil || !reflect.DeepEqual(*first.Entry, retained) {
				t.Fatalf("retained entry was rewritten or hid its gap: %+v", first)
			}
			facts.RecordLogID = "new"
			second := ReconcileList(facts)
			if second.Status != "take_over" || second.Gap || second.Entry == nil || !reflect.DeepEqual(*second.Entry, retained) {
				t.Fatalf("stop between the record and copy repeated the gap: %+v", second)
			}
			rewrite := BeforeListRewrite(LandingFacts{LogID: "new", RecordLogID: "new", Finished: saved, Landing: &retained, LogLast: 30})
			if rewrite.Take == nil || rewrite.Gap || rewrite.Rewrite != nil {
				t.Fatalf("landing bypassed the record's new identity: %+v", rewrite)
			}
		})
	}
}

func TestAListIdentityRetryKeepsANewLogLossBesideEvery(t *testing.T) {
	saved := ListEntry{LogID: "old", Number: 30, WriteID: "saved", Kind: "list"}
	retained := saved
	retained.LogID = "new"
	wanted := &WholeWanted{Above: LogPosition{"new", 40}, Every: true, Since: 100}
	got := RecoverListIdentity(ListIdentityFacts{LogID: "new", RecordLogID: "new", Finished: saved, AtFinished: &retained, WholeWanted: wanted})
	if got.Status != "adopt_copy" || !reflect.DeepEqual(got.WholeWanted, wanted) || got.WholeWanted == wanted {
		t.Fatalf("identity retry erased a loss under its new log: %+v", got)
	}
}
