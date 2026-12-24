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

const tokenLifetime = machine.MaxTokenLoginLifetime

const actionsTokenLifetime = 10 * time.Minute

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, clock.Real(), os.Args[1:], os.Stderr))
}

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

type codeFlow struct {
	codeClients, deviceClients clientFlags
	signInAs, signInGroup      string
}

func (f codeFlow) serves() bool {
	return len(f.codeClients.clients)+len(f.deviceClients.clients) > 0
}

type clientSpec struct {
	clientID, clientSecret, redirectURI string
}

type clientFlags struct {
	flagName string
	redirect bool
	clients  []clientSpec
}

func (f *clientFlags) String() string { return "" }

func (f clientFlags) ids() []string {
	ids := make([]string, len(f.clients))
	for i, client := range f.clients {
		ids[i] = client.clientID
	}
	return ids
}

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

const devProvider = "DevIdP"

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

func loopbackCaller(w http.ResponseWriter, r *http.Request, what string) bool {
	host, _, err := net.SplitHostPort(r.RemoteAddr)
	if ip := net.ParseIP(host); err != nil || ip == nil || !ip.IsLoopback() {
		http.Error(w, what+" answers loopback callers only", http.StatusForbidden)
		return false
	}
	return true
}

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

type tokenSpec struct {
	audience, account, file, podUID string
}

type tokenFlags []tokenSpec

func (f *tokenFlags) String() string { return "" }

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

type actionsSpec struct {
	repository, workflow, ref, file, requestToken string
}

type actionsFlags []actionsSpec

func (f *actionsFlags) String() string { return "" }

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

type actionsRefusal struct {
	Source       string `json:"source"`
	StatusCode   int    `json:"statusCode"`
	ErrorMessage string `json:"errorMessage"`
}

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

func mintToken(c clock.Clock, issuer *oidctest.Issuer, key *oidctest.Key, p *process, account, audience, podUID string, lifetime time.Duration) string {
	now := c.Now()
	claims := issuer.Claims(account, audience)
	claims["iat"] = now.Unix()
	claims["exp"] = now.Add(lifetime).Unix()
	claims["kubernetes.io"] = map[string]any{"pod": map[string]any{"uid": podUID}}
	return issuer.Mint(p, key, claims)
}

func writeToken(c clock.Clock, issuer *oidctest.Issuer, key *oidctest.Key, p *process, spec tokenSpec, lifetime time.Duration) error {
	return replaceFile(spec.file, mintToken(c, issuer, key, p, spec.account, spec.audience, spec.podUID, lifetime)+"\n")
}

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
