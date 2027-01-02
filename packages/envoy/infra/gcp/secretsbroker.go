package gcp

import (
	"cmp"
	"fmt"
	"maps"
	"net/netip"
	"net/url"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/pulumi/pulumi/sdk/v3/go/common/resource"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/core/brokersettings"
	"github.com/sjawhar/envoy/infra/internal/providers"
	"github.com/sjawhar/envoy/internal/bus"
)

const googleSecretsBrokerType = "envoy-infra:gcp:SecretsBroker"

const (
	googleBrokerAPI          = 13380
	googleBrokerProxy        = 13381
	googleBrokerMetrics      = 13382
	googleBrokerTLS          = 8443
	googleBrokerTrustedTLS   = 8444
	googleBrokerEdgeTLS      = 13383
	googleBrokerEdge         = 13384
	googleBrokerProxyLocal   = 13385
	googleBrokerReady        = "/healthz"
	googleBrokerLive         = "/livez"
	googleBrokerSignInPath   = "/var/run/secrets/broker-signin"
	googleBrokerProfilesDir  = "/etc/broker/profiles"
	googleBrokerProfilesPath = googleBrokerProfilesDir + "/profiles.json"
	googleBrokerCAPath       = "/etc/broker/airlock-ca"
	googleBrokerTokenPath    = "/var/run/broker-tokens"
	googleBrokerDatabaseEnv  = "BROKER_DATABASE_URL"
	googleBrokerProxyHeader  = "BROKER_TRUSTED_PROXY_HEADER"
	googleBrokerExchangeDir  = "/var/run/secrets/broker-exchange-accounts"
	googleBrokerExchangeFile = "exchange-accounts"
)

const googleBrokerProcessLockVolume = "broker-process-lock"

// SecretsBrokerArgs configures Cipher on an existing GKE cluster.
type SecretsBrokerArgs struct {
	Project            string                     `pulumi:"project"`
	ProjectNumber      string                     `pulumi:"projectNumber"`
	Region             string                     `pulumi:"region"`
	Namespace          string                     `pulumi:"namespace"`
	ClusterName        string                     `pulumi:"clusterName"`
	Image              string                     `pulumi:"image"`
	CloudSqlProxyImage string                     `pulumi:"cloudSqlProxyImage"`
	Hostname           string                     `pulumi:"hostname"`
	SecretPrefix       string                     `pulumi:"secretPrefix"`
	TLSSecretName      string                     `pulumi:"tlsSecretName"`
	Database           *SecretsBrokerDatabaseArgs `pulumi:"database"`

	ClusterLocation        string            `pulumi:"clusterLocation,optional"`
	ExistingNamespace      bool              `pulumi:"existingNamespace,optional"`
	ExistingService        bool              `pulumi:"existingService,optional"`
	Names                  map[string]string `pulumi:"names,optional"`
	Adopt                  map[string]string `pulumi:"adopt,optional"`
	Replicas               *int              `pulumi:"replicas,optional"`
	PriorityClassName      string            `pulumi:"priorityClassName,optional"`
	SecretProject          string            `pulumi:"secretProject,optional"`
	SecretProjectNumber    string            `pulumi:"secretProjectNumber,optional"`
	SecretAccessExclusions []string          `pulumi:"secretAccessExclusions,optional"`
	SecretAccessCondition  string            `pulumi:"secretAccessCondition,optional"`
	ExistingWorkloadGrants bool              `pulumi:"existingWorkloadGrants,optional"`
	WorkloadPrincipalByUID bool              `pulumi:"workloadPrincipalByUid,optional"`
	ExistingKMSKey         string            `pulumi:"existingKmsKey,optional"`
	KMSKeyRingName         string            `pulumi:"kmsKeyRingName,optional"`
	KMSKeyName             string            `pulumi:"kmsKeyName,optional"`

	IngressClassName                    string                        `pulumi:"ingressClassName,optional"`
	IngressNamespace                    string                        `pulumi:"ingressNamespace,optional"`
	IngressCIDRs                        []string                      `pulumi:"ingressCidrs,optional"`
	IngressAnnotations                  map[string]string             `pulumi:"ingressAnnotations,optional"`
	CertificateIssuer                   string                        `pulumi:"certificateIssuer,optional"`
	CertificateIssuerKind               string                        `pulumi:"certificateIssuerKind,optional"`
	CertificatePrivateKeyRotationPolicy string                        `pulumi:"certificatePrivateKeyRotationPolicy,optional"`
	CertificateRevisionHistoryLimit     *int                          `pulumi:"certificateRevisionHistoryLimit,optional"`
	PodTLSImage                         string                        `pulumi:"podTlsImage,optional"`
	PodTLSProxyProtocolCIDRs            []string                      `pulumi:"podTlsProxyProtocolCidrs,optional"`
	MetricsNamespaces                   []string                      `pulumi:"metricsNamespaces,optional"`
	EgressCIDRs                         []string                      `pulumi:"egressCidrs,optional"`
	DNSCIDRs                            []string                      `pulumi:"dnsCidrs,optional"`
	EgressPeers                         []SecretsBrokerEgressPeerArgs `pulumi:"egressPeers,optional"`
	BlockedCIDRs                        []string                      `pulumi:"blockedCidrs,optional"`
	ProbeCAConfigMap                    string                        `pulumi:"probeCaConfigMap,optional"`

	SignIn           *SecretsBrokerSignInArgs           `pulumi:"signIn,optional"`
	Airlock          *SecretsBrokerAirlockArgs          `pulumi:"airlock,optional"`
	Edge             *SecretsBrokerEdgeArgs             `pulumi:"edge,optional"`
	TrustedProxy     *SecretsBrokerPodPeerArgs          `pulumi:"trustedProxy,optional"`
	NATS             *SecretsBrokerNATSArgs             `pulumi:"nats,optional"`
	GitHubWriteCheck *SecretsBrokerGitHubWriteCheckArgs `pulumi:"gitHubWriteCheck,optional"`
	Settings         *brokersettings.BrokerSettings     `pulumi:"settings,optional"`

	ExchangeAccountsSecretVersion pulumi.StringInput `pulumi:"exchangeAccountsSecretVersion,optional"`

	Profiles         pulumi.StringInput                 `pulumi:"profiles,optional"`
	PolicyActivation *SecretsBrokerPolicyActivationArgs `pulumi:"policyActivation,optional"`

	KubernetesIssuer      string                         `pulumi:"kubernetesIssuer,optional"`
	KubernetesAudience    string                         `pulumi:"kubernetesAudience,optional"`
	GoogleIssuer          string                         `pulumi:"googleIssuer,optional"`
	GoogleAudience        string                         `pulumi:"googleAudience,optional"`
	MachineLoginURL       string                         `pulumi:"machineLoginUrl,optional"`
	ProjectAccessURL      string                         `pulumi:"projectAccessUrl,optional"`
	ProjectAccessAudience string                         `pulumi:"projectAccessAudience,optional"`
	EnvoyURL              string                         `pulumi:"envoyUrl,optional"`
	EnvoyAudience         string                         `pulumi:"envoyAudience,optional"`
	RuntimeEnvironment    map[string]string              `pulumi:"runtimeEnvironment,optional"`
	SecretMounts          []SecretsBrokerSecretMountArgs `pulumi:"secretMounts,optional"`
	NotificationChannels  pulumi.StringArrayInput        `pulumi:"notificationChannels,optional"`
}

