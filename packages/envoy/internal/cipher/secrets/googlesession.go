package secrets

import (
	"context"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/sjawhar/envoy/internal/githubappjwt"
)

var (
	// googleSessionOwner is the owner of an assertion's subject: the local part of the enrolled
	// person's sign-in address, or, for a session that acts for no person, the name of the
	// verified service itself. googleSessionService (value.go) is this same rule read of a
	// service name, since every service is the owner of the assertions minted under it.
	googleSessionOwner = regexp.MustCompile(`^[a-z0-9._-]+$`)
	googleSessionID    = regexp.MustCompile(`^[A-Za-z0-9-]+$`)
)

// GoogleSession signs a session assertion for Google Workload Identity Federation.
type GoogleSession struct {
	Signers KMSSigners
	Now     func() time.Time
	// KeyVersions binds each stored secret name to the only version that may sign for it.
	KeyVersions map[string]string
	// PersonDomain scopes local parts to the broker's sign-in domain.
	PersonDomain string
	// Issue names the stored secrets this deployment issues assertions for. A secret absent from
	// it signs for nobody and is granted to nobody, whatever the policy and the enrolment would
	// otherwise allow, and that is the state of every secret until a reviewed change names it.
	// The entry authorizes nobody by itself: every check a release already makes still runs.
	Issue map[string]GoogleSessionIssue
}

// GoogleSessionIssue is what a deployment has approved for one stored secret.
type GoogleSessionIssue struct {
	// Enrollment, where set, is the one verified enrolment this secret issues to, which is how a
	// first exchange is checked before ordinary issuance is reviewed. Empty issues to every
	// enrolment the policy and the stored value already allow.
	Enrollment string
	// Keys are the verification keys of the applied, verified publication a reviewer pinned, by
	// key id and Cloud KMS key version. The signing key must be one of them: a version number
	// alone says which document was reviewed, not that this broker's key is in it, and an
	// assertion signed by a key the provider does not hold verifies nowhere.
	Keys []GoogleSessionAppliedKey
}

// GoogleSessionAppliedKey is one key of the applied verified set.
type GoogleSessionAppliedKey struct {
	Kid        string
	KeyVersion string
}

type googleSessionClaims struct {
	Issuer   string `json:"iss"`
	Audience string `json:"aud"`
	Subject  string `json:"sub"`
	IssuedAt int64  `json:"iat"`
	Expires  int64  `json:"exp"`
	Account  string `json:"account"`
}

func (m GoogleSession) Mint(ctx context.Context, req MintRequest) (Minted, error) {
	value, claims, err := m.prepare(req)
	if err != nil || req.Check {
		return Minted{}, err
	}
	if m.Signers == nil {
		return Minted{}, fmt.Errorf("%w: no Cloud KMS signer for %s", ErrMintUpstream, req.named())
	}
	token, err := githubappjwt.SignClaimsWith(ctx, githubappjwt.Header{Kid: value.Kid}, claims, m.Signers.Signer(m.KeyVersions[req.Source]))
	if err != nil {
		return Minted{}, fmt.Errorf("%w: sign Google session JWT with Cloud KMS: %w", ErrMintUpstream, err)
	}
	return Minted{Value: token, Expires: time.Unix(claims.Expires, 0)}, nil
}

func (m GoogleSession) Metadata(_ context.Context, req MintRequest) (Metadata, error) {
	_, _, err := m.prepare(req)
	return Metadata{}, err
}

func (m GoogleSession) prepare(req MintRequest) (GoogleSessionValue, googleSessionClaims, error) {
	issue, issuing := m.Issue[req.Source]
	switch {
	case !issuing:
		return GoogleSessionValue{}, googleSessionClaims{}, fmt.Errorf("%w: %s is not named by BROKER_GOOGLE_SESSION_ISSUE, so this deployment issues none of its assertions", ErrMintNotIssuing, req.named())
	case issue.Enrollment != "" && issue.Enrollment != req.Enrollment:
		return GoogleSessionValue{}, googleSessionClaims{}, fmt.Errorf("%w: %s issues to one enrolment while its first exchange is checked, and this request is another's", ErrMintNotIssuing, req.named())
	}
	parsed, err := ParseValue(typeGoogleSession, req.Value)
	if err != nil {
		return GoogleSessionValue{}, googleSessionClaims{}, err
	}
	value := parsed.GoogleSession
	if m.KeyVersions[req.Source] != value.KeyVersion {
		return GoogleSessionValue{}, googleSessionClaims{}, fmt.Errorf("%w: %s needs a matching BROKER_GOOGLE_SESSION_SECRETS binding", ErrMintNotBound, req.named())
	}
	signing := GoogleSessionAppliedKey{Kid: value.Kid, KeyVersion: value.KeyVersion}
	if !slices.Contains(issue.Keys, signing) {
		return GoogleSessionValue{}, googleSessionClaims{}, fmt.Errorf("%w: %s signs with %s under the key id %s, which the applied verification keys do not hold, so nothing could verify what it signed", ErrMintNotIssuing, req.named(), signing.KeyVersion, signing.Kid)
	}
	if req.Check {
		return value, googleSessionClaims{}, nil
	}
	claims, err := m.claims(req, value)
	return value, claims, err
}

func (m GoogleSession) claims(req MintRequest, value GoogleSessionValue) (googleSessionClaims, error) {
	refuse := func(why string) (googleSessionClaims, error) {
		return googleSessionClaims{}, fmt.Errorf("%w: %s: %s", ErrMintRefused, req.named(), why)
	}
	if !googleSessionID.MatchString(req.Session) {
		return refuse("requires an enrolled session name containing only ASCII letters, digits and hyphens")
	}
	owner := req.Service
	if req.Person != "" {
		local, domain, _ := strings.Cut(req.Person, "@")
		if domain == "" || domain != m.PersonDomain {
			return refuse("the enrolled person is outside the broker's sign-in domain")
		}
		owner = local
	}
	if !googleSessionOwner.MatchString(owner) {
		return refuse("owner must contain only lowercase ASCII letters, digits, dots, underscores and hyphens")
	}
	subject := owner + ":" + req.Session
	if len(subject) > 127 {
		return refuse("the Google Workload Identity Federation subject exceeds 127 bytes")
	}
	accounts := value.Accounts[req.Service]
	if len(accounts) == 0 {
		return refuse("the verified service has no account in the stored policy")
	}
	if !slices.Contains(accounts, req.Runtime) {
		return refuse("the verified runtime's account is not allowed for its service")
	}
	if req.GrantEnd.IsZero() {
		return refuse("the grant names no end, and this assertion lasts no longer than its grant")
	}
	now := time.Now()
	if m.Now != nil {
		now = m.Now()
	}
	issued := now.Unix()
	expires := min(issued+3600, req.GrantEnd.Unix())
	if expires <= issued {
		return refuse("the grant has no time left for a Google session token")
	}
	return googleSessionClaims{
		Issuer: value.Issuer, Audience: value.Audience, Subject: subject,
		IssuedAt: issued, Expires: expires, Account: req.Runtime,
	}, nil
}
