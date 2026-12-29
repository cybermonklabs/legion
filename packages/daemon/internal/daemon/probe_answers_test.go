package daemon

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"strconv"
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
		{"an unreadable listener answer", "status 404", &notify.UnreadableRoleLookup{Status: 404, Err: &fault.Error{Err: errors.New("the listener's 404 is unreadable: " + echoed)}, Cause: "its answer is not JSON"}},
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

// quotedAgain prints the error it wraps again as a quoted Go string, as envoy's redact.Error prints
// an OAuth refusal whose words hold a control character.
type quotedAgain struct{ err error }

func (e quotedAgain) Error() string { return "the call failed: " + strconv.Quote(e.err.Error()) }
func (e quotedAgain) Unwrap() error { return e.err }

// readBeneath prints the text of the last error in the chain it wraps, as envoy's redact.Error
// prints the oauth2 error beneath a broker refusal.
type readBeneath struct{ err error }

func (e readBeneath) Error() string {
	last := e.err
	for inner := errors.Unwrap(last); inner != nil; inner = errors.Unwrap(last) {
		last = inner
	}
	return "the call failed: " + last.Error()
}
func (e readBeneath) Unwrap() error { return e.err }

// quotingAnswer quotes the answer it wraps, and says the same failure without it.
type quotingAnswer struct{ answer error }

func (e quotingAnswer) Error() string    { return "the service refused: " + e.answer.Error() }
func (e quotingAnswer) Unquoted() string { return "the service refused (made-up unquoted words)" }
func (e quotingAnswer) Unwrap() error    { return e.answer }

func TestWithoutAnswersPrintsNothingOfAWrapperThatPrintsTheAnswerAgain(t *testing.T) {
	t.Parallel()
	const echoed = "madeUpEchoedCredential4567"
	for _, answer := range []struct {
		name, kept string
		err        error
	}{
		{"a Dispatch refusal whose message holds a newline", "UNAUTHORIZED", &dispatch.Error{Status: 401, Code: "UNAUTHORIZED", Message: "refused\n" + echoed}},
		{"a listener refusal whose reason holds a tab", "status 403", &notify.RoleLookupRefused{Status: 403, Reason: "refused\t" + echoed}},
		{"a quoted answer with the answer beneath it", "made-up unquoted words", quotingAnswer{errors.New("refused " + echoed)}},
	} {
		for _, wrapper := range []struct {
			name string
			own  []string
			wrap func(error) error
		}{
			{"quoted again", []string{"look up the holder"}, func(err error) error { return fmt.Errorf("look up the holder: %w", quotedAgain{err}) }},
			{"read beneath", []string{"look up the holder"}, func(err error) error { return fmt.Errorf("look up the holder: %w", readBeneath{err}) }},
			{"quoted again above words of a wrapper's own", nil, func(err error) error { return quotedAgain{fmt.Errorf("call the service: %w", err)} }},
			{"quoted again beside another failure", []string{"the first failure", "the second"}, func(err error) error {
				return errors.Join(errors.New("the first failure"), fmt.Errorf("the second: %w", quotedAgain{err}))
			}},
		} {
			t.Run(answer.name+" "+wrapper.name, func(t *testing.T) {
				t.Parallel()
				err := wrapper.wrap(answer.err)
				if !strings.Contains(err.Error(), echoed) {
					t.Fatalf("the fixture %q quotes no echoed credential", err)
				}
				got := withoutAnswers(err).Error()
				if strings.Contains(got, echoed) || !strings.Contains(got, answer.kept) {
					t.Errorf("withoutAnswers(%q) = %q, want %q and no echoed credential", err, got, answer.kept)
				}
				for _, own := range wrapper.own {
					if !strings.Contains(got, own) {
						t.Errorf("withoutAnswers(%q) = %q, want the words %q of a wrapper that prints what it wraps as that prints itself", err, got, own)
					}
				}
				if !errors.Is(withoutAnswers(err), answer.err) {
					t.Errorf("withoutAnswers(%q) does not unwrap to the answer", err)
				}
			})
		}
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

func TestCredentialProbePrintedWithholdsEachFormOfAHeldCredential(t *testing.T) {
	t.Parallel()
	const credential = "made-up/held+credential&<0123>"
	var lower, upper, escapedLower, escapedUpper strings.Builder
	for _, b := range []byte(credential) {
		fmt.Fprintf(&lower, "%%%02x", b)
		fmt.Fprintf(&upper, "%%%02X", b)
	}
	for _, r := range credential {
		fmt.Fprintf(&escapedLower, `\u%04x`, r)
		fmt.Fprintf(&escapedUpper, `\u%04X`, r)
	}
	inJSON, err := json.Marshal(credential)
	if err != nil {
		t.Fatal(err)
	}
	forms := map[string]string{
		"as it is": credential, "query-escaped": url.QueryEscape(credential), "path-escaped": url.PathEscape(credential),
		"each byte percent-encoded in lower case": lower.String(), "each byte percent-encoded in upper case": upper.String(),
		"each character \\u-escaped in lower case": escapedLower.String(), "each character \\u-escaped in upper case": escapedUpper.String(),
		"Go-quoted": strconv.Quote(credential), "JSON-quoted": string(inJSON), "Go-quoted percent-encoded": strconv.Quote(upper.String()),
		"Go-quoted \\u-escaped": strconv.Quote(escapedLower.String()),
	}
	probe := NewCredentialProbe(nil)
	probe.sent.add(credential)
	for name, form := range forms {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var out bytes.Buffer
			line := "the service answered " + form + " and stopped\n"
			if _, err := probe.Printed(&out).Write([]byte(line)); err != nil {
				t.Fatal(err)
			}
			if strings.Contains(out.String(), form) || !strings.HasPrefix(out.String(), "the service answered ") || !strings.HasSuffix(out.String(), " and stopped\n") {
				t.Errorf("Printed wrote %q for %q, want the line with the credential withheld", out.String(), line)
			}
		})
	}
	t.Run("a line that holds no credential", func(t *testing.T) {
		t.Parallel()
		var out bytes.Buffer
		const line = "the service answered nothing held\n"
		if _, err := probe.Printed(&out).Write([]byte(line)); err != nil || out.String() != line {
			t.Errorf("Printed wrote %q (%v), want %q as it is", out.String(), err, line)
		}
	})
}
