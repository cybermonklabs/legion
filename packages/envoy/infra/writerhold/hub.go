package writerhold

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	compute "google.golang.org/api/compute/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sjawhar/envoy/infra/internal/flagerr"
	"github.com/sjawhar/envoy/infra/internal/operatorname"
	"github.com/sjawhar/envoy/infra/seed"
	"github.com/sjawhar/envoy/infra/writerhold/internal/dialobserve"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsurl"
)

// Host is the physical reach of the hub's declared servers: the one part of the hold that depends
// on where and how the servers run. KubeHub, the clustered hub through the Kubernetes API, is the
// one a real run takes (openOperator). A Host reads and acts, and decides nothing: each method
// returns what it read, or what it found against the facts it was handed, and the hold's own steps
// make every decision on those (Precondition's render check, the new server id, the routes, the
// probe, the /varz version and config_digest, the store binding, the barriers, the writer census,
// the report, the row and the journal). A fact a Host cannot read is its error, which the hold
// reads as UNKNOWN (hostUnknown), never as a pass.
type Host interface {
	// Servers are the declared servers' names, in their order.
	Servers(ctx context.Context) ([]string, error)
	// Reach opens address, host:port, which reaches port of server alone until stop is called:
	// MonitorPort, its HTTP monitoring port, or ClientPort, its own client port. A Host whose
	// servers listen on other ports maps each of the two to that server's own.
	Reach(ctx context.Context, server string, port int) (address string, stop func(), err error)
	// Source reads how the declared servers start, raw, for Precondition to parse and check.
	Source(ctx context.Context) (*Source, error)
	// Store reads server's store binding now: its claim (r.Claim), the store the claim is bound to
	// (Volume) and, on a DiskHost, that store's disk with its id. unbound names why the claim is
	// bound to no store of its own, a finding the hold names (UNKNOWN at step 1, a refusal at the
	// proof); a read that fails is its error, an UNKNOWN of step.
	Store(ctx context.Context, r *Render, server, step string) (b ClaimBinding, unbound string, err error)
	// Verify reads server's running process and returns each finding where it does not run r's
	// checked configuration and binary: the configuration's record changed since step 1, a launch
	// record other than step 1's, a binary other than r.Image. The hold adds its own findings on
	// the server's /varz and its store binding.
	Verify(ctx context.Context, r *Render, server string) (findings []string, err error)
	// Restart stops server's process and returns once a new process of it is up, within limit
	// (ctx's deadline), with how the old one exited. It stops no server's process while another
	// declared server is down (KubeHub's eviction, under the hub's disruption budget); the hold
	// proves the new process afterwards.
	Restart(ctx context.Context, server string, limit time.Duration) (Exit, error)
}

// hostUnknown is err, a Host's failure to read or to act, as UNKNOWN of step naming what: an
// *Unknown the Host made stays as it is, and any other error becomes one, so a fact the hold could
// not read never reads as a refusal or a pass.
func hostUnknown(step string, err error, format string, args ...any) error {
	var unknown *Unknown
	if errors.As(err, &unknown) {
		return err
	}
	return unknownf(step, err, format, args...)
}

// noHost is the UNKNOWN, in step, of a hold handed no Host to reach the hub's servers through.
func noHost(step string) error {
	return unknownf(step, nil, "the hold has no host to reach the hub's servers through")
}

// Hub is the hold's reach of the hub: its Host, and each server's monitoring port (Monitor) and
// own client address (ClientURL), each over the address the Host's Reach opens, the monitoring
// port read with HTTP.
type Hub struct {
	Host Host
	// HTTP reads each monitoring port; http.DefaultClient when nil.
	HTTP *http.Client
}

// Monitor opens server's monitoring port, which stop closes.
func (h Hub) Monitor(ctx context.Context, server string) (Monitor, func(), error) {
	address, stop, err := h.Host.Reach(ctx, server, MonitorPort)
	if err != nil {
		return nil, nil, err
	}
	return NewHTTPMonitor("http://"+address, h.HTTP), stop, nil
}

