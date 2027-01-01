package gcp

import (
	"bytes"
	"cmp"
	"crypto/x509"
	"encoding/pem"
	"fmt"
	"maps"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"k8s.io/apimachinery/pkg/util/validation"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/core/brokersettings"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/secrets"
)

const googleBrokerNATSPath = "/var/run/secrets/envoy-nats-auth"
const googleBrokerGitHubRulesPath = "/var/run/broker-github-rules"

func (s *googleBrokerSettings) resolveCertificate() error {
	if s.CertificateIssuer == "" {
		if s.CertificateIssuerKind != "" || s.CertificatePrivateKeyRotationPolicy != "" || s.CertificateRevisionHistoryLimit != nil {
			return core.InputErrorf("certificateIssuer", "set the issuer before selecting its kind or the certificate key rotation policy")
		}
		return nil
	}
	s.CertificateIssuerKind = cmp.Or(s.CertificateIssuerKind, "ClusterIssuer")
	if s.CertificateIssuerKind != "Issuer" && s.CertificateIssuerKind != "ClusterIssuer" {
		return core.InputErrorf("certificateIssuerKind", "use Issuer or ClusterIssuer")
	}
	if count := s.CertificateRevisionHistoryLimit; count != nil && *count < 1 {
		return core.InputErrorf("certificateRevisionHistoryLimit", "retain at least one certificate request")
	}
	switch s.CertificatePrivateKeyRotationPolicy {
	case "", "Always", "Never":
		return nil
	default:
		return core.InputErrorf("certificatePrivateKeyRotationPolicy", "use Always or Never")
	}
}

func (s googleBrokerSettings) mountedSignIn() *SecretsBrokerSignInArgs {
	if s.SignIn != nil {
		return s.SignIn
	}
	if s.PolicyActivation != nil {
		return s.PolicyActivation.CandidateSignIn
	}
	return nil
}

func (a *SecretsBrokerPolicyActivationArgs) files() brokersettings.PolicyActivationInputs[pulumi.StringInput] {
	files := brokersettings.PolicyActivationInputs[pulumi.StringInput]{Profiles: &a.CandidateProfilesSecretVersion}
	if a.CandidateSettingsSecretVersion != nil {
		files.Settings = &a.CandidateSettingsSecretVersion
	}
	if a.RequestSecretVersion != nil {
		files.Request = &a.RequestSecretVersion
	}
	if signIn := a.CandidateSignIn; signIn != nil {
		files.SignIn = &signIn.SecretVersion
	}
	if ca := a.CandidateAirlockCA; ca != nil {
		files.AirlockCertificate, files.AirlockKey = &ca.CertificateSecretVersion, &ca.KeySecretVersion
	}
	return files
}

