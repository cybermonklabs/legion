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
	ProjectScopeConsented = oauthwire.ProjectScopeConsented
	ProjectScopeDelegated = oauthwire.ProjectScopeDelegated
)

const ScopeRead = oauthwire.ScopeRead

const ScopeResults = oauthwire.ScopeResults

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
		Session:       answer.Session,
		Person:        answer.Person,
		PersonPod:     answer.PersonPod,
		Service:       answer.Service,
		Projects:      slices.Clone(answer.Projects),
		ProjectScope:  oauthwire.BaseProjectScope(answer.ProjectScope),
		ReadOnly:      shape == shapeReadOnly,
		ResultsOnly:   shape == shapeResults,
		ApproveOnly:   shape == shapeApproveOnly,
		LegionRuntime: shape == shapeLegionRuntime,
		CI:            run,
		Cut:           cut,
		Held:          answer.Held,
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

func RetryAfter(err error) (time.Duration, bool) { return serverwait.WaitIn(err) }
