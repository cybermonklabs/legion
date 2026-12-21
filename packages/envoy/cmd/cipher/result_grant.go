package main

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/placeholder"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/tlstimeout"
)

// cmdResultGrant proves a GitHub workflow run at the broker's token endpoint and runs COMMAND
// with the proxy placeholder of the run's result grant (cipherclient.Client.AirlockPlaceholder),
// so the command's result writes reach Dispatch only through the broker's airlock proxy, which
// holds the run's results token and the key it is bound to. This process holds neither: the DPoP
// key it proves the trade with is made here, in memory, never written, and dies with the exec.
//
// Nothing runs when the trade is refused, when the placeholder answered is not of the form the
// broker mints a result grant's in, when DISPATCH_URL names a host the grant does not bind or
// is not https on port 443 - the command's writes would go around the proxy with the placeholder in
// them - or when the airlock release cannot be prepared. In a GitHub job the placeholder, which is the proxy's
// password and which a proxy's error can quote, is masked in the job's log first.
func cmdResultGrant(args []string, stdout, stderr io.Writer) int {
	sep := -1
	for i, arg := range args {
		if arg == "--" {
			sep = i
			break
		}
	}
	before := args
	if sep >= 0 {
		before = args[:sep]
	}
	flags := newFlagSet("result-grant", stderr)
	if err := flags.Parse(before); err != nil {
		return exitUsage(err)
	}
	if flags.NArg() != 0 || sep < 0 || sep+1 >= len(args) {
		fmt.Fprintln(stderr, "agent-secrets result-grant: use result-grant -- COMMAND [ARGS...]")
		return exitUsageError
	}
	command := args[sep+1:]
	path, err := exec.LookPath(command[0])
	if err != nil {
		fmt.Fprintln(stderr, "agent-secrets result-grant: command not found")
		return exitNotFound
	}
	base := brokerBaseURL()
	if base.Empty() {
		fmt.Fprintln(stderr, "agent-secrets result-grant: AGENT_SECRETS_URL is required")
		return exitUsageError
	}
	source, err := cipherclient.MachineIdentity(os.Getenv)
	if err != nil || source == nil {
		fmt.Fprintln(stderr, "agent-secrets result-grant: a GitHub workflow identity is required")
		return exitUsageError
	}
	switch source.(type) {
	case *cipherclient.GitHubActionsIdentity, *cipherclient.WorkflowRunTokenFile:
	default:
		fmt.Fprintln(stderr, "agent-secrets result-grant: only a GitHub workflow identity can request results")
		return exitUsageError
	}
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		fmt.Fprintln(stderr, "agent-secrets result-grant: could not make the key the trade is proved with")
		return 1
	}
	subject := &runIdentity{Source: source}
	// The trade sends over http.DefaultTransport with a record of each TLS handshake timeout it
	// meets (tlsTimeouts), on a client with no bound of its own, as http.DefaultClient has
	// none: ctx below bounds the call.
	recorded := &http.Client{Transport: tlstimeout.Transport(http.DefaultTransport, tlsTimeouts)}
	client, err := cipherclient.New(cipherclient.Config{BrokerURL: base, Key: key, Subject: subject, NoLauncherCredential: true, HTTP: recorded})
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets result-grant: %s\n", redact.OneLine(err.Error()))
		return 1
	}
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	grant, err := client.AirlockPlaceholder(ctx)
	if err != nil {
		if errors.Is(err, errNotAWorkflowRun) {
			fmt.Fprintln(stderr, "agent-secrets result-grant: only a GitHub workflow identity can request results")
			return exitUsageError
		}
		fmt.Fprintf(stderr, "agent-secrets result-grant: %s\n", redact.OneLine(subject.cut(err.Error())))
		return 1
	}
	if results := placeholder.MintedPrefix(oauthwire.AirlockResultsWord); !placeholder.Whole(grant.Placeholder, results) {
		// The placeholder goes into the mask's workflow command in a GitHub job (maskPlaceholder),
		// and into the child's environment and its proxy's URL in every run: a line break in it
		// would let the broker's answer write workflow commands of its own into the job's log.
		fmt.Fprintf(stderr, "agent-secrets result-grant: the broker answered a placeholder that is not of the form it mints a result grant's in (%s and %d letters and digits); nothing was run\n",
			results, placeholder.Length)
		return 1
	}
	release := airlockReleaseOf(grant.Release)
	hosts := release.Names[oauthwire.AirlockResultsName].Hosts
	dispatchURL := os.Getenv("DISPATCH_URL")
	host := dispatchHost(dispatchURL)
	if !proxyrules.HostBound(hosts, host) {
		fmt.Fprintf(stderr, "agent-secrets result-grant: DISPATCH_URL names %s, which the airlock does not bind (it binds %s), so the command's writes would go around it; nothing was run\n",
			redact.OneLine(cmp.Or(host, "no host")), strings.Join(hosts, ", "))
		return 1
	}
	if !throughTheProxy(dispatchURL) {
		// The child's HTTPS_PROXY covers https alone, and the proxy reads a bound host on 443
		// alone: an http URL would send the placeholder in the clear straight to the host, and
		// another port would tunnel the write past the proxy's checks.
		fmt.Fprintf(stderr, "agent-secrets result-grant: DISPATCH_URL names %s, which the airlock binds, but not as https on port 443, the one way the command's writes go through the airlock's proxy; otherwise they would go around it; nothing was run\n",
			redact.OneLine(host))
		return 1
	}
	if !maskPlaceholder(grant.Placeholder, stdout, stderr) {
		return 1
	}
	// The command gets the placeholder and no identity of the run's own: buildChildEnv drops
	// every AGENT_SECRETS_* variable but sessionIdentityVars, AGENT_SECRETS_MACHINE_IDENTITY
	// among them, which would let an `agent-secrets` the command runs trade the run's token again,
	// and GitHub's OIDC token request is dropped here (oidcRequestVars), with which the command could
	// ask GitHub for the run's token itself. Its one name goes in its environment by the exec form's
	// variable rule (releasedVariables), and it is released no value, so the trust decided and
	// written is its inherited environment's with the placeholder in it, as the exec form decides it
	// (prepareProxyTrustForCommand). Its git takes the run's proxy for the hosts the results name
	// binds, as the exec form's does (gitProxyPairs), so a git call of the command to Dispatch goes
	// through the proxy as its HTTPS_PROXY says.
	environ := slices.DeleteFunc(os.Environ(), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return slices.Contains(oidcRequestVars, name)
	})
	released, err := releasedVariables(environ, nil, nil, release)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets result-grant: %s; nothing was run\n", redact.OneLine(err.Error()))
		return 1
	}
	files, err := prepareProxyTrustForCommand(environ, released, release, grant.GrantID, &grant.ExpiresAt, stderr)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets result-grant: %s\n", redact.OneLine(err.Error()))
		return 1
	}
	environment, err := buildChildEnv(environ, released, release, files)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets result-grant: %s\n", redact.OneLine(err.Error()))
		return 1
	}
	if err := syscall.Exec(path, command, environment); err != nil {
		fmt.Fprintln(stderr, "agent-secrets result-grant: could not execute the command")
		return exitCannotRun
	}
	return 0
}

