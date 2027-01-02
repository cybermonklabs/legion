// Package awsoidc verifies the IAM role identity in AWS STS outbound web identity tokens.
package awsoidc

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws/arn"
	jose "github.com/go-jose/go-jose/v4"
	"github.com/go-jose/go-jose/v4/jwt"

	"github.com/sjawhar/envoy/internal/oidc"
)

var (
	ErrRoleNotListed = errors.New("aws oidc: the role is not listed")
	// ErrNoRole refuses a verified token whose subject is not the role that asked for it, in the account
	// that the token names.
	ErrNoRole     = errors.New("aws oidc: the AWSIdentity subject must equal the requesting IAM role ARN")
	rolePartition = regexp.MustCompile(`^aws(?:-[a-z0-9-]+)?$`)
	roleAccount   = regexp.MustCompile(`^[0-9]{12}$`)
	roleName      = regexp.MustCompile(`^[A-Za-z0-9_+=,.@-]{1,64}$`)
	rolePath      = regexp.MustCompile(`^[!-~]{0,512}$`)
)

// ValidRoleARN accepts an exact IAM role identifier, including its path and original casing.
func ValidRoleARN(value string) bool { return roleARNAccount(value) != "" }

func roleARNAccount(value string) string {
	resource, err := arn.Parse(value)
	if err != nil || resource.Service != "iam" || resource.Region != "" ||
		!rolePartition.MatchString(resource.Partition) || !roleAccount.MatchString(resource.AccountID) {
		return ""
	}
	role, ok := strings.CutPrefix(resource.Resource, "role/")
	if !ok || strings.ContainsAny(role, "*?") {
		return ""
	}
	end := strings.LastIndexByte(role, '/') + 1
	if !rolePath.MatchString(role[:end]) || !roleName.MatchString(role[end:]) {
		return ""
	}
	return resource.AccountID
}

// IssuerRefusal enforces HTTPS for an AWS issuer and permits a loopback issuer for local fixtures.
func IssuerRefusal(setting, issuer string) error {
	if err := oidc.IssuerRefusal(setting, issuer); err != nil {
		return err
	}
	parsed, err := url.Parse(issuer)
	if err == nil && parsed.Hostname() != "" {
		host := parsed.Hostname()
		if parsed.Scheme == "https" || parsed.Scheme == "http" && (host == "localhost" || net.ParseIP(host).IsLoopback()) {
			return nil
		}
	}
	return fmt.Errorf("%s must be an absolute https URL, or http on loopback", setting)
}

// Role is the identity and validity interval of a verified AWS role token.
type Role struct {
	ARN, Issuer      string
	AWSAccount       string // The account in the verified STS claims, if present.
	IssuedAt, Expiry time.Time
}

type roleClaims struct {
	Subject     string           `json:"sub"`
	Issuer      string           `json:"iss"`
	IssuedAt    *jwt.NumericDate `json:"iat"`
	Expiry      *jwt.NumericDate `json:"exp"`
	SubjectMode string           `json:"subject_mode"`
	AWS         struct {
		Account     string `json:"aws_account"`
		PrincipalID string `json:"principal_id"`
		SubjectMode string `json:"subject_mode"`
	} `json:"https://sts.amazonaws.com/"`
}

// RoleFromVerifiedClaims reads AWS role claims after a caller has verified the signature, issuer and audience.
func RoleFromVerifiedClaims(claims map[string]any) (Role, error) {
	raw, err := json.Marshal(claims)
	if err != nil {
		return Role{}, oidc.ErrMalformed
	}
	return readRole(raw)
}

func readRole(raw []byte) (Role, error) {
	var claims roleClaims
	if err := json.Unmarshal(raw, &claims); err != nil {
		return Role{}, oidc.ErrMalformed
	}
	account := roleARNAccount(claims.Subject)
	if account == "" || claims.Subject != claims.AWS.PrincipalID ||
		(claims.SubjectMode != "" && claims.SubjectMode != "AWSIdentity") ||
		(claims.AWS.SubjectMode != "" && claims.AWS.SubjectMode != "AWSIdentity") ||
		(claims.AWS.Account != "" && claims.AWS.Account != account) {
		return Role{}, ErrNoRole
	}
	issued, expiry := claims.IssuedAt.Time(), claims.Expiry.Time()
	now := time.Now()
	switch {
	case expiry.IsZero():
		return Role{}, oidc.ErrMalformed
	case !expiry.After(now):
		return Role{}, oidc.ErrExpired
	case issued.IsZero() || !expiry.After(issued) || expiry.Sub(issued) > time.Hour:
		return Role{}, errors.New("aws oidc: the token must have a lifetime of at most one hour from iat")
	case issued.After(now):
		return Role{}, oidc.ErrNotYetValid
	}
	return Role{ARN: claims.Subject, Issuer: claims.Issuer, AWSAccount: claims.AWS.Account, IssuedAt: issued, Expiry: expiry}, nil
}

// Verifier discovers the configured AWS issuer and verifies tokens for one recipient.
type Verifier struct {
	issuer string
	lazy   *oidc.LazyVerifier
}

// NewVerifier validates settings without contacting the issuer.
func NewVerifier(issuer, audience string, options ...oidc.LazyOption) (*Verifier, error) {
	if err := IssuerRefusal("AWS OIDC issuer", issuer); err != nil {
		return nil, err
	}
	if strings.TrimSpace(audience) == "" {
		return nil, errors.New("AWS OIDC audience is required")
	}
	return &Verifier{issuer: issuer, lazy: oidc.NewLazyVerifier(issuer, audience, options...)}, nil
}

func (v *Verifier) Discover(ctx context.Context) error { return v.lazy.Discover(ctx) }

func (v *Verifier) Run(ctx context.Context) { v.lazy.Run(ctx) }

func (v *Verifier) Discovered() bool { return v.lazy.Discovered() }

// Verify authenticates the role for callers that apply their own exact, scoped account lookup.
func (v *Verifier) Verify(ctx context.Context, raw string) (Role, error) {
	role, _, err := v.verify(ctx, raw)
	return role, err
}

// VerifyRole requires the authenticated role on an explicit list before decoding auxiliary claims.
func (v *Verifier) VerifyRole(ctx context.Context, raw string, allowedRoles []string, into ...any) (Role, error) {
	role, payload, err := v.verify(ctx, raw)
	if err != nil {
		return Role{}, err
	}
	if !slices.Contains(allowedRoles, role.ARN) {
		return Role{}, ErrRoleNotListed
	}
	for _, target := range into {
		if err := json.Unmarshal(payload, target); err != nil {
			return Role{}, oidc.ErrMalformed
		}
	}
	return role, nil
}

func (v *Verifier) verify(ctx context.Context, raw string) (Role, json.RawMessage, error) {
	issuer, err := oidc.UnverifiedIssuer(raw)
	if err != nil {
		return Role{}, nil, oidc.ErrMalformed
	}
	if issuer != v.issuer {
		return Role{}, nil, oidc.ErrIssuer
	}
	if _, err := jose.ParseSignedCompact(raw, []jose.SignatureAlgorithm{jose.RS256}); err != nil {
		return Role{}, nil, oidc.ErrSignature
	}
	var payload json.RawMessage
	if _, err := v.lazy.VerifyClaims(ctx, raw, &payload); err != nil {
		return Role{}, nil, err
	}
	role, err := readRole(payload)
	return role, payload, err
}
