package api

const turnAskContract = 20261228061108

const AnswerTurnAsk AnswerID = "turn-ask"

func init() {
	registerEntry(contractEntry{
		id: turnAskContract, slug: "turn-ask",
		answers: []Answer{
			{ID: AnswerTurnAsk, Routes: []string{"POST /legion/v1/claims/turn-ask"}, Since: turnAskContract},
		},
		identityAnswers: []AnswerID{AnswerTurnAsk},
	})
}
