package mailrules

import "testing"

func TestReportDerivesNoListFromTheEntryThatCounts(t *testing.T) {
	for _, tc := range []struct {
		name, kind string
		beforeMove bool
		noList     bool
		direct     bool
	}{
		{"no entry", "", false, true, false},
		{"list", "list", false, false, false},
		{"own end", "session_end", false, true, true},
		{"move end", "move_end", false, true, false},
		{"previous stay", "list", true, true, false},
		{"handover", "handover", false, false, false},
		{"previous stay handover", "handover", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got := ReportReasons(ReportFacts{ListKnown: true, ListKind: tc.kind, ListBeforeMove: tc.beforeMove})
			var noList *ReportReason
			for i := range got {
				if got[i].Code == "no_list" {
					noList = &got[i]
				}
			}
			if (noList != nil) != tc.noList {
				t.Fatalf("entry kind and stay disagreed with no_list: %+v", got)
			}
			if noList != nil && (noList.DirectMail == nil || *noList.DirectMail != tc.direct || !LogMayHoldMore(got)) {
				t.Fatalf("no_list lost its direct-mail meaning: %+v", got)
			}
		})
	}
}

func TestReportNoListDoesNotCompeteWithHandoverOrMove(t *testing.T) {
	for _, tc := range []struct {
		name  string
		facts ReportFacts
	}{
		{"unread", ReportFacts{ListKind: "move_end"}},
		{"old path", ReportFacts{ListKnown: true, ListKind: "move_end", OnOldPath: true, MoveKnown: true}},
		{"moving", ReportFacts{ListKnown: true, ListBeforeMove: true, ListKind: "list", Moving: true, MoveKnown: true}},
		{"handover", ReportFacts{ListKnown: true, ListKind: "handover", ListBeforeMove: true}},
		{"writing", ReportFacts{ListKnown: true, ListKind: "move_end", ListWriting: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			for _, reason := range ReportReasons(tc.facts) {
				if reason.Code == "no_list" {
					t.Fatalf("no_list accompanied an excluded state: %+v", reason)
				}
			}
		})
	}
}
