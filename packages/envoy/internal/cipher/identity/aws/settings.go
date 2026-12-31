package aws

import (
	"context"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/awsoidc"
	"github.com/sjawhar/envoy/internal/cipher/exchange"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/podperson"
	"github.com/sjawhar/envoy/internal/cipher/policy"
	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/oidc"
)

// BROKER_AWS_OIDC_ISSUER: the exact HTTPS issuer URL in the account's AWS STS role tokens.
// Set it with BROKER_AWS_OIDC_AUDIENCE. Audience and role bindings select which of the account's
// tokens each broker service accepts.

// BROKER_AWS_OIDC_AUDIENCE: the audience that Regional AWS STS must put in tokens for
// broker HTTP requests and machine token exchanges. Set it with BROKER_AWS_OIDC_ISSUER
// and list an IAM role in BROKER_API_ACCOUNTS, BROKER_AWS_MACHINE_ROLES or BROKER_NATS_SERVICES.

// BROKER_NATS_AWS_AUDIENCE: the audience that Regional AWS STS must put in tokens for
// NATS login. Set it with BROKER_AWS_OIDC_ISSUER and BROKER_AWS_OIDC_AUDIENCE when
// BROKER_NATS_SERVICES lists an IAM role.

// BROKER_AWS_MACHINE_ROLES: whitespace-separated <service>=<IAM role ARN> entries
// that admit those roles to machine token exchange. Give each role once, with its full path
// and original casing. Set it with BROKER_AWS_OIDC_ISSUER and BROKER_AWS_OIDC_AUDIENCE.

const (
	Kind identity.Kind = "aws"

	IssuerVariable       = "BROKER_AWS_OIDC_ISSUER"
	AudienceVariable     = "BROKER_AWS_OIDC_AUDIENCE"
	NATSAudienceVariable = "BROKER_NATS_AWS_AUDIENCE"
	MachineRolesVariable = "BROKER_AWS_MACHINE_ROLES"
	AccountForm          = "<IAM role ARN>"
)

var (
	_ identity.ProviderConfig     = Config{}
	_ identity.SharingConfig      = Config{}
	_ identity.ArmedConfig        = Config{}
	_ identity.ServingConfig      = Config{}
	_ identity.CheckingConfig     = Config{}
	_ identity.MentioningConfig   = Config{}
	_ identity.IssuerNamingConfig = Config{}
	_ identity.ServicingConfig    = Config{}
	_ identity.NATSAudienceConfig = Config{}
)

type ServiceBindings struct {
	byRole map[string]string
}

func (b ServiceBindings) Services() []string {
	return slices.Compact(slices.Sorted(maps.Values(b.byRole)))
}

func ParseServiceBindings(getenv func(string) string) (ServiceBindings, error) {
	bindings := ServiceBindings{byRole: map[string]string{}}
	for _, entry := range strings.Fields(getenv(MachineRolesVariable)) {
		service, role, ok := strings.Cut(entry, "=")
		if !ok || !record.ValidService(service) || service == policy.OwnerShared || service == podperson.LoginService || !awsoidc.ValidRoleARN(role) {
			return ServiceBindings{}, fmt.Errorf("%s must list a service and its complete IAM role ARN as <service>=<IAM role ARN>, got %q", MachineRolesVariable, entry)
		}
		if _, exists := bindings.byRole[role]; exists {
			return ServiceBindings{}, fmt.Errorf("%s lists the role %q twice", MachineRolesVariable, role)
		}
		bindings.byRole[role] = service
	}
	return bindings, nil
}

type Config struct {
	Issuer, Audience, NATSAudience string
	ServiceBindings
	namedAsCaller   bool
	namedForNATS    bool
	allowUnusedOIDC bool
	arm             oidc.WaitArm
}

func LoadConfig(getenv func(string) string) (Config, error) {
	bindings, err := ParseServiceBindings(getenv)
	if err != nil {
		return Config{}, err
	}
	return LoadConfigWithBindings(getenv, bindings)
}

func LoadConfigWithBindings(getenv func(string) string, bindings ServiceBindings) (Config, error) {
	issuer, audience, err := oidc.PairFromEnv(getenv, IssuerVariable, AudienceVariable)
	if err != nil {
		return Config{}, err
	}
	if issuer != "" {
		if err := awsoidc.IssuerRefusal(IssuerVariable, issuer); err != nil {
			return Config{}, err
		}
	}
	natsAudience := strings.TrimSpace(getenv(NATSAudienceVariable))
	if issuer == "" && len(bindings.byRole) != 0 {
		return Config{}, fmt.Errorf("%s requires %s and %s", MachineRolesVariable, IssuerVariable, AudienceVariable)
	}
	if issuer == "" && natsAudience != "" {
		return Config{}, fmt.Errorf("%s requires %s and %s", NATSAudienceVariable, IssuerVariable, AudienceVariable)
	}
	return Config{Issuer: issuer, Audience: audience, NATSAudience: natsAudience, ServiceBindings: bindings}, nil
}

