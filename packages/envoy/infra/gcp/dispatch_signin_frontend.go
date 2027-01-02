package gcp

import (
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/dispatch/roles"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/internal/weborigin"
)

const (
	dispatchSignInFrontendPort       = 443
	dispatchSignInFrontendTLSPort    = 8443
	dispatchSignInFrontendStatusPort = 8444
	dispatchSignInFrontendTLSVolume  = "signin-frontend-tls"
	dispatchSignInFrontendTLSDir     = "/var/run/secrets/signin-frontend-tls"
	dispatchSignInFrontendSecretKey  = "DISPATCH_SIGNIN_FRONTEND_CLIENT_SECRET"
	dispatchSignInFrontendTLSReload  = "5m"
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

type dispatchSignInFrontend struct {
	name, issuer, clientID, group, origin string
	clientSecret                          dispatchSecretKey
	tlsSecretName, tlsImage               string
	allowNamespaces                       []string
	replicas                              int
}

func dispatchSignInFrontendSeededInput(f *DispatchSignInFrontendArgs) (string, bool) {
	if f == nil {
		return "", false
	}
	for _, value := range []struct{ input, value string }{
		{"signInFrontend.name", f.Name},
		{"signInFrontend.issuer", f.Issuer},
		{"signInFrontend.clientId", f.ClientId},
		{"signInFrontend.clientSecretName", f.ClientSecretName},
		{"signInFrontend.clientSecretKey", f.ClientSecretKey},
		{"signInFrontend.group", f.Group},
		{"signInFrontend.origin", f.Origin},
		{"signInFrontend.tlsSecretName", f.TlsSecretName},
		{"signInFrontend.tlsImage", f.TlsImage},
	} {
		if bus.HoldsSeed(value.value) {
			return value.input, true
		}
	}
	for i, namespace := range f.AllowNamespaces {
		if bus.HoldsSeed(namespace) {
			return fmt.Sprintf("signInFrontend.allowNamespaces[%d]", i), true
		}
	}
	return "", false
}

func newDispatchSignInFrontend(args *DispatchArgs, s dispatchSettings, taken []dispatchAddress) (*dispatchSignInFrontend, error) {
	f := args.SignInFrontend
	if f == nil {
		return nil, nil
	}
	if !f.StagingOnly {
		return nil, core.InputErrorf("signInFrontend.stagingOnly", "signInFrontend.stagingOnly must be true: signInFrontend is for a staging deployment's test persons only, since every login its issuer issues in its group signs in to Dispatch as a person; never set signInFrontend on a production deployment")
	}
	if len(s.roles) == 0 {
		return nil, core.InputErrorf("signInFrontend", "signInFrontend needs roles: it renders a Deployment that runs api alone beside the role entries, and without roles the single app's Deployment is the only one")
	}
	if s.iap {
		return nil, core.InputErrorf("signInFrontend", "signInFrontend is refused beside iapAudience: behind the IAP door Identity-Aware Proxy signs every person in, and the sign-in frontend would sign people in without it")
	}
	if err := refuseDispatchSignInFrontendName(f.Name, s); err != nil {
		return nil, err
	}
	if err := refuseDispatchSignInFrontendIssuer(args, f.Issuer); err != nil {
		return nil, err
	}
	for _, value := range []struct{ input, value, what string }{
		{"clientId", f.ClientId, "the issuer's client for the sign-in frontend"},
		{"group", f.Group, "the group the issuer's tokens must name, which the sign-in frontend admits alone"},
	} {
		if strings.TrimSpace(value.value) == "" {
			return nil, core.InputErrorf("signInFrontend."+value.input, "signInFrontend.%s is required: it is %s", value.input, value.what)
		}
	}
	clientSecret, err := newDispatchSignInFrontendSecret(f, s)
	if err != nil {
		return nil, err
	}
	origin, err := weborigin.Parse(f.Origin)
	if err != nil {
		return nil, core.InputErrorf("signInFrontend.origin", "signInFrontend.origin: %w", err)
	}
	if origin.Scheme != "https" {
		return nil, core.InputErrorf("signInFrontend.origin", "signInFrontend.origin must be an https origin: the session cookie, the sign-in and the issuer's callback need TLS at it, which the TLS container serves")
	}
	if err := refuseDispatchSharedHost("signInFrontend.origin", "signInFrontend.origin", origin, taken, dispatchOwnHost); err != nil {
		return nil, err
	}
	if !dnsSubdomain(f.TlsSecretName) {
		return nil, core.InputErrorf("signInFrontend.tlsSecretName", "signInFrontend.tlsSecretName %q must be a DNS subdomain: the kubernetes.io/tls Secret that holds the origin's certificate", f.TlsSecretName)
	}
	if f.TlsSecretName == s.dispatchSecretName() {
		return nil, core.InputErrorf("signInFrontend.tlsSecretName", "signInFrontend.tlsSecretName %q is the Secret that the component writes, which holds no certificate: name the kubernetes.io/tls Secret of the origin's certificate", f.TlsSecretName)
	}
	if !imageRule.MatchString(f.TlsImage) {
		return nil, core.InputErrorf("signInFrontend.tlsImage", "signInFrontend.tlsImage %q must be pinned by digest, as <name>@sha256:<64 lowercase hex digits>", f.TlsImage)
	}
	if len(f.AllowNamespaces) == 0 {
		return nil, core.InputErrorf("signInFrontend.allowNamespaces", "signInFrontend.allowNamespaces must name at least one namespace: its pods are the only ones the sign-in frontend's NetworkPolicy admits, and a policy with no peer admits nobody")
	}
	for i, namespace := range f.AllowNamespaces {
		if !dnsLabel(namespace) {
			return nil, core.InputErrorf("signInFrontend.allowNamespaces", "signInFrontend.allowNamespaces[%d] %q must be a DNS label", i, namespace)
		}
	}
	replicas, err := dispatchReplicas("signInFrontend.replicas", f.Replicas, defaultDispatchReplicas)
	if err != nil {
		return nil, err
	}
	if err := refuseAboveInt32(func(format string, a ...any) error {
		return core.InputErrorf("signInFrontend.replicas", "signInFrontend.%s", fmt.Sprintf(format, a...))
	}, "replicas", replicas); err != nil {
		return nil, err
	}
	return &dispatchSignInFrontend{
		name: f.Name, issuer: f.Issuer, clientID: f.ClientId, group: f.Group, origin: origin.String(),
		clientSecret: clientSecret, tlsSecretName: f.TlsSecretName, tlsImage: f.TlsImage,
		allowNamespaces: slices.Clone(f.AllowNamespaces), replicas: replicas,
	}, nil
}

func refuseDispatchSignInFrontendName(name string, s dispatchSettings) error {
	if !dnsLabel(name) {
		return core.InputErrorf("signInFrontend.name", "signInFrontend.name %q must be a DNS label", name)
	}
	reserved := []string{s.hostname, s.hostname + "-listener", s.hostname + "-tailnet", dispatchMergeWindowName(s), dispatchMigrateJobName(s)}
	for _, entry := range s.roles {
		reserved = append(reserved, entry.name)
	}
	if slices.Contains(reserved, name) {
		return core.InputErrorf("signInFrontend.name", "signInFrontend.name %q is the name of another workload of the component: hostname, a role entry, <hostname>-listener, <hostname>-tailnet, the merge window and migrate-<hostname> are taken", name)
	}
	return nil
}

func refuseDispatchSignInFrontendIssuer(args *DispatchArgs, issuer string) error {
	const input = "signInFrontend.issuer"
	if !issuerURL(issuer) {
		return core.InputErrorf(input, "signInFrontend.issuer %q must be an https URL with a host and no user, query or fragment: the OpenID Connect issuer of the test persons' logins", issuer)
	}
	if err := oidc.IssuerRefusal(input, issuer); err != nil {
		return core.InputErrorf(input, "%w", err)
	}
	parsed, _ := url.Parse(issuer)
	host := strings.ToLower(parsed.Hostname())
	switch {
	case host == "accounts.google.com":
		return core.InputErrorf(input, "signInFrontend.issuer %q is Google's, the issuer the api entry signs people in with: the sign-in frontend takes an issuer of test persons' logins alone, never one that issues a real person's login", issuer)
	case host == "googleapis.com" || strings.HasSuffix(host, ".googleapis.com"):
		return core.InputErrorf(input, "signInFrontend.issuer %q is one of Google's workload issuers, whose tokens name service accounts and pods: no agent, pod or service account may sign in as a person", issuer)
	}
	others := []struct{ input, value string }{{"agentSecretsUrl", args.AgentSecretsUrl}, {"brokerUrl", args.BrokerUrl}}
	if named, err := oidc.ParseNamedIssuers("oidcIssuer", args.OidcIssuer); err == nil {
		for _, entry := range named {
			others = append(others, struct{ input, value string }{"oidcIssuer", entry.URL})
		}
	}
	for _, other := range others {
		if other.value == "" {
			continue
		}
		if u, err := url.Parse(other.value); err == nil && strings.EqualFold(u.Hostname(), host) {
			return core.InputErrorf(input, "signInFrontend.issuer %q is on the host of %s, whose tokens name agents, pods or service accounts: no agent, pod or broker token may sign in as a person", issuer, other.input)
		}
	}
	return nil
}

func newDispatchSignInFrontendSecret(f *DispatchSignInFrontendArgs, s dispatchSettings) (dispatchSecretKey, error) {
	named := dispatchSecretKey{f.ClientSecretName, f.ClientSecretKey}
	switch {
	case f.ClientSecret != nil && named.set():
		return dispatchSecretKey{}, core.InputErrorf("signInFrontend.clientSecret", "signInFrontend.clientSecret cannot be set beside signInFrontend.clientSecretName and signInFrontend.clientSecretKey: give the client's secret inline, or name the Secret that holds it")
	case f.ClientSecret == nil && !named.set():
		return dispatchSecretKey{}, core.InputErrorf("signInFrontend.clientSecret", "signInFrontend.clientSecret is required: give the client's secret inline, or name the Secret that holds it with signInFrontend.clientSecretName and signInFrontend.clientSecretKey")
	}
	return newDispatchNamedSecret("signInFrontend.clientSecretName", "signInFrontend.clientSecretKey", named,
		dispatchSecretKey{s.dispatchSecretName(), dispatchSignInFrontendSecretKey})
}

var dispatchSignInFrontendUnrendered = [...]string{"DISPATCH_COMMAND_BAR_MODEL_", "DISPATCH_DECISION_MODEL"}

func (f *dispatchSignInFrontend) env(base corev1.EnvVarArray, signIn, served [2]int, budget dispatchConnectionBudget) (corev1.EnvVarArray, error) {
	env := slices.Concat(base[:signIn[0]], corev1.EnvVarArray{
		secretEnv("DISPATCH_SIGNIN_CLIENT_SECRET", f.clientSecret.name, f.clientSecret.key),
		valueEnv("DISPATCH_SIGNIN_ISSUER", f.issuer),
		valueEnv("DISPATCH_SIGNIN_CLIENT_ID", f.clientID),
		valueEnv("DISPATCH_SIGNIN_GROUP", f.group),
		valueEnv("DISPATCH_SIGNIN_SECONDARY", "true"),
	}, base[signIn[1]:served[0]], corev1.EnvVarArray{valueEnv("DISPATCH_SERVED_ORIGINS", f.origin)}, base[served[1]:])
	rendered := make(corev1.EnvVarArray, 0, len(env))
	for _, setting := range env {
		args, ok := setting.(corev1.EnvVarArgs)
		name, named := args.Name.(pulumi.String)
		if !ok || !named {
			return nil, fmt.Errorf("signInFrontend: a setting of the api entry has no plain name (%T), so the component cannot tell whether it starts the change planner", setting)
		}
		if !slices.ContainsFunc(dispatchSignInFrontendUnrendered[:], func(prefix string) bool { return strings.HasPrefix(string(name), prefix) }) {
			rendered = append(rendered, setting)
		}
	}
	return dispatchRoleEnv(rendered, dispatchRole{roles: roles.Set(roles.API)}, budget), nil
}

func (f *dispatchSignInFrontend) tls() (corev1.ContainerArgs, corev1.VolumeArgs) {
	container := corev1.ContainerArgs{
		Name: pulumi.String("tls"), Image: pulumi.String(f.tlsImage),
		Args: pulumi.ToStringArray([]string{
			"server",
			"--listen=0.0.0.0:" + strconv.Itoa(dispatchSignInFrontendTLSPort),
			"--target=127.0.0.1:8766",
			"--cert=" + dispatchSignInFrontendTLSDir + "/tls.crt",
			"--key=" + dispatchSignInFrontendTLSDir + "/tls.key",
			"--disable-authentication",
			"--timed-reload=" + dispatchSignInFrontendTLSReload,
			"--status=http://0.0.0.0:" + strconv.Itoa(dispatchSignInFrontendStatusPort),
		}),
		Ports:     corev1.ContainerPortArray{corev1.ContainerPortArgs{Name: pulumi.String("https"), ContainerPort: pulumi.Int(dispatchSignInFrontendTLSPort)}},
		Resources: resources("100m", "128Mi"),
		VolumeMounts: corev1.VolumeMountArray{corev1.VolumeMountArgs{
			Name: pulumi.String(dispatchSignInFrontendTLSVolume), MountPath: pulumi.String(dispatchSignInFrontendTLSDir), ReadOnly: pulumi.Bool(true),
		}},
		ReadinessProbe: &corev1.ProbeArgs{
			HttpGet:       &corev1.HTTPGetActionArgs{Path: pulumi.String("/_status"), Port: pulumi.Int(dispatchSignInFrontendStatusPort)},
			PeriodSeconds: pulumi.Int(5), TimeoutSeconds: pulumi.Int(3), FailureThreshold: pulumi.Int(3),
		},
		SecurityContext: &corev1.SecurityContextArgs{
			RunAsNonRoot: pulumi.Bool(true), AllowPrivilegeEscalation: pulumi.Bool(false), ReadOnlyRootFilesystem: pulumi.Bool(true),
			Capabilities: &corev1.CapabilitiesArgs{Drop: pulumi.StringArray{pulumi.String("ALL")}},
		},
	}
	volume := corev1.VolumeArgs{Name: pulumi.String(dispatchSignInFrontendTLSVolume), Secret: &corev1.SecretVolumeSourceArgs{
		SecretName: pulumi.String(f.tlsSecretName),
		Items: corev1.KeyToPathArray{
			corev1.KeyToPathArgs{Key: pulumi.String("tls.crt"), Path: pulumi.String("tls.crt")},
			corev1.KeyToPathArgs{Key: pulumi.String("tls.key"), Path: pulumi.String("tls.key")},
		},
	}}
	return container, volume
}
