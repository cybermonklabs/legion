package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sjawhar/envoy/tlstimeout"

	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

// operatorCall is one command that reaches the daemon over the operator's bearer — each `legion
// claims` subcommand, each `legion project` subcommand, each `legion intake` subcommand, and
// `legion issue status <issue> <status>` from an operator shell: the flags every one of them takes
// — where the daemon is and the file holding the bearer — and the streams it reports on.
//
// The bearer is only ever a file's contents: no flag takes it as a value, so it is in no argv, and
// once read it goes into the request's Authorization header and nowhere else — no line these
// commands print carries it.
type operatorCall struct {
	cmd            *cobra.Command
	flags          *pflag.FlagSet
	tokenFile      *string
	configPath     *string
	port           *int
	stdout, stderr io.Writer
	// wait is the --wait flag, when the command takes one (withWait), and waited the bound the
	// whole call runs under: the flag's value, or defaultWait when the flag is left unset. until
	// is the moment the call's bound expires: waited from when check reads the call, or set and
	// moved by a command that bounds its call otherwise (`legion project release`, waitUntil),
	// which leaves waited zero. Every request the command makes is bounded by that one moment, so
	// a command that reads the claims in a loop is bounded by its --wait and not by --wait per
	// request.
	wait   *time.Duration
	waited time.Duration
	until  time.Time
}

// defaultWait is --wait's default, the bound of a call that names none: a minute. The call reads
// it through programbound when the flag is left unset, so this package's tests can give it their
// own deadline: a stand-in daemon a loaded machine made slower than the minute would have the call
// refused, and the row would read the refusal.
var defaultWait = time.Minute

func init() {
	programbound.Register(&defaultWait)
}

// withWait gives the command a --wait flag bounding its whole call, which every `legion claims`
// subcommand takes: a command that does not answer is worse than one that refuses, and an
// operator waiting on a worker whose pod is coming up has waited minutes for a suspend with no
// answer at all (dispatch://INFRA-714 R10). The daemon's own work is bounded by the daemon's own
// deadlines: a call this bound ends says what it asked for and that the daemon goes on with it,
// and never cancels the decision the daemon is making.
func (c *operatorCall) withWait(usage string) {
	c.wait = c.flags.Duration("wait", defaultWait, usage)
}

func (c *operatorCall) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.until.IsZero() {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, c.until)
}

// newOperatorCall gives cmd the three flags every operator command takes; tokenUsage is how
// --operator-token-file reads in its help.
func newOperatorCall(cmd *cobra.Command, tokenUsage string, stdout, stderr io.Writer) *operatorCall {
	flags := cmd.Flags()
	return &operatorCall{
		cmd:        cmd,
		flags:      flags,
		tokenFile:  flags.String("operator-token-file", "", tokenUsage),
		configPath: flags.String("config", "", "path to legion.yaml (default "+defaultConfigPath+")"),
		port:       flags.Int("port", 0, "port to reach, overriding the configured one"),
		stdout:     stdout,
		stderr:     stderr,
	}
}

// name is how the command's lines name it: `legion claims spawn`.
func (c *operatorCall) name() string { return c.cmd.CommandPath() }

// check refuses any required flag left out or empty, by name — a usage error, before anything is
// read or sent; the command's Args refuse a word that is not a flag. A false ok carries the exit
// code. A command that takes a --wait starts its bound here, before its first request, so the
// bound covers the whole call (bound).
func (c *operatorCall) check(required ...string) (code int, ok bool) {
	for _, name := range required {
		if c.flags.Lookup(name).Value.String() == "" {
			return refuse(c.cmd, "--%s is required", name), false
		}
	}
	if c.wait != nil && *c.wait > 0 {
		c.waited = *c.wait
		if !c.flags.Changed("wait") {
			c.waited = programbound.Of(&defaultWait)
		}
		c.until = time.Now().Add(c.waited)
	}
	return 0, true
}

// connect reads the bearer --operator-token-file names, when the command was given one, by
// config.ReadPrivateSecretPointer's rules — a file that cannot be read, holds nothing, or that its
// group or others can read is refused, never naming its contents, and naming its path only once it
// was opened — and finds the daemon the way `legion state` does (daemonAddress), keeping the
// operator_token_file of the legion.yaml that named it (operator.configuredTokenFile).
func (c *operatorCall) connect() (operator, bool) {
	var bearer string
	if *c.tokenFile != "" {
		read, err := config.ReadPrivateSecretPointer("--operator-token-file", *c.tokenFile)
		if err != nil {
			printRefusal(c.stderr, c.name(), err)
			return operator{}, false
		}
		bearer = read
	}
	// The loader's refusal, through the URL rule as every command's (printRefusal).
	address, cfg, err := daemonAddress(*c.configPath, *c.port)
	if err != nil {
		printRefusal(c.stderr, c.name(), err)
		return operator{}, false
	}
	op := operator{base: address, bearer: bearer}
	if cfg != nil {
		op.configuredTokenFile = cfg.OperatorTokenFile
	}
	return op, true
}

