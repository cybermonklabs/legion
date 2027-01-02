package ompsessions

import (
	"bytes"
	"strings"
	"testing"
)

func TestKeeperSourceReconciliationKeepsValidPrefixesAndSeparateLossEntries(t *testing.T) {
	t.Parallel()
	const first = "{\"session\":\"first\",\"complete\":true,\"sources\":[\"known\"]}\n"
	const second = "{\"session\":\"second\",\"complete\":true,\"sources\":[]}\n"
	const mark = "{\"session\":\"session\",\"complete\":false,\"sources\":[]}\n"
	for _, tc := range []struct {
		name, saved, local, want          string
		comparison                        KeeperTranscriptComparison
		pending, unreadable, stillPending bool
	}{
		{name: "valid extension", saved: first, local: first + second, want: first + second},
		{name: "whole-line cut", saved: first + second, local: first, want: first + second + mark},
		{name: "invalid suffix preserves local known entries", saved: first, local: first + second + "broken\n", want: first + second + mark},
		{name: "cut stored entry", saved: first + "{\"session\":", local: first, want: first + mark},
		{name: "missing pending", pending: true, stillPending: true},
		{name: "partial pending", local: "{\"session\":", pending: true, stillPending: true},
		{name: "first valid prefix then partial", local: first + "{\"session\":", pending: true, want: first + mark},
		{name: "missing settled", saved: first, want: first + mark},
		{name: "missing covered", saved: first, comparison: KeeperTranscriptCovered, want: first},
		{name: "empty settled row with older local list", local: first, want: first + mark},
		{name: "whole-line cut beside covered transcript", saved: first + second, local: first, comparison: KeeperTranscriptCovered, want: first + second},
		{name: "missing pending covered", pending: true, comparison: KeeperTranscriptCovered, stillPending: true},
		{name: "missing pending ahead", pending: true, comparison: KeeperTranscriptAhead, want: mark},
		{name: "missing pending diverged", pending: true, comparison: KeeperTranscriptDiverged, want: mark},
		{name: "unreadable pending", pending: true, unreadable: true, stillPending: true},
		{name: "malformed pending", local: "bad\n", pending: true, stillPending: true},
		{name: "partial pending ahead", local: "{\"session\":", pending: true, comparison: KeeperTranscriptAhead, want: mark},
		{name: "valid extension beside words ahead", saved: first, local: first + second, comparison: KeeperTranscriptAhead, want: first + second},
		{name: "unchanged list beside words ahead", saved: first, local: first, comparison: KeeperTranscriptAhead, want: first},
		{name: "whole-line cut beside words ahead", saved: first + second, local: first, comparison: KeeperTranscriptAhead, want: first + second + mark},
		{name: "valid list beside divergent words", saved: first, local: first, comparison: KeeperTranscriptDiverged, want: first + mark},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			got, pending := ReconcileKeeperSources("session", []byte(tc.saved), tc.pending,
				KeeperSourceEvidence{KeeperRow: KeeperRow{Content: []byte(tc.local)}, Comparison: tc.comparison, Unreadable: tc.unreadable})
			if string(got) != tc.want || pending != tc.stillPending {
				t.Fatalf("reconciled source evidence = %q, pending %t; want %q, %t", got, pending, tc.want, tc.stillPending)
			}
		})
	}
}

func TestKeeperSourceBoundRetainsTheKnownPrefix(t *testing.T) {
	t.Parallel()
	const known = "{\"session\":\"first\",\"complete\":true,\"sources\":[\"known\"]}\n"
	got, pending := ReconcileKeeperSources("session", []byte(known), false,
		KeeperSourceEvidence{KeeperRow: KeeperRow{Content: []byte(known + strings.Repeat("x", KeeperSourcesMaxBytes))}})
	if pending || !bytes.HasPrefix(got, []byte(known)) || !bytes.Contains(got, []byte("\n{\"session\":\"session\",\"complete\":false")) {
		t.Fatalf("oversized evidence lost its known prefix or separate loss entry: %q, pending %t", got, pending)
	}
}

func TestKeeperSourceLinesDoNotChangeTheirInputAcrossFencePadding(t *testing.T) {
	t.Parallel()
	const first = "{\"session\":\"first\"}\n"
	const second = "{\"session\":\"second\"}\n"
	for _, raw := range []string{first + second, "\n" + first + "\n" + second + "\n", first + "\n\n" + second + "{cut"} {
		content := []byte(raw)
		lines, valid := KeeperSourceLines(content)
		wantValid := !strings.HasSuffix(raw, "{cut")
		if string(lines) != first+second || valid != wantValid || string(content) != raw {
			t.Fatalf("source lines = %q, valid %t, input %q; want both entries, valid %t, input unchanged", lines, valid, content, wantValid)
		}
	}
}
