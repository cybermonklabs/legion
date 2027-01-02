"""Points 1 to 9 of the second review of #22914, as edits of the tree."""
R = '/legion/scratch/tmp/impl/component/tree/packages/envoy/infra/'


def edit(path, pairs):
    text = open(R + path).read()
    for old, new in pairs:
        assert text.count(old) == 1, (path, text.count(old), old[:90])
        text = text.replace(old, new)
    open(R + path, 'w').write(text)


edit('core/envoy_login.go', [
    ('''	// EnvoyLoginCPU and EnvoyLoginMemory are what one copy gets where the operator names nothing else.
	EnvoyLoginCPU    = "2"
	EnvoyLoginMemory = "2Gi"

''', ''),
    ('''	envoyLoginPodIssuer     = "BROKER_K8S_OIDC_ISSUER"
	envoyLoginPodAudience   = "BROKER_K8S_OIDC_AUDIENCE"
''', '''	envoyLoginPodHub        = "BROKER_NATS_K8S_AUDIENCE"
	envoyLoginPodIssuer     = "BROKER_K8S_OIDC_ISSUER"
	envoyLoginPodAudience   = "BROKER_K8S_OIDC_AUDIENCE"
	envoyLoginAWSHub        = "BROKER_NATS_AWS_AUDIENCE"
	envoyLoginAWSIssuer     = "BROKER_AWS_OIDC_ISSUER"
'''),
    ('''	envoyLoginFromTheSecret = "the Secret"
''', '''	envoyLoginSeeds         = "the program's seeds"
'''),
    ('''// the NATS hub. A nil field takes its default.
//
''', '''// the NATS hub. Replicas takes its default where it is nil. CPU and Memory are the size of one copy. They have
// no default, since the platforms do not take the same sizes.
//
'''),
    ('''	Name, Image      string
	Replicas         *int
	CPU, Memory      *string
	HubTokens        EnvoyLoginHubTokens
	AuthCallout      AuthCallout
	LoginUser        User
	Cipher           *EnvoyLoginCipher
	SignInService    *EnvoyLoginSignInService
	DatabaseURL      string
	DatabaseID       string
	RoutesNamespaces []string
}
''', '''	Name, Image   string
	Replicas      *int
	CPU, Memory   string
	HubTokens     EnvoyLoginHubTokens
	AuthCallout   AuthCallout
	LoginUser     User
	Cipher        *EnvoyLoginCipher
	SignInService *EnvoyLoginSignInService
	DatabaseURL   string
	DatabaseID    string
}
'''),
    ('''		Replicas: envoyLoginReplicas, CPU: EnvoyLoginCPU, Memory: EnvoyLoginMemory,
''', '''		Replicas: envoyLoginReplicas, CPU: c.CPU, Memory: c.Memory,
'''),
    ('''	if c.CPU != nil {
		w.CPU = *c.CPU
	}
	if c.Memory != nil {
		w.Memory = *c.Memory
	}
	return w, nil
''', '''	return w, nil
'''),
    ('''	if strings.TrimSpace(settings[envoyLoginServerNames]) == "" {
		env = append''', '''	if _, cut := settings[envoyLoginServerNames]; !cut {
		env = append'''),
    ('''// their values. It takes the settings of the platform that HubTokens does not name, so that the services of
// both platforms can sign in to one hub.
''', '''// their values. It takes the settings of the platform that HubTokens does not name, all or none of them, so
// that the services of both platforms can sign in to one hub.
'''),
    ('''	for _, needed := range w.config.HubTokens.required() {
		if !slices.Contains(names, needed.name) {
			return needed.refusal()
		}
	}
	return nil
}
''', '''	for _, needed := range envoyLoginRequired {
		if !slices.Contains(names, needed) {
			return missingLoginSetting(needed)
		}
	}
	return w.config.HubTokens.checkPlatforms(func(name string) bool {
		_, written := inputs[name]
		return written || slices.Contains(names, name)
	})
}
'''),
    ('''	for _, needed := range w.config.HubTokens.required() {
		if strings.TrimSpace(settings[needed.name]) == "" {
			return needed.refusal()
		}
	}
''', '''	for _, needed := range envoyLoginRequired {
		if strings.TrimSpace(settings[needed]) == "" {
			return missingLoginSetting(needed)
		}
	}
	if err := w.config.HubTokens.checkSettings(settings); err != nil {
		return err
	}
'''),
    ('''	servers, cut := strings.TrimSpace(settings[envoyLoginServerNames]) != "", first(natsgrant.KindConnectionCut)
	switch {
''', '''	servers, named := settings[envoyLoginServerNames]
	cut := first(natsgrant.KindConnectionCut)
	switch {
	case named && strings.TrimSpace(servers) == "":
		return InputErrorf("settings", "settings.%s is empty: name every server of the hub, or leave the setting out for a login that ends no connection", envoyLoginServerNames)
'''),
    ('''	case servers && cut == "":''', '''	case named && cut == "":'''),
    ('''	case !servers && cut != "":''', '''	case !named && cut != "":'''),
    ('''	case w.config.HubTokens.Kubernetes != nil && slices.Contains(strings.Fields(settings[envoyLoginPodAudience]), w.config.HubTokens.audience()):
		return InputErrorf("settings", "settings.%s lists natsAudience, and a copy does not start with it: a token for the program's routes could sign in to the hub too", envoyLoginPodAudience)
''', ''),
    ('''	"BROKER_NATS_ISSUER_SEED_FILE":    envoyLoginFromTheSecret,
''', '''	"BROKER_NATS_ISSUER_SEED_FILE":    envoyLoginSeeds,
'''),
    ('''	"BROKER_NATS_SEED_FILE":           envoyLoginFromTheSecret,
''', '''	"BROKER_NATS_SEED_FILE":           envoyLoginSeeds,
'''),
    ('''	"BROKER_NATS_XKEY_SEED_FILE":      envoyLoginFromTheSecret,
''', '''	"BROKER_NATS_XKEY_SEED_FILE":      envoyLoginSeeds,
'''),
    ('''type requiredLoginSetting struct{ name, why string }

func (r requiredLoginSetting) refusal() error {
	return InputErrorf("settings", "settings.%s is required: %s", r.name, r.why)
}

func (t EnvoyLoginHubTokens) required() []requiredLoginSetting {
	const (
		reach = "no other login of the hub may reach what it names"
		pods  = "the program checks the tokens of the cluster's accounts by it, and a copy does not start without it"
	)
	required := []requiredLoginSetting{{envoyLoginProjects, reach}, {envoyLoginListeners, reach}}
	if t.Kubernetes != nil {
		required = append(required, requiredLoginSetting{envoyLoginPodIssuer, pods}, requiredLoginSetting{envoyLoginPodAudience, pods})
	}
	return required
}
''', '''var envoyLoginRequired = []string{envoyLoginProjects, envoyLoginListeners}

func missingLoginSetting(name string) error {
	return InputErrorf("settings", "settings.%s is required: no other login of the hub may reach what it names", name)
}

var envoyLoginPlatforms = []struct {
	settings []string
	tokens   string
}{
	{[]string{envoyLoginPodHub, envoyLoginPodIssuer, envoyLoginPodAudience}, "a cluster's accounts"},
	{[]string{envoyLoginAWSHub, envoyLoginAWSIssuer}, "AWS roles"},
}

func (t EnvoyLoginHubTokens) checkPlatforms(given func(setting string) bool) error {
	for _, platform := range envoyLoginPlatforms {
		first := slices.IndexFunc(platform.settings, given)
		if first < 0 {
			continue
		}
		for _, needed := range platform.settings {
			if !given(needed) {
				return InputErrorf("settings", "settings.%s is required with %s: the program checks the tokens of %s by both, and a copy does not start with one alone", needed, t.named(platform.settings[first]), platform.tokens)
			}
		}
	}
	return nil
}

func (t EnvoyLoginHubTokens) checkSettings(settings map[string]string) error {
	values := maps.Clone(settings)
	for _, setting := range t.settings() {
		values[setting.Name] = setting.Value
	}
	value := func(name string) string { return strings.TrimSpace(values[name]) }
	if err := t.checkPlatforms(func(name string) bool { return value(name) != "" }); err != nil {
		return err
	}
	if hub := value(envoyLoginPodHub); hub != "" && slices.Contains(strings.Fields(value(envoyLoginPodAudience)), hub) {
		return InputErrorf("settings", "settings.%s lists %s, and a copy does not start with it: a token for the program's routes could sign in to the hub too", envoyLoginPodAudience, t.named(envoyLoginPodHub))
	}
	if issuer := value(envoyLoginAWSIssuer); issuer != "" {
		return checkLoginIssuer("settings", t.named(envoyLoginAWSIssuer), issuer)
	}
	return nil
}

func (t EnvoyLoginHubTokens) named(setting string) string {
	if input, written := t.inputs()[setting]; written {
		return input
	}
	return "settings." + setting
}
'''),
    ('''			{Name: "BROKER_NATS_AWS_AUDIENCE", Value: t.AWS.Audience},
			{Name: "BROKER_AWS_OIDC_ISSUER", Value: t.AWS.Issuer},
''', '''			{Name: envoyLoginAWSHub, Value: t.AWS.Audience},
			{Name: envoyLoginAWSIssuer, Value: t.AWS.Issuer},
'''),
    ('''	return []EnvoyLoginSetting{{Name: "BROKER_NATS_K8S_AUDIENCE", Value: t.audience()}}
''', '''	return []EnvoyLoginSetting{{Name: envoyLoginPodHub, Value: t.audience()}}
'''),
    ('''		return map[string]string{"BROKER_NATS_AWS_AUDIENCE": "natsAudience", "BROKER_AWS_OIDC_ISSUER": "awsOidcIssuer"}
	}
	return map[string]string{"BROKER_NATS_K8S_AUDIENCE": "natsAudience"}
''', '''		return map[string]string{envoyLoginAWSHub: "natsAudience", envoyLoginAWSIssuer: "awsOidcIssuer"}
	}
	return map[string]string{envoyLoginPodHub: "natsAudience"}
'''),
    ('''		return checkLoginAddress("awsOidcIssuer", t.AWS.Issuer)
''', '''		return checkLoginIssuer("awsOidcIssuer", "awsOidcIssuer", t.AWS.Issuer)
'''),
    ('''		{"name", c.Name}, {"image", c.Image}, {"natsAudience"''', '''		{"name", c.Name}, {"image", c.Image}, {"cpu", c.CPU}, {"memory", c.Memory}, {"natsAudience"'''),
    ('''	if c.CPU != nil {
		fields = append(fields, field{"cpu", *c.CPU})
	}
	if c.Memory != nil {
		fields = append(fields, field{"memory", *c.Memory})
	}
''', ''),
    ('''	for _, namespace := range c.RoutesNamespaces {
		fields = append(fields, field{"routesNamespaces", namespace})
	}
''', ''),
    ('''	if err := c.HubTokens.check(); err != nil {
		return err
	}
''', '''	if c.CPU == "" {
		return InputErrorf("cpu", "cpu is empty: give the processors of one copy")
	}
	if c.Memory == "" {
		return InputErrorf("memory", "memory is empty: give the memory of one copy")
	}
	if err := c.HubTokens.check(); err != nil {
		return err
	}
'''),
    ('''	if len(c.RoutesNamespaces) == 0 {
		return InputErrorf("routesNamespaces", "routesNamespaces is required with cipher: without its namespace Cipher cannot ask for the path of a session")
	}
	return nil
''', '''	return nil
'''),
    ('''func checkLoginAddress(input, address string) error {
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "http" && parsed.Scheme != "https") || parsed.Hostname() == "" || parsed.User != nil ||
		strings.ContainsAny(address, "?#") || holdsSpace(address) {
		return InputErrorf(input, "%s must be an http or https address without a credential, a query or a fragment (not echoed)", input)
	}
	return nil
}
''', '''func isLoginAddress(address string, schemes ...string) bool {
	parsed, err := url.Parse(address)
	return err == nil && slices.Contains(schemes, parsed.Scheme) && parsed.Hostname() != "" && parsed.User == nil &&
		!strings.ContainsAny(address, "?#") && !holdsSpace(address)
}

func checkLoginAddress(input, address string) error {
	if !isLoginAddress(address, "http", "https") {
		return InputErrorf(input, "%s must be an http or https address without a credential, a query or a fragment (not echoed)", input)
	}
	return nil
}

func checkLoginIssuer(input, name, issuer string) error {
	if !isLoginAddress(issuer, "https") {
		return InputErrorf(input, "%s must be an https address without a credential, a query or a fragment (not echoed): the program takes from it the keys by which it lets AWS roles in", name)
	}
	return nil
}
'''),
    ('''	_, password := parsed.User.Password()
	if query := parsed.Query(); password || query.Has("password") || query.Has("sslpassword") {
		return InputErrorf("databaseUrl", "databaseUrl holds a password (not echoed): put such an address in the Secret's entry %s", envoyLoginDatabaseEntry)
	}
	if natsurl.UserinfoPastHost(parsed) {
		return InputErrorf("databaseUrl", "databaseUrl has an @ behind its host (not echoed), as it does where a password holds a /, a ? or a #: put an address with a password in the Secret's entry %s, and write any other @ as %%40", envoyLoginDatabaseEntry)
	}
''', '''	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return InputErrorf("databaseUrl", "databaseUrl has a query that cannot be read (not echoed): write a ; as %%3B and a %% as %%25")
	}
	if _, password := parsed.User.Password(); password || query.Has("password") || query.Has("sslpassword") {
		return InputErrorf("databaseUrl", "databaseUrl holds a password (not echoed), and it becomes a plain setting: give an address without one")
	}
	if natsurl.UserinfoPastHost(parsed) {
		return InputErrorf("databaseUrl", "databaseUrl has an @ behind its host (not echoed), as it does where a password holds a /, a ? or a #: give an address without a password, and write any other @ as %%40")
	}
'''),
    ('''the program signs in with a key of the Secret, so give the address alone''', '''the program signs in with its own key, so give the address alone'''),
])

