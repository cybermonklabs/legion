package brokersettings

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/internal/awsoidc"
	"github.com/sjawhar/envoy/internal/cipher/api"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	identityaws "github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/identity/kubernetes"
	"github.com/sjawhar/envoy/internal/oidc"
)

const googleOIDCAudienceSetting = "BROKER_GOOGLE_OIDC_AUDIENCE"

// GoogleVMServicesSetting names the broker's allowlist of Google machine accounts.
const GoogleVMServicesSetting = "BROKER_VM_SERVICES"

// BrokerSettings describes the callers and exchanges a broker admits.
type BrokerSettings struct {
	ApiAccounts             map[string]string           `pulumi:"apiAccounts,optional"`
	ApiAccountBindings      []BrokerAccountBindingArgs  `pulumi:"apiAccountBindings,optional"`
	Services                map[string]string           `pulumi:"services,optional"`
	ServiceBindings         []BrokerServiceBindingArgs  `pulumi:"serviceBindings,optional"`
	ServiceLogins           map[string]string           `pulumi:"serviceLogins,optional"`
	Exchange                *BrokerExchangeArgs         `pulumi:"exchange,optional"`
	PodRegistrars           []BrokerPodRegistrarArgs    `pulumi:"podRegistrars,optional"`
	PodRegistrationAudience string                      `pulumi:"podRegistrationAudience,optional"`
	GoogleVMServices        []BrokerGoogleVMServiceArgs `pulumi:"googleVmServices,optional"`
	ServiceEnrollers        []BrokerServiceEnrollerArgs `pulumi:"serviceEnrollers,optional"`
	DispatchSignIn          bool                        `pulumi:"dispatchSignIn,optional"`
	NATS                    *BrokerNATSArgs             `pulumi:"nats,optional"`
}

func (*BrokerSettings) Annotate(a infer.Annotator) { a.SetToken("core", "BrokerSettings") }

// BrokerAccountBindingArgs gives an exact account one named API caller's powers.
type BrokerAccountBindingArgs struct {
	Caller  string `pulumi:"caller"`
	Account string `pulumi:"account"`
}

func (*BrokerAccountBindingArgs) Annotate(a infer.Annotator) {
	a.SetToken("core", "BrokerAccountBinding")
}

// BrokerServiceBindingArgs binds the pods of a Kubernetes account to a registered service.
type BrokerServiceBindingArgs struct {
	Service string `pulumi:"service"`
	Account string `pulumi:"account"`
}

func (*BrokerServiceBindingArgs) Annotate(a infer.Annotator) {
	a.SetToken("core", "BrokerServiceBinding")
}

// BrokerGoogleVMServiceArgs binds a Google machine account to a named broker service.
type BrokerGoogleVMServiceArgs struct {
	Service string `pulumi:"service"`
	Account string `pulumi:"account"`
}

func (*BrokerGoogleVMServiceArgs) Annotate(a infer.Annotator) {
	a.SetToken("core", "BrokerGoogleVMService")
}

// BrokerExchangeArgs configures the Kubernetes exchange and its three kinds of accounts.
type BrokerExchangeArgs struct {
	Audience     string                          `pulumi:"audience"`
	Issuers      []string                        `pulumi:"issuers,optional"`
	Accounts     []BrokerExchangeAccountArgs     `pulumi:"accounts,optional"`
	ReadAccounts []BrokerExchangeReadAccountArgs `pulumi:"readAccounts,optional"`
	JobAccounts  []BrokerExchangeJobAccountArgs  `pulumi:"jobAccounts,optional"`
}

func (*BrokerExchangeArgs) Annotate(a infer.Annotator) { a.SetToken("core", "BrokerExchange") }

// BrokerExchangeAccountArgs binds a Kubernetes subject to a person's Dispatch identity.
type BrokerExchangeAccountArgs struct {
	Account string   `pulumi:"account"`
	Project string   `pulumi:"project,optional"`
	Person  string   `pulumi:"person"`
	Session string   `pulumi:"session,optional"`
	Issuers []string `pulumi:"issuers,optional"`
}

func (*BrokerExchangeAccountArgs) Annotate(a infer.Annotator) {
	a.SetToken("core", "BrokerExchangeAccount")
}

// BrokerExchangeReadAccountArgs binds a Kubernetes subject to a read-only service and session.
type BrokerExchangeReadAccountArgs struct {
	Account string   `pulumi:"account"`
	Service string   `pulumi:"service"`
	Session string   `pulumi:"session"`
	Issuers []string `pulumi:"issuers,optional"`
}

