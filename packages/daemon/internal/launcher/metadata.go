package launcher

import (
	"cmp"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"golang.org/x/oauth2"
	"golang.org/x/oauth2/google/externalaccount"

	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/redact"
	"github.com/sjawhar/legion/daemon/internal/sessionproxy"
)

const (
	MetadataAddress               = "127.0.0.1:8169"
	MetadataHostVariable          = "GCE_METADATA_HOST"
	MetadataIPVariable            = "GCE_METADATA_IP"
	MetadataRootVariable          = "GCE_METADATA_ROOT"
	MetadataProjectNumberVariable = "LEGION_METADATA_PROJECT_NUMBER"
	MetadataInstanceIDVariable    = "LEGION_METADATA_INSTANCE_ID"
	MetadataInstanceZoneVariable  = "LEGION_METADATA_INSTANCE_ZONE"
	WorkloadIdentityDirName       = "workload-identity"
	WorkloadIdentityTokenFile     = "token"
)

// An actor's metadata endpoint answers a placeholder token and names this account beside default:
// the Cloud SDK takes no account that a metadata server lists as default alone. The placeholder is
// no credential. The egress gateway puts the Google token of the workload identity provider's
// exchange in its place on each request to a Google API or to a build or grade endpoint, and it
// replaces an Authorization header only where the request carries one, so a client that found no
// credential would send none and get no token.
const (
	actorMetadataAccount  = "actor"
	actorPlaceholderToken = "legion-actor-placeholder"
	placeholderLifetime   = time.Hour
)

type MetadataConfig struct {
	WorkloadPool, IdentityProvider                string
	ServiceAccount                                string
	projectNumber, instanceID, instanceZone       string
	address, tokenFile, tokenURL                  string
	readTimeout, idleTimeout, tlsHandshakeTimeout time.Duration
	tlsTimeouts                                   tlstimeout.Recorder
	// placeholder serves an actor's endpoint: its token is actorPlaceholderToken, with no exchange.
	placeholder bool
}

func (c MetadataConfig) listenAddress() string { return cmp.Or(c.address, MetadataAddress) }

// metadata is the metadata endpoint the launcher serves, or nil for none. An actor's launcher
// always serves one, whose token is a placeholder that the egress gateway replaces: the actor holds
// no Google credential. A microVM pod's launcher serves the endpoint that its flags name.
func (c Config) metadata() *MetadataConfig {
	if c.Actor {
		return &MetadataConfig{placeholder: true, address: c.actorMetadataAddress}
	}
	return c.Metadata
}

func (c Config) servedMetadata() MetadataConfig {
	metadata := *c.metadata()
	metadata.tokenFile = cmp.Or(metadata.tokenFile, filepath.Join(c.RolesDir, WorkloadIdentityDirName, WorkloadIdentityTokenFile))
	metadata.projectNumber = numericMetadata(os.Getenv(MetadataProjectNumberVariable))
	metadata.instanceID = numericMetadata(os.Getenv(MetadataInstanceIDVariable))
	metadata.instanceZone = os.Getenv(MetadataInstanceZoneVariable)
	return metadata
}

// ServeActorMetadata serves an actor's pod-local metadata endpoint at address, MetadataAddress when
// empty, until ctx ends, as an actor's launcher does: Google's client libraries, the Cloud SDK and
// kubectl's gke-gcloud-auth-plugin find their credential there, and so send the placeholder token
// in an Authorization header, which the egress gateway replaces. It names the endpoint in this
// process's own environment, and MetadataEnv names it in each role start's. It returns a channel
// that closes once the endpoint has stopped, and the address it listens at, or "" and a nil channel
// where it could not listen, which it logs.
func ServeActorMetadata(ctx context.Context, address string, logf func(format string, args ...any)) (<-chan struct{}, string) {
	return serveMetadata(ctx, Config{Actor: true, actorMetadataAddress: address}, nil, logf)
}

func numericMetadata(value string) string {
	for i := range len(value) {
		if value[i] < '0' || value[i] > '9' {
			return ""
		}
	}
	return value
}

func (c MetadataConfig) httpServer(handler http.Handler) *http.Server {
	readTimeout := cmp.Or(c.readTimeout, metadataReadTimeout)
	return &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: readTimeout,
		ReadTimeout:       readTimeout,
		IdleTimeout:       cmp.Or(c.idleTimeout, metadataIdleTimeout),
	}
}

const (
	metadataPrefix             = "/computeMetadata/v1/"
	workloadPoolSuffix         = ".svc.id.goog"
	cloudPlatformScope         = "https://www.googleapis.com/auth/cloud-platform"
	tokenEarlyRefresh          = 5 * time.Minute
	maxTokenSources            = 16
	maxNotServedPaths          = 256
	exchangeFailureLogInterval = time.Minute
	exchangeTimeout            = 30 * time.Second
	maxFailureReason           = 256
	metadataReadTimeout        = 10 * time.Second
	metadataIdleTimeout        = time.Minute
)

