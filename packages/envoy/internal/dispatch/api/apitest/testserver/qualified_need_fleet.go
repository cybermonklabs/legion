//go:build testhooks

package testserver

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func SeedHeldQualifiedNeed(t *testing.T, database *store.Store, consumer, producer DependencyPlanIssue) {
	t.Helper()
	source, err := workflowstore.NewestPlan(t.Context(), database.Pool, producer.Issue.Key)
	if err != nil || source == nil || len(source.Tasks) != 1 || source.Tasks[0].ID != "work" {
		t.Fatalf("read the fixture producer %s's work task: %+v, %v", producer.Issue.Key, source, err)
	}
	tag, err := database.Pool.Exec(t.Context(), `
		update workflow_nodes
		set attributes = jsonb_set(attributes, '{tasks,0,qualified_needs}', jsonb_build_array(
			jsonb_build_object('reference', $2::text, 'issue', $3::text, 'task_key', $4::text)))
		where kind = 'plan' and id = $1 and attributes #>> '{tasks,0,id}' = 'work'`,
		consumer.Plan, producer.Need("work"), producer.Issue.Key, source.Tasks[0].TaskKey())
	if err != nil || tag.RowsAffected() != 1 {
		t.Fatalf("seed the held need of %s in plan %s: %v, %d rows", consumer.Issue.Key, consumer.Plan, err, tag.RowsAffected())
	}
}
