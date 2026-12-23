package ciphertoken

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/internal/serverwait"
)

// IntrospectPath is the broker's RFC 7662 introspection route, which answers what the broker
// knows about one of its access tokens.
const IntrospectPath = "/v1/oauth/introspect"

const introspectTimeout = 5 * time.Second

// IntrospectTimeout is introspectTimeout, for a caller that bounds a request around this check:
// the Envoy listener's bound on a stop whose caller has gone (cmd/listener's stopRequestBound).
const IntrospectTimeout = introspectTimeout

// WaitArm bounds one introspection, given its context and the production bound
// (introspectTimeout), through the broker's answer and the read of its body. The returned cancel
// function releases the introspection's context. An arm must keep an earlier cancellation or
// deadline of the context it is given.
type WaitArm func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc)

const maxIntrospectionBytes = 64 << 10

// Project scopes an Introspection's Projects is read under: the broker's own wire names, carried
// here so a reader of a Caller this package decides reads one package (internal/dispatch/api).
const (
	// ProjectScopeNamed means Projects is the one project the token is held to: the one an
	// operator's entry gave it, or none for an account entry that names none, whether it names a
	// person or acts as its account (a service, no person), or the one a restricted member's
	// machine login asked for. A job's named token, which names a service and no person, names
	// exactly one.
	ProjectScopeNamed = oauthwire.ProjectScopeNamed
	// ProjectScopePerson means the token acts as its person, and Projects is what its trade
	// asked for.
	ProjectScopePerson = oauthwire.ProjectScopePerson
	// ProjectScopeNone means the token writes no project and names none: a read-only token,
	// which holds ScopeRead and nothing else beside it (shapeOf) and which a verifier accepts
	// only under Options.ServesReadOnly.
	ProjectScopeNone = oauthwire.ProjectScopeNone
	// ProjectScopeResults means Projects is the one project whose results the token writes, for
	// the run it carries, and it writes nothing else: a results token, which holds ScopeResults
	// and nothing else beside it (shapeOf) and which a verifier accepts only under
	// Options.ServesResults.
	ProjectScopeResults = oauthwire.ProjectScopeResults
	// ProjectScopePublic means the token is a job's whose entry names public: it names a service
	// and no person, it reaches every public project, and Projects is the 0 to
	// oauthwire.MaxProjects private projects its entry lists (shapeOf).
	ProjectScopePublic = oauthwire.ProjectScopePublic
	// ProjectScopeConsented is a Dispatch sign-in token, whose scope words were approved for the
	// token's person and which older verifiers refuse as an unknown project scope.
	ProjectScopeConsented = oauthwire.ProjectScopeConsented
	ProjectScopeDelegated = oauthwire.ProjectScopeDelegated
)

// ScopeRead is the one OAuth scope every read-only token holds, in the answer's space-separated
// Scope: the broker's own wire name, carried here for the reason the project scopes are. Beside
// ProjectScopeNone or a narrowed project scope it is a read-only token, and beside the project
// scope named or person it is no session's credential (ErrNotASession).
const ScopeRead = oauthwire.ScopeRead

// ScopeResults is the one OAuth scope a results token holds, carried here for the reason
// ScopeRead is. Beside ProjectScopeResults it is a results token, and beside any other project
// scope it is no session's credential (ErrNotASession).
const ScopeResults = oauthwire.ScopeResults

// CIRun is the GitHub Actions run a results token was minted for, as the broker answers it
// (Introspection.CI), carried here for the reason the project scopes are.
type CIRun = oauthwire.CIRun

// ScopeApprove is the OAuth scope that a confirmed box sign-in holds beside person. A verifier
// accepts that shape as an ordinary session token (approveShapeOf). ScopeApprove alone marks
// the approve-only token the broker mints for a person's approve grant and spends through its
// proxy. A verifier accepts that shape only under Options.ServesApproveOnly. No other shape
// with ScopeApprove is a session's credential (ErrNotASession).
const ScopeApprove = oauthwire.ScopeApprove

