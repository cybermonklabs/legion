package api

// 20261225215726 linked-pull-request-merge: POST /legion/v1/pull-requests/merge-dependency
// accepts {grantId, issue, repo, pullRequest, head} from the project's registered controller.
// It requires a verified link and matching daemon and GitHub heads. It records the link as a
// dependency and submits the head to an opted-in native queue after GitHub reports its required
// reviews and checks. The repository's GitHub queues must be scoped to the opted-in branches.
// The answer acknowledges the committed dependency record and reports GitHub's queue evidence.
// Its head and queue entry are the values observed at the final read for an existing entry,
// or confirmed by GitHub's enqueue response. Queue evidence describes that past observation.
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