// SecretsBrokerDatabaseArgs configures the PostgreSQL instance, database and login.
type SecretsBrokerDatabaseArgs struct {
	InstanceName             string             `pulumi:"instanceName"`
	Project                  string             `pulumi:"project,optional"`
	Region                   string             `pulumi:"region,optional"`
	Network                  pulumi.StringInput `pulumi:"network,optional"`
	PrivateAddress           pulumi.StringInput `pulumi:"privateAddress,optional"`
	ExistingInstance         bool               `pulumi:"existingInstance,optional"`
	ExistingURLSecret        string             `pulumi:"existingUrlSecret,optional"`
	ExistingURLSecretVersion pulumi.StringInput `pulumi:"existingUrlSecretVersion,optional"`
	DatabaseName             string             `pulumi:"databaseName,optional"`
	UserName                 string             `pulumi:"userName,optional"`
	Version                  string             `pulumi:"version,optional"`
	Tier                     string             `pulumi:"tier,optional"`
	Edition                  string             `pulumi:"edition,optional"`
	AvailabilityType         string             `pulumi:"availabilityType,optional"`
	DiskSizeGB               *int               `pulumi:"diskSizeGb,optional"`
	AllocatedIPRange         pulumi.StringInput `pulumi:"allocatedIpRange,optional"`
	EncryptionKeyName        pulumi.StringInput `pulumi:"encryptionKeyName,optional"`
	BackupStartTime          string             `pulumi:"backupStartTime,optional"`
	RetainedBackups          *int               `pulumi:"retainedBackups,optional"`
	DeletionPolicy           string             `pulumi:"deletionPolicy,optional"`
	DeletionProtection       *bool              `pulumi:"deletionProtection,optional"`
	PoolMaxConns             *int               `pulumi:"poolMaxConns,optional"`
}

func (*SecretsBrokerDatabaseArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "SecretsBrokerDatabase")
}

// SecretsBrokerSignInArgs mounts an existing OAuth client secret from Secret Manager.
type SecretsBrokerSignInArgs brokersettings.BrokerSignInArgs[pulumi.StringInput]

func (*SecretsBrokerSignInArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "SecretsBrokerSignIn") }

