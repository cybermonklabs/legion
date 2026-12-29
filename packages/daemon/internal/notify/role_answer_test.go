package notify

import (
	"errors"
	"strings"
	"testing"
	"time"
)

func TestEachAnswerOfTheRoleServiceHasTheOutcomeOfItsListenerTwin(t *testing.T) {
	const topic = RoleTopicPrefix + "legion-demo-tester"
	refused := func(reason string) RoleAnswer { return RoleAnswer{Outcome: "refused", Reason: reason} }
	lapsed := func(state string) RoleAnswer {
		return RoleAnswer{Outcome: "refused", Reason: "holder_lapsed", Holder: "ses_a", HolderState: state, Epoch: 8}
	}
	for _, tc := range []struct {
		name    string
		answer  RoleAnswer
		want    Published
		is      error
		as      func(error) bool
		refused bool
		after   time.Duration
	}{
		{name: "delivered", answer: RoleAnswer{Outcome: "delivered", Holder: "ses_a", HolderState: "live", Epoch: 7}, want: Published{Holder: "ses_a", Epoch: 7}},
		{name: "delivered to a holder it does not show", answer: RoleAnswer{Outcome: "delivered"}, want: Published{}},
		{name: "stored", answer: RoleAnswer{Outcome: "stored"}, want: Published{Kept: true}},
		{name: "unclaimed", answer: refused("unclaimed"), is: ErrNoHolder, refused: true},
		{name: "a gone holder", answer: lapsed("gone"), want: Published{Epoch: 8}, is: ErrNoHolder, refused: true},
		{name: "a lapsed holder with no state", answer: lapsed(""), want: Published{Epoch: 8}, is: ErrNoHolder, refused: true},
		{name: "an unresponsive holder", answer: lapsed("unresponsive"), want: Published{Epoch: 8}, is: ErrHolderUnresponsive, refused: true},
		{name: "a holder whose session is stopped", answer: RoleAnswer{Outcome: "refused", Reason: "session_stopped", Holder: "ses_a", Epoch: 8}, want: Published{Epoch: 8}, refused: true},
		{name: "forbidden_mode", answer: RoleAnswer{Outcome: "refused", Reason: "forbidden_mode", Holder: "ses_a"}, is: ErrRefusedByHolder{Holder: "ses_a"}, refused: true},
		{name: "too_large", answer: refused("too_large"), is: ErrMessageRefused{Status: 413, Message: "too_large"}, refused: true},
		{name: "forbidden_caller", answer: refused("forbidden_caller"), as: setupFault(FaultCaller, "ENVOY_ROLE_TRUSTED_SCOPES"), refused: true},
		{name: "topic_not_in_project", answer: refused("topic_not_in_project"), as: releasesFault(FaultProject), refused: true},
		{name: "key_taken", answer: refused("key_taken"), refused: true},
		{name: "a reason of a later release", answer: refused("moved_on"), refused: true},
		{name: "unavailable", answer: RoleAnswer{Outcome: "unavailable", RetryAfter: time.Second}, after: time.Second},
		{name: "a rate limit", answer: RoleAnswer{Outcome: "unavailable", Reason: "sender_rate_limited", RetryAfter: time.Minute}, after: time.Minute},
		{name: "ended", answer: RoleAnswer{Outcome: "ended", Reason: "expired"}, as: func(err error) bool {
			ended := (*EndedError)(nil)
			return errors.As(err, &ended) && ended.Reason == "expired"
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := tc.answer.Published(topic)
			if got != tc.want {
				t.Errorf("the answer reads as %+v, want %+v", got, tc.want)
			}
			delivered := tc.answer.Outcome == "delivered" || tc.answer.Outcome == "stored"
			if (err == nil) != delivered {
				t.Fatalf("the answer's error is %v, want one: %t", err, !delivered)
			}
			if err == nil {
				return
			}
			var asked time.Duration
			if undecided := (*UndecidedError)(nil); errors.As(err, &undecided) {
				asked = undecided.After
			}
			if errors.Is(err, ErrPublishRefused) != tc.refused || asked != tc.after {
				t.Errorf("%v is a refusal: %t, with a wait of %s; want %t and %s", err, errors.Is(err, ErrPublishRefused), asked, tc.refused, tc.after)
			}
			for _, twin := range []error{ErrNoHolder, ErrHolderUnresponsive, ErrRefusedByHolder{Holder: "ses_a"}, ErrMessageRefused{Status: 413, Message: "too_large"}, ErrPublishDenied{}} {
				if want := twin == tc.is; errors.Is(err, twin) != want {
					t.Errorf("errors.Is(%v, %v) = %t, want %t", err, twin, !want, want)
				}
			}
			if tc.as != nil && !tc.as(err) || tc.as == nil && setupFault("", "")(err) {
				t.Errorf("%v has another type than the answer's own", err)
			}
			if !strings.Contains(err.Error(), string(RoleService)) {
				t.Errorf("%v does not name the side that answered", err)
			}
		})
	}
}

func setupFault(fault, names string) func(error) bool {
	return func(err error) bool {
		setup := (*SetupError)(nil)
		return errors.As(err, &setup) && strings.Contains(setup.Fault, fault) && strings.Contains(err.Error(), names)
	}
}

func releasesFault(fault string) func(error) bool {
	return func(err error) bool {
		return setupFault(fault, "do not fit")(err) && !strings.Contains(err.Error(), "ENVOY_ROLE_TRUSTED_SCOPES")
	}
}

func TestAnErrorOfTheRoleServiceTakesANewKeyWhereTheMessageIsAtFault(t *testing.T) {
	for _, tc := range []struct {
		code           int
		refused, setup bool
	}{{400, true, true}, {403, true, false}, {409, true, false}, {500, false, false}, {503, false, false}} {
		err := RoleServiceError(RoleTopicPrefix+"legion-demo-tester", tc.code, "no")
		if errors.Is(err, ErrPublishRefused) != tc.refused || setupFault(FaultRequest, "do not fit")(err) != tc.setup {
			t.Errorf("the error %d is a refusal: %t, a setup fault: %t (%v); want %t and %t", tc.code,
				errors.Is(err, ErrPublishRefused), setupFault(FaultRequest, "")(err), err, tc.refused, tc.setup)
		}
	}
}