// ClientURL opens server's own client port alone, the address the probe dials to show that this
// one server refuses it, which stop closes.
func (h Hub) ClientURL(ctx context.Context, server string) (string, func(), error) {
	address, stop, err := h.Host.Reach(ctx, server, ClientPort)
	if err != nil {
		return "", nil, err
	}
	return "nats://" + address, stop, nil
}

// HubFlags are the flags by which a command of the hold reaches the secrets broker's hold routes
// and the clustered hub: `envoy-infra hold`, `envoy-infra streams` and `envoy-infra buckets` take
// the same ones.
type HubFlags struct {
	// BrokerURL is the secrets broker's base URL, TokenFile the operator's ServiceAccount token
	// for the broker's NATS audience, read at each use, and VerifyKeys the broker's
	// BROKER_NATS_HOLD_SIGNING_KEYS, the keys the hold's rows and records verify under.
	BrokerURL, TokenFile, VerifyKeys string
	// KeySecret is the Secret Manager secret of the operator's signing key
	// (projects/<p>/secrets/SigningKeySecret), which every command that writes the hold reads.
	KeySecret string
	// NATS are the hub's client URLs, and ProbeTokenFile the hold probe's platform token.
	NATS           []string
	ProbeTokenFile string
	// Namespace, StatefulSet and ConfigMap name the clustered hub's Kubernetes objects.
	Namespace, StatefulSet, ConfigMap string
}

// Register defines the flags on flags, with the hub's names as their defaults.
func (h *HubFlags) Register(flags *flag.FlagSet) {
	h.Namespace, h.StatefulSet, h.ConfigMap = DefaultNamespace, DefaultStatefulSet, DefaultConfigMap
	flags.StringVar(&h.BrokerURL, "broker-url", "", "the secrets broker's base URL")
	flags.StringVar(&h.TokenFile, "token-file", "", "the operator's ServiceAccount token")
	flags.StringVar(&h.VerifyKeys, "verify-keys", "", "BROKER_NATS_HOLD_SIGNING_KEYS")
	flags.StringVar(&h.KeySecret, "signing-key-secret", "", "projects/<project>/secrets/"+SigningKeySecret)
	flags.Var((*flagerr.StringList)(&h.NATS), "nats", "a hub client URL, repeatable")
	flags.StringVar(&h.ProbeTokenFile, "probe-token-file", "", "the hold probe's platform token")
	flags.StringVar(&h.Namespace, "kube-namespace", h.Namespace, "the hub's namespace")
	flags.StringVar(&h.StatefulSet, "statefulset", h.StatefulSet, "the hub's StatefulSet")
	flags.StringVar(&h.ConfigMap, "configmap", h.ConfigMap, "the hub's ConfigMap")
}

// HubFlagNames are the names of the flags Register defines.
func HubFlagNames() []string {
	flags := flag.NewFlagSet("", flag.ContinueOnError)
	var h HubFlags
	h.Register(flags)
	var names []string
	flags.VisitAll(func(f *flag.Flag) { names = append(names, f.Name) })
	return names
}

// Problems names each flag of h a held command lacks: the broker's (--broker-url, --token-file,
// --verify-keys), the signing key's (--signing-key-secret) and the hub's client URLs (--nats), and,
// with no --hold (holdID empty), what setting a hold of its own takes (--probe-token-file), each
// "--<name> is required".
func (h HubFlags) Problems(holdID string) []string {
	var problems []string
	need := func(name, value string) {
		if value == "" {
			problems = append(problems, "--"+name+" is required")
		}
	}
	need("broker-url", h.BrokerURL)
	need("token-file", h.TokenFile)
	need("verify-keys", h.VerifyKeys)
	need("signing-key-secret", h.KeySecret)
	if len(h.NATS) == 0 {
		problems = append(problems, "--nats is required: the hub's client URLs")
	}
	if holdID == "" {
		need("probe-token-file", h.ProbeTokenFile)
	}
	return problems
}

