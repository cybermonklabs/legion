package main

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/awsoidc"
	"github.com/sjawhar/envoy/internal/oidc"
)

const (
	listenerAWSIssuer   = "ENVOY_OIDC_AWS_ISSUER"
	listenerAWSAudience = "ENVOY_OIDC_AWS_AUDIENCE"
	listenerAWSRoles    = "ENVOY_OIDC_AWS_ROLES"
)

type listenerAWSIdentity struct {
	issuer   string
	roles    []string
	verifier *awsoidc.Verifier
}

func newListenerAWSIdentity(getenv func(string) string) (*listenerAWSIdentity, error) {
	issuer, audience, err := oidc.ConfigFromEnv(getenv, listenerAWSIssuer, listenerAWSAudience)
	if err != nil {
		return nil, err
	}
	raw := getenv(listenerAWSRoles)
	if issuer == "" && raw == "" {
		return nil, nil
	}
	if issuer == "" || strings.TrimSpace(raw) == "" {
		return nil, fmt.Errorf("set %s, %s and %s together", listenerAWSIssuer, listenerAWSAudience, listenerAWSRoles)
	}
	roles, err := listenerRoleList(raw)
	if err != nil {
		return nil, err
	}
	verifier, err := awsoidc.NewVerifier(issuer, audience, listenerDiscoveryOptions...)
	if err != nil {
		return nil, err
	}
	return &listenerAWSIdentity{issuer: issuer, roles: roles, verifier: verifier}, nil
}

func listenerRoleList(raw string) ([]string, error) {
	var roles []string
	if value := strings.TrimSpace(raw); strings.HasPrefix(value, "[") {
		if err := json.Unmarshal([]byte(value), &roles); err != nil || len(roles) == 0 {
			return nil, fmt.Errorf("%s must be a nonempty JSON array of exact IAM role ARNs", listenerAWSRoles)
		}
	} else {
		var err error
		roles, err = splitAccountList(listenerAWSRoles, raw)
		if err != nil {
			return nil, err
		}
	}
	for i, role := range roles {
		if !awsoidc.ValidRoleARN(role) {
			return nil, fmt.Errorf("%s entry %d must be an exact IAM role ARN; use a JSON array for ARNs containing a comma", listenerAWSRoles, i+1)
		}
	}
	return roles, nil
}

func (a *listenerAWSIdentity) issues(raw string) bool {
	issuer, err := oidc.UnverifiedIssuer(raw)
	return err == nil && issuer == a.issuer
}

func (a listenerAPIAuth) admitsAWSRole(r *http.Request, raw string) (string, time.Time, error) {
	ctx, cancel := a.serviceIdentityContext(r.Context())
	defer cancel()
	role, err := a.aws.verifier.VerifyRole(ctx, raw, a.aws.roles)
	return role.ARN, role.Expiry, err
}

type namedListenerIdentities struct {
	accounts []string
	verifier *oidc.VerifierSet
}

func newNamedListenerIdentities(getenv func(string) string, issuers []oidc.NamedIssuer, audience string) (*namedListenerIdentities, error) {
	var accounts []string
	if raw := getenv("ENVOY_OIDC_ACCOUNTS"); raw != "" {
		var err error
		accounts, err = splitAccountList("ENVOY_OIDC_ACCOUNTS", raw)
		if err != nil {
			return nil, err
		}
		for i, entry := range accounts {
			subject, name, found := strings.Cut(entry, "=")
			if !found || subject == "" || awsoidc.ValidRoleARN(subject) || !slices.ContainsFunc(issuers, func(issuer oidc.NamedIssuer) bool { return issuer.Name == name }) {
				return nil, fmt.Errorf("ENVOY_OIDC_ACCOUNTS entry %d must be <subject>=<name of a configured issuer>", i+1)
			}
		}
	}
	return &namedListenerIdentities{accounts: accounts, verifier: oidc.NewVerifierSet(issuers, audience, listenerDiscoveryOptions...)}, nil
}

func (a listenerAPIAuth) admitsNamedIdentity(r *http.Request, raw string) (string, time.Time, error) {
	ctx, cancel := a.serviceIdentityContext(r.Context())
	defer cancel()
	issuer, claims, err := a.named.verifier.Verify(ctx, raw)
	if err != nil {
		return "", time.Time{}, err
	}
	if claims.Subject == "" || strings.Contains(claims.Subject, "=") || awsoidc.ValidRoleARN(claims.Subject) {
		return "", time.Time{}, identityRefusal(nil, "invalid_subject")
	}
	principal := claims.Subject + "=" + issuer
	if len(a.named.accounts) != 0 && !slices.Contains(a.named.accounts, principal) {
		return "", time.Time{}, identityRefusal(nil, "not_listed")
	}
	return principal, claims.Expiry, nil
}

func listenerDispatchPrincipal(getenv func(string) string, issuer string, accounts, googleAccounts []string, aws *listenerAWSIdentity, named *namedListenerIdentities) (string, error) {
	principal := strings.TrimSpace(getenv("ENVOY_DISPATCH_PRINCIPAL"))
	switch {
	case awsoidc.ValidRoleARN(principal):
		if aws == nil || !slices.Contains(aws.roles, principal) {
			return "", fmt.Errorf("ENVOY_DISPATCH_PRINCIPAL names an IAM role that %s does not admit", listenerAWSRoles)
		}
		return principal, nil
	case named != nil && strings.Contains(principal, "="):
		if !slices.Contains(named.accounts, principal) {
			return "", fmt.Errorf("ENVOY_DISPATCH_PRINCIPAL names a subject and issuer that ENVOY_OIDC_ACCOUNTS does not admit")
		}
		return principal, nil
	case named != nil && strings.HasPrefix(principal, serviceAccountSubjectPrefix):
		return "", fmt.Errorf("ENVOY_DISPATCH_PRINCIPAL must name the subject and its issuer as <subject>=<name> when ENVOY_OIDC_ISSUER uses names")
	default:
		return resolveListenerDispatchPrincipal(getenv, issuer, accounts, googleAccounts)
	}
}
