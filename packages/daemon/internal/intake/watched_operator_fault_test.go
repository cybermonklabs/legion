package intake

import (
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
)

func TestAWatchedWorkflowFailureIsAFaultWithOrWithoutAnAlertTopic(t *testing.T) {
	for _, withTopic := range []bool{false, true} {
		t.Run(fmt.Sprintf("topic=%t", withTopic), func(t *testing.T) {
			t.Parallel()
			pool := migratedPool(t)
			js, stream := testJetStream(t)
			spec := consumerSpec(&lockedBuffer{})
			spec.WatchedWorkflows = []config.WatchedWorkflow{
				{Repository: ghrepo.MustParse("acme/gadgets"), File: "nightly.yaml", Events: []string{"schedule"}},
			}
			topic := &alertTopic{refuse: 1}
			if withTopic {
				spec.Alerts = alertRoute(t, spec.Logger, topic)
			}
			stop := startConsume(t, js, spec, pool)
			defer stop()
			const subject = "notifications.github.acme.gadgets.default_branch.workflow.nightly_yaml.completed.schedule"
			fields := map[string]any{"repo": "acme/gadgets", "path": ".github/workflows/nightly.yaml", "event": "schedule", "conclusion": "failure", "run_id": "61"}
			last := publish(t, js, subject, watchedRunEnvelope(t, "first-failed-run", fields))
			assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), last)
			if !withTopic {
				last = publish(t, js, subject, watchedRunEnvelope(t, "repeated-failed-run", fields))
				assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), last)
			}
			last = publish(t, js, subject, watchedRunEnvelope(t, "successful-run", withRunFields(fields, map[string]any{"run_id": "62", "conclusion": "success"})))
			assertAcknowledgedThrough(t, stream, githubConsumerName(spec.Project), last)

			var count int
			var project, issue, kind, reason, link string
			if err := pool.QueryRow(t.Context(), `select count(*) over (), project, issue, kind, evidence->>'reason', evidence->>'ref'
				from operator_faults`).Scan(&count, &project, &issue, &kind, &reason, &link); err != nil {
				t.Fatalf("read watched workflow fault: %v", err)
			}
			const runURL = "https://github.com/acme/gadgets/actions/runs/61"
			if count != 1 || project != "CAPTURE" || issue != "CAPTURE" || kind != "workflow-run-failed" || link != runURL ||
				!strings.Contains(reason, "acme/gadgets/nightly.yaml") || !strings.Contains(reason, "schedule") || !strings.Contains(reason, "failure") {
				t.Fatalf("retained %d faults: project=%q issue=%q kind=%q reason=%q link=%q", count, project, issue, kind, reason, link)
			}
			if err := pool.QueryRow(t.Context(), `select count(*) from outbox`).Scan(&count); err != nil || count != 0 {
				t.Fatalf("watched workflow left %d outbox rows (%v), want none", count, err)
			}
			attempts, taken := topic.state()
			if withTopic && (attempts < 2 || len(taken) != 1 || taken[0]["key"] != "legion/CAPTURE/run/acme/gadgets/61/1" || taken[0]["url"] != runURL) {
				t.Fatalf("topic saw %d attempts and accepted %v, want one accepted alert under the original key", attempts, taken)
			}
		})
	}
}
