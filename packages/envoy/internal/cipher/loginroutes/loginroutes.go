// Package loginroutes is what the routes for a session's mail path and for the end of a pod or an account say and
// take, in one form for each program that answers them. TokenFault and EntryNames also judge the callers of the
// writer hold's routes, and TokenFault the readers of its row.
package loginroutes

import (
	"context"
	"errors"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/ciphertoken"
	"github.com/sjawhar/envoy/internal/oidc"
)

const longestToken = machine.MaxTokenLoginLifetime + ciphertoken.ProofClockSkew

// TokenFault is why the age of a caller's verified platform token refuses it at now, and nil where it does not.
// Such a token may live as long as a token login from its issue, beside the proof clock skew, which is the bound
// of every service's token at the hub (longestServiceToken in internal/cipher/natscallout). The operator's
// commands mint ten minutes.
func TokenFault(verified identity.Caller, now time.Time) error {
	switch {
	case verified.IssuedAt.IsZero() || verified.Expiry.Sub(verified.IssuedAt) > longestToken:
		return errors.New("the caller's token names no issue time or lives longer than an hour from it")
	case !verified.Expiry.After(now):
		return errors.New("the caller's token has expired")
	}
	return nil
}

// EntryNames says whether an entry of BROKER_NATS_SERVICES, with its account and the names of the issuers that it
// takes a token from, names the caller. An entry without an account names nobody.
func EntryNames(account identity.Account, issuers []string, verified identity.Caller) bool {
	return account.Address != "" && verified.Account == account && oidc.NamesIssuer(issuers, verified.Issuer)
}

// SessionPathStore is the store of each session's mail path as the routes ask it, sessionpath.Store
// in a deployment.
type SessionPathStore interface {
	Change(ctx context.Context, rules sessionpath.Rules, r sessionpath.ChangeRequest) (sessionpath.Changed, *sessionpath.ChangeRefused, error)
	Read(ctx context.Context, session string) (sessionpath.State, error)
	ChangedSince(ctx context.Context, since time.Time, after string, limit int) (page []sessionpath.SessionChange, next string, err error)
}

// SessionMover is a session-move entry of BROKER_NATS_SERVICES: the account of the tool that moves
// sessions, and the names of the issuers its token is taken from.
type SessionMover struct {
	Account identity.Account
	Issuers []string
}

// PathChange is one change of a session's path.
type PathChange struct {
	// The change's number among the session's changes, from 1.
	Place int64 `json:"place"`
	// The random id of the path that this change stored, 64 lower-case hex characters.
	Link string `json:"link"`
	// When the change was made by the database's clock, RFC 3339 in UTC.
	At string `json:"at"`
	// The id of the move that asked for it.
	Transfer string `json:"transfer"`
	// The path before the change: legacy or native, or unknown for a stored word that this release does
	// not know.
	From string `json:"from"`
	// The path that the change stored: legacy or native, or unknown as from is.
	To string `json:"to"`
}

// PathAnswer is PUT /v1/nats/sessions/{session}/path's answer.
type PathAnswer struct {
	// The session's path now: legacy, native, or none if its stored path has lapsed. Where it is not
	// the change's to, the change no longer counts.
	Path string `json:"path"`
	// The path's new link, 64 lower-case hex characters, where the request asked for one; absent for
	// every other request. A repeated request is answered with its change's own link alone, since a
	// caller that was given up must not learn the present one.
	Link string `json:"link,omitempty"`
	// The change that the request made or repeats; absent for a request without a transfer.
	Change *PathChange `json:"change,omitempty"`
	// From when on no login that was judged by the change's from can still live, RFC 3339 in UTC, by
	// the database's clock. A caller does not compare it with its own clock: it sends the same request
	// again until from_path_ended is true.
	FromPathEnds string `json:"from_path_ends,omitempty"`
	// Whether that time is over, or, where the broker cuts connections, whether those logins are gone.
	FromPathEnded *bool `json:"from_path_ended,omitempty"`
}

