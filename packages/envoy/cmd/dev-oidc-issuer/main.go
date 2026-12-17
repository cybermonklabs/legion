// Command dev-oidc-issuer is the local stand-in for a Kubernetes cluster's ServiceAccount token
// issuer, so a broker run on one machine (scripts/dev-broker.sh, the broker's docs rig) can list
// its callers in BROKER_API_ACCOUNTS and take a pod's token at its RFC 8693 token exchange with no
// cluster and no Docker, and for the identity provider a person signs in to Dispatch at, so a
// Dispatch run on one machine can sign a browser in with no Google. It serves
// internal/oidc/oidctest's issuer, the one the Go tests mint against, on a loopback port, and keeps
// each token it is asked for in a file, as the kubelet keeps a pod's projected token: minted for an
// hour, the longest the broker's API routes take (machine.MaxTokenLoginLifetime), and rewritten in
// place once four fifths of that has passed.
//
//	dev-oidc-issuer [--token <audience>=<service account>=<file> ...]
//	                [--code-flow <client id>=<client secret file>=<redirect URI> ...]
//	                [--device-flow <client id>=<client secret file> ...]
//	                [--sign-in-as <email> [--sign-in-group <group>]]
//	                [--actions-token <repository>=<workflow path>=<ref>=<request token file> ...]
//
// Each service account's tokens are bound to one pod of its own (kubernetes.io → pod → uid), kept
// across rewrites as a pod keeps its uid, so a file serves a pod's enrolment and its token
// exchange as well as a listed caller. Two --token files for one account name one pod, as a pod's
// projected tokens for two audiences do, so a registration made with the one file (POST
// /v1/oauth/exchange/pod-sessions, which takes the broker's own audience) names the pod the other
// exchanges as.
//
// --code-flow serves the authorization code flow for one confidential client, whose secret is the
// file's content less surrounding whitespace: the values DISPATCH_SIGNIN_CLIENT_ID and
// DISPATCH_SIGNIN_CLIENT_SECRET take. The redirect URI, everything after the second "=", is the
// client's one registered callback, an absolute http or https URL with no fragment: an
// authorization naming any other address is refused 400 redirect_uri_mismatch and sends the
// browser nowhere, as Google refuses one. A loopback IP literal callback with no port, such as
// http://127.0.0.1/auth/callback, is taken at any port (RFC 8252 section 7.3), since the local
// stacks start the issuer before the server whose callback it is binds a port the OS chooses. It
// is repeatable, each time for another client id, so one issuer serves Dispatch's client and the
// secrets broker's at once, as Dispatch's browser suite now runs both against one issuer; each
// client has its own secret and callback, and a code issued to one is not exchanged by the
// other. Each authorization signs in the next person queued at the
// loopback-only control route POST <issuer URL>/_dev/sign-in-as, whose body is the JSON object of
// that person's ID token claims; with none queued, it signs in --sign-in-as's person, and without
// --sign-in-as it refuses the authorization. The queue and --sign-in-as's person are the issuer's
// own, shared by every client it serves. That person carries both claim shapes Dispatch reads:
// a Google Workspace account of the email's domain (identity.DomainRule), and a Cognito sign-in
// pool user federated from the provider DevIdP, a member of --sign-in-group's group when it is
// given (identity.GroupRule). Dispatch takes a domain only from Google's own issuer unless a test
// lets another stand in for it (DISPATCH_TEST_SIGNIN_DOMAIN_ISSUER=1 under DISPATCH_TEST_HOOKS=1),
// so a Dispatch signing people in here runs under DISPATCH_SIGNIN_GROUP set to --sign-in-group's
// group, or under DISPATCH_SIGNIN_DOMAIN with that test setting, as the browser harness's oidc mode
// runs it.
//
// The loopback-only control route POST <issuer URL>/_dev/refuse-refresh, whose body is
// {"email": "…"}, makes the issuer refuse, invalid_grant, every refresh token it issued so far to
// that person, as Google refuses the refresh of a suspended or deleted account; the token of a
// sign-in the person completes afterwards is served, and so is everyone else's. It is mounted
// beside /_dev/sign-in-as, wherever a client signs a person in here.
//
// --device-flow serves the OAuth 2.0 device authorization grant (RFC 8628) for one confidential
// client, in the shape of --code-flow and from a secret file read the same way, so a client with
// no browser of its own can be driven through a person's device sign-in with no Google. It is
// repeatable, and names clients of its own: a client id --code-flow serves is refused, since one
// client serves the device grant or the code flow, not both, as a Google client registered for
// limited-input devices is not the one a browser signs in at. A device authorization (POST
// <issuer URL>/device_authorization) answers a device code and a user code; the person who would
// type that user code in at Google is the loopback-only control route POST <issuer
// URL>/_dev/approve-device-code, whose body is {"user_code": "…"}; and the poll (POST <issuer
// URL>/token, grant_type urn:ietf:params:oauth:grant-type:device_code, the client authenticating
// with its secret) answers authorization_pending until that approval and the client's tokens
// once it has one. An approval signs in the person queued at /_dev/sign-in-as, or --sign-in-as's
// with none queued, exactly as an authorization does.
//
// A caller that needs a token for an account no --token names, or for a pod of its own choosing,
// asks the loopback-only control route POST <issuer URL>/_dev/mint, whose body names the subject,
// the audience and, when it matters, the pod uid, and whose answer is {"token": "…"}. The browser
// suite's request seeder (internal/cipher/ciphertest/requestseed) enrolls each of its pods that
// way, since every pod needs a uid of its own.
//
// --actions-token stands in for GitHub's token request, where a GitHub Actions job asks for its
// OIDC token (ACTIONS_ID_TOKEN_REQUEST_URL, with ACTIONS_ID_TOKEN_REQUEST_TOKEN as its bearer),
// for one run of <workflow path> in <repository> on <ref>, so a broker run on one machine can list
// that workflow in BROKER_EXCHANGE_JOB_WORKFLOWS, with this issuer as
// BROKER_EXCHANGE_GITHUB_ISSUER, and take the run's token at its exchange. It is repeatable. The
// issuer writes a random request token to the file and serves the loopback-only route GET <issuer
// URL>/_actions/token/<n>, n counting the flags from 1, whose URL with ?api-version=2.0 is the
// run's request URL. A request with that token as its bearer is answered 200 {"value": "…"}, the
// shape GitHub answers (internal/cipherclient/testdata/github-actions-token.json): a token signed
// with the issuer's own key, with iss the issuer, aud the request's audience parameter, else
// https://github.com/<owner> as GitHub's default is, sub repo:<repository>:ref:<ref>, repository,
// repository_owner, workflow_ref and job_workflow_ref <repository>/<workflow path>@<ref>, ref, a
// new jti at each request, since the broker takes each GitHub token once, iat and nbf now, and exp
// ten minutes on. Any other bearer, or none, is answered 401 in GitHub's refusal shape,
// {"source": "dev-oidc-issuer", "statusCode": 401, "errorMessage": "…"}.
//
// Once every file is written it logs, for each --actions-token, "<file> holds the request token of
// <repository>/<workflow path>@<ref>'s Actions run (request URL <URL>)", and then "issuer
// listening url=<issuer URL>", the value BROKER_K8S_OIDC_ISSUER, BROKER_EXCHANGE_GITHUB_ISSUER and
// DISPATCH_SIGNIN_ISSUER take, and serves until it is interrupted. Its signing key lives in its
// memory alone: a restart publishes another, and no token minted before it verifies again.
package main

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"os/signal"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/google/uuid"

	"github.com/sjawhar/envoy/internal/cipher/machine"
	"github.com/sjawhar/envoy/internal/clock"
	"github.com/sjawhar/envoy/internal/oidc/oidctest"
)

