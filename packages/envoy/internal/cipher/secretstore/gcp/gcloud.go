package gcp

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"slices"
	"strings"
	"time"

	"golang.org/x/oauth2"

	"github.com/cybermonklabs/legion/packages/envoy/clock"
	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
)

const gcloudTokenLife = 5 * time.Minute

type gcloudCommand struct {
	path             string
	run              secretstore.RunChild
	deadline         secretstore.CallDeadline
	settingsDeadline time.Duration
	clock            clock.Clock
}

func findGcloud(o Options, run secretstore.RunChild, deadline secretstore.CallDeadline) (gcloudCommand, error) {
	path, err := o.FindGcloud()
	if err != nil {
		return gcloudCommand{}, err
	}
	return gcloudCommand{path: path, run: run, deadline: deadline, settingsDeadline: o.GcloudSettingsDeadline, clock: o.Clock}, nil
}

func lookPathGcloud() (string, error) {
	path, err := exec.LookPath("gcloud")
	if err != nil {
		return "", errors.New("no gcloud is on PATH: install the Google Cloud CLI, then sign in once with `gcloud auth login`")
	}
	return path, nil
}

func gcloudLogins(ctx context.Context, gcloud gcloudCommand) (accounts []string, active string, err error) {
	ctx, cancel := gcloud.deadline.Bound(ctx)
	defer cancel()
	out, err := runGcloud(ctx, gcloud, "auth", "list", "--format=json")
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, "", fmt.Errorf("`gcloud auth list` did not answer within %s", gcloud.deadline)
	}
	if err != nil {
		return nil, "", fmt.Errorf("`gcloud auth list` failed: %w", err)
	}
	var listed []struct {
		Account string `json:"account"`
		Status  string `json:"status"`
	}
	if err := json.Unmarshal(out, &listed); err != nil {
		return nil, "", fmt.Errorf("`gcloud auth list --format=json` answered something other than a list of accounts: %w", err)
	}
	for _, entry := range listed {
		accounts = append(accounts, entry.Account)
		if entry.Status == "ACTIVE" {
			active = entry.Account
		}
	}
	return accounts, active, nil
}

// gcloudSettings are the auth properties of gcloud's effective configuration that change whose
// token `gcloud auth print-access-token` prints - impersonation, an access token file and a
// credential file override - as `gcloud config list --format=json` shows them, environment
// overrides included: the second of a gcloud source's three calls. gcloud applies them itself, so
// they only name whom the token acts as (principal). The account a chosen configuration names is
// read from the configuration itself (gcloudConfigurationAccount), never from here, where gcloud
// on a Compute Engine VM fills a missing one in with the machine's.
type gcloudSettings struct {
	Auth struct {
		ImpersonateServiceAccount string `json:"impersonate_service_account"`
		AccessTokenFile           string `json:"access_token_file"`
		CredentialFileOverride    string `json:"credential_file_override"`
	} `json:"auth"`
}

const DefaultGcloudSettingsDeadline = 5 * time.Second

func readGcloudSettings(ctx context.Context, gcloud gcloudCommand) (gcloudSettings, error) {
	var settings gcloudSettings
	ctx, cancel := gcloud.clock.WithTimeout(ctx, gcloud.settingsDeadline)
	defer cancel()
	out, err := runGcloud(ctx, gcloud, "config", "list", "--format=json")
	if err != nil {
		return settings, fmt.Errorf("`gcloud config list` failed: %w", err)
	}
	if err := json.Unmarshal(out, &settings); err != nil {
		return settings, fmt.Errorf("`gcloud config list --format=json` answered something other than gcloud's properties: %w", err)
	}
	return settings, nil
}

func (settings gcloudSettings) principal(account string) string {
	switch {
	case settings.Auth.AccessTokenFile != "" || settings.Auth.CredentialFileOverride != "":
		return principalUnknown
	case settings.Auth.ImpersonateServiceAccount != "":
		return account + " impersonating " + settings.Auth.ImpersonateServiceAccount
	}
	return account
}

