package mailrules

import (
	"reflect"
	"testing"
)

func TestAPageNamesWhatItCouldNotRead(t *testing.T) {
	start := Position{3, "l", 30}
	gap := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", LastLost: 5, Since: 100}
	steps := []PageStep{{Position: Position{5, "l", 50}, Before: 3, Disposition: "lost", Gap: &gap}, {Position: Position{8, "l", 80}, Before: 5, Disposition: "copy", AnswerBytes: 100}}
	stretch, err := NewStretch("a", "m", start, Position{8, "l", 80}, steps, true)
	if err != nil {
		t.Fatal(err)
	}
	steps[1].Before = 0
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", EnvelopeBytes: 100, RetryAfterMS: 5000}, []Stretch{stretch})
	if err != nil || page.More || page.RetryAfterMS != 0 || len(page.Gaps) != 1 || len(page.Copies) != 1 || page.Through[0].Position.Seq != 8 {
		t.Fatalf("got %+v, %v", page, err)
	}
	if got := stretch.Missing(); !reflect.DeepEqual(got, []uint64{5}) {
		t.Fatalf("missing %v", got)
	}
	for _, tc := range []struct {
		name    string
		steps   []PageStep
		through Position
	}{
		{"unspoken missing copy", []PageStep{{Position: Position{8, "l", 80}, Before: 5, Disposition: "copy"}}, Position{8, "l", 80}},
		{"jump at end", []PageStep{{Position: Position{5, "l", 50}, Before: 3, Disposition: "hidden"}}, Position{8, "l", 80}},
		{"loss without gap", []PageStep{{Position: Position{5, "l", 50}, Before: 3, Disposition: "lost"}}, Position{5, "l", 50}},
		{"nonpositive", []PageStep{{Position: Position{3, "l", 30}, Before: 3, Disposition: "copy"}}, Position{3, "l", 30}},
		{"unknown judgement", []PageStep{{Position: Position{5, "l", 50}, Before: 3, Disposition: "unknown"}}, Position{5, "l", 50}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if _, err := NewStretch("a", "m", start, tc.through, tc.steps, true); err == nil {
				t.Fatal("constructed a page with an unaccounted step")
			}
		})
	}
	if _, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", RetryAfterMS: 5000}, []Stretch{{}}); err == nil {
		t.Fatal("zero stretch counted as proof")
	}
}

func TestMissingNumbersAfterOnePlace(t *testing.T) {
	index := MailboxIndex{Numbers: []uint64{4, 9, 12}, Before: 2, Newest: 12}
	for _, tc := range []struct {
		after    uint64
		want     []uint64
		complete bool
	}{{2, []uint64{4, 9, 12}, true}, {4, []uint64{9, 12}, true}, {7, []uint64{9, 12}, true}, {12, nil, true}, {0, []uint64{4, 9, 12}, false}} {
		got := MissingAfter(index, tc.after)
		if !reflect.DeepEqual(got.Numbers, tc.want) || got.Complete != tc.complete {
			t.Fatalf("after %d: %+v", tc.after, got)
		}
	}
	if got := MissingAfter(MailboxIndex{Numbers: []uint64{9, 4}, Newest: 9}, 0); got.Complete || len(got.Numbers) != 0 {
		t.Fatalf("bad index used: %+v", got)
	}
}

