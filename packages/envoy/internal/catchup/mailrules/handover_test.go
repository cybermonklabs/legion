package mailrules

import (
	"reflect"
	"testing"
)

func TestTheEndOfTheChainReadsAndNobodyElse(t *testing.T) {
	t.Parallel()
	chain := []HandoverNode{{Session: "a", Number: 1, To: "b", Known: true, OnNewPath: true}, {Session: "b", Number: 2, To: "c", Known: true, OnNewPath: true}, {Session: "c", Number: 3, Known: true, OnNewPath: true}}
	got := FollowHandovers("a", chain)
	if got.End != "c" || !got.Known || !reflect.DeepEqual(got.Places, []uint64{1, 2, 3}) {
		t.Fatalf("chain %+v", got)
	}
	chain[1].Number = 1
	if got := FollowHandovers("a", chain); got.End != "" || !got.Known {
		t.Fatalf("older link counted %+v", got)
	}
	chain[1].Number = 2
	chain[2].OnNewPath = false
	if got := FollowHandovers("a", chain); got.End != "" {
		t.Fatalf("old path counted %+v", got)
	}
	chain[2].OnNewPath = true
	chain[2].To = "a"
	if got := FollowHandovers("a", chain); got.End != "" {
		t.Fatalf("circle counted %+v", got)
	}
	if got := FollowHandovers("a", chain[:1]); got.Known {
		t.Fatalf("unread was no chain %+v", got)
	}
	for _, tc := range []struct {
		name       string
		f          ReplacementFacts
		status, by string
	}{
		{"no owner proof", ReplacementFacts{Chain: ChainEnd{Known: true, End: "other"}, Live: true}, "unknown", ""},
		{"unread owner", ReplacementFacts{Proof: "unread"}, "try_again", ""},
		{"open move", ReplacementFacts{Proof: "same", Move: "open"}, "unknown", ""},
		{"old path", ReplacementFacts{Proof: "same", Move: "old"}, "unknown", ""},
		{"live", ReplacementFacts{Proof: "same", Move: "new", Live: true, Chain: ChainEnd{Known: true}}, "later", ""},
		{"unread presence", ReplacementFacts{Proof: "same", Move: "new", PresenceUnread: true, Chain: ChainEnd{Known: true}}, "later", ""},
		{"held", ReplacementFacts{Proof: "same", Move: "new", Chain: ChainEnd{Known: true, End: "other"}}, "held", "other"},
		{"taken", ReplacementFacts{Proof: "same", Move: "new", Asker: "c", Chain: ChainEnd{Known: true, End: "c"}, HandoverStored: true}, "taken", ""},
		{"not stored", ReplacementFacts{Proof: "same", Move: "new", Asker: "c", Chain: ChainEnd{Known: true, End: "c"}}, "write", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := JudgeReplacement(tc.f)
			if got.Status != tc.status || got.By != tc.by {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestAReplacementIsHeldOnlyByAnotherSuccessor(t *testing.T) {
	t.Parallel()
	ordinary := []HandoverNode{{Session: "a", Number: 10, Known: true, OnNewPath: true}}
	replacedBy := func(to string) []HandoverNode {
		return []HandoverNode{{Session: "a", Number: 12, To: to, Known: true, OnNewPath: true}, {Session: to, Number: 11, Known: true, OnNewPath: true}}
	}
	for _, tc := range []struct {
		name  string
		nodes []HandoverNode
		facts ReplacementFacts
		want  ReplacementDecision
	}{
		{"ordinary_gone", ordinary, ReplacementFacts{}, ReplacementDecision{Status: "write"}},
		{"ordinary_live", ordinary, ReplacementFacts{Live: true}, ReplacementDecision{Status: "later"}},
		{"ordinary_presence_unread", ordinary, ReplacementFacts{PresenceUnread: true}, ReplacementDecision{Status: "later"}},
		{"another_successor_of_a_gone_session", replacedBy("c"), ReplacementFacts{}, ReplacementDecision{Status: "held", By: "c"}},
		{"another_successor_of_a_live_session", replacedBy("c"), ReplacementFacts{Live: true}, ReplacementDecision{Status: "held", By: "c"}},
		{"the_askers_stored_handover", replacedBy("b"), ReplacementFacts{HandoverStored: true}, ReplacementDecision{Status: "taken"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			facts := tc.facts
			facts.Proof, facts.Move, facts.Asker, facts.Chain = "same", "new", "b", FollowHandovers("a", tc.nodes)
			if got := JudgeReplacement(facts); got != tc.want {
				t.Fatalf("got %+v, want %+v from chain %+v", got, tc.want, facts.Chain)
			}
		})
	}
}

func TestAHandoverEndsAtAnOlderOwnList(t *testing.T) {
	t.Parallel()
	for _, number := range []uint64{10, 12, 14} {
		chain := []HandoverNode{
			{Session: "b", Number: 12, To: "a", Known: true, OnNewPath: true},
			{Session: "a", Number: number, Known: true, OnNewPath: true},
		}
		got := FollowHandovers("b", chain)
		if !got.Known || got.End != "a" || !reflect.DeepEqual(got.Places, []uint64{12, number}) {
			t.Fatalf("terminal list %d: %+v", number, got)
		}
	}
}

func TestAReplacedMailboxIsFinishedOnlyPastEveryLink(t *testing.T) {
	t.Parallel()
	presentStay, earlierStay := uint64(7), uint64(6)
	for _, tc := range []struct {
		name string
		f    MailboxFinishFacts
		want bool
	}{
		{"done", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{10, 20, 30}, Place: 9, Newest: 9, BehindKnown: true}, true},
		{"behind", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 29, Required: []uint64{10, 20, 30}, Place: 9, Newest: 9, BehindKnown: true}, false},
		{"unconfirmed", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 8, Newest: 9, BehindKnown: true}, false},
		{"loss", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Place: 9, Newest: 9, StoreChanged: true, BehindKnown: true}, false},
		{"open gap", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 9, Newest: 9, BehindKnown: true, GapsOpen: true}, false},
		{"late copy", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 9, Newest: 9, BehindKnown: true, LateOpen: true}, false},
		{"replay stretch", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 9, Newest: 9, BehindKnown: true, ReplayOpen: true}, false},
		{"unseen copy", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 9, Newest: 9, BehindKnown: true, UnseenOpen: true}, false},
		{"must ask", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 9, Newest: 9, BehindKnown: true, Now: mailKeptMS, MustAsk: []CopyQuestion{{10, 1}}}, false},
		{"must ask up to the place", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 9, Newest: 9, BehindKnown: true, Now: mailKeptMS, MustAsk: []CopyQuestion{{4, 1}}}, false},
		{"must ask for 72 hours", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 9, Newest: 9, BehindKnown: true, Now: mailKeptMS + 1, MustAsk: []CopyQuestion{{4, 1}, {9, 1}}}, true},
		{"must ask for one of two", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 9, Newest: 9, BehindKnown: true, Now: mailKeptMS + 1, MustAsk: []CopyQuestion{{4, 1}, {9, 2}}}, false},
		{"present stay mark", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 30, Newest: 30, Change: presentStay, BehindKnown: true, BehindChange: &presentStay}, false},
		{"earlier stay mark", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 30, Newest: 30, Change: presentStay, BehindKnown: true, BehindChange: &earlierStay}, true},
		{"unread mark", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 30, Newest: 30, Change: presentStay, BehindKnown: false}, false},
		{"not ours", MailboxFinishFacts{LeadsHere: false, BehindKnown: false}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := MailboxFinished(tc.f); got != tc.want {
				t.Fatalf("got %v", got)
			}
		})
	}
}

