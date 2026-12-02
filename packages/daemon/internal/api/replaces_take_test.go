package api

import (
	"testing"

	"github.com/sjawhar/legion/daemon/internal/claim"
)

func TestARegistrationIsPlacedByItsPodWhereItsShapeMoved(t *testing.T) {
	for _, tc := range []struct {
		id   AnswerID
		body any
		want bool
	}{
		{AnswerRegister, claim.RegisterResponse{}, false},
		{AnswerRegister, claim.RegisterResponse{Replaces: "ses_first"}, true},
		{AnswerRegister, claim.RegisterResponse{Task: &claim.TaskValue{Number: 1}}, true},
		{AnswerRegister, claim.RegisterResponse{Finished: 1}, true},
		{AnswerRegisterController, ControllerRegisterResponse{}, false},
		{AnswerRegisterController, ControllerRegisterResponse{Replaces: "ses_first"}, true},
	} {
		if got := placedByPod(tc.id, tc.body); got != tc.want {
			t.Errorf("placedByPod(%s, %+v) = %t, want %t", tc.id, tc.body, got, tc.want)
		}
	}
}
