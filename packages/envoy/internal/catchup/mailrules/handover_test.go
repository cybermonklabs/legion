package mailrules

import (
	"reflect"
	"testing"
)

func TestTheEndOfTheChainReadsAndNobodyElse(t *testing.T) {
	chain := []HandoverNode{{Session: "a", Name: 1, To: "b", Known: true, OnNewPath: true}, {Session: "b", Name: 2, To: "c", Known: true, OnNewPath: true}, {Session: "c", Name: 3, Known: true, OnNewPath: true}}
	got := FollowHandovers("a", chain)
	if got.End != "c" || !got.Known || !reflect.DeepEqual(got.Places, []uint64{1, 2, 3}) {
		t.Fatalf("chain %+v", got)
	}
	chain[1].Name = 1
	if got := FollowHandovers("a", chain); got.End != "" || !got.Known {
		t.Fatalf("older link counted %+v", got)
	}
	chain[1].Name = 2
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
		{"marked unknown", ReplacementFacts{Proof: "same", Move: "new", Mark: "unknown", Chain: ChainEnd{Known: true}}, "later", ""},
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
	ordinary := []HandoverNode{{Session: "a", Name: 10, Known: true, OnNewPath: true}}
	replacedBy := func(to string) []HandoverNode {
		return []HandoverNode{{Session: "a", Name: 12, To: to, Known: true, OnNewPath: true}, {Session: to, Name: 11, Known: true, OnNewPath: true}}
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
		{"ordinary_suspended", ordinary, ReplacementFacts{Mark: "standing"}, ReplacementDecision{Status: "later"}},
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
	for _, number := range []uint64{10, 12, 14} {
		chain := []HandoverNode{
			{Session: "b", Name: 12, To: "a", Known: true, OnNewPath: true},
			{Session: "a", Name: number, Known: true, OnNewPath: true},
		}
		got := FollowHandovers("b", chain)
		if !got.Known || got.End != "a" || !reflect.DeepEqual(got.Places, []uint64{12, number}) {
			t.Fatalf("terminal list %d: %+v", number, got)
		}
	}
}

func TestAReplacedMailboxIsFinishedOnlyPastEveryLink(t *testing.T) {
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
		{"must ask", MailboxFinishFacts{LeadsHere: true, FanoutPassed: 30, Required: []uint64{30}, Place: 9, Newest: 9, BehindKnown: true, MustAskOpen: true}, false},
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

func TestHandledElsewhereNamesWhatOthersCouldHaveDone(t *testing.T) {
	for _, tc := range []struct {
		seq, place, unseen, before uint64
		own, woke, daemon          bool
		want                       string
	}{
		{5, 7, 5, 0, true, true, false, "maybe"}, {6, 7, 5, 0, true, true, false, "yes"}, {8, 7, 5, 0, true, true, false, "no"},
		{6, 7, 5, 10, true, true, false, "maybe"},
		{5, 7, 5, 10, true, true, false, "maybe"}, {5, 7, 5, 10, false, false, false, "maybe"}, {5, 7, 5, 10, true, false, false, "no"},
		{5, 7, 5, 10, true, true, true, ""},
		{6, 7, 5, 0, false, false, false, "no"}, {5, 7, 5, 0, true, false, false, "no"},
	} {
		if got := HandledElsewhere(tc.seq, tc.place, tc.unseen, tc.before, tc.own, tc.woke, tc.daemon); got != tc.want {
			t.Fatalf("%+v: %q", tc, got)
		}
	}
}