func (s googleBrokerSettings) resolveRuntimeFiles(runtime *brokersettings.BrokerRuntime) error {
	if s.TrustedProxy != nil {
		if err := s.TrustedProxy.check("trustedProxy"); err != nil {
			return err
		}
	}
	for _, peer := range s.EgressPeers {
		if err := peer.Peer.check("egressPeers"); err != nil {
			return err
		}
		if len(peer.Ports) == 0 || slices.ContainsFunc(peer.Ports, func(port int) bool { return port < 1 || port > 65535 }) {
			return core.InputErrorf("egressPeers", "give the TCP ports reachable on each pod peer")
		}
	}
	if a := s.PolicyActivation; a != nil {
		if err := a.files().Check(s.SignIn != nil, s.Airlock != nil, "candidateSettingsSecretVersion"); err != nil {
			return err
		}
		if a.CandidateSignIn != nil {
			runtime.ProviderEnvironment[brokersettings.SignInSwitchSetting] = "off"
		}
	}
	if signIn := s.mountedSignIn(); signIn != nil {
		runtime.SignIn = &brokersettings.BrokerSignIn{
			Issuer: signIn.Issuer, ClientID: signIn.ClientID, Domain: signIn.Domain,
			SecretFile:       googleBrokerSignInPath + "/" + brokersettings.SignInClientSecretFilename,
			DeviceAudience:   s.RuntimeEnvironment["BROKER_SIGNIN_DEVICE_AUDIENCE"],
			WorkspaceDomains: s.RuntimeEnvironment["BROKER_SIGNIN_WORKSPACE_DOMAINS"],
			SessionSeconds:   s.RuntimeEnvironment["BROKER_SIGNIN_SESSION_SECONDS"],
		}
	}
	if (s.NATS == nil) != (s.Settings == nil || s.Settings.NATS == nil) {
		return core.InputErrorf("nats", "configure both the NATS mounts and settings.nats policy")
	}
	if s.NATS != nil {
		for _, address := range s.NATS.URLs {
			if err := brokersettings.CheckBrokerNATSURL(address); err != nil {
				return err
			}
		}
		runtime.NATSURLs = strings.Join(s.NATS.URLs, ",")
		runtime.NATSSeedFile = googleBrokerNATSPath + "/seed"
		runtime.NATSIssuerSeedFile = googleBrokerNATSPath + "/issuer-seed"
		runtime.NATSXkeySeedFile = googleBrokerNATSPath + "/xkey-seed"
	}
	for _, mount := range s.secretManagerMounts() {
		for _, file := range mount.files {
			if file.version == nil {
				return core.InputErrorf(file.field, "supply a Secret Manager version for %s", file.field)
			}
			if value, ok := file.version.(pulumi.String); ok {
				if _, err := file.secretResourceName(string(value)); err != nil {
					return err
				}
			}
			if file.setting != "" {
				runtime.ProviderEnvironment[file.setting] = mount.dir + "/" + file.filename
			}
		}
	}
	if check := s.GitHubWriteCheck; check != nil {
		if s.Airlock == nil || !dnsSubdomain(check.RulesSecretName) {
			return core.InputErrorf("gitHubWriteCheck", "configure Airlock and select an existing rules Secret")
		}
	}
	return nil
}

func (p SecretsBrokerPodPeerArgs) check(field string) error {
	if !dnsLabel(p.Namespace) || len(p.PodLabels) == 0 {
		return core.InputErrorf(field, "give a namespace and at least one pod label")
	}
	for key, value := range p.PodLabels {
		if len(validation.IsQualifiedName(key)) != 0 || len(validation.IsValidLabelValue(value)) != 0 || value == "" {
			return core.InputErrorf(field, "give exact Kubernetes label keys and nonempty values")
		}
	}
	return nil
}

func (s googleBrokerSettings) checkSecretMounts() error {
	mountNames := map[string]bool{"profiles": true, "airlock-ca": true, "tls": true, "tls-config": true, "broker-tokens": true, "azure-identity-token": true, "github-write-check-input": true, "github-write-check-rules": true, googleBrokerProcessLockVolume: true}
	dirs := []string{googleBrokerTokenPath, path.Dir(secrets.DefaultAzureTokenFile), googleBrokerGitHubRulesPath}
	for _, mount := range s.secretManagerMounts() {
		mountNames[mount.volume] = true
		dirs = append(dirs, mount.dir)
	}
	for _, mount := range s.SecretMounts {
		if mountNames[mount.Name] || !dnsLabel(mount.Name) || !dnsSubdomain(mount.SecretName) ||
			!strings.HasPrefix(mount.Path, "/var/run/secrets/") || path.Clean(mount.Path) != mount.Path || strings.ContainsFunc(mount.Path, unicode.IsControl) {
			return core.InputErrorf("secretMounts", "use a unique volume name, an existing Secret and a canonical path under /var/run/secrets/")
		}
		for _, other := range dirs {
			if mount.Path == other || strings.HasPrefix(mount.Path, other+"/") || strings.HasPrefix(other, mount.Path+"/") {
				return core.InputErrorf("secretMounts", "the mounted directory overlaps another broker volume")
			}
		}
		mountNames[mount.Name] = true
		dirs = append(dirs, mount.Path)
	}
	return nil
}

func googleBrokerCertificateBundle(value string) (string, error) {
	fail := func() (string, error) {
		return "", core.InputErrorf("airlock.caCertificate", "supply a PEM bundle containing only X.509 certificates")
	}
	const begin, end = "-----BEGIN CERTIFICATE-----", "-----END CERTIFICATE-----"
	remaining := bytes.TrimSpace([]byte(value))
	if len(remaining) == 0 {
		return fail()
	}
	for len(remaining) != 0 {
		before, rest, found := bytes.Cut(remaining, []byte(end))
		if !found || !bytes.HasPrefix(before, []byte(begin)) || bytes.Contains(before[len(begin):], []byte("-----BEGIN")) {
			return fail()
		}
		block, trailing := pem.Decode(remaining[:len(before)+len(end)])
		if block == nil || len(block.Headers) != 0 || len(trailing) != 0 {
			return fail()
		}
		if _, err := x509.ParseCertificate(block.Bytes); err != nil {
			return fail()
		}
		remaining = bytes.TrimSpace(rest)
	}
	return value, nil
}

