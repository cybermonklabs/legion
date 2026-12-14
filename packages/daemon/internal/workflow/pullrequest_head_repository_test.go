package workflow

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// TestAPullRequestHeadRepositoryControlsIssueAttribution drives the durable consumer, the decoder
// and the workflow together. A fork's pull request on a branch named as the issue's branch is not
// the issue's: its opened and reopened record nothing, and its synchronize moves no head of the
// pull request the issue already has. Those are the events the workflow finds the issue's record
// by branch for; every other one finds it by number, which a fork's pull request is never recorded
// under. A pull request whose head lives in the event's own repository records and moves as
// before: in other capitals, and after a transfer under a configured rename, where GitHub names
// the repository it moved to as both the event's repository and the head's while the issue's
// record keeps the old name. After that transfer a head at the old name is another repository,
// which only the old owner can create there, and counts for no issue either.
func TestAPullRequestHeadRepositoryControlsIssueAttribution(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name, repo, headRepo string
		renames              ghrepo.Renames
		accepted             bool
	}{
		{name: "fork", repo: "sjawhar/legion", headRepo: "contributor/legion"},
		{name: "own repository", repo: "sjawhar/legion", headRepo: "SJAWHAR/Legion", accepted: true},
		{name: "configured rename", repo: "cybermonklabs/legion", headRepo: "cybermonklabs/legion", renames: renamedLegion, accepted: true},
		{name: "the old name after a transfer", repo: "cybermonklabs/legion", headRepo: "sjawhar/legion", renames: renamedLegion},
	} {
		for _, recorded := range []bool{false, true} {
			t.Run(fmt.Sprintf("%s/recorded=%t", tc.name, recorded), func(t *testing.T) {
				t.Parallel()
				pool := migratedPool(t)
				openTree(t, pool)
				parent := "LEGION-208"
				seedIssue(t, pool, record.Issue{Key: "LEGION-209", Tree: parent, Parent: &parent, Project: "LEGION", Title: "child",
					Repo: "sjawhar/legion", GitHubRepo: "sjawhar/legion", DefaultBranch: "main", Phase: phase.Implementing,
					Generation: 1, Status: "in_progress", Rank: "V"})
				if recorded {
					seedPR(t, pool, record.PullRequest{Issue: "LEGION-209", Repo: "sjawhar/legion", Number: 42,
						Branch: "legion/LEGION-209", HeadSHA: "own-head", State: record.PullRequestOpen, Failing: []string{}, Generation: 1})
				}
				publish := headRepositoryPublisher(t, pool, tc.repo, tc.renames)
				event := func(action, head, updated string) map[string]any {
					return map[string]any{"kind": "pr", "action": action, "head_repo": tc.headRepo, "head_ref": "legion/LEGION-209",
						"head_sha": head, "base_ref": "main", "updated_at": updated, "merged": "false"}
				}
				if tc.accepted {
					publish("opened", event("opened", "incoming-head", "2026-11-29T00:00:00Z"))
					if after := snapshot(t, pool); after.PR == nil || after.PR.Number != 43 || after.PR.HeadSHA != "incoming-head" {
						t.Fatalf("opened: recorded pull request %s, want #43 at incoming-head", pullRequestText(after))
					}
					moved := event("synchronize", "moved-head", "2026-11-29T00:01:00Z")
					moved["before"] = "incoming-head"
					publish("synchronize", moved)
					if after := snapshot(t, pool); after.PR == nil || after.PR.Number != 43 || after.PR.HeadSHA != "moved-head" {
						t.Fatalf("synchronize: recorded pull request %s, want #43 at moved-head", pullRequestText(after))
					}
					return
				}
				for _, action := range []string{"synchronize", "opened", "reopened"} {
					before := snapshot(t, pool)
					publish(action, event(action, "incoming-head", "2026-11-29T00:00:00Z"))
					if after := snapshot(t, pool); !reflect.DeepEqual(after, before) {
						t.Errorf("%s of a head in %s changed the record: pull request %s before, %s after; %d outbox rows before, %d after", action, tc.headRepo,
							pullRequestText(before), pullRequestText(after), before.Outbox, after.Outbox)
					}
				}
			})
		}
	}
}

