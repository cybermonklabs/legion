package issues

import (
	"slices"
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/telemetry"
)

// TestThePipelineJobListsPickAndOrderTheServedRows: the slowest jobs are the five served rows
// with the highest p50_minutes, a row with none left out, and the failing jobs the served rows
// with a failure, most failures first, ties by repository, workflow and job name; both leave
// each row as the view served it and the served list in its order.
func TestThePipelineJobListsPickAndOrderTheServedRows(t *testing.T) {
	t.Parallel()
	job := func(name string, p50 *float64, failure uint64) telemetry.CIJob {
		return telemetry.CIJob{Repository: "acme/widgets", Workflow: "checks", Job: name, P50Minutes: p50, Failure: failure, Results: 10}
	}
	served := []telemetry.CIJob{
		job("lint", new(2.0), 0), job("untimed", nil, 3), job("unit", new(9.0), 1), job("e2e", new(30.0), 2),
		job("build", new(9.0), 0), job("docs", new(1.0), 0), job("types", new(4.0), 2),
	}
	before := slices.Clone(served)
	names := func(jobs []telemetry.CIJob) []string {
		var names []string
		for _, job := range jobs {
			names = append(names, job.Job)
		}
		return names
	}
	if got, want := names(slowestJobs(served)), []string{"e2e", "build", "unit", "types", "lint"}; !slices.Equal(got, want) {
		t.Errorf("slowest jobs=%v, want %v", got, want)
	}
	if got, want := names(failingJobs(served)), []string{"untimed", "e2e", "types", "unit"}; !slices.Equal(got, want) {
		t.Errorf("failing jobs=%v, want %v", got, want)
	}
	if !slices.Equal(names(served), names(before)) {
		t.Errorf("the served rows are now %v, want them as served: %v", names(served), names(before))
	}
	if slowest := slowestJobs(served)[0]; slowest.P50Minutes != served[3].P50Minutes || slowest.Results != 10 {
		t.Errorf("the slowest job is %+v, want the e2e row as served", slowest)
	}
}
