package ciphertoken

import (
	"context"
	"crypto/sha256"
	"errors"
	"net/http"
	"time"
)

// WorkloadSessionHeader names the session that a workload token signs in as, beside the token
// under the DPoP scheme (internal/workloadsession). The token names its workload and no session, so
// the caller names the session, and the key of the session's assignment is what proves it.
const WorkloadSessionHeader = "Workload-Session"

// The refusals of a workload token's request. Each is narrower than one of the broker's, so a
// holder that tells only the broker's apart answers it as that one: a token that does not verify
// as a token that is not live, a session it cannot sign in as as a token of no session, and a
// record that cannot be read, or a move that is not yet in force, as a broker that cannot be
// reached, which the caller tries again: so is an issuer whose keys cannot be read.
var (
	ErrWorkloadToken      error = &narrowerError{"brokertoken: the workload token does not verify against a listed issuer at this service's audience", ErrNotActive}
	ErrWorkloadAccount    error = &narrowerError{"brokertoken: no entry of the workload accounts lists the token's account", ErrNotASession}
	ErrWorkloadSession    error = &narrowerError{"brokertoken: the request names no session for the workload token (" + WorkloadSessionHeader + ")", ErrNotASession}
	ErrAssignmentMissing  error = &narrowerError{"brokertoken: the session has no assignment that stands", ErrNotASession}
	ErrAssignmentMismatch error = &narrowerError{"brokertoken: the session's assignment names another runtime, issuer, account, workload or principal", ErrNotASession}
	ErrAssignmentFencing  error = &narrowerError{"brokertoken: the session's move is recorded, and the old session's refusal is not yet in force", ErrBrokerUnreachable}
	ErrAssignmentsUnread  error = &narrowerError{"brokertoken: the record of the sessions' assignments could not be read", ErrBrokerUnreachable}
	ErrWorkloadIssuerDown error = &narrowerError{"brokertoken: the workload token's issuer could not be read for its keys", ErrBrokerUnreachable}
)

// Sessions is a service's own record of where each session runs (internal/workloadsession). It
// answers the request of a workload token in place of the broker, so such a token never reaches
// the broker, and it holds every answer, the broker's included, to that record on each request.
type Sessions interface {
	// Takes reports whether token is a token of one of the service's listed workload issuers, by
	// its unverified iss.
	Takes(token string) bool
	// Introspect answers the sign-in of token as session as the broker's introspection answers a
	// broker token: a live answer whose Thumbprint is the key the session's assignment names, or
	// one of the workload refusals above.
	Introspect(ctx context.Context, token, session string) (Introspection, error)
	// Admits holds answer to the record of its session as it stands now, and answers the record
	// that names the assignment it was admitted under. A broker token's session that no
	// assignment names is admitted as it always was.
	Admits(ctx context.Context, answer Introspection) (string, error)
}

// takesWorkload reports whether token is a workload token this verifier answers from its own
// record rather than the broker's.
func (v *Verifier) takesWorkload(token string) bool {
	return v.sessions != nil && v.sessions.Takes(token)
}

// answerKey is the key of token's answer in the cache and of its flight: the token alone for a
// broker token, and the token with the session r names for a workload token, since two sessions of
// one workload present one token.
func (v *Verifier) answerKey(r *http.Request, token string) [sha256.Size]byte {
	if v.takesWorkload(token) {
		return sha256.Sum256([]byte(token + "\x00" + r.Header.Get(WorkloadSessionHeader)))
	}
	return sha256.Sum256([]byte(token))
}

// answer is the answer about token for r, with the elapsed reading taken as it was asked for: the
// service's own record's for a workload token (Sessions.Introspect), and the broker's for every
// other (introspect), which serves tells that this holder is about to serve the token's session.
// The broker never hears of a workload token, so serves says nothing about one.
func (v *Verifier) answer(ctx context.Context, r *http.Request, token string, serves bool) (Introspection, time.Duration, error) {
	if !v.takesWorkload(token) {
		return v.introspect(ctx, token, serves)
	}
	if v.arm != nil {
		var cancel context.CancelFunc
		ctx, cancel = v.arm(ctx, introspectTimeout)
		defer cancel()
	} else {
		var cancel context.CancelFunc
		ctx, cancel = context.WithTimeout(ctx, introspectTimeout)
		defer cancel()
	}
	sent := v.elapsed()
	answer, err := v.sessions.Introspect(ctx, token, r.Header.Get(WorkloadSessionHeader))
	if err != nil {
		return Introspection{}, 0, err
	}
	return answer, sent, nil
}

// admits holds a live answer to the service's record of its session, on every request, whether
// the answer is kept or fresh (Sessions.Admits).
func (v *Verifier) admits(ctx context.Context, answer Introspection) error {
	if v.sessions == nil {
		return nil
	}
	_, err := v.sessions.Admits(ctx, answer)
	return err
}

// IsWorkloadRefusal reports whether err is one of the refusals of a workload token's request.
func IsWorkloadRefusal(err error) bool {
	for _, refusal := range []error{ErrWorkloadToken, ErrWorkloadAccount, ErrWorkloadSession, ErrAssignmentMissing, ErrAssignmentMismatch, ErrAssignmentFencing, ErrAssignmentsUnread, ErrWorkloadIssuerDown} {
		if errors.Is(err, refusal) {
			return true
		}
	}
	return false
}
