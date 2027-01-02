// Command merge-bot-fault-proxy is the fault proxy of the merge bot's rehearsal in a scratch
// repository. During the rehearsal the GitHub calls of Dispatch's worker go through it, and so do
// the Git fetches and pushes of the merge window's conflict worker, a service of its own: each
// staging request that Dispatch's worker sends the conflict worker carries the worker's
// DISPATCH_BROKER_PROXY_URL and CA bundle, and the conflict worker runs Git with them as
// HTTPS_PROXY and GIT_SSL_CAINFO. It changes only the calls that an armed switch chooses, for a
// repository that --repos names, and passes every other call unchanged. It has no use once the
// rehearsal has run: remove it when no rehearsal of the merge bot needs it.
//
// It is an HTTP CONNECT proxy on --listen (127.0.0.1:8888 by default, which serves only a caller
// in the proxy's own pod). Give an address that both Dispatch's worker and the conflict worker
// reach, since the conflict worker runs in a pod of its own. A CONNECT to api.github.com on port
// 443 is opened with a leaf of the proxy's own CA, and each request on it is forwarded to
// api.github.com with the switches applied, and each answer reaches the caller as GitHub sends
// it. A CONNECT to any other host or port, github.com of the conflict worker's Git among them, is
// a tunnel of bytes that the proxy never reads; it ends once no byte has crossed it for 5
// minutes, also after one side has half-closed. A direct
// CONNECT to a loopback or unspecified address, or to an address of the proxy's own network
// interfaces, is refused, so a caller cannot reach the control listener through the proxy, and so
// is a direct CONNECT to a link-local address, such as a cloud's metadata server. A CONNECT that
// carries a Proxy-Authorization, as the worker's writes and the conflict worker's Git through the
// secrets broker's airlock do, goes through --upstream-proxy with that Proxy-Authorization
// unchanged, and the proxy trusts --upstream-ca for what it answers; a CONNECT without one goes
// straight to its host. Where the upstream proxy refuses a CONNECT, its answer reaches the caller:
// as the answer to the caller's CONNECT, or, for a later connection of an open tunnel, as the
// answer to the request; a refusal whose answer cannot be read whole, or passes 1 MiB, is answered
// 502 and says so.
//
// The proxy speaks HTTP/1.1 on purpose, both to its callers inside an intercepted tunnel and to
// api.github.com or the upstream proxy, so each call is one HTTP/1.1 exchange that it holds,
// refuses, rewrites or passes on its own. A GitHub answer with trailers reaches the caller with
// its trailers after the body and without a Content-Length, even where GitHub gave one.
// TestAStandinGitHubThatSpeaksHTTP2GetsHTTP1FromTheProxy fails if the proxy starts to speak
// HTTP/2 to GitHub.
//
// A caller's CONNECT, with its Proxy-Authorization, reaches --listen in cleartext, as it reaches
// an http:// airlock. Admit to --listen Dispatch's worker and the conflict worker, and no other
// caller, over a route that protects the grant's credential as well as their route to the airlock
// does; a route that admits the worker alone cuts off the Git of each staging, for every
// repository of the merge window. Keep --control off every network but the operator's: any
// caller that reaches --control can arm and disarm switches.
//
// --ca-dir holds the proxy's CA: ca.pem and ca-key.pem, made there on the first start (the
// directory too, with mode 0700) and kept across restarts, and, with --upstream-ca,
// broker-ca-bundle.pem, the proxy's root and then the upstream proxy's certificates, for
// DISPATCH_BROKER_CA_FILE. A start whose kept root does not fit (it ends within a day, or names
// other hosts) fails and says which files to remove.
//
// Switches are armed over the control listener (--control, 127.0.0.1:8889 by default):
//
//	POST   /switches       {"kind": "withhold", "repo": "owner/name", "number": 7, "duration": "10m"}
//	                       {"kind": "unknown", "repo": "owner/name", "number": 8}
//	GET    /switches       the armed switches
//	DELETE /switches/{id}  disarm one switch; DELETE /switches disarms every switch
//	GET    /log            the log (below), oldest line first, as application/x-ndjson
//	GET    /ca.pem         the proxy's CA certificate
//	GET    /healthz        200 while the proxy serves
//
// A switch names a pull request by its repository, one that --repos names, and its number. A
// call matches it where the call's path, as the worker sent it, names that repository (in any
// case) and number; a path with an escaped character in the owner, the name or the number
// matches no switch.
//
// A withhold switch holds each read of its pull request (GET /repos/{owner}/{repo}/pulls/{number})
// unanswered, from the first such read after its arming, by whichever caller sends it, until its
// window ends (duration, 10m by default) or it is disarmed, and then forwards the read and answers
// GitHub's answer; a read that was held is never held again. The switch ends when its window
// ends. Dispatch's GitHub client gives up on a call after 20 seconds and calls again, so each of
// its reads in the window is held until it leaves, and the read that follows the window passes.
// An unknown switch drops the If-None-Match and If-Modified-Since of each read of its pull
// request. Where GitHub answers such a read 200 with one JSON object of at most 16 MiB, plain or
// gzip, that holds "mergeable" at most once, the caller gets GitHub's body with "mergeable": null
// and without the answer's ETag and Last-Modified; any other answer passes as GitHub wrote it. The
// switch answers the first merge call of its pull request (PUT
// /repos/{owner}/{repo}/pulls/{number}/merge) with 405 without sending it to GitHub, and the
// second merge call and each later one pass; no switch matches a merge through /merge-async, which
// a stack takes. It ends when it is disarmed.
//
// # The log
//
// The proxy writes one JSON object a line on standard output, and GET /log answers the same
// lines. A standard output that blocks holds no call and no read of the log: its lines wait in
// memory, and an exit waits up to 5 seconds for them. There is one line for each switch armed,
// each switch ended, and each call that a switch changed. Every line has these fields:
//
//	time    when it happened: RFC 3339 in UTC, with nine digits of nanoseconds
//	event   "switch-armed", "call-changed" or "switch-ended"
//	switch  the switch's id, as POST /switches answered it
//	kind    "withhold" or "unknown"
//	repo    the repository the switch names, as --repos writes it
//	number  the pull request the switch names
//
// A switch-armed line of a withhold switch has "duration", its window as Go writes a duration
// ("10m0s"). A switch-ended line has "reason": "window-ended" or "disarmed". A call-changed line
// has "method", "path" (the call's path as the worker sent it) and "action":
//
//	withheld                 a read is held from now; "held_until" says until when
//	released                 a held read was sent to GitHub; "held_for" is how many seconds it
//	                         was held, and "detail" says why it was released
//	caller-left-not-sent     the caller of a held read left; the read was never sent
//	forward-failed-not-sent  a released read or a passed merge call could not be sent; "status"
//	                         is what the caller received, and "detail" says why
//	mergeable-null           GitHub's answer to a read now says "mergeable": null; "status" is
//	                         GitHub's status, and "detail" says what changed
//	not-rewritten            GitHub's answer to a read the unknown switch chose passed as GitHub
//	                         wrote it (a status other than 200, or a body the proxy could not
//	                         rewrite); "status" is GitHub's status, and "detail" says why; where
//	                         no answer came, no status and a "detail" that says so
//	refused-405-not-sent     the first merge call was answered 405 and never sent; "status" is 405
//	passed                   a later merge call was sent to GitHub; "status" is GitHub's status,
//	                         or, where no answer came, no status and a "detail" that says so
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

	"github.com/cybermonklabs/legion/packages/envoy/clock"
)

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	os.Exit(run(ctx, os.Args[1:], os.Stdout, os.Stderr, nil))
}

