package notify

import (
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/listenerwire/native"
)

func sharedSendAnswers(t *testing.T) map[string]native.RoleSendAnswer {
	t.Helper()
	raw, err := os.ReadFile("../../../contracts/fixtures/envoy-native/role-service.json")
	if err != nil {
		t.Fatal(err)
	}
	var shared struct {
		Accepted []struct {
			Name, Codec string
			Body        json.RawMessage
		}
	}
	if err := json.Unmarshal(raw, &shared); err != nil {
		t.Fatal(err)
	}
	answers := map[string]native.RoleSendAnswer{}
	for _, example := range shared.Accepted {
		if example.Codec != "send_answer" {
			continue
		}
		if answers[example.Name], err = native.DecodeRoleSendAnswer(example.Body); err != nil {
			t.Fatalf("read the shared answer %q: %v", example.Name, err)
		}
	}
	return answers
}

func TestEachAnswerOfTheRoleServiceHasTheOutcomeOfItsTwin(t *testing.T) {
	const topic = RoleTopicPrefix + "legion-demo-demo-1-tester"
	type outcome struct {
		want    Published
		is      error
		as      func(error) bool
		refused bool
		after   time.Duration
	}
	ended := func(reason string) outcome {
		return outcome{as: func(err error) bool {
			ended := (*EndedError)(nil)
			return errors.As(err, &ended) && ended.Reason == reason
		}}
	}
	waits := outcome{refused: true}
	outcomes := map[string]outcome{
		"delivered to a holder with every member":                       {want: Published{Holder: "ses_b", Epoch: 9}},
		"delivered to a holder with its session alone":                  {want: Published{Holder: "ses_b"}},
		"delivered to a holder that the listener hides from the caller": {},
		"stored":                      {want: Published{Kept: true}},
		"refused for a lapsed holder": {is: ErrHolderUnresponsive, refused: true},
		"refused for a stopped session with its holder":      waits,
		"refused as session_stopped":                         waits,
		"refused as unclaimed":                               {is: ErrNoHolder, refused: true},
		"refused as sender_mismatch":                         waits,
		"refused as forbidden_caller":                        {as: setupFault(FaultCaller, "ENVOY_ROLE_TRUSTED_SCOPES"), refused: true},
		"refused as topic_not_in_project":                    {as: releasesFault(FaultProject), refused: true},
		"refused as forbidden_mode":                          {is: ErrRefusedByHolder{}, refused: true},
		"refused as no_source_session":                       waits,
		"refused as key_taken":                               waits,
		"refused as too_large":                               {is: ErrMessageRefused{Status: 413, Message: "too_large"}, refused: true},
		"refused for a reason that this build does not know": waits,
		"unavailable":                                        {after: time.Second},
		"unavailable to a sender past its rate":              {after: 37 * time.Millisecond},
		"unavailable while the message may be stored":        {after: time.Second},
		"ended as expired":                                   ended("expired"),
		"ended as recipient_refused":                         ended("recipient_refused"),
		"ended for a reason that this build does not know":   ended("future_end"),
	}
	answers := sharedSendAnswers(t)
	for name := range answers {
		if _, read := outcomes[name]; !read {
			t.Errorf("the contract's shared answer %q has no outcome here", name)
		}
	}
	gone := answers["refused for a lapsed holder"]
	gone.Holder = &native.RoleSendHolder{Session: "ses_b", HolderState: string(native.HolderGone), HolderEpoch: 8}
	answers["refused, its holder gone"], outcomes["refused, its holder gone"] = gone, outcome{want: Published{Epoch: 8}, is: ErrNoHolder, refused: true}

	for name, tc := range outcomes {
		t.Run(name, func(t *testing.T) {
			answer, shared := answers[name]
			if !shared {
				t.Fatalf("the contract has no shared answer %q", name)
			}
			got, err := sendOutcome(topic, answer)
			if got != tc.want {
				t.Errorf("the answer reads as %+v, want %+v", got, tc.want)
			}
			taken := answer.Outcome == native.RoleSendOutcomeDelivered || answer.Outcome == native.RoleSendOutcomeStored
			if (err == nil) != taken {
				t.Fatalf("the answer's error is %v, want one: %t", err, !taken)
			}
			if err == nil {
				return
			}
			var asked time.Duration
			if undecided := (*UndecidedError)(nil); errors.As(err, &undecided) {
				asked = time.Duration(undecided.AfterMS) * time.Millisecond
			}
			if errors.Is(err, ErrPublishRefused) != tc.refused || asked != tc.after {
				t.Errorf("%v is a refusal: %t, with a wait of %s; want %t and %s", err, errors.Is(err, ErrPublishRefused), asked, tc.refused, tc.after)
			}
			for _, twin := range []error{ErrNoHolder, ErrHolderUnresponsive, ErrRefusedByHolder{}, ErrMessageRefused{Status: 413, Message: "too_large"}, ErrPublishDenied{}} {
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
		return errors.As(err, &setup) && strings.Contains(setup.Fault, fault) && strings.Contains(err.Error(), names) && (fault == "" || setup.Role == "legion-demo-demo-1-tester")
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
		err := sendError(RoleTopicPrefix+"legion-demo-demo-1-tester", tc.code, "no")
		if errors.Is(err, ErrPublishRefused) != tc.refused || setupFault(FaultRequest, "do not fit")(err) != tc.setup {
			t.Errorf("the error %d is a refusal: %t, a setup fault: %t (%v); want %t and %t", tc.code,
				errors.Is(err, ErrPublishRefused), setupFault(FaultRequest, "")(err), err, tc.refused, tc.setup)
		}
		if undecided := errors.As(err, new(*UndecidedError)); undecided == tc.refused {
			t.Errorf("the error %d says nothing about the send: %t, want %t", tc.code, undecided, !tc.refused)
		}
	}
}
