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
	ClientID             string `pulumi:"clientId"`
	Audience             string `pulumi:"audience"`
	GoogleServiceAccount string `pulumi:"googleServiceAccount"`
}

func (i *TailnetIdentityArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "TailnetIdentity")
}

const gkeServiceAccountAnnotation = "iam.gke.io/gcp-service-account"

var googleServiceAccountRule = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]@[a-z][a-z0-9-]{4,28}[a-z0-9]\.iam\.gserviceaccount\.com$`)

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
	if !googleServiceAccountRule.MatchString(i.GoogleServiceAccount) {
		return core.InputErrorf("tailnetIdentity.googleServiceAccount", "tailnetIdentity.googleServiceAccount must be <account>@<project>.iam.gserviceaccount.com with valid Google IAM account and project ids")
	}
	return nil
}

func tailnetIdentityAccountMeta(meta *metav1.ObjectMetaArgs, i *TailnetIdentityArgs) *metav1.ObjectMetaArgs {
	if i == nil {
		return meta
	}
	return googleAccountMeta(meta, i.GoogleServiceAccount)
}

func googleAccountMeta(meta *metav1.ObjectMetaArgs, account string) *metav1.ObjectMetaArgs {
	if account != "" {
		meta.Annotations = pulumi.StringMap{gkeServiceAccountAnnotation: pulumi.String(account)}
	}
	return meta
}
