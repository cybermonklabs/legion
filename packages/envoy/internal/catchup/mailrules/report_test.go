package mailrules

import (
	"slices"
	"testing"
)

func TestTheReportNamesWhatWaitsAndWhy(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts ReportFacts
		codes []string
	}{
		{"nothing", ReportFacts{}, nil},
		{"away", ReportFacts{Now: 300000, PresenceKnown: true, MarkKnown: true}, []string{"away"}},
		{"young presence", ReportFacts{Now: 299999, PresenceKnown: true, MarkKnown: true}, nil},
		{"unread presence", ReportFacts{Now: 9999999, MarkKnown: true}, nil},
		{"suspended", ReportFacts{MarkKnown: true, Suspended: true}, []string{"suspended"}},
		{"replaced", ReportFacts{ListKnown: true, ListKind: "handover", HandoverTo: "b"}, []string{"replaced"}},
		{"old path", ReportFacts{MoveKnown: true, OnOldPath: true}, []string{"old_path"}},
		{"moving", ReportFacts{MoveKnown: true, Moving: true}, []string{"moving"}},
		{"unknown move", ReportFacts{MoveKnown: true, MoveUnknown: true}, []string{"move_unknown"}},
		{"no list", ReportFacts{ListKnown: true}, []string{"no_list"}},
		{"own end", ReportFacts{ListKnown: true, ListKind: "session_end"}, []string{"no_list"}},
		{"writing", ReportFacts{ListKnown: true, ListKind: "list", ListWriting: true}, []string{"list_writing"}},
		{"renewal", ReportFacts{ListKnown: true, ListKind: "list", ListWriting: true, Renewal: true}, nil},
		{"fanout still", ReportFacts{Now: 60000, FanoutKnown: true, LogLast: 10, FanoutPassed: 9}, []string{"fanout_still"}},
		{"fanout stopped", ReportFacts{FanoutKnown: true, FanoutStopped: true, FanoutWhy: "loss_look"}, []string{"fanout_still"}},
		{"caught up", ReportFacts{Now: 60000, FanoutKnown: true, LogLast: 9, FanoutPassed: 9}, nil},
		{"behind", ReportFacts{FanoutKnown: true, FanoutLagMS: 60001}, []string{"fanout_behind"}},
		{"boundary", ReportFacts{FanoutKnown: true, FanoutLagMS: 60000}, nil},
		{"session behind", ReportFacts{LogID: "l", SessionLogID: "l", SessionBehindKnown: true, SessionBehind: true, SessionFrom: 9}, []string{"session_behind"}},
		{"newest absent", ReportFacts{NewestKnown: true, NewestNotThere: true}, []string{"newest_not_there"}},
		{"right unread", ReportFacts{NextKnown: true, RightUnread: true}, []string{"right_unread"}},
		{"copy unread", ReportFacts{NextKnown: true, CopyUnread: true, Now: 599999}, []string{"copy_unread"}},
		{"copy wait ended", ReportFacts{NextKnown: true, CopyUnread: true, Now: 600000}, nil},
		{"copy young", ReportFacts{NextKnown: true, CopyTooYoung: true}, []string{"copy_too_young"}},
		{"hidden", ReportFacts{WaitingKnown: true, Waiting: 2, AllWaitingHidden: true}, []string{"hidden_by_rights"}},
		{"no mail program", ReportFacts{ProgramsKnown: true, ProgramRunning: true}, []string{"no_mail_program"}},
		{"no connection end", ReportFacts{ConnectionKnown: true, NoConnectionEnd: true}, []string{"no_connection_end"}},
		{"old mail", ReportFacts{NextKnown: true, OldMail: true, ReaderKnown: true, ReaderRunning: true, ConsumerPresent: true}, []string{"old_mail"}},
		{"reader silent", ReportFacts{NextKnown: true, OldMail: true, ReaderKnown: true}, []string{"old_mail", "reader_silent"}},
		{"host busy", ReportFacts{WaitingKnown: true, Waiting: 2, EveryProgramHasAll: true}, []string{"host_busy"}},
		{"no waiting", ReportFacts{WaitingKnown: true, EveryProgramHasAll: true}, nil},
		{"place", ReportFacts{PlaceKnown: true, PlaceWrong: true}, []string{"place_wrong"}},
		{"service", ReportFacts{BuildKnown: true, BuildRefused: true, SettingsKnown: true, StoreSettings: true}, []string{"build_refused", "store_settings"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ReportReasons(tc.facts)
			var codes []string
			for _, reason := range got {
				codes = append(codes, reason.Code)
			}
			if got == nil || !slices.Equal(codes, tc.codes) {
				t.Fatalf("got %+v, want %v", got, tc.codes)
			}
		})
	}
	for _, facts := range []ReportFacts{{Now: 4000000, PresenceKnown: true, MarkKnown: true}, {Now: 300000, PresenceKnown: true, MarkKnown: true, Stopped: true}} {
		got := ReportReasons(facts)
		if len(got) != 1 || got[0].Since != nil {
			t.Fatalf("invalid heartbeat time disclosed: %+v", got)
		}
	}
	got := ReportReasons(ReportFacts{ListKnown: true, ListKind: "session_end"})
	if got[0].DirectMail == nil || !*got[0].DirectMail || !LogMayHoldMore(got) {
		t.Fatalf("own end lost direct-mail distinction: %+v", got)
	}
	got = ReportReasons(ReportFacts{ListKnown: true, ListKind: "handover", HandoverTo: "b", HandoverSince: 123})
	if got[0].By != "b" || got[0].Since == nil || *got[0].Since != 123 {
		t.Fatalf("replacement facts: %+v", got)
	}
}

