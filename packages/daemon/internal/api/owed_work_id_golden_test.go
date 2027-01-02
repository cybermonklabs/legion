package api

import "testing"

func TestOwedWorkIDAnswerGolden(t *testing.T) {
	t.Parallel()
	golden(t, "owed-work-id.json", OwedResponse{Owes: true, Work: "the testing phase of LEGION-208", WorkID: "work-7c2e",
		Architect: "legion-legion-legion-208-architect"})
}
