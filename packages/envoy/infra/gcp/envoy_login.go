package gcp

import (
	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/nats"
)

const envoyLoginType = "envoy-infra:gcp:EnvoyLogin"

// EnvoyLoginArgs are the inputs of gcp:EnvoyLogin. Kubeconfig or GkeCluster names the cluster, as on
// gcp:ClusteredNatsHub, and NativeNatsUrls is empty where the hub has one set of servers.
//
// AuthCallout is the hub's own input of that name, and LoginUser the entry of the hub's users that its
// serviceUser names: give both the same values as the hub. Exactly one of Cipher and SignInService is set.
// SecretName is a Secret that the operator makes, and the component never reads what is in it. Settings
// are the program's settings that no other input gives, each by its name.
type EnvoyLoginArgs struct {
	Kubeconfig        pulumi.StringInput            `pulumi:"kubeconfig,optional" provider:"secret"`
	GkeCluster        *ClusteredHubGkeClusterArgs   `pulumi:"gkeCluster,optional"`
	Namespace         string                        `pulumi:"namespace"`
	Name              string                        `pulumi:"name"`
	Image             string                        `pulumi:"image"`
	NatsUrls          pulumi.StringArrayInput       `pulumi:"natsUrls"`
	NativeNatsUrls    pulumi.StringArrayInput       `pulumi:"nativeNatsUrls,optional"`
	NatsAudience      string                        `pulumi:"natsAudience"`
	AuthCallout       nats.AuthCalloutArgs          `pulumi:"authCallout"`
	LoginUser         NATSUserArgs                  `pulumi:"loginUser"`
	Cipher            *EnvoyLoginCipherArgs         `pulumi:"cipher,optional"`
	SignInService     *EnvoyLoginSignInServiceArgs  `pulumi:"signInService,optional"`
	DatabaseId        string                        `pulumi:"databaseId,optional"`
	SecretName        string                        `pulumi:"secretName"`
	Settings          map[string]pulumi.StringInput `pulumi:"settings"`
	RoutesNamespaces  []string                      `pulumi:"routesNamespaces,optional"`
	Replicas          *int                          `pulumi:"replicas,optional"`
	Cpu               *string                       `pulumi:"cpu,optional"`
	Memory            *string                       `pulumi:"memory,optional"`
	MetricsNamespaces []string                      `pulumi:"metricsNamespaces,optional"`
}

// EnvoyLoginCipherArgs is the broker that the program asks about tokens (core.EnvoyLoginCipher).
type EnvoyLoginCipherArgs struct {
	Url              string   `pulumi:"url"`
	PublicUrl        string   `pulumi:"publicUrl"`
	Audience         string   `pulumi:"audience"`
	ExchangeAudience string   `pulumi:"exchangeAudience"`
	Accounts         []string `pulumi:"accounts"`
}

// Annotate names the type in the schema.
func (c *EnvoyLoginCipherArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "EnvoyLoginCipher") }

// EnvoyLoginSignInServiceArgs is the service that answers about tokens where there is no Cipher.
type EnvoyLoginSignInServiceArgs struct {
	Url      string `pulumi:"url"`
	Audience string `pulumi:"audience"`
}

// Annotate names the type in the schema.
func (s *EnvoyLoginSignInServiceArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "EnvoyLoginSignInService")
}

// EnvoyLogin is the login of the NATS hub, envoy-login, on GKE. ServiceAccount is the account with which
// it signs in at the hub and asks about tokens, and it follows from Namespace and Name alone.
type EnvoyLogin struct {
	pulumi.ResourceState
	ServiceAccount pulumi.StringOutput `pulumi:"serviceAccount"`
}

func newEnvoyLoginSettings(args *EnvoyLoginArgs) (struct{}, error) { return struct{}{}, nil }

func NewEnvoyLogin(ctx *pulumi.Context, name string, args *EnvoyLoginArgs, opts ...pulumi.ResourceOption) (*EnvoyLogin, error) {
	comp := &EnvoyLogin{}
	return comp, ctx.RegisterComponentResource(envoyLoginType, name, comp, opts...)
}
