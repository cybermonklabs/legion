package daemon

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"strconv"
	"strings"
	"syscall"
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
	probe := NewCredentialProbe()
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

func TestUnansweredSaysTheFailureByItsKindAlone(t *testing.T) {
	t.Parallel()
	const words = "made-up-network-words.example.test"
	for _, tc := range []struct {
		name string
		err  error
	}{
		{"a canceled request", &net.OpError{Op: "read", Net: "tcp", Err: fmt.Errorf("%s: %w", words, context.Canceled)}},
		{"a request past its deadline", fmt.Errorf("%s: %w", words, context.DeadlineExceeded)},
		{"a host name that does not resolve", &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: words}}},
		{"a certificate that does not verify", &tls.CertificateVerificationError{Err: errors.New("certificate is valid for " + words)}},
		{"a refused connection", &net.OpError{Op: "dial", Net: "tcp", Addr: &net.UnixAddr{Name: words, Net: "unix"}, Err: syscall.ECONNREFUSED}},
		{"a dial failure", &net.OpError{Op: "dial", Net: "tcp", Err: errors.New(words)}},
		{"any other failure", errors.New(words)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			if !strings.Contains(tc.err.Error(), words) {
				t.Fatalf("the fixture %q holds no words of the network's", tc.err)
			}
			got := &unanswered{err: tc.err}
			if strings.Contains(got.Error(), words) || !errors.Is(got, tc.err) {
				t.Errorf("unanswered(%q) = %q, want no words of the network's, unwrapping to its error", tc.err, got)
			}
		})
	}
}
