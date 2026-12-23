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

// introspectTimeout is the window one introspection gets, matching the window every other call
// Dispatch makes to the broker gets (internal/dispatch/cipher). A request waiting on this
// check waits no longer than that for the broker, but under a verifier given Options.WaitArm,
// which waits as its arm says.
const introspectTimeout = 5 * time.Second

// IntrospectTimeout is introspectTimeout, for a caller that bounds a request around this check:
// the Envoy listener's bound on a stop whose caller has gone (cmd/listener's stopRequestBound).
const IntrospectTimeout = introspectTimeout

// WaitArm bounds one introspection, given its context and the production bound
// (introspectTimeout), through the broker's answer and the read of its body. The returned cancel
// function releases the introspection's context. An arm must keep an earlier cancellation or
// deadline of the context it is given.
type WaitArm func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc)

// maxIntrospectionBytes caps the answer read from the broker. The answer is a dozen short fields,
// so anything larger is not the broker's own and is refused rather than held.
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
	// ProjectScopeDeploys means the token records deploys and writes nothing else: a deploys
	// token, which names a deploy entry's workflow as its service, no person and no project, holds
	// ScopeDeploys and nothing else beside it (shapeOf), and which a verifier accepts only under
	// Options.ServesDeploys.
	ProjectScopeDeploys = oauthwire.ProjectScopeDeploys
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

// ScopeDeploys is the one OAuth scope a deploys token holds, carried here for the reason
// ScopeRead is. Beside ProjectScopeDeploys it is a deploys token, and beside any other project
// scope it is no session's credential (ErrNotASession).
const ScopeDeploys = oauthwire.ScopeDeploys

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

// expiryOf is when the token an answer describes stops being live, or the zero time when the
// broker named no 'exp'. It, cutOf and callerOf are functions rather than methods because the
// answer is the broker's own type, which this package may add no method to.
func expiryOf(answer Introspection) time.Time {
	if answer.ExpiresAt <= 0 {
		return time.Time{}
	}
	return time.Unix(answer.ExpiresAt, 0)
}

// cutOf is the cut an answer names (Introspection.AsOf) in UTC, or the zero time when it names
// none. A cut that is not an RFC 3339 time is an error, and so is one that reads as the zero
// time, which would read as no cut at all.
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

// callerOf is the Caller a live answer names, the one shape both checks hand back. The list of
// projects is carried whole, under any scope, as the caller's own copy, and the scope beside it
// as its base word (oauthwire.BaseProjectScope), because a reader deciding what the token may do
// needs the scope itself and not only the list, and a narrowed token's projects mean what its
// base word's do; a results answer names its one project. The service is carried as the broker
// answered it, which is set exactly where the person is not (sessionCaller refuses an answer
// naming neither). ReadOnly, ResultsOnly, ApproveOnly and DeploysOnly are shapeOf's verdict on the
// answer, which sessionCaller reached and hands over as shape, beside run, the Run shapeOf read a
// results answer's run to, which is the Caller's own, so a reader of the Caller shares nothing with
// the answer the cache keeps for the next request; cut is the answer's cut, which sessionCaller
// read (cutOf). callerOf runs only on an answer sessionCaller accepted, and sessionCaller lets a
// read-only, a results, an approve-only or a deploys answer through only with its switch set,
// which only a verifier that serves one sets, so a Caller marked any of those ways is one such a
// verifier accepted. A held answer is still live and is kept in the cache for
// AffirmativeCacheTTL; the Envoy listener refuses a held Caller after its own checks, while
// Dispatch does not read Held yet.
// A not-held answer's not_held_until is kept no later than its deadline (answerCache.remember);
// the Envoy listener refuses a Caller past it (Verifier.Lapsed), while Dispatch does not read it
// yet. Consented is non-nil only for a consented token, carrying its reader-supported scopes,
// including the empty list a person approved, and SignIn the sign-in it was traded from.
// Approve is true for a confirmed box sign-in's token alone, the ordinary shape that holds the
// word ScopeApprove.
// LegionStatus and IssueCreate record whether Scope holds ScopeLegionStatus or ScopeIssueCreate on
// a non-consented token (a consented token carries its approved scopes in Consented). Words are
// read one at a time as shapeOf reads them and with no slice built, since this too runs on every
// request a verifier decides.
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
		DeploysOnly:  shape == shapeDeploys,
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
			// Of the shapes accepted by sessionCaller, only person approve is ordinary
			// and holds approve.
			caller.Approve = shape == shapeOrdinary
		case ScopeIssueCreate:
			caller.IssueCreate = true
		}
	}
	return caller
}