const exitUsageError = 2

// tokenLifetime is how long each minted token lives: the longest a listed caller's token may live
// from its issue, so the files serve the broker's API routes as well as enrolment and exchange.
const tokenLifetime = machine.MaxTokenLoginLifetime

// actionsTokenLifetime is how long each Actions token lives: ten minutes, well inside the hour of
// exp ahead of now that the broker's exchange takes a GitHub token with.
const actionsTokenLifetime = 10 * time.Minute

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, clock.Real(), os.Args[1:], os.Stderr))
}

// run parses args and serves the issuer they ask for on c until ctx ends (serve); args it refuses
// exit exitUsageError before any issuer runs.
func run(ctx context.Context, c clock.Clock, args []string, stderr io.Writer) int {
	fs := flag.NewFlagSet("dev-oidc-issuer", flag.ContinueOnError)
	fs.SetOutput(stderr)
	var tokens tokenFlags
	fs.Var(&tokens, "token", "keep `<audience>=<service account>=<file>`'s token in file (repeatable)")
	flow := codeFlow{codeClients: clientFlags{flagName: "--code-flow", redirect: true}, deviceClients: clientFlags{flagName: "--device-flow"}}
	fs.Var(&flow.codeClients, "code-flow", "serve the sign-in code flow for `<client id>=<client secret file>=<redirect URI>` (repeatable)")
	fs.Var(&flow.deviceClients, "device-flow", "serve the device authorization grant for `<client id>=<client secret file>` (repeatable)")
	fs.StringVar(&flow.signInAs, "sign-in-as", "", "sign each authorization or device approval in as `<email>` when none is queued (needs --code-flow or --device-flow)")
	fs.StringVar(&flow.signInGroup, "sign-in-group", "", "make --sign-in-as's person a member of the sign-in pool group `<group>` (needs --sign-in-as)")
	var actions actionsFlags
	fs.Var(&actions, "actions-token", "answer GitHub's token request for `<repository>=<workflow path>=<ref>=<request token file>`'s Actions run, its request token in file (repeatable)")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return 0
		}
		return exitUsageError
	}
	if fs.NArg() > 0 {
		fmt.Fprintf(stderr, "dev-oidc-issuer: unexpected argument %q\n", fs.Arg(0))
		return exitUsageError
	}
	if flow.signInAs != "" {
		local, domain, _ := strings.Cut(flow.signInAs, "@")
		switch {
		case !flow.serves():
			fmt.Fprintln(stderr, "dev-oidc-issuer: --sign-in-as needs --code-flow or --device-flow")
			return exitUsageError
		case local == "" || domain == "" || strings.Contains(domain, "@"):
			fmt.Fprintf(stderr, "dev-oidc-issuer: --sign-in-as %q is not an email address\n", flow.signInAs)
			return exitUsageError
		}
	}
	if flow.signInGroup != "" && flow.signInAs == "" {
		fmt.Fprintln(stderr, "dev-oidc-issuer: --sign-in-group needs --sign-in-as")
		return exitUsageError
	}
	for _, device := range flow.deviceClients.clients {
		for _, code := range flow.codeClients.clients {
			if device.clientID == code.clientID {
				fmt.Fprintf(stderr, "dev-oidc-issuer: --device-flow names client %s, which --code-flow serves\n", device.clientID)
				return exitUsageError
			}
		}
	}
	return serve(ctx, c, tokens, actions, flow, tokenLifetime, stderr)
}

