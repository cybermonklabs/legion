package main

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/ciphercontrol"
	"github.com/cybermonklabs/legion/packages/envoy/cipherwire"
)

const exitUsageError = 2

func main() {
	os.Exit(run(os.Args[1:], os.Stdout, os.Stderr))
}

func run(args []string, stdout, stderr io.Writer) int {
	if len(args) == 0 {
		fmt.Fprint(stderr, usage())
		return exitUsageError
	}
	switch args[0] {
	case "-h", "--help", "help":
		fmt.Fprint(stdout, usage())
		return 0
	case "machine-approve":
		return cmdMachineApprove(args[1:], stdout, stderr)
	default:
		fmt.Fprintf(stderr, "agent-secrets-devrelay: unknown subcommand %q\n\n", args[0])
		fmt.Fprint(stderr, usage())
		return exitUsageError
	}
}

func usage() string {
	return `usage:
  agent-secrets-devrelay machine-approve --code XXXX-XXXX --login <login> --broker <url> --account-token-file <file> [--deny]

A secret request is not decided here: its approver signs in to the broker and decides it on the
broker's own page, <broker>/approve/<record>, the approve_url agent-secrets prints.

Environment defaults: AGENT_SECRETS_URL, AGENT_SECRETS_ACCOUNT_TOKEN_FILE, AGENT_SECRETS_APPROVER.
`
}

func exitUsage(err error) int {
	if errors.Is(err, flag.ErrHelp) {
		return 0
	}
	return exitUsageError
}

type commonFlags struct {
	broker    cipheraddr.Address
	tokenFile string
	login     string
}

func registerCommonFlags(fs *flag.FlagSet) *commonFlags {
	c := &commonFlags{}
	fs.Func("broker", "broker base `URL` (default $AGENT_SECRETS_URL)", func(raw string) error {
		c.broker = cipheraddr.New(raw)
		return nil
	})
	fs.StringVar(&c.tokenFile, "account-token-file", os.Getenv("AGENT_SECRETS_ACCOUNT_TOKEN_FILE"),
		"file holding the token of a ServiceAccount the broker lists in BROKER_API_ACCOUNTS (default $AGENT_SECRETS_ACCOUNT_TOKEN_FILE)")
	fs.StringVar(&c.login, "login", os.Getenv("AGENT_SECRETS_APPROVER"), "the deciding human's login (default $AGENT_SECRETS_APPROVER)")
	return c
}

func (c *commonFlags) validate() error {
	if c.broker.Empty() {
		c.broker = cipheraddr.New(os.Getenv("AGENT_SECRETS_URL"))
	}
	if c.broker.Empty() {
		return errors.New("--broker (or AGENT_SECRETS_URL) is required")
	}
	if err := c.broker.RefuseProxiedLocalhost("--broker (or AGENT_SECRETS_URL)"); err != nil {
		return err
	}
	if c.tokenFile == "" {
		return errors.New("--account-token-file (or AGENT_SECRETS_ACCOUNT_TOKEN_FILE) is required")
	}
	if c.login == "" {
		return errors.New("--login (or AGENT_SECRETS_APPROVER) is required")
	}
	return nil
}

func (c *commonFlags) client() (*ciphercontrol.Approver, error) {
	data, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return nil, fmt.Errorf("read the account token: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return nil, fmt.Errorf("the account token file %s is empty", c.tokenFile)
	}
	return ciphercontrol.NewApprover(c.broker.Raw(), func() (string, error) { return token, nil },
		&http.Client{Timeout: 30 * time.Second}), nil
}

// failure says why a call failed and prints no credential of the broker's address, which the
// broker's own words can repeat.
func (c *commonFlags) failure(err error) error {
	refused, ok := errors.AsType[*ciphercontrol.RefusedError](err)
	if !ok {
		return c.broker.Error(err)
	}
	// A proxy's refusal can have words and no code, and Refusal is then empty.
	var said struct{ Code, Error string }
	_ = json.Unmarshal(refused.Body, &said)
	return fmt.Errorf("%s (HTTP %d)", c.broker.Words(said.Code+": "+said.Error), refused.Status)
}

func writeVerbatim(w io.Writer, raw []byte) {
	w.Write(raw)
	fmt.Fprintln(w)
}

func cmdMachineApprove(args []string, stdout, stderr io.Writer) int {
	fs := flag.NewFlagSet("agent-secrets-devrelay machine-approve", flag.ContinueOnError)
	fs.SetOutput(stderr)
	code := fs.String("code", "", "the machine login's confirmation code, XXXX-XXXX (required)")
	deny := fs.Bool("deny", false, "deny the machine login instead of approving it")
	c := registerCommonFlags(fs)
	if err := fs.Parse(args); err != nil {
		return exitUsage(err)
	}
	if *code == "" {
		fmt.Fprintln(stderr, "agent-secrets-devrelay machine-approve: --code is required")
		return 1
	}
	if err := c.validate(); err != nil {
		fmt.Fprintf(stderr, "agent-secrets-devrelay machine-approve: %v\n", err)
		return 1
	}
	client, err := c.client()
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets-devrelay machine-approve: %v\n", err)
		return 1
	}
	ctx := context.Background()
	found, err := client.MachineLookup(ctx, cipherwire.MachineLookupRequest{Code: *code}, false)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets-devrelay machine-approve: lookup: %v\n", c.failure(err))
		return 1
	}
	login, err := found.Read()
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets-devrelay machine-approve: decode lookup: %v\n", err)
		return 1
	}
	if login.State != "pending" {
		fmt.Fprintf(stderr, "agent-secrets-devrelay machine-approve: code %s names a machine login that is %s, not pending\n", *code, login.State)
		return 1
	}
	decided, err := decide(ctx, client, login.RecordID, cipherwire.DecideRequest{Approver: c.login, Code: code}, *deny)
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets-devrelay machine-approve: %v\n", c.failure(err))
		return 1
	}
	writeVerbatim(stdout, decided)
	return 0
}

func decide(ctx context.Context, client *ciphercontrol.Approver, recordID string, decision cipherwire.DecideRequest, deny bool) ([]byte, error) {
	if deny {
		denied, err := client.Deny(ctx, recordID, decision, false)
		return denied.Body, err
	}
	approved, err := client.Approve(ctx, recordID, decision, false)
	return approved.Body, err
}