// notHeldUntilOf is when a live answer that its person is not held stops being good, or the zero
// time for an answer naming no deadline and for a held one, which is kept as every held answer is.
func notHeldUntilOf(answer Introspection) time.Time {
	if answer.Held || answer.NotHeldUntil <= 0 {
		return time.Time{}
	}
	return time.Unix(answer.NotHeldUntil, 0)
}

// introspect asks the broker what token is, presenting Dispatch's own projected ServiceAccount
// token as the bearer the broker resolves its caller from. Every failure to obtain an answer —
// the account token Dispatch could not read, a transport failure, a status the broker does not
// answer a sound request with, a body that does not decode — is ErrBrokerUnreachable, never a
// refusal: a caller told its token was refused would discard a token that may be perfectly live,
// while 503 asks it to come back. A 503 that names a wait carries it (RetryAfter).
func (v *Verifier) introspect(ctx context.Context, token string) (Introspection, error) {
	account, err := v.account.Read()
	if err != nil {
		return Introspection{}, fmt.Errorf("%w: %w", ErrBrokerUnreachable, err)
	}
	// The bound is on the context rather than left to the client's Timeout: Options.HTTP may set
	// none, and join gives this a context that no caller's deadline ends. An armed verifier's arm
	// stands in for introspectTimeout. Either holds through the read of the body below.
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
		// The error carries the request's URL, which is the broker's and never the token: the
		// token is in the body, which http.Client puts in no error. The URL is printed through
		// redact.Error, which prints the failure's class alone when the URL carries a credential
		// (net/http masks a password, not a user name or a query), though boot refuses such a
		// DISPATCH_AGENT_SECRETS_URL.
		return Introspection{}, fmt.Errorf("%w: %w", ErrBrokerUnreachable, redact.Error(err, v.brokerURL))
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, maxIntrospectionBytes))
	if err != nil {
		return Introspection{}, fmt.Errorf("%w: read the broker's answer: %w", ErrBrokerUnreachable, err)
	}
	if response.StatusCode != http.StatusOK {
		// A 429 is the broker's own account-class bucket, a 401 or 403 Dispatch's own account
		// token, a 5xx the broker failing: none of them says anything about the token presented,
		// so none of them refuses it. The broker answers 503 ISSUER_UNAVAILABLE, asking for a wait,
		// when it could not check Dispatch's own account token because the key set of that
		// token's issuer could not be read, and the wait goes, as serverwait.Read reads it, to
		// whoever mounts this check, which answers its own caller no sooner (RetryAfter says why
		// the wait is not capped).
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
		// LegacyProject is the field a broker before the list answered a named token's one
		// project under. This reader reads no such field, so an answer carrying it would pass as
		// a named token naming no project — the public-session account's shape, which Dispatch
		// holds to no project — and is refused instead, whatever else it says.
		LegacyProject json.RawMessage `json:"project"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return Introspection{}, fmt.Errorf("%w: decode the broker's answer: %w", ErrBrokerUnreachable, err)
	}
	if answer.LegacyProject != nil {
		return Introspection{}, ErrNotASession
	}
	// The person is read in its canonical form (fold.Login, which Dispatch's model.CanonicalLogin
	// reads) here, where it is first read, so sessionCaller's checks, the cache and every Caller
	// see that form and no later reader canonicalises it again. The broker does not canonicalise
	// every source it names a person from: it lowers a Google sign-in's login, a machine's
	// approver and a pod's operator, but answers the person of a BROKER_EXCHANGE_ACCOUNTS or
	// BROKER_EXCHANGE_WORKFLOWS entry as the entry writes it. Every login Dispatch stores is
	// canonical, the owner of a row a session writes among them, so a person taken as the broker
	// spells it would be a login no other row or read names. A person that is empty once trimmed
	// names nobody, and sessionCaller reads it as it reads an absent one.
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