func (*BrokerExchangeReadAccountArgs) Annotate(a infer.Annotator) {
	a.SetToken("core", "BrokerExchangeReadAccount")
}

// BrokerExchangeJobAccountArgs binds a Kubernetes subject to the projects of a job.
type BrokerExchangeJobAccountArgs struct {
	Account  string   `pulumi:"account"`
	Projects []string `pulumi:"projects"`
	Session  string   `pulumi:"session,optional"`
	Issuers  []string `pulumi:"issuers,optional"`
}

func (*BrokerExchangeJobAccountArgs) Annotate(a infer.Annotator) {
	a.SetToken("core", "BrokerExchangeJobAccount")
}

// BrokerPodRegistrarArgs lets one Kubernetes account register pods of another.
type BrokerPodRegistrarArgs struct {
	Registrar string `pulumi:"registrar"`
	Pod       string `pulumi:"pod"`
}

func (*BrokerPodRegistrarArgs) Annotate(a infer.Annotator) { a.SetToken("core", "BrokerPodRegistrar") }

// BrokerServiceEnrollerArgs lets a service login enroll pods for another service.
type BrokerServiceEnrollerArgs struct {
	Enroller string `pulumi:"enroller"`
	Service  string `pulumi:"service"`
}

func (*BrokerServiceEnrollerArgs) Annotate(a infer.Annotator) {
	a.SetToken("core", "BrokerServiceEnroller")
}

// BrokerRuntime supplies the issuer configuration, URLs and mounted file paths resolved by the cloud component.
type BrokerRuntime struct {
	KubernetesIssuer, KubernetesAudience     string
	GoogleIssuer, GoogleAudience             string
	AWSIssuer, AWSAudience                   string
	MachineLoginURL                          string
	ProfilesFile, AirlockProxyURL            string
	AirlockListenAddr                        string
	AirlockCACertFile, AirlockCAKeyFile      string
	ProjectAccessURL, ProjectAccessTokenFile string
	EnvoyURL, EnvoyTokenFile                 string
	ExchangeAccountsFromFile                 bool
	ListenAddr, MetricsListenAddr, PublicURL string
	DrainSeconds                             int
	SignIn                                   *BrokerSignIn
	NATSURLs, NATSSeedFile                   string
	NATSIssuerSeedFile, NATSXkeySeedFile     string
	ProviderEnvironment                      map[string]string
}

