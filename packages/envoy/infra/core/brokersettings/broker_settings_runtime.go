package brokersettings

import (
	"cmp"
	"encoding/json"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityaws "github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/oidc"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	signInDeviceAudienceSetting   = "BROKER_SIGNIN_DEVICE_AUDIENCE"
	signInWorkspaceDomainsSetting = "BROKER_SIGNIN_WORKSPACE_DOMAINS"
	signInSessionSecondsSetting   = "BROKER_SIGNIN_SESSION_SECONDS"
)

// BrokerSignInArgs holds the shared sign-in options and the cloud's secret version reference.
type BrokerSignInArgs[SecretVersion any] struct {
	Issuer           string        `pulumi:"issuer"`
	ClientID         string        `pulumi:"clientId"`
	Domain           string        `pulumi:"domain"`
	SecretVersion    SecretVersion `pulumi:"secretVersion"`
	DeviceAudience   string        `pulumi:"deviceAudience,optional"`
	WorkspaceDomains []string      `pulumi:"workspaceDomains,optional"`
	SessionSeconds   *int          `pulumi:"sessionSeconds,optional"`
}

// Runtime binds the sign-in options to the path where the cloud mounts the client secret.
func (a BrokerSignInArgs[SecretVersion]) Runtime(secretFile string, legacyEnvironment map[string]string) *BrokerSignIn {
	return &BrokerSignIn{
		Issuer: a.Issuer, ClientID: a.ClientID, Domain: a.Domain, SecretFile: secretFile,
		DeviceAudience: a.DeviceAudience, WorkspaceDomains: a.WorkspaceDomains, SessionSeconds: a.SessionSeconds,
		LegacyEnvironment: legacyEnvironment,
	}
}

// IsSignInOptionSetting reports whether a legacy environment entry configures a typed sign-in option.
func IsSignInOptionSetting(name string) bool {
	switch name {
	case signInDeviceAudienceSetting, signInWorkspaceDomainsSetting, signInSessionSecondsSetting:
		return true
	default:
		return false
	}
}

// BrokerSignIn holds the shared browser sign-in settings and the path of its mounted secret.
type BrokerSignIn struct {
	Issuer, ClientID, Domain, SecretFile string
	DeviceAudience                       string
	WorkspaceDomains                     []string
	SessionSeconds                       *int
	LegacyEnvironment                    map[string]string
}

// Check validates browser sign-in configuration without opening the mounted secret.
func (s BrokerSignIn) Check() error {
	return s.environment(nil)
}

func (s BrokerSignIn) environment(env map[string]string) error {
	u, err := url.Parse(s.Issuer)
	if err != nil || u.Scheme != "https" || u.Hostname() == "" || u.User != nil || u.ForceQuery || u.RawQuery != "" || strings.Contains(s.Issuer, "#") {
		return core.InputErrorf("signIn", "sign-in needs an HTTPS issuer without credentials, a query or a fragment")
	}
	if err := oidc.IssuerRefusal("signIn.issuer", s.Issuer); err != nil {
		return core.InputErrorf("signIn", "%v", err)
	}
	_, validDomain := oidc.WorkspaceDomainALabel(s.Domain)
	if s.ClientID == "" || !brokerWord(s.ClientID) || !validDomain || s.SecretFile == "" {
		return core.InputErrorf("signIn", "sign-in needs a client ID, Workspace domain and mounted client secret")
	}
	sessionSeconds := s.LegacyEnvironment[signInSessionSecondsSetting]
	if s.SessionSeconds != nil {
		sessionSeconds = strconv.Itoa(*s.SessionSeconds)
	}
	if sessionSeconds != "" {
		seconds, err := strconv.Atoi(sessionSeconds)
		if err != nil || seconds < 1 || seconds > 86400 {
			return core.InputErrorf("signIn.sessionSeconds", "the sign-in session must last between 1 and 86400 seconds")
		}
	}
	domains := s.WorkspaceDomains
	workspaceDomains := s.LegacyEnvironment[signInWorkspaceDomainsSetting]
	if len(domains) != 0 {
		workspaceDomains = strings.Join(domains, ",")
	} else if raw := strings.TrimSpace(workspaceDomains); raw != "" {
		domains = strings.Split(raw, ",")
	}
	for _, domain := range domains {
		if _, ok := oidc.WorkspaceDomainALabel(strings.TrimSpace(domain)); !ok {
			return core.InputErrorf("signIn.workspaceDomains", "give a valid Google Workspace domain for each entry")
		}
	}
	deviceAudience := cmp.Or(s.DeviceAudience, s.LegacyEnvironment[signInDeviceAudienceSetting])
	if !brokerWord(deviceAudience) {
		return core.InputErrorf("signIn.deviceAudience", "give one device audience")
	}
	if env == nil {
		return nil
	}
	for name, value := range map[string]string{
		"BROKER_SIGNIN_ISSUER": s.Issuer, "BROKER_SIGNIN_CLIENT_ID": s.ClientID,
		"BROKER_SIGNIN_DOMAIN": s.Domain, "BROKER_SIGNIN_CLIENT_SECRET_FILE": s.SecretFile,
		signInDeviceAudienceSetting: deviceAudience, signInWorkspaceDomainsSetting: workspaceDomains,
		signInSessionSecondsSetting: sessionSeconds,
	} {
		if value != "" {
			env[name] = value
		}
	}
	return nil
}

