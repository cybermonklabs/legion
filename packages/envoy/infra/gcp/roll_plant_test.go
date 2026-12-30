//go:build natslive

package gcp_test

import (
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"sync/atomic"
	"testing"
	"time"

	"github.com/stretchr/testify/require"
)

func TestPlantedRollRefusals(t *testing.T) {
	t.Parallel()
	const marker = `{"error":"no read of the cutover marker","reason":"consumer_error"}`
	type answer struct {
		status     int
		retryAfter string
		body       string
	}
	ok := answer{status: http.StatusOK, body: "{}"}
	for name, c := range map[string]struct {
		answers []answer
		sends   int64
		fails   string
		atLeast time.Duration
		atMost  time.Duration
	}{
		"refused once for the marker":        {answers: []answer{{status: 503, body: marker}, ok}, sends: 2, atLeast: time.Second, atMost: 3 * time.Second},
		"refused once with a Retry-After":    {answers: []answer{{status: 503, retryAfter: "1", body: `{"error":"busy"}`}, ok}, sends: 2, atLeast: time.Second, atMost: 3 * time.Second},
		"a 503 that asks for nothing":        {answers: []answer{{status: 503, body: `{"error":"stopped","reason":"other"}`}, ok}, sends: 1, fails: "status 503", atMost: time.Second},
		"a 500":                              {answers: []answer{{status: 500, retryAfter: "1", body: marker}, ok}, sends: 1, fails: "status 500", atMost: time.Second},
		"a 409":                              {answers: []answer{{status: 409, body: marker}, ok}, sends: 1, fails: "status 409", atMost: time.Second},
		"refused for good":                   {answers: []answer{{status: 503, body: marker}}, sends: 10, fails: "the test asks again for at most 10s", atLeast: 8 * time.Second, atMost: 11 * time.Second},
		"refused for good after a first 503": {answers: []answer{{status: 503, body: marker}, {status: 500, body: "{}"}}, sends: 2, fails: "status 500", atLeast: time.Second, atMost: 3 * time.Second},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			var sends atomic.Int64
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				a := c.answers[min(int(sends.Add(1)), len(c.answers))-1]
				if a.retryAfter != "" {
					w.Header().Set("Retry-After", a.retryAfter)
				}
				w.WriteHeader(a.status)
				_, _ = w.Write([]byte(a.body))
			}))
			defer server.Close()
			at, err := url.Parse(server.URL)
			require.NoError(t, err)
			port, err := strconv.Atoi(at.Port())
			require.NoError(t, err)
			began := time.Now()
			err = resumeRollSession(t, port, &rollSession{id: "ses_plant"}, nil, "")
			took := time.Since(began)
			t.Logf("PLANT %s: %d sends in %s: %v", name, sends.Load(), took, err)
			if c.fails == "" {
				require.NoError(t, err)
			} else {
				require.ErrorContains(t, err, c.fails)
			}
			require.InDelta(t, c.sends, sends.Load(), 1)
			if c.sends < 5 {
				require.Equal(t, c.sends, sends.Load())
			}
			require.GreaterOrEqual(t, took, c.atLeast)
			require.LessOrEqual(t, took, c.atMost)
		})
	}
}