// SecretsBrokerPodPeerArgs identifies pods by namespace and a conjunction of labels.
type SecretsBrokerPodPeerArgs struct {
	Namespace string            `pulumi:"namespace"`
	PodLabels map[string]string `pulumi:"podLabels"`
}

func (*SecretsBrokerPodPeerArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "SecretsBrokerPodPeer")
}

// SecretsBrokerEgressPeerArgs allows TCP connections to selected pods on specific ports.
type SecretsBrokerEgressPeerArgs struct {
	Peer  SecretsBrokerPodPeerArgs `pulumi:"peer"`
	Ports []int                    `pulumi:"ports"`
}

func (*SecretsBrokerEgressPeerArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "SecretsBrokerEgressPeer")
}

// SecretsBrokerNATSArgs describes the hub addresses and Secret Manager versions mounted for the callout.
type SecretsBrokerNATSArgs struct {
	URLs              []string           `pulumi:"urls"`
	SeedVersion       pulumi.StringInput `pulumi:"seedVersion"`
	IssuerSeedVersion pulumi.StringInput `pulumi:"issuerSeedVersion"`
	XkeySeedVersion   pulumi.StringInput `pulumi:"xkeySeedVersion"`
}

func (*SecretsBrokerNATSArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "SecretsBrokerNATS") }

// SecretsBrokerGitHubWriteCheckArgs selects a Kubernetes Secret containing the private-name rules.
type SecretsBrokerGitHubWriteCheckArgs struct {
	RulesSecretName    string             `pulumi:"rulesSecretName"`
	RulesSecretVersion pulumi.StringInput `pulumi:"rulesSecretVersion,optional"`
}

func (*SecretsBrokerGitHubWriteCheckArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "SecretsBrokerGitHubWriteCheck")
}

// SecretsBrokerAirlockArgs supplies the profiles, proxy address and trust root for Airlock.
type SecretsBrokerAirlockArgs struct {
	Profiles          pulumi.StringInput `pulumi:"profiles"`
	ProxyURL          string             `pulumi:"proxyUrl"`
	ClusterRanges     []string           `pulumi:"clusterRanges"`
	ClientNamespaces  []string           `pulumi:"clientNamespaces,optional"`
	ClientCIDRs       []string           `pulumi:"clientCidrs,optional"`
	CACertificate     pulumi.StringInput `pulumi:"caCertificate"`
	CAPrivateKey      pulumi.StringInput `pulumi:"caPrivateKey,optional" provider:"secret"`
	ExistingCASecret  string             `pulumi:"existingCaSecret,optional"`
	CAConfigNamespace string             `pulumi:"caConfigNamespace,optional"`
}

func (*SecretsBrokerAirlockArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "SecretsBrokerAirlock")
}

// SecretsBrokerPolicyActivationArgs mounts a candidate and an explicit activation request.
type SecretsBrokerPolicyActivationArgs struct {
	CandidateProfilesSecretVersion pulumi.StringInput                   `pulumi:"candidateProfilesSecretVersion"`
	CandidateSettingsSecretVersion pulumi.StringInput                   `pulumi:"candidateSettingsSecretVersion,optional"`
	RequestSecretVersion           pulumi.StringInput                   `pulumi:"requestSecretVersion,optional"`
	CandidateSignIn                *SecretsBrokerSignInArgs             `pulumi:"candidateSignIn,optional"`
	CandidateAirlockCA             *SecretsBrokerCandidateAirlockCAArgs `pulumi:"candidateAirlockCa,optional"`
}

func (*SecretsBrokerPolicyActivationArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "SecretsBrokerPolicyActivation")
}

// SecretsBrokerCandidateAirlockCAArgs mounts the candidate generation's Airlock authority.
type SecretsBrokerCandidateAirlockCAArgs struct {
	CertificateSecretVersion pulumi.StringInput `pulumi:"certificateSecretVersion"`
	KeySecretVersion         pulumi.StringInput `pulumi:"keySecretVersion"`
}

func (*SecretsBrokerCandidateAirlockCAArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "SecretsBrokerCandidateAirlockCA")
}

// SecretsBrokerEdgeArgs configures a separate HTTPS listener behind callers' trusted load balancers.
type SecretsBrokerEdgeArgs struct {
	URL             string   `pulumi:"url"`
	MachineLoginURL string   `pulumi:"machineLoginUrl"`
	IngressCIDRs    []string `pulumi:"ingressCidrs"`
}

func (*SecretsBrokerEdgeArgs) Annotate(a infer.Annotator) { a.SetToken("gcp", "SecretsBrokerEdge") }

// SecretsBrokerSecretMountArgs mounts an existing Kubernetes Secret for a broker runtime feature.
type SecretsBrokerSecretMountArgs struct {
	Name       string `pulumi:"name"`
	SecretName string `pulumi:"secretName"`
	Path       string `pulumi:"path"`
}

