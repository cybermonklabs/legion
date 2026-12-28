package onepassword

import (
	"context"
	"errors"
	"fmt"
	"os"
	"strings"
	"time"
	"unicode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/cipher/secretstore"
	"github.com/cybermonklabs/legion/packages/envoy/internal/ratelimit"
	"github.com/cybermonklabs/legion/packages/envoy/internal/redact"
)

var RereadBudget = ratelimit.Limit{Every: 10 * time.Second, Burst: 4}

type Backend struct{}

func (Backend) Name() string { return Name }
func (Backend) ID() string   { return "onepassword" }

func (Backend) ServiceSDKs() []string {
	return []string{"github.com/1password/onepassword-sdk-go"}
}

func (Backend) Development() bool             { return false }
func (Backend) RereadBudget() ratelimit.Limit { return RereadBudget }

func (Backend) Variables() []string     { return []string{vaultVariable} }
func (Backend) OpenVariables() []string { return []string{tokenFileVariable, dailyRequestsVariable} }

func (Backend) OpenStore(ctx context.Context, cfg secretstore.Config, env secretstore.OpenEnv) (secretstore.Opened, error) {
	c := cfg.(config)
	raw, err := os.ReadFile(c.tokenFile)
	if err != nil {
		return secretstore.Opened{}, fmt.Errorf("read the file %s names: %w", tokenFileVariable, redact.File(err))
	}
	token := strings.TrimSpace(string(raw))
	if token == "" {
		return secretstore.Opened{}, fmt.Errorf("the file %s names holds no token", tokenFileVariable)
	}
	if strings.ContainsFunc(token, unicode.IsSpace) {
		return secretstore.Opened{}, fmt.Errorf("the file %s names holds white space inside its token, which a service account token never does; it is not printed", tokenFileVariable)
	}
	if env.Database == nil {
		return secretstore.Opened{}, errors.New("the 1Password store counts its requests in the broker's database, and the broker gave it none")
	}
	client, err := NewSDKClient(ctx, token, c.vault)
	if err != nil {
		return secretstore.Opened{}, failure("sign in to 1Password with the token "+tokenFileVariable+" names", err)
	}
	budget := NewBudget(env.Database, c.dailyRequests, env.Now, env.Log)
	return secretstore.Opened{Store: New(client, c.vault, budget, env.Now), Credentials: "service account token file"}, nil
}

const settingsVault = "onepassword_vault"

func (Backend) Kind() string { return "1Password" }

func (Backend) Place(s secretstore.Settings) string {
	if vault := s.Fields[settingsVault]; vault != "" {
		return "vault " + s.Words(vault)
	}
	return ""
}

func (Backend) OpenWriter(ctx context.Context, s secretstore.Settings, opts secretstore.WriterOptions) (secretstore.Writer, error) {
	vault := s.Fields[settingsVault]
	if !vaultPattern.MatchString(vault) {
		return nil, fmt.Errorf("the broker's settings name no 1Password vault id in %s (got %s), so there is no vault to write", settingsVault, s.Words(vault))
	}
	if !prefixPattern.MatchString(s.Prefix) || len(s.Prefix) > maxPrefixLength {
		return nil, fmt.Errorf("the broker's secrets prefix %s is no 1Password title prefix of lowercase letters, digits and hyphens ending in -", s.Words(s.Prefix))
	}
	own, err := secretstore.OptionsFor[Options](opts)
	if err != nil {
		return nil, err
	}
	h := own.WithDefaults()
	var client Client
	var signIn secretstore.SignIn
	if token := os.Getenv(tokenVariable); token != "" && sdkSupported {
		if client, err = h.SDKClient(ctx, token, vault); err != nil {
			return nil, failure("sign in to 1Password with "+tokenVariable, err)
		}
		signIn = sdkSignIn{}
	} else {
		account, err := h.Whoami(ctx, opts.Run, opts.CallDeadline)
		if err != nil {
			return nil, err
		}
		client = h.OpClient(vault, opts.Run)
		signIn = opSignIn{account: account, opAccount: os.Getenv(accountVariable)}
	}
	return &Writer{Store: New(client, vault, Unlimited, nil), SignIn: signIn, prefix: s.Prefix, deadline: opts.CallDeadline}, nil
}

func (Backend) HelpRows() []secretstore.HelpRow {
	return []secretstore.HelpRow{
		{Variable: tokenVariable, Lines: []string{
			"a 1Password service account token the secret forms sign in with",
			"against a broker on a 1Password vault; without it they run op, which",
			"signs in as op does",
		}},
		{Variable: accountVariable, Lines: []string{
			"the op account the secret forms use where op holds more than one",
		}},
	}
}

func (Backend) ProfileHint() (secretstore.ProfileHint, bool) {
	return secretstore.ProfileHint{Rank: 30, Clause: "on 1Password set OP_SERVICE_ACCOUNT_TOKEN, or sign in with op"}, true
}
