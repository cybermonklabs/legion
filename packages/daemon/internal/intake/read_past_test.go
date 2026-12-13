package intake

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The GitHub durable passes the messages of a repository its filter does not hold. Once its
// filter takes the repository in, each message it passed that was stored after the moment the
// caller names (SeenThrough when the repository was recorded) is applied once, and one stored
// before it is not. The span is kept on the durable with its filter, so the next open applies it
// when the run that took the repository in stopped before it could.
func TestTheGitHubDurableAppliesWhatItPassedOnceItsFilterTakesTheRepositoryIn(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := migratedPool(t)
	createWrites(t, pool)
	js, stream := testJetStream(t)
	spec := consumerSpec(&lockedBuffer{})
	widgets, legion := ghrepo.MustParse("acme/widgets"), ghrepo.MustParse("sjawhar/legion")
	spec.Repositories = []ghrepo.Repository{widgets}
	github := githubConsumerName(spec.Project)

	publish(t, js, "notifications.github.sjawhar.legion.pr.1", pullRequestOpenedEnvelope(t, 1))
	consumers, err := OpenConsumers(ctx, js, pool, spec)
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	recorded := consumers.SeenThrough()
	stop := runConsumers(t, consumers, factMarks())
	passed := publish(t, js, "notifications.github.sjawhar.legion.pr.2", pullRequestOpenedEnvelope(t, 2))
	publish(t, js, "notifications.github.acme.widgets.pr.3",
		[]byte(strings.ReplaceAll(string(pullRequestOpenedEnvelope(t, 3)), "sjawhar/legion", "acme/widgets")))
	testwait.Eventually(t, "acme/widgets' event applied", func() bool { return slices.Equal(writeHandlers(t, pool), []string{"pr-3"}) })
	waitDelivered(t, stream, github)
	if info := consumerInfo(t, stream, github); info.Delivered.Stream <= passed.Sequence {
		t.Fatalf("the GitHub durable delivered through stream sequence %d, want past %d, sjawhar/legion's event it passed", info.Delivered.Stream, passed.Sequence)
	}
	stop()

	heard := []ghrepo.Repository{widgets, legion}
	if err := consumers.SetRepositories(ctx, heard, recorded); err != nil {
		t.Fatalf("SetRepositories: %v", err)
	}
	if _, held := consumerInfo(t, stream, github).Config.Metadata[readPastKey]; !held {
		t.Fatal("the GitHub durable keeps no span after its filter took sjawhar/legion in, so nothing applies what it passed")
	}
	spec.Repositories = heard
	defer startConsume(t, js, spec, pool, factMarks())()
	testwait.Eventually(t, "the span the GitHub durable passed applied and taken off it", func() bool {
		_, held := consumerInfo(t, stream, github).Config.Metadata[readPastKey]
		return !held
	})
	if got, want := writeHandlers(t, pool), []string{"pr-3", "pr-2"}; !slices.Equal(got, want) {
		t.Fatalf("applied %q, want %q: the passed event once, and none stored before sjawhar/legion was recorded", got, want)
	}
}
