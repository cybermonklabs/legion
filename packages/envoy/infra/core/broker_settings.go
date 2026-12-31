package core

import (
	"fmt"
	"maps"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"

	"github.com/pulumi/pulumi-go-provider/infer"
	"github.com/sjawhar/envoy/internal/awsoidc"
	"github.com/sjawhar/envoy/internal/cipher/api"
	identityaws "github.com/sjawhar/envoy/internal/cipher/identity/aws"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
)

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
	ServiceEnrollers        []BrokerServiceEnrollerArgs `pulumi:"serviceEnrollers,optional"`
	DispatchSignIn          bool                        `pulumi:"dispatchSignIn,optional"`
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
			return InputErrorf(input, "%s names unknown caller %q; use %s", input, caller, strings.Join(api.KnownCallers(), ", "))
		}
		if !brokerWord(value) {
			return InputErrorf(input, "%s must name one account per entry", input)
		}
		account, issuers, named := brokerAccountParts(value)
		switch {
		case strings.HasPrefix(account, "arn:"):
			if !hasAWS || !awsoidc.ValidRoleARN(account) {
				return InputErrorf(input, "%s requires a full IAM role ARN and an AWS issuer and audience", input)
			}
		default:
			if _, err := boot.ParseAccount(input, value, account); err != nil {
				return InputErrorf(input, "%v", err)
			}
			if strings.HasPrefix(account, "google:") {
				if !hasGoogle || named {
					return InputErrorf(input, "%s names a Google account, which needs a Google audience and takes no issuer suffix", input)
				}
			} else if !hasKubernetes || named && (issuers == "" || strings.Contains(issuers, "=")) {
				return InputErrorf(input, "%s names a Kubernetes account, which needs a Kubernetes issuer and an optional nonempty issuer suffix", input)
			}
		}
		if seen[account] {
			return InputErrorf(input, "%s lists account %q twice", input, account)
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
			return InputErrorf(input, "%s needs a Kubernetes issuer", input)
		}
		account, issuers, suffix := strings.Cut(subject, "=")
		if !brokerServiceName.MatchString(service) || !brokerWord(subject) {
			return InputErrorf(input, "%s needs a service name and a Kubernetes subject", input)
		}
		if suffix && (!logins || issuers == "" || strings.Contains(issuers, "=")) {
			return InputErrorf(input, "%s accepts issuer names only on service logins with a nonempty issuer suffix", input)
		}
		if _, err := boot.ParseServiceAccount(input, subject, account); err != nil {
			return InputErrorf(input, "%v", err)
		}
		if seen[account] {
			return InputErrorf(input, "%s lists account %q twice", input, account)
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
				return InputErrorf(name, "%s requires %s", name, entry[0])
			}
			env[entry[0]] = entry[1]
		}
	}
	return nil
}

func brokerURL(input, value string) error {
	if value == "" {
		return nil
	}
	u, err := url.Parse(value)
	if err != nil || u.Hostname() == "" || u.User != nil || (u.Scheme != "https" && u.Scheme != "http") || u.RawQuery != "" || u.Fragment != "" {
		return InputErrorf(input, "%s needs an absolute HTTP or HTTPS URL without credentials, a query or a fragment", input)
	}
	return nil
}

// CheckAccounts validates the plain inputs while the cloud's actual issuer URLs may still be unknown.
func (s BrokerSettings) CheckAccounts(hasKubernetes, hasGoogle, hasAWS bool) error {
	_, err := s.accountSettings(hasKubernetes, hasGoogle, hasAWS, false)
	return err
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
		return nil, InputErrorf("exchange", "exchange accounts from a file need exchange settings without inline accounts")
	}
	if s.Exchange != nil && (!hasKubernetes || s.Exchange.Audience == "" ||
		!exchangeAccountsFromFile && len(s.Exchange.Accounts)+len(s.Exchange.ReadAccounts)+len(s.Exchange.JobAccounts) == 0) {
		return nil, InputErrorf("exchange", "exchange needs a Kubernetes issuer, an audience and at least one exchange account")
	}
	if !hasKubernetes && (len(s.PodRegistrars) != 0 || s.PodRegistrationAudience != "") {
		return nil, InputErrorf("podRegistrars", "pod registration needs a Kubernetes issuer")
	}
	return map[string][]string{"BROKER_API_ACCOUNTS": callers, "BROKER_SERVICES": services, "BROKER_SERVICE_LOGINS": logins}, nil
}

