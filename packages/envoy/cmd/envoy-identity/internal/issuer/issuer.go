// Package issuer is `envoy-identity issuer`, the token issuer of Envoy's one-machine setup. It
// holds the installation's ES256 key and serves its OpenID discovery document and key set over
// HTTP on the setup's own network, where the auth service trusts it as one more Kubernetes issuer
// (BROKER_K8S_OIDC_ISSUER) and verifies its tokens with the verifier it already has. Every token
// it signs has the shape of a Kubernetes projected token (sub system:serviceaccount:<ns>:<name>).
//
// It keeps each service's token current in a file of its own (tokenfile.Keep): --token writes
// mode 0600, for a service that runs under the issuer's own uid, and --readable-token mode 0644,
// for a reader of another uid whose directory guards the file, as Dispatch's does.
//
// With --socket it is also the registrar of the machine's sessions (sessions.go).
// With --discovery-socket it also serves only public discovery and JWKS to local clients.
package issuer

import (
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	jose "github.com/go-jose/go-jose/v4"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/cmd/envoy-identity/internal/tokenfile"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
)

const (
	longestLifetime  = time.Hour
	shortestLifetime = time.Minute
	keysPath         = "/openid/v1/jwks"
	exitUsage        = 2
)

const usageText = `usage: envoy-identity issuer --key <file> --url <issuer URL> --listen <address> [--lifetime <d>]
    [--token <audience>=<account>=<file>]... [--readable-token <audience>=<account>=<file>]...
    [--discovery-socket <absolute path>]
    [--socket <path> --broker <url> --registrar <account> --registrar-audience <audience>
     --sessions <account> --registration-audience <audience> --exchange-audience <audience>]
  --key the installation's ES256 key, a PKCS #8 PEM P-256 private key.
  --url the issuer's URL, which each token names in iss and the auth service's
    BROKER_K8S_OIDC_ISSUER names; --listen the address its discovery and key set are served on.
  --lifetime each token's life, from 1m to 1h; 1h unless given. Each token is written again at a
    sixth of its life, and 30 s after a failed write.
  --token keeps <account>'s token for <audience> in <file>, mode 0600; --readable-token in mode
    0644. Neither makes a directory.
  --discovery-socket additionally serves only discovery and JWKS on a Unix socket of mode 0660.
    Its existing parent must belong to the issuer uid, with no group or other write permission;
    use a setgid directory for the client service group. Mount the directory read-only in clients.
  --socket serves sessions' tokens on a Unix socket there, registering each session at --broker
    as --registrar, with a token of --registrar-audience, for a pod of --sessions whose token of
    --registration-audience the registration carries; the session gets its pod's token of
    --exchange-audience.
`

// Command runs `envoy-identity issuer` with args, the words after "issuer", until ctx ends. It
// answers 0 when ctx ends, 1 when it cannot read its key, write a token or serve, and 2 for words
// it does not take.
func Command(ctx context.Context, args []string, stderr io.Writer) int {
	return run(ctx, args, stderr, clock.Real(), net.Listen, func() {})
}

type output struct {
	audience, account, file string
	mode                    os.FileMode
}

type outputFlags struct {
	outputs *[]output
	mode    os.FileMode
}

func (f outputFlags) String() string { return "" }

func (f outputFlags) Set(value string) error {
	audience, rest, _ := strings.Cut(value, "=")
	account, file, _ := strings.Cut(rest, "=")
	if audience == "" || account == "" || file == "" {
		return errors.New("want <audience>=<account>=<file>")
	}
	if !oauthwire.AccountSubject.MatchString(account) {
		return fmt.Errorf("the account %q is not system:serviceaccount:<namespace>:<name>", account)
	}
	*f.outputs = append(*f.outputs, output{audience: audience, account: account, file: file, mode: f.mode})
	return nil
}

