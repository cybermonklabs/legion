package natscallout

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/ciphertoken"
)

type workloadRecord struct {
	introspect func(session string) (oauthwire.Introspection, error)
	admits     func(answer oauthwire.Introspection) (string, error)
	brokerAsks int
}

func (w *workloadRecord) Takes(string) bool { return true }

func (w *workloadRecord) Introspect(_ context.Context, _, session string) (oauthwire.Introspection, error) {
	return w.introspect(session)
}

func (w *workloadRecord) Admits(_ context.Context, answer oauthwire.Introspection) (string, error) {
	return w.admits(answer)
}

func workloadDeps(record *workloadRecord) Deps {
	return Deps{
		Workloads: record,
		Introspect: func(context.Context, string) (oauthwire.Introspection, error) {
			record.brokerAsks++
			return oauthwire.Introspection{}, errors.New("the broker is asked")
		},
		Label: func() (func(kind, id string) string, ReadResult) {
			return func(kind, id string) string { return kind + "=" + id }, ""
		},
	}
}

func TestAWorkloadSessionSignsInFromTheRecordAndCarriesItsAssignmentsLabel(t *testing.T) {
	t.Parallel()
	actor := newSession(t, "ses_actor", 15*time.Minute)
	record := &workloadRecord{
		introspect: func(session string) (oauthwire.Introspection, error) {
			require.Equal(t, actor.id, session)
			return actor.answer, nil
		},
		admits: func(oauthwire.Introspection) (string, error) { return actor.id + "/3", nil },
	}
	req := actor.request(t, "nonce")
	req.User = WorkloadSessionUser + actor.id
	decision, err := Decide(t.Context(), workloadDeps(record), exampleServices, req)
	require.NoError(t, err)
	require.Contains(t, decision.Labels, recordAssignment+"="+actor.id+"/3")
	require.Zero(t, record.brokerAsks)
}

func TestEachRefusalOfAWorkloadSessionHasItsOwnLabel(t *testing.T) {
	t.Parallel()
	actor := newSession(t, "ses_actor", 15*time.Minute)
	other := newSession(t, "ses_other", 15*time.Minute)
	for _, row := range []struct {
		name      string
		signIn    error
		admitted  error
		proofKeys *session
		label     string
	}{
		{"a token that does not verify", ciphertoken.ErrWorkloadToken, nil, actor, labelWorkloadTokenInvalid},
		{"an account no entry lists", ciphertoken.ErrWorkloadAccount, nil, actor, labelWorkloadAccountNotListed},
		{"no session named", ciphertoken.ErrWorkloadSession, nil, actor, labelWorkloadSessionNotNamed},
		{"an issuer whose keys cannot be read", ciphertoken.ErrWorkloadIssuerDown, nil, actor, labelWorkloadIssuerUnread},
		{"no assignment", ciphertoken.ErrAssignmentMissing, nil, actor, labelAssignmentMissing},
		{"another assignment", ciphertoken.ErrAssignmentMismatch, nil, actor, labelAssignmentMismatch},
		{"a move not yet in force", ciphertoken.ErrAssignmentFencing, nil, actor, labelAssignmentFencing},
		{"a record that cannot be read", ciphertoken.ErrAssignmentsUnread, nil, actor, labelAssignmentUnread},
		{"a proof by a key the assignment does not name", nil, nil, other, labelKeyMismatch},
		{"a release recorded since the sign-in began", nil, ciphertoken.ErrAssignmentMissing, actor, labelAssignmentMissing},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			record := &workloadRecord{
				introspect: func(string) (oauthwire.Introspection, error) { return actor.answer, row.signIn },
				admits:     func(oauthwire.Introspection) (string, error) { return actor.id + "/1", row.admitted },
			}
			presenting := *actor
			presenting.key = row.proofKeys.key
			req := presenting.request(t, "nonce")
			req.User = WorkloadSessionUser + actor.id
			_, err := Decide(t.Context(), workloadDeps(record), exampleServices, req)
			var refused *Refusal
			require.True(t, errors.As(err, &refused), "%v", err)
			require.Equal(t, row.label, refused.Label)
			require.Zero(t, record.brokerAsks)
		})
	}
}

func TestABrokerTokensSessionIsHeldToTheRecordAndLabelledWithIt(t *testing.T) {
	t.Parallel()
	pod := newSession(t, "ses_pod", 15*time.Minute)
	for _, row := range []struct {
		name   string
		record string
		err    error
	}{
		{"no row names the session", "ses_pod/0", nil},
		{"a move recorded since the sign-in began", "", ciphertoken.ErrAssignmentMismatch},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			record := &workloadRecord{admits: func(answer oauthwire.Introspection) (string, error) {
				require.Equal(t, pod.id, answer.Session)
				return row.record, row.err
			}}
			deps := workloadDeps(record)
			deps.Introspect = introspector(pod)
			decision, err := Decide(t.Context(), deps, exampleServices, pod.request(t, "nonce"))
			if row.err != nil {
				var refused *Refusal
				require.True(t, errors.As(err, &refused), "%v", err)
				require.Equal(t, labelAssignmentMismatch, refused.Label)
				return
			}
			require.NoError(t, err)
			require.True(t, slices.Contains(decision.Labels, recordAssignment+"="+row.record), "labels %q", decision.Labels)
		})
	}
}