func (*SecretsBrokerSecretMountArgs) Annotate(a infer.Annotator) {
	a.SetToken("gcp", "SecretsBrokerSecretMount")
}

// SecretsBroker is a Google Cloud deployment of Cipher.
type SecretsBroker struct {
	pulumi.ResourceState
	URL                  pulumi.StringOutput `pulumi:"url"`
	ProxyURL             pulumi.StringOutput `pulumi:"proxyUrl"`
	CAConfigMapName      pulumi.StringOutput `pulumi:"caConfigMapName"`
	CACertificate        pulumi.StringOutput `pulumi:"caCertificate"`
	DatabaseInstanceName pulumi.StringOutput `pulumi:"databaseInstanceName"`
	DatabaseName         pulumi.StringOutput `pulumi:"databaseName"`
	KeyName              pulumi.StringOutput `pulumi:"keyName"`
	SecretPrefix         pulumi.StringOutput `pulumi:"secretPrefix"`
	WorkloadPrincipal    pulumi.StringOutput `pulumi:"workloadPrincipal"`
}

func (*SecretsBroker) Annotate(a infer.Annotator) { a.SetToken("gcp", "SecretsBroker") }

type googleBrokerSettings struct {
	SecretsBrokerArgs
	name, origin, prefix string
	database             SecretsBrokerDatabaseArgs
	env                  map[string]string
	secretMounts         []googleBrokerSecretManagerMount
	replicas             int
	monitorBackups       bool
}

var (
	brokerProjectPattern       = regexp.MustCompile(`^[a-z][a-z0-9-]{4,28}[a-z0-9]$`)
	brokerProjectNumberPattern = regexp.MustCompile(`^[1-9][0-9]*$`)
	brokerSecretPrefixPattern  = regexp.MustCompile(`^[A-Za-z0-9_-]{1,253}-$`)
	brokerSecretIDPattern      = regexp.MustCompile(`^[A-Za-z0-9_-]{1,255}$`)
	brokerKeyPathPattern       = regexp.MustCompile(`^projects/[^/\s]+/locations/global/keyRings/[A-Za-z0-9_-]{1,63}/cryptoKeys/[A-Za-z0-9_-]{1,63}$`)
	brokerSQLNamePattern       = regexp.MustCompile(`^[a-z_][a-z0-9_]{0,62}$`)
)

