package machine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc"
)

const MaxTokenLoginLifetime = time.Hour

var ErrServiceLogsInWithToken = errors.New("a service logs in with its own projected Kubernetes ServiceAccount token at POST /v1/launcher-credentials/token, never through a code a person approves")

var (
	ErrTokenLoginsOff    = errors.New("this broker trusts no Kubernetes token issuer, so no service logs in with a token")
	ErrTokenExpired      = errors.New("the ServiceAccount token has expired")
	ErrTokenInvalid      = errors.New("the ServiceAccount token does not verify")
	ErrTokenTooLongLived = errors.New("the ServiceAccount token lives longer than an hour from its issue")
	ErrAccountNotListed  = errors.New("this ServiceAccount does not log in as this service")
	ErrPersonAccount     = errors.New("a person's pod account cannot call a service route")
)

type ServiceAccount struct {
	identity.AccountClaims
	Service string
	Host    string
	Person  string
	// Under is the policy set the account was checked with, nil for a Service whose enrollments have
	// no policy.
	Under *policy.Set
}

type TokenCredential struct {
	ID        string
	ExpiresAt time.Time
}

func (s *Service) VerifyServiceToken(ctx context.Context, token string) (ServiceAccount, error) {
	claims, err := s.verifyAccountToken(ctx, token)
	if err != nil {
		return ServiceAccount{}, err
	}
	set, err := s.Enroll.CapturedPolicy(ctx)
	if err != nil {
		return ServiceAccount{}, err
	}
	return s.verifyKubernetes(ctx, set, token, claims)
}

func (s *Service) VerifyServiceCaller(ctx context.Context, token string) (ServiceAccount, error) {
	claims, err := s.verifyAccountToken(ctx, token)
	if err != nil {
		return ServiceAccount{}, err
	}
	set, err := s.Enroll.CapturedPolicy(ctx)
	if err != nil {
		return ServiceAccount{}, err
	}
	if _, listed := s.Enroll.LoginOf(set, claims.Subject); !listed && s.Enroll.Persons.Rostered(claims.Issuer, claims.Subject) {
		return ServiceAccount{}, ErrPersonAccount
	}
	return s.verifyKubernetes(ctx, set, token, claims)
}

func (s *Service) verifyAccountToken(ctx context.Context, token string) (identity.AccountClaims, error) {
	if s.Enroll.Pod == nil {
		return identity.AccountClaims{}, ErrTokenLoginsOff
	}
	claims, err := s.Enroll.Pod.VerifyAccount(ctx, token)
	if err != nil {
		return identity.AccountClaims{}, tokenRefusal(err)
	}
	if problem := s.lifetimeProblem(claims); problem != "" {
		return identity.AccountClaims{}, fmt.Errorf("%w: it %s", ErrTokenTooLongLived, problem)
	}
	return claims, nil
}

func tokenRefusal(err error) error {
	switch {
	case errors.Is(err, oidc.ErrIssuerUnavailable):
		return err
	case errors.Is(err, oidc.ErrExpired):
		return fmt.Errorf("%w (%v)", ErrTokenExpired, err)
	}
	return fmt.Errorf("%w (%v)", ErrTokenInvalid, err)
}

func (s *Service) lifetimeProblem(claims identity.AccountClaims) string {
	if claims.IssuedAt.IsZero() {
		return "names no issue time (iat)"
	}
	if lives := claims.Expiry.Sub(claims.IssuedAt); lives > MaxTokenLoginLifetime+s.Skew {
		return fmt.Sprintf("lives %s", lives)
	}
	return ""
}

func (s *Service) verifyKubernetes(ctx context.Context, set *policy.Set, token string, claims identity.AccountClaims) (ServiceAccount, error) {
	namespace, name, _ := strings.Cut(strings.TrimPrefix(claims.Subject, oauthwire.AccountSubjectPrefix), ":")
	login, listed := s.Enroll.LoginOf(set, claims.Subject)
	if !listed {
		person, err := s.Enroll.Persons.PersonOfPod(ctx, token, identity.PodClaims{Subject: claims.Subject, PodUID: claims.PodUID, Issuer: claims.Issuer})
		switch {
		case errors.Is(err, podperson.ErrNotRostered), errors.Is(err, podperson.ErrNotBoundToPod):
			return ServiceAccount{}, fmt.Errorf("%w: %s is not in BROKER_SERVICE_LOGINS: %w", ErrAccountNotListed, claims.Subject, err)
		case errors.Is(err, podperson.ErrPodGone):
			return ServiceAccount{}, fmt.Errorf("%w: %w", ErrTokenInvalid, err)
		case err != nil:
			return ServiceAccount{}, err
		}
		return ServiceAccount{
			AccountClaims: claims, Service: podperson.LoginService, Host: namespace + "/" + name,
			Person: person, Under: set,
		}, nil
	}
	if !oidc.NamesIssuer(login.Issuers, claims.Issuer) {
		return ServiceAccount{}, fmt.Errorf("%w: %s's BROKER_SERVICE_LOGINS entry does not name the issuer %q, which signed this token", ErrAccountNotListed, claims.Subject, claims.Issuer)
	}
	return ServiceAccount{
		AccountClaims: claims, Service: login.Service, Host: namespace + "/" + name,
		Person: s.Enroll.PersonOf(set, claims.Issuer, login.Service, claims.Subject, ""), Under: set,
	}, nil
}

