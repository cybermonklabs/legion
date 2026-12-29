package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: issueCheckWaitContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/claims/wait": reflect.TypeFor[WaitRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerWaitNews: {roots: typesOf(WaitNewsResponse{}), bodies: []any{WaitNewsResponse{Pending: true}}},
			}
		},
	})
}

func TestIssueCheckWaitAnswerGolden(t *testing.T) {
	t.Parallel()
	base := waitContractView()
	golden(t, "issue-check-wait.json", WaitResponse{Wait: &WaitView{
		ID: "issue-wait-a", Issue: base.Issue, Generation: 1, Kind: "issue",
		Claim: "legion-legion-legion-208-architect", WaitingOn: "The protected merge's integration result",
		WakeAt: base.WakeAt, DeclaredAt: base.DeclaredAt,
	}})
}
