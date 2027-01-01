package gcp

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"os"
	"path/filepath"
	"testing"
	"time"

	corev1 "github.com/pulumi/pulumi-kubernetes/sdk/v4/go/kubernetes/core/v1"
	"github.com/pulumi/pulumi/sdk/v3/go/pulumi"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsversion"
)

type CloudConfig = cloudConfig

func UserInputs() []string {
	var inputs []string
	for _, kind := range userKinds(NATSUserArgs{}) {
		inputs = append(inputs, kind.input)
	}
	return inputs
}

var (
	ShellCommand                     = shellCommand
	ShellCommandUntilTheTestDeadline = shellCommandUntilTheTestDeadline
	ScriptContext                    = scriptContext
	UntilTheTestDeadline             = untilTheTestDeadline
	NewDispatchMigrateJob            = newDispatchMigrateJob
)

func ResolveNatsHub(args *NatsHubArgs) error {
	_, err := newSettings(args)
	return err
}

func CloudConfigOf(args *NatsHubArgs) (CloudConfig, string, error) {
	s, err := newSettings(args)
	if err != nil {
		return CloudConfig{}, "", err
	}
	return s.vm.document(), s.userData, nil
}

func NatsHubAuthConf(args *NatsHubArgs) (string, error) {
	s, err := newSettings(args)
	if err != nil {
		return "", err
	}
	return s.vm.natsConf, nil
}

// HubAuthorization is the authorization both hubs build from users, a seeded listener of
// listenerMachineID whose seed's public key is listenerNKey, and session, with no callout, for the
// tests of each user's kind and of how the refusal names the hub's own users.
func HubAuthorization(users []NATSUserArgs, listenerMachineID, listenerNKey string, session *SessionUserArgs) (core.Authorization, error) {
	protected := &ProtectedConsumersArgs{Projects: []string{"INFRA"}, ListenerMachineIDs: []string{listenerMachineID}}
	for _, user := range users {
		for _, id := range []*string{user.ListenerMachineID, user.DispatchMachineID} {
			if id != nil {
				protected.ListenerMachineIDs = append(protected.ListenerMachineIDs, *id)
			}
		}
	}
	return authorization(users, &listenerUser{path: "listener", machineID: listenerMachineID, nkey: listenerNKey}, session, nil, false, nil, protected)
}

// RefuseProtectedSubjects is both hubs' refusal of a user of auth whose publish rules admit a
// protected subject, with the seeded listener declared at listenerPath, for the test of how it
// names the hub's own listener's user and the session user.
func RefuseProtectedSubjects(auth core.Authorization, listenerPath string) error {
	return auth.RefuseProtectedSubjects(listenerPath)
}

// AuthorizationRefusal is both hubs' naming of a refusal of their authorization's render.
var AuthorizationRefusal = authorizationRefusal

// ClusteredNatsHubSettings are a clustered hub's resolved settings. PodAnnotations are the
// pod-template annotations the hub's authorization calls for.
type ClusteredNatsHubSettings struct {
	Name, Namespace, ServiceName, ServiceURL    string
	NatsImage, ReloaderImage, ExporterImage     string
	NatsReplicas, StreamMaxBytes                int
	DiskSizeGb, MaxFileStoreGb                  int
	NatsCPU, NatsMemory                         string
	StorageClassName, PriorityClassName         string
	ClientNamespaces                            []string
	MonitorNamespaces                           []string
	MetricsNamespaces                           []string
	AuthConf                                    string
	PodAnnotations                              map[string]string
	PodSelector                                 map[string]string
	Tailnet                                     *ClusteredHubTailnetSettings
	Listener                                    *ClusteredHubListenerSettings
	RouteSecretName, RouteSecretKey, RouteStage string
}

type ClusteredHubTailnetSettings struct {
	ServiceName, TailnetDNSName     string
	Tags                            []string
	Replicas                        int
	TailscaleImage                  string
	TailnetNatsURL, TailnetEnvoyURL string
}

type ClusteredHubListenerSettings struct {
	Image, MachineID              string
	SeedSecretName, SeedSecretKey string
	ClientNamespaces              []string
	CPU, Memory                   string
	Env                           []string
}

