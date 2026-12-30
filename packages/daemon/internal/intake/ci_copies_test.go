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
	"github.com/sjawhar/legion/daemon/internal/testpg"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

func TestTheGitHubConsumerHearsTheGoldenSubjectsItsDecoderReads(t *testing.T) {
	t.Parallel()
	goldens, err := filepath.Glob(filepath.Join("..", "..", "..", "contracts", "fixtures", "github-envelopes", "*.json"))
	if err != nil || len(goldens) == 0 {
		t.Fatalf("Envoy golden envelopes: %v, %d found", err, len(goldens))
	}
	var repositories []ghrepo.Repository
	var wanted, unread []string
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
		switch kind := golden.Payload["kind"]; kind {
		case "pr", "review", "push":
			wanted = append(wanted, golden.Topic)
		case "job", "workflow", "sub_issue":
			unread = append(unread, golden.Topic)
		case "comment":
			if strings.HasPrefix(golden.Topic, GitHubRepositoryPrefix(repository)+".issue.") {
				unread = append(unread, golden.Topic)
			} else {
				wanted = append(wanted, golden.Topic)
			}
		default:
			t.Fatalf("golden %s is of kind %v, which this test does not know: add it to the subjects the consumer hears or to those it leaves out", path, kind)
		}
	}

	js := testnats.InProcessJetStream(t)
	stream := testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	spec := consumerSpec(&lockedBuffer{})
	spec.Repositories = repositories
	if _, err := OpenConsumers(t.Context(), js, testpg.ForProject(migratedPool(t)), spec); err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	for _, repository := range repositories {
		for _, kind := range []string{"workflow_job.completed", "workflow_run.requested", "check_run.created", "check_suite.completed", "status.success", "merge_group.checks_requested", "pull_request.enqueued"} {
			publish(t, js, GitHubRepositoryPrefix(repository)+".ci."+kind, []byte(`{}`))
		}
		wanted = append(wanted, GitHubRepositoryPrefix(repository)+".pr.7.checks", GitHubRepositoryPrefix(repository)+".stream.7.read",
			GitHubRepositoryPrefix(repository)+".default_branch.workflow.nightly_yaml.completed.schedule")
	}
	for _, subject := range unread {
		publish(t, js, subject, []byte(`{}`))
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
		t.Fatalf("the GitHub consumer of %v handed over %q, want the subjects its decoder reads and none of %q, in order: %q", repositories, heard, unread, wanted)
	}
	if info := consumerInfo(t, stream, githubConsumerName(spec.Project)); info.NumPending != 0 {
		t.Fatalf("the GitHub consumer leaves %d messages pending past the goldens, want none", info.NumPending)
	}
}

func TestTheDaemonNamesStreamWithoutFollowingCICopies(t *testing.T) {
	t.Parallel()
	repository := ghrepo.MustParse("acme/widgets")
	prefix := GitHubRepositoryPrefix(repository)
	filters := githubFilters([]ghrepo.Repository{repository})
	want := []string{prefix + ".default_branch.>", prefix + ".pr.>", prefix + ".push.>", prefix + ".stream.>"}
	if !slices.Equal(filters, want) {
		t.Errorf("the daemon's GitHub filters of %s are %q, want %q", repository, filters, want)
	}
	for _, subject := range []string{prefix + ".stream", prefix + ".ci.workflow_job.completed", prefix + ".job.7.completed", prefix + ".workflow.ci_yaml.completed"} {
		if filtersTake(filters, subject) {
			t.Errorf("the daemon's GitHub filters of %s take %s", repository, subject)
		}
	}
	for _, subject := range []string{
		prefix + ".pr.7", prefix + ".pr.7.review", prefix + ".pr.7.checks", prefix + ".push.branch.main",
		prefix + ".default_branch.workflow.nightly_yaml.completed.schedule",
		prefix + ".stream.7.merge_conflict", prefix + ".stream.7.read", prefix + ".stream.7.unwatched",
	} {
		if !filtersTake(filters, subject) {
			t.Errorf("the daemon's GitHub filters of %s leave out %s", repository, subject)
		}
	}
}
