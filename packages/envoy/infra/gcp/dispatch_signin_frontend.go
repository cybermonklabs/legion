package gcp

import (
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
)

// DispatchSignInFrontendArgs are signInFrontend's terms: a second Deployment of the api role that
// signs people in through an OpenID Connect issuer other than Google, for a staging deployment's
// test persons, and serves its own https origin through a TLS container in its pods.
type DispatchSignInFrontendArgs struct {
	Name             string             `pulumi:"name"`
	StagingOnly      bool               `pulumi:"stagingOnly"`
	Issuer           string             `pulumi:"issuer"`
	ClientId         string             `pulumi:"clientId"`
	ClientSecret     pulumi.StringInput `pulumi:"clientSecret,optional" provider:"secret"`
	ClientSecretName string             `pulumi:"clientSecretName,optional"`
	ClientSecretKey  string             `pulumi:"clientSecretKey,optional"`
	Group            string             `pulumi:"group"`
	Origin           string             `pulumi:"origin"`
	TlsSecretName    string             `pulumi:"tlsSecretName"`
	TlsImage         string             `pulumi:"tlsImage"`
	AllowNamespaces  []string           `pulumi:"allowNamespaces"`
	Replicas         *int               `pulumi:"replicas,optional"`
}

// Annotate names the type gcp:DispatchSignInFrontend in the schema, for the reason NATSUserArgs's
// gives, and describes its fields.
func (f *DispatchSignInFrontendArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "DispatchSignInFrontend")
	a.Describe(&f.Name, "The name of the Deployment, Service and NetworkPolicy of the sign-in frontend, and the app label of its pods. A DNS label of no other workload of the component.")
	a.Describe(&f.StagingOnly, "Must be true: the sign-in frontend is for a staging deployment's test persons only, and the component refuses it otherwise.")
	a.Describe(&f.Issuer, "DISPATCH_SIGNIN_ISSUER of the sign-in frontend: the https URL of an OpenID Connect issuer that issues test persons' logins only. Google's issuer, Google's workload issuers and the issuers of oidcIssuer, agentSecretsUrl and brokerUrl are refused.")
	a.Describe(&f.ClientId, "DISPATCH_SIGNIN_CLIENT_ID of the sign-in frontend: the issuer's client for it.")
	a.Describe(&f.ClientSecret, "The client's secret, which the component writes to its Secret <hostname>-dispatch. Give this, or clientSecretName and clientSecretKey.")
	a.Describe(&f.ClientSecretName, "The existing Secret that holds the client's secret, set together with clientSecretKey.")
	a.Describe(&f.ClientSecretKey, "The key of clientSecretName that holds the client's secret.")
	a.Describe(&f.Group, "DISPATCH_SIGNIN_GROUP of the sign-in frontend: the group the issuer's tokens must name for a login to sign in.")
	a.Describe(&f.Origin, "The sign-in frontend's https origin, its DISPATCH_SERVED_ORIGINS, on a host of none of Dispatch's other addresses. The issuer's client takes <origin>/auth/callback as its redirect URI.")
	a.Describe(&f.TlsSecretName, "The existing kubernetes.io/tls Secret in Dispatch's namespace whose tls.crt and tls.key the TLS container serves the origin with, such as a cert-manager Certificate's Secret.")
	a.Describe(&f.TlsImage, "The ghostunnel image of the TLS container, pinned by digest.")
	a.Describe(&f.AllowNamespaces, "The namespaces whose pods may reach the sign-in frontend's Service. At least one.")
	a.Describe(&f.Replicas, "The sign-in frontend's replicas. 1 when unset.")
}