func resolveGoogleBroker(name string, args *SecretsBrokerArgs) (googleBrokerSettings, error) {
	s := googleBrokerSettings{SecretsBrokerArgs: *args, name: name}
	if !dnsLabel(name) || !dns1035LabelRule.MatchString(name) || len(name) > 42 {
		return s, core.InputErrorf("name", "must be a DNS label beginning with a letter, at most 42 characters")
	}
	if s.SecretProject == "" && s.SecretProjectNumber == "" {
		s.SecretProject, s.SecretProjectNumber = s.Project, s.ProjectNumber
	}
	for _, project := range []struct{ field, value string }{{"project", s.Project}, {"secretProject", s.SecretProject}} {
		if !brokerProjectPattern.MatchString(project.value) {
			return s, core.InputErrorf(project.field, "must be a Google project ID")
		}
	}
	for _, number := range []struct{ field, value string }{{"projectNumber", s.ProjectNumber}, {"secretProjectNumber", s.SecretProjectNumber}} {
		if !brokerProjectNumberPattern.MatchString(number.value) {
			return s, core.InputErrorf(number.field, "must be a numeric Google project number")
		}
	}
	if !brokerSecretPrefixPattern.MatchString(s.SecretPrefix) || strings.Trim(s.SecretPrefix, "-") == "" {
		return s, core.InputErrorf("secretPrefix", "secretPrefix must name a Secret Manager ID prefix ending in '-' with at least one letter, digit or underscore")
	}
	s.prefix = "projects/" + s.SecretProjectNumber + "/secrets/" + s.SecretPrefix
	for _, id := range s.SecretAccessExclusions {
		if !brokerSecretIDPattern.MatchString(id) || !strings.HasPrefix(id, s.SecretPrefix) {
			return s, core.InputErrorf("secretAccessExclusions", "each entry must be a full secret ID under secretPrefix")
		}
	}
	for _, field := range []struct{ name, value string }{
		{"namespace", s.Namespace}, {"clusterName", s.ClusterName}, {"region", s.Region},
	} {
		if !dnsLabel(field.value) {
			return s, core.InputErrorf(field.name, "must be a DNS label")
		}
	}
	if !dnsSubdomain(s.Hostname) || !strings.Contains(s.Hostname, ".") {
		return s, core.InputErrorf("hostname", "must be a fully qualified DNS name")
	}
	s.origin = "https://" + s.Hostname
	s.ClusterLocation = cmp.Or(s.ClusterLocation, s.Region)
	if !dnsLabel(s.ClusterLocation) {
		return s, core.InputErrorf("clusterLocation", "must be a GKE zone or region")
	}
	for _, image := range []struct{ field, value string }{{"image", s.Image}, {"cloudSqlProxyImage", s.CloudSqlProxyImage}, {"podTlsImage", s.PodTLSImage}} {
		if (image.field != "podTlsImage" || image.value != "") && !imageRule.MatchString(image.value) {
			return s, core.InputErrorf(image.field, "must be pinned by digest")
		}
	}
	if !dnsSubdomain(s.TLSSecretName) {
		return s, core.InputErrorf("tlsSecretName", "must name the Kubernetes TLS Secret for hostname")
	}
	if (s.IngressClassName == "") == (s.PodTLSImage == "") {
		return s, core.InputErrorf("ingressClassName", "choose one TLS entrance: an Ingress class or podTlsImage")
	}
	if s.PodTLSImage == "" && (s.ExistingService || len(s.PodTLSProxyProtocolCIDRs) != 0 || s.Edge != nil || s.TrustedProxy != nil) {
		return s, core.InputErrorf("podTlsImage", "existingService, podTlsProxyProtocolCidrs, edge and trustedProxy require podTlsImage")
	}
	if s.IngressNamespace == "" && len(s.IngressCIDRs)+len(s.PodTLSProxyProtocolCIDRs) == 0 {
		return s, core.InputErrorf("ingressNamespace", "name the ingress controller namespace or set ingressCidrs to known front-door sources")
	}
	for _, field := range []struct{ name, value string }{
		{"ingressClassName", s.IngressClassName}, {"ingressNamespace", s.IngressNamespace}, {"certificateIssuer", s.CertificateIssuer}, {"probeCaConfigMap", s.ProbeCAConfigMap},
	} {
		if field.value != "" && !dnsSubdomain(field.value) {
			return s, core.InputErrorf(field.name, "must be a DNS subdomain")
		}
	}
	if err := s.resolveCertificate(); err != nil {
		return s, err
	}
	if s.ExistingKMSKey != "" && !brokerKeyPathPattern.MatchString(s.ExistingKMSKey) {
		return s, core.InputErrorf("existingKmsKey", "must be the full resource name of a global Cloud KMS key")
	}
	for _, v := range []struct{ name, value string }{{"kmsKeyRingName", s.KMSKeyRingName}, {"kmsKeyName", s.KMSKeyName}} {
		if v.value != "" && (len(v.value) > 63 || !brokerSecretIDPattern.MatchString(v.value)) {
			return s, core.InputErrorf(v.name, "must be a Cloud KMS identifier of at most 63 characters")
		}
	}
	s.replicas = 2
	if s.Replicas != nil {
		s.replicas = *s.Replicas
	}
	if s.replicas < 1 {
		return s, core.InputErrorf("replicas", "must be at least one")
	}
	for _, key := range slices.Sorted(maps.Keys(s.Names)) {
		if !slices.Contains(googleBrokerPhysicalKeys, key) {
			return s, core.InputErrorf("names", "no broker object uses the physical-name key %q", key)
		}
		value := s.Names[key]
		if !dnsLabel(value) || len(value) > 52 || key == "service" && !dns1035LabelRule.MatchString(value) {
			return s, core.InputErrorf("names."+key, "must name a Kubernetes object using a DNS label no longer than 52 characters")
		}
	}
	for _, key := range slices.Sorted(maps.Keys(s.Adopt)) {
		value := s.Adopt[key]
		if !googleBrokerAdoptionKey(key) {
			return s, core.InputErrorf("adopt", "no broker child uses the alias key %q", key)
		}
		if value == "" || strings.HasPrefix(value, "urn:") && !resource.URN(value).IsValid() || bus.HoldsSeed(value) {
			return s, core.InputErrorf("adopt."+key, "must be the old logical name or a full Pulumi URN")
		}
	}
	if err := s.resolveDatabase(); err != nil {
		return s, err
	}
	if err := s.resolveRuntime(); err != nil {
		return s, err
	}
	return s, nil
}

