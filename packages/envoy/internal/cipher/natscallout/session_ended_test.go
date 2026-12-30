//go:build unix

package natscallout

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/metrics"
)

func TestASessionWhosePodOrAccountHasEndedIsRefused(t *testing.T) {
	t.Parallel()
	const pod, account, issued = "0f7c1c0e-1111-4222-8333-444455556666", "vm@example-project.iam.gserviceaccount.com", 1_700_000_000
	ofPod, ofAccount := oauthwire.TokenRecords{Pod: pod}, oauthwire.TokenRecords{Account: account, Issued: issued}
	unread := errors.New("the login's database gives no answer")
	for _, row := range []struct {
		name    string
		records oauthwire.TokenRecords
		ended   bool
		err     error
		refused string
		counted map[string]string
	}{
		{"a_pod_that_stands", ofPod, false, nil, "", map[string]string{"end ok": "1"}},
		{"an_ended_pod", ofPod, true, nil, "service_ended", map[string]string{"end ok": "1"}},
		{"an_account_that_stands", ofAccount, false, nil, "", map[string]string{"end ok": "1"}},
		{"an_ended_account", ofAccount, true, nil, "service_ended", map[string]string{"end ok": "1"}},
		{"a_pod_while_nothing_answers", ofPod, false, unread, "login_database_unread", map[string]string{"end no_answer": "1"}},
		{"an_account_while_nothing_answers", ofAccount, false, unread, "login_database_unread", map[string]string{"end no_answer": "1"}},
		{"an_authority_of_its_own", oauthwire.TokenRecords{Credential: "a-sign-in"}, true, unread, "", map[string]string{}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			s := signInOf(t, "ses_a", func(answer *oauthwire.Introspection) { answer.Records = row.records })
			registry := metrics.New()
			deps := Deps{
				Introspect: introspector(s), Metrics: NewMetrics(registry),
				Ended: func(ctx context.Context, askedPod, askedAccount string, askedIssued time.Time) (bool, error) {
					until, bounded := ctx.Deadline()
					if !bounded || time.Until(until) > 200*time.Millisecond {
						t.Errorf("the read of the ends may last until %s (it ends: %t), want 200 ms at most", until, bounded)
					}
					if askedPod != row.records.Pod || askedAccount != row.records.Account || askedIssued.Unix() != row.records.Issued {
						t.Errorf("asked for the pod %q and the account %q at %s, want the token's own", askedPod, askedAccount, askedIssued)
					}
					return row.ended, row.err
				},
			}
			_, err := Decide(t.Context(), deps, nil, s.request(t, "nonce"))
			if row.refused == "" {
				require.NoError(t, err)
			} else {
				var refused *Refusal
				require.ErrorAs(t, err, &refused)
				require.Equal(t, row.refused, refused.Label)
				require.ErrorIs(t, refused.Cause, row.err)
			}
			require.Equal(t, row.counted, countedReads(t, registry))
		})
	}
}

func TestNobodyWithoutTheTokensKeyLearnsThatItsPodHasEnded(t *testing.T) {
	t.Parallel()
	s := signInOf(t, "ses_a", func(answer *oauthwire.Introspection) { answer.Records.Pod = "example-pod" })
	thief := newSession(t, "ses_a", 15*time.Minute)
	thief.token = s.token
	deps := Deps{Introspect: introspector(s), Ended: func(context.Context, string, string, time.Time) (bool, error) {
		t.Error("the ends are read for a caller that did not prove the token's key")
		return true, nil
	}}
	_, err := Decide(t.Context(), deps, nil, thief.request(t, "nonce"))
	var refused *Refusal
	require.ErrorAs(t, err, &refused)
	require.Equal(t, labelKeyMismatch, refused.Label)
}