func TestAHandoverThatWentBackHoldsTheMailboxUntilFanoutPassesIt(t *testing.T) {
	t.Parallel()
	chain := FollowHandovers("a", []HandoverNode{{Session: "a", Number: 26, FirstNumber: 10, To: "b", Known: true, OnNewPath: true}, {Session: "b", Number: 20, Known: true, OnNewPath: true}})
	if chain.End != "b" || !reflect.DeepEqual(chain.Places, []uint64{26, 20}) {
		t.Fatalf("chain %+v", chain)
	}
	for fanout, want := range map[uint64]bool{25: false, 26: true} {
		if got := MailboxFinished(MailboxFinishFacts{LeadsHere: true, FanoutPassed: fanout, Required: chain.Places, BehindKnown: true}); got != want {
			t.Fatalf("fan-out at %d: finished %v, want %v", fanout, got, want)
		}
	}
}

func TestHandledElsewhereNamesWhatOthersCouldHaveDone(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		seq, place, unseen, before uint64
		own, daemon, told          bool
		want                       string
	}{
		{5, 7, 5, 0, true, false, false, "maybe"}, {6, 7, 5, 0, true, false, false, "yes"}, {8, 7, 5, 0, true, false, false, "no"},
		{6, 7, 5, 10, true, false, false, "maybe"},
		{5, 7, 5, 10, true, false, false, "maybe"}, {5, 7, 5, 10, false, false, false, "maybe"}, {5, 0, 5, 10, true, false, false, "no"},
		{5, 7, 5, 10, true, true, false, ""},
		{6, 7, 5, 0, false, false, false, "no"}, {5, 0, 5, 0, true, false, false, "no"},
		{6, 7, 5, 0, true, false, true, "maybe"}, {8, 7, 5, 0, true, false, true, "no"},
		{6, 7, 5, 0, false, false, true, "no"}, {6, 7, 5, 0, true, true, true, ""},
	} {
		record := MailboxNumbers{MailboxID: "m", OthersPlace: Position{Seq: tc.place}, OthersPassedUnseen: &UnseenCopy{Seq: tc.unseen}, MaybeUpTo: MailboxSeq{"m", tc.before}}
		if tc.told {
			record.NotedLost = []NumberRange{{tc.seq, tc.seq}}
		}
		if got := HandledElsewhere(record, Position{Seq: tc.seq}, tc.own, tc.daemon, func() bool { return false }); got != tc.want {
			t.Fatalf("%+v: %q", tc, got)
		}
	}
}