func (s *googleBrokerSettings) resolveDatabase() error {
	if s.Database == nil {
		return core.InputErrorf("database", "configure a Cloud SQL PostgreSQL instance")
	}
	d := *s.Database
	d.Project, d.Region = cmp.Or(d.Project, s.Project), cmp.Or(d.Region, s.Region)
	d.DatabaseName, d.UserName = cmp.Or(d.DatabaseName, "broker"), cmp.Or(d.UserName, "broker")
	if !brokerProjectPattern.MatchString(d.Project) || !dnsLabel(d.Region) || !dnsLabel(d.InstanceName) {
		return core.InputErrorf("database.instanceName", "name a Cloud SQL instance and a valid Google project and region")
	}
	if !brokerSQLNamePattern.MatchString(d.DatabaseName) || !brokerSQLNamePattern.MatchString(d.UserName) {
		return core.InputErrorf("database.databaseName", "databaseName and userName must be lowercase PostgreSQL identifiers")
	}
	if d.ExistingInstance && d.PrivateAddress == nil {
		return core.InputErrorf("database.privateAddress", "supply the private IP address of an existing instance")
	}
	if d.ExistingInstance {
		if address, ok := d.PrivateAddress.(pulumi.String); ok {
			if _, err := googleBrokerPrivateCIDR(string(address)); err != nil {
				return err
			}
		}
	}
	if !d.ExistingInstance && d.Network == nil {
		return core.InputErrorf("database.network", "supply the private network of a component-owned instance")
	}
	if d.ExistingURLSecret != "" && (!dnsSubdomain(d.ExistingURLSecret) || !d.ExistingInstance) {
		return core.InputErrorf("database.existingUrlSecret", "must name a Kubernetes Secret for an existing instance")
	}
	if d.ExistingURLSecretVersion != nil && d.ExistingURLSecret == "" {
		return core.InputErrorf("database.existingUrlSecretVersion", "set existingUrlSecret when supplying an external Secret version")
	}
	s.monitorBackups = !d.ExistingInstance || d.BackupStartTime != ""
	if s.monitorBackups {
		start, err := time.Parse("15:04", cmp.Or(d.BackupStartTime, "03:00"))
		if err != nil {
			return core.InputErrorf("database.backupStartTime", "must give the daily backup window's UTC start time (HH:MM)")
		}
		d.BackupStartTime = start.Format("15:04")
	}
	if d.PoolMaxConns != nil && *d.PoolMaxConns < 1 {
		return core.InputErrorf("database.poolMaxConns", "must be at least one")
	}
	if d.DiskSizeGB != nil && *d.DiskSizeGB < 10 {
		return core.InputErrorf("database.diskSizeGb", "Cloud SQL SSD volumes require at least 10 GB")
	}
	if d.RetainedBackups != nil && *d.RetainedBackups < 1 {
		return core.InputErrorf("database.retainedBackups", "keep at least one backup")
	}
	s.database = d
	return nil
}