func ResolveClusteredNatsHub(args *ClusteredNatsHubArgs) (ClusteredNatsHubSettings, error) {
	s, err := newClusteredHubSettings(args)
	if err != nil {
		return ClusteredNatsHubSettings{}, err
	}
	settings := ClusteredNatsHubSettings{
		Name: s.name, Namespace: s.namespace, ServiceName: s.serviceName, ServiceURL: s.serviceURL,
		NatsImage: s.images.nats, ReloaderImage: s.images.reloader, ExporterImage: s.images.exporter,
		NatsReplicas: s.natsReplicas, StreamMaxBytes: s.streamMaxBytes,
		DiskSizeGb: s.size.diskSizeGb, MaxFileStoreGb: s.size.maxFileStoreGb,
		NatsCPU: s.size.natsCPU, NatsMemory: s.size.natsMemory,
		StorageClassName: s.storageClassName, PriorityClassName: s.priorityClassName,
		ClientNamespaces: s.clientNamespaces, MonitorNamespaces: s.monitorNamespaces, MetricsNamespaces: s.metricsNamespaces,
		AuthConf:       s.authConf,
		PodAnnotations: s.podAnnotations,
		PodSelector:    clusteredHubSelector(s.name),
	}
	if t := s.tailnet; t != nil {
		settings.Tailnet = &ClusteredHubTailnetSettings{
			ServiceName: t.serviceName, TailnetDNSName: t.tailnetDNSName, Tags: t.tags, Replicas: t.replicas,
			TailscaleImage: t.tailscaleImage, TailnetNatsURL: t.natsURL, TailnetEnvoyURL: t.envoyURL,
		}
	}
	if l := s.listener; l != nil {
		settings.Listener = &ClusteredHubListenerSettings{
			Image: l.image, MachineID: l.machineID, SeedSecretName: l.seedSecretName, SeedSecretKey: l.seedSecretKey,
			ClientNamespaces: l.clientNamespaces, CPU: l.cpu, Memory: l.memory, Env: l.env,
		}
	}
	if r := s.route; r != nil {
		settings.RouteSecretName, settings.RouteSecretKey, settings.RouteStage = r.secretName, r.secretKey, r.stage.String()
	}
	return settings, nil
}

var ClusteredHubRouteStages = clusteredHubRouteStageNames[:]

func ClusteredHubListenerNamed(args *ClusteredNatsHubArgs, path string) (env []string, issuer, audience string, accounts []string, err error) {
	s, err := newClusteredHubSettings(args)
	if err != nil {
		return nil, "", "", nil, err
	}
	l, _, err := clusteredHubListenerArgs(args)
	if err != nil {
		return nil, "", "", nil, err
	}
	listener, _, err := newClusteredHubListenerSettings(args, l, path, s)
	if err != nil {
		return nil, "", "", nil, err
	}
	if c := listener.credential; c != nil {
		return listener.env, c.issuer, c.audience, c.accounts, nil
	}
	return listener.env, "", "", nil, nil
}

var RefuseClusteredHubSecret = refuseClusteredHubSecret

var ProtectClusteredHubStatefulSet = protectClusteredHubStatefulSet

// RegisterClusteredHubChart registers the hub's chart through newClusteredHubChart, the seam
// newClusteredHubKubernetes registers it through, from the values args resolve to once edit has
// changed them, for the test of the chart's JetStream domain check.
func RegisterClusteredHubChart(ctx *pulumi.Context, args *ClusteredNatsHubArgs, edit func(values pulumi.Map), opts ...pulumi.ResourceOption) error {
	s, err := newClusteredHubSettings(args)
	if err != nil {
		return err
	}
	values := clusteredHubChartValues(s)
	edit(values)
	_, err = newClusteredHubChart(ctx, s, values, opts...)
	return err
}

const (
	TailnetShutdownSeconds              = tailnetShutdownSeconds
	ClusteredHubListenerShutdownSeconds = clusteredHubListenerShutdownSeconds
	ClusteredHubListenerGraceSeconds    = clusteredHubListenerGraceSeconds
)

// DispatchConnectionsPerPod is the default connection demand of an app pod running all roles
// (dispatchConnectionsPerPod), for the connection budget's tests outside the package.
const DispatchConnectionsPerPod = dispatchConnectionsPerPod

type DispatchSettings struct {
	DatabaseVersion        string
	DatabaseName           string
	DatabaseUser           string
	ExistingNetwork        string
	AgentSecretsURL        string
	AppClientID            string
	AppID                  string
	AppKeySecretName       string
	AppKeySecretKey        string
	AppCPU                 string
	AppMemory              string
	AppEphemeral           string
	ProxyEphemeral         string
	PprofPort              int
	ServerURL              string
	SignInDomain           string
	SignInWorkspaceDomains []string
	ConnectionBudget       int
	ConnectionProcesses    int

	GitHubLinkClientSecretName string
	GitHubLinkClientSecretKey  string
}

func ResolveDispatch(args *DispatchArgs) (DispatchSettings, error) {
	s, err := newDispatchSettings(args)
	if err != nil {
		return DispatchSettings{}, err
	}
	budget := s.connectionBudgets[s.hostname]
	settings := DispatchSettings{
		DatabaseVersion:        s.databaseVersion,
		DatabaseName:           s.databaseName,
		DatabaseUser:           s.databaseUser,
		ExistingNetwork:        s.existingNetwork,
		AgentSecretsURL:        s.agentSecretsURL,
		AppClientID:            s.appClientID,
		AppID:                  s.appID,
		AppKeySecretName:       s.appKeySecretName,
		AppKeySecretKey:        s.appKeySecretKey,
		AppCPU:                 s.appResources.appCPU,
		AppMemory:              s.appResources.appMemory,
		AppEphemeral:           s.appResources.appEphemeralStorage,
		ProxyEphemeral:         s.appResources.proxyEphemeralStorage,
		PprofPort:              s.pprofPort,
		ServerURL:              s.serverURL(),
		SignInDomain:           s.signIn.domain,
		SignInWorkspaceDomains: s.signInWorkspaceDomains,
		ConnectionBudget:       budget.budget,
		ConnectionProcesses:    budget.processes,

		GitHubLinkClientSecretName: s.githubLinkClientSecretName,
		GitHubLinkClientSecretKey:  s.githubLinkClientSecretKey,
	}
	return settings, nil
}