// maskPlaceholder writes the placeholder's mask: through the step's writer in a step that holds a
// token file, and on stdout in any other GitHub job. A mask it cannot write it reports on stderr
// and answers false.
func maskPlaceholder(placeholder string, stdout, stderr io.Writer) bool {
	if os.Getenv("CI_LOG_STEP_TOKEN_FILE") != "" {
		writer := os.Getenv("CI_LOG_STEP_WRITER")
		info, err := os.Stat(writer)
		if !filepath.IsAbs(writer) || err != nil || !info.Mode().IsRegular() || info.Mode().Perm()&0o111 == 0 {
			fmt.Fprintln(stderr, "agent-secrets result-grant: CI_LOG_STEP_WRITER must name an absolute executable file; nothing was run")
			return false
		}
		mask := exec.CommandContext(context.Background(), writer, "add-mask")
		mask.Stdin = strings.NewReader(placeholder)
		// A writer's diagnostics can quote its stdin, so neither output stream may reach the log.
		if err := runChild(mask); err != nil {
			fmt.Fprintln(stderr, "agent-secrets result-grant: CI_LOG_STEP_WRITER failed to mask the placeholder; nothing was run")
			return false
		}
		return true
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		if _, err := fmt.Fprintf(stdout, "::add-mask::%s\n", placeholder); err != nil {
			fmt.Fprintln(stderr, "agent-secrets result-grant: could not write the placeholder mask; nothing was run")
			return false
		}
	}
	return true
}

// oidcRequestVars are GitHub's OIDC token request, the URL and the bearer with which a job that
// holds `id-token: write` asks GitHub for the run's token. cmdResultGrant reads them to prove the
// run (cipherclient.MachineIdentity) and its command gets neither: the command writes with the
// placeholder alone, and with them it could ask GitHub for the run's token and trade it at the
// broker for a grant of its own. The exec form's child keeps them, since a command run there, such
// as a signer of the job's own, may ask GitHub for a token.
var oidcRequestVars = []string{cipherclient.ActionsIDTokenRequestURLVar, cipherclient.ActionsIDTokenRequestTokenVar}

// errNotAWorkflowRun is runIdentity's refusal of a token the identity answered under another type
// than a GitHub workflow run's.
var errNotAWorkflowRun = errors.New("the identity is no GitHub workflow run")

// runIdentity is the run's identity as the trade reads it: a workflow run's token and nothing
// else, and each token it answered kept so that an error this command prints can be cut of it.
type runIdentity struct {
	cipherclient.Source
	given []string
}

func (r *runIdentity) Token(ctx context.Context) (string, string, error) {
	token, kind, err := r.Source.Token(ctx)
	if token != "" {
		r.given = append(r.given, token)
	}
	if err == nil && kind != oauthwire.SubjectTokenTypeGitHub {
		return "", "", errNotAWorkflowRun
	}
	return token, kind, err
}

// cut is text with every token the identity answered written as [redacted].
func (r *runIdentity) cut(text string) string {
	for _, token := range r.given {
		text = strings.ReplaceAll(text, token, "[redacted]")
	}
	return text
}

// airlockReleaseOf is the token endpoint's airlock release as the exec form reads one.
func airlockReleaseOf(release oauthwire.AirlockRelease) *AirlockRelease {
	names := make(map[string]AirlockName, len(release.Names))
	for name, held := range release.Names {
		names[name] = AirlockName(held)
	}
	return &AirlockRelease{ProxyURL: release.ProxyURL, CACertificate: release.CACertificate, ProxyPassword: release.ProxyPassword, Names: names}
}

// dispatchHost is the host DISPATCH_URL names, without its port and ASCII lower-cased as the proxy
// folds a host (fold.ASCII), and "" for a value that is no URL with a host. Whether the grant binds
// it is the proxy's own rule, proxyrules.HostBound.
func dispatchHost(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return ""
	}
	return fold.ASCII(parsed.Hostname())
}

// throughTheProxy reports whether DISPATCH_URL is an https URL on port 443, written or left to the
// scheme: the one form of a write to a bound host that the child's HTTPS_PROXY sends to the airlock's
// proxy and the proxy reads (it decrypts a bound host on 443 alone).
func throughTheProxy(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	return err == nil && parsed.Scheme == "https" && (parsed.Port() == "" || parsed.Port() == "443")
}