func chooseGcloudAccount(chosen string, accounts []string, active, configured string) (string, error) {
	held := "none"
	if len(accounts) > 0 {
		held = strings.Join(accounts, ", ")
	}
	if named := os.Getenv("CLOUDSDK_CORE_ACCOUNT"); named != "" {
		if !slices.Contains(accounts, named) {
			return "", fmt.Errorf("CLOUDSDK_CORE_ACCOUNT names an account gcloud holds no login for (not printed; it holds %s): sign in as that account with `gcloud auth login`, or name another login gcloud holds", held)
		}
		return named, nil
	}
	if chosen != "" {
		switch {
		case configured == "":
			return "", fmt.Errorf("it names no account, so no login is chosen (gcloud holds logins for %s): sign in to it with `gcloud auth login --configuration=%s`, or name a login gcloud holds with `gcloud config set account ACCOUNT --configuration=%s`", held, chosen, chosen)
		case !slices.Contains(accounts, configured):
			return "", fmt.Errorf("it names %s, and gcloud holds no login for it (it holds %s): sign in to it with `gcloud auth login --configuration=%s`", configured, held, chosen)
		}
		return configured, nil
	}
	switch {
	case active != "":
		return active, nil
	case len(accounts) == 1:
		return accounts[0], nil
	case len(accounts) == 0:
		return "", errors.New("gcloud holds no login: sign in once with `gcloud auth login`")
	}
	return "", fmt.Errorf("gcloud holds several logins (%s) and none is active: run the command again with CLOUDSDK_CORE_ACCOUNT set to the one to use", strings.Join(accounts, ", "))
}

type gcloudToken struct {
	ctx     context.Context
	gcloud  gcloudCommand
	account string
}

func gcloudTokenArgs(account string) []string {
	return []string{"auth", "print-access-token", "--format=value[private](token)", account}
}

func (s gcloudToken) Token() (*oauth2.Token, error) {
	started := time.Now()
	ctx, cancel := s.gcloud.deadline.Bound(s.ctx)
	defer cancel()
	out, err := runGcloud(ctx, s.gcloud, gcloudTokenArgs(s.account)...)
	if err != nil && errors.Is(ctx.Err(), context.DeadlineExceeded) {
		return nil, fmt.Errorf("`gcloud auth print-access-token` did not answer within %s for %s", s.gcloud.deadline, s.account)
	}
	if err != nil {
		return nil, fmt.Errorf("`gcloud auth print-access-token` failed for %s: %w", s.account, err)
	}
	token := strings.TrimSpace(string(out))
	if token == "" || strings.ContainsAny(token, " \t\r\n") {
		return nil, fmt.Errorf("`gcloud auth print-access-token` answered something other than one access token for %s", s.account)
	}
	return &oauth2.Token{AccessToken: token, TokenType: "Bearer", Expiry: started.Add(gcloudTokenLife)}, nil
}

func gcloudEnv() []string {
	dropped := []string{"CLOUDSDK_AUTH_ACCESS_TOKEN"}
	env := slices.DeleteFunc(os.Environ(), func(variable string) bool {
		name, _, _ := strings.Cut(variable, "=")
		return slices.Contains(dropped, name)
	})
	return append(env, "CLOUDSDK_CORE_DISABLE_PROMPTS=1", "CLOUDSDK_CORE_DISABLE_FILE_LOGGING=1", "CLOUDSDK_CORE_LOG_HTTP=false")
}

func runGcloud(ctx context.Context, gcloud gcloudCommand, args ...string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, gcloud.path, args...)
	cmd.Env = gcloudEnv()
	var stdout bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, io.Discard
	if err := gcloud.run(cmd); err != nil {
		return nil, fmt.Errorf("%w: run the same gcloud command yourself to see its message", err)
	}
	return stdout.Bytes(), nil
}

type gcloudLoginList struct {
	accounts []string
	active   string
}
