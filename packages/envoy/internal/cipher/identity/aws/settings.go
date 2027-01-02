package aws

import (
	"context"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/redact"
)

// BROKER_AWS_OIDC_ISSUER: the exact HTTPS issuer URL in the account's AWS STS role tokens.
// Set it with BROKER_AWS_OIDC_AUDIENCE, with BROKER_NATS_AWS_AUDIENCE or with both. Audience and
// role bindings select which of the account's tokens each broker service accepts.

// BROKER_AWS_OIDC_AUDIENCE: the audience that Regional AWS STS must put in tokens for
// broker HTTP requests and machine token exchanges. Set it with BROKER_AWS_OIDC_ISSUER
// and list an IAM role in BROKER_API_ACCOUNTS, BROKER_AWS_MACHINE_ROLES or BROKER_NATS_SERVICES.

// BROKER_NATS_AWS_AUDIENCE: the audience that Regional AWS STS must put in tokens for
// NATS login. Set it with BROKER_AWS_OIDC_ISSUER when BROKER_NATS_SERVICES lists an IAM role. A
// broker with these two alone takes a role at the hub and refuses one in every other setting.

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
	_ identity.LoggingConfig      = Config{}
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
	natsEntry       string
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
	issuer := strings.TrimSpace(getenv(IssuerVariable))
	audience := strings.TrimSpace(getenv(AudienceVariable))
	natsAudience := strings.TrimSpace(getenv(NATSAudienceVariable))
	switch {
	case len(bindings.byRole) != 0 && (issuer == "" || audience == ""):
		return Config{}, fmt.Errorf("%s requires %s and %s", MachineRolesVariable, IssuerVariable, AudienceVariable)
	case issuer == "" && audience != "":
		return Config{}, fmt.Errorf("%s is required when %s is set", IssuerVariable, AudienceVariable)
	case issuer == "" && natsAudience != "":
		return Config{}, fmt.Errorf("%s is required when %s is set", IssuerVariable, NATSAudienceVariable)
	case issuer != "" && audience == "" && natsAudience == "":
		return Config{}, fmt.Errorf("%s or %s is required when %s is set", AudienceVariable, NATSAudienceVariable, IssuerVariable)
	}
	if issuer != "" {
		if err := awsoidc.IssuerRefusal(IssuerVariable, issuer); err != nil {
			return Config{}, err
		}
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
	audience, variable := c.Audience, AudienceVariable
	if use == identity.UseNATS {
		audience, variable = c.NATSAudience, NATSAudienceVariable
	}
	if c.Issuer != "" && audience != "" {
		return nil
	}
	role := "an IAM role"
	switch {
	case site.Edge:
		role = fmt.Sprintf("%q, an edge listener with an IAM role, which also calls the broker's API", site.Entry)
	case site.Entry != "":
		role = fmt.Sprintf("%q, an IAM role", site.Entry)
	}
	return fmt.Errorf("%s lists %s, and needs %s and %s", site.Setting, role, IssuerVariable, variable)
}

func (c Config) WithShared(shared identity.Shared) identity.ProviderConfig {
	c.namedAsCaller = shared.Callers[Kind]
	if i := slices.IndexFunc(shared.NATSServices, func(entry identity.NATSService) bool { return entry.Kind == Kind }); i >= 0 {
		c.namedForNATS, c.natsEntry = true, shared.NATSServices[i].Name
	}
	c.allowUnusedOIDC = shared.AllowUnusedAWSOIDC
	return c
}

func (c Config) WithWaitArm(arm oidc.WaitArm) identity.ProviderConfig {
	c.arm = arm
	return c
}

func (c Config) Check() error {
	if c.namedForNATS {
		if err := c.Serves(identity.UseNATS, identity.Site{Setting: "BROKER_NATS_SERVICES", Entry: c.natsEntry}); err != nil {
			return err
		}
	}
	if !c.allowUnusedOIDC && c.Audience != "" && !c.namedAsCaller && !c.namedForNATS && !c.Exchanges() {
		return fmt.Errorf("%s needs an IAM role in BROKER_API_ACCOUNTS, BROKER_NATS_SERVICES or %s", AudienceVariable, MachineRolesVariable)
	}
	return nil
}

func (c Config) NATSAudienceSet() bool { return c.NATSAudience != "" }

// LogSettings logs the issuer and the audience of the roles that sign in to the hub, where they are set.
func (c Config) LogSettings() {
	if c.NATSAudience != "" {
		slog.Info("aws role identity at the hub", "issuer", redact.URL(c.Issuer), "audience", c.NATSAudience)
	}
}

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
		site     identity.Site
	}{
		{identity.UseAPI, c.namedAsCaller, c.Audience, identity.Site{Setting: "BROKER_API_ACCOUNTS"}},
		{identity.UseNATS, c.namedForNATS, c.NATSAudience, identity.Site{Setting: "BROKER_NATS_SERVICES", Entry: c.natsEntry}},
	} {
		if !entry.enabled {
			continue
		}
		if err := c.Serves(entry.use, entry.site); err != nil {
			return identity.Opened{}, err
		}
		verifier, err := awsoidc.NewVerifier(c.Issuer, entry.audience, options...)
		if err != nil {
			return identity.Opened{}, err
		}
		opened.Callers[entry.use] = callerVerifier{issuer: c.Issuer, verifier: verifier, requireAccount: entry.use == identity.UseNATS}
		go verifier.Run(ctx)
	}
	return opened, nil
}
