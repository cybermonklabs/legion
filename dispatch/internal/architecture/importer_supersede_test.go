package architecture

import (
	"context"
	"errors"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/auth"
	"github.com/cybermonklabs/legion/dispatch/internal/events"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp/ratelimit"
	"github.com/cybermonklabs/legion/dispatch/internal/githubapp/ratelimit/ratelimittest"
	"github.com/cybermonklabs/legion/packages/envoy/githubrate"
)

// A source whose every sync is held by a GitHub rate limit recorded in github_rate_limits fails
// the same way each time; the importer's rule is that the same failure over and over emits one
// architecture.sync_failed event, not one per sync. The second sync runs after a minute has passed
// on the database's clock (the recorded limit's end moved one minute closer), as a later tick does.
func TestAHeldGitHubRateLimitEmitsOneSyncFailedEvent(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	fake := &fakeSource{t: t, files: validFiles()}
	_, database := newImporterFixture(t, fake)

	limits := ratelimit.New(database.Pool)
	pemText, err := fixtureKeyPEM()
	if err != nil {
		t.Fatalf("generate fixture key: %v", err)
	}
	server := httptest.NewServer(fake.handler())
	t.Cleanup(server.Close)
	client, err := githubapp.New(&auth.AppConfig{ClientID: "Iv1.test", PEM: pemText}, server.URL, githubapp.WithLimits(limits))
	if err != nil {
		t.Fatalf("new github client: %v", err)
	}
	importer := NewImporter(database, client, events.NewBroker())

	if _, err := limits.Record(ctx, githubapp.AppScope, time.Hour, githubrate.CausePrimaryLimit); err != nil {
		t.Fatalf("record the App's rate limit: %v", err)
	}

	first, err := importer.Sync(ctx, "CORE", archRepo)
	var limited *githubapp.RateLimitError
	if !errors.As(err, &limited) || !limited.Held {
		t.Fatalf("first sync: err = %v, want the held rate limit", err)
	}
	ratelimittest.ShortenLimits(t, database, time.Minute)
	second, err := importer.Sync(ctx, "CORE", archRepo)
	if !errors.As(err, &limited) || !limited.Held {
		t.Fatalf("second sync: err = %v, want the held rate limit", err)
	}

	var failed []string
	for _, event := range projectEvents(t, database) {
		if strings.HasPrefix(event, "architecture.sync_failed ") {
			failed = append(failed, event)
		}
	}
	if len(failed) != 1 {
		text := func(value *string) string {
			if value == nil {
				return "<nil>"
			}
			return *value
		}
		t.Errorf("one held rate limit over two syncs emitted %d architecture.sync_failed events, want 1: "+
			"the failure text carries the limit's remaining wait, so every sync records a \"changed\" error "+
			"(last_error %q then %q)\nevents: %#v", len(failed), text(first.LastError), text(second.LastError), failed)
	}
}
