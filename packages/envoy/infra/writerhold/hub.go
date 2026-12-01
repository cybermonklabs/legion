package writerhold

import (
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/nats-io/nats.go"
	compute "google.golang.org/api/compute/v1"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
	"k8s.io/client-go/tools/clientcmd"

	"github.com/sjawhar/envoy/infra/seed"
	"github.com/sjawhar/envoy/internal/bus/signedrecord"
	"github.com/sjawhar/envoy/internal/holdrecord"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsurl"
)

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
	// MintersJob is the name of the Job a command that sets a hold creates from the CronJob
	// envoy-minters-audit/minters-auditor to run the minter auditor, whose log is the report it
	// checks (PreflightMinters).
	MintersJob string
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
	flags.StringVar(&h.MintersJob, "minters-job", "", "the Job to create from CronJob envoy-minters-audit/minters-auditor, whose log is the minter report")
	flags.Func("nats", "a hub client URL, repeatable", func(v string) error { h.NATS = append(h.NATS, v); return nil })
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
// with no --hold (holdID empty), what setting a hold of its own takes (--minters-job,
// --probe-token-file), each "--<name> is required".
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
		need("minters-job", h.MintersJob)
		need("probe-token-file", h.ProbeTokenFile)
	}
	return problems
}

// RefusedNATSURL reports whether h's --nats URLs hold one no command of the hold dials, once it has
// written to stderr, under program's name, the fixed line that says why. Every command that takes
// HubFlags (`envoy-infra hold`, `envoy-infra streams`, `envoy-infra buckets`) runs it once its flags
// are read and before anything connects. The operator connects through nats.go itself, every
// --nats URL joined with commas (ConnectOperator), and a break-glass create through bus with
// bus.AllowRemoteEnvVar set, so nats.go is handed any URL. So it refuses a URL with white space at
// either end: bus reads the URL trimmed, and nats.go as given, so the two would read different
// URLs, and nats.go's parse would fail only after a connect's tries a second apart. And it refuses
// a URL nats.go would not read as written, by bus's own reading of a server list before any dial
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

// Records opens the operator's client of the broker's hold routes, with the signing key from
// Secret Manager when signing.
func (h HubFlags) Records(ctx context.Context, signing bool) (*holdrecord.Client, error) {
	return openRecords(ctx, h, signing, openKeys)
}

// Operator opens the operator's reach of the hub: its Kubernetes objects through the in-cluster
// configuration (the operator's Job) or KUBECONFIG's, the Compute API for its disks, and its NATS
// client URLs, with the operator's and the probe's credentials.
func (h HubFlags) Operator(ctx context.Context) (*Operator, error) { return openOperator(ctx, h) }

// SigningKey reads the private half of the operator's hold signing key from h.KeySecret's served
// version in Secret Manager, as Records does when signing. A command that signs a record of its
// own outside the hold's routes (t-7's consumer-names backup) reads it here.
func (h HubFlags) SigningKey(ctx context.Context) (ed25519.PrivateKey, error) {
	store, err := openKeys(ctx)
	if err != nil {
		return nil, err
	}
	return signingKey(ctx, store, h.KeySecret)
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
		BrokerURL:  h.BrokerURL,
		Token:      tokenFromFile(h.TokenFile),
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

// tokenFromFile reads the token at path at each call: the kubelet rewrites a projected token in
// place.
func tokenFromFile(path string) func(context.Context) (string, error) {
	return func(context.Context) (string, error) {
		raw, err := os.ReadFile(path)
		if err != nil {
			return "", fmt.Errorf("read the token file %s: %w", path, err)
		}
		token := strings.TrimSpace(string(raw))
		if token == "" {
			return "", fmt.Errorf("the token file %s is empty", path)
		}
		return token, nil
	}
}

// openKeys opens Secret Manager, as `envoy-infra seed --store gcp-secret-manager` does.
func openKeys(ctx context.Context) (KeyStore, error) { return seed.OpenGCP(ctx, "", "") }

// ConnectOperator connects to urls as the operator: its platform token from tokenFile, read at each
// connect, in CONNECT's password (natscred.Service), with its reply inboxes under
// natsgrant.OperatorInbox, the one prefix the operator's grant subscribes. The auth service decides
// it under the hold row's phase at that moment, and decides it again at each reconnect.
func ConnectOperator(urls []string, tokenFile, name string) (*nats.Conn, error) {
	credential, _ := natscred.Service(natscred.ServiceFile(tokenFile, "--token-file"))
	return nats.Connect(strings.Join(urls, ","), credential, nats.CustomInboxPrefix(natsgrant.OperatorInbox),
		nats.Name(name), nats.Timeout(10*time.Second), nats.MaxReconnects(-1))
}

// openOperator is the real Operator of h.
func openOperator(ctx context.Context, h HubFlags) (*Operator, error) {
	config, err := rest.InClusterConfig()
	if err != nil {
		config, err = clientcmd.NewNonInteractiveDeferredLoadingClientConfig(clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{}).ClientConfig()
		if err != nil {
			return nil, fmt.Errorf("no Kubernetes configuration, in the cluster or in KUBECONFIG: %w", err)
		}
	}
	client, err := kubernetes.NewForConfig(config)
	if err != nil {
		return nil, err
	}
	computeService, err := compute.NewService(ctx)
	if err != nil {
		return nil, fmt.Errorf("open the Compute API: %w", err)
	}
	return &Operator{
		Hub: KubeHub{Client: client, Namespace: h.Namespace, StatefulSet: h.StatefulSet, ConfigMap: h.ConfigMap,
			Forward: APIForwarder{Config: config}},
		Auditor: client,
		Disks:   ComputeDisks{Service: computeService},
		URLs:    h.NATS,
		Connect: func(context.Context) (*nats.Conn, error) {
			return ConnectOperator(h.NATS, h.TokenFile, "envoy-infra hold")
		},
		ProbeToken: natscred.ServiceFile(h.ProbeTokenFile, "--probe-token-file").Read,
	}, nil
}