var accountScopes = []string{cloudPlatformScope, "https://www.googleapis.com/auth/userinfo.email"}

func serveMetadata(ctx context.Context, cfg Config, start procgroup.Starter, logf func(format string, args ...any)) (<-chan struct{}, string) {
	metadata := cfg.servedMetadata()
	listener, err := net.Listen("tcp", metadata.listenAddress())
	if err != nil {
		logf("launcher: metadata: off reason=%v", err)
		return nil, ""
	}
	address := listener.Addr().String()
	for _, name := range []string{MetadataHostVariable, MetadataIPVariable, MetadataRootVariable} {
		_ = os.Setenv(name, address)
	}
	server := metadata.httpServer(newMetadataServer(ctx, metadata, start, logf))
	served := make(chan struct{})
	go func() {
		defer close(served)
		_ = server.Serve(listener)
	}()
	done := make(chan struct{})
	go func() {
		defer close(done)
		<-ctx.Done()
		_ = server.Close()
		<-served
	}()
	return done, address
}

// MetadataEnv names the metadata endpoint at address in a role start's environment env, or leaves
// env as it is where the launcher serves no endpoint (address empty).
func MetadataEnv(env []string, address string) []string {
	if address == "" {
		return env
	}
	return mergeEnv(env, []string{MetadataHostVariable + "=" + address, MetadataIPVariable + "=" + address, MetadataRootVariable + "=" + address})
}

type metadataServer struct {
	ctx                    context.Context
	accountEmail, audience string
	impersonationURL       string
	tokenFile, tokenURL    string
	answers                metadataAnswers
	logf                   func(format string, args ...any)
	now                    func() time.Time
	mu                     sync.Mutex
	sources                map[string]oauth2.TokenSource
	notServed              map[string]bool
	failureLogged          time.Time
	placeholder            bool
}

type metadataAnswer struct{ text, json []byte }

type metadataAnswers struct {
	root, computeMetadata, api, project, instance, accounts, universe metadataAnswer
	projectID, universeDomain                                         metadataAnswer
	projectNumber, instanceID, instanceZone                           metadataAnswer
	account, email, aliases, scopes                                   metadataAnswer
	recursive                                                         []byte
}

func metadataValue(value string) metadataAnswer {
	return metadataAnswer{text: []byte(value), json: metadataJSON(value)}
}

func metadataList(entries ...string) metadataAnswer {
	return metadataAnswer{text: []byte(strings.Join(entries, "\n") + "\n"), json: metadataJSON(entries)}
}

func metadataJSON(v any) []byte {
	encoded, _ := json.Marshal(v)
	return encoded
}

func newMetadataServer(ctx context.Context, cfg MetadataConfig, start procgroup.Starter, logf func(format string, args ...any)) *metadataServer {
	account := cmp.Or(cfg.ServiceAccount, cfg.WorkloadPool)
	if cfg.placeholder {
		account = actorMetadataAccount
	}
	var impersonationURL string
	if cfg.ServiceAccount != "" {
		impersonationURL = "https://iamcredentials.googleapis.com/v1/projects/-/serviceAccounts/" +
			url.PathEscape(cfg.ServiceAccount) + ":generateAccessToken"
	}
	accounts := []string{"default/", account + "/"}
	slices.Sort(accounts)
	project := []string{"project-id"}
	if cfg.projectNumber != "" {
		project = append([]string{"numeric-project-id"}, project...)
	}
	instance := []string{"service-accounts/"}
	if cfg.instanceID != "" {
		instance = append([]string{"id"}, instance...)
	}
	if cfg.instanceZone != "" {
		instance = append(instance, "zone")
	}
	record := cfg.tlsTimeouts
	record.Client, record.Start = "legion", start
	if record.Stderr == nil {
		record.Stderr = os.Stderr
	}
	transport := http.DefaultTransport
	if cfg.tlsHandshakeTimeout > 0 {
		shortened := http.DefaultTransport.(*http.Transport).Clone()
		shortened.TLSHandshakeTimeout = cfg.tlsHandshakeTimeout
		transport = shortened
	}
	exchange := &http.Client{Timeout: exchangeTimeout, Transport: tlstimeout.Transport(transport, &record)}
	return &metadataServer{
		ctx:              context.WithValue(ctx, oauth2.HTTPClient, exchange),
		accountEmail:     account,
		placeholder:      cfg.placeholder,
		impersonationURL: impersonationURL,
		audience:         "identitynamespace:" + cfg.WorkloadPool + ":" + cfg.IdentityProvider,
		tokenFile:        cfg.tokenFile, tokenURL: cmp.Or(cfg.tokenURL, sessionproxy.STSTokenURL),
		answers: metadataAnswers{
			root:            metadataList("computeMetadata/"),
			computeMetadata: metadataList("v1/"),
			api:             metadataList("instance/", "project/", "universe/"),
			project:         metadataList(project...),
			projectNumber:   optionalMetadataValue(cfg.projectNumber),
			projectID:       metadataValue(strings.TrimSuffix(cfg.WorkloadPool, workloadPoolSuffix)),
			instance:        metadataList(instance...),
			instanceID:      optionalMetadataValue(cfg.instanceID),
			instanceZone:    optionalMetadataValue(cfg.instanceZone),
			accounts:        metadataList(accounts...),
			universe:        metadataList("universe-domain", "universe_domain"),
			universeDomain:  metadataValue("googleapis.com"),
			account:         metadataList("aliases", "email", "scopes", "token"),
			email:           metadataValue(account),
			aliases:         metadataList("default"),
			scopes:          metadataList(accountScopes...),
			recursive: metadataJSON(struct {
				Aliases []string `json:"aliases"`
				Email   string   `json:"email"`
				Scopes  []string `json:"scopes"`
			}{[]string{"default"}, account, accountScopes}),
		},
		logf: logf, now: time.Now,
		sources: map[string]oauth2.TokenSource{}, notServed: map[string]bool{},
	}
}