func run(ctx context.Context, args []string, stderr io.Writer, c clock.Clock, listenOn func(network, address string) (net.Listener, error), ready func()) int {
	fs := flag.NewFlagSet("envoy-identity issuer", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	keyFile := fs.String("key", "", "")
	issuerURL := fs.String("url", "", "")
	listen := fs.String("listen", "", "")
	lifetime := fs.Duration("lifetime", longestLifetime, "")
	var discoverySocket string
	fs.Func("discovery-socket", "", func(path string) error {
		if !filepath.IsAbs(path) {
			return errors.New("--discovery-socket requires an absolute path")
		}
		discoverySocket = filepath.Clean(path)
		return nil
	})
	var outputs []output
	fs.Var(outputFlags{&outputs, 0o600}, "token", "")
	fs.Var(outputFlags{&outputs, 0o644}, "readable-token", "")
	var s sessions
	socket := fs.String("socket", "", "")
	fs.StringVar(&s.broker, "broker", "", "")
	fs.StringVar(&s.registrar, "registrar", "", "")
	fs.StringVar(&s.registrarAudience, "registrar-audience", "", "")
	fs.StringVar(&s.account, "sessions", "", "")
	fs.StringVar(&s.registrationAudience, "registration-audience", "", "")
	fs.StringVar(&s.exchangeAudience, "exchange-audience", "", "")
	refuse := func(problem string) int {
		fmt.Fprintf(stderr, "envoy-identity issuer: %s\n%s", problem, usageText)
		return exitUsage
	}
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			_, _ = io.WriteString(stderr, usageText)
			return 0
		}
		return refuse(err.Error())
	}
	if fs.NArg() > 0 {
		return refuse(fmt.Sprintf("unexpected argument %q", fs.Arg(0)))
	}
	if *keyFile == "" || *issuerURL == "" || *listen == "" {
		return refuse("--key, --url and --listen are required")
	}
	if parsed, err := url.Parse(*issuerURL); err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" ||
		parsed.User != nil || parsed.RawQuery != "" || parsed.Fragment != "" || strings.TrimSuffix(parsed.Path, "/") != "" {
		return refuse(fmt.Sprintf("--url %q is not an http or https URL with a host and nothing after it", *issuerURL))
	}
	if *lifetime < shortestLifetime || *lifetime > longestLifetime {
		return refuse(fmt.Sprintf("--lifetime %v is not from %v to %v", *lifetime, shortestLifetime, longestLifetime))
	}
	sessionFlags := []string{*socket, s.broker, s.registrar, s.registrarAudience, s.account, s.registrationAudience, s.exchangeAudience}
	if set := countSet(sessionFlags); set != 0 && set != len(sessionFlags) {
		return refuse("--socket, --broker, --registrar, --registrar-audience, --sessions, --registration-audience and --exchange-audience go together")
	}
	for _, account := range []string{s.registrar, s.account} {
		if account != "" && !oauthwire.AccountSubject.MatchString(account) {
			return refuse(fmt.Sprintf("the account %q is not system:serviceaccount:<namespace>:<name>", account))
		}
	}
	key, err := readKey(*keyFile)
	if err != nil {
		fmt.Fprintf(stderr, "envoy-identity issuer: %v\n", err)
		return 1
	}
	iss, err := newIssuer(key, strings.TrimSuffix(*issuerURL, "/"), *lifetime, c)
	if err != nil {
		fmt.Fprintf(stderr, "envoy-identity issuer: %v\n", err)
		return 1
	}

	ctx, stop := context.WithCancel(ctx)
	defer stop()
	failed := make(chan error, 3+len(outputs))
	keys, err := listenOn("tcp", *listen)
	if err != nil {
		fmt.Fprintf(stderr, "envoy-identity issuer: %v\n", err)
		return 1
	}
	discovery := iss.handler()
	servers := []*http.Server{{Handler: discovery, ReadHeaderTimeout: 10 * time.Second}}
	listeners := []net.Listener{keys}
	var kept, served sync.WaitGroup
	defer func() {
		stop()
		for _, server := range servers {
			_ = server.Close()
		}
		for _, listener := range listeners {
			_ = listener.Close()
		}
		kept.Wait()
		served.Wait()
	}()
	var logged sync.Mutex
	logf := func(format string, a ...any) {
		logged.Lock()
		defer logged.Unlock()
		fmt.Fprintf(stderr, "envoy-identity issuer: "+format+"\n", a...)
	}
	if discoverySocket != "" {
		privatePaths := make([]string, 0, len(outputs)+1)
		if *socket != "" {
			privatePaths = append(privatePaths, *socket)
		}
		for _, o := range outputs {
			privatePaths = append(privatePaths, o.file)
		}
		sock, err := listenDiscoverySocket(discoverySocket, privatePaths)
		if err != nil {
			fmt.Fprintf(stderr, "envoy-identity issuer: %v\n", err)
			return 1
		}
		listeners = append(listeners, sock)
		servers = append(servers, &http.Server{Handler: discovery, ReadHeaderTimeout: 10 * time.Second})
		logf("%s serves issuer discovery and the public key set", discoverySocket)
	}
	if *socket != "" {
		s.issuer = iss
		s.client = &http.Client{Timeout: 10 * time.Second}
		s.pods = map[pair]string{}
		s.logf = logf
		sock, err := listenSocket(*socket)
		if err != nil {
			fmt.Fprintf(stderr, "envoy-identity issuer: %v\n", err)
			return 1
		}
		server := &http.Server{Handler: s.handler(), ReadHeaderTimeout: 10 * time.Second, ConnContext: withPeer}
		servers = append(servers, server)
		listeners = append(listeners, sock)
		logf("%s serves the tokens of the sessions of %s, each registered at %s", *socket, s.account, s.broker)
	}
	for n, server := range servers {
		served.Add(1)
		go func() {
			defer served.Done()
			failed <- server.Serve(listeners[n])
		}()
	}
	for _, o := range outputs {
		kept.Add(1)
		go func() {
			defer kept.Done()
			mint := func(context.Context) ([]byte, time.Duration, error) {
				token, err := iss.mint(o.audience, o.account, nil)
				return []byte(token + "\n"), iss.lifetime, err
			}
			if err := tokenfile.KeepOn(ctx, c, o.file, o.mode, mint, logf); err != nil {
				failed <- err
			}
		}()
	}
	logf("issuer %s serves its key set on %s", iss.url, keys.Addr())
	ready()
	select {
	case <-ctx.Done():
		return 0
	case err := <-failed:
		fmt.Fprintf(stderr, "envoy-identity issuer: %v\n", err)
		return 1
	}
}