// ScopeLegionStatus is the OAuth scope the broker grants a Legion daemon's own token, in the
// answer's space-separated Scope: the broker's own wire name, carried here for the reason
// ScopeRead is. callerOf reads it into Caller.LegionStatus. Beside the project scope named or
// person, shapeOf reads a token that names a person and holds it as it reads one that does not,
// but for one beside ScopeApprove: approveShapeOf reads that token first and answers it no
// session's token. A named answer that names no person and holds any scope word, this one
// included, is no session's credential (shapeOf).
const ScopeLegionStatus = oauthwire.ScopeLegionStatus

// ScopeIssueCreate is the OAuth scope the broker grants the token of the one pod
// BROKER_EXCHANGE_ISSUE_CREATE_PODS names for its account, such as a project's controller pod,
// in the answer's space-separated Scope: the broker's own wire name, carried here for the reason
// ScopeRead is. callerOf reads it into Caller.IssueCreate for non-consented tokens (a Dispatch
// sign-in's consented token carries its scopes in Caller.Consented). A named answer that names no
// person and holds any scope word, this one included, and any read-narrowed token holding it are
// no session's credential (shapeOf).
const ScopeIssueCreate = oauthwire.ScopeIssueCreate

// LegionDaemonSessionPrefix starts the session a Legion daemon writes its project's issues under,
// legion-daemon:<PROJECT>: the broker's own spelling (oauthwire), carried here for the reason
// ScopeLegionStatus is.
const LegionDaemonSessionPrefix = oauthwire.LegionDaemonSessionPrefix

// ExchangeClientID is the OAuth client every token issued for acting as a session is issued to:
// the RFC 8693 exchange a pod, a workflow run or a dev box session asks for a Dispatch access
// token through (internal/cipher/oauthwire). It is carried here for the same reason the project
// scopes are: a reader of a Caller this package decides reads one package.
const ExchangeClientID = oauthwire.ExchangeClientID

// Introspection is what the broker knows about one of its access tokens, the RFC 7662 answer this
// package reads a presented token back through: the broker's own declaration of that answer,
// which its route serialises (internal/cipher/oauthwire). The two ends share one struct rather
// than a copy each, so a field added to the answer reaches this check and the compiler holds the
// names and the JSON tags together. It is named here because this package's callers decode and
// read it without the broker's storage, as this package itself does: oauthwire imports nothing of
// the broker.
type Introspection = oauthwire.Introspection

func expiryOf(answer Introspection) time.Time {
	if answer.ExpiresAt <= 0 {
		return time.Time{}
	}
	return time.Unix(answer.ExpiresAt, 0)
}

func cutOf(answer Introspection) (time.Time, error) {
	if answer.AsOf == "" {
		return time.Time{}, nil
	}
	cut, err := time.Parse(time.RFC3339Nano, answer.AsOf)
	if err != nil {
		return time.Time{}, err
	}
	if cut.IsZero() {
		return time.Time{}, fmt.Errorf("the cut %q is the zero time", answer.AsOf)
	}
	return cut.UTC(), nil
}

