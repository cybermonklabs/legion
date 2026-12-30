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

const IntrospectPath = "/v1/oauth/introspect"

const introspectTimeout = 5 * time.Second

const IntrospectTimeout = introspectTimeout

type WaitArm func(ctx context.Context, bound time.Duration) (context.Context, context.CancelFunc)

const maxIntrospectionBytes = 64 << 10

const (
	ProjectScopeNamed     = oauthwire.ProjectScopeNamed
	ProjectScopePerson    = oauthwire.ProjectScopePerson
	ProjectScopeNone      = oauthwire.ProjectScopeNone
	ProjectScopeResults   = oauthwire.ProjectScopeResults
	ProjectScopePublic    = oauthwire.ProjectScopePublic
	ProjectScopeDeploys   = oauthwire.ProjectScopeDeploys
	ProjectScopeConsented = oauthwire.ProjectScopeConsented
	ProjectScopeDelegated = oauthwire.ProjectScopeDelegated
)

const ScopeRead = oauthwire.ScopeRead

const ScopeResults = oauthwire.ScopeResults

const ScopeDeploys = oauthwire.ScopeDeploys

type CIRun = oauthwire.CIRun

const ScopeApprove = oauthwire.ScopeApprove

const ScopeLegionStatus = oauthwire.ScopeLegionStatus

const ScopeIssueCreate = oauthwire.ScopeIssueCreate

const LegionDaemonSessionPrefix = oauthwire.LegionDaemonSessionPrefix

const ExchangeClientID = oauthwire.ExchangeClientID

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
		DeploysOnly:  shape == shapeDeploys,
		CI:           run,
		Cut:          cut,
		Held:         answer.Held,
		StoredPath:   answer.StoredPath,
		PathProblem:  answer.PathProblem,
		PathInstall:  answer.PathInstall,
		ListDiffers:  answer.ListDiffers,
		SessionUse:   sessionUseOf(answer),
	}
	if answer.PersonPod {
		caller.SandboxUID = answer.SandboxUID
	} else if answer.Person != "" {
		caller.BoxMachine = answer.Machine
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

func sessionUseOf(answer Introspection) *oauthwire.NumberedUse {
	use := answer.SessionUse
	if use == nil || use.Kind != oauthwire.UseRecord || use.Session != answer.Session || use.Principal == nil ||
		use.Number != 0 || use.FirstTokenAt != nil || use.UseNumber != nil || use.Own != nil ||
		len(use.Principals) != 0 || len(use.CoveredBy) != 0 ||
		fold.Login(deref(use.Person)) != fold.Login(answer.Person) || deref(use.Service) != answer.Service ||
		deref(use.ProjectScope) != answer.ProjectScope || !slices.Equal(deref(use.Projects), answer.Projects) {
		return nil
	}
	own := *use
	for _, fact := range []**string{&own.Principal, &own.Person, &own.Service, &own.HeldFor, &own.ProjectScope} {
		if *fact != nil {
			*fact = new(**fact)
		}
	}
	if own.Projects != nil {
		own.Projects = new(slices.Clone(*own.Projects))
	}
	return &own
}

func deref[T any](p *T) T {
	if p == nil {
		return *new(T)
	}
	return *p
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

var errNoValidity = fmt.Errorf("%w: its live answer names no valid_for", ErrBrokerUnreachable)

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

func standingBound(answer Introspection) bool {
	if answer.Held || answer.NotHeldUntil <= 0 {
		return false
	}
	return answer.NotHeldUntil == oauthwire.NotHeldUntilPassed || (answer.ExpiresAt > 0 && answer.NotHeldUntil < answer.ExpiresAt)
}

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
	form := url.Values{"token": []string{token}}
	if v.asksStoredPath {
		form.Set(oauthwire.FormPath, oauthwire.FormPathStored)
	}
	request, err := http.NewRequestWithContext(ctx, http.MethodPost, v.brokerURL+IntrospectPath, strings.NewReader(form.Encode()))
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
		SessionUse    json.RawMessage `json:"session_use"`
	}
	if err := json.Unmarshal(body, &answer); err != nil {
		return Introspection{}, 0, fmt.Errorf("%w: decode the broker's answer: %w", ErrBrokerUnreachable, err)
	}
	if answer.LegacyProject != nil {
		return Introspection{}, 0, ErrNotASession
	}
	answer.Person = fold.Login(answer.Person)
	var use *oauthwire.NumberedUse
	if json.Unmarshal(answer.SessionUse, &use) == nil {
		answer.Introspection.SessionUse = use
	}
	return answer.Introspection, sent, nil
}

func RetryAfter(err error) (time.Duration, bool) { return serverwait.WaitIn(err) }
