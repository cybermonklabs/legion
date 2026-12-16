// Package gatewaywire holds the wire contract between the secrets broker's airlock and the GitHub
// gateway: the headers a forwarded call and its answer carry, the delegation the airlock states for
// an agent's grant, and the gateway's own refusals.
package gatewaywire

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"
)

const (
	DelegationHeader  = "Legion-Gateway-Delegation" // base64url, no padding, of a Delegation's JSON
	AccountHeader     = "Legion-Gateway-Account"    // a service caller's installation account on a repository-less route
	SourceHeader      = "Legion-Source"
	RefusalHeader     = "Legion-Gateway-Refusal"  // the gateway's own refusal code
	DegradedHeader    = "Legion-Gateway-Degraded" // "database" while the gateway's database is unreachable
	IdempotencyHeader = "Legion-Idempotency"      // "replayed", "resolved" or "outcome-unknown"
	HopHeader         = "Legion-Gateway-Hop"      // a peer's forward to a key's owner; the owner serves it and never forwards it again
	// HeaderPrefix begins each header above that a command's request must not carry: the delegation
	// and the account are the airlock's to state, the refusal and degraded headers the gateway's,
	// and the hop a gateway peer's.
	HeaderPrefix = "Legion-Gateway-"
)

// Source says where the gateway's answer came from.
type Source string

const (
	SourceStore       Source = "store"       // the facts store
	SourceImmutable   Source = "immutable"   // a kept answer that cannot change; no request was made
	SourceRevalidated Source = "revalidated" // GitHub answered 304 to the current token's validator
	SourceGitHub      Source = "github"      // GitHub answered; charged unless JWT-paid
)

// Delegation is what the airlock states about the agent grant a forwarded call is made for.
type Delegation struct {
	Grant        string            `json:"grant"`
	Enrollment   string            `json:"enrollment"`
	Claim        string            `json:"claim,omitempty"`
	Issue        string            `json:"issue,omitempty"`
	Session      string            `json:"session,omitempty"`
	Runtime      string            `json:"runtime,omitempty"`
	Profile      string            `json:"profile"`      // the broker name, such as GITHUB_READ
	Source       string            `json:"source"`       // the stored github-app secret the profile is cut from
	Account      string            `json:"account"`      // lowercase login of the installation the call is for
	Repositories []string          `json:"repositories"` // lowercase "owner/name" of Account, sorted; null is every repository
	Permissions  map[string]string `json:"permissions"`  // the profile's, before the broker cuts them to the installation's
}

// maxRepositories is the most repositories a delegation names. The broker holds a GitHub profile
// to at most 100 (githubname.MaxNarrowedRepositories), so a longer list is no delegation the
// airlock states.
const maxRepositories = 500

// Encode is the value of DelegationHeader for d: its JSON, in base64url with no padding. It
// refuses a delegation Decode refuses, so the airlock never states one the gateway turns away.
func Encode(d Delegation) (string, error) {
	if err := check(d); err != nil {
		return "", err
	}
	raw, err := json.Marshal(d)
	if err != nil {
		return "", fmt.Errorf("gatewaywire: encode the delegation: %w", err)
	}
	return base64.RawURLEncoding.EncodeToString(raw), nil
}

// Decode reads a value of DelegationHeader: base64url with no padding of one JSON object of
// Delegation's fields and no other. It refuses an empty grant, profile, source or account, a
// permission at a level other than read, write or admin, a repository that is not "account/name"
// of Account (compared without regard to case, as GitHub compares a login), and more than
// 500 repositories, each refusal naming the field. Repositories null stays nil, every
// repository; an empty list stays empty, none.
func Decode(s string) (Delegation, error) {
	raw, err := base64.RawURLEncoding.DecodeString(s)
	if err != nil {
		return Delegation{}, fmt.Errorf("gatewaywire: the delegation is not base64url with no padding: %w", err)
	}
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	var d Delegation
	if err := decoder.Decode(&d); err != nil {
		return Delegation{}, fmt.Errorf("gatewaywire: the delegation is no JSON object of a delegation's fields: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return Delegation{}, errors.New("gatewaywire: the delegation holds more than one JSON value")
	}
	if err := check(d); err != nil {
		return Delegation{}, err
	}
	return d, nil
}

// check is the one rule Encode and Decode hold a delegation to.
func check(d Delegation) error {
	for _, field := range []struct{ name, value string }{
		{"grant", d.Grant}, {"profile", d.Profile}, {"source", d.Source}, {"account", d.Account},
	} {
		if field.value == "" {
			return fmt.Errorf("gatewaywire: the delegation's %s is empty", field.name)
		}
	}
	for _, permission := range slices.Sorted(maps.Keys(d.Permissions)) {
		switch level := d.Permissions[permission]; level {
		case "read", "write", "admin":
		default:
			return fmt.Errorf("gatewaywire: the delegation's permissions hold %s at %q, and a level is read, write or admin", permission, level)
		}
	}
	if len(d.Repositories) > MaxRepositories {
		return fmt.Errorf("gatewaywire: the delegation's repositories name %d, more than %d", len(d.Repositories), MaxRepositories)
	}
	for _, repository := range d.Repositories {
		account, name, ok := strings.Cut(repository, "/")
		if !ok || !strings.EqualFold(account, d.Account) || name == "" || strings.Contains(name, "/") {
			return fmt.Errorf("gatewaywire: the delegation's repositories hold %q, which is no account/name of %s", repository, d.Account)
		}
	}
	return nil
}

// Refusal is the JSON body of every answer the gateway makes itself, in GitHub's error shape so gh
// prints it.
type Refusal struct {
	Message string `json:"message"`
	Code    string `json:"code"`
}

// The gateway's refusal codes, each with the HTTP status it answers.
const (
	RefusalUnauthenticated      = "GATEWAY_UNAUTHENTICATED"         // 401
	RefusalDelegationRefused    = "GATEWAY_DELEGATION_REFUSED"      // 403: a delegation from a caller that may not delegate, or one that does not decode
	RefusalSourceNotServed      = "GATEWAY_SOURCE_NOT_SERVED"       // 403
	RefusalRepositoryOutOfScope = "GATEWAY_REPOSITORY_OUT_OF_SCOPE" // 403
	RefusalPermissionNotHeld    = "GATEWAY_PERMISSION_NOT_HELD"     // 403: the answer's accepted permissions are not the caller's
	RefusalPermissionsUnknown   = "GATEWAY_PERMISSIONS_UNKNOWN"     // 403: the answer named none, and the caller holds less than the installation
	RefusalReadOnlyGrant        = "GATEWAY_READ_ONLY_GRANT"         // 403: a write from a grant whose permissions are all read
	RefusalAppRoute             = "GATEWAY_APP_ROUTE"               // 403
	RefusalPathRefused          = "GATEWAY_PATH_REFUSED"            // 400
	RefusalUnknownInstallation  = "GATEWAY_UNKNOWN_INSTALLATION"    // 404
	RefusalHeld                 = "GATEWAY_HELD"                    // 429, with Retry-After: GitHub's secondary limit holds the installation past the call's deadline
	RefusalUpstreamUnreachable  = "GATEWAY_UPSTREAM_UNREACHABLE"    // 502
)
