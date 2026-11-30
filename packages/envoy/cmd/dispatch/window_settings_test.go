package main

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

// DISPATCH_MERGE_WINDOW_REPOS as the boot reads it: empty names no repository; each name is
// trimmed, lowercased and taken once, in the order given; a name that is not owner/name refuses
// the start. The list is what the API's merge-order check reads (api.Deps.MergeWindowRepos), and
// nothing at this head reads a fact of the window through NATS, so the list stands beside
// DISPATCH_NATS_DISABLED=1, as a local run sets it. The router is handed the same list.
func TestMergeWindowRepositoriesSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, value string
		natsOff     bool
		want        []string
		wantError   bool
	}{
		{name: "off"},
		{name: "repositories", value: " acme/widgets, Acme/Other ,acme/widgets", want: []string{"acme/widgets", "acme/other"}},
		{name: "not owner/name", value: "acme/widgets,not a repository", wantError: true},
		{name: "NATS off", value: "acme/widgets", natsOff: true, want: []string{"acme/widgets"}},
		{name: "NATS off and no repository", natsOff: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			values := map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": row.value}
			if row.natsOff {
				values["DISPATCH_NATS_DISABLED"] = "1"
			}
			boot, err := resolveBootConfig(bootEnvironment(values))
			if (err != nil) != row.wantError {
				t.Fatalf("resolveBootConfig(%q) error = %v, want an error: %t", row.value, err, row.wantError)
			}
			if err != nil {
				return
			}
			if !slices.Equal(boot.MergeWindowRepos, row.want) {
				t.Fatalf("MergeWindowRepos of %q = %v, want %v", row.value, boot.MergeWindowRepos, row.want)
			}
			if options := appContextOptions(boot, routes.AppContextOptions{}); !slices.Equal(options.MergeWindowRepos, row.want) {
				t.Fatalf("the router is handed MergeWindowRepos %v of %q, want %v", options.MergeWindowRepos, row.value, row.want)
			}
		})
	}
}
