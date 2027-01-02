package machine

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/enroll"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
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
	return s.verifyKubernetes(ctx, token, claims)
}

// VerifyServiceCaller verifies a service's own token for a service route. Under an enforcing role
// front, which ctx carries (identity.FrontRolesOf), the account's service is its one service-<name>
// role in BROKER_SERVICE_LOGINS' place (loginService), and a person's pod's account with no such
// role is ErrPersonAccount, as one that list does not name is under any other.
func (s *Service) VerifyServiceCaller(ctx context.Context, token string) (ServiceAccount, error) {
	claims, err := s.verifyAccountToken(ctx, token)
	if err != nil {
		return ServiceAccount{}, err
	}
	if _, listed, _ := s.loginService(ctx, claims); !listed && s.Enroll.Persons.Rostered(claims.Issuer, claims.Subject) {
		return ServiceAccount{}, ErrPersonAccount
	}
	return s.verifyKubernetes(ctx, token, claims)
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

func (s *Service) verifyKubernetes(ctx context.Context, token string, claims identity.AccountClaims) (ServiceAccount, error) {
	namespace, name, _ := strings.Cut(strings.TrimPrefix(claims.Subject, oauthwire.AccountSubjectPrefix), ":")
	service, listed, refused := s.loginService(ctx, claims)
	if refused != nil && (listed || !errors.Is(refused, identity.ErrNoServiceRole)) {
		return ServiceAccount{}, refused
	}
	if !listed {
		person, err := s.Enroll.Persons.PersonOfPod(ctx, token, identity.PodClaims{Subject: claims.Subject, PodUID: claims.PodUID, Issuer: claims.Issuer})
		switch {
		case (errors.Is(err, podperson.ErrNotRostered) || errors.Is(err, podperson.ErrNotBoundToPod)) && refused != nil:
			return ServiceAccount{}, refused
		case errors.Is(err, podperson.ErrNotRostered), errors.Is(err, podperson.ErrNotBoundToPod):
			return ServiceAccount{}, fmt.Errorf("%w: %s is not in BROKER_SERVICE_LOGINS: %w", ErrAccountNotListed, claims.Subject, err)
		case errors.Is(err, podperson.ErrPodGone):
			return ServiceAccount{}, fmt.Errorf("%w: %w", ErrTokenInvalid, err)
		case err != nil:
			return ServiceAccount{}, err
		}
		return ServiceAccount{
			AccountClaims: claims, Service: podperson.LoginService, Host: namespace + "/" + name,
			Person: person,
		}, nil
	}
	return ServiceAccount{
		AccountClaims: claims, Service: service, Host: namespace + "/" + name,
		Person: s.Enroll.PersonOf(claims.Issuer, service, claims.Subject, ""),
	}, nil
}

// loginService is the service claims' account logs in as, and whether one names it: its
// BROKER_SERVICE_LOGINS entry's, refused ErrAccountNotListed where that entry does not name the
// issuer that signed the token, or, under an enforcing role front that ctx carries
// (identity.FrontRolesOf), its one service-<name> role (identity.FrontRoles.Service), whatever that
// list names, from any issuer BROKER_K8S_OIDC_ISSUER names, since the front's role is of the exact
// issuer and subject. Under enforce an account with no such role, or a header the front refused,
// is named by none, and the refusal says why, for a caller that is no person's pod to answer.
func (s *Service) loginService(ctx context.Context, claims identity.AccountClaims) (service string, listed bool, refused error) {
	if front, enforced := identity.FrontRolesOf(ctx); enforced {
		service, err := front.Service(claims.Subject)
		return service, err == nil, err
	}
	login, found := s.Enroll.ServiceLogins[claims.Subject]
	switch {
	case !found:
		return "", false, nil
	case !oidc.NamesIssuer(login.Issuers, claims.Issuer):
		return "", true, fmt.Errorf("%w: %s's BROKER_SERVICE_LOGINS entry does not name the issuer %q, which signed this token", ErrAccountNotListed, claims.Subject, claims.Issuer)
	}
	return login.Service, true, nil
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
	id, err := s.Enroll.IssueTokenLogin(ctx, login)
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
