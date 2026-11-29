package gcp

import (
	"regexp"
	"strings"
	"unicode"

	"github.com/pulumi/pulumi-go-provider/infer"

	"github.com/sjawhar/envoy/infra/core"
)

// TailnetIdentityArgs names the Tailscale federated identity and the Google service account
// whose identity token the pod exchanges to join the tailnet. These fields are plain strings:
// none admits a node by itself. Only a workload the Google account trusts can get its token.
// Plain inputs let the component refuse bad values at preview, before registering anything.
type TailnetIdentityArgs struct {
	// ClientID is the bare Tailscale client id. The component adds the ephemeral and
	// preauthorized attributes itself, so a consumer cannot turn either off with '?' or '&'.
	ClientID string `pulumi:"clientId"`
	// Audience is the audience Tailscale trusts. The pod requests its token for this exact
	// value, which must be nonempty and contain no whitespace or control characters.
	Audience string `pulumi:"audience"`
	// GoogleServiceAccount is the email of a project-owned IAM service account. GKE uses
	// it to obtain the token, so a person's address or a Compute Engine default account
	// does not satisfy this input.
	GoogleServiceAccount string `pulumi:"googleServiceAccount"`
}

// Annotate names the type gcp:TailnetIdentity in the schema, for the reason NATSUserArgs's gives.
func (i *TailnetIdentityArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "TailnetIdentity")
}

// tailnetGoogleServiceAccountRule checks Google's IAM account and project ids. Each is 6 to 30
// characters, starts with a lowercase letter, ends with a lowercase letter or digit, and permits
// only lowercase letters, digits and hyphens in between.
var tailnetGoogleServiceAccountRule = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z][a-z0-9-]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`)

// resolveTailnetIdentity checks that the supplied identifiers can be used verbatim. Nil leaves
// the identity unset, so the caller can use the auth-key Secret instead.
func resolveTailnetIdentity(i *TailnetIdentityArgs) (*TailnetIdentityArgs, error) {
	if i == nil {
		return nil, nil
	}
	spaceOrControl := func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }
	if i.ClientID == "" || strings.ContainsAny(i.ClientID, "?&") || strings.ContainsFunc(i.ClientID, spaceOrControl) {
		return nil, core.InputErrorf("tailnetIdentity.clientId", "tailnetIdentity.clientId must be nonempty and contain no whitespace, control characters, '?' or '&'")
	}
	if i.Audience == "" || strings.ContainsFunc(i.Audience, spaceOrControl) {
		return nil, core.InputErrorf("tailnetIdentity.audience", "tailnetIdentity.audience must be nonempty and contain no whitespace or control characters")
	}
	if !tailnetGoogleServiceAccountRule.MatchString(i.GoogleServiceAccount) {
		return nil, core.InputErrorf("tailnetIdentity.googleServiceAccount", "tailnetIdentity.googleServiceAccount must be <account>@<project>.iam.gserviceaccount.com with valid Google IAM account and project ids")
	}
	return i, nil
}
