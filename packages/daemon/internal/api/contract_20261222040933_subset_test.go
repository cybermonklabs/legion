package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/record"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: subsetContract,
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerTakeIn: {bodies: []any{TakeInResponse{
					Operation: takeInFixtureOperation,
					State:     record.TakeInTaken,
					Kind:      record.TakeInKindSubset,
				}}},
			}
		},
	})
}

func TestSubsetAnswerGolden(t *testing.T) {
	take := TakeInResponse{
		Operation: takeInFixtureOperation,
		State:     record.TakeInTaken,
		Kind:      record.TakeInKindSubset,
	}
	before := entryNumber(subsetContract) - 1
	legacy, _ := shapeAnswer(AnswerTakeIn, take, before, before)
	want := take
	want.Kind = ""
	if legacy != want {
		t.Fatalf("subset answer before the subset entry = %+v, want %+v", legacy, want)
	}
	current := entryNumber(subsetContract)
	answer, _ := shapeAnswer(AnswerTakeIn, take, current, current)
	golden(t, "subset.json", answer)
}
