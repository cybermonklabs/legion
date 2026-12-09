package collect

import (
	"bytes"
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/sim/window"
)

// A window's pull requests lie in repositories of several owners, and a deployment's broker
// releases the token of one owner a run, so a collection takes a token an owner and carries each
// request the token of the owner of the repository it reads. A repository whose owner the
// collection holds no token of it reads nothing of, and the window lists it among the inputs it
// lacks.
func TestEachGitHubReadCarriesTheTokenOfItsRepositorysOwner(t *testing.T) {
	t.Parallel()
	out := filepath.Join(t.TempDir(), "raw")
	fixture := newFixtureOf(t, out, "other/repo-2", "third/repo-3")
	fixture.cfg.GitHubTokens = map[string]string{"acme": fixture.tokens["acme"], "other": fixture.tokens["other"]}
	collected, err := Collect(context.Background(), fixture.cfg)
	if err != nil {
		t.Fatalf("Collect: %v", err)
	}
	owners := map[string]bool{}
	for _, sent := range fixture.github.all() {
		owner := sentOwner(sent)
		if sent.path == "/graphql" && owner == "" {
			for candidate, token := range fixture.tokens {
				if token == sent.bearer {
					owner = candidate
					break
				}
			}
		}
		owners[owner] = true
		if sent.bearer != fixture.tokens[owner] {
			t.Errorf("the collector read %s carrying another token than %s's", sent.path, owner)
		}
	}
	for _, owner := range []string{"acme", "other"} {
		if !owners[owner] {
			t.Errorf("the collector read nothing of %s, so this test proves nothing of the token its reads carry", owner)
		}
	}
	if owners["third"] {
		t.Error("the collector read a repository of third, whose token the collection holds none of")
	}
	if slices.Contains(collected.Repositories, "third/repo-3") {
		t.Errorf("the collection read %v, and it holds no token of third", collected.Repositories)
	}
	want := window.UnreadableInput{Kind: "repository", Subject: "third/repo-3", Reason: "no-token",
		Detail: "no GitHub token of third was given"}
	if !slices.Contains(collected.Unread, want) {
		t.Errorf("the window lacks the inputs %+v, want %+v among them", collected.Unread, want)
	}
}

// GitHub's quota is shared with the daemon and the other roles. Where a collection is told to
// leave them a reserve, an answer that leaves no more of the quota than that reserve holds the
// collection's next read until GitHub's own reset, and the collection says on its standard error
// how long it waits and what for.
func TestAReadWaitsWhileTheQuotaStandsAtTheReserve(t *testing.T) {
	t.Parallel()
	reset := time.Date(2001, 3, 5, 14, 0, 0, 0, time.UTC)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("X-RateLimit-Remaining", "3")
		w.Header().Set("X-RateLimit-Limit", "5000")
		w.Header().Set("X-RateLimit-Reset", strconv.FormatInt(reset.Unix(), 10))
		fmt.Fprint(w, `{}`)
	}))
	t.Cleanup(server.Close)

	var stderr bytes.Buffer
	var waited []time.Duration
	reads, mu := 0, sync.Mutex{}
	reader, err := newGitHubReader(Config{
		GitHubAPI:    server.URL,
		GitHubTokens: map[string]string{"": "github-token-of-the-test"},
		Reserve:      5,
		Stderr:       &stderr,
	}, &reads, &mu)
	if err != nil {
		t.Fatalf("newGitHubReader: %v", err)
	}
	now := reset.Add(-10 * time.Minute)
	reader.now = func() time.Time { return now }
	reader.wait = func(_ context.Context, d time.Duration) error {
		waited = append(waited, d)
		return nil
	}
	page, err := url.Parse(server.URL + "/repos/acme/repo-1/pulls/10")
	if err != nil {
		t.Fatal(err)
	}
	for read := range 2 {
		if _, _, err := reader.read(context.Background(), "acme", page); err != nil {
			t.Fatalf("read %d: %v", read+1, err)
		}
	}
	want := reset.Add(rateLimitMargin).Sub(now)
	if !slices.Equal(waited, []time.Duration{want}) {
		t.Errorf("the reader waited %v, want one wait of %s: the first answer left the quota at the reserve", waited, want)
	}
	if !strings.Contains(stderr.String(), "at or below the reserve of 5") {
		t.Errorf("the collection said %q of its wait; want it to name the reserve it leaves", stderr.String())
	}
}