// codeFlow is --code-flow, --device-flow, --sign-in-as and --sign-in-group: the clients each
// grant serves, the email of the person an authorization or a device approval signs in as when
// none is queued, empty for none, and the sign-in pool group that person is a member of, empty
// for none. With no client it serves no sign-in at all.
type codeFlow struct {
	codeClients, deviceClients clientFlags
	signInAs, signInGroup      string
}

// serves says whether any client signs a person in here, through either grant.
func (f codeFlow) serves() bool {
	return len(f.codeClients.clients)+len(f.deviceClients.clients) > 0
}

// clientSpec is one --code-flow or --device-flow: a confidential client the issuer serves, its
// secret, and for --code-flow its registered redirect URI.
type clientSpec struct {
	clientID, clientSecret, redirectURI string
}

// clientFlags is one repeated client flag, --code-flow or --device-flow: the clients it names,
// its own name, which its refusals carry, and whether each client names its redirect URI, as a
// --code-flow client does.
type clientFlags struct {
	flagName string
	redirect bool
	clients  []clientSpec
}

func (f *clientFlags) String() string { return "" }

// ids names every client the flag serves, in the order it gave them.
func (f clientFlags) ids() []string {
	ids := make([]string, len(f.clients))
	for i, client := range f.clients {
		ids[i] = client.clientID
	}
	return ids
}

