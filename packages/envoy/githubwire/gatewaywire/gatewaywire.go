// Package gatewaywire holds the wire contract between the secrets broker's airlock and the GitHub
// gateway: the headers a forwarded call and its answer carry, the delegation the airlock states for
// an agent's grant, and the gateway's own refusals.
package gatewaywire

import "errors"

// Encode is not built yet.
func Encode(Delegation) (string, error) { return "", errors.New("gatewaywire: Encode is not built") }

// Decode is not built yet.
func Decode(string) (Delegation, error) {
	return Delegation{}, errors.New("gatewaywire: Decode is not built")
}

const (
	DelegationHeader  = "Legion-Gateway-Delegation" // base64url, no padding, of a Delegation's JSON
	AccountHeader     = "Legion-Gateway-Account"    // a service caller's installation account on a repository-less route
	SourceHeader      = "Legion-Source"
	RefusalHeader     = "Legion-Gateway-Refusal"  // the gateway's own refusal code
	DegradedHeader    = "Legion-Gateway-Degraded" // "database" while the gateway's database is unreachable
	IdempotencyHeader = "Legion-Idempotency"      // "replayed", "resolved" or "outcome-unknown"
	// HeaderPrefix begins each header above that a command's request must not carry: the delegation
	// and the account are the airlock's to state, the refusal and degraded headers the gateway's.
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