edit('gcp/envoy_login.go', [
    ('''const maxEnvoyLoginNameBytes = 52 - len(core.EnvoyLoginSuffix)
''', '''const maxEnvoyLoginNameBytes = 52 - len(core.EnvoyLoginSuffix)

const (
	envoyLoginCPU    = "2"
	envoyLoginMemory = "2Gi"
)
'''),
    ('''		Name: args.Name, Image: args.Image, Replicas: args.Replicas, CPU: args.Cpu, Memory: args.Memory,
''', '''		Name: args.Name, Image: args.Image, Replicas: args.Replicas, CPU: envoyLoginCPU, Memory: envoyLoginMemory,
'''),
    ('''		DatabaseID:  args.DatabaseId, RoutesNamespaces: args.RoutesNamespaces,
	}
''', '''		DatabaseID:  args.DatabaseId,
	}
	if args.Cpu != nil {
		c.CPU = *args.Cpu
	}
	if args.Memory != nil {
		c.Memory = *args.Memory
	}
'''),
    ('''	for i, namespace := range args.MetricsNamespaces {
''', '''	for i, namespace := range args.RoutesNamespaces {
		fields = append(fields, field{fmt.Sprintf("routesNamespaces[%d]", i), namespace})
	}
	for i, namespace := range args.MetricsNamespaces {
'''),
    ('''		defaultCPU: core.EnvoyLoginCPU, defaultMemory: core.EnvoyLoginMemory,
''', '''		defaultCPU: envoyLoginCPU, defaultMemory: envoyLoginMemory,
'''),
    ('''	if err := checkNamespaces("routesNamespaces", args.RoutesNamespaces); err != nil {
''', '''	if args.Cipher != nil && len(args.RoutesNamespaces) == 0 {
		return envoyLoginSettings{}, core.InputErrorf("routesNamespaces", "routesNamespaces is required with cipher: without its namespace Cipher cannot ask for the path of a session")
	}
	if err := checkNamespaces("routesNamespaces", args.RoutesNamespaces); err != nil {
'''),
    ('''	comp.ServiceAccount = pulumi.String("system:serviceaccount:" + s.namespace + ":" + s.Name).ToStringOutput()
''', '''	comp.ServiceAccount = pulumi.String(s.account()).ToStringOutput()
'''),
    ('''func envoyLoginConfig(args *EnvoyLoginArgs)''', '''func (s envoyLoginSettings) account() string {
	return "system:serviceaccount:" + s.namespace + ":" + s.Name
}

func envoyLoginConfig(args *EnvoyLoginArgs)'''),
])