var googleBrokerRuntimeSettings = []string{
	"BROKER_SECRETS_SECOND_PREFIX", "BROKER_EXCHANGE_GITHUB_ISSUER", "BROKER_EXCHANGE_GITHUB_AUDIENCE",
	"BROKER_EXCHANGE_JOB_WORKFLOWS", "BROKER_EXCHANGE_RESULT_WORKFLOWS", "BROKER_EXCHANGE_ISSUE_CREATE_PODS",
	"BROKER_VM_SERVICES", "BROKER_VM_UNIQUE_IDS", "BROKER_VM_PROJECTS", "BROKER_VM_INSTANCES", "BROKER_VM_EXCHANGE_ACCOUNTS",
	"BROKER_PERSON_ROSTER_GROUPS", "BROKER_PERSON_POD_ISSUER", "BROKER_PERSON_POD_API", "BROKER_PERSON_POD_ACCOUNT", "BROKER_PERSON_DOMAIN", "BROKER_PERSON_POD_ATTESTED_AFTER",
	"BROKER_AZURE_LOGIN_SECRET", "BROKER_SLACK_CHAIN_KMS_KEY", "BROKER_SERVICE_ACCOUNT_SECRETS", "BROKER_SERVICE_ACCOUNT_MINT_SOURCES",
	"BROKER_SESSION_ACCOUNT_PAIRS", "BROKER_SESSION_HANDOVERS", "BROKER_GITHUB_APP_FIELD", "BROKER_GITHUB_APP_FIELD_REQUESTERS", "BROKER_GITHUB_APP_FIELD_SECRETS",
	"BROKER_DIRECTORY_ACCOUNT", "BROKER_PROXY_PRIVATE_UPSTREAM",
	"BROKER_KMS_APP_SECRETS",
}

func (s googleBrokerSettings) addLegacyRuntimeSettings(env map[string]string) error {
	for _, key := range slices.Sorted(maps.Keys(s.RuntimeEnvironment)) {
		value := s.RuntimeEnvironment[key]
		if bus.HoldsSeed(key) || bus.HoldsSeed(value) {
			return core.SeedRefusal("runtimeEnvironment")
		}
		if strings.IndexByte(value, 0) >= 0 {
			return core.InputErrorf("runtimeEnvironment", "a runtime setting contains a NUL byte")
		}
		switch key {
		case "BROKER_SIGNIN_DEVICE_AUDIENCE", "BROKER_SIGNIN_SESSION_SECONDS", "BROKER_SIGNIN_WORKSPACE_DOMAINS":
			if s.mountedSignIn() != nil {
				continue
			}
		case googleBrokerProxyHeader:
			if s.IngressClassName != "" && s.IngressNamespace != "" && len(s.IngressCIDRs) == 0 && value == "X-Forwarded-For" {
				env[key] = value
				continue
			}
		default:
			if slices.Contains(googleBrokerRuntimeSettings, key) {
				env[key] = value
				continue
			}
		}
		return core.InputErrorf("runtimeEnvironment", "runtimeEnvironment cannot set %q", key)
	}
	if env["BROKER_AZURE_LOGIN_SECRET"] != "" {
		env["BROKER_AZURE_TOKEN_FILE"] = secrets.DefaultAzureTokenFile
	}
	if s.GitHubWriteCheck != nil {
		env["BROKER_GITHUB_WRITE_CHECK_LEGION"] = "/opt/legion/bin/legion"
		env["LEGION_PRIVATE_NAME_RULES_FILE"] = googleBrokerGitHubRulesPath + "/gitleaks.toml"
	}
	return nil
}

var googleBrokerCryptoKey = regexp.MustCompile(`^projects/[a-z0-9-]+/locations/[a-z0-9-]+/keyRings/[A-Za-z0-9_-]+/cryptoKeys/[A-Za-z0-9_-]+$`)