func wordsFor(record MailboxNumbers, own bool) (words []string) {
	for seq := uint64(6); seq <= 10; seq++ {
		copied := Position{Seq: seq, LogID: "l", LogSeq: 10 * seq}
		words = append(words, HandledElsewhere(record, copied, own, false, func() bool { return false }))
	}
	return words
}

func TestACopyThatIsMadeAgainIsJudgedByEachPlaceAlone(t *testing.T) {
	t.Parallel()
	record := MailboxNumbers{
		MailboxID: "m", MaybeUpTo: MailboxSeq{"m", 5},
		Place: Position{Seq: 5, LogID: "l", LogSeq: 90}, OthersPlace: Position{Seq: 5, LogID: "l", LogSeq: 70},
	}
	if got, want := wordsFor(record, true), []string{"maybe", "maybe", "no", "no", "no"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the session itself hears %q, want %q: no one else has handled what it has", got, want)
	}
	if got, want := wordsFor(record, false), []string{"maybe", "maybe", "maybe", "maybe", "no"}; !reflect.DeepEqual(got, want) {
		t.Errorf("who has replaced it hears %q, want %q", got, want)
	}
}

func TestWithoutALossNoCopyBecomesUncertain(t *testing.T) {
	t.Parallel()
	record := MailboxNumbers{MailboxID: "m", Place: Position{Seq: 7, LogID: "l", LogSeq: 70}, OthersPlace: Position{Seq: 9, LogID: "l", LogSeq: 90}}
	if got, want := wordsFor(record, true), []string{"yes", "yes", "yes", "yes", "no"}; !reflect.DeepEqual(got, want) {
		t.Errorf("the session itself hears %q, want %q", got, want)
	}
	if got, want := wordsFor(record, false), []string{"no", "no", "no", "no", "no"}; !reflect.DeepEqual(got, want) {
		t.Errorf("who has replaced it hears %q, want %q", got, want)
	}
	for _, own := range []bool{true, false} {
		if got := HandledElsewhere(record, Position{Seq: 10, LogID: "l", LogSeq: 60}, own, false, func() bool { return false }); got != "no" {
			t.Errorf("a copy that fan-out wrote late says %q where own is %v, want no: nobody has handled it", got, own)
		}
	}
}