// PathRefusal is a refusal of a session path's routes, with the session's state where the store
// read it.
type PathRefusal struct {
	// The refusal's code: invalid, not_operator, service_ended, no_path, other_path, change_open,
	// transfer_used, program_too_old, not_offered, try_again or issuer_unavailable.
	Error string `json:"error"`
	// What was refused.
	Message string `json:"message"`
	// The session's path now: legacy, native, none, or unknown for a stored word that this release does
	// not know.
	Path string `json:"path,omitempty"`
	// The session's newest change; absent where it has none.
	Change *PathChange `json:"change,omitempty"`
	// From when on no login that was judged by the change's from can still live, RFC 3339 in UTC.
	FromPathEnds string `json:"from_path_ends,omitempty"`
	// Whether that time is over by the database's clock, or, where the broker cuts connections, whether
	// those logins are gone.
	FromPathEnded *bool `json:"from_path_ended,omitempty"`
}

// RecordedPathChange is one change that GET /v1/nats/sessions/{session}/path lists.
type RecordedPathChange struct {
	PathChange
	// From when on no login that was judged by from can still live, RFC 3339 in UTC.
	FromPathEnds string `json:"from_path_ends"`
	// Whether that time is over by the database's clock, or, where the broker cuts connections, whether
	// those logins are gone.
	FromPathEnded bool `json:"from_path_ended"`
}

// PathState is GET /v1/nats/sessions/{session}/path's answer.
type PathState struct {
	// The session's stored path: legacy, native, none without one, or unknown for a word that this
	// release does not know. A caller waits with such a session, as after a 503.
	Path string `json:"path"`
	// The random id of the stored path, 64 lower-case hex characters, which a request to move the
	// session names in after; absent where no path is stored.
	Link string `json:"link,omitempty"`
	// The paths that the session's program said it can run, and both for an actor, whose program counts
	// as able; null where a program has not said so.
	ProgramPaths []string `json:"program_paths"`
	// Whether the stack offers native to this session. Where it does not, a move there is refused.
	Offered bool `json:"offered"`
	// Each change of the session's path by its place; empty when there is none.
	Changes []RecordedPathChange `json:"changes"`
}

// ChangedSession is one session that GET /v1/nats/sessions lists.
type ChangedSession struct {
	// The session's id.
	Session string `json:"session"`
	// The session's path now: legacy, native, none if its stored path has lapsed, or unknown for a
	// stored word that this release does not know.
	Path string `json:"path"`
	// The session's newest change.
	Change *PathChange `json:"change"`
	// From when on no login that was judged by the change's from can still live, RFC 3339 in UTC.
	FromPathEnds string `json:"from_path_ends"`
	// Whether that time is over by the database's clock, or, where the broker cuts connections, whether
	// those logins are gone.
	FromPathEnded *bool `json:"from_path_ended"`
}

// ChangedSessions is GET /v1/nats/sessions' answer.
type ChangedSessions struct {
	// One page of the sessions whose path changed at or after the time, by their id; empty when there
	// is none.
	Changes []ChangedSession `json:"changes"`
	// What the next page's after names; absent on the last page.
	Next string `json:"next,omitempty"`
}

// Time is how the routes write a time: RFC 3339 in UTC.
func Time(at time.Time) string { return at.UTC().Format(time.RFC3339Nano) }

// AnsweredChange is a stored change as the routes answer it.
func AnsweredChange(c sessionpath.Change) PathChange {
	return PathChange{Place: c.Place, Link: c.Link, At: Time(c.At), Transfer: c.Transfer, From: string(c.From), To: string(c.To)}
}

// PathChangeOf is the newest change of a session, the time at which its former path ends and whether it has,
// each of them empty where the session has no change.
func PathChangeOf(state sessionpath.Changed) (change *PathChange, ends string, ended *bool) {
	if state.Change == nil {
		return nil, "", nil
	}
	answered := AnsweredChange(*state.Change)
	return &answered, Time(state.Change.FromPathEnds), &state.FromPathEnded
}

// SessionPathBody is PUT /v1/nats/sessions/{session}/path's body.
type SessionPathBody struct {
	// The move's id, 32 lower-case hex characters. With from none it is absent, and with from any it
	// is there where the change is recorded as that move's.
	Transfer *string `json:"transfer,omitempty"`
	// The path that the caller expects: legacy or native; none, for the operator's step that stores a
	// path where there is none; or any, for the operator's new link of the path and, without an after,
	// for its request after a restore of the sessions' paths.
	From string `json:"from"`
	// The path that the caller wants: legacy or native; legacy alone with from none, and the present
	// path for a new link.
	To string `json:"to"`
	// With from any and a transfer, the place that the change gets, from 1 to 9007199254740991; absent
	// otherwise.
	Place *int64 `json:"place,omitempty"`
	// The link of the stored path as the caller read it before its first request, 64 lower-case hex
	// characters. With from legacy or native it is required, and with from any it asks for a new link;
	// absent otherwise.
	After *string `json:"after,omitempty"`
}