func TestReportWaitingDoesNotTrustSparseRowNumbers(t *testing.T) {
	index := MailboxIndex{Numbers: []uint64{4, 7, 9}, Before: 3, Newest: 9}
	for _, tc := range []struct {
		name         string
		facts        WaitingFacts
		count        int
		least, known bool
	}{
		{"complete", WaitingFacts{Known: true, MailboxCurrent: true, Place: 3, Index: index, Refused: []uint64{7}}, 2, false, true},
		{"sparse row", WaitingFacts{Known: true, MailboxCurrent: true, Index: index}, 3, true, true},
		{"expired and noted", WaitingFacts{Known: true, MailboxCurrent: true, Place: 3, StoreFirst: 5, Index: index, Noted: []NumberRange{{7, 7}}}, 1, false, true},
		{"wrong identity", WaitingFacts{Known: true, Index: index}, 0, false, false},
		{"wrong place", WaitingFacts{Known: true, MailboxCurrent: true, PlaceWrong: true, Index: index}, 0, false, false},
		{"unread", WaitingFacts{}, 0, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ReportWaiting(tc.facts)
			if got.Count != tc.count || got.IsLeast != tc.least || got.Known != tc.known {
				t.Fatalf("got %+v", got)
			}
		})
	}
}

func TestSetPlaceRequiresAgreementWithTheMailbox(t *testing.T) {
	for _, tc := range []struct {
		name     string
		facts    SetPlaceFacts
		status   string
		seq, log uint64
	}{
		{"wrong", SetPlaceFacts{Known: true, Place: Position{Seq: 12}, RowNewest: 9, MailboxNewest: 9, RowCopy: "present", MailboxFirst: 3, LogFirst: 5}, "set", 2, 4},
		{"quiet expired", SetPlaceFacts{Known: true, Place: Position{Seq: 12}, RowNewest: 9, MailboxNewest: 9, RowCopy: "expired", MailboxFirst: 20, LogFirst: 5}, "right", 12, 0},
		{"row missing", SetPlaceFacts{Known: true, Place: Position{Seq: 12}, RowNewest: 9, MailboxNewest: 9, RowCopy: "missing", MailboxFirst: 3, LogFirst: 5}, "not_there", 0, 0},
		{"no agreement", SetPlaceFacts{Known: true, Place: Position{Seq: 12}, RowNewest: 9, MailboxNewest: 10, RowCopy: "present", MailboxFirst: 3, LogFirst: 5}, "right", 12, 0},
		{"unknown", SetPlaceFacts{Known: true, NotKnownHere: true}, "not_known_here", 0, 0},
		{"unread", SetPlaceFacts{}, "unavailable", 0, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := SetPlace(tc.facts)
			if got.Status != tc.status || got.Place.Seq != tc.seq || got.Place.LogSeq != tc.log {
				t.Fatalf("got %+v", got)
			}
		})
	}
	got := SetPlace(SetPlaceFacts{Known: true, Replaced: true, Place: Position{Seq: 10}, OthersPlace: Position{Seq: 12}, RowNewest: 9, MailboxNewest: 9, RowCopy: "present", MailboxFirst: 3, LogFirst: 5})
	if got.Status != "set" || got.Place.Seq != 2 || got.OthersPlace.Seq != 2 || !got.Gap {
		t.Fatalf("both places not repaired: %+v", got)
	}
}