// A not-held answer's not_held_until is carried as the answer wrote it and times nothing here:
// the broker counts the answer's validity no later than it (Exhausted).
func callerOf(answer Introspection, shape tokenShape, run *oauthwire.Run, cut time.Time) Caller {
	caller := Caller{
		Session:      answer.Session,
		Person:       answer.Person,
		PersonPod:    answer.PersonPod,
		Service:      answer.Service,
		Projects:     slices.Clone(answer.Projects),
		ProjectScope: oauthwire.BaseProjectScope(answer.ProjectScope),
		ReadOnly:     shape == shapeReadOnly,
		ResultsOnly:  shape == shapeResults,
		ApproveOnly:  shape == shapeApproveOnly,
		CI:           run,
		Cut:          cut,
		Held:         answer.Held,
	}
	if shape == shapeDelegated {
		caller.Delegated, caller.ActingSession = true, answer.Act.Subject
	}
	if answer.NotHeldUntil > 0 {
		caller.NotHeldUntil = time.Unix(answer.NotHeldUntil, 0).UTC()
	}
	if answer.ProjectScope == oauthwire.ProjectScopeConsented {
		caller.Consented, caller.SignIn = []string{}, answer.SignIn
		for word := range strings.FieldsSeq(answer.Scope) {
			caller.Consented = append(caller.Consented, word)
		}
		return caller
	}
	for word := range strings.FieldsSeq(answer.Scope) {
		switch word {
		case ScopeLegionStatus:
			caller.LegionStatus = true
		case ScopeApprove:
			caller.Approve = shape == shapeOrdinary
		case ScopeIssueCreate:
			caller.IssueCreate = true
		}
	}
	return caller
}

// ValidFor is how long answer, a live answer of the broker, holds from the moment its
// introspection was sent (Introspection.ValidFor): whole seconds from 0 to oauthwire.MaxValidFor.
// An answer that names none, as every answer of a broker built before the member does, or that
// names a count outside that range, holds for nothing a reader can stand behind: it is
// ErrBrokerUnreachable, so its token is neither admitted nor refused and its caller comes back.
// A count that is not a whole number never reaches here, since the answer that carries it does
// not decode. A holder counts the validity from its own send of the introspection, on its own
// monotonic clock, so the time the answer took to arrive is spent from it and no difference
// between the broker's clock and the holder's moves the deadline.
func ValidFor(answer Introspection) (time.Duration, error) {
	if answer.ValidFor == nil {
		return 0, errNoValidity
	}
	seconds := *answer.ValidFor
	if seconds < 0 || seconds > int64(oauthwire.MaxValidFor/time.Second) {
		return 0, fmt.Errorf("%w: its answer's valid_for %d is not a count of seconds from 0 to %s", ErrBrokerUnreachable, seconds, oauthwire.MaxValidFor)
	}
	return time.Duration(seconds) * time.Second, nil
}

// errNoValidity is ValidFor's error for a live answer that names no validity.
var errNoValidity = fmt.Errorf("%w: its live answer names no valid_for", ErrBrokerUnreachable)

// errRanOut is Exhausted's error for an answer that held for a while and ran out.
var errRanOut = fmt.Errorf("%w: its answer ran out before the caller was admitted", ErrBrokerUnreachable)

// Exhausted is what a holder answers for answer, a live answer whose deadline, the send of its
// introspection plus ValidFor, is not after the holder's clock: the answer admits nobody, not
// even once. An answer that holds for no time at all (ValidFor 0) is one the broker counted none
// for: ErrStandingLapsed where the person's not-held deadline bounded it (standingBound),
// ErrExpiring where the token's expiry did, and ErrNotActive for an answer that names no expiry,
// which no validity can be counted against. An answer that held for a while and ran out before
// its caller was admitted — an introspection that took longer than its validity, a wait on
// another request's introspection — is ErrBrokerUnreachable: the token may well be live, and its
// caller comes back. Such an answer is never asked for again within the request, with one
// exception: for an answer that ran out while Verify checked its proof, because the replay store
// waited, or during a holder's own step after it (Verifier.Recheck), the broker is asked once
// more, at most once a request, and the request is decided on that answer (Verifier.Verify,
// Verifier.Recheck), so it is answered this error only where the fresh answer ran out too, or
// where the answer Verify asked for again runs out during that step.
func Exhausted(answer Introspection) error {
	if answer.ValidFor == nil || *answer.ValidFor != 0 {
		return errRanOut
	}
	switch {
	case standingBound(answer):
		return ErrStandingLapsed
	case answer.ExpiresAt > 0:
		return ErrExpiring
	}
	return ErrNotActive
}

