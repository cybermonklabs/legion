package main

import (
	"slices"
	"strings"
	"testing"
)

// DISPATCH_MERGE_WINDOW_REPOS as the boot reads it: empty turns the window off; each name is
// trimmed, lowercased and taken once, in the order given; a name that is not owner/name refuses
// the start, and so does any list beside DISPATCH_NATS_DISABLED=1, since the facts come through
// NATS.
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
			values := map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": row.value, "DISPATCH_MERGE_WINDOW_WORKER_URL": "http://merge-window.example:8780"}
			if row.natsOff {
				values["DISPATCH_NATS_DISABLED"] = "1"
			}
			boot, err := resolveBootConfig(bootEnvironment(values))
			if (err != nil) != row.wantError {
				t.Fatalf("resolveBootConfig(%q) error = %v, want an error: %t", row.value, err, row.wantError)
			}
			if err == nil && !slices.Equal(boot.MergeWindowRepos, row.want) {
				t.Fatalf("MergeWindowRepos of %q = %v, want %v", row.value, boot.MergeWindowRepos, row.want)
			}
		})
	}
}

// DISPATCH_MERGE_WINDOW_WORKER_URL as the boot reads it: required beside a repository, an
// absolute http(s) URL with no credential, and kept with no trailing slash; with the window off
// it may be unset.
func TestMergeWindowWorkerURLSetting(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, repos, value, want string
		wantError                bool
	}{
		{name: "the window off and no worker"},
		{name: "a worker beside a repository", repos: "acme/widgets", value: " http://merge-window.example:8780/ ", want: "http://merge-window.example:8780"},
		{name: "no worker beside a repository", repos: "acme/widgets", wantError: true},
		{name: "not a URL", repos: "acme/widgets", value: "merge-window:8780", wantError: true},
		{name: "another scheme", repos: "acme/widgets", value: "ftp://merge-window.example", wantError: true},
		{name: "a credential", repos: "acme/widgets", value: "http://user:secret@merge-window.example:8780", wantError: true},
	} {
		t.Run(row.name, func(t *testing.T) {
			boot, err := resolveBootConfig(bootEnvironment(map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": row.repos, "DISPATCH_MERGE_WINDOW_WORKER_URL": row.value}))
			if (err != nil) != row.wantError {
				t.Fatalf("resolveBootConfig(%q, %q) error = %v, want an error: %t", row.repos, row.value, err, row.wantError)
			}
			if err == nil && boot.MergeWindowWorkerURL != row.want {
				t.Fatalf("MergeWindowWorkerURL of %q = %q, want %q", row.value, boot.MergeWindowWorkerURL, row.want)
			}
			if err != nil && strings.Contains(err.Error(), "secret") {
				t.Fatalf("the refusal %q shows the credential", err)
			}
		})
	}
}