type options struct {
	listen        string
	control       string
	caDir         string
	repos         []string
	upstream      *url.URL
	upstreamCA    []byte
	upstreamRoots *x509.CertPool
}

func parseOptions(args []string, stderr io.Writer) (options, error) {
	flags := flag.NewFlagSet("merge-bot-fault-proxy", flag.ContinueOnError)
	flags.SetOutput(stderr)
	listen := flags.String("listen", "127.0.0.1:8888", "the proxy's address, which Dispatch's worker names in HTTPS_PROXY and DISPATCH_BROKER_PROXY_URL and passes in each staging request to the merge window's conflict worker, whose Git goes through it: give an address that both pods reach, since the default serves only this pod")
	control := flags.String("control", "127.0.0.1:8889", "the control listener's address, where switches are armed and the log is read")
	caDir := flags.String("ca-dir", "", "the directory of the proxy's CA: "+caCertFile+" and "+caKeyFile+" are read there, or made and written there when it holds neither; with --upstream-ca, "+caBundleFile+" is written there too (required)")
	repos := flags.String("repos", "", "the repositories, comma-separated owner/name, that a switch may name (required)")
	upstream := flags.String("upstream-proxy", "", "the proxy that a CONNECT carrying a Proxy-Authorization goes through: the value DISPATCH_BROKER_PROXY_URL had before the rehearsal")
	upstreamCA := flags.String("upstream-ca", "", "the PEM certificates that the upstream proxy's answers verify by: the file DISPATCH_BROKER_CA_FILE named before the rehearsal (required with --upstream-proxy)")
	flags.Usage = func() {
		fmt.Fprintln(stderr, "usage: envoy-merge-bot-fault-proxy --ca-dir DIR --repos OWNER/NAME[,...] [--listen ADDR] [--control ADDR] [--upstream-proxy URL --upstream-ca FILE]")
		flags.PrintDefaults()
	}
	if err := flags.Parse(args); err != nil {
		return options{}, err
	}
	if flags.NArg() > 0 {
		return options{}, fmt.Errorf("unexpected arguments: %s", strings.Join(flags.Args(), " "))
	}
	o := options{listen: *listen, control: *control, caDir: *caDir, repos: splitList(*repos)}
	if o.caDir == "" {
		return options{}, errors.New("--ca-dir is required")
	}
	if len(o.repos) == 0 {
		return options{}, errors.New("--repos is required: name the repositories a switch may change")
	}
	for _, repo := range o.repos {
		owner, name, ok := strings.Cut(repo, "/")
		if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
			return options{}, fmt.Errorf("--repos: %q is not owner/name", repo)
		}
	}
	switch {
	case *upstream == "" && *upstreamCA != "":
		return options{}, errors.New("--upstream-ca needs --upstream-proxy")
	case *upstream != "":
		parsed, err := url.Parse(*upstream)
		if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Host == "" || parsed.User != nil ||
			parsed.RawQuery != "" || parsed.Fragment != "" || parsed.ForceQuery {
			return options{}, errors.New("--upstream-proxy is no http(s) URL with a host and no user, query or fragment")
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

func splitList(value string) []string {
	var items []string
	for item := range strings.SplitSeq(value, ",") {
		if item = strings.TrimSpace(item); item != "" {
			items = append(items, item)
		}
	}
	return items
}

func run(ctx context.Context, args []string, stdout, stderr io.Writer, ready func(proxyAddr, controlAddr string)) int {
	fail := func(code int, err error) int {
		fmt.Fprintln(stderr, "merge-bot-fault-proxy:", err)
		return code
	}
	o, err := parseOptions(args, stderr)
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	if err != nil {
		return fail(2, err)
	}
	logger := slog.New(slog.NewJSONHandler(stderr, nil))
	proxyLn, err := net.Listen("tcp", o.listen)
	if err != nil {
		return fail(1, err)
	}
	defer func() { _ = proxyLn.Close() }()
	controlLn, err := net.Listen("tcp", o.control)
	if err != nil {
		return fail(1, err)
	}
	defer func() { _ = controlLn.Close() }()
	ca, err := openAuthority(o.caDir, []string{githubAPIHost}, o.upstreamCA, clock.Real())
	if err != nil {
		return fail(1, err)
	}
	switches := newSwitchboard(clock.Real(), o.repos, stdout)
	p := newProxy(config{host: githubAPIHost, upstream: o.upstream, upstreamRoots: o.upstreamRoots, log: logger}, ca, switches)
	defer p.close()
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
		"ca", filepath.Join(o.caDir, caCertFile), "intercepted_host", githubAPIHost, "repos", o.repos, "upstream_proxy", upstream)
	if ready != nil {
		ready(proxyLn.Addr().String(), controlLn.Addr().String())
	}
	code := 0
	select {
	case <-ctx.Done():
	case err := <-failed:
		code = fail(1, err)
	}
	shutdown, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = controlServer.Shutdown(shutdown)
	_ = proxyServer.Shutdown(shutdown)
	if !switches.awaitWritten(shutdown) {
		logger.Warn("merge-bot-fault-proxy: standard output did not take every log line before the exit; GET /log had them")
	}
	return code
}
