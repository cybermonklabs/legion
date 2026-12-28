package answerreason

import (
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
)

func TestDecodeSaysTheDecodersFactsAndNotItsMessage(t *testing.T) {
	t.Parallel()
	const words = "made-up-answer-words"
	var into struct {
		Token string `json:"access_token"`
	}
	for _, tc := range []struct {
		name, answer string
		// fact is what Go's decoder found, read from its own error.
		fact func(err error) string
	}{
		{"an answer that is not JSON", `{"access_token": ` + words + `}`, func(err error) string {
			var syntax *json.SyntaxError
			if !errors.As(err, &syntax) {
				t.Fatalf("the fixture's error %v is no syntax error", err)
			}
			return "byte " + strconv.FormatInt(syntax.Offset, 10)
		}},
		{"an answer of another shape", `{"access_token": ["` + words + `"]}`, func(err error) string {
			var kind *json.UnmarshalTypeError
			if !errors.As(err, &kind) {
				t.Fatalf("the fixture's error %v is no type error", err)
			}
			return kind.Type.String()
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			err := json.Unmarshal([]byte(tc.answer), &into)
			fact := tc.fact(err)
			got := Decode(fmt.Errorf("decode the answer: %w", err))
			if !strings.HasSuffix(got, fact) || strings.Contains(got, err.Error()) || strings.Contains(got, words) {
				t.Errorf("Decode(%q) = %q, want it to end in %q and hold neither the decoder's message nor the answer's words", err, got, fact)
			}
		})
	}
	t.Run("an error that is none of the decoder's", func(t *testing.T) {
		t.Parallel()
		err := errors.New("json: invalid number literal, trying to unmarshal \"" + words + "\" into Number")
		if got := Decode(err); strings.Contains(got, words) {
			t.Errorf("Decode(%q) = %q, want no words of the answer", err, got)
		}
	})
}

func TestRequestSaysAFailureByItsKindAlone(t *testing.T) {
	t.Parallel()
	const words = "made-up-network-words.example.test"
	unanswered := func(err error) *Failure { return &Failure{Kind: Unanswered, Err: err} }
	failures := []struct {
		name    string
		failure *Failure
	}{
		{"a redirect to another origin", &Failure{Kind: RedirectedElsewhere}},
		{"a Location that does not parse", &Failure{Kind: LocationUnparsed, Err: errors.New("parse \"http://[" + words + "\"")}},
		{"an answer that could not be read", &Failure{Kind: Unread, Err: errors.New("malformed MIME header line: " + words)}},
		{"a canceled request", unanswered(&net.OpError{Op: "read", Net: "tcp", Err: fmt.Errorf("%s: %w", words, context.Canceled)})},
		{"a request past its deadline", unanswered(fmt.Errorf("%s: %w", words, context.DeadlineExceeded))},
		{"a host name that does not resolve", unanswered(&net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: words}})},
		{"a certificate that does not verify", unanswered(&tls.CertificateVerificationError{Err: errors.New("certificate is valid for " + words)})},
		{"a refused connection", unanswered(&net.OpError{Op: "dial", Net: "tcp", Addr: &net.UnixAddr{Name: words, Net: "unix"}, Err: syscall.ECONNREFUSED})},
		{"a dial failure", unanswered(&net.OpError{Op: "dial", Net: "tcp", Err: errors.New(words)})},
		{"any other failure", unanswered(errors.New(words))},
	}
	said := map[string]string{}
	for _, tc := range failures {
		if tc.failure.Err != nil && !strings.Contains(tc.failure.Err.Error(), words) {
			t.Fatalf("%s: the fixture %q holds no words of the network's", tc.name, tc.failure.Err)
		}
		// A client sees the failure wrapped, as net/http wraps its transport's error.
		wrapped := fmt.Errorf("trade: %w", &url.Error{Op: "Post", URL: "http://broker.example.test/v1/oauth/token", Err: tc.failure})
		reason, ok := Request(wrapped)
		switch {
		case !ok || reason == "":
			t.Errorf("%s: Request(%q) = %q, %v; want a reason", tc.name, wrapped, reason, ok)
		case strings.Contains(reason, words):
			t.Errorf("%s: Request(%q) = %q, want no words of the network's", tc.name, wrapped, reason)
		case tc.failure.Error() != reason:
			t.Errorf("%s: the failure says %q, and Request %q; want the same reason", tc.name, tc.failure.Error(), reason)
		case tc.failure.Err != nil && !errors.Is(tc.failure, tc.failure.Err):
			t.Errorf("%s: the failure does not unwrap to the transport's error", tc.name)
		}
		if other, seen := said[reason]; seen {
			t.Errorf("%s and %s both say %q, want a reason of each kind", other, tc.name, reason)
		}
		said[reason] = tc.name
	}
	if reason, ok := Request(errors.New(words)); ok || reason != "" {
		t.Errorf("Request of an error that holds no Failure = %q, %v; want none", reason, ok)
	}
}
