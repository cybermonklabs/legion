package mailrules

import "testing"

func TestWhichListIsTheFirstAfterAMove(t *testing.T) {
	base := MoveFacts{Move: 7, LogID: "l", Start: LogPosition{"l", 100}, StartKnown: true, LogFirst: 101, Newest: Position{9, "old", 80}}
	for _, tc := range []struct {
		name                 string
		change               func(*MoveFacts)
		first, set, gap, old bool
		from                 uint64
	}{
		{"first", nil, true, true, false, true, 100},
		{"list wins over open record", func(f *MoveFacts) {
			f.LastMove = 7
			f.LastFrom = &LogPosition{"l", 100}
			f.RecordMove = 7
			f.FirstListOpen = true
		}, false, false, false, true, 100},
		{"stopped before list", func(f *MoveFacts) { f.RecordMove = 7; f.FirstListOpen = true }, true, false, false, true, 100},
		{"record took move", func(f *MoveFacts) { f.RecordMove = 7 }, false, false, true, true, 0},
		{"copy took move", func(f *MoveFacts) { f.CopyMove = 7 }, false, false, true, true, 0},
		{"host took move", func(f *MoveFacts) { f.Saved = &MoveSaved{7, "l"} }, false, false, true, false, 0},
		{"host under old log", func(f *MoveFacts) { f.Saved = &MoveSaved{7, "old"} }, true, true, false, false, 100},
		{"earlier host move", func(f *MoveFacts) { f.Saved = &MoveSaved{5, "l"} }, true, true, false, true, 100},
		{"expired start", func(f *MoveFacts) { f.LogFirst = 102 }, true, true, true, true, 100},
		{"other log", func(f *MoveFacts) { f.Start.LogID = "old" }, true, true, true, true, 100},
		{"unknown start", func(f *MoveFacts) { f.StartKnown = false }, true, true, true, true, 100},
		{"start before the first number of the log", func(f *MoveFacts) { f.Start.LogSeq = 0; f.LogFirst = 1 }, true, true, false, true, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := base
			if tc.change != nil {
				tc.change(&f)
			}
			got := FirstListAfterMove(f)
			if got.First != tc.first || got.SetPlace != tc.set || got.Gap != tc.gap || got.GetsOldTopics != tc.old {
				t.Fatalf("got %+v", got)
			}
			if tc.first || tc.from != 0 {
				if got.From == nil || *got.From != (LogPosition{f.Start.LogID, tc.from}) {
					t.Fatalf("start lost: %+v", got)
				}
			} else if got.From != nil {
				t.Fatalf("return reused start: %+v", got)
			}
			if tc.set && (got.Place.Seq != 9 || got.Place.LogSeq != f.Start.LogSeq || got.Place.LogID != f.Start.LogID) {
				t.Fatalf("wrong initial place: %+v", got)
			}
		})
	}
}

func TestAMoveThatCannotBeRead(t *testing.T) {
	zero, seven, five := uint64(0), uint64(7), uint64(5)
	for _, tc := range []struct {
		name, state  string
		token        *uint64
		came, left   uint64
		allow, alarm bool
	}{
		{"never moved unread", "unread", &zero, 0, 0, true, false},
		{"matching list unread", "unread", &seven, 7, 0, true, false},
		{"earlier move back unread", "unread", &seven, 7, 5, true, false},
		{"matching move back unread", "unread", &seven, 7, 7, false, false},
		{"stale token", "unread", &five, 7, 0, false, false},
		{"move back newer", "unread", &seven, 7, 8, false, false},
		{"missing token", "unread", nil, 0, 0, false, false},
		{"open", "open", &zero, 0, 0, false, false},
		{"unknown", "unknown", &zero, 0, 0, false, true},
		{"missing moved record", "missing", &seven, 7, 0, false, true},
		{"missing never moved", "missing", &zero, 0, 0, true, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := MoveAccess(MoveAccessFacts{State: tc.state, PathChange: tc.token, LastCameBy: tc.came, LastLeftBy: tc.left})
			if got.Serve != tc.allow || got.Alarm != tc.alarm {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestAnEmptyMailboxAfterAMoveStartsAtZero(t *testing.T) {
	got := FirstListAfterMove(MoveFacts{Move: 7, LogID: "l", Start: LogPosition{"l", 100}, StartKnown: true, LogFirst: 90})
	if !got.First || !got.SetPlace || got.Place.Seq != 0 || got.Place.LogSeq != 0 || got.From == nil || *got.From != (LogPosition{"l", 100}) {
		t.Fatalf("empty mailbox place: %+v", got)
	}
	if _, err := NewStretch("a", "m", 0, got.Place, got.Place, nil, StretchComplete, nil, nil); err != nil {
		t.Fatalf("initial place cannot be read: %v", err)
	}
}