// RefusedNATSURL reports whether h's --nats URLs hold one no command of the hold dials, once it has
// written to stderr, under program's name, the fixed line that says why. Every command that takes
// HubFlags (`envoy-infra hold`, `envoy-infra streams`, `envoy-infra buckets`) runs it once its flags
// are read and before anything connects. The operator connects through nats.go itself, every
// --nats URL joined with commas (ConnectOperator), so nats.go is handed any URL. So it refuses a
// URL with white space at either end: bus reads the URL trimmed, and nats.go as given, so the two
// would read different URLs, and nats.go's parse would fail only after a connect's tries a second
// apart. And it refuses a URL nats.go would not read as written, by bus's own reading of a server
// list before any dial
// (natsurl.Check): one that does not parse, such as a port that is no number, and one whose user
// info a parse does not read where it is written - a `/`, `?` or `#` in its user or password ends
// the authority there, and nats.go would dial the credential's head as the host. Neither line
// prints any part of the URL, not even the host: a line naming the server would name what the
// parse read as the host, and nats.go's own parse error quotes the whole URL.
func (h HubFlags) RefusedNATSURL(stderr io.Writer, program string) bool {
	for _, url := range h.NATS {
		if url != strings.TrimSpace(url) {
			fmt.Fprintln(stderr, program+": connect: the --nats URL starts or ends with white space (a space, a tab or a line break), so it is not dialed and no part of it is printed: give it with none")
			return true
		}
	}
	if _, position, _ := natsurl.Check(h.NATS); position != 0 {
		fmt.Fprintln(stderr, program+": connect: the --nats URL does not parse as user info and a server, so no part of it is printed: percent-encode every character of its user and its password but letters, digits and `-._~` (`/`, `?`, `#`, `@` and `:` among them)")
		return true
	}
	return false
}

// signingKey reads the private half from store's served version of secret.
func signingKey(ctx context.Context, store KeyStore, secret string) (ed25519.PrivateKey, error) {
	_, value, err := store.Current(ctx, secret)
	if err != nil {
		return nil, fmt.Errorf("read the signing key from %s: %w", secret, err)
	}
	defer clear(value)
	seedBytes, err := base64.RawURLEncoding.Strict().DecodeString(strings.TrimSpace(string(value)))
	if err != nil || len(seedBytes) != ed25519.SeedSize {
		return nil, fmt.Errorf("%s's served version is not the unpadded base64url of a %d-byte Ed25519 seed (not echoed)", secret, ed25519.SeedSize)
	}
	defer clear(seedBytes)
	return ed25519.NewKeyFromSeed(seedBytes), nil
}

// openRecords opens the operator's client of h's broker: the token read from h.TokenFile at each
// request, the verify keys parsed from h.VerifyKeys, and, when signing, the private half from the
// key store.
func openRecords(ctx context.Context, h HubFlags, signing bool, keys func(context.Context) (KeyStore, error)) (*holdrecord.Client, error) {
	verify, err := signedrecord.ParsePublicKeys("--verify-keys", h.VerifyKeys)
	if err != nil {
		return nil, err
	}
	cfg := holdrecord.Config{
		BrokerURL: h.BrokerURL,
		// The token is read at each request: the kubelet rewrites a projected token in place. Its
		// read error names the flag, never the file's path, where a pasted token would sit.
		Token:      func(context.Context) (string, error) { return natscred.ServiceFile(h.TokenFile, "--token-file").Read() },
		VerifyKeys: verify,
		HTTP:       &http.Client{Timeout: 30 * time.Second},
	}
	if signing {
		store, err := keys(ctx)
		if err != nil {
			return nil, err
		}
		if cfg.SigningKey, err = signingKey(ctx, store, h.KeySecret); err != nil {
			return nil, err
		}
	}
	return holdrecord.New(cfg)
}

// openKeys opens Secret Manager, as `envoy-infra seed --store gcp-secret-manager` does.
func openKeys(ctx context.Context) (KeyStore, error) { return seed.OpenGCP(ctx, "", "") }