func countSet(values []string) int {
	set := 0
	for _, value := range values {
		if value != "" {
			set++
		}
	}
	return set
}

func readKey(path string) (*ecdsa.PrivateKey, error) {
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read the key: %w", err)
	}
	block, _ := pem.Decode(raw)
	if block == nil || block.Type != "PRIVATE KEY" {
		return nil, fmt.Errorf("%s holds no PEM PRIVATE KEY block (PKCS #8)", path)
	}
	parsed, err := x509.ParsePKCS8PrivateKey(block.Bytes)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	key, ok := parsed.(*ecdsa.PrivateKey)
	if !ok || key.Curve != elliptic.P256() {
		return nil, fmt.Errorf("%s holds no P-256 key, which ES256 signs with", path)
	}
	return key, nil
}

type issuer struct {
	url      string
	lifetime time.Duration
	public   jose.JSONWebKey
	signer   jose.Signer
	clock    clock.Clock
}

func newIssuer(key *ecdsa.PrivateKey, url string, lifetime time.Duration, c clock.Clock) (*issuer, error) {
	public := jose.JSONWebKey{Key: &key.PublicKey, Algorithm: string(jose.ES256), Use: "sig"}
	thumbprint, err := public.Thumbprint(crypto.SHA256)
	if err != nil {
		return nil, fmt.Errorf("the key's thumbprint: %w", err)
	}
	public.KeyID = fmt.Sprintf("%x", thumbprint)
	signer, err := jose.NewSigner(jose.SigningKey{Algorithm: jose.ES256, Key: jose.JSONWebKey{Key: key, KeyID: public.KeyID}},
		(&jose.SignerOptions{}).WithType("JWT"))
	if err != nil {
		return nil, fmt.Errorf("the signer: %w", err)
	}
	return &issuer{url: url, lifetime: lifetime, public: public, signer: signer, clock: c}, nil
}

type pod struct {
	name, uid string
}

func (i *issuer) mint(audience, account string, bound *pod) (string, error) {
	return i.mintFor(audience, account, bound, i.lifetime)
}

func (i *issuer) mintFor(audience, account string, bound *pod, lifetime time.Duration) (string, error) {
	now := i.clock.Now()
	claims := map[string]any{
		"iss": i.url, "sub": account, "aud": []string{audience},
		"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(lifetime).Unix(),
	}
	namespace, name, _ := strings.Cut(strings.TrimPrefix(account, oauthwire.AccountSubjectPrefix), ":")
	identity := map[string]any{"namespace": namespace, "serviceaccount": map[string]any{"name": name}}
	if bound != nil {
		identity["pod"] = map[string]any{"name": bound.name, "uid": bound.uid}
	}
	claims["kubernetes.io"] = identity
	payload, err := json.Marshal(claims)
	if err != nil {
		return "", err
	}
	signed, err := i.signer.Sign(payload)
	if err != nil {
		return "", fmt.Errorf("sign %s's token: %w", account, err)
	}
	return signed.CompactSerialize()
}

func (i *issuer) handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]any{
			"issuer":                                i.url,
			"jwks_uri":                              i.url + keysPath,
			"response_types_supported":              []string{"id_token"},
			"subject_types_supported":               []string{"public"},
			"id_token_signing_alg_values_supported": []string{string(jose.ES256)},
		})
	})
	mux.HandleFunc("GET "+keysPath, func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, jose.JSONWebKeySet{Keys: []jose.JSONWebKey{i.public}})
	})
	return mux
}

func writeJSON(w http.ResponseWriter, status int, value any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(value)
}
