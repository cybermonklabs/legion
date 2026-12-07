package record

import (
	"context"
	"testing"

	"github.com/sjawhar/envoy/testdbcost/setunset"
)

// releaseBeforeTheTaskCopies applies the older schema, seeds its plan and upgrades it. The
// comparison reads the versions and every seeded plan, task and branch, not the store's address.
func TestTheHelpersDoTheSameDatabaseWorkWithTheRecorderSetAndUnset(t *testing.T) {
	t.Parallel()
	setunset.Run(t, setunset.Scenario{
		Variables: []string{"LEGION_TEST_PG_DSN"},
		Spans:     []string{"migrate direct", "migrate store"},
		Run: func(t *testing.T) {
			st := releaseBeforeTheTaskCopies(t)
			ctx := context.Background()
			// An empty schema_version reads as no versions, a value both copies print, rather than a
			// NULL the scan refuses, which would end the copy before the comparison.
			var versions, plans, tasks, branches string
			err := st.Pool().QueryRow(ctx, `select
				(select coalesce(string_agg(version::text, ',' order by version), '') from schema_version),
				(select coalesce(jsonb_agg(to_jsonb(p) order by issue, generation, version)::text, '[]') from issue_plans p),
				(select coalesce(jsonb_agg(to_jsonb(p) order by issue, generation, task)::text, '[]') from plan_tasks p),
				(select coalesce(jsonb_agg(to_jsonb(p) order by issue, generation)::text, '[]') from plan_branches p)`).Scan(&versions, &plans, &tasks, &branches)
			setunset.Value(t, "releaseBeforeTheTaskCopies: database %s, versions %s, plans %s, tasks %s, branches %s, error %v",
				setunset.Normalize(st.Pool().Config().ConnConfig.Database), versions, setunset.Normalize(plans), setunset.Normalize(tasks), setunset.Normalize(branches), err)
			if err != nil {
				t.Fatal(err)
			}
			st.Close()
		},
	})
}
