package main

import (
	"errors"
	"io"
	"net/http"
	"strings"
	"testing"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

// ordinaryGradeGETMarker stands for what a failed GitHub read can carry: a host, a signed query, a
// token and an answer's body text.
const ordinaryGradeGETMarker = "https://fixture.invalid/result?sig=synthetic-signature synthetic-token synthetic-response-body"

type ordinaryGradeGETFailingBody struct{}

func (ordinaryGradeGETFailingBody) Read([]byte) (int, error) {
	return 0, errors.New("fixture: read " + ordinaryGradeGETMarker)
}

func (ordinaryGradeGETFailingBody) Close() error { return nil }

// An admission's GitHub read that fails is unknown evidence whose cause names the path it read and
// the class of the failure: the class of a transport failure or of a failed read of the answer
// (secrets.TransportFailure), or GitHub's status. It never carries the error's text or the body of
// GitHub's answer, which can hold a host, a signed query or a token.
func TestOrdinaryGradeGETNamesTheClassOfAFailureAndNotItsText(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name      string
		answer    func(*http.Request) (*http.Response, error)
		wantCause string
	}{
		{
			name: "the transport fails",
			answer: func(*http.Request) (*http.Response, error) {
				return nil, errors.New("fixture: dial " + ordinaryGradeGETMarker)
			},
			wantCause: "read GitHub's /repos/example/grades/activity: gave no usable HTTP answer",
		},
		{
			name: "the answer's body fails",
			answer: func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: ordinaryGradeGETFailingBody{}}, nil
			},
			wantCause: "read GitHub's /repos/example/grades/activity: read the answer: gave no usable HTTP answer",
		},
		{
			name: "GitHub answers 502 with a body",
			answer: func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusBadGateway, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(ordinaryGradeGETMarker))}, nil
			},
			wantCause: "read GitHub's /repos/example/grades/activity: GitHub answered 502",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			client := &http.Client{Transport: roundtrip.Func(tc.answer)}
			_, err := ordinaryGradeGET(t.Context(), client, "https://api.github.com/repos/example/grades/activity?ref=refs/heads/run-1", "fixture-app-token", 1<<10)
			if !errors.Is(err, ordinarygrade.ErrForwardUnknown) {
				t.Fatalf("the read = %v, want unknown evidence", err)
			}
			cause := err.Error()
			if !strings.HasSuffix(cause, tc.wantCause) {
				t.Errorf("the cause = %q, want it to end %q", cause, tc.wantCause)
			}
			for _, marker := range []string{"fixture:", "fixture.invalid", "sig=", "synthetic-token", "synthetic-response-body", "fixture-app-token"} {
				if strings.Contains(cause, marker) {
					t.Errorf("the cause carries %q: %s", marker, cause)
				}
			}
		})
	}
}