// ConnectOperator connects to urls as the operator: its platform token from tokenFile, read at each
// connect, in CONNECT's password (natscred.Service), with its reply inboxes under
// natsgrant.OperatorInbox, the one prefix the operator's grant subscribes. The auth service decides
// it under the hold row's phase at that moment, and decides it again at each reconnect. The
// connection presents the operator's one client name (operatorname.Name), `envoy-infra hold`
// with this binary's build and selection-ttl after it, the name every test that connects as the
// operator presents too.
func ConnectOperator(urls []string, tokenFile string) (*nats.Conn, error) {
	return connectOperatorNamed(urls, tokenFile, operatorname.Name())
}

// connectOperatorNamed is ConnectOperator's connection presenting clientName as it is given.
func connectOperatorNamed(urls []string, tokenFile, clientName string) (*nats.Conn, error) {
	return connectObservedOperator(urls, tokenFile, clientName, nil)
}

func operatorOptions(tokenFile, name string, timeout time.Duration) []nats.Option {
	credential, _ := natscred.Service(natscred.ServiceFile(tokenFile, "--token-file"))
	return []nats.Option{credential, nats.CustomInboxPrefix(natsgrant.OperatorInbox),
		nats.Name(name), nats.Timeout(timeout), nats.MaxReconnects(-1)}
}

func connectObservedOperator(urls []string, tokenFile, name string, observer *dialobserve.Observer) (*nats.Conn, error) {
	timeout := 10 * time.Second
	options := operatorOptions(tokenFile, name, timeout)
	dialer, observed := observer.Options(dialobserve.OperatorInitial, urls, timeout)
	options = append(options, observed...)
	nc, err := nats.Connect(strings.Join(urls, ","), options...)
	dialer.Connected(err)
	return nc, err
}

// NewOperator is the operator's reach of the hub h names through host: the hub's client URLs
// (--nats), the operator's connection to them (ConnectOperator, with --token-file) and the probe's
// credential (--probe-token-file), as every run of the hold's commands reads them. It sets no
// Kubernetes client (Operator.Kube).
func NewOperator(h HubFlags, host Host) *Operator {
	var observer *dialobserve.Observer
	if provider, ok := host.(dialobserve.Provider); ok {
		observer = provider.DialObserver()
	}
	return &Operator{
		Hub:      Hub{Host: host},
		URLs:     h.NATS,
		observer: observer,
		Connect: func(context.Context) (*nats.Conn, error) {
			return connectObservedOperator(h.NATS, h.TokenFile, operatorname.Name(), observer)
		},
		ProbeToken: natscred.ServiceFile(h.ProbeTokenFile, "--probe-token-file").Read,
	}
}

// openOperator opens a real run's reach of the hub h names (NewOperator): its Kubernetes objects
// through KubeHub, with the in-cluster configuration (the operator's Job) or KUBECONFIG's
// (operatorConfig), the Compute API for its disks (ComputeDisks), and the same Kubernetes client as
// the Operator's own (Operator.Kube).
func openOperator(ctx context.Context, h HubFlags) (*Operator, error) {
	config, inCluster, err := operatorConfig()
	if err != nil {
		return nil, err
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	computeService, err := compute.NewService(ctx)
	if err != nil {
		return nil, fmt.Errorf("open the Compute API: %w", err)
	}
	op := NewOperator(h, KubeHub{Client: client, Namespace: h.Namespace, StatefulSet: h.StatefulSet, ConfigMap: h.ConfigMap,
		Forward: APIForwarder{Config: config}, Disks: ComputeDisks{Service: computeService}, inCluster: inCluster})
	op.Kube = client
	return op, nil
}

// operatorConfig is the Kubernetes configuration a real run reaches the hub with: the in-cluster
// one, the operator's Job's own ServiceAccount, with inCluster true; else KUBECONFIG's, with
// inCluster false, which the source-closure proof does not read through (KubeHub.operatorIdentity).
func operatorConfig() (config *rest.Config, inCluster bool, err error) {
	config, err = rest.InClusterConfig()
	if err == nil {
		return config, true, nil
	}
	config, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{}).ClientConfig()
	if err != nil {
		return nil, false, fmt.Errorf("no Kubernetes configuration, in the cluster or in KUBECONFIG: %w", err)
	}
	return config, false, nil
}
