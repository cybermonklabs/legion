package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/packages/envoy/cipheraddr"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipherclient"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redirects"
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
	if cipherclient.ProxiedLocalhost(c.broker.Raw()) {
		return fmt.Errorf("--broker (or AGENT_SECRETS_URL) %w", cipherclient.ErrProxiedLocalhost)
	}
	if c.tokenFile == "" {
		return errors.New("--account-token-file (or AGENT_SECRETS_ACCOUNT_TOKEN_FILE) is required")
	}
	if c.login == "" {
		return errors.New("--login (or AGENT_SECRETS_APPROVER) is required")
	}
	return nil
}

func (c *commonFlags) client() (*apiClient, error) {
	data, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return nil, fmt.Errorf("read the account token: %w", err)
	}
	token := strings.TrimSpace(string(data))
	if token == "" {
		return nil, fmt.Errorf("the account token file %s is empty", c.tokenFile)
	}
	return &apiClient{base: c.broker, http: redirects.Refused(&http.Client{Timeout: 30 * time.Second}), token: token}, nil
}

type apiClient struct {
	base  cipheraddr.Address
	token string
	http  *http.Client
}

type apiError struct {
	Status int
	Answer string
}

func (e *apiError) Error() string {
	return fmt.Sprintf("%s (HTTP %d)", e.Answer, e.Status)
}

func (c *apiClient) do(ctx context.Context, method, path string, body any) ([]byte, error) {
	var reader io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		reader = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.base.Raw()+path, reader)
	if err != nil {
		return nil, c.base.Error(err)
	}
	req.Header.Set("Authorization", "Bearer "+c.token)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return nil, c.base.Error(err)
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, c.base.Error(err)
	}
	if resp.StatusCode/100 != 2 {
		var envelope struct {
			Code  string `json:"code"`
			Error string `json:"error"`
		}
		_ = json.Unmarshal(raw, &envelope)
		return nil, &apiError{Status: resp.StatusCode, Answer: c.base.Words(envelope.Code + ": " + envelope.Error)}
	}
	return raw, nil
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
	lookupRaw, err := client.do(ctx, http.MethodPost, "/v1/machine-logins/lookup", map[string]any{"code": *code})
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets-devrelay machine-approve: lookup: %v\n", err)
		return 1
	}
	var rec struct {
		RecordID string `json:"record_id"`
		State    string `json:"state"`
	}
	if err := json.Unmarshal(lookupRaw, &rec); err != nil {
		fmt.Fprintf(stderr, "agent-secrets-devrelay machine-approve: decode lookup: %v\n", err)
		return 1
	}
	if rec.State != "pending" {
		fmt.Fprintf(stderr, "agent-secrets-devrelay machine-approve: code %s names a machine login that is %s, not pending\n", *code, rec.State)
		return 1
	}
	action := "approve"
	if *deny {
		action = "deny"
	}
	decideRaw, err := client.do(ctx, http.MethodPost, "/v1/credential-requests/"+url.PathEscape(rec.RecordID)+"/"+action,
		map[string]any{"approver": c.login, "code": *code})
	if err != nil {
		fmt.Fprintf(stderr, "agent-secrets-devrelay machine-approve: %v\n", err)
		return 1
	}
	writeVerbatim(stdout, decideRaw)
	return 0
}