func (s *metadataServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	switch r.URL.Path {
	case "/":
		s.answers.root.serve(w, r.URL.Query())
		return
	case "/computeMetadata/":
		s.answers.computeMetadata.serve(w, r.URL.Query())
		return
	}
	rest, ok := strings.CutPrefix(r.URL.Path, metadataPrefix)
	if !ok {
		s.notFound(w, r.URL.EscapedPath())
		return
	}
	if r.Header.Get("Metadata-Flavor") != "Google" {
		http.Error(w, `Missing required header "Metadata-Flavor": "Google"`, http.StatusForbidden)
		return
	}
	if _, forwarded := r.Header["X-Forwarded-For"]; forwarded {
		http.Error(w, "Request cannot contain header: X-Forwarded-For", http.StatusForbidden)
		return
	}
	switch rest {
	case "":
		s.listing(w, r, s.answers.api)
	case "project/":
		s.listing(w, r, s.answers.project)
	case "project/project-id":
		s.answers.projectID.serve(w, r.URL.Query())
	case "project/numeric-project-id":
		s.optional(w, r, s.answers.projectNumber)
	case "instance", "instance/service-accounts":
		redirectToDirectory(w, r)
	case "instance/":
		s.listing(w, r, s.answers.instance)
	case "instance/id":
		s.optional(w, r, s.answers.instanceID)
	case "instance/zone":
		s.optional(w, r, s.answers.instanceZone)
	case "instance/service-accounts/":
		s.listing(w, r, s.answers.accounts)
	case "universe/":
		s.listing(w, r, s.answers.universe)
	case "universe/universe-domain", "universe/universe_domain":
		s.answers.universeDomain.serve(w, r.URL.Query())
	default:
		s.account(w, r, rest)
	}
}

func optionalMetadataValue(value string) metadataAnswer {
	if value == "" {
		return metadataAnswer{}
	}
	return metadataValue(value)
}

func (s *metadataServer) optional(w http.ResponseWriter, r *http.Request, answer metadataAnswer) {
	if len(answer.text) == 0 {
		s.notFound(w, r.URL.EscapedPath())
		return
	}
	answer.serve(w, r.URL.Query())
}

func (s *metadataServer) account(w http.ResponseWriter, r *http.Request, rest string) {
	path, ok := strings.CutPrefix(rest, "instance/service-accounts/")
	name, item, directory := strings.Cut(path, "/")
	if !ok || (name != "default" && name != s.accountEmail) {
		s.notFound(w, r.URL.EscapedPath())
		return
	}
	if !directory {
		redirectToDirectory(w, r)
		return
	}
	switch item {
	case "":
		query := r.URL.Query()
		if query.Get("recursive") == "true" {
			answer(w, "application/json", s.answers.recursive)
			return
		}
		s.answers.account.serve(w, query)
	case "email":
		s.answers.email.serve(w, r.URL.Query())
	case "aliases":
		s.answers.aliases.serve(w, r.URL.Query())
	case "scopes":
		s.answers.scopes.serve(w, r.URL.Query())
	case "token":
		s.token(w, r)
	default:
		s.notFound(w, r.URL.EscapedPath())
	}
}