func (r BrokerRuntime) sharedEnvironment(env map[string]string) error {
	for name, value := range map[string]string{
		"BROKER_LISTEN_ADDR": r.ListenAddr, "BROKER_METRICS_LISTEN_ADDR": r.MetricsListenAddr, "BROKER_PUBLIC_URL": r.PublicURL,
	} {
		if value != "" {
			env[name] = value
		}
	}
	if r.DrainSeconds != 0 {
		env["BROKER_DRAIN_SECONDS"] = strconv.Itoa(r.DrainSeconds)
	}
	if r.SignIn == nil {
		env[SignInSwitchSetting] = "off"
		return nil
	}
	return r.SignIn.environment(env)
}

// BrokerNATSArgs is the cloud-independent policy of the broker's NATS authorization callout.
type BrokerNATSArgs struct {
	LegionProjects      []string `pulumi:"legionProjects"`
	ListenerMachineIDs  []string `pulumi:"listenerMachineIds"`
	Services            []string `pulumi:"services,optional"`
	KubernetesAudience  string   `pulumi:"k8sAudience,optional"`
	GoogleAudience      string   `pulumi:"googleAudience,optional"`
	AWSAudience         string   `pulumi:"awsAudience,optional"`
	Account             string   `pulumi:"account,optional"`
	ClickHouseIssuer    string   `pulumi:"clickHouseIssuer,optional"`
	StreamsOperatorMade bool     `pulumi:"streamsOperatorMade,optional"`
}

func (*BrokerNATSArgs) Annotate(a infer.Annotator) { a.SetToken("core", "BrokerNATS") }

// Check validates NATS policy inputs independently of issuer URLs and mounted seed files.
func (n *BrokerNATSArgs) Check(hasAWS bool, awsAudience string) error {
	if len(n.LegionProjects) == 0 || len(n.ListenerMachineIDs) == 0 {
		return core.InputErrorf("nats", "name the Legion projects and listener machine IDs whose NATS consumers the broker protects")
	}
	if _, err := natsgrant.NewProtectedConsumers(n.LegionProjects, n.ListenerMachineIDs); err != nil {
		return core.InputErrorf("nats", "%v", err)
	}
	if n.AWSAudience != "" && (!hasAWS || n.AWSAudience == awsAudience) {
		return core.InputErrorf("nats.awsAudience", "the NATS AWS audience needs an AWS issuer and must differ from the broker's AWS audience")
	}
	for _, entry := range n.Services {
		if bus.HoldsSeed(entry) {
			return core.SeedRefusal("nats.services")
		}
		if len(strings.Fields(entry)) != 1 || strings.TrimSpace(entry) != entry {
			return core.InputErrorf("nats.services", "give one service grant per entry")
		}
	}
	if _, err := config.ParseNATSAccount(n.Account); err != nil {
		return core.InputErrorf("nats.account", "%v", err)
	}
	if _, err := config.ParseNATSClickHouseIssuer(n.ClickHouseIssuer); err != nil {
		return core.InputErrorf("nats.clickHouseIssuer", "%v", err)
	}
	return nil
}

