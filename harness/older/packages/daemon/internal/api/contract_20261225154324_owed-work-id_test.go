package api

import "testing"

func owedWorkIDContractBody() OwedResponse {
	return OwedResponse{Owes: true, Work: "the testing phase of LEGION-208", WorkID: "work-7c2e",
		Architect: "legion-legion-legion-208-architect", Wait: waitContractView()}
}

func init() {
	registerEntryTestRows(entryTestRows{
		entry: owedWorkIdContract,
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerOwed: {roots: typesOf(OwedResponse{}), bodies: []any{owedWorkIDContractBody()}},
			}
		},
	})
}

func TestOwedWorkIDAnswerGolden(t *testing.T) {
	t.Parallel()
	golden(t, "owed-work-id.json", OwedResponse{Owes: true, Work: "the testing phase of LEGION-208", WorkID: "work-7c2e",
		Architect: "legion-legion-legion-208-architect"})
}