// token answers an access token: an actor's placeholder, with no exchange, or the token of the
// exchange for the requested scopes.
func (s *metadataServer) token(w http.ResponseWriter, r *http.Request) {
	var token *oauth2.Token
	if s.placeholder {
		token = &oauth2.Token{AccessToken: actorPlaceholderToken, TokenType: "Bearer", Expiry: s.now().Add(placeholderLifetime)}
	} else {
		scopes := requestedScopes(r.URL.Query()["scopes"])
		if len(scopes) == 0 {
			scopes = accountScopes[:1]
			if s.impersonationURL != "" {
				scopes = accountScopes
			}
		}
		source, err := s.tokenSource(scopes)
		if err == nil {
			token, err = source.Token()
		}
		if err != nil {
			s.exchangeFailed(scopes, err)
			http.Error(w, "token exchange failed", http.StatusInternalServerError)
			return
		}
	}
	body, err := json.Marshal(struct {
		AccessToken string `json:"access_token"`
		ExpiresIn   int64  `json:"expires_in"`
		TokenType   string `json:"token_type"`
	}{token.AccessToken, int64(token.Expiry.Sub(s.now()) / time.Second), token.Type()})
	if err != nil {
		http.Error(w, "token exchange failed", http.StatusInternalServerError)
		return
	}
	answer(w, "application/json", body)
}

func requestedScopes(lists []string) []string {
	var scopes []string
	for _, list := range lists {
		for _, scope := range strings.Split(list, ",") {
			if scope = strings.TrimSpace(scope); scope != "" {
				scopes = append(scopes, scope)
			}
		}
	}
	slices.Sort(scopes)
	return slices.Compact(scopes)
}

func (s *metadataServer) tokenSource(scopes []string) (oauth2.TokenSource, error) {
	key := strings.Join(scopes, " ")
	s.mu.Lock()
	defer s.mu.Unlock()
	if source, ok := s.sources[key]; ok {
		return source, nil
	}
	source, err := externalaccount.NewTokenSource(s.ctx, externalaccount.Config{
		Audience:                       s.audience,
		SubjectTokenType:               sessionproxy.JWTTokenType,
		TokenURL:                       s.tokenURL,
		ServiceAccountImpersonationURL: s.impersonationURL,
		Scopes:                         scopes,
		CredentialSource:               &externalaccount.CredentialSource{File: s.tokenFile},
	})
	if err != nil {
		return nil, err
	}
	source = oauth2.ReuseTokenSourceWithExpiry(nil, source, tokenEarlyRefresh)
	if len(s.sources) >= maxTokenSources {
		for evicted := range s.sources {
			delete(s.sources, evicted)
			break
		}
	}
	s.sources[key] = source
	return source, nil
}

func (s *metadataServer) exchangeFailed(scopes []string, err error) {
	s.mu.Lock()
	now := s.now()
	quiet := !s.failureLogged.IsZero() && now.Sub(s.failureLogged) < exchangeFailureLogInterval
	if !quiet {
		s.failureLogged = now
	}
	s.mu.Unlock()
	if quiet {
		return
	}
	if s.impersonationURL != "" {
		s.logf("launcher: metadata: could not obtain a Google service account token")
		return
	}
	reason, _ := redact.Bytes(err.Error(), maxFailureReason)
	s.logf("launcher: metadata: token exchange failed scopes=%q reason=%q", strings.Join(scopes, ","), reason)
}

func (s *metadataServer) listing(w http.ResponseWriter, r *http.Request, entries metadataAnswer) {
	query := r.URL.Query()
	if query.Get("recursive") == "true" {
		s.notFound(w, r.URL.EscapedPath()+"?recursive=true")
		return
	}
	entries.serve(w, query)
}

func (s *metadataServer) notFound(w http.ResponseWriter, path string) {
	s.mu.Lock()
	first := !s.notServed[path] && len(s.notServed) < maxNotServedPaths
	if first {
		s.notServed[path] = true
	}
	s.mu.Unlock()
	if first {
		s.logf("launcher: metadata: not served path=%s", path)
	}
	http.Error(w, "Not Found", http.StatusNotFound)
}

func redirectToDirectory(w http.ResponseWriter, r *http.Request) {
	target := r.URL.EscapedPath() + "/"
	if r.URL.RawQuery != "" {
		target += "?" + r.URL.RawQuery
	}
	http.Redirect(w, r, target, http.StatusMovedPermanently)
}

func (a metadataAnswer) serve(w http.ResponseWriter, query url.Values) {
	if strings.EqualFold(query.Get("alt"), "json") {
		answer(w, "application/json", a.json)
		return
	}
	answer(w, "application/text", a.text)
}

func answer(w http.ResponseWriter, contentType string, body []byte) {
	w.Header().Set("Metadata-Flavor", "Google")
	w.Header().Set("Content-Type", contentType)
	_, _ = w.Write(body)
}
