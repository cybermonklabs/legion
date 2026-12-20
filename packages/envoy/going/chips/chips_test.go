package chips

import "testing"

// ParseTarget reads a link's href as the bar does, and Short is what the bar shows as the item's
// short form: a tab of an issue's page by its reference or its dashboard path, the tab read as
// the server's text package reads it (decisions included; the conversation, by its page or by log
// in a reference, shows as log), the query and fragment of a dashboard path left out, and no item
// for a web address, a path with a host (//host), a log tab by its path or a segment that is no
// tab.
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
	} {
		target, ok := ParseTarget(href)
		if got := map[bool]string{true: target.Short()}[ok]; got != want {
			t.Errorf("ParseTarget(%q).Short() = %q (found %v), want %q", href, got, ok, want)
		}
	}
}

// A post's headline shows each reference it holds as the item's short form, the punctuation
// after the reference kept as text.
func TestAHeadlineShortensTheReferencesItHolds(t *testing.T) {
	got := itemHeadline("comment", "See dispatch://DEMO-3/artifact/runbook, and dispatch://DEMO-4.")
	if want := "See DEMO-3 runbook, and DEMO-4."; got != want {
		t.Errorf("itemHeadline = %q, want %q", got, want)
	}
}
