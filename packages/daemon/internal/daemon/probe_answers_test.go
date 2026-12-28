package daemon

import (
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/fault"
	"github.com/sjawhar/legion/daemon/internal/notify"
)

func TestWithoutAnswersKeepsTheReasonAndDropsTheAnswer(t *testing.T) {
	t.Parallel()
	const echoed = "madeUpEchoedCredential0123"
	for _, tc := range []struct {
		name, kept string
		answer     error
	}{
		{"a listener refusal", "status 403", &notify.RoleLookupRefused{Status: 403, Reason: "listener returned 403 Forbidden: " + echoed}},
		{"a listener outage", "status 503", &notify.RoleLookupOutage{Status: 503, Answer: "503 Service Unavailable: " + echoed}},
		{"an unreadable listener answer", "status 404", &notify.UnreadableRoleLookup{Status: 404, Err: &fault.Error{Err: errors.New("the listener's 404 is unreadable: " + echoed)}}},
		{"a Dispatch refusal", "UNAUTHORIZED", &dispatch.Error{Status: 401, Code: "UNAUTHORIZED", Message: "refused " + echoed}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			for _, err := range []error{
				fmt.Errorf("look up the holder: %w", tc.answer),
				errors.Join(errors.New("the first failure"), fmt.Errorf("the second: %w", tc.answer)),
			} {
				if !strings.Contains(err.Error(), echoed) {
					t.Fatalf("the fixture %q quotes no echoed credential", err)
				}
				got := withoutAnswers(err)
				if strings.Contains(got.Error(), echoed) || !strings.Contains(got.Error(), tc.kept) {
					t.Errorf("withoutAnswers(%q) = %q, want %q and no echoed credential", err, got, tc.kept)
				}
				if !errors.Is(got, tc.answer) {
					t.Errorf("withoutAnswers(%q) does not unwrap to the answer", err)
				}
			}
		})
	}
}

func TestWithoutAnswersLeavesAnErrorThatQuotesNoAnswer(t *testing.T) {
	t.Parallel()
	local := fmt.Errorf("Local identity: %w", errors.New("AGENT_SECRETS_MACHINE_IDENTITY is unset"))
	if got := withoutAnswers(local); got != local {
		t.Errorf("withoutAnswers(%q) = %q, want the same error", local, got)
	}
	if got := withoutAnswers(nil); got != nil {
		t.Errorf("withoutAnswers(nil) = %v, want nil", got)
	}
}