func (s *Service) TokenLogin(ctx context.Context, account ServiceAccount, compactRequest string) (TokenCredential, error) {
	issuer, ok := s.Enroll.IssuerURL(account.Issuer)
	if !ok {
		return TokenCredential{}, fmt.Errorf("machine: %s's token is of the issuer %q, which the broker's BROKER_K8S_OIDC_ISSUER issuers do not hold, so its credential cannot record its issuer", account.Subject, account.Issuer)
	}
	now := time.Now()
	obj, err := s.verifyLauncherRequest(ctx, compactRequest, now, func(obj record.RequestObject) error {
		if obj.Service() != account.Service {
			return fmt.Errorf("%w: %s logs in as %q, not %q", ErrAccountNotListed, account.Subject, account.Service, obj.Service())
		}
		return nil
	})
	if err != nil {
		return TokenCredential{}, err
	}
	jwk, err := embeddedJWK(compactRequest)
	if err != nil {
		return TokenCredential{}, err
	}
	expires := now.Add(MaxTokenLoginLifetime)
	if account.Expiry.Before(expires) {
		expires = account.Expiry
	}
	expires = expires.UTC().Truncate(time.Microsecond)
	login := enroll.TokenLogin{
		Subject: account.Subject, Service: account.Service, Host: account.Host, PodUID: account.PodUID,
		Issuer: issuer, TokenExpires: account.Expiry,
		Thumbprint: obj.Thumbprint, JWK: jwk, Expires: expires,
	}
	if account.PodUID != "" {
		login.Operator = account.Person
	}
	id, err := s.issueTokenLogin(ctx, account, login)
	if enroll.KeyHeld(err) {
		return TokenCredential{}, ErrKeyHoldsLiveCredential
	}
	if errors.Is(err, enroll.ErrKeyBindsReadToken) {
		return TokenCredential{}, ErrKeyBindsReadToken
	}
	if err != nil {
		return TokenCredential{}, err
	}
	return TokenCredential{ID: id.String(), ExpiresAt: expires}, nil
}

// issueTokenLogin writes login, account's, while the policy still logs account in as the service
// VerifyServiceToken found it to be, for the person a pod's account is mapped to under that policy.
// The request it answers is spent by now, so a policy that moves meanwhile is decided under here
// again rather than answered to a caller who cannot send it twice.
func (s *Service) issueTokenLogin(ctx context.Context, account ServiceAccount, login enroll.TokenLogin) (uuid.UUID, error) {
	var tries policy.Tries
	for {
		set, err := s.Enroll.CapturedPolicy(ctx)
		if err != nil {
			return uuid.Nil, err
		}
		if !tries.Under(set) {
			return uuid.Nil, enroll.ErrPolicyMoved
		}
		if set != nil {
			listing, listed := s.Enroll.LoginOf(set, account.Subject)
			// A rostered person's pod logs in as podperson.LoginService while no entry names it.
			if listed != (account.Service != podperson.LoginService) || listed && (listing.Service != account.Service || !oidc.NamesIssuer(listing.Issuers, account.Issuer)) {
				return uuid.Nil, fmt.Errorf("%w: BROKER_SERVICE_LOGINS no longer logs %s in as %q", ErrAccountNotListed, account.Subject, account.Service)
			}
			if listed && account.PodUID != "" {
				login.Operator = s.Enroll.PersonOf(set, account.Issuer, account.Service, account.Subject, "")
			}
		}
		login.Under = set
		id, err := s.Enroll.IssueTokenLogin(ctx, login)
		if !errors.Is(err, enroll.ErrPolicyMoved) {
			return id, err
		}
	}
}
