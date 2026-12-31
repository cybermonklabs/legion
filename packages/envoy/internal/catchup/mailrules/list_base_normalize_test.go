package mailrules

import "testing"

func TestBaseNormalizationKeepsTheWritingAlongsideItsNumber(t *testing.T) {
	entry := ListEntry{LogID: "l", Number: 3, WriteID: "current", Kind: "list"}
	for _, tc := range []struct {
		name     string
		base     LogPosition
		read     *ListBaseRead
		wantBase bool
		status   string
	}{
		{"equal", LogPosition{"l", 3}, &ListBaseRead{LogID: "l", Number: 3, Leader: true, NothingForTenMinutes: true}, true, "changed"},
		{"lower unreadable", LogPosition{"l", 2}, &ListBaseRead{LogID: "l", Number: 2, Leader: true, Unavailable: true}, true, "unavailable"},
		{"lower pending", LogPosition{"l", 2}, nil, true, "read_base"},
		{"higher pending", LogPosition{"l", 4}, nil, true, "read_last"},
		{"implausible", LogPosition{"l", 1000004}, nil, false, "changed"},
		{"older missing", LogPosition{"older", 2}, &ListBaseRead{LogID: "l", Number: 2, Leader: true, NothingForTenMinutes: true}, false, "changed"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ClassifyListBase(ListBaseFacts{LogID: "l", Finished: &entry, Base: &tc.base, BaseWrite: "saved", AtBase: tc.read})
			if got.Status != tc.status || got.BaseWrite != "saved" || (got.Base != nil) != tc.wantBase || got.Base != nil && *got.Base != tc.base {
				t.Fatalf("normalization separated the base number and writing: %+v", got)
			}
			reconciled := ReconcileList(ReconcileFacts{LogID: "l", RecordLogID: "l", Finished: &entry, Base: &tc.base, BaseWrite: "saved", AtBase: tc.read, RecordsCurrent: true, RowKnown: true, AllSlicesPlaced: true})
			if reconciled.BaseWrite != "saved" || (reconciled.Base != nil) != tc.wantBase || reconciled.Base != nil && *reconciled.Base != tc.base {
				t.Fatalf("reconciliation separated the base number and writing: %+v", reconciled)
			}
		})
	}
}

func TestAWholeListAfterAnEqualTerminalLossKeepsTheGap(t *testing.T) {
	entry := List{LogID: "l", Name: 2, WriteID: "end", Kind: "session_end"}
	gap := Gap{ID: gapOne, Kind: "lost", OpenStart: true}
	got := ChangeList(ListFacts{LogID: "l", Current: &entry, AllSlicesPlaced: true, BaseLost: true, Gap: &gap}, ListChange{Base: &LogPosition{"l", 2}, BaseWrite: "lost", Start: true, Whole: true}, nil)
	if !got.Write || got.Status != "stored" || got.Gap == nil || !got.Gap.OpenStart || got.List.Kind != "list" || got.List.WriteID != "" {
		t.Fatalf("the whole list hid the preceding loss or reused its writing: %+v", got)
	}
}

func TestAHeartbeatNamesTheStableWriteOverARenewalAndHandover(t *testing.T) {
	for _, tc := range []struct {
		name string
		list *List
		want string
	}{
		{"no list", nil, ""},
		{"list", &List{Kind: "list", WriteID: "first"}, "first"},
		{"handover", &List{Kind: "handover", WriteID: "handover", OfWrite: "first"}, "first"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := HeartbeatListWrite(tc.list); got != tc.want {
				t.Fatalf("heartbeat names %q, want %q", got, tc.want)
			}
		})
	}
}

func TestAHeartbeatNamesOnlyACountingList(t *testing.T) {
	for _, tc := range []struct {
		name string
		list *List
		seq  uint64
		id   string
	}{
		{"absent", nil, 0, ""},
		{"own end", &List{Name: 10, WriteID: "end", Kind: "session_end"}, 0, ""},
		{"move end", &List{Name: 10, WriteID: "end", Kind: "move_end"}, 0, ""},
		{"previous stay", &List{Name: 10, WriteID: "old", Kind: "list", BeforeMove: true}, 0, ""},
		{"handover of own end", &List{Name: 10, OfList: 7, WriteID: "handover", OfWrite: "end", Kind: "handover", OwnEnd: true}, 0, ""},
		{"handover without topics", &List{Name: 10, OfList: 7, WriteID: "handover", OfWrite: "old", Kind: "handover", TopicsMissing: true}, 0, ""},
		{"empty counting list", &List{Name: 10, WriteID: "empty", Kind: "list"}, 10, "empty"},
		{"handover", &List{Name: 10, OfList: 7, WriteID: "handover", OfWrite: "old", Kind: "handover"}, 7, "old"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			seq, write := HeartbeatListSequence(tc.list), HeartbeatListWrite(tc.list)
			if tc.seq == 0 {
				if seq != nil || write != "" {
					t.Fatalf("a terminal list was advertised: %v, %q", seq, write)
				}
			} else if seq == nil || *seq != tc.seq || write != tc.id {
				t.Fatalf("the counting list was hidden: %v, %q", seq, write)
			}
		})
	}
}
