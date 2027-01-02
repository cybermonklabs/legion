package delivery

import (
	"fmt"
	"net/http"
	"strconv"
	"sync"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/events"
)

// The pull requests of the ordinary-path test, which no other test of the package names.
const (
	ordinaryNonTaskPR = 6641
	ordinaryTaskPR    = 6642
)

// TestARelabelAfterTheMergeLeavesTheMergedPullRequestsClassificationOnTheOrdinaryPath: a pull
// request of a population author is merged, and its closed delivery goes through the production
// intake (NATS and Intake.deliver), which reads the pull request and classifies it by its live
// labels. Then its live label changes to the other class, and GitHub sends a labeled delivery of
// the merged pull request. The intake stores the merged row only for a closed and merged
// delivery (pullRequestWriter.apply), so the labeled delivery leaves the classification of the
// merge as it was: a pull request merged without the task label keeps its row of
// delivery_pull_requests after it is labelled task, and one merged as a task gets no row after it
// is labelled non-task.
//
// This is the ordinary path, with no take-over and no replay of the stream, and it is the same at
// main and at #15952's head. So the head's effectPullRequest receipt, which only a replay or a
// redelivery of the closed delivery reads, loses no row that main's ordinary path writes or
// deletes.
//
// The controls: the two rows store different rows at the merge, so the count of rows sees the
// classification; and IsPopulationPR classifies each new label the other way, so a labeled
// delivery that classified the pull request again would change the count.
func TestARelabelAfterTheMergeLeavesTheMergedPullRequestsClassificationOnTheOrdinaryPath(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name            string
		number          int
		merged, relabel string
		rows            int
	}{
		{name: "merged as a non-task pull request, then labelled task", number: ordinaryNonTaskPR, merged: "non-task", relabel: "task", rows: 1},
		{name: "merged as a task pull request, then labelled non-task", number: ordinaryTaskPR, merged: "task", relabel: "non-task", rows: 0},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			pool, ctx := deliveryTestPool(t)
			settings := seedDeliverySettings(t, ctx, pool)
			url := fmt.Sprintf("https://github.com/acme/widgets/pull/%d", row.number)
			var mu sync.Mutex
			label := row.merged
			fake := newFakeGitHub(t)
			fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d", row.number), func(w http.ResponseWriter, _ *http.Request) {
				mu.Lock()
				live := label
				mu.Unlock()
				mustEncode(t, w, map[string]any{
					"number": row.number, "title": "feat: a widget", "html_url": url,
					"user": map[string]any{"login": "octocat"}, "labels": []any{map[string]any{"name": live}},
					"created_at": "2026-12-28T00:00:00Z", "merged_at": "2026-12-28T02:00:00Z",
					"merge_commit_sha": fmt.Sprintf("%040x", row.number*101), "additions": 10, "deletions": 2, "body": "",
					"head": map[string]any{"ref": "topic/widget"},
				})
			})
			fake.handle(fmt.Sprintf("GET /repos/acme/widgets/pulls/%d/commits", row.number), func(w http.ResponseWriter, r *http.Request) {
				if r.URL.Query().Get("page") == "2" {
					mustEncode(t, w, []any{})
					return
				}
				mustEncode(t, w, []any{map[string]any{"commit": map[string]any{"message": "feat: a widget", "author": map[string]any{"date": "2026-12-28T00:00:00Z"}}}})
			})
			natsClient := intakeTestClient(t)
			startIntake(t, newIntake(tuningFor(t), natsClient, pool, deliveryTestLeases(t, pool), fake.newTestClient(), events.NewBroker(), loadedSettingsCache(t, ctx, pool), NewAttributor()))
			awaitBoundDurable(t, natsClient)

			delivery := func(action, updated string) map[string]string {
				return map[string]string{
					"kind": "pr", "action": action, "merged": "true", "repo": deliveryRepo, "number": strconv.Itoa(row.number),
					"title": "feat: a widget", "author": "octocat", "url": url,
					"head_repo": deliveryRepo, "head_ref": "topic/widget", "base_ref": "main",
					"head_sha": fmt.Sprintf("%040x", row.number*100+41), "merge_commit_sha": fmt.Sprintf("%040x", row.number*101),
					"updated_at": updated, "merged_at": "2026-12-28T02:00:00Z",
				}
			}
			const stored = `select count(*) from delivery_pull_requests where repo = $1 and number = $2`

			publishPullRequestEnvelope(t, natsClient, "acme", "widgets", row.number, delivery("closed", "2026-12-28T02:00:00Z"))
			awaitAcknowledged(t, natsClient)
			if got := count(t, ctx, pool, stored, deliveryRepo, row.number); got != row.rows {
				t.Fatalf("the merge of #%d labelled %s stored %d rows of delivery_pull_requests, want %d", row.number, row.merged, got, row.rows)
			}

			mergedAt := time.Date(2026, 12, 28, 2, 0, 0, 0, time.UTC)
			for _, classified := range []struct {
				label      string
				population bool
			}{{row.merged, row.rows == 1}, {row.relabel, row.rows == 0}} {
				population, err := IsPopulationPR(RawPullRequest{Repo: deliveryRepo, Number: row.number, Title: "feat: a widget", Author: "octocat",
					Labels: []string{classified.label}, MergedAt: mergedAt}, settings)
				if err != nil || population != classified.population {
					t.Fatalf("control: #%d labelled %s classifies as population %v, %v; want %v", row.number, classified.label, population, err, classified.population)
				}
			}
			mu.Lock()
			label = row.relabel
			mu.Unlock()
			publishPullRequestEnvelope(t, natsClient, "acme", "widgets", row.number, delivery("labeled", "2026-12-28T03:00:00Z"))
			awaitAcknowledged(t, natsClient)
			if got := count(t, ctx, pool, stored, deliveryRepo, row.number); got != row.rows {
				t.Errorf("after #%d was labelled %s and its labeled delivery came, delivery_pull_requests holds %d rows of it, want %d: the classification of the merge",
					row.number, row.relabel, got, row.rows)
			}
		})
	}
}