func TestAPageHasMoreOrAWaitButNeverBoth(t *testing.T) {
	makeStretch := func(session string, n, bytes int, end bool) Stretch {
		steps := make([]PageStep, n)
		for i := range steps {
			steps[i] = PageStep{Position: Position{uint64(i + 1), "l", uint64(i + 1)}, Before: uint64(i), Disposition: "copy", AnswerBytes: bytes}
		}
		s, err := NewStretch(session, "m", Position{}, Position{uint64(n), "l", uint64(n)}, steps, end)
		if err != nil {
			t.Fatal(err)
		}
		return s
	}
	for _, tc := range []struct {
		name               string
		n, bytes, envelope int
		end                bool
		own                string
		copies             int
		more               bool
		retry              int64
	}{
		{"100 copies", 101, 1, 0, true, "a", 100, true, 0},
		{"wire bound", 2, 524288, 0, true, "a", 2, false, 0},
		{"one byte above", 2, 524288, 1, true, "a", 1, true, 0},
		{"not fetched", 1, 100, 0, false, "a", 1, false, 5000},
		{"own not reached", 1, 100, 0, true, "own", 1, false, 5000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			page, err := BuildPage(PageFacts{Own: tc.own, MailboxID: "m", EnvelopeBytes: tc.envelope, RetryAfterMS: 5000}, []Stretch{makeStretch("a", tc.n, tc.bytes, tc.end)})
			if err != nil || len(page.Copies) != tc.copies || page.More != tc.more || page.RetryAfterMS != tc.retry {
				t.Fatalf("got %+v, %v", page, err)
			}
		})
	}
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", Reach: 3, RetryAfterMS: 6000}, []Stretch{makeStretch("a", 2, 1, true)})
	if err != nil || page.RetryAfterMS != 6000 {
		t.Fatalf("reach was ignored: %+v %v", page, err)
	}
	if _, err := BuildPage(PageFacts{Own: "a", MailboxID: "m", EnvelopeBytes: 1048577, RetryAfterMS: 5000}, nil); err == nil {
		t.Fatal("oversized envelope accepted")
	}
}

func TestOwnMailWaitsAtMostOneMinute(t *testing.T) {
	for _, tc := range []struct {
		at                    int64
		drained, passed, want bool
	}{{59999, false, false, false}, {60000, false, false, true}, {10, true, false, false}, {10, true, true, true}} {
		if got := OwnMailReady(tc.at, []InheritedWait{{TakenAt: 0, Drained: tc.drained, Passed: tc.passed}}); got != tc.want {
			t.Fatalf("at %d: %v", tc.at, got)
		}
	}
}

func TestAFirstGapCanAdvanceThroughWithoutALogNumber(t *testing.T) {
	gap := Gap{ID: gapOne, Kind: "lost", Session: "a", MailboxID: "m", Since: 100}
	first, err := NewStretch("a", "m", Position{}, Position{Seq: 1}, []PageStep{{Position: Position{Seq: 1}, Disposition: "fanout_gap", Gap: &gap}}, true)
	if err != nil {
		t.Fatal(err)
	}
	page, err := BuildPage(PageFacts{Own: "a", MailboxID: "m"}, []Stretch{first})
	if err != nil || len(page.Through) != 1 || page.Through[0].Position != (Position{Seq: 1}) || len(page.Gaps) != 1 || page.More || page.RetryAfterMS != 0 {
		t.Fatalf("first gap: %+v, %v", page, err)
	}
	next, err := NewStretch("a", "m", page.Through[0].Position, Position{2, "l", 7}, []PageStep{{Position: Position{2, "l", 7}, Before: 1, Disposition: "copy"}}, true)
	if err != nil {
		t.Fatal(err)
	}
	page, err = BuildPage(PageFacts{Own: "a", MailboxID: "m"}, []Stretch{next})
	if err != nil || len(page.Copies) != 1 || page.Through[0].Position != (Position{2, "l", 7}) {
		t.Fatalf("mail after first gap: %+v, %v", page, err)
	}
	if _, err := NewStretch("a", "m", Position{}, Position{LogID: "l", LogSeq: 7}, nil, true); err == nil {
		t.Fatal("zero mailbox number accepted a positive log number")
	}
	if _, err := NewStretch("a", "m", Position{}, Position{Seq: 1}, []PageStep{{Position: Position{Seq: 1}, Disposition: "copy"}}, true); err == nil {
		t.Fatal("ordinary copy without its source log number was accepted")
	}
}