func TestAHandoverThatGoesBackKeepsItsPlaceInTheChain(t *testing.T) {
	t.Parallel()
	first := ListEntry{LogID: "l", Number: 10, WriteID: "a-to-b", OfList: 4, OfWrite: "a", Count: 2, Kind: "handover"}
	finished := BeginListWrite(NewListWriteFacts{LogID: "l", LogLast: 24, Finished: first, Kind: "handover", WriteID: "renewal", Renewal: true}).Entry
	finished.Number = 25
	facts := LandingFacts{LogID: "l", RecordLogID: "l", Finished: finished, Landing: &first, LogLast: 22, Fanout: LogPosition{"l", 25}, Row: LogPosition{"l", 25}, RowID: "renewal"}
	waiting := BeforeListRewrite(facts)
	if waiting.Send || waiting.ReadFirst != nil || waiting.LogBehind != 3 || waiting.Writing.Entry.FirstNumber != 10 {
		t.Fatalf("the number was judged before the log had passed it: %+v", waiting)
	}
	facts.LogLast = 25
	unread := BeforeListRewrite(facts)
	if unread.Send || unread.ReadFirst == nil || *unread.ReadFirst != (LogPosition{"l", 10}) {
		t.Fatalf("the first number was guessed: %+v", unread)
	}
	facts.AtFirst = &ListBaseRead{LogID: "l", Number: 10, First: 1, Leader: true, SessionMatches: true, Entry: &first}
	back := BeforeListRewrite(facts)
	if !back.Send || back.ReadFirst != nil || back.Writing.Entry.FirstNumber != 10 || back.Writing.Entry.OfList != 4 || back.Writing.Entry.OfWrite != "a" {
		t.Fatalf("the handover lost its first number: %+v", back)
	}
	landed := back.Writing.Entry
	landed.Number = 26
	chain := []HandoverNode{{Session: "a", Number: landed.Number, FirstNumber: landed.FirstNumber, To: "b", Known: true, OnNewPath: true}, {Session: "b", Number: 20, To: "c", Known: true, OnNewPath: true}, {Session: "c", Number: 21, Known: true, OnNewPath: true}}
	if got := FollowHandovers("a", chain); got.End != "c" {
		t.Fatalf("the chain ends at %+v", got)
	}
}

func TestAnotherTargetOrAnotherEndLeadsElsewhere(t *testing.T) {
	t.Parallel()
	plain, toB, toC := HandoverNode{OnNewPath: true}, HandoverNode{OnNewPath: true, To: "b"}, HandoverNode{OnNewPath: true, To: "c"}
	moved := HandoverNode{}
	for _, tc := range []struct {
		name              string
		finished, writing HandoverNode
		want              bool
	}{
		{"a renewed handover", HandoverNode{OnNewPath: true, To: "b", Number: 5}, HandoverNode{OnNewPath: true, To: "b", Number: 9}, false},
		{"another list of a session that leads nowhere", plain, plain, false},
		{"a first handover", plain, toB, true},
		{"a handover to another session", toB, toC, true},
		{"a wake", toB, plain, true},
		{"an end by a move", plain, moved, true},
		{"a list after an end by a move", moved, plain, true},
		{"a second end by a move", moved, moved, false},
	} {
		if got := LeadsElsewhere(tc.finished, tc.writing); got != tc.want {
			t.Errorf("%s: got %v", tc.name, got)
		}
	}
}

func TestTwoHandoversThatGoBackInTheOtherOrderKeepTheirPlaces(t *testing.T) {
	t.Parallel()
	goesBack := func(finished ListEntry, last uint64) ListEntry {
		t.Helper()
		got := BeforeListRewrite(LandingFacts{LogID: "l", RecordLogID: "l", Finished: finished, LogLast: last, AtFirst: &ListBaseRead{LogID: "l", Number: firstNumber(finished), First: 1, Leader: true, NothingForTenMinutes: true}})
		if !got.Send {
			t.Fatalf("the handover %s was not sent: %+v", finished.WriteID, got)
		}
		landed := got.Writing.Entry
		landed.Number = last + 1
		return landed
	}
	node := func(session, to string, entry ListEntry) HandoverNode {
		return HandoverNode{Session: session, Number: entry.Number, FirstNumber: entry.FirstNumber, To: to, Known: true, OnNewPath: true}
	}
	aToB := goesBack(ListEntry{LogID: "l", Number: 10, WriteID: "a-to-b", OfList: 4, OfWrite: "a", Count: 2, Kind: "handover"}, 25)
	bToC := goesBack(ListEntry{LogID: "l", Number: 20, WriteID: "b-to-c", OfList: 11, OfWrite: "b", Count: 2, Kind: "handover"}, 26)
	aToB = goesBack(aToB, 27)
	got := FollowHandovers("a", []HandoverNode{node("a", "b", aToB), node("b", "c", bToC), node("c", "", ListEntry{Number: 21})})
	if got.End != "c" || !reflect.DeepEqual(got.Places, []uint64{28, 27, 21}) {
		t.Fatalf("the chain ends at %+v", got)
	}
}

