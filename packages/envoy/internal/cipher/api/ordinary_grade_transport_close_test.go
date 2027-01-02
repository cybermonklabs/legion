package api

import (
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/ordinarygrade"
	"github.com/cybermonklabs/legion/packages/envoy/roundtrip"
)

// A GitHub answer whose close fails is unknown evidence that names the close and the class of its
// failure, the class it had before the read's context ended, never the failure's text. A read of
// the answer that failed first keeps its own cause when the close after it fails too.
func TestOrdinaryGradeTransportNamesTheFirstFailureOfAnAnswerAndItsClose(t *testing.T) {
	t.Parallel()
	const secret = "synthetic-close-secret-2a61"
	closeFailure := &net.OpError{Op: "close", Net: "tcp", Err: errors.New(secret + " " + transportToken)}
	step := "ordinary grade forward evidence unknown: read GitHub's /repos/example/grades/activity"
	for _, tc := range []struct {
		name string
		// read is the answer body's read failure, or nil for a whole body.
		read error
		want string
	}{
		{name: "a whole answer whose close fails", want: step + ": close the answer: could not be reached"},
		{name: "an answer cut short whose close fails too", read: fmt.Errorf("%s: %w", secret, io.ErrUnexpectedEOF),
			want: step + ": read the answer: ended its answer early"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			f := newOrdinaryGradeTransportFixture(t)
			budget := &ordinaryGradeTestBudget{t: t, deadlines: []time.Time{time.Now().Add(time.Minute)}}
			body := &ordinaryGradeTestBody{Reader: strings.NewReader(f.activity), closeErr: closeFailure}
			if tc.read != nil {
				body.Reader = ordinaryGradeTestReader(func([]byte) (int, error) { return 0, tc.read })
			}
			roundTrip := roundtrip.Func(func(*http.Request) (*http.Response, error) {
				return &http.Response{StatusCode: http.StatusOK, Header: ordinaryGradeTestRate("6000"), Body: body}, nil
			})
			_, _, err := forwardOrdinaryGradeWithTransport(t.Context(), budget, transportInstallationID, transportToken, f.forward, f.permit(transportActivity), roundTrip)
			if !errors.Is(err, ordinarygrade.ErrForwardUnknown) || !body.closed || len(budget.finishes) != 1 {
				t.Fatalf("answer = %v, closed %t, settlements %d; want unknown evidence, the answer closed and its lease settled once",
					err, body.closed, len(budget.finishes))
			}
			got := err.Error()
			if strings.Contains(got, secret) || strings.Contains(got, transportToken) {
				t.Fatalf("failure %q carries the failure's text", got)
			}
			if got != tc.want {
				t.Fatalf("failure = %q; want %q", got, tc.want)
			}
		})
	}
}