// Environment renders the broker's settings from its shared inputs and resolved runtime files.
func (s BrokerSettings) Environment(r BrokerRuntime) (map[string]string, error) {
	accounts, err := s.accountSettings(r.KubernetesIssuer != "", r.GoogleAudience != "", r.AWSIssuer != "" && r.AWSAudience != "", r.ExchangeAccountsFromFile)
	if err != nil {
		return nil, err
	}
	env := map[string]string{}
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
		if err := brokerURL(field.input, field.value); err != nil {
			return nil, err
		}
		if field.value != "" {
			env[field.name] = field.value
		}
	}
	for name, value := range map[string]string{
		"BROKER_GOOGLE_OIDC_ISSUER": r.GoogleIssuer, "BROKER_GOOGLE_OIDC_AUDIENCE": r.GoogleAudience,
		"BROKER_PROFILES_FILE": r.ProfilesFile, "BROKER_POD_REGISTRATION_AUDIENCE": s.PodRegistrationAudience,
	} {
		if value != "" {
			env[name] = value
		}
	}
	if s.DispatchSignIn {
		if r.MachineLoginURL == "" {
			return nil, InputErrorf("machineLoginUrl", "dispatch sign-in needs machineLoginUrl")
		}
		env["BROKER_DISPATCH_SIGNIN"] = "on"
	}
	if err := s.exchangeAndEnrollment(env); err != nil {
		return nil, err
	}
	issuers, err := boot.Load(func(name string) string { return env[name] })
	if err != nil {
		return nil, err
	}
	for _, name := range slices.Sorted(maps.Keys(accounts)) {
		entries := accounts[name]
		for _, entry := range entries {
			_, subject, _ := strings.Cut(entry, "=")
			account, names, _ := brokerAccountParts(subject)
			parsed, err := boot.ParseAccount(name, entry, account)
			if err != nil {
				return nil, err
			}
			if _, err := issuers.EntryIssuers(parsed, name, entry, names); err != nil {
				return nil, err
			}
		}
		if len(entries) != 0 {
			env[name] = strings.Join(entries, " ")
		}
	}
	return env, nil
}

func (s BrokerSettings) exchangeAndEnrollment(env map[string]string) error {
	var registrarEntries, enrollerEntries []string
	for _, entry := range s.PodRegistrars {
		for _, subject := range []string{entry.Registrar, entry.Pod} {
			if _, err := boot.ParsePodAccount("podRegistrars", subject, subject); err != nil {
				return InputErrorf("podRegistrars", "%v", err)
			}
		}
		registrarEntries = append(registrarEntries, entry.Registrar+"="+entry.Pod)
	}
	for _, entry := range s.ServiceEnrollers {
		if !brokerServiceName.MatchString(entry.Enroller) || !brokerServiceName.MatchString(entry.Service) {
			return InputErrorf("serviceEnrollers", "serviceEnrollers needs two service names per binding")
		}
		enrollerEntries = append(enrollerEntries, entry.Enroller+"="+entry.Service)
	}
	lists := map[string][]string{"BROKER_POD_REGISTRARS": registrarEntries, "BROKER_SERVICE_ENROLLERS": enrollerEntries}
	if e := s.Exchange; e != nil {
		env["BROKER_EXCHANGE_K8S_AUDIENCE"] = e.Audience
		if len(e.Issuers) != 0 {
			env["BROKER_EXCHANGE_K8S_ISSUER"] = strings.Join(e.Issuers, ",")
		}
		add := func(name string, issuers []string, session string, required ...string) error {
			for _, field := range required {
				if !brokerField(field) {
					return InputErrorf("exchange", "%s has an account, project, person or service which breaks the entry's field boundaries", name)
				}
			}
			if !brokerWord(session) {
				return InputErrorf("exchange", "%s has a session containing whitespace", name)
			}
			for _, issuer := range issuers {
				if !brokerServiceName.MatchString(issuer) {
					return InputErrorf("exchange", "%s has an invalid issuer name", name)
				}
			}
			entry := strings.Join(required, "=")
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
				return InputErrorf("exchange.readAccounts", "read accounts need a session")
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
