package api

// 20261214231304 repository-visibility: a current launch reads its project's repository
// visibility from the daemon's shared keep. The route is new and an identity answer, so no
// existing caller's answer changes, and a pod whose daemon lacks it gets 404 and reads GitHub
// itself; DaemonAPIFloor does not move.
const repositoryVisibilityContract = 20261214231304

const AnswerRepositoryVisibility AnswerID = "repository-visibility"

func init() {
	registerEntry(contractEntry{
		id: repositoryVisibilityContract, slug: "repository-visibility",
		answers:         []Answer{{ID: AnswerRepositoryVisibility, Routes: []string{"POST /legion/v1/repositories/visibility"}, Since: repositoryVisibilityContract}},
		identityAnswers: []AnswerID{AnswerRepositoryVisibility},
	})
}
