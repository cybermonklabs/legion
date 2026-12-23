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
	"github.com/sjawhar/legion/daemon/internal/clock"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/procgroup"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

type operatorCall struct {
	cmd            *cobra.Command
	flags          *pflag.FlagSet
	tokenFile      *string
	configPath     *string
	port           *int
	stdout, stderr io.Writer
	wait           *time.Duration
	waited         time.Duration
	until          time.Time
	clock          callClock
}

type callClock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

var defaultWait = time.Minute

func init() {
	programbound.Register(&defaultWait)
}

func (c *operatorCall) withWait(usage string) {
	c.wait = c.flags.Duration("wait", defaultWait, usage)
}

func (c *operatorCall) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.until.IsZero() {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, c.until)
}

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
		clock:      clock.Real(),
	}
}

func (c *operatorCall) name() string { return c.cmd.CommandPath() }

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
		c.until = c.clock.Now().Add(c.waited)
	}
	return 0, true
}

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

func (c *operatorCall) send(ctx context.Context, op operator, method, path string, body any, print func(io.Writer, []byte) error) int {
	_, answer, ok := c.request(ctx, op, method, path, body)
	if !ok {
		return 1
	}
	return c.printAnswer(op, path, answer, print)
}

func (c *operatorCall) request(ctx context.Context, op operator, method, path string, body any) (int, []byte, bool) {
	status, answer, cut, ok := c.requestCut(ctx, op, method, path, body)
	if cut {
		fmt.Fprintf(c.stderr, "%s: %s %s was not answered within the --wait bound of %s; the daemon goes on with it under its own deadlines. Read `legion claims list` to see where the claim stood, and ask again\n",
			c.name(), method, redact.URL(op.base+path), c.waited)
	}
	return status, answer, ok
}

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

func (c *operatorCall) printAnswer(op operator, path string, answer []byte, print func(io.Writer, []byte) error) int {
	if err := print(c.stdout, answer); err != nil {
		fmt.Fprintf(c.stderr, "%s: read the answer %s served: %v\n", c.name(), redact.URL(op.base+path), err)
		return 1
	}
	return 0
}

type operator struct {
	base                string
	bearer              string
	onSuccess           func(http.Header)
	configuredTokenFile string
}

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

const daemonServer = "the daemon"

var daemonClient = sync.OnceValue(func() *http.Client {
	return &http.Client{Transport: tlstimeout.Transport(http.DefaultTransport, &tlstimeout.Recorder{
		Client: "legion", Stderr: os.Stderr, Start: procgroup.NoReaper,
		Curl: tlsTimeoutCurl, StampDir: tlsTimeoutStampDir, Bound: tlsTimeoutBound,
	})}
})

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
