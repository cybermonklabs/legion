package main

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"
	"github.com/spf13/pflag"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/clicmd"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/programbound"
	"github.com/sjawhar/legion/daemon/internal/redact"
)

type operatorCall struct {
	cmd                 *cobra.Command
	flags               *pflag.FlagSet
	tokenFile           *string
	configPath          *string
	port                *int
	stdout, stderr      io.Writer
	wait                *time.Duration
	waitUnset           *time.Duration
	waited              time.Duration
	until               time.Time
	clock               callClock
	configuredTokenFile string
	stateRead           string
	words               func(string) string
}

type callClock interface {
	Now() time.Time
	After(d time.Duration) <-chan time.Time
}

var defaultWait = time.Minute

func init() {
	programbound.Register(&defaultWait)
}

func (c *operatorCall) withWait(unset *time.Duration, usage string) {
	c.waitUnset, c.wait = unset, c.flags.Duration("wait", *unset, usage)
}

func (c *operatorCall) bound(ctx context.Context) (context.Context, context.CancelFunc) {
	if c.until.IsZero() {
		return ctx, func() {}
	}
	return context.WithDeadline(ctx, c.until)
}

func newOperatorCall(cmd *cobra.Command, tokenUsage string, stdout, stderr io.Writer) *operatorCall {
	flags := cmd.Flags()
	tokenFile := new(string)
	if tokenUsage != "" {
		tokenFile = flags.String("operator-token-file", "", tokenUsage)
	}
	return &operatorCall{
		cmd:        cmd,
		flags:      flags,
		tokenFile:  tokenFile,
		configPath: flags.String("config", "", "path to legion.yaml (default "+clicmd.DefaultConfigPath+")"),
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
			return clicmd.Refuse(c.cmd, "--%s is required", name), false
		}
	}
	if c.wait != nil && *c.wait > 0 {
		c.waited = *c.wait
		if !c.flags.Changed("wait") {
			c.waited = programbound.Of(c.waitUnset)
		}
		c.until = c.clock.Now().Add(c.waited)
	}
	return 0, true
}

func (c *operatorCall) connect() (clicmd.Operator, bool) {
	var bearer string
	if *c.tokenFile != "" {
		read, err := config.ReadPrivateSecretPointer("--operator-token-file", *c.tokenFile)
		if err != nil {
			redact.PrintRefusal(c.stderr, c.name(), err)
			return clicmd.Operator{}, false
		}
		bearer = read
	}
	address, cfg, err := daemonAddress(*c.configPath, *c.port)
	if err != nil {
		redact.PrintRefusal(c.stderr, c.name(), err)
		return clicmd.Operator{}, false
	}
	if cfg != nil {
		c.configuredTokenFile = cfg.OperatorTokenFile
	}
	return clicmd.Operator{Base: address, Bearer: bearer}, true
}

func (c *operatorCall) send(ctx context.Context, op clicmd.Operator, method, path string, body any, print func(io.Writer, []byte) error) int {
	_, answer, ok := c.request(ctx, op, method, path, body)
	if !ok {
		return 1
	}
	code := c.printAnswer(op, path, answer, print)
	if code != 0 {
		c.mayBeDone(method, path)
	}
	return code
}

// mayBeDone is said of an order whose answer did not arrive, or could not be read.
func (c *operatorCall) mayBeDone(method, path string) {
	if method != http.MethodGet && path != grantsRoute {
		fmt.Fprintf(c.stderr, "%s: the daemon may have done it all the same. Read %s before you send it again\n", c.name(), c.readState())
	}
}

func (c *operatorCall) readState() string {
	return cmp.Or(c.stateRead, "`read_state` (`legion claims list`)")
}

func (c *operatorCall) request(ctx context.Context, op clicmd.Operator, method, path string, body any) (int, []byte, bool) {
	status, answer, cut, ok := c.requestCut(ctx, op, method, path, body)
	if cut {
		fmt.Fprintf(c.stderr, "%s: %s %s was not answered within the --wait bound of %s; the daemon goes on with it under its own deadlines. Read %s to see where the claim stands, and ask again\n",
			c.name(), method, redact.URL(op.Base+path), c.waited, c.readState())
	}
	return status, answer, ok
}

func (c *operatorCall) requestCut(ctx context.Context, op clicmd.Operator, method, path string, body any) (status int, answer []byte, cut, ok bool) {
	bounded, cancel := c.bound(ctx)
	defer cancel()
	status, answer, err := op.Do(bounded, method, path, body)
	if err != nil {
		if bounded.Err() != nil && ctx.Err() == nil {
			return 0, nil, true, false
		}
		fmt.Fprintf(c.stderr, "%s: %v\n", c.name(), err)
		if dial := (*net.OpError)(nil); !errors.As(err, &dial) || dial.Op != "dial" {
			c.mayBeDone(method, path)
		}
		return 0, nil, false, false
	}
	if status/100 != 2 {
		refusal := clicmd.Refusal(status, answer)
		if c.words != nil {
			refusal = c.words(refusal)
		}
		_, _ = fmt.Fprintf(c.stderr, "%s: %s\n", c.name(), terminalText(refusal))
		// The daemon's own refusal has a code. An answer without one is of something before the daemon.
		if refused := (api.Failure{}); status >= 500 && (json.Unmarshal(answer, &refused) != nil || refused.Code == "") {
			c.mayBeDone(method, path)
		}
		return status, answer, false, false
	}
	return status, answer, false, true
}

func (c *operatorCall) printAnswer(op clicmd.Operator, path string, answer []byte, print func(io.Writer, []byte) error) int {
	if err := print(c.stdout, answer); err != nil {
		_, _ = fmt.Fprintf(c.stderr, "%s: read the answer %s served: %v\n", c.name(), redact.URL(op.Base+path), err)
		return 1
	}
	return 0
}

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
