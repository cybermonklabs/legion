package issuekit

import (
	"strings"

	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

func CheckDeliverySubjects(workflow *workflowstore.TaskWorkflow, repository string) []displaymodel.CheckDeliverySubject {
	var subjects []displaymodel.CheckDeliverySubject
	for _, merge := range selectedCloseCheckMerges(workflow) {
		if repository == "" || strings.EqualFold(repository, merge.repository) {
			subjects = append(subjects, displaymodel.CheckDeliverySubject{
				Repository: merge.repository, PullRequest: merge.pull, MergeCommit: merge.commit,
			})
		}
	}
	return subjects
}