// Set parses <client id>=<client secret file>, and for --code-flow
// <client id>=<client secret file>=<redirect URI>, and reads the secret from the file now, so a
// file that cannot be read, or holds nothing but whitespace, is refused before any issuer runs
// rather than serving a client no caller can authenticate as. A --code-flow redirect URI is
// everything after the second "=": a URI may hold one in its query, and neither a client id nor
// a secret file holds one. It is refused unless oidctest.ParseRedirectURI takes it, so an
// issuer never registers a callback it cannot redirect to. A client id given twice is refused:
// the second secret would replace the first, and the client the caller meant would authenticate
// with neither.
func (f *clientFlags) Set(value string) error {
	clientID, file, _ := strings.Cut(value, "=")
	var redirectURI string
	if f.redirect {
		file, redirectURI, _ = strings.Cut(file, "=")
		if clientID == "" || file == "" || redirectURI == "" {
			return errors.New("want <client id>=<client secret file>=<redirect URI>")
		}
		if _, err := oidctest.ParseRedirectURI(redirectURI); err != nil {
			return err
		}
	} else if clientID == "" || file == "" {
		return errors.New("want <client id>=<client secret file>")
	}
	for _, served := range f.clients {
		if served.clientID == clientID {
			return fmt.Errorf("%s names client %s twice", f.flagName, clientID)
		}
	}
	raw, err := os.ReadFile(file)
	if err != nil {
		return fmt.Errorf("read the client secret: %w", err)
	}
	secret := strings.TrimSpace(string(raw))
	if secret == "" {
		return fmt.Errorf("the client secret file %s is empty", file)
	}
	f.clients = append(f.clients, clientSpec{clientID: clientID, clientSecret: secret, redirectURI: redirectURI})
	return nil
}

// devProvider is the federated identity provider every default person's sign-in pool username
// names, as a Cognito pool names the SAML or OIDC provider a person signed in through.
const devProvider = "DevIdP"

// person is the ID token claims of the person email, in both shapes Dispatch reads. The Google
// Workspace account its domain rule (identity.DomainRule) reads: a subject, the email,
// email_verified true, and hd the email's domain. The subject is the address itself, lowercased,
// so every sign-in as one address is one Google account, as it is at Google: a subject that
// changed between sign-ins would read to Dispatch as another account taking the address over.
// And the Cognito sign-in pool user its group rule (identity.GroupRule) reads: the username
// `<provider>_<email>` of a user federated from devProvider, which the identities name, and, when
// group is set, cognito:groups naming it.
func person(email, group string) map[string]any {
	email = strings.ToLower(email)
	_, domain, _ := strings.Cut(email, "@")
	claims := map[string]any{
		"sub": email, "email": email, "email_verified": true, "hd": domain,
		"cognito:username": devProvider + "_" + email,
		"identities":       []map[string]any{{"providerName": devProvider}},
	}
	if group != "" {
		claims["cognito:groups"] = []string{group}
	}
	return claims
}

// loopbackCaller reports whether r comes from this machine's loopback, and otherwise refuses it,
// 403 with "<what> answers loopback callers only". Each control below answers loopback callers
// only, since whoever can reach one acts for the person or the run it stands in for.
func loopbackCaller(w http.ResponseWriter, r *http.Request, what string) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		http.Error(w, what+" answers loopback callers only", http.StatusForbidden)
		return false
	}
	return true
}

// signInAsHandler is POST /_dev/sign-in-as: it queues the JSON object of claims its body holds as
// the person the next authorization signs in as. It answers loopback callers only: whoever can
// reach it chooses who signs in, so a listener opened wider than loopback must not open it too.
func signInAsHandler(issuer *oidctest.Issuer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackCaller(w, r, "the sign-in control") {
			return
		}
		var claims map[string]any
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&claims); err != nil || len(claims) == 0 {
			http.Error(w, "want a JSON object of the next sign-in's ID token claims", http.StatusBadRequest)
			return
		}
		issuer.SignInAs(claims)
		w.WriteHeader(http.StatusNoContent)
	})
}

