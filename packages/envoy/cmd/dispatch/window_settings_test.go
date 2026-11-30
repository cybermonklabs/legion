package main

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/routes"
)

// DISPATCH_MERGE_WINDOW_REPOS as the boot reads it: empty turns the window off; each name is
// trimmed, lowercased and taken once, in the order given; a name that is not owner/name refuses
// the start, and so does any list beside DISPATCH_NATS_DISABLED=1, since the facts come through
// NATS. The API's merge-order check reads the same list (api.Deps.MergeWindowRepos), and the
// router is handed it.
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
		{name: "NATS off", value: "acme/widgets", natsOff: true, wantError: true},
		{name: "NATS off and the window off", natsOff: true},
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