func TestAHandoverKeepsOnlyANumberThatIsStillItsOwn(t *testing.T) {
	t.Parallel()
	once := ListEntry{LogID: "l", Number: 10, WriteID: "handover", OfList: 4, OfWrite: "list", Count: 2, Kind: "handover"}
	renewed := once
	renewed.Number, renewed.FirstNumber, renewed.WriteID, renewed.FirstWrite = 25, 10, "renewal", "handover"
	stranger := ListEntry{LogID: "l", Number: 10, WriteID: "stranger", Kind: "list"}
	at := func(read ListBaseRead) *ListBaseRead {
		read.LogID, read.Number, read.First, read.Leader = "l", 10, max(read.First, 1), true
		return &read
	}
	for _, tc := range []struct {
		name string
		read *ListBaseRead
		want uint64
		asks bool
	}{
		{"its first writing stands", at(ListBaseRead{SessionMatches: true, Entry: &once}), 10, false},
		{"nothing stands", at(ListBaseRead{NothingForTenMinutes: true}), 10, false},
		{"below the log", at(ListBaseRead{First: 11}), 10, false},
		{"another entry of the session", at(ListBaseRead{SessionMatches: true, Entry: &stranger}), 0, false},
		{"an entry of another session", at(ListBaseRead{Entry: &once}), 0, false},
		{"another subject", at(ListBaseRead{OtherSubject: true}), 0, false},
		{"unread", nil, 0, true},
		{"unavailable", at(ListBaseRead{Unavailable: true}), 0, true},
		{"nothing for less than ten minutes", at(ListBaseRead{}), 0, true},
		{"another number", &ListBaseRead{LogID: "l", Number: 9, First: 1, Leader: true, NothingForTenMinutes: true}, 0, true},
		{"another log", &ListBaseRead{LogID: "old", Number: 10, First: 1, Leader: true, NothingForTenMinutes: true}, 0, true},
		{"a follower", &ListBaseRead{LogID: "l", Number: 10, First: 1, NothingForTenMinutes: true}, 0, true},
	} {
		for name, finished := range map[string]ListEntry{"once": once, "renewed": renewed} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				got := BeforeListRewrite(LandingFacts{LogID: "l", RecordLogID: "l", Finished: finished, LogLast: 30, AtFirst: tc.read})
				checkFirstNumber(t, got, tc.want, tc.asks, LogPosition{"l", 10})
				if got.Writing.Entry.OfList != 4 {
					t.Fatalf("the repeated list lost its number under the same log: %+v", got)
				}
			})
		}
	}
}

func TestAHandoverUnderANewLogKeepsASharedNumber(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, previous string
		known          bool
		through, want  uint64
		asks           bool
	}{
		{"shared", "old", true, 10, 10, false},
		{"above through", "old", true, 9, 0, false},
		{"an older identity", "between", true, 90, 0, false},
		{"no identity before", "", true, 90, 0, false},
		{"unread", "", false, 0, 0, true},
	} {
		for name, finished := range map[string]ListEntry{
			"once":    {LogID: "old", Number: 10, WriteID: "handover", OfList: 4, OfWrite: "list", Count: 2, Kind: "handover"},
			"renewed": {LogID: "old", Number: 95, FirstNumber: 10, WriteID: "renewal", FirstWrite: "handover", OfList: 4, OfWrite: "list", Count: 3, Kind: "handover"},
		} {
			t.Run(tc.name+"/"+name, func(t *testing.T) {
				got := BeforeListRewrite(LandingFacts{LogID: "new", RecordLogID: "new", Finished: finished, LogLast: 90, PreviousRead: tc.known, PreviousLogID: tc.previous, Through: tc.through})
				checkFirstNumber(t, got, tc.want, tc.asks, LogPosition{"old", 10})
				if got.Writing.Entry.OfList != 0 || got.Writing.Entry.OfWrite != "list" {
					t.Fatalf("the repeated list kept its old number or lost its writing: %+v", got)
				}
			})
		}
	}
}

