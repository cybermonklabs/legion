package main

import (
	"context"
	"io"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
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
			values := map[string]string{"DISPATCH_MERGE_WINDOW_REPOS": row.value}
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

// windowBaseReadStatement is the first statement of the merge window reconcile's complete read of
// a repository, as pg_stat_activity shows it: its read of the base the last complete read recorded
// (delivery.WindowReconcile's repository), whose `select base_sha` no other reader of
// merge_window_repositories sends.
const windowBaseReadStatement = "select base_sha from merge_window_repositories where repo = $1"

// The merge window reconcile (delivery.NewWindowReconcile) is background work: a woken loop under a
// lease, whose first complete pass runs as it starts. Its statements belong on the background pool,
// where every other loop's are, and take no connection of the request pool, which the requests are
// served from. Main started it on database.Pool, the request pool.
//
// This reads the running process, as the Legion state intake's row does: merge_window_repositories
// is held under an access exclusive lock from before the process starts, so the first pass's read
// of the repository's recorded base queues behind that lock, and pg_stat_activity names the pool of
// the connection it waits on. The pass makes that read before it calls GitHub, so the GitHub here
// answers nothing it asks. Pointed back at database.Pool, the same wait answers dispatch-requests.
func TestTheMergeWindowReconcileTakesNoRequestPoolConnection(t *testing.T) {
	database := storetest.Open(t)
	_, natsURL := testnats.Start(t)
	github := githubtest.Server(t, githubtest.Spec{Handle: func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	}})
	gate := holdTableExclusively(t, database, "merge_window_repositories")
	env := githubAppEnv(t, github)
	env["DISPATCH_MERGE_WINDOW_REPOS"] = "acme/widgets"
	process := startDispatchProcessWith(t, database.Pool.Config().ConnString(), dispatchOptions{NATSURL: natsURL, Env: env})
	application := applicationBehind(t, database, gate, process, windowBaseReadStatement, time.Minute)
	// Released as soon as the name is read, so the pass runs on and the process stops in order.
	if err := gate.Rollback(context.Background()); err != nil {
		t.Fatalf("release merge_window_repositories: %v", err)
	}
	if want := "dispatch-" + store.BackgroundPool; application != want {
		t.Fatalf("the merge window reconcile read its repository's base on a %s connection, want %s: a loop's statements belong on the background pool, not on the connections requests are served from", application, want)
	}
}
