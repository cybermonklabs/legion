// Command merge-bot-fault-proxy is the fault proxy of the merge bot's rehearsal in a scratch
// repository (INFRA-7964, plan task t-test-repo, item 5). During the rehearsal the GitHub calls
// of Dispatch's worker go through it. It changes only the calls that an armed switch chooses, for
// a repository that --repos names, and passes every other call unchanged.
//
// It is an HTTP CONNECT proxy. A CONNECT to an intercepted host (--intercept-host, by default
// api.github.com) on port 443 is opened with a leaf of the proxy's own CA; each request on it is
// forwarded to the same host, with the switches applied. A CONNECT to any other host or port is a
// tunnel of bytes that the proxy never reads. A CONNECT that carries a Proxy-Authorization, as the
// worker's writes through the secrets broker's airlock do, goes through --upstream-proxy with that
// Proxy-Authorization unchanged, and the proxy trusts --upstream-ca for what it answers; a CONNECT
// without one goes straight to its host.
//
// Switches are armed over the control listener (--control):
//
//	POST   /switches       {"kind": "withhold", "repo": "owner/name", "number": 7, "duration": "10m"}
//	                       {"kind": "unknown", "repo": "owner/name", "number": 8}
//	GET    /switches       the armed switches
//	DELETE /switches/{id}  disarm one switch; DELETE /switches disarms every switch
//	GET    /log            the log (below), oldest line first, as application/x-ndjson
//	GET    /ca.pem         the proxy's CA certificate
//
// A withhold switch holds each read of its pull request (GET /repos/{owner}/{repo}/pulls/{number})
// unanswered, from the first such read after its arming until its window ends (duration, 10m by
// default) or it is disarmed, and then forwards the read and answers GitHub's answer. The switch
// ends when its window ends. An unknown switch answers each read of its pull request with
// GitHub's body but "mergeable": null, and answers the first merge call of its pull request (PUT
// /repos/{owner}/{repo}/pulls/{number}/merge) with 405 without sending it to GitHub; the second
// merge call and each later one pass. It ends when it is disarmed.
//
// # The log
//
// The proxy writes one JSON object a line on standard output, and GET /log answers the same
// lines. There is one line for each switch armed, each switch ended, and each call that a switch
// changed. Every line has these fields:
//
//	time    when it happened: RFC 3339 in UTC, with nine digits of nanoseconds
//	event   "switch-armed", "call-changed" or "switch-ended"
//	switch  the switch's id, as POST /switches answered it
//	kind    "withhold" or "unknown"
//	repo    the repository the switch names, as its arming wrote it
//	number  the pull request the switch names
//
// A switch-armed line of a withhold switch has "duration", its window as Go writes a duration
// ("10m0s"). A switch-ended line has "reason": "window-ended" or "disarmed". A call-changed line
// has "method", "path" (the call's path as the worker sent it) and "action":
//
//	withheld              a read is held from now; "held_until" says until when
//	released              a held read is sent to GitHub now; "held_for" is how many seconds it
//	                      was held, and "detail" says why it was released
//	caller-left-not-sent  the caller of a held read left; the read was never sent
//	mergeable-null        GitHub's answer to a read now says "mergeable": null; "status" is
//	                      GitHub's status, and "detail" says what changed
//	refused-405-not-sent  the first merge call was answered 405 and never sent; "status" is 405
//	passed                a later merge call was sent to GitHub; "status" is GitHub's status, or
//	                      502 with "detail" where GitHub was not reached
package main

import (
	"context"
	"crypto/x509"
	"errors"
	"flag"
	"fmt"
	"io"
	"log/slog"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/signal"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/sjawhar/envoy/clock"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr, nil))
}

// options are the command's flags, read.
type options struct {
	listen         string
	control        string
	caDir          string
	interceptHosts []string
	repos          []string
	upstream       *url.URL
	upstreamCA     []byte
	upstreamRoots  *x509.CertPool
}

