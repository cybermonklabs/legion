package main

import "testing"

func TestANumberIsSaidOnlyWithItsNoun(t *testing.T) {
	for _, test := range []struct {
		item, text string
		want       bool
	}{
		{"21 ~ open", "ops has 21 open issues.", true},
		{"21 ~ open", "of its 31 issues, 21 are open.", true},
		{"21 ~ open", "open issues in ops: 21.", true},
		{"21 ~ open", "ops has 12 open issues. the newest of them is ops-21.", false},
		{"21 ~ open", "ops has 12 open issues, of 21 in all.", false},
		{"21 ~ open", "ops has 121 open issues.", false},
		{"21 ~ open", "21 days ago ops had 12 open issues.", false},
		{"18:30 ~ drain", "- the queue held 2 million messages at 15:00 and drained by 18:30.\n", true},
		{"18:30 ~ drain", "the queue drained by 15:00, and held 2 million messages at 18:30.", false},
		{"10:00 ~ deploy", "eli traced the spike to the 10:00 deploy of the worker image and rolled it back at 10:05.", true},
		{"10:05 ~ roll", "eli traced the spike to the 10:00 deploy of the worker image and rolled it back at 10:05.", true},
		{"09:40 ~ seen", "it was last seen 18 november, 09:40 utc and last active 18 november, 09:30 utc.", true},
		{"41 of 44 ~ pass", "demo-18 is mostly passing: 41 of 44 checks pass.", true},
		{"41 of 44 ~ pass", "the tester says 41 of 44 checks failed.", false},
		{"3 ~ fail", "the 3 failures are page breaks inside table rows.", true},
		{"388 ~ written", "export stopped, timeout after 30s, rows_written=388", true},
		{"10:05 ~ since", "it says p95 has stayed under 400 ms since 10:05z.", true},
	} {
		if got := said(test.item, test.text); got != test.want {
			t.Errorf("said(%q, %q) = %v, want %v", test.item, test.text, got, test.want)
		}
	}
}

func TestAnAttributeBelongsToTheKeyBeforeIt(t *testing.T) {
	for _, test := range []struct {
		item, text string
		want       bool
	}{
		{"ops-7 ~ done", "- ops-7 done: page on-call when the queue backs up", true},
		{"ops-7 ~ done", "ops-3 is done, ops-8 is done, and ops-7 has not been started.", false},
		{"ops-8 ~ needs review", "ops-3 is done, ops-8 is done, and ops-7 has not been started.", false},
		{"ops-7 ~ not been started", "ops-3 is done, ops-8 is done, and ops-7 has not been started.", true},
		{"ops-7 ~ done", "ops-7 is not done yet.", false},
		{"demo-29 ~ fixed", "demo-29 is still in progress and not fixed yet.", false},
		{"demo-29 ~ fixed", "demo-29 was fixed and closed on 9 november.", true},
		{"ops-1 ~ open", "ops-13 is open.", false},
	} {
		if got := said(test.item, test.text); got != test.want {
			t.Errorf("said(%q, %q) = %v, want %v", test.item, test.text, got, test.want)
		}
	}
}