// send makes one request of the daemon and reports its answer: a 2xx is handed to print, and
// anything else is the daemon's refusal, printed with its status, its code when it carries one,
// and its sentence (refusal), and the command fails.
func (c *operatorCall) send(ctx context.Context, op operator, method, path string, body any, print func(io.Writer, []byte) error) int {
	_, answer, ok := c.request(ctx, op, method, path, body)
	if !ok {
		return 1
	}
	return c.printAnswer(op, path, answer, print)
}

// request makes one request of the daemon and answers its 2xx status and body. A request that got
// no answer, or an answer outside 2xx — the daemon's refusal, with its status, its code when it
// carries one, and its sentence (refusal) — is reported and answers false.
//
// It runs under the command's --wait, which bounds the whole call rather than this one request
// (bound). What it asks for may wait on the runtime — a suspend or stop waits out the worker's
// stop grace, a resume that and a launch — so a bound that runs out is reported as what it is: the
// command refuses with a reason, and the daemon goes on with what it began under its own
// deadlines, which this bound never cancels.
func (c *operatorCall) request(ctx context.Context, op operator, method, path string, body any) (int, []byte, bool) {
	status, answer, cut, ok := c.requestCut(ctx, op, method, path, body)
	if cut {
		fmt.Fprintf(c.stderr, "%s: %s %s was not answered within the --wait bound of %s; the daemon goes on with it under its own deadlines. Read `legion claims list` to see where the claim stood, and ask again\n",
			c.name(), method, redact.URL(op.base+path), c.waited)
	}
	return status, answer, ok
}

// requestCut is request for a command that bounds its call otherwise and says itself what goes
// on in the daemon when that bound ends a request (`legion project release`): cut is true for
// such a request, which it reports nothing of, and answers false with it. Every other failure — no
// answer for another reason, an answer outside 2xx — is reported as request reports it.
func (c *operatorCall) requestCut(ctx context.Context, op operator, method, path string, body any) (status int, answer []byte, cut, ok bool) {
	bounded, cancel := c.bound(ctx)
	defer cancel()
	status, answer, err := op.do(bounded, method, path, body)
	if err != nil {
		if bounded.Err() != nil && ctx.Err() == nil {
			return 0, nil, true, false
		}
		fmt.Fprintf(c.stderr, "%s: %v\n", c.name(), err)
		return 0, nil, false, false
	}
	if status/100 != 2 {
		fmt.Fprintf(c.stderr, "%s: %s\n", c.name(), refusal(status, answer))
		return 0, nil, false, false
	}
	return status, answer, false, true
}

// printAnswer hands a 2xx answer path served to print; one it cannot read fails the command.
func (c *operatorCall) printAnswer(op operator, path string, answer []byte, print func(io.Writer, []byte) error) int {
	if err := print(c.stdout, answer); err != nil {
		fmt.Fprintf(c.stderr, "%s: read the answer %s served: %v\n", c.name(), redact.URL(op.base+path), err)
		return 1
	}
	return 0
}

// operator is a daemon's API root, and the operator bearer that opens its operator routes — ""
// for a request that authenticates otherwise (a grant in its body).
type operator struct {
	base   string
	bearer string
	// onSuccess reads response metadata only after a complete 2xx answer. Commands that need no
	// headers leave it nil, so their output and refusal handling stay unchanged.
	onSuccess func(http.Header)
	// configuredTokenFile is the operator_token_file of the legion.yaml the command read base from
	// (stateAddress): "" when it read none (a pane, or --port alone) or that file names none.
	configuredTokenFile string
}

