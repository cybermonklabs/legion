package main

import (
	"cmp"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/cipheraddr"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/proxyrules"
	"github.com/sjawhar/envoy/internal/cipherclient"
	"github.com/sjawhar/envoy/internal/fold"
	"github.com/sjawhar/envoy/internal/redact"
	"github.com/sjawhar/envoy/tlstimeout"
)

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
	if err := requireTrustedBrokerURL(base); err != nil {
		_, _ = fmt.Fprintf(stderr, "agent-secrets result-grant: %s\n", redact.OneLine(err.Error()))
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
	recorded := &http.Client{Transport: tlstimeout.Transport(http.DefaultTransport, tlsTimeouts)}
	client, err := cipherclient.New(cipherclient.Config{
		BrokerURL: base, Key: key, Subject: subject, NoLauncherCredential: true,
		HTTP: recorded, UserAgent: brokerUserAgent,
	})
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
		if errors.Is(err, cipherclient.ErrPlaceholderForm) {
			fmt.Fprintf(stderr, placeholderFormRefusal, err)
			return 1
		}
		fmt.Fprintf(stderr, "agent-secrets result-grant: %s\n", redact.OneLine(subject.cut(err.Error())))
		return 1
	}
	release := airlockReleaseOf(grant.Release)
	hosts := release.Names[oauthwire.AirlockResultsName].Hosts
	dispatchURL := os.Getenv("DISPATCH_URL")
	host := dispatchHost(dispatchURL)
	if !proxyrules.HostBound(hosts, host) {
		fmt.Fprintf(stderr, "agent-secrets result-grant: DISPATCH_URL names %s, which the airlock does not bind, so the command's writes would go around it; nothing was run\n",
			redact.OneLine(cmp.Or(host, "no host")))
		return 1
	}
	if !throughTheProxy(dispatchURL) {
		fmt.Fprintf(stderr, "agent-secrets result-grant: DISPATCH_URL names %s, which the airlock binds, but not as https on port 443, the one way the command's writes go through the airlock's proxy; otherwise they would go around it; nothing was run\n",
			redact.OneLine(host))
		return 1
	}
	if os.Getenv("GITHUB_ACTIONS") == "true" {
		fmt.Fprintf(stdout, "::add-mask::%s\n", grant.Placeholder)
		if grant.Release.ProxyPassword != grant.Placeholder {
			fmt.Fprintf(stdout, "::add-mask::%s\n", grant.Release.ProxyPassword)
		}
		proxyBasic := base64.StdEncoding.EncodeToString([]byte(cipheraddr.AirlockProxyUser + ":" + grant.Release.ProxyPassword))
		fmt.Fprintf(stdout, "::add-mask::%s\n", proxyBasic)
	}
	environ := slices.DeleteFunc(os.Environ(), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return name == oauthwire.AirlockResultRunEnv || slices.Contains(oidcRequestVars, name)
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
	if run := grant.ResultRun; run != nil {
		data, err := json.Marshal(struct {
			oauthwire.ResultRun
			PlaceholderSHA256 string `json:"placeholder_sha256"`
		}{*run, fmt.Sprintf("%x", sha256.Sum256([]byte(grant.Placeholder)))})
		if err == nil {
			environment = append(environment, oauthwire.AirlockResultRunEnv+"="+string(data))
		}
	}
	if err := syscall.Exec(path, command, environment); err != nil {
		fmt.Fprintln(stderr, "agent-secrets result-grant: could not execute the command")
		return exitCannotRun
	}
	return 0
}

var oidcRequestVars = []string{cipherclient.ActionsIDTokenRequestURLVar, cipherclient.ActionsIDTokenRequestTokenVar}

var errNotAWorkflowRun = errors.New("the identity is no GitHub workflow run")

const placeholderFormRefusal = "agent-secrets result-grant: %s; nothing was run\n"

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

func (r *runIdentity) cut(text string) string {
	for _, token := range r.given {
		text = strings.ReplaceAll(text, token, "[redacted]")
	}
	return text
}

func airlockReleaseOf(release oauthwire.AirlockRelease) *AirlockRelease {
	names := make(map[string]AirlockName, len(release.Names))
	for name, held := range release.Names {
		names[name] = AirlockName(held)
	}
	return &AirlockRelease{ProxyURL: release.ProxyURL, CACertificate: release.CACertificate, ProxyPassword: release.ProxyPassword, Names: names}
}

func dispatchHost(value string) string {
	parsed, err := url.Parse(strings.TrimSpace(value))
	if err != nil {
		return ""
	}
	return fold.ASCII(parsed.Hostname())
}

func throughTheProxy(value string) bool {
	parsed, err := url.Parse(strings.TrimSpace(value))
	return err == nil && parsed.Scheme == "https" && (parsed.Port() == "" || parsed.Port() == "443")
}
