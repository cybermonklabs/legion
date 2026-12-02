package gcp

import (
	"regexp"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	metav1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/meta/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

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

// gkeServiceAccountAnnotation is the Kubernetes ServiceAccount annotation that names the Google
// service account GKE's metadata server gives that account's pods the tokens of (Workload Identity
// Federation for GKE).
const gkeServiceAccountAnnotation = "iam.gke.io/gcp-service-account"

// tailnetGoogleServiceAccountRule checks Google's IAM account and project ids. Each is 6 to 30
// characters, starts with a lowercase letter, ends with a lowercase letter or digit, and permits
// only lowercase letters, digits and hyphens in between.
var tailnetGoogleServiceAccountRule = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z][a-z0-9-]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`)

// tailnetIdentitySeedFields are the identity's plain strings by their input paths, for a
// component's seed check, as calloutSeedFields gives the callout's; none for no identity.
func tailnetIdentitySeedFields(i *TailnetIdentityArgs) []struct{ path, value string } {
	if i == nil {
		return nil
	}
	return []struct{ path, value string }{
		{"tailnetIdentity.clientId", i.ClientID},
		{"tailnetIdentity.audience", i.Audience},
		{"tailnetIdentity.googleServiceAccount", i.GoogleServiceAccount},
	}
}

// checkTailnetIdentity refuses an identity whose identifiers cannot be used verbatim, each as a
// core.InputError naming the field's path. Nil is no identity, the key mode, and passes.
func checkTailnetIdentity(i *TailnetIdentityArgs) error {
	if i == nil {
		return nil
	}
	if i.ClientID == "" || strings.ContainsAny(i.ClientID, "?&") || holdsSpaceOrControl(i.ClientID) {
		return core.InputErrorf("tailnetIdentity.clientId", "tailnetIdentity.clientId must be nonempty and contain no whitespace, control characters, '?' or '&'")
	}
	if i.Audience == "" || holdsSpaceOrControl(i.Audience) {
		return core.InputErrorf("tailnetIdentity.audience", "tailnetIdentity.audience must be nonempty and contain no whitespace or control characters")
	}
	if !tailnetGoogleServiceAccountRule.MatchString(i.GoogleServiceAccount) {
		return core.InputErrorf("tailnetIdentity.googleServiceAccount", "tailnetIdentity.googleServiceAccount must be <account>@<project>.iam.gserviceaccount.com with valid Google IAM account and project ids")
	}
	return nil
}

// tailnetIdentityAccountMeta is meta, a tailnet node's ServiceAccount's metadata, with the
// identity's Google service account in gkeServiceAccountAnnotation, so GKE gives the node's pods
// that account's tokens; meta unchanged without an identity, as the key mode renders it.
func tailnetIdentityAccountMeta(meta *metav1.ObjectMetaArgs, i *TailnetIdentityArgs) *metav1.ObjectMetaArgs {
	if i != nil {
		meta.Annotations = pulumi.StringMap{gkeServiceAccountAnnotation: pulumi.String(i.GoogleServiceAccount)}
	}
	return meta
}