func (s googleBrokerSettings) validateLegacyRuntimeSettings(env map[string]string) error {
	const issueCreate = "BROKER_EXCHANGE_ISSUE_CREATE_PODS"
	if s.ExchangeAccountsSecretVersion != nil {
		seen := map[string]bool{}
		for _, entry := range strings.Fields(env[issueCreate]) {
			account, pod, _ := strings.Cut(entry, "=")
			_, err := boot.ParsePodAccount(issueCreate, entry, account)
			if err != nil || !dnsSubdomain(pod) || seen[account] {
				return core.InputErrorf("runtimeEnvironment", "%s needs one pod name per Kubernetes account", issueCreate)
			}
			seen[account] = true
		}
	}
	getenv := func(name string) string {
		if name == issueCreate && s.ExchangeAccountsSecretVersion != nil {
			return ""
		}
		if name == "BROKER_SECRETS_KMS_KEY_NAME" {
			if s.ExistingKMSKey != "" {
				return s.ExistingKMSKey
			}
			return fmt.Sprintf("projects/%s/locations/global/keyRings/%s/cryptoKeys/%s", s.SecretProject,
				cmp.Or(s.KMSKeyRingName, s.logical("store")), cmp.Or(s.KMSKeyName, s.logical("store")))
		}
		return env[name]
	}
	policy, err := config.LoadPolicyInputs(getenv)
	if err != nil {
		return core.InputErrorf("runtimeEnvironment", "%v", err)
	}
	issuers, err := boot.LoadWithServiceBindings(getenv, policy.ServiceBindings)
	if err != nil {
		return core.InputErrorf("runtimeEnvironment", "%v", err)
	}
	if _, err := config.ParseKMSAppSecrets(getenv("BROKER_KMS_APP_SECRETS")); err != nil {
		return core.InputErrorf("runtimeEnvironment", "BROKER_KMS_APP_SECRETS needs one full Cloud KMS key version per broker secret")
	}
	if key := getenv("BROKER_SLACK_CHAIN_KMS_KEY"); key != "" && !googleBrokerCryptoKey.MatchString(key) {
		return core.InputErrorf("runtimeEnvironment", "BROKER_SLACK_CHAIN_KMS_KEY needs a full Cloud KMS CryptoKey name")
	}
	if err := config.ValidatePersonPodSettings(getenv, issuers, policy.Configuration.ServiceAccounts); err != nil {
		return core.InputErrorf("runtimeEnvironment", "%v", err)
	}
	const personAPI = "BROKER_PERSON_POD_API"
	if raw := strings.TrimSpace(getenv(personAPI)); raw != "" {
		api, err := url.Parse(raw)
		if err != nil || api.Scheme != "https" || api.Hostname() == "" || api.User != nil || api.ForceQuery {
			return core.InputErrorf("runtimeEnvironment", "%s needs an HTTPS origin without credentials or a query", personAPI)
		}
	}
	upstreams, err := config.ParsePrivateUpstreams(getenv("BROKER_PROXY_PRIVATE_UPSTREAM"))
	if err != nil {
		return core.InputErrorf("runtimeEnvironment", "%v", err)
	}
	if len(upstreams) != 0 {
		if s.Airlock == nil {
			return core.InputErrorf("runtimeEnvironment", "BROKER_PROXY_PRIVATE_UPSTREAM needs Airlock profiles and cluster ranges")
		}
		ranges, err := config.ParseAirlockClusterRanges(env["BROKER_AIRLOCK_CLUSTER_RANGES"])
		if err != nil {
			return err
		}
		for _, upstream := range upstreams {
			if err := config.PrivateUpstreamDialable(upstream, nil, ranges); err != nil {
				return core.InputErrorf("runtimeEnvironment", "%v", err)
			}
		}
	}
	if _, err := config.ParseSessionAccountPairs(getenv("BROKER_SESSION_ACCOUNT_PAIRS")); err != nil {
		return core.InputErrorf("runtimeEnvironment", "BROKER_SESSION_ACCOUNT_PAIRS needs distinct Kubernetes accounts, with each pair listed once")
	}
	if _, err := config.ParseSessionHandovers(getenv("BROKER_SESSION_HANDOVERS")); err != nil {
		return core.InputErrorf("runtimeEnvironment", "BROKER_SESSION_HANDOVERS needs a JSON list with session, from and to strings, and a registrar for each handover to a pod account")
	}
	return nil
}
