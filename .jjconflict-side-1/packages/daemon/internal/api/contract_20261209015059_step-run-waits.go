package api

// 20261209015059 step-run-waits: phase workers declare waits on their stored step runs through
// claims/wait and report session news through claims/wait-news. The state and issue record gain
// waits, each identifying its run, claim, declaration, wake time and taken work. The owed answer
// gains the declaring session's standing wait. Older callers receive neither new key: the owed
// answer stays an identity answer of the repository-correction entry, and shapeAnswer's owed case,
// which it reads before the identity answers, takes `wait` off a caller below this entry. No
// existing field or value is removed, and WAITING-line quiet waits remain supported.
const stepRunWaitsContract = 20261209015059

const (
	AnswerWait     AnswerID = "wait"
	AnswerWaitNews AnswerID = "wait-news"
)

func init() {
	registerEntry(contractEntry{
		id: stepRunWaitsContract, slug: "step-run-waits",
		bands: []stateNarrowing{{contract: stepRunWaitsContract, issue: withoutRunWaits, dropped: "the issue's stored-run waits"}},
		answers: []Answer{
			{ID: AnswerWait, Routes: []string{"POST /legion/v1/claims/wait"}, Since: stepRunWaitsContract},
			{ID: AnswerWaitNews, Routes: []string{"POST /legion/v1/claims/wait-news"}, Since: stepRunWaitsContract},
		},
		identityAnswers: []AnswerID{AnswerWait, AnswerWaitNews},
	})
}

func withoutRunWaits(issue Issue) (Issue, bool) {
	changed := len(issue.Waits) != 0
	issue.Waits = nil
	return issue, changed
}