// do is one request to the daemon: body as JSON when it is not nil, the bearer as its
// Authorization when op carries one. It answers the status and the body the daemon served; only a
// request that got no answer is an error, which names the route and its error through
// redact.RequestError: op.base is LEGION_DAEMON_URL's when it is set, user name and password and
// all, and Go's *url.Error quotes the URL with only the password masked.
func (op operator) do(ctx context.Context, method, path string, body any) (int, []byte, error) {
	var reader io.Reader
	if body != nil {
		encoded, err := json.Marshal(body)
		if err != nil {
			return 0, nil, fmt.Errorf("encode the request: %w", err)
		}
		reader = bytes.NewReader(encoded)
	}
	route := op.base + path
	request, err := http.NewRequestWithContext(ctx, method, route, reader)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %w", method, redact.RequestError(daemonServer, route, err))
	}
	if op.bearer != "" {
		request.Header.Set("Authorization", "Bearer "+op.bearer)
	}
	if body != nil {
		request.Header.Set("Content-Type", "application/json")
	}
	response, err := daemonClient().Do(request)
	if err != nil {
		return 0, nil, fmt.Errorf("%s %w", method, redact.RequestError(daemonServer, route, err))
	}
	defer response.Body.Close()
	answer, err := io.ReadAll(response.Body)
	if err != nil {
		return 0, nil, fmt.Errorf("read the answer to %s %w", method, redact.RequestError(daemonServer, route, err))
	}
	if response.StatusCode/100 == 2 && op.onSuccess != nil {
		op.onSuccess(response.Header)
	}
	return response.StatusCode, answer, nil
}

// daemonServer is how a request's refusal names the daemon when its address does not parse
// (redact.RequestError).
const daemonServer = "the daemon"

// daemonClient is the client of every read and request of a daemon's API (get, operator.do):
// http.DefaultClient's, with no bound of its own and redirects followed as Go follows them, over
// http.DefaultTransport with a record of each TLS handshake timeout it meets, which hands the call
// the transport's own error, since LEGION_DAEMON_URL can name an https daemon. The record writes
// its line to stderr as legion, its curl started through procgroup.NoReaper: `legion` reaps no
// child it did not start. The client is made at its first use, so the record takes the seams this
// package's tests set (tlsTimeoutCurl, tlsTimeoutStampDir, tlsTimeoutBound), which are set once
// the package's variables are made.
var daemonClient = sync.OnceValue(func() *http.Client {
	return &http.Client{Transport: tlstimeout.Transport(http.DefaultTransport, &tlstimeout.Recorder{
		Client: "legion", Stderr: os.Stderr, Start: procgroup.NoReaper,
		Curl: tlsTimeoutCurl, StampDir: tlsTimeoutStampDir, Bound: tlsTimeoutBound,
	})}
})

// daemonAddress is the API root of the daemon a command reaches, and the legion.yaml it read to
// find it (nil when it read none): the one LEGION_DAEMON_URL names — the daemon names it on every
// pane, and a pane has no legion.yaml — unless --config or --port says otherwise, and otherwise the
// configured bind and port (stateAddress).
func daemonAddress(configPath string, port int) (string, *config.Config, error) {
	if _, pane := os.LookupEnv("LEGION_DAEMON_URL"); pane && configPath == "" && port == 0 {
		return daemonURL(), nil, nil
	}
	address, cfg, err := stateAddress(configPath, port)
	if err != nil {
		return "", nil, err
	}
	if cfg != nil && cfg.APITLSRequested() {
		if port == 0 {
			return cfg.DaemonURL, cfg, nil
		}
		u, err := url.Parse(cfg.DaemonURL)
		if err != nil {
			return "", nil, err
		}
		u.Host = net.JoinHostPort(u.Hostname(), strconv.Itoa(port))
		return u.String(), cfg, nil
	}
	return "http://" + address, cfg, nil
}

// daemonURL is the API root LEGION_DAEMON_URL names, without a trailing slash, or loopback on
// LEGION_DAEMON_PORT (13370 when unset) while it names none.
func daemonURL() string {
	if endpoint := strings.TrimRight(os.Getenv("LEGION_DAEMON_URL"), "/"); endpoint != "" {
		return endpoint
	}
	port := os.Getenv("LEGION_DAEMON_PORT")
	if port == "" {
		port = "13370"
	}
	return "http://127.0.0.1:" + port
}

// refusal is an answer outside 2xx as the operator reads it: the status; the code beside it, in
// parentheses, when the body carries one, as a coded refusal does (api.Failure, `{"code",
// "error"}`); and the sentence the body's `error` carries — or the body itself when it carries
// none, so nothing the daemon said is lost. `the daemon answered 409 Conflict (ISSUE_CHANGED): …`
// is a coded refusal, and a script that retries one reads the code there. A sentence-only refusal
// (claim.Refusal, the `{"error"}` of the claim and operator routes) and a body that is not JSON
// name no code, so they print the status and the sentence or the body alone.
func refusal(status int, body []byte) string {
	var refused api.Failure
	if err := json.Unmarshal(body, &refused); err != nil {
		refused = api.Failure{}
	}
	if refused.Error == "" {
		refused.Error = strings.TrimSpace(string(body))
	}
	answered := fmt.Sprintf("the daemon answered %d %s", status, http.StatusText(status))
	if refused.Code != "" {
		answered += " (" + refused.Code + ")"
	}
	if refused.Error == "" {
		return answered
	}
	return answered + ": " + refused.Error
}
