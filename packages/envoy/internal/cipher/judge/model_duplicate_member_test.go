package judge

import "testing"

// TestAReplyThatNamesAMemberTwiceIsNoVerdict: a reply that names a member twice says two things
// at once, such as a deny and then a grant, or a reserved purpose and then ordinary. It is no
// explicit grant and no explicit refusal: it is invalid output, so the key gets no verdict,
// nothing is granted or finally refused, and the key goes to its person.
func TestAReplyThatNamesAMemberTwiceIsNoVerdict(t *testing.T) {
	for _, c := range []struct{ name, reply string }{
		{"a deny then a grant", `{"reason":"the reason does not meet the guidance","verdict":"deny","purpose":"ordinary","verdict":"grant"}`},
		{"a reserved purpose then ordinary", `{"reason":"the stated use is to approve a seed run","verdict":"grant","purpose":"seed-approval","purpose":"ordinary"}`},
	} {
		t.Run(c.name, func(t *testing.T) {
			dispatch, model, machine := newDispatch(t, "doing", testSpec), newModel(t, c.reply), newRequests()
			New(t.Context(), testOptions(t, dispatch, model, machine)).run(t.Context(), pending())
			if model.asked() != 1 {
				t.Fatalf("model calls = %d; want the key's one call", model.asked())
			}
			k := savedKey(t, machine, testSecret)
			if machine.state != "pending" || k.Result != "pending" || k.Controller != "person" {
				t.Fatalf("a reply naming a member twice decided the key: request %s, key %+v; want no verdict, the key handed to its person", machine.state, k)
			}
			if got := machine.received[testSecret]; got.Error == "" {
				t.Errorf("the key's result carries no error: %+v; want the invalid reply recorded as no verdict", got)
			}
		})
	}
}