// Request is what b asks of the store for session, by the account of its caller and whether that is the operator.
func (b SessionPathBody) Request(session, account string, operator bool) sessionpath.ChangeRequest {
	asked := sessionpath.ChangeRequest{Session: session, From: b.From, To: b.To, By: account, Operator: operator}
	if b.Transfer != nil {
		asked.Transfer, asked.Empty = *b.Transfer, *b.Transfer == ""
	}
	if b.Place != nil {
		asked.Place, asked.Empty = *b.Place, asked.Empty || *b.Place == 0
	}
	if b.After != nil {
		asked.After, asked.Empty = *b.After, asked.Empty || *b.After == ""
	}
	return asked
}

// EndBody is POST /v1/nats/ends' body, which names a pod or an account and not both.
type EndBody struct {
	// The uid of the pod that ends, as Kubernetes writes it: a UUID in lower case.
	PodUID string `json:"pod_uid,omitempty"`
	// The account whose tokens end: a Google service account as google:<email>, or an AWS role as its whole
	// ARN. Every task of the role then stays out until its token is newer than the end.
	Account string `json:"account,omitempty"`
	// Why the operator ends it.
	Reason string `json:"reason"`
}

// End is POST /v1/nats/ends' answer.
type End struct {
	// The pod that ended; absent for an account.
	PodUID string `json:"pod_uid,omitempty"`
	// The address of the account whose tokens ended; absent for a pod.
	Account string `json:"account,omitempty"`
	// From when the end counts, by the database's clock, RFC 3339 in UTC: for a pod its first end, and for an
	// account this one.
	EndedAt string `json:"ended_at"`
	// The halves of the end that stand: broker, by which the broker's own routes refuse the ended one, and hub, by
	// which the NATS hub refuses it and its connections are cut. The broker's own 200 has both, and so cut and the
	// two counts too.
	Confirms []string `json:"confirms"`
	// The number of this end among the connections to cut, which the log names with each one; absent in an answer
	// that does not confirm hub.
	Cut *int64 `json:"cut,omitempty"`
	// How many live machine logins this call ended; absent in an answer that does not confirm broker.
	MachineLoginsEnded *int `json:"machine_logins_ended,omitempty"`
	// How many enrollments this call ended: those that run in the pod, or the sessions that the account's machine
	// logins enrolled. Absent in an answer that does not confirm broker.
	EnrollmentsEnded *int `json:"enrollments_ended,omitempty"`
	// The session of each pane that the ended account registered and whose registration goes on, for up to 24
	// hours, and an empty list where there is none; absent for a pod, and in an answer that does not confirm broker.
	PanesThatGoOn []string `json:"panes_that_go_on,omitzero"`
}

// The halves of an end, as an answer and the log line of the end name them in confirms.
const (
	HalfBroker = "broker"
	HalfHub    = "hub"
)

// EndInPart is the refusal of POST /v1/nats/ends for an end of which one half or both could not be stored.
type EndInPart struct {
	// The refusal's code, DATABASE_UNAVAILABLE.
	Code string `json:"code"`
	// What is not confirmed.
	Error string `json:"error"`
	// The halves of the end that stand all the same: broker, hub, or an empty list where neither is confirmed.
	// A 503 that came before the end was tried has no confirms.
	Confirms []string `json:"confirms"`
}

// EndCutOff is the refusal of POST /v1/nats/ends where no connection is cut, so that the end cannot stand at the hub.
type EndCutOff struct {
	// The refusal's code, cut_off.
	Error string `json:"error"`
	// What stands, and which settings switch the cut on.
	Message string `json:"message"`
	// The halves of the end that stand: broker, or an empty list where none does. The broker's own 409 always has
	// broker.
	Confirms []string `json:"confirms"`
}