func ParseAccount(setting, text, account string) (identity.Account, bool, error) {
	if !strings.HasPrefix(account, "arn:") {
		return identity.Account{}, false, nil
	}
	if !awsoidc.ValidRoleARN(account) {
		return identity.Account{}, true, fmt.Errorf("%s requires a complete IAM role ARN, got %q", setting, text)
	}
	return identity.Account{Kind: Kind, Address: account}, true, nil
}

func (c Config) EntryIssuers(setting, text, names string) ([]string, error) {
	if names != "" {
		return nil, fmt.Errorf("%s takes the AWS issuer from %s for a role entry, got %q", setting, IssuerVariable, text)
	}
	return nil, nil
}

func (c Config) Serves(use identity.Use, site identity.Site) error {
	if c.Issuer == "" {
		return fmt.Errorf("%s lists an IAM role, which requires %s and %s", site.Setting, IssuerVariable, AudienceVariable)
	}
	if use == identity.UseNATS && c.NATSAudience == "" {
		return fmt.Errorf("%s lists an IAM role for NATS, which requires %s", site.Setting, NATSAudienceVariable)
	}
	return nil
}

func (c Config) WithShared(shared identity.Shared) identity.ProviderConfig {
	c.namedAsCaller = shared.Callers[Kind]
	c.namedForNATS = slices.ContainsFunc(shared.NATSServices, func(entry identity.NATSService) bool { return entry.Kind == Kind })
	c.allowUnusedOIDC = shared.AllowUnusedAWSOIDC
	return c
}

func (c Config) WithWaitArm(arm oidc.WaitArm) identity.ProviderConfig {
	c.arm = arm
	return c
}

func (c Config) Check() error {
	if c.namedForNATS {
		if err := c.Serves(identity.UseNATS, identity.Site{Setting: "BROKER_NATS_SERVICES"}); err != nil {
			return err
		}
	}
	if c.NATSAudience != "" && !c.namedForNATS {
		return fmt.Errorf("%s needs an IAM role in BROKER_NATS_SERVICES", NATSAudienceVariable)
	}
	if !c.allowUnusedOIDC && c.Audience != "" && !c.namedAsCaller && !c.namedForNATS && !c.Exchanges() {
		return fmt.Errorf("%s needs an IAM role in BROKER_API_ACCOUNTS, BROKER_NATS_SERVICES or %s", AudienceVariable, MachineRolesVariable)
	}
	return nil
}

func (c Config) NATSAudienceSet() bool { return c.NATSAudience != "" }

func (c Config) Exchanges() bool { return len(c.byRole) != 0 }

func (c Config) ExchangeFields() []any {
	if !c.Exchanges() {
		return nil
	}
	return []any{"aws_machine_roles", len(c.byRole)}
}

func (c Config) ExchangeListings() ([]exchange.Listing, error) {
	return c.listings(), nil
}

func (c Config) Mentions(account identity.Account) []identity.Mention {
	if service := c.byRole[account.Address]; account.Kind == Kind && service != "" {
		return []identity.Mention{{Variable: MachineRolesVariable, Service: service}}
	}
	return nil
}

func (c Config) MachineServices() map[string]string {
	return maps.Clone(c.byRole)
}

func (c Config) WithMachinesOf(next identity.ProviderConfig) (identity.ProviderConfig, []string) {
	other, ok := next.(Config)
	if !ok || len(other.byRole) == 0 {
		return c, nil
	}
	roles := make(map[string]string, len(c.byRole)+len(other.byRole))
	maps.Copy(roles, other.byRole)
	maps.Copy(roles, c.byRole)
	c.byRole = roles
	return c, nil
}

func (c Config) Open(ctx context.Context, _ identity.Keys) (identity.Opened, error) {
	provider := &Provider{config: c}
	options := []oidc.LazyOption{oidc.WithWaitArm(c.arm)}
	opened := identity.Opened{Provider: provider, Callers: map[identity.Use]identity.CallerVerifier{}}
	if c.Exchanges() {
		provider.keys = &exchangeKeys{issuer: c.Issuer, set: oidc.NewIssuerSet([]oidc.NamedIssuer{{URL: c.Issuer}}, oidc.DefaultKeysFailureSpacing, options...)}
		opened.Settings = map[string]string{"aws_exchange_issuer": c.Issuer, "aws_exchange_audience": c.Audience}
	}
	for _, entry := range []struct {
		use      identity.Use
		enabled  bool
		audience string
		setting  string
	}{
		{identity.UseAPI, c.namedAsCaller, c.Audience, "BROKER_API_ACCOUNTS"},
		{identity.UseNATS, c.namedForNATS, c.NATSAudience, "BROKER_NATS_SERVICES"},
	} {
		if !entry.enabled {
			continue
		}
		if err := c.Serves(entry.use, identity.Site{Setting: entry.setting}); err != nil {
			return identity.Opened{}, err
		}
		verifier, err := awsoidc.NewVerifier(c.Issuer, entry.audience, options...)
		if err != nil {
			return identity.Opened{}, err
		}
		opened.Callers[entry.use] = callerVerifier{issuer: c.Issuer, verifier: verifier}
		go verifier.Run(ctx)
	}
	return opened, nil
}
