package main

import (
	"slices"
	"strings"
	"testing"
)

var _ = declareSettingReaderCases(map[string]func(t *testing.T){
	"DISPATCH_MERGE_WINDOW_CI_GATE": TestMergeWindowCIGateSetting,
})

// DISPATCH_MERGE_WINDOW_CI_GATE as the boot reads it: unset or blank, no repository is gated; each
// entry names a repository of DISPATCH_MERGE_WINDOW_REPOS, its name trimmed and compared without
// regard to case, once, and anything else stops startup, naming the setting and the entry.
func TestMergeWindowCIGateSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, repos, value string
		want               []string
		refusal            string
	}{
		{name: "unset", repos: "acme/widgets"},
		{name: "blank", repos: "acme/widgets", value: " "},
		{name: "one repository", repos: "acme/widgets,acme/gadgets", value: " Acme/Widgets ", want: []string{"acme/widgets"}},
		{name: "two repositories", repos: "acme/widgets,acme/gadgets", value: "acme/gadgets,acme/widgets", want: []string{"acme/gadgets", "acme/widgets"}},
		{name: "a repository the window does not serve", repos: "acme/widgets", value: "acme/other",
			refusal: `DISPATCH_MERGE_WINDOW_CI_GATE: entry "acme/other": acme/other is not one of the merge window's repositories`},
		{name: "a gate with the window off", value: "acme/widgets",
			refusal: `DISPATCH_MERGE_WINDOW_CI_GATE: entry "acme/widgets": acme/widgets is not one of the merge window's repositories`},
		{name: "a repository named twice", repos: "acme/widgets", value: "acme/widgets,ACME/widgets",
			refusal: `DISPATCH_MERGE_WINDOW_CI_GATE: entry "ACME/widgets": acme/widgets is named twice`},
		{name: "an empty entry", repos: "acme/widgets", value: "acme/widgets,,",
			refusal: `DISPATCH_MERGE_WINDOW_CI_GATE: entry "": it names no repository`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{
				"DISPATCH_MERGE_WINDOW_REPOS":      row.repos,
				"DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780",
				"DISPATCH_MERGE_WINDOW_CI_GATE":    row.value,
			}))
			if row.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), row.refusal) {
					t.Fatalf("resolveBootConfig(%q) = %v; want the refusal %q", row.value, err, row.refusal)
				}
				return
			}
			if err != nil || !slices.Equal(boot.MergeWindowCIGate, row.want) {
				t.Fatalf("MergeWindowCIGate of %q = %v, %v; want %v", row.value, boot.MergeWindowCIGate, err, row.want)
			}
		})
	}
}