// headRepositoryPublisher runs the CAPTURE daemon's intake consumers over pool for sjawhar/legion
// and, under a configured rename, the name it moved to, as the daemon's heard set carries both,
// with the workflow engine under renames as their handler (githubPublisher). It answers a publish
// that sends one GitHub event of repo's pull request #43 and waits until the consumer acknowledged
// it.
func headRepositoryPublisher(t *testing.T, pool *pgxpool.Pool, repo string, renames ghrepo.Renames) func(action string, fields map[string]any) {
	t.Helper()
	heard := []ghrepo.Repository{ghrepo.MustParse("sjawhar/legion")}
	if partner, paired := renames.Partner("sjawhar/legion"); paired {
		heard = append(heard, partner)
	}
	publish := githubPublisher(t, pool, intake.ConsumerSpec{Project: "CAPTURE", Repositories: heard, Renames: renames}, renamedEngine(renames), nil)
	return func(action string, fields map[string]any) {
		t.Helper()
		fields["repo"], fields["number"] = repo, "43"
		publish("head-repository-"+action, "notifications.github."+strings.ReplaceAll(repo, "/", ".")+".pr.43", action, fields)
	}
}

// githubPublisher runs the intake consumers spec names over pool, with engine as their handler,
// until t ends; prepare, nil for none, gives them what they must know before they run. It answers
// a publish that sends one GitHub event, its payload fields, as the envelope id under subject with
// summary, and waits until the project's GitHub consumer acknowledged it.
func githubPublisher(t *testing.T, pool *pgxpool.Pool, spec intake.ConsumerSpec, engine *Engine, prepare func(*intake.Consumers)) func(id, subject, summary string, fields any) {
	t.Helper()
	js := testJetStream(t)
	spec.AckWait, spec.Logger = testwait.Remaining(t), slog.Default()
	// It publishes no Dispatch event, so a read-back fails t (dispatchtest.NoStoredEventsReader).
	spec.ReadDispatchEvent = dispatchtest.NoStoredEventsReader(t, "githubPublisher")
	spec.ReadDispatchProjectEvent = dispatchtest.NoStoredProjectEventsReader(t, "githubPublisher")
	consumers, err := intake.OpenConsumers(t.Context(), js, pool, spec)
	if err != nil {
		t.Fatal(err)
	}
	if prepare != nil {
		prepare(consumers)
	}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() { done <- consumers.Run(ctx, engine, admissionStub{}) }()
	t.Cleanup(func() {
		cancel()
		if err := testwait.Receive(t, "the intake consumer to stop", done); err != nil {
			t.Errorf("Run: %v", err)
		}
	})
	consumer, err := js.Consumer(t.Context(), "ENVOY_NOTIFICATIONS", "legion-go-"+spec.Project+"-github")
	if err != nil {
		t.Fatal(err)
	}
	return func(id, subject, summary string, fields any) {
		t.Helper()
		payload, err := json.Marshal(fields)
		if err != nil {
			t.Fatal(err)
		}
		envelope, err := json.Marshal(map[string]any{"event_id": id, "source": "github", "source_event_id": id,
			"topic": subject, "dedupe_key": id, "issued_at": 1, "payload_summary": summary, "payload": string(payload), "trace_id": id})
		if err != nil {
			t.Fatal(err)
		}
		ack, err := js.Publish(t.Context(), subject, envelope)
		if err != nil {
			t.Fatal(err)
		}
		testwait.Eventually(t, summary+" to be acknowledged", func() bool {
			info, err := consumer.Info(t.Context())
			return err == nil && info.AckFloor.Stream >= ack.Sequence && info.NumAckPending == 0
		})
	}
}

// pullRequestText is a snapshot's pull request as a failure prints it: the snapshot holds a
// pointer, which %+v prints as an address.
func pullRequestText(s recordSnapshot) string {
	if s.PR == nil {
		return "none"
	}
	return fmt.Sprintf("#%d at %s, %s", s.PR.Number, s.PR.HeadSHA, s.PR.State)
}