func TestTheReportNamesNewRecoveryWaits(t *testing.T) {
	for _, tc := range []struct {
		facts   ReportFacts
		code    string
		session string
		since   int64
	}{
		{ReportFacts{OwnMailWaits: true, OwnMailWaitsFor: "old", OwnMailWaitsSince: 1}, "own_mail_waits", "old", 1},
		{ReportFacts{ListUnchecked: true}, "list_unchecked", "", 0},
		{ReportFacts{WholeListWanted: true, WholeListWantedSince: 2}, "whole_list_wanted", "", 2},
		{ReportFacts{NoRow: true}, "no_row", "", 0},
		{ReportFacts{GapNotWritten: true}, "gap_not_written", "", 0},
		{ReportFacts{NewerRecord: true, NewerRecordSession: "old"}, "newer_record", "old", 0},
		{ReportFacts{LookOpen: true, LookSession: "old", LookSince: 3}, "look_open", "old", 3},
	} {
		got := ReportReasons(tc.facts)
		if len(got) != 1 || got[0].Code != tc.code || got[0].Session != tc.session || (tc.since != 0 && (got[0].Since == nil || *got[0].Since != tc.since)) {
			t.Fatalf("%s: %+v", tc.code, got)
		}
	}
}

func TestSessionBehindNumbersNeedTheCurrentLogIdentity(t *testing.T) {
	for _, tc := range []struct {
		name, logID string
		numbers     bool
	}{
		{"same log", "l", true},
		{"another log", "old", false},
		{"unknown log", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ReportReasons(ReportFacts{LogID: "l", SessionLogID: tc.logID, SessionBehindKnown: true, SessionBehind: true, SessionFrom: 9, SessionLagMS: 100, SessionSince: 7})
			if len(got) != 1 || got[0].Code != "session_behind" || got[0].Since == nil || *got[0].Since != 7 {
				t.Fatalf("behind reason lost its time: %+v", got)
			}
			reason := got[0]
			if tc.numbers {
				if reason.LogSeq == nil || *reason.LogSeq != 9 || reason.LagMS == nil || *reason.LagMS != 100 {
					t.Fatalf("current-log numbers omitted: %+v", reason)
				}
			} else if reason.LogSeq != nil || reason.LagMS != nil {
				t.Fatalf("old-log numbers disclosed: %+v", reason)
			}
		})
	}
}

func TestSetPlaceBeforeTheFirstMailboxCopyStartsAtZero(t *testing.T) {
	got := SetPlace(SetPlaceFacts{Known: true, Replaced: true, Place: Position{9, "l", 9}, OthersPlace: Position{10, "l", 10}, RowNewest: 3, MailboxNewest: 3, RowCopy: "present", MailboxFirst: 1, LogFirst: 5, LogID: "l"})
	want := Position{LogID: "l"}
	if got.Status != "set" || got.Place != want || got.OthersPlace != want || !got.Gap {
		t.Fatalf("first-copy repair: %+v", got)
	}
	if _, err := NewStretch("a", "m", got.Place, got.Place, nil, StretchComplete, nil); err != nil {
		t.Fatalf("repaired place cannot be read: %v", err)
	}
}