func checkFirstNumber(t *testing.T, got LandingDecision, want uint64, asks bool, position LogPosition) {
	t.Helper()
	if asks {
		if got.Send || got.ReadFirst == nil || *got.ReadFirst != position {
			t.Fatalf("a missing fact was guessed: %+v", got)
		}
		return
	}
	if !got.Send || got.ReadFirst != nil || got.Writing.Entry.FirstNumber != want {
		t.Fatalf("got %+v, want the first number %d", got, want)
	}
}

func TestOnlyAHandoverKeepsItsFirstNumberWhenItGoesBack(t *testing.T) {
	t.Parallel()
	for _, kind := range []string{"list", "session_end", "move_end"} {
		got := BeforeListRewrite(LandingFacts{LogID: "l", RecordLogID: "l", Finished: ListEntry{LogID: "l", Number: 25, FirstNumber: 10, WriteID: "renewal", FirstWrite: "first", Count: 2, Kind: kind}, LogLast: 30})
		if !got.Send || got.ReadFirst != nil || got.Writing.Entry.FirstNumber != 0 || got.Writing.Entry.FirstWrite != "first" {
			t.Fatalf("%s: %+v", kind, got)
		}
	}
}

func TestAnOlderHandoverBreaksTheWay(t *testing.T) {
	t.Parallel()
	node := func(session, to string, number uint64) HandoverNode {
		return HandoverNode{Session: session, Number: number, To: to, Known: true, OnNewPath: true}
	}
	old := func(node HandoverNode) HandoverNode {
		node.OnNewPath = false
		return node
	}
	renewed := node("b", "c", 400)
	renewed.FirstNumber = 100
	for _, tc := range []struct {
		name          string
		start         string
		nodes         []HandoverNode
		follows, ends string
		nowhere       bool
	}{
		{"an older link", "b", []HandoverNode{node("b", "c", 300), node("c", "e", 200), node("e", "", 150)}, "", "e", true},
		{"two older links", "a", []HandoverNode{node("a", "b", 400), node("b", "c", 300), node("c", "e", 200), node("e", "", 150)}, "", "e", true},
		{"rising numbers", "b", []HandoverNode{node("b", "c", 200), node("c", "e", 300), node("e", "", 150)}, "e", "", false},
		{"rising first numbers", "b", []HandoverNode{renewed, node("c", "e", 200), node("e", "", 150)}, "e", "", false},
		{"no handover", "b", []HandoverNode{node("b", "", 300)}, "", "", false},
		{"no handover and on the old path", "b", []HandoverNode{old(node("b", "", 300))}, "", "", true},
		{"an older link of a session on the old path", "b", []HandoverNode{node("b", "c", 300), old(node("c", "e", 200)), node("e", "", 150)}, "", "", true},
		{"an older link and an end on the old path", "b", []HandoverNode{node("b", "c", 300), node("c", "e", 200), old(node("e", "", 150))}, "", "", true},
		{"rising numbers and an end on the old path", "b", []HandoverNode{node("b", "c", 200), node("c", "e", 300), old(node("e", "", 150))}, "", "", true},
		{"an older link and an end that is not read", "b", []HandoverNode{node("b", "c", 300), node("c", "e", 200), {Session: "e"}}, "", "", true},
		{"a link that is not read", "b", []HandoverNode{node("b", "c", 300)}, "", "", false},
		{"a circle", "b", []HandoverNode{node("b", "c", 300), node("c", "b", 200)}, "", "", true},
		{"a circle with rising numbers", "b", []HandoverNode{node("b", "c", 200), node("c", "b", 300)}, "", "", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := FollowHandovers(tc.start, tc.nodes); got.End != tc.follows || got.Nowhere != tc.nowhere {
				t.Fatalf("the way is %+v, want the end %q, nowhere %v", got, tc.follows, tc.nowhere)
			}
			if got := BrokenWay(tc.start, tc.nodes); got != tc.ends {
				t.Fatalf("the broken way would lead to %q, want %q", got, tc.ends)
			}
		})
	}
}
