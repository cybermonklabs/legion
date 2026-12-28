package api

import (
	"testing"

	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// TestAHandoverNamesAHiddenHolderByOneWordInBothPlaces: the new holder's plugin compares the replaced session with the
// session of the attempt that it answers, and must find another holder's attempt unlike it.
func TestAHandoverNamesAHiddenHolderByOneWordInBothPlaces(t *testing.T) {
	t.Parallel()
	attempts := []model.CommentDelivery{{Attempt: 1}, {Attempt: 2}, {Attempt: 3, SessionID: new("ses_seen")}}
	if replaced := replacedHolder(&attempts[1]); replaced == "" || attempts[1].SessionID == nil || *attempts[1].SessionID != replaced {
		t.Errorf("a hidden holder: replaced %q beside the attempt %+v, want one word in both", replaced, attempts[1])
	}
	if attempts[0].SessionID != nil {
		t.Errorf("the attempt of the holder before that one names %q, want none", *attempts[0].SessionID)
	}
	if replaced := replacedHolder(&attempts[2]); replaced != "ses_seen" || *attempts[2].SessionID != "ses_seen" {
		t.Errorf("a holder whom the caller sees: replaced %q beside the attempt %+v, want its id in both", replaced, attempts[2])
	}
}
