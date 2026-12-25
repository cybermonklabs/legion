package api

// 20261225215726 linked-pull-request-merge: POST /legion/v1/pull-requests/merge-dependency
// accepts {grantId, issue, repo, pullRequest, head} from the project's registered controller.
// It records an existing link as a dependency and submits its named head to GitHub's native
// queue after GitHub reports the required reviews and checks. It answers {head, queueEntry}.
// It creates no task run and takes no evidence of delivery.
const linkedPullRequestMergeContract = 20261225215726

const AnswerLinkedMerge AnswerID = "linked-pull-request-merge"

func init() {
	registerEntry(contractEntry{
		id: linkedPullRequestMergeContract, slug: "linked-pull-request-merge",
		answers: []Answer{
			{ID: AnswerLinkedMerge, Routes: []string{"POST " + linkedDependencyMergePath}, Since: linkedPullRequestMergeContract},
		},
		identityAnswers: []AnswerID{AnswerLinkedMerge},
	})
}