var brokerServiceName = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{0,63}$`)

func brokerWord(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

func brokerField(s string) bool { return brokerWord(s) && !strings.Contains(s, "=") }

func brokerAccountParts(value string) (account, issuers string, named bool) {
	if strings.HasPrefix(value, "arn:") {
		return value, "", false
	}
	return strings.Cut(value, "=")
}

func (s BrokerSettings) apiEntries(hasKubernetes, hasGoogle, hasAWS bool) ([]string, error) {
	var entries []string
	seen := map[string]bool{}
	add := func(input, caller, value string) error {
		if _, ok := api.AccountFor(caller); !ok {
			return core.InputErrorf(input, "%s names unknown caller %q; use %s", input, caller, strings.Join(api.KnownCallers(), ", "))
		}
		if !brokerWord(value) {
			return core.InputErrorf(input, "%s must name one account per entry", input)
		}
		account, issuers, named := brokerAccountParts(value)
		switch {
		case strings.HasPrefix(account, "arn:"):
			if !hasAWS || !awsoidc.ValidRoleARN(account) {
				return core.InputErrorf(input, "%s requires a full IAM role ARN and an AWS issuer and audience", input)
			}
		default:
			if _, err := boot.ParseAccount(input, value, account); err != nil {
				return core.InputErrorf(input, "%v", err)
			}
			if strings.HasPrefix(account, "google:") {
				if !hasGoogle || named {
					return core.InputErrorf(input, "%s names a Google account, which needs a Google audience and takes no issuer suffix", input)
				}
			} else if !hasKubernetes || named && (issuers == "" || strings.Contains(issuers, "=")) {
				return core.InputErrorf(input, "%s names a Kubernetes account, which needs a Kubernetes issuer and an optional nonempty issuer suffix", input)
			}
		}
		if seen[account] {
			return core.InputErrorf(input, "%s lists account %q twice", input, account)
		}
		seen[account] = true
		entries = append(entries, caller+"="+value)
		return nil
	}
	for _, caller := range slices.Sorted(maps.Keys(s.ApiAccounts)) {
		if err := add("apiAccounts", caller, s.ApiAccounts[caller]); err != nil {
			return nil, err
		}
	}
	for i, binding := range s.ApiAccountBindings {
		if err := add(fmt.Sprintf("apiAccountBindings[%d]", i), binding.Caller, binding.Account); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func brokerServiceEntries(name string, values map[string]string, bindings []BrokerServiceBindingArgs, logins, hasIssuer bool) ([]string, error) {
	var entries []string
	seen := map[string]bool{}
	add := func(input, service, subject string) error {
		if !hasIssuer {
			return core.InputErrorf(input, "%s needs a Kubernetes issuer", input)
		}
		account, issuers, suffix := strings.Cut(subject, "=")
		if !brokerServiceName.MatchString(service) || !brokerWord(subject) {
			return core.InputErrorf(input, "%s needs a service name and a Kubernetes subject", input)
		}
		if suffix && (!logins || issuers == "" || strings.Contains(issuers, "=")) {
			return core.InputErrorf(input, "%s accepts issuer names only on service logins with a nonempty issuer suffix", input)
		}
		if _, err := boot.ParseServiceAccount(input, subject, account); err != nil {
			return core.InputErrorf(input, "%v", err)
		}
		if seen[account] {
			return core.InputErrorf(input, "%s lists account %q twice", input, account)
		}
		seen[account] = true
		entries = append(entries, service+"="+subject)
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(values)) {
		service, subject := key, values[key]
		if logins {
			service, subject = subject, service
		}
		if err := add(name, service, subject); err != nil {
			return nil, err
		}
	}
	for i, binding := range bindings {
		if err := add(fmt.Sprintf("serviceBindings[%d]", i), binding.Service, binding.Account); err != nil {
			return nil, err
		}
	}
	return entries, nil
}

func brokerPair(env map[string]string, name string, pairs ...[2]string) error {
	set := false
	for _, entry := range pairs {
		set = set || entry[1] != ""
	}
	if set {
		for _, entry := range pairs {
			if entry[1] == "" {
				return core.InputErrorf(name, "%s requires %s", name, entry[0])
			}
			env[entry[0]] = entry[1]
		}
	}
	return nil
}

// CheckBrokerURL validates a broker HTTP endpoint while it is still a plain input.
func CheckBrokerURL(input, value string) error {
	if value == "" {
		return nil
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.ForceQuery || u.RawQuery != "" || strings.Contains(value, "#") {
		return core.InputErrorf(input, "%s needs an absolute HTTP or HTTPS URL without credentials, a query or a fragment", input)
	}
	return nil
}

// CheckAccounts validates the plain inputs while the cloud's actual issuer URLs may still be unknown.
func (s BrokerSettings) CheckAccounts(hasKubernetes, hasGoogle, hasAWS bool) error {
	accounts, err := s.accountSettings(hasKubernetes, hasGoogle, hasAWS, false)
	if err != nil {
		return err
	}
	return s.exchangeAndEnrollment(map[string]string{}, accounts)
}

// CheckKubernetesIssuer validates literally known Kubernetes issuers independently of other providers.
func (s BrokerSettings) CheckKubernetesIssuer(issuer string) error {
	named, err := oidc.ParseNamedIssuers("BROKER_K8S_OIDC_ISSUER", issuer)
	if err != nil {
		return core.InputErrorf("kubernetesIssuer", "%v", err)
	}
	accounts, err := s.accountSettings(issuer != "", true, true, false)
	if err != nil {
		return err
	}
	cfg := kubernetes.Config{Issuers: named}
	return visitBrokerAccountIssuers(accounts, func(account identity.Account, setting, text, names string) ([]string, error) {
		if account.Kind != kubernetes.Kind {
			return nil, nil
		}
		return cfg.EntryIssuers(setting, text, names)
	})
}

// CheckKubernetesAudiences uses the broker's receiver to check plain audience settings before issuer URLs resolve.
func (s BrokerSettings) CheckKubernetesAudiences(defaultedKubernetesAudience string) error {
	env := map[string]string{
		"BROKER_K8S_OIDC_AUDIENCE":         defaultedKubernetesAudience,
		"BROKER_POD_REGISTRATION_AUDIENCE": s.PodRegistrationAudience,
	}
	if s.Exchange != nil {
		env["BROKER_EXCHANGE_K8S_AUDIENCE"] = s.Exchange.Audience
	}
	if s.NATS != nil {
		env["BROKER_NATS_K8S_AUDIENCE"] = s.NATS.KubernetesAudience
	}
	if defaultedKubernetesAudience != "" {
		size := 0
		for _, value := range env {
			size = max(size, len(value))
		}
		env["BROKER_K8S_OIDC_ISSUER"] = "https://broker.invalid/" + strings.Repeat("a", size+1)
	}
	if _, err := kubernetes.LoadConfig(func(name string) string { return env[name] }); err != nil {
		return core.InputErrorf("kubernetesAudience", "%v", err)
	}
	return nil
}

func (s BrokerSettings) accountSettings(hasKubernetes, hasGoogle, hasAWS, exchangeAccountsFromFile bool) (map[string][]string, error) {
	callers, err := s.apiEntries(hasKubernetes, hasGoogle, hasAWS)
	if err != nil {
		return nil, err
	}
	services, err := brokerServiceEntries("services", s.Services, s.ServiceBindings, false, hasKubernetes)
	if err != nil {
		return nil, err
	}
	logins, err := brokerServiceEntries("serviceLogins", s.ServiceLogins, nil, true, hasKubernetes)
	if err != nil {
		return nil, err
	}
	if exchangeAccountsFromFile && (s.Exchange == nil || len(s.Exchange.Accounts) != 0) {
		return nil, core.InputErrorf("exchange", "exchange accounts from a file need exchange settings without inline accounts")
	}
	if s.Exchange != nil && (!hasKubernetes || s.Exchange.Audience == "" ||
		!exchangeAccountsFromFile && len(s.Exchange.Accounts)+len(s.Exchange.ReadAccounts)+len(s.Exchange.JobAccounts) == 0) {
		return nil, core.InputErrorf("exchange", "exchange needs a Kubernetes issuer, an audience and at least one exchange account")
	}
	if !hasKubernetes && (len(s.PodRegistrars) != 0 || s.PodRegistrationAudience != "") {
		return nil, core.InputErrorf("podRegistrars", "pod registration needs a Kubernetes issuer")
	}
	return map[string][]string{"BROKER_API_ACCOUNTS": callers, "BROKER_SERVICES": services, "BROKER_SERVICE_LOGINS": logins}, nil
}

func (s BrokerSettings) googleVMServiceEntries() (string, error) {
	entries := make([]string, 0, len(s.GoogleVMServices))
	for _, binding := range s.GoogleVMServices {
		if !brokerWord(binding.Service) || !brokerWord(binding.Account) {
			return "", core.InputErrorf("googleVmServices", "give one service and one Google service account per entry")
		}
		entries = append(entries, binding.Service+"="+binding.Account)
	}
	return strings.Join(entries, " "), nil
}

// CheckGoogleVMServices checks the binding and device audience before a cloud's Google issuer can resolve.
func (s BrokerSettings) CheckGoogleVMServices(googleAudience, deviceAudience string) error {
	if len(s.GoogleVMServices) == 0 && deviceAudience == "" {
		return nil
	}
	services, err := s.googleVMServiceEntries()
	if err != nil {
		return err
	}
	env := map[string]string{
		googleOIDCAudienceSetting:   googleAudience,
		GoogleVMServicesSetting:     services,
		signInDeviceAudienceSetting: deviceAudience,
	}
	if _, err := boot.Load(func(name string) string { return env[name] }); err != nil {
		return core.InputErrorf("googleVmServices", "%v", err)
	}
	return nil
}

// Environment renders the broker's settings from its shared inputs and resolved runtime files.
func (s BrokerSettings) Environment(r BrokerRuntime) (map[string]string, error) {
	accounts, err := s.accountSettings(r.KubernetesIssuer != "", r.GoogleAudience != "", r.AWSIssuer != "" && r.AWSAudience != "", r.ExchangeAccountsFromFile)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
	if err := r.sharedEnvironment(env); err != nil {
		return nil, err
	}
	for _, group := range []struct {
		input  string
		fields [][2]string
	}{
		{"kubernetesIssuer", [][2]string{{"BROKER_K8S_OIDC_ISSUER", r.KubernetesIssuer}, {"BROKER_K8S_OIDC_AUDIENCE", r.KubernetesAudience}}},
		{"awsOidcIssuer", [][2]string{{identityaws.IssuerVariable, r.AWSIssuer}, {identityaws.AudienceVariable, r.AWSAudience}}},
		{"projectAccessUrl", [][2]string{{"BROKER_PROJECT_ACCESS_URL", r.ProjectAccessURL}, {"BROKER_PROJECT_ACCESS_TOKEN_FILE", r.ProjectAccessTokenFile}}},
		{"envoyUrl", [][2]string{{"BROKER_ENVOY_URL", r.EnvoyURL}, {"BROKER_ENVOY_ACCOUNT_TOKEN_FILE", r.EnvoyTokenFile}}},
		{"airlock", [][2]string{{"BROKER_PROFILES_FILE", r.ProfilesFile}, {"BROKER_AIRLOCK_PROXY_URL", r.AirlockProxyURL}, {"BROKER_AIRLOCK_LISTEN_ADDR", r.AirlockListenAddr}, {"BROKER_AIRLOCK_CA_CERT_FILE", r.AirlockCACertFile}, {"BROKER_AIRLOCK_CA_KEY_FILE", r.AirlockCAKeyFile}}},
	} {
		if group.input == "airlock" && r.AirlockProxyURL == "" && r.AirlockListenAddr == "" && r.AirlockCACertFile == "" && r.AirlockCAKeyFile == "" {
			continue
		}
		if err := brokerPair(env, group.input, group.fields...); err != nil {
			return nil, err
		}
	}
	for _, field := range []struct{ input, name, value string }{
		{"machineLoginUrl", "BROKER_MACHINE_LOGIN_URL", r.MachineLoginURL},
		{"projectAccessUrl", "BROKER_PROJECT_ACCESS_URL", r.ProjectAccessURL},
		{"envoyUrl", "BROKER_ENVOY_URL", r.EnvoyURL},
		{"airlock", "BROKER_AIRLOCK_PROXY_URL", r.AirlockProxyURL},
	} {
		if err := CheckBrokerURL(field.input, field.value); err != nil {
			return nil, err
		}
		if field.value != "" {
			env[field.name] = field.value
		}
	}
	googleVMServices, err := s.googleVMServiceEntries()
	if err != nil {
		return nil, err
	}
	for name, value := range map[string]string{
		"BROKER_GOOGLE_OIDC_ISSUER": r.GoogleIssuer, googleOIDCAudienceSetting: r.GoogleAudience,
		GoogleVMServicesSetting: googleVMServices,
		"BROKER_PROFILES_FILE":  r.ProfilesFile, "BROKER_POD_REGISTRATION_AUDIENCE": s.PodRegistrationAudience,
	} {
		if value != "" {
			env[name] = value
		}
	}
	if s.DispatchSignIn {
		if r.MachineLoginURL == "" {
			return nil, core.InputErrorf("machineLoginUrl", "dispatch sign-in needs machineLoginUrl")
		}
		env["BROKER_DISPATCH_SIGNIN"] = "on"
	}
	if err := s.exchangeAndEnrollment(env, accounts); err != nil {
		return nil, err
	}
	if s.NATS != nil {
		if err := s.NATS.environment(r, env); err != nil {
			return nil, err
		}
	}
	for _, name := range slices.Sorted(maps.Keys(r.ProviderEnvironment)) {
		if _, managed := env[name]; managed {
			return nil, core.InputErrorf("runtimeEnvironment", "runtimeEnvironment cannot replace the broker's setting %q", name)
		}
		env[name] = r.ProviderEnvironment[name]
	}
	issuers, err := boot.Load(func(name string) string {
		if r.ExchangeAccountsFromFile && name == "BROKER_EXCHANGE_ISSUE_CREATE_PODS" {
			return ""
		}
		return env[name]
	})
	if err != nil {
		return nil, err
	}
	if s.NATS != nil {
		if err := s.NATS.checkServices(issuers, env["BROKER_NATS_SERVICES"]); err != nil {
			return nil, err
		}
	}
	if err := visitBrokerAccountIssuers(accounts, issuers.EntryIssuers); err != nil {
		return nil, err
	}
	for name, entries := range accounts {
		if len(entries) != 0 {
			env[name] = strings.Join(entries, " ")
		}
	}
	return env, nil
}

func visitBrokerAccountIssuers(accounts map[string][]string, check func(identity.Account, string, string, string) ([]string, error)) error {
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		entries := accounts[name]
		for _, entry := range entries {
			_, subject, _ := strings.Cut(entry, "=")
			account, names, _ := brokerAccountParts(subject)
			parsed, err := boot.ParseAccount(name, entry, account)
			if err != nil {
				return err
			}
			if _, err := check(parsed, name, entry, names); err != nil {
				return err
			}
		}
	}
	return nil
}

func (s BrokerSettings) exchangeAndEnrollment(env map[string]string, accounts map[string][]string) error {
	var registrarEntries, enrollerEntries []string
	for _, entry := range s.PodRegistrars {
		for _, subject := range []string{entry.Registrar, entry.Pod} {
			if _, err := boot.ParsePodAccount("podRegistrars", subject, subject); err != nil {
				return core.InputErrorf("podRegistrars", "%v", err)
			}
		}
		registrarEntries = append(registrarEntries, entry.Registrar+"="+entry.Pod)
	}
	hasService := func(setting, service string) bool {
		return slices.ContainsFunc(accounts[setting], func(entry string) bool {
			name, _, _ := strings.Cut(entry, "=")
			return name == service
		})
	}
	for _, entry := range s.ServiceEnrollers {
		if !brokerServiceName.MatchString(entry.Enroller) || !brokerServiceName.MatchString(entry.Service) {
			return core.InputErrorf("serviceEnrollers", "serviceEnrollers needs two service names per binding")
		}
		if !hasService("BROKER_SERVICE_LOGINS", entry.Enroller) || !hasService("BROKER_SERVICES", entry.Service) {
			return core.InputErrorf("serviceEnrollers", "an enroller needs a service login and the pod service needs a bound account")
		}
		enrollerEntries = append(enrollerEntries, entry.Enroller+"="+entry.Service)
	}
	lists := map[string][]string{"BROKER_POD_REGISTRARS": registrarEntries, "BROKER_SERVICE_ENROLLERS": enrollerEntries}
	if e := s.Exchange; e != nil {
		env["BROKER_EXCHANGE_K8S_AUDIENCE"] = e.Audience
		if len(e.Issuers) != 0 {
			for _, issuer := range e.Issuers {
				if !brokerServiceName.MatchString(issuer) {
					return core.InputErrorf("exchange.issuers", "give valid Kubernetes issuer names")
				}
			}
			env["BROKER_EXCHANGE_K8S_ISSUER"] = strings.Join(e.Issuers, ",")
		}
		add := func(name string, issuers []string, session, account string, required ...string) error {
			if _, err := boot.ParsePodAccount(name, account, account); err != nil {
				return core.InputErrorf("exchange", "%v", err)
			}
			for _, field := range required {
				if !brokerField(field) {
					return core.InputErrorf("exchange", "%s has an account, project, person or service which breaks the entry's field boundaries", name)
				}
			}
			if !brokerWord(session) {
				return core.InputErrorf("exchange", "%s has a session containing whitespace", name)
			}
			for _, issuer := range issuers {
				if !brokerServiceName.MatchString(issuer) {
					return core.InputErrorf("exchange", "%s has an invalid issuer name", name)
				}
			}
			entry := account + "=" + strings.Join(required, "=")
			if session != "" || len(issuers) != 0 {
				entry += "=" + session
			}
			if len(issuers) != 0 {
				entry += "=" + strings.Join(issuers, ",")
			}
			lists[name] = append(lists[name], entry)
			return nil
		}
		for _, entry := range e.Accounts {
			if err := add("BROKER_EXCHANGE_ACCOUNTS", entry.Issuers, entry.Session, entry.Account, entry.Project, entry.Person); err != nil {
				return err
			}
		}
		for _, entry := range e.ReadAccounts {
			if entry.Session == "" {
				return core.InputErrorf("exchange.readAccounts", "read accounts need a session")
			}
			if err := add("BROKER_EXCHANGE_READ_ACCOUNTS", entry.Issuers, entry.Session, entry.Account, entry.Service); err != nil {
				return err
			}
		}
		for _, entry := range e.JobAccounts {
			if err := add("BROKER_EXCHANGE_JOB_ACCOUNTS", entry.Issuers, entry.Session, entry.Account, strings.Join(entry.Projects, ",")); err != nil {
				return err
			}
		}
	}
	for name, entries := range lists {
		if len(entries) != 0 {
			env[name] = strings.Join(entries, " ")
		}
	}
	return nil
}
