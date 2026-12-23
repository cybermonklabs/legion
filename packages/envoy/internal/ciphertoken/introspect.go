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

func notHeldUntilOf(answer Introspection) time.Time {
	if answer.Held || answer.NotHeldUntil <= 0 {
		return time.Time{}
	}
	return time.Unix(answer.NotHeldUntil, 0)
}

func (v *Verifier) introspect(ctx context.Context, token string) (Introspection, error) {
	account, err := v.account.Read()
	if err != nil {
		return Introspection{}, fmt.Errorf("%w: %w", ErrBrokerUnreachable, err)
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
		return Introspection{}, fmt.Errorf("%w: build the introspection request: %w", ErrBrokerUnreachable, redact.Error(err, v.brokerURL))
	}
	request.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	request.Header.Set("Authorization", "Bearer "+account)
	response, err := v.http.Do(request)
	if err != nil {
		return Introspection{}, fmt.Errorf("%w: %w", ErrBrokerUnreachable, redact.Error(err, v.brokerURL))
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxIntrospectionBytes))
	if err != nil {
		return Introspection{}, fmt.Errorf("%w: read the broker's answer: %w", ErrBrokerUnreachable, err)
	}
	if response.StatusCode != http.StatusOK {
		unreachable := fmt.Errorf("%w: the broker answered %d", ErrBrokerUnreachable, response.StatusCode)
		if response.StatusCode == http.StatusServiceUnavailable {
			if wait, _ := serverwait.Read(response.Header, time.Now()); wait > 0 {
				return Introspection{}, &serverwait.Waited{Err: unreachable, Wait: wait}
			}
		}
		return Introspection{}, unreachable
	}
	var answer struct {
		Introspection
		LegacyProject json.RawMessage `json:"project"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return Introspection{}, fmt.Errorf("%w: decode the broker's answer: %w", ErrBrokerUnreachable, err)
	}
	if answer.LegacyProject != nil {
		return Introspection{}, ErrNotASession
	}
	answer.Person = fold.Login(answer.Person)
	return answer.Introspection, nil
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
