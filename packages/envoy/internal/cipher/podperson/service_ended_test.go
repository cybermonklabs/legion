package podperson_test

import (
	"context"
	"io"
	"net/http"
	"testing"
	"testing/synctest"
	"time"

	"github.com/stretchr/testify/require"
	"golang.org/x/oauth2"

	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/secrets/secretstest"
	"github.com/sjawhar/envoy/internal/cipher/store/serviceends"
)

// TestAReviewLeavesInTimeOrNotAtAll runs on the bubble's clock. A TokenReview is a write to the cluster, so it
// leaves within five seconds of the start of the judgement; its answer may take longer.
func TestAReviewLeavesInTimeOrNotAtAll(t *testing.T) {
	const cluster = "cluster.test:80"
	for _, row := range []struct {
		name     string
		ended    error
		dials    []time.Duration
		answers  time.Duration
		refusals []time.Duration
		sent     []time.Duration
		served   bool
	}{
		{name: "a_caller_that_has_ended", ended: serviceends.ErrEnded},
		{name: "an_answer_that_takes_eight_seconds", dials: []time.Duration{time.Second}, answers: 8 * time.Second, sent: []time.Duration{time.Second}, served: true},
		{name: "a_connection_that_comes_too_late", dials: []time.Duration{6 * time.Second}},
		{name: "a_second_send_in_time", refusals: []time.Duration{time.Second}, sent: []time.Duration{0, time.Second}, served: true},
		{name: "a_second_send_too_late", refusals: []time.Duration{4500 * time.Millisecond, time.Second}, sent: []time.Duration{0, 4500 * time.Millisecond}},
	} {
		t.Run(row.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				got := secretstest.CountFromNow()
				network := &secretstest.Net{Delays: map[string][]time.Duration{cluster: row.dials}}
				transport := &http.Transport{DialContext: network.Dial}
				if row.refusals == nil {
					defer network.Serve(cluster, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
						_, _ = io.Copy(io.Discard, r.Body)
						got.Note()
						time.Sleep(row.answers)
						_, _ = io.WriteString(w, `{"kind":"TokenReview","status":{"authenticated":false}}`)
					}))()
					defer transport.CloseIdleConnections()
				} else {
					transport.Protocols = new(http.Protocols)
					transport.Protocols.SetUnencryptedHTTP2(true)
					served := network.RefuseStreams(cluster, got, row.refusals)
					defer func() { transport.CloseIdleConnections(); <-served }()
				}
				server := &podperson.APIServer{URL: "http://cluster.test", HTTP: &http.Client{Transport: transport, Timeout: 10 * time.Second},
					Source: oauth2.StaticTokenSource(&oauth2.Token{AccessToken: brokerBearer})}
				ctx := serviceends.WithJudge(t.Context(), func(context.Context) error { return row.ended })
				_, err := server.ReviewToken(ctx, adaToken, []string{"agent-secrets"})
				took := got.Elapsed()
				time.Sleep(time.Minute)
				require.Equal(t, row.sent, got.Taken())
				switch {
				case row.ended != nil:
					require.ErrorIs(t, err, row.ended)
				case row.served && row.refusals == nil:
					require.NoError(t, err)
				case row.served:
					require.NotErrorIs(t, err, context.DeadlineExceeded)
				default:
					require.ErrorIs(t, err, podperson.ErrClusterUnavailable)
					require.LessOrEqual(t, took, 5*time.Second)
				}
			})
		})
	}
}