// approveDeviceCodeHandler is POST /_dev/approve-device-code: it approves the pending device
// authorization whose user code its JSON body names, as the person who typed that code in at
// Google does, signing in whoever is queued at /_dev/sign-in-as or, with none queued,
// --sign-in-as's person. A user code nothing is waiting on is refused, naming it. It answers
// loopback callers only, for the reason the sign-in control does: whoever can reach it approves
// a sign-in nobody asked for.
func approveDeviceCodeHandler(issuer *oidctest.Issuer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackCaller(w, r, "the device approval control") {
			return
		}
		var want struct {
			UserCode string `json:"user_code"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&want); err != nil || want.UserCode == "" {
			http.Error(w, `want {"user_code": "…"}, the code the device told the person to type in`, http.StatusBadRequest)
			return
		}
		if err := issuer.ApproveDeviceCode(want.UserCode); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		w.WriteHeader(http.StatusNoContent)
	})
}

// refuseRefreshHandler is POST /_dev/refuse-refresh: it makes the issuer refuse every refresh token
// it issued so far to the person whose address its JSON body names, as Google refuses the refresh
// of a suspended or deleted account (oidctest.Issuer.RefuseRefreshOf); the token of a sign-in that
// person completes afterwards is served. A body that names no address is refused. It answers
// loopback callers only, for the reason the sign-in control does: whoever can reach it ends a
// person's sign-in at every client the issuer serves.
func refuseRefreshHandler(issuer *oidctest.Issuer) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackCaller(w, r, "the refresh refusal control") {
			return
		}
		var want struct {
			Email string `json:"email"`
		}
		err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&want)
		email := strings.TrimSpace(want.Email)
		if err != nil || email == "" {
			http.Error(w, `want {"email": "…"}, the address of the person whose refresh tokens Google refuses`, http.StatusBadRequest)
			return
		}
		issuer.RefuseRefreshOf(email)
		w.WriteHeader(http.StatusNoContent)
	})
}

// mintHandler is POST /_dev/mint: it mints one ServiceAccount token for the subject, audience and
// pod uid its JSON body names, as a --token file's token is minted, and answers {"token": "…"}.
// A caller that names no pod uid gets a random one, as the API server assigns a pod's. The token
// is issued at c's present and lives lifetime, the same span a file's does. It answers loopback
// callers only, for the reason the sign-in control does: whoever can reach it mints a token for
// any account the broker lists.
func mintHandler(c clock.Clock, issuer *oidctest.Issuer, key *oidctest.Key, p *process, lifetime time.Duration) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackCaller(w, r, "the mint control") {
			return
		}
		var want struct {
			Subject  string `json:"subject"`
			Audience string `json:"audience"`
			PodUID   string `json:"pod_uid"`
		}
		if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<16)).Decode(&want); err != nil || want.Subject == "" || want.Audience == "" {
			http.Error(w, `want {"subject": "system:serviceaccount:<namespace>:<name>", "audience": "…", "pod_uid": "…"}`, http.StatusBadRequest)
			return
		}
		if want.PodUID == "" {
			want.PodUID = uuid.NewString()
		}
		token := mintToken(c, issuer, key, p, want.Subject, want.Audience, want.PodUID, lifetime)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]string{"token": token})
	})
}

// tokenSpec is one --token: the audience and the service account a token is minted for, the file
// it is kept in, and the uid of the pod it is bound to.
type tokenSpec struct {
	audience, account, file, podUID string
}

// tokenFlags is the repeated --token flag.
type tokenFlags []tokenSpec

func (f *tokenFlags) String() string { return "" }

// Set parses <audience>=<service account>=<file>. Neither an audience nor a service account holds
// an "=", so the file is everything after the second one.
func (f *tokenFlags) Set(value string) error {
	audience, rest, _ := strings.Cut(value, "=")
	account, file, _ := strings.Cut(rest, "=")
	namespace, name, _ := strings.Cut(strings.TrimPrefix(account, "system:serviceaccount:"), ":")
	switch {
	case audience == "" || account == "" || file == "":
		return errors.New("want <audience>=<service account>=<file>")
	case !strings.HasPrefix(account, "system:serviceaccount:") || namespace == "" || name == "" || strings.Contains(name, ":"):
		return fmt.Errorf("service account %q is not system:serviceaccount:<namespace>:<name>", account)
	}
	*f = append(*f, tokenSpec{audience: audience, account: account, file: file})
	return nil
}

// actionsSpec is one --actions-token: the GitHub Actions run whose token request the issuer
// answers, the file it writes that run's request token to, and the request token itself, made as
// the issuer starts.
type actionsSpec struct {
	repository, workflow, ref, file, requestToken string
}

// actionsFlags is the repeated --actions-token flag.
type actionsFlags []actionsSpec

func (f *actionsFlags) String() string { return "" }

// Set parses <repository>=<workflow path>=<ref>=<request token file>. None of the first three
// holds an "=", so the file is everything after the third one. A repository that is not
// <owner>/<name>, a workflow path that is not a file under .github/workflows/, where GitHub runs
// every workflow from, and a ref that is not refs/<kind>/<name> are refused: the token minted for
// them would carry claims GitHub never writes, which no exchange entry names.
func (f *actionsFlags) Set(value string) error {
	parts := strings.SplitN(value, "=", 4)
	if len(parts) != 4 || slices.Contains(parts, "") {
		return errors.New("want <repository>=<workflow path>=<ref>=<request token file>")
	}
	repository, workflow, ref, file := parts[0], parts[1], parts[2], parts[3]
	owner, name, _ := strings.Cut(repository, "/")
	workflowFile, underWorkflows := strings.CutPrefix(workflow, ".github/workflows/")
	kind, refName, _ := strings.Cut(strings.TrimPrefix(ref, "refs/"), "/")
	switch {
	case owner == "" || name == "" || strings.Contains(name, "/"):
		return fmt.Errorf("repository %q is not <owner>/<name>", repository)
	case !underWorkflows || workflowFile == "" || strings.HasSuffix(workflowFile, "/"):
		return fmt.Errorf("workflow path %q is not a file under .github/workflows/", workflow)
	case !strings.HasPrefix(ref, "refs/") || kind == "" || refName == "":
		return fmt.Errorf("ref %q is not refs/<kind>/<name>", ref)
	}
	*f = append(*f, actionsSpec{repository: repository, workflow: workflow, ref: ref, file: file})
	return nil
}

// actionsRefusal is the body GitHub answers a token request whose bearer is not the run's request
// token (internal/cipherclient/testdata/github-actions-token.json, refused), with this issuer as
// its source.
type actionsRefusal struct {
	Source       string `json:"source"`
	StatusCode   int    `json:"statusCode"`
	ErrorMessage string `json:"errorMessage"`
}

// actionsTokenHandler is GET /_actions/token/<n>, GitHub's token request for spec's run: a
// request whose bearer is spec's request token is answered {"value": "…"}, a token the issuer's
// key signs for the request's audience, else for https://github.com/<owner>, in the claims GitHub
// writes of that run, issued at c's present, with a new jti each time; any other is answered 401
// in GitHub's refusal shape. It answers loopback callers only, for the reason the sign-in control
// does: whoever can reach it mints a token the broker takes for that workflow's run.
func actionsTokenHandler(c clock.Clock, issuer *oidctest.Issuer, key *oidctest.Key, p *process, spec actionsSpec) http.Handler {
	owner, _, _ := strings.Cut(spec.repository, "/")
	run := spec.repository + "/" + spec.workflow + "@" + spec.ref
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !loopbackCaller(w, r, "the Actions token request") {
			return
		}
		w.Header().Set("Content-Type", "application/json")
		scheme, bearer, _ := strings.Cut(r.Header.Get("Authorization"), " ")
		if !strings.EqualFold(scheme, "bearer") || subtle.ConstantTimeCompare([]byte(bearer), []byte(spec.requestToken)) != 1 {
			w.WriteHeader(http.StatusUnauthorized)
			_ = json.NewEncoder(w).Encode(actionsRefusal{
				Source: "dev-oidc-issuer", StatusCode: http.StatusUnauthorized,
				ErrorMessage: "the bearer is not this run's request token",
			})
			return
		}
		audience := r.URL.Query().Get("audience")
		if audience == "" {
			audience = "https://github.com/" + owner
		}
		now := c.Now()
		token := issuer.Mint(p, key, map[string]any{
			"iss": issuer.URL(), "aud": audience, "sub": "repo:" + spec.repository + ":ref:" + spec.ref,
			"iat": now.Unix(), "nbf": now.Unix(), "exp": now.Add(actionsTokenLifetime).Unix(),
			"jti": uuid.NewString(), "repository": spec.repository, "repository_owner": owner,
			"workflow_ref": run, "job_workflow_ref": run, "ref": spec.ref,
		})
		_ = json.NewEncoder(w).Encode(map[string]string{"value": token})
	})
}

// serve runs the issuer until ctx ends, writing every spec's token before it reports its URL and
// again each time four fifths of lifetime has passed, writing each run's request token and
// answering that run's token request, and serving the code flow for every client flow names it
// for and the device grant for every client it names for that. Every moment it reads is c's: the
// issuer's own (oidctest.NewOn), each token's iat and exp, and the rewrites' cadence. A token or a
// request token it cannot write ends it, 1.
func serve(ctx context.Context, c clock.Clock, specs []tokenSpec, actions []actionsSpec, flow codeFlow, lifetime time.Duration, stderr io.Writer) int {
	p := &process{stderr: stderr}
	defer p.stop()
	issuer := oidctest.NewOn(p, c)
	key := issuer.PublishKey(p, "dev-signing-key")
	for _, client := range flow.codeClients.clients {
		issuer.EnableCodeFlow(key, client.clientID, client.clientSecret, client.redirectURI)
	}
	for _, client := range flow.deviceClients.clients {
		issuer.EnableDeviceFlow(key, client.clientID, client.clientSecret)
	}
	if flow.serves() {
		if flow.signInAs != "" {
			issuer.SignInByDefault(person(flow.signInAs, flow.signInGroup))
		}
		issuer.Handle("POST /_dev/sign-in-as", signInAsHandler(issuer))
		issuer.Handle("POST /_dev/refuse-refresh", refuseRefreshHandler(issuer))
	}
	if len(flow.deviceClients.clients) > 0 {
		issuer.Handle("POST /_dev/approve-device-code", approveDeviceCodeHandler(issuer))
	}
	issuer.Handle("POST /_dev/mint", mintHandler(c, issuer, key, p, lifetime))
	// Each account's pod, a random UUID as the API server assigns a pod's uid, shared by every
	// token of that account: one pod carries one projected token per audience.
	uids := map[string]string{}
	for i, spec := range specs {
		if _, known := uids[spec.account]; !known {
			uids[spec.account] = uuid.NewString()
		}
		specs[i].podUID = uids[spec.account]
	}
	writeAll := func() error {
		for _, spec := range specs {
			if err := writeToken(c, issuer, key, p, spec, lifetime); err != nil {
				return err
			}
		}
		return nil
	}
	if err := writeAll(); err != nil {
		fmt.Fprintf(stderr, "dev-oidc-issuer: %v\n", err)
		return 1
	}
	for _, spec := range specs {
		fmt.Fprintf(stderr, "dev-oidc-issuer: %s holds %s's token for audience %s (pod %s)\n", spec.file, spec.account, spec.audience, spec.podUID)
	}
	// Each run's request token, written once: GitHub hands a job one for the whole run.
	for i := range actions {
		actions[i].requestToken = rand.Text()
		if err := replaceFile(actions[i].file, actions[i].requestToken+"\n"); err != nil {
			fmt.Fprintf(stderr, "dev-oidc-issuer: %v\n", err)
			return 1
		}
		route := fmt.Sprintf("/_actions/token/%d", i+1)
		issuer.Handle("GET "+route, actionsTokenHandler(c, issuer, key, p, actions[i]))
		fmt.Fprintf(stderr, "dev-oidc-issuer: %s holds the request token of %s/%s@%s's Actions run (request URL %s%s?api-version=2.0)\n",
			actions[i].file, actions[i].repository, actions[i].workflow, actions[i].ref, issuer.URL(), route)
	}
	signsIn := "nobody until one is queued"
	if flow.signInAs != "" {
		signsIn = strings.ToLower(flow.signInAs)
	}
	if len(flow.codeClients.clients) > 0 {
		fmt.Fprintf(stderr, "dev-oidc-issuer: code flow serves client %s; an authorization with none queued at /_dev/sign-in-as signs in %s\n", strings.Join(flow.codeClients.ids(), ", "), signsIn)
	}
	if len(flow.deviceClients.clients) > 0 {
		fmt.Fprintf(stderr, "dev-oidc-issuer: device flow serves client %s; an approval at /_dev/approve-device-code with none queued at /_dev/sign-in-as signs in %s\n", strings.Join(flow.deviceClients.ids(), ", "), signsIn)
	}
	fmt.Fprintf(stderr, "dev-oidc-issuer: issuer listening url=%s\n", issuer.URL())
	// The rewrites run on clock.Ticker, which arms each tick only once the rewrite before it is
	// done: a test that sees the next tick armed on its fake knows the file holds the new token.
	ticks := clock.NewTicker(c, lifetime*4/5, false)
	defer ticks.Stop()
	for {
		select {
		case <-ctx.Done():
			return 0
		case <-ticks.C():
			ticks.Took()
			if err := writeAll(); err != nil {
				fmt.Fprintf(stderr, "dev-oidc-issuer: %v\n", err)
				return 1
			}
			ticks.Next()
		}
	}
}

// mintToken mints one ServiceAccount token: the claims a projected service-account token carries
// for account at audience, bound to the pod podUID, issued at c's present and expiring lifetime
// from then. Both the token a --token file holds and the one the mint control answers are minted
// here, so the two can never drift.
func mintToken(c clock.Clock, issuer *oidctest.Issuer, key *oidctest.Key, p *process, account, audience, podUID string, lifetime time.Duration) string {
	now := c.Now()
	claims := issuer.Claims(account, audience)
	claims["iat"] = now.Unix()
	claims["exp"] = now.Add(lifetime).Unix()
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	return issuer.Mint(p, key, claims)
}

// writeToken mints spec's token, issued at c's present and expiring lifetime from then, and
// replaces spec.file with it.
func writeToken(c clock.Clock, issuer *oidctest.Issuer, key *oidctest.Key, p *process, spec tokenSpec, lifetime time.Duration) error {
	return replaceFile(spec.file, mintToken(c, issuer, key, p, spec.account, spec.audience, spec.podUID, lifetime)+"\n")
}

// replaceFile replaces file with content in one rename, so a reader sees the old content or the
// new and never a part of either, in a file its owner alone may read (os.CreateTemp's 0600).
func replaceFile(file, content string) error {
	temporary, err := os.CreateTemp(filepath.Dir(file), "."+filepath.Base(file)+".*")
	if err != nil {
		return fmt.Errorf("write %s: %w", file, err)
	}
	_, err = temporary.WriteString(content)
	if closeErr := temporary.Close(); err == nil {
		err = closeErr
	}
	if err == nil {
		err = os.Rename(temporary.Name(), file)
	}
	if err != nil {
		_ = os.Remove(temporary.Name())
		return fmt.Errorf("write %s: %w", file, err)
	}
	return nil
}

// process is oidctest.TB for a command rather than a test: a failure ends the process, as it ends
// a test, and the cleanups run when the command stops serving.
type process struct {
	stderr   io.Writer
	cleanups []func()
}

func (*process) Helper() {}

func (p *process) Fatalf(format string, args ...any) {
	fmt.Fprintf(p.stderr, "dev-oidc-issuer: "+format+"\n", args...)
	os.Exit(1)
}

func (p *process) Cleanup(f func()) { p.cleanups = append(p.cleanups, f) }

func (p *process) stop() {
	for i := len(p.cleanups) - 1; i >= 0; i-- {
		p.cleanups[i]()
	}
}
