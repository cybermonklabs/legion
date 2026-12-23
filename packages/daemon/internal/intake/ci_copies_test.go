package intake

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/envoy/subjectforms"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The durable hears webhook and Event Streams subjects, but not raw CI copies or readiness.
// Excluded subjects are stored first so an overbroad filter hands one over before the backlog.
func TestTheGitHubConsumerHearsEveryGoldenSubjectButTheCICopies(t *testing.T) {
	t.Parallel()
	goldens, err := filepath.Glob(filepath.Join("..", "..", "..", "contracts", "fixtures", "github-envelopes", "*.json"))
	if err != nil || len(goldens) == 0 {
		t.Fatalf("Envoy golden envelopes: %v, %d found", err, len(goldens))
	}
	var repositories []ghrepo.Repository
	var wanted []string
	for _, path := range goldens {
		data, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		var golden struct {
			Topic   string         `json:"topic"`
			Payload map[string]any `json:"payload"`
		}
		if err := json.Unmarshal(data, &golden); err != nil {
			t.Fatalf("decode golden %s: %v", path, err)
		}
		repository := ghrepo.MustParse(golden.Payload["repo"].(string))
		if !slices.Contains(repositories, repository) {
			repositories = append(repositories, repository)
		}
		wanted = append(wanted, golden.Topic)
	}

	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	spec := consumerSpec(&lockedBuffer{})
	spec.Repositories = repositories
	if _, err := OpenConsumers(t.Context(), js, testpg.ForProject(migratedPool(t)), spec); err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	for _, repository := range repositories {
		for _, kind := range []string{"workflow_job.completed", "workflow_run.requested", "check_run.created", "check_suite.completed", "status.success", "merge_group.checks_requested", "pull_request.enqueued", "receipt"} {
			publish(t, js, GitHubRepositoryPrefix(repository)+".ci."+kind, []byte(`{}`))
		}
		wanted = append(wanted, GitHubRepositoryPrefix(repository)+".stream.7.read")
		publish(t, js, GitHubRepositoryPrefix(repository)+".readiness", []byte(`{}`))
	}
	for _, subject := range wanted {
		publish(t, js, subject, []byte(`{}`))
	}

	consumer, err := stream.Consumer(t.Context(), githubConsumerName(spec.Project))
	if err != nil {
		t.Fatalf("look up the GitHub consumer: %v", err)
	}
	batch, err := consumer.Fetch(len(wanted), jetstream.FetchContext(testwait.Context(t)))
	if err != nil {
		t.Fatalf("fetch from the GitHub consumer: %v", err)
	}
	var heard []string
	for msg := range batch.Messages() {
		heard = append(heard, msg.Subject())
	}
	if !slices.Equal(heard, wanted) {
		t.Fatalf("the GitHub consumer of %v handed over %q, want webhook and Event Streams subjects but no CI copy or readiness event, in order: %q", repositories, heard, wanted)
	}
	if info := consumerInfo(t, stream, githubConsumerName(spec.Project)); info.NumPending != 0 {
		t.Fatalf("the GitHub consumer leaves %d messages pending past the goldens, want none", info.NumPending)
	}
}

// The daemon explicitly follows Event Streams facts and excludes raw CI copies and readiness.
func TestTheDaemonNamesStreamWithoutFollowingCICopies(t *testing.T) {
	t.Parallel()
	repository := ghrepo.MustParse("acme/widgets")
	prefix := GitHubRepositoryPrefix(repository)
	filters := githubFilters([]ghrepo.Repository{repository})
	want := append(subjectforms.GithubFiltersWithoutNamedOnly(prefix), prefix+".stream.>")
	if !slices.Equal(filters, want) {
		t.Errorf("the daemon's GitHub filters of %s are %q, want %q", repository, filters, want)
	}
	for _, subject := range []string{prefix + ".stream", prefix + ".ci.workflow_job.completed", prefix + ".ci.receipt", prefix + ".readiness"} {
		if filtersTake(filters, subject) {
			t.Errorf("the daemon's GitHub filters of %s take %s", repository, subject)
		}
	}
	for _, subject := range []string{
		prefix + ".pr.7", prefix + ".pr.7.review", prefix + ".push.branch.main",
		prefix + ".stream.7.merge_conflict", prefix + ".stream.7.read", prefix + ".stream.7.unwatched",
	} {
		if !filtersTake(filters, subject) {
			t.Errorf("the daemon's GitHub filters of %s leave out %s", repository, subject)
		}
	}
}
