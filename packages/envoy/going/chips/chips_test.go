package chips

import "testing"

func TestParseTargetReadsAnHrefAsTheBarDoes(t *testing.T) {
	for href, want := range map[string]string{
		"dispatch://DEMO-3/plan":                 "DEMO-3 plan",
		"dispatch://DEMO-3/decisions":            "DEMO-3 decisions",
		"/issues/DEMO-3/decisions":               "DEMO-3 decisions",
		"dispatch://DEMO-3/log":                  "DEMO-3 log",
		"dispatch://DEMO-3/conversation":         "DEMO-3 log",
		"/issues/DEMO-3/conversation?tab=1#last": "DEMO-3 log",
		"/issues/DEMO-3?view=board":              "DEMO-3",
		"dispatch://DEMO-3/spec":                 "DEMO-3 spec",
		"dispatch://DEMO-3":                      "DEMO-3",
		"/issues/DEMO-3/log":                     "",
		"/issues/DEMO-3/nonsense":                "",
		"//dispatch.example/issues/DEMO-3":       "",
		"https://dispatch.example/issues/DEMO-3": "",
		"dispatch-time:2026-11-18T11:35:00Z":     "",
		"dispatch://agent/session-0123456789abcdef/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa":         "agent/session:session-… ask",
		"/agents/s1%3B%C3%A9/artifacts/cover-png?ask=aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa":           "agent/session:s1;é… ask",
		"dispatch://agent/session-0123456789abcdef/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa#b-b2@v1": "agent/session:session-… ask block v1",
		"dispatch://agent/s1/message/dddddddd-dddd-4ddd-8ddd-dddddddddddd":                           "agent/session:s1… message",
		"dispatch://role/reviewer/message/dddddddd-dddd-4ddd-8ddd-dddddddddddd":                      "role/reviewer message",
		"dispatch://role/reviewer/message/dddddddd-dddd-4ddd-8ddd-dddddddddddd#b-b1":                 "role/reviewer message block",
	} {
		target, ok := ParseTarget(href)
		if got := map[bool]string{true: target.Short()}[ok]; got != want {
			t.Errorf("ParseTarget(%q).Short() = %q (found %v), want %q", href, got, ok, want)
		}
	}
}

func TestAHeadlineShortensTheReferencesItHolds(t *testing.T) {
	got := itemHeadline("comment", "See dispatch://DEMO-3/artifact/runbook, and dispatch://DEMO-4.")
	if want := "See DEMO-3 runbook, and DEMO-4."; got != want {
		t.Errorf("itemHeadline = %q, want %q", got, want)
	}
}

func TestTheReferenceOfAnAskOnAConversationsFileNamesTheConversation(t *testing.T) {
	for href, want := range map[string]string{
		"dispatch://agent/s1;é/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa":      "agent/s1;é/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
		"dispatch://agent/s1;é/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa#b-b2": "agent/s1;é/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa#b-b2",
		"dispatch://DEMO-3/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa":          "DEMO-3/ask/aaaaaaaa-aaaa-4aaa-8aaa-aaaaaaaaaaaa",
	} {
		target, ok := ParseTarget(href)
		if got := map[bool]string{true: target.Reference()}[ok]; got != want {
			t.Errorf("ParseTarget(%q).Reference() = %q (found %v), want %q", href, got, ok, want)
		}
	}
}