func (s *googleBrokerSettings) resolveRuntime() error {
	if len(s.MetricsNamespaces) == 0 {
		s.MetricsNamespaces = []string{"gmp-system", "gke-gmp-system"}
	}
	for _, namespace := range s.MetricsNamespaces {
		if !dnsLabel(namespace) {
			return core.InputErrorf("metricsNamespaces", "each entry must be a Kubernetes namespace name")
		}
	}
	if (s.ProjectAccessURL == "") != (s.ProjectAccessAudience == "") || (s.EnvoyURL == "") != (s.EnvoyAudience == "") {
		return core.InputErrorf("projectAccessAudience", "set projectAccessUrl and projectAccessAudience together, and envoyUrl and envoyAudience together")
	}
	runtime := brokersettings.BrokerRuntime{
		KubernetesIssuer: s.KubernetesIssuer, KubernetesAudience: s.KubernetesAudience,
		GoogleIssuer: s.GoogleIssuer, GoogleAudience: s.GoogleAudience, MachineLoginURL: s.MachineLoginURL,
		ProjectAccessURL: s.ProjectAccessURL, EnvoyURL: s.EnvoyURL,
		ExchangeAccountsFromFile: s.ExchangeAccountsSecretVersion != nil,
		ListenAddr:               fmt.Sprintf("0.0.0.0:%d", googleBrokerAPI),
		MetricsListenAddr:        fmt.Sprintf("0.0.0.0:%d", googleBrokerMetrics),
		PublicURL:                s.origin, DrainSeconds: brokersettings.DeploymentDrainSeconds,
		ProviderEnvironment: map[string]string{brokersettings.ProcessLockSetting: brokersettings.ProcessLockDir},
	}
	if s.ProjectAccessAudience != "" {
		runtime.ProjectAccessTokenFile = googleBrokerTokenPath + "/project-access"
	}
	if s.EnvoyAudience != "" {
		runtime.EnvoyTokenFile = googleBrokerTokenPath + "/envoy"
	}
	if s.Profiles != nil {
		if s.Airlock != nil {
			return core.InputErrorf("profiles", "use airlock.profiles with Airlock and profiles for a broker without Airlock")
		}
		runtime.ProfilesFile = googleBrokerProfilesPath
	}
	networks := map[string][]string{"ingressCidrs": s.IngressCIDRs, "egressCidrs": s.EgressCIDRs, "blockedCidrs": s.BlockedCIDRs, "dnsCidrs": s.DNSCIDRs}
	networks["podTlsProxyProtocolCidrs"] = s.PodTLSProxyProtocolCIDRs
	if s.Edge != nil {
		networks["edge.ingressCidrs"] = s.Edge.IngressCIDRs
	}
	if a := s.Airlock; a != nil {
		proxy, err := url.Parse(a.ProxyURL)
		if err != nil || (proxy.Scheme != "http" && proxy.Scheme != "https") || proxy.Hostname() == "" || proxy.User != nil {
			return core.InputErrorf("airlock.proxyUrl", "must give the proxy's HTTP or HTTPS URL")
		}
		if a.Profiles == nil || a.CACertificate == nil || (a.CAPrivateKey == nil) == (a.ExistingCASecret == "") || len(a.ClusterRanges) == 0 {
			return core.InputErrorf("airlock", "supply profiles, clusterRanges, caCertificate and exactly one of existingCaSecret or caPrivateKey")
		}
		if a.ExistingCASecret != "" && !dnsSubdomain(a.ExistingCASecret) || a.CAConfigNamespace != "" && !dnsLabel(a.CAConfigNamespace) {
			return core.InputErrorf("airlock.existingCaSecret", "name a Kubernetes Secret and, if set, its consumer's CA ConfigMap namespace")
		}
		for _, namespace := range a.ClientNamespaces {
			if !dnsLabel(namespace) {
				return core.InputErrorf("airlock.clientNamespaces", "each entry must be a Kubernetes namespace name")
			}
		}
		if certificate, ok := a.CACertificate.(pulumi.String); ok {
			if _, err := googleBrokerCertificateBundle(string(certificate)); err != nil {
				return err
			}
		}
		networks["airlock.clusterRanges"], networks["airlock.clientCidrs"] = a.ClusterRanges, a.ClientCIDRs
		runtime.ProfilesFile, runtime.AirlockProxyURL = googleBrokerProfilesPath, a.ProxyURL
		runtime.AirlockListenAddr = fmt.Sprintf("0.0.0.0:%d", googleBrokerProxy)
		if len(s.PodTLSProxyProtocolCIDRs) != 0 {
			runtime.AirlockListenAddr = fmt.Sprintf("127.0.0.1:%d", googleBrokerProxyLocal)
		}
		runtime.AirlockCACertFile, runtime.AirlockCAKeyFile = googleBrokerCAPath+"/tls.crt", googleBrokerCAPath+"/tls.key"
	}
	for _, field := range slices.Sorted(maps.Keys(networks)) {
		for _, raw := range networks[field] {
			prefix, err := netip.ParsePrefix(raw)
			if err != nil || !prefix.Addr().Is4() || prefix.Bits() == 0 || prefix.Masked() != prefix {
				return core.InputErrorf(field, "%s needs specific canonical IPv4 CIDRs", field)
			}
		}
	}
	mounts, err := s.resolveSecretManagerMounts()
	if err != nil {
		return err
	}
	s.secretMounts = mounts
	if err := s.resolveRuntimeFiles(&runtime); err != nil {
		return err
	}
	settings := brokersettings.BrokerSettings{}
	if s.Settings != nil {
		settings = *s.Settings
	}
	if err := s.addLegacyRuntimeSettings(runtime.ProviderEnvironment); err != nil {
		return err
	}
	env, err := settings.Environment(runtime)
	if err != nil {
		return err
	}
	if s.Airlock != nil {
		env["BROKER_AIRLOCK_CLUSTER_RANGES"] = strings.Join(s.Airlock.ClusterRanges, ",")
	}
	env["BROKER_SECRETS_STORE"], env["BROKER_SECRETS_PREFIX"] = "gcp-secret-manager", s.prefix
	if s.PodTLSImage != "" {
		env[googleBrokerProxyHeader] = "X-Forwarded-For"
	}
	if edge := s.Edge; edge != nil {
		if s.SignIn == nil || s.MachineLoginURL == "" || len(edge.IngressCIDRs) == 0 {
			return core.InputErrorf("edge", "edge needs signIn, machineLoginUrl and trusted ingressCidrs")
		}
		public, err := url.Parse(edge.URL)
		if err != nil || public.Scheme != "https" || !dnsSubdomain(public.Hostname()) || public.User != nil ||
			public.Path != "" || public.RawQuery != "" || public.ForceQuery || public.Fragment != "" || strings.EqualFold(public.Hostname(), s.Hostname) {
			return core.InputErrorf("edge.url", "give a distinct HTTPS origin without credentials, path, query or fragment")
		}
		login, err := url.Parse(edge.MachineLoginURL)
		if err != nil || login.Scheme != "https" || login.Hostname() == "" || login.User != nil || login.RawQuery != "" || login.ForceQuery || login.Fragment != "" {
			return core.InputErrorf("edge.machineLoginUrl", "give the edge's HTTPS machine-login page")
		}
		env["BROKER_EDGE_URL"] = edge.URL
		env["BROKER_EDGE_MACHINE_LOGIN_URL"] = edge.MachineLoginURL
		env["BROKER_EDGE_LISTEN_ADDR"] = fmt.Sprintf("127.0.0.1:%d", googleBrokerEdge)
	}
	if len(s.RuntimeEnvironment) != 0 {
		if err := s.validateLegacyRuntimeSettings(env); err != nil {
			return err
		}
	}
	if err := s.checkSecretMounts(); err != nil {
		return err
	}
	s.env = env
	return nil
}