// CheckBrokerNATSURL validates a single hub address before an adapter joins its URL list.
func CheckBrokerNATSURL(value string) error {
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || natsurl.UserinfoPastHost(u) || u.ForceQuery || u.RawQuery != "" || strings.ContainsAny(value, ",#") || (u.Scheme != "nats" && u.Scheme != "tls") {
		return core.InputErrorf("nats.urls", "give a nats:// or tls:// hub address without credentials, a query or a fragment")
	}
	return nil
}

func (n *BrokerNATSArgs) environment(r BrokerRuntime, env map[string]string) error {
	if err := n.Check(r.AWSIssuer != "", r.AWSAudience); err != nil {
		return err
	}
	for _, address := range strings.Split(r.NATSURLs, ",") {
		if err := CheckBrokerNATSURL(address); err != nil {
			return err
		}
	}
	if r.NATSSeedFile == "" || r.NATSIssuerSeedFile == "" || r.NATSXkeySeedFile == "" {
		return core.InputErrorf("nats", "mount the NATS user, account issuer and curve seeds")
	}
	machines, _ := json.Marshal(n.ListenerMachineIDs)
	for name, value := range map[string]string{
		"BROKER_NATS_URLS": r.NATSURLs, "BROKER_NATS_SEED_FILE": r.NATSSeedFile,
		"BROKER_NATS_ISSUER_SEED_FILE": r.NATSIssuerSeedFile, "BROKER_NATS_XKEY_SEED_FILE": r.NATSXkeySeedFile,
		"BROKER_NATS_LEGION_PROJECTS": strings.Join(n.LegionProjects, " "), "BROKER_NATS_LISTENER_MACHINE_IDS": "json=" + string(machines),
		config.NATSServicesVariable: strings.Join(n.Services, " "), config.NATSAccountVariable: n.Account,
		"BROKER_NATS_K8S_AUDIENCE": n.KubernetesAudience, "BROKER_NATS_GOOGLE_AUDIENCE": n.GoogleAudience,
		identityaws.NATSAudienceVariable: n.AWSAudience, config.NATSClickHouseIssuerVariable: n.ClickHouseIssuer,
	} {
		if value != "" {
			env[name] = value
		}
	}
	if n.StreamsOperatorMade {
		env["BROKER_NATS_STREAMS_OPERATOR_MADE"] = "true"
	}
	return nil
}

func (n *BrokerNATSArgs) checkServices(issuers boot.Settings, raw string) error {
	grants, err := config.ParseNATSServices(raw, issuers)
	if err != nil {
		return core.InputErrorf("nats.services", "%v", err)
	}
	for _, grant := range grants {
		if grant.MachineID != "" && !slices.Contains(n.ListenerMachineIDs, grant.MachineID) {
			return core.InputErrorf("nats.listenerMachineIds", "the listener machine list omits %q", grant.MachineID)
		}
		if grant.Kind == config.NATSProofFrontier {
			for _, project := range grant.Projects {
				if !slices.Contains(n.LegionProjects, project) {
					return core.InputErrorf("nats.legionProjects", "the Legion project list omits %q", project)
				}
			}
		}
		if err := issuers.Serves(grant.Account.Kind, identity.UseNATS, identity.Site{Setting: config.NATSServicesVariable, Entry: grant.Text}); err != nil {
			return core.InputErrorf("nats.services", "%v", err)
		}
	}
	return nil
}