type DispatchRoleConnectionTerm = dispatchRoleConnectionTerm

func DispatchRoleConnections(args *DispatchArgs) ([]DispatchRoleConnectionTerm, int, error) {
	s, err := newDispatchSettings(args)
	if err != nil {
		return nil, 0, err
	}
	var previous map[string]int
	if args.ConnectionBudget != nil {
		previous = args.ConnectionBudget.PreviousReplicas
	}
	var terms []dispatchRoleConnectionTerm
	var total int
	for w := range dispatchWorkloads(s, previous) {
		terms = append(terms, w.term)
		total += int(w.term.held().Int64())
	}
	return terms, total, nil
}

type DispatchPoolSetting struct {
	Setting string
	Set     func(*DispatchPoolSizesArgs, *int)
}

func DispatchPoolSettings() []DispatchPoolSetting {
	var settings []DispatchPoolSetting
	for _, row := range &dispatchPoolTable {
		if row.configurable {
			settings = append(settings, DispatchPoolSetting{
				Setting: row.setting,
				Set:     func(sizes *DispatchPoolSizesArgs, value *int) { *row.field(sizes) = value },
			})
		}
	}
	return settings
}

func DispatchKubeconfig(endpoint, ca, name string) string {
	return renderKubeconfig(endpoint, ca, name)
}

func RefuseGkeCluster(endpoint, ca, name string) error {
	return refuseGkeCluster(endpoint, ca, name)
}

func DispatchListenerEnvError(hostname, url string) error {
	_, err := dispatchListenerEnv(dispatchSettings{hostname: hostname, namespace: defaultDispatchNamespace}, corev1.EnvVarArgs{}, hostname+"-listener", url)
	return err
}

func ResolveEventStore(args *EventStoreArgs) error {
	_, err := newEventStoreSettings(args)
	return err
}

// ClusteredHubChartTransform is the transform of a hub without accounts.
func ClusteredHubChartTransform(release string) pulumi.ResourceTransform {
	return clusteredHubChartTransform(clusteredHubSettings{name: release})
}

// ClusteredHubChartTransformWithFile is the transform of a hub with accounts whose file is authConf.
func ClusteredHubChartTransformWithFile(release, authConf string) pulumi.ResourceTransform {
	return clusteredHubChartTransform(clusteredHubSettings{name: release, fileConfigMap: release + "-config-example", authConf: authConf})
}

// ClusteredHubChartTransformOf is the transform of the hub that args describe.
func ClusteredHubChartTransformOf(args *ClusteredNatsHubArgs) (pulumi.ResourceTransform, error) {
	s, err := newClusteredHubSettings(args)
	return clusteredHubChartTransform(s), err
}

// RefuseClusteredHubFile judges authConf as the file of a hub with accounts whose servers run natsImage,
// with rule in place of the rule of this build.
func RefuseClusteredHubFile(authConf, natsImage string, rule natsversion.HubRule) error {
	s := clusteredHubSettings{name: "envoy-nats", fileConfigMap: "envoy-nats-config-example", authConf: authConf}
	s.images.nats = natsImage
	return refuseClusteredHubFile(s, rule)
}

// WebsocketTLS writes a certificate for the hub's WebSocket listener and its key into a directory of its own,
// as tls.crt and tls.key, and gives the client's configuration that takes that certificate alone.
func WebsocketTLS(t *testing.T) (string, *tls.Config) {
	t.Helper()
	dir := t.TempDir()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	require.NoError(t, err)
	template := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		Subject:      pkix.Name{CommonName: "nats.internal.example"},
		DNSNames:     []string{"nats.internal.example"},
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		IsCA:         true, BasicConstraintsValid: true,
		KeyUsage:    x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	require.NoError(t, err)
	keyDER, err := x509.MarshalECPrivateKey(key)
	require.NoError(t, err)
	certPEM := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.crt"), certPEM, 0o600))
	require.NoError(t, os.WriteFile(filepath.Join(dir, "tls.key"), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), 0o600))
	roots := x509.NewCertPool()
	require.True(t, roots.AppendCertsFromPEM(certPEM))
	return dir, &tls.Config{RootCAs: roots, ServerName: "nats.internal.example", MinVersion: tls.VersionTLS12}
}