var googleBrokerPhysicalKeys = []string{
	"serviceAccount", "deployment", "service", "ingress", "ingressPolicy", "egressPolicy", "availabilityBudget",
	"certificate", "tlsConfig", "databaseSecret", "signInClass", "exchangeAccountsClass", "natsClass", "policyActivationClass",
	"airlockProfiles", "airlockCA", "airlockPublicCA", "probe", "podMonitoring",
	"backupFailures", "backupSuccesses", "httpsProbeFailures", "httpsProbeRuns",
	"backupProbe", "backupProbeServiceAccount", "backupProbeEgressPolicy", "backupProbeResults",
}

func googleBrokerAdoptionKey(key string) bool {
	return slices.Contains(googleBrokerPhysicalKeys, key) || slices.Contains([]string{
		"namespace", "databaseInstance", "database", "databaseUser", "databasePassword", "keyRing", "key",
		"secretManagerAgent", "secretManagerKeyGrant", "secretViewer", "secretAccessor", "signInGrant", "exchangeAccountsGrant",
		"natsSeedGrant", "natsIssuerSeedGrant", "natsXkeySeedGrant", "sqlClient",
		"candidateProfilesGrant", "candidateSettingsGrant", "policyActivationRequestGrant",
		"candidateAirlockCertificateGrant", "candidateAirlockKeyGrant",
		"alert-unservable", "alert-refusals", "alert-pending", "alert-serverErrors", "alert-policyAge",
		"alert-backup", "alert-backup-missing", "alert-downtime", "alert-probeMissing",
		"backupProbeRole", "backupProbeGrant", "alert-backup-probe-unavailable",
	}, key)
}

func (s googleBrokerSettings) logical(key string) string {
	var name strings.Builder
	name.WriteString(s.name)
	name.WriteByte('-')
	var previous rune
	for _, c := range key {
		if unicode.IsUpper(c) && !unicode.IsUpper(previous) {
			name.WriteByte('-')
		}
		name.WriteRune(unicode.ToLower(c))
		previous = c
	}
	return name.String()
}

func (s googleBrokerSettings) physical(key string) string {
	return cmp.Or(s.Names[key], s.logical(key))
}

func (s googleBrokerSettings) options(comp *SecretsBroker, key string, more ...pulumi.ResourceOption) []pulumi.ResourceOption {
	opts := []pulumi.ResourceOption{pulumi.Parent(comp)}
	if previous := s.Adopt[key]; previous != "" {
		alias := pulumi.Alias{Name: pulumi.String(previous), NoParent: pulumi.Bool(true)}
		if strings.HasPrefix(previous, "urn:") {
			alias = pulumi.Alias{URN: pulumi.URN(previous)}
		}
		opts = append(opts, pulumi.Aliases([]pulumi.Alias{alias}))
	}
	return append(opts, more...)
}

// NewSecretsBroker deploys Cipher with its Kubernetes and Google Cloud resources.
func NewSecretsBroker(ctx *pulumi.Context, name string, args *SecretsBrokerArgs, opts ...pulumi.ResourceOption) (*SecretsBroker, error) {
	if bus.HoldsSeed(name) {
		return nil, fmt.Errorf("%s: %w", googleSecretsBrokerType, core.SeedRefusal("the component's name"))
	}
	if err := core.RefuseSeededPlainInputs(*args, reflect.TypeFor[pulumi.Input]()); err != nil {
		return nil, fmt.Errorf("%s %s: %w", googleSecretsBrokerType, name, err)
	}
	checked := *args
	if err := core.WrapSeedInputs(&checked, googleSecretsBrokerType+" "+name, true); err != nil {
		return nil, err
	}
	s, err := resolveGoogleBroker(name, &checked)
	if err != nil {
		return nil, fmt.Errorf("%s %s: %w", googleSecretsBrokerType, name, err)
	}
	packages := []string{"gcp", "kubernetes"}
	if s.database.ExistingURLSecret == "" {
		packages = append(packages, "random")
	}
	for _, pkg := range packages {
		if err := providers.Require(ctx.Context(), googleSecretsBrokerType, pkg, opts...); err != nil {
			return nil, err
		}
	}
	component := &SecretsBroker{}
	if err := ctx.RegisterComponentResource(googleSecretsBrokerType, name, component, opts...); err != nil {
		return nil, err
	}
	if err := newGoogleBroker(ctx, component, s); err != nil {
		return nil, err
	}
	return component, nil
}
