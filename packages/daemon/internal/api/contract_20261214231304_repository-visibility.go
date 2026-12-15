package api

// The visibility route lets a current launch reuse the project's GitHub repository read.
const repositoryVisibilityContract = 20261214231304

const AnswerRepositoryVisibility AnswerID = "repository-visibility"

func init() {
	registerEntry(contractEntry{
		id: repositoryVisibilityContract, slug: "repository-visibility",
		answers:         []Answer{{ID: AnswerRepositoryVisibility, Routes: []string{"POST /legion/v1/repositories/visibility"}, Since: repositoryVisibilityContract}},
		identityAnswers: []AnswerID{AnswerRepositoryVisibility},
	})
}
