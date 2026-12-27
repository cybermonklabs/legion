package api

import (
	"reflect"
	"testing"
)

func init() {
	registerEntryTestRows(entryTestRows{
		entry: forgetSessionContract,
		requests: map[string]reflect.Type{
			"POST /legion/v1/claims/forget-session": reflect.TypeFor[ForgetSessionRequest](),
		},
		answers: func(*testing.T) map[AnswerID]answerFixture {
			return map[AnswerID]answerFixture{
				AnswerForgetSession: {roots: typesOf(ForgetSessionResponse{}), bodies: []any{forgetSessionGolden}},
			}
		},
	})
}

var forgetSessionGolden = ForgetSessionResponse{
	Claim: "legion-legion-legion-209-tester", ForgottenSession: "ses_tester", HandoverSuppressed: true,
}

func TestForgetSessionAnswerGolden(t *testing.T) {
	t.Parallel()
	golden(t, "forget-session.json", forgetSessionGolden)
}
