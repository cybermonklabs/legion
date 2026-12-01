package api

// 20261201073238 questions-for-controller: State lists up to 100 questions to stopped agents
// that the answer loop passed to the controller in the last seven days. The controller can
// read missed notices after a restart. The array is empty rather than null. Older clients
// receive no key because strict readers reject fields they do not know.
const questionsForControllerContract = 20261201073238

func init() {
	registerEntry(contractEntry{
		id: questionsForControllerContract, slug: "questions-for-controller",
		bands: []stateNarrowing{
			{contract: questionsForControllerContract, state: withoutQuestionsForController, dropped: "questionsForController"},
		},
		enumeratedFields: []EnumeratedField{
			{Answer: AnswerState, KeyPath: "questionsForController.*.role", Values: questionRoles},
		},
	})
}

var questionRoles = valuesFrom(questionsForControllerContract, floorRoles...)