edit('gcp/envoy_login_kube.go', [
    ('''import (
	"fmt"

''', '''import (
	"fmt"
	"strings"

'''),
    ('''	"github.com/sjawhar/envoy/infra/core"
)
''', '''	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
)
'''),
    ('''		env, err := s.Env(natsURLs, nativeURLs, settings, files)
		if err != nil {
''', '''		env, err := s.Env(natsURLs, nativeURLs, settings, files)
		if err == nil {
			err = s.checkOwnCut(settings["BROKER_NATS_SERVICES"])
		}
		if err == nil {
			err = refuseEnvExpansion(env)
		}
		if err != nil {
'''),
    ('''func (s envoyLoginSettings) envVars(''', '''func (s envoyLoginSettings) checkOwnCut(services string) error {
	var other string
	for _, entry := range strings.Fields(services) {
		if !strings.HasPrefix(entry, natsgrant.KindConnectionCut+"/") {
			continue
		}
		_, named, _ := strings.Cut(entry, "=")
		account, _, _ := strings.Cut(named, "=")
		if account == s.account() {
			return nil
		}
		other = entry
	}
	if other == "" {
		return nil
	}
	return core.InputErrorf("settings", "settings.BROKER_NATS_SERVICES has the entry %q and none for %s: the login ends connections with this account, and the hub gives it that right by such an entry alone", other, s.account())
}

func refuseEnvExpansion(env []core.EnvoyLoginSetting) error {
	for _, setting := range env {
		if strings.Contains(setting.Value, "$(") || strings.Contains(setting.Value, "$$") {
			return core.InputErrorf("settings", "the value of %s holds $( or $$ (not echoed), which Kubernetes replaces in the settings of a pod", setting.Name)
		}
	}
	return nil
}

func (s envoyLoginSettings) envVars('''),
])

edit('internal/logintest/logintest.go', [
    ('''// Refusal is what that code says of env, the settings of one copy, and nil where it takes them. It reads them as
// the broker does, which shares all of them but those that start with ENVOY_LOGIN_, and it adds what only the
// broker needs. Files with new seeds take the place of the three that env names.
''', '''// Refusal is what that code says of env, the settings of one copy, and nil where it takes them. It reads them as
// the broker does, and it adds what only the broker needs. It says nothing of two kinds of settings: the broker
// does not read those that start with ENVOY_LOGIN_, and BROKER_NATS_PROGRAM_RECORDS_FILE is left out, since the
// file that it names is not here. Files with new seeds take the place of the three that env names.
'''),
    ('''	dir, settings := t.TempDir(), maps.Clone(env)
''', '''	dir, settings := t.TempDir(), maps.Clone(env)
	delete(settings, "BROKER_NATS_PROGRAM_RECORDS_FILE")
'''),
])
