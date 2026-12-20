package intake

import (
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// The GitHub consumer the daemon opens for the repositories it hears takes, on a real hub, every
// subject Envoy's goldens publish for those repositories (packages/contracts/fixtures/
// github-envelopes, which Envoy's golden test writes from its webhook fixtures), and none of the
// copies Envoy's listener publishes of a CI delivery under the ci kind, ci.<event>.<action>. The
// copies are stored first, so a filter that took one would hand it over ahead of the goldens.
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
	if _, err := OpenConsumers(t.Context(), js, countedFixturePool(migratedPool(t)), spec); err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	for _, repository := range repositories {
		for _, kind := range []string{"workflow_job.completed", "workflow_run.requested", "check_run.created", "check_suite.completed", "status.success", "merge_group.checks_requested", "pull_request.enqueued"} {
			publish(t, js, GitHubRepositoryPrefix(repository)+".ci."+kind, []byte(`{}`))
		}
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
		t.Fatalf("the GitHub consumer of %v handed over %q, want every golden subject but no CI copy, in order: %q", repositories, heard, wanted)
	}
	if info := consumerInfo(t, stream, githubConsumerName(spec.Project)); info.NumPending != 0 {
		t.Fatalf("the GitHub consumer leaves %d messages pending past the goldens, want none", info.NumPending)
	}
}

// filtersTake reports whether one of filters takes subject as NATS matches a filter subject: a `*`
// token takes any one token, and a `>` that ends the filter takes one or more.
func filtersTake(filters []string, subject string) bool {
	tokens := strings.Split(subject, ".")
	return slices.ContainsFunc(filters, func(filter string) bool {
		parts := strings.Split(filter, ".")
		for i, part := range parts {
			if part == ">" {
				return i == len(parts)-1 && len(tokens) > i
			}
			if i >= len(tokens) || part != "*" && part != tokens[i] {
				return false
			}
		}
		return len(parts) == len(tokens)
	})
}
