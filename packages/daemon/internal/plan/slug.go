package plan

import "github.com/sjawhar/envoy/dispatchwire/report"

// TaskSlug is how the id of a task stands in its branch. Dispatch reads a task's branch with the
// same function (report.TaskSlug).
func TaskSlug(id string) string {
	return report.TaskSlug(id)
}
