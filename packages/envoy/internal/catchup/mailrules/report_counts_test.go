package mailrules

import "testing"

func TestTheFirstWaitingNumber(t *testing.T) {
	index := MailboxIndex{Numbers: []uint64{4, 7, 9, 12}, Before: 3, Newest: 12}
	facts := func(change func(*WaitingFacts)) WaitingFacts {
		f := WaitingFacts{Known: true, MailboxCurrent: true, Place: 3, StoreFirst: 1, Index: index}
		change(&f)
		return f
	}
	for _, tc := range []struct {
		name  string
		facts WaitingFacts
		above uint64
		seq   uint64
	}{
		{"above the place", facts(func(f *WaitingFacts) { f.Place = 4 }), 0, 7},
		{"above what the host has", facts(func(*WaitingFacts) {}), 7, 9},
		{"the host has less than the place", facts(func(f *WaitingFacts) { f.Place = 9 }), 4, 12},
		{"the host has all", facts(func(*WaitingFacts) {}), 12, 0},
		{"all is handled", facts(func(f *WaitingFacts) { f.Place = 12 }), 0, 0},
		{"a refused number", facts(func(f *WaitingFacts) { f.Refused = []uint64{4, 7} }), 0, 9},
		{"below the first number of the store", facts(func(f *WaitingFacts) { f.StoreFirst = 8 }), 0, 9},
		{"all have ended", facts(func(f *WaitingFacts) { f.StoreFirst = 13 }), 0, 0},
		{"a noted loss", facts(func(f *WaitingFacts) { f.Noted = []NumberRange{{3, 6}, {9, 9}} }), 0, 7},
		{"a row that does not reach down to the place", facts(func(f *WaitingFacts) { f.Place = 1 }), 0, 4},
		{"numbers of another mailbox", facts(func(f *WaitingFacts) { f.MailboxCurrent = false }), 0, 0},
		{"unread", WaitingFacts{Index: index}, 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if seq, found := FirstWaiting(tc.facts, tc.above); seq != tc.seq || found != (tc.seq != 0) {
				t.Fatalf("got %d, %t, want %d", seq, found, tc.seq)
			}
		})
	}
}

func TestWhatAProgramHoldsWithoutAConfirmation(t *testing.T) {
	facts := WaitingFacts{Known: true, MailboxCurrent: true, Place: 3, Index: MailboxIndex{Numbers: []uint64{4, 7, 9, 12}, Before: 3, Newest: 12}, Refused: []uint64{7}}
	further := facts
	further.Place = 1
	for _, tc := range []struct {
		name    string
		facts   WaitingFacts
		highest uint64
		want    WaitingCount
	}{
		{"none", facts, 0, WaitingCount{Known: true}},
		{"what is handled", facts, 3, WaitingCount{Known: true}},
		{"some", facts, 9, WaitingCount{Known: true, Count: 2}},
		{"all", facts, 12, WaitingCount{Known: true, Count: 3}},
		{"some that the row does not list", further, 2, WaitingCount{Known: true, IsLeast: true}},
		{"nothing above the place of a row that does not list all", further, 1, WaitingCount{Known: true}},
		{"unread", WaitingFacts{}, 9, WaitingCount{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := HeldByProgram(tc.facts, tc.highest); got != tc.want {
				t.Fatalf("got %+v, want %+v", got, tc.want)
			}
		})
	}
}