func parseOptions(args []string, stderr io.Writer) (options, error) {
	flags := flag.NewFlagSet("merge-bot-fault-proxy", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listen := flags.String("listen", ":8888", "the proxy's address: HTTPS_PROXY and DISPATCH_BROKER_PROXY_URL name it")
	control := flags.String("control", "127.0.0.1:8889", "the control listener's address, where switches are armed and the log is read")
	caDir := flags.String("ca-dir", "", "the directory of the proxy's CA: "+caCertFile+" and "+caKeyFile+" are read there, or made and written there when it holds neither; with --upstream-ca, "+caBundleFile+" is written there too (required)")
	intercept := flags.String("intercept-host", "api.github.com", "the hosts, comma-separated, whose CONNECT to port 443 the proxy opens and reads")
	repos := flags.String("repos", "cybermonklabs/merge-queue-spike", "the repositories, comma-separated, that a switch may name")
	upstream := flags.String("upstream-proxy", "", "the proxy that a CONNECT carrying a Proxy-Authorization goes through: the value DISPATCH_BROKER_PROXY_URL had before the rehearsal")
	upstreamCA := flags.String("upstream-ca", "", "the PEM certificates that the upstream proxy's answers verify by: the file DISPATCH_BROKER_CA_FILE named before the rehearsal (required with --upstream-proxy)")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: envoy-merge-bot-fault-proxy --ca-dir DIR [--listen ADDR] [--control ADDR] [--upstream-proxy URL --upstream-ca FILE] [--repos LIST] [--intercept-host LIST]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	if flags.NArg() > 0 {
		return options{}, fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	o := options{listen: *listen, control: *control, caDir: *caDir, interceptHosts: splitList(*intercept, true), repos: splitList(*repos, false)}
	if o.caDir == "" {
		return options{}, errors.New("--ca-dir is required")
	}
	if len(o.interceptHosts) == 0 {
		return options{}, errors.New("--intercept-host names no host")
	}
	if len(o.repos) == 0 {
		return options{}, errors.New("--repos names no repository")
	}
	switch {
	case *upstream == "" && *upstreamCA != "":
		return options{}, errors.New("--upstream-ca needs --upstream-proxy")
	case *upstream != "":
		parsed, err := url.Parse(*upstream)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil {
			return options{}, fmt.Errorf("--upstream-proxy %q is no http(s) URL with a host and no user", *upstream)
		}
		if *upstreamCA == "" {
			return options{}, errors.New("--upstream-proxy needs --upstream-ca")
		}
		pemBytes, err := os.ReadFile(*upstreamCA)
		if err != nil {
			return options{}, fmt.Errorf("read --upstream-ca: %w", err)
		}
		roots := x509.NewCertPool()
		if !roots.AppendCertsFromPEM(pemBytes) {
			return options{}, fmt.Errorf("--upstream-ca %s holds no PEM certificate", *upstreamCA)
		}
		o.upstream, o.upstreamCA, o.upstreamRoots = parsed, pemBytes, roots
	}
	return o, nil
}

func splitList(value string, lower bool) []string {
	var items []string
	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			if lower {
				item = strings.ToLower(item)
			}
			items = append(items, item)
		}
	}
	return items
}

// run serves until ctx ends. ready, where it is not nil, receives the two listeners' addresses once
// both listen.
func run(ctx context.Context, args []string, stdout, stderr io.Writer, ready func(proxyAddr, controlAddr string)) int {
	o, err := parseOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		fmt.Fprintln(stderr, "merge-bot-fault-proxy:", err)
		return 2
	}
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	ca, err := openAuthority(o.caDir, o.interceptHosts, o.upstreamCA, clock.Real())
	if err != nil {
		fmt.Fprintln(stderr, "merge-bot-fault-proxy:", err)
		return 1
	}
	hosts := map[string]bool{}
	for _, host := range o.interceptHosts {
		hosts[host] = true
	}
	switches := newSwitchboard(clock.Real(), o.repos, stdout)
	p := newProxy(config{interceptHosts: hosts, upstream: o.upstream, upstreamRoots: o.upstreamRoots, log: logger}, ca, switches)
	defer p.close()
	proxyLn, err := net.Listen("tcp", o.listen)
	if err != nil {
		fmt.Fprintln(stderr, "merge-bot-fault-proxy:", err)
		return 1
	}
	controlLn, err := net.Listen("tcp", o.control)
	if err != nil {
		_ = proxyLn.Close()
		fmt.Fprintln(stderr, "merge-bot-fault-proxy:", err)
		return 1
	}
	proxyServer := &http.Server{Handler: p, ReadHeaderTimeout: 30 * time.Second}
	controlServer := &http.Server{Handler: switches.control(ca.certPEM), ReadHeaderTimeout: 30 * time.Second}
	failed := make(chan error, 2)
	go func() { failed <- proxyServer.Serve(proxyLn) }()
	go func() { failed <- controlServer.Serve(controlLn) }()
	upstream := ""
	if o.upstream != nil {
		upstream = o.upstream.Redacted()
	}
	logger.Info("merge-bot-fault-proxy: serving",
		"proxy", proxyLn.Addr().String(), "control", controlLn.Addr().String(),
		"ca", filepath.Join(o.caDir, caCertFile), "intercept_hosts", o.interceptHosts, "repos", o.repos, "upstream_proxy", upstream)
	if ready != nil {
		ready(proxyLn.Addr().String(), controlLn.Addr().String())
	}
	code := 0
	select {
	case <-ctx.Done():
	case err := <-failed:
		fmt.Fprintln(stderr, "merge-bot-fault-proxy:", err)
		code = 1
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = controlServer.Shutdown(shutdown)
	_ = proxyServer.Shutdown(shutdown)
	return code
}