// standingBound reports whether answer's not-held deadline bounded its validity: a not-held
// answer the broker's hold gate judged past its deadline (oauthwire.NotHeldUntilPassed), or one
// whose deadline comes before the token's expiry, which in whole seconds is a deadline no later
// than the expiry less the broker's one-second margin, the bound the validity would otherwise
// have. It compares two members of one answer and reads no clock. A held answer names no
// deadline the broker counts by.
func standingBound(answer Introspection) bool {
	if answer.Held || answer.NotHeldUntil <= 0 {
		return false
	}
	return answer.NotHeldUntil == oauthwire.NotHeldUntilPassed || (answer.ExpiresAt > 0 && answer.NotHeldUntil < answer.ExpiresAt)
}

// introspect answers, beside the broker's answer, the elapsed reading that answer's validity
// counts from (known). That reading is taken as the last thing before the request goes out, so
// the whole round trip, a connection's dial and the broker's own work included, is spent from the
// validity.
func (v *Verifier) introspect(ctx context.Context, token string) (Introspection, time.Duration, error) {
	account, err := v.account.Read()
	if err != nil {
		return Introspection{}, 0, fmt.Errorf("%w: %w", ErrBrokerUnreachable, err)
	}
	var cancel context.CancelFunc
	if v.arm != nil {
		ctx, cancel = v.arm(ctx, introspectTimeout)
	} else {
		ctx, cancel = context.WithTimeout(ctx, introspectTimeout)
	}
	defer cancel()
	form := url.Values{"token": []string{token}}.Encode()
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, v.brokerURL+IntrospectPath, strings.NewReader(form))
	if err != nil {
		return Introspection{}, 0, fmt.Errorf("%w: build the introspection request: %w", ErrBrokerUnreachable, redact.Error(err, v.brokerURL))
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+account)
	sent := v.elapsed()
	response, err := v.http.Do(request)
	if err != nil {
		return Introspection{}, 0, fmt.Errorf("%w: %w", ErrBrokerUnreachable, redact.Error(err, v.brokerURL))
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxIntrospectionBytes))
	if err != nil {
		return Introspection{}, 0, fmt.Errorf("%w: read the broker's answer: %w", ErrBrokerUnreachable, err)
	}
	if response.StatusCode != http.StatusOK {
		unreachable := fmt.Errorf("%w: the broker answered %d", ErrBrokerUnreachable, response.StatusCode)
		if response.StatusCode == http.StatusServiceUnavailable {
			if wait, _ := serverwait.Read(response.Header, time.Now()); wait > 0 {
				return Introspection{}, 0, &serverwait.Waited{Err: unreachable, Wait: wait}
			}
		}
		return Introspection{}, 0, unreachable
	}
	var answer struct {
		Introspection
		LegacyProject json.RawMessage `json:"project"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return Introspection{}, 0, fmt.Errorf("%w: decode the broker's answer: %w", ErrBrokerUnreachable, err)
	}
	if answer.LegacyProject != nil {
		return Introspection{}, 0, ErrNotASession
	}
	answer.Person = fold.Login(answer.Person)
	return answer.Introspection, sent, nil
}

// RetryAfter is the wait err carries anywhere in its chain (serverwait.WaitIn): the Retry-After of
// the broker's 503 to an introspection as serverwait.Read reads it, never capped here. Whoever
// mounts this check answers its own caller 503 with a Retry-After no shorter (Dispatch's
// brokerTokenActor, the listener's refuseBrokerToken), so it needs the broker's whole wait: a cap
// here would tell that caller to come back sooner than the broker asked. Each such caller bounds
// the wait by its own rule. ok is false for an error that carries none: every other
// ErrBrokerUnreachable, a 503 that named no wait or a wait of zero among them, which each keeps
// answering as it did before the broker named one.
func RetryAfter(err error) (time.Duration, bool) { return serverwait.WaitIn(err) }
