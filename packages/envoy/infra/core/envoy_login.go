package core

import (
	"cmp"
	"maps"
	"net"
	"net/url"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/nats-io/nkeys"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/envoylogin/settingnames"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natsurl"
)

const (
	// EnvoyLoginSuffix ends the name of every object of the login, and that of its ServiceAccount.
	EnvoyLoginSuffix = "-login"

	envoyLoginProgram       = "envoy-login"
	envoyLoginReplicas      = 3
	envoyLoginMaxReplicas   = 10
	envoyLoginRoutesPort    = 13390
	envoyLoginHealthPort    = 13392
	envoyLoginGraceSeconds  = 30
	envoyLoginSettleSeconds = 30

	envoyLoginUserSeed   = "callout.nk"
	envoyLoginIssuerSeed = "account.nk"
	envoyLoginXKeySeed   = "xkey.nk"

	envoyLoginProjects      = "BROKER_NATS_LEGION_PROJECTS"
	envoyLoginListeners     = "BROKER_NATS_LISTENER_MACHINE_IDS"
	envoyLoginServerNames   = "BROKER_NATS_SERVER_NAMES"
	envoyLoginNativeNames   = "BROKER_NATIVE_NATS_SERVER_NAMES"
	envoyLoginServices      = "BROKER_NATS_SERVICES"
	envoyLoginHoldRead      = "BROKER_NATS_HOLD_READ"
	envoyLoginPodHub        = "BROKER_NATS_K8S_AUDIENCE"
	envoyLoginPodIssuer     = "BROKER_K8S_OIDC_ISSUER"
	envoyLoginPodAudience   = "BROKER_K8S_OIDC_AUDIENCE"
	envoyLoginAWSHub        = "BROKER_NATS_AWS_AUDIENCE"
	envoyLoginAWSIssuer     = "BROKER_AWS_OIDC_ISSUER"
	envoyLoginCiphersOwn    = "BROKER_NATS_LOGIN_URL"
	envoyLoginRecordsFile   = "BROKER_NATS_PROGRAM_RECORDS_FILE"
	envoyLoginTokenSetting  = "ENVOY_LOGIN_CIPHER_TOKEN_FILE"
	envoyLoginTradeSetting  = "ENVOY_LOGIN_EXCHANGE_TOKEN_FILE"
	envoyLoginSeeds         = "the program's seeds"
	envoyLoginDatabaseEntry = "database-url"
)

var envoyLoginDatabaseID = regexp.MustCompile(`^[0-9a-f]{8}(-[0-9a-f]{4}){3}-[0-9a-f]{12}$`)

// EnvoyLoginConfig is what an operator says about envoy-login, the program that answers the sign-ins at
// the NATS hub. Replicas takes its default where it is nil. CPU and Memory are the size of one copy. They have
// no default, since the platforms do not take the same sizes.
//
// AuthCallout is the object that the hub takes, and LoginUser the entry of the hub's users that it names
// as its service user, so that the program and the hub compare the same public keys. Exactly one of Cipher
// and SignInService is set. DatabaseURL is the address of the login's database where it holds no password.
// Where it is empty, the address is an entry of the operator's Secret.
type EnvoyLoginConfig struct {
	Name, Image   string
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

// EnvoyLoginHubTokens is the platform that signs the tokens with which services sign in to the hub, the
// program's own token among them. Exactly one field is set.
type EnvoyLoginHubTokens struct {
	Kubernetes *EnvoyLoginKubernetesTokens
	AWS        *EnvoyLoginAWSTokens
}

// EnvoyLoginKubernetesTokens are the tokens of a cluster's accounts, made for Audience.
type EnvoyLoginKubernetesTokens struct{ Audience string }

// EnvoyLoginAWSTokens are the tokens of an AWS account's roles, made for Audience. Issuer is the address
// that AWS gives the account as the issuer of such tokens.
type EnvoyLoginAWSTokens struct{ Audience, Issuer string }

// EnvoyLoginCipher is the broker that the program asks about tokens. Audience is that of the token with
// which it asks, ExchangeAudience that of the token which it trades for a session's, and PublicURL is
// letter for letter the broker's own public address. Accounts are those with which the broker asks the
// program for the path of a session.
type EnvoyLoginCipher struct {
	URL, PublicURL             string
	Audience, ExchangeAudience string
	Accounts                   []string
}

// EnvoyLoginSignInService is the service that gives out the tokens and answers about them where there is
// no Cipher.
type EnvoyLoginSignInService struct{ URL, Audience string }

// EnvoyLoginToken is a token of the program's own account, which the platform keeps fresh in a file.
type EnvoyLoginToken struct{ Setting, File, Audience string }

// EnvoyLoginSetting is one setting of a copy. Where SecretEntry is not empty, the value is that entry of
// the operator's Secret.
type EnvoyLoginSetting struct{ Name, Value, SecretEntry string }

// EnvoyLoginFiles says where a setup puts the files. TokenPath gives the whole path of each token, since one
// platform keeps them all in one directory and another gives each a directory of its own. ProgramRecords is
// the whole path of the file that says what Dispatch and other programs may do at the hub, and it is empty
// where a setup has none.
type EnvoyLoginFiles struct {
	SeedDir        string
	TokenPath      func(EnvoyLoginToken) string
	ProgramRecords string
}

// EnvoyLoginWorkload is the login as a setup runs it. CPU and Memory are both the request and the limit
// of a copy. The ports and the times stand here and not in a setup, so that no two setups can differ in them.
// MaxUnavailable and MaxSurge are for a platform that replaces the copies one after another.
type EnvoyLoginWorkload struct {
	Name, Image                 string
	Replicas                    int
	CPU, Memory                 string
	RoutesPort, HealthPort      int
	GraceSeconds, SettleSeconds int
	MaxUnavailable, MaxSurge    int
	Command                     []string
	Tokens                      []EnvoyLoginToken

	config EnvoyLoginConfig
}

// EnvoyLoginSeedFiles are the entries of the operator's Secret that a copy reads as files.
func EnvoyLoginSeedFiles() []string {
	return []string{envoyLoginUserSeed, envoyLoginIssuerSeed, envoyLoginXKeySeed}
}

// Workload checks the config and fills in its defaults.
func (c EnvoyLoginConfig) Workload() (EnvoyLoginWorkload, error) {
	if err := c.check(); err != nil {
		return EnvoyLoginWorkload{}, err
	}
	w := EnvoyLoginWorkload{
		Name: c.Name + EnvoyLoginSuffix, Image: c.Image,
		Replicas: envoyLoginReplicas, CPU: c.CPU, Memory: c.Memory,
		RoutesPort: envoyLoginRoutesPort, HealthPort: envoyLoginHealthPort,
		GraceSeconds: envoyLoginGraceSeconds, SettleSeconds: envoyLoginSettleSeconds,
		MaxUnavailable: 0, MaxSurge: 1,
		Command: []string{envoyLoginProgram},
		Tokens:  c.tokens(), config: c,
	}
	if c.Replicas != nil {
		w.Replicas = *c.Replicas
	}
	return w, nil
}

// Migration is the command that makes the tables of the login's database before a copy starts, with its
// settings. It is empty beside Cipher, which makes them itself.
func (w EnvoyLoginWorkload) Migration() (command []string, env []EnvoyLoginSetting) {
	if w.config.Cipher != nil {
		return nil, nil
	}
	return []string{envoyLoginProgram, "migrate"}, []EnvoyLoginSetting{w.config.database()}
}

// Env is the settings of a copy. nativeURLs is empty where the hub has one set of servers, and settings
// are those that no other input gives, each by the name under which the program reads it.
func (w EnvoyLoginWorkload) Env(natsURLs, nativeURLs []string, settings map[string]string, files EnvoyLoginFiles) ([]EnvoyLoginSetting, error) {
	if len(natsURLs) == 0 {
		return nil, InputErrorf("natsUrls", "natsUrls needs at least one URL")
	}
	if err := checkLoginServers("natsUrls", "BROKER_NATS_URLS", natsURLs); err != nil {
		return nil, err
	}
	if err := checkLoginServers("nativeNatsUrls", "BROKER_NATIVE_NATS_URLS", nativeURLs); err != nil {
		return nil, err
	}
	if err := checkLoginSets(natsURLs, nativeURLs); err != nil {
		return nil, err
	}
	names := slices.Sorted(maps.Keys(settings))
	if err := w.CheckSettings(names); err != nil {
		return nil, err
	}
	if err := w.checkValues(names, settings, files); err != nil {
		return nil, err
	}
	c := w.config
	seed := func(entry string) string { return path.Join(files.SeedDir, entry) }
	env := []EnvoyLoginSetting{
		{Name: "ENVOY_LOGIN_MODE", Value: "answer"},
		{Name: "ENVOY_LOGIN_LISTEN_ADDR", Value: "0.0.0.0:" + strconv.Itoa(w.RoutesPort)},
		{Name: "ENVOY_LOGIN_METRICS_LISTEN_ADDR", Value: "0.0.0.0:" + strconv.Itoa(w.HealthPort)},
		{Name: "ENVOY_LOGIN_HUB_KEYS", Value: "user=" + c.LoginUser.NKey + ",issuer=" + c.AuthCallout.Issuer + ",xkey=" + c.AuthCallout.XKey},
		{Name: "BROKER_NATS_URLS", Value: strings.Join(natsURLs, ",")},
	}
	env = append(env, c.HubTokens.settings()...)
	env = append(env,
		EnvoyLoginSetting{Name: "BROKER_NATS_SEED_FILE", Value: seed(envoyLoginUserSeed)},
		EnvoyLoginSetting{Name: "BROKER_NATS_ISSUER_SEED_FILE", Value: seed(envoyLoginIssuerSeed)},
		EnvoyLoginSetting{Name: "BROKER_NATS_XKEY_SEED_FILE", Value: seed(envoyLoginXKeySeed)},
		c.database())
	if len(nativeURLs) > 0 {
		env = append(env, EnvoyLoginSetting{Name: "BROKER_NATIVE_NATS_URLS", Value: strings.Join(nativeURLs, ",")})
	}
	if files.ProgramRecords != "" {
		env = append(env, EnvoyLoginSetting{Name: envoyLoginRecordsFile, Value: files.ProgramRecords})
	}
	for _, token := range w.Tokens {
		env = append(env, EnvoyLoginSetting{Name: token.Setting, Value: files.TokenPath(token)})
	}
	if c.Cipher != nil {
		env = append(env,
			EnvoyLoginSetting{Name: "ENVOY_LOGIN_CIPHER_URL", Value: c.Cipher.URL},
			EnvoyLoginSetting{Name: "ENVOY_LOGIN_CIPHER_PUBLIC_URL", Value: c.Cipher.PublicURL},
			EnvoyLoginSetting{Name: "ENVOY_LOGIN_CIPHER_ACCOUNTS", Value: strings.Join(c.Cipher.Accounts, " ")})
	} else {
		env = append(env,
			EnvoyLoginSetting{Name: "ENVOY_LOGIN_CIPHER_URL", Value: c.SignInService.URL},
			EnvoyLoginSetting{Name: "ENVOY_LOGIN_WITHOUT_CIPHER", Value: "true"})
	}
	if c.DatabaseID != "" {
		env = append(env, EnvoyLoginSetting{Name: "ENVOY_LOGIN_DATABASE_ID", Value: c.DatabaseID})
	}
	if _, cut := settings[envoyLoginServerNames]; !cut {
		env = append(env, EnvoyLoginSetting{Name: "ENVOY_LOGIN_WITHOUT_CUT", Value: "true"})
	}
	for _, name := range names {
		env = append(env, EnvoyLoginSetting{Name: name, Value: settings[name]})
	}
	return env, nil
}

// CheckSettings refuses names that Env refuses, for a setup that knows the names of its settings before
// their values. It takes the settings of the platform that HubTokens does not name, all or none of them, so
// that the services of both platforms can sign in to one hub.
func (w EnvoyLoginWorkload) CheckSettings(names []string) error {
	known, inputs := settingnames.All(), maps.Clone(envoyLoginWritten)
	maps.Copy(inputs, w.config.HubTokens.inputs())
	for _, name := range names {
		input, written := inputs[name]
		switch {
		case bus.HoldsSeed(name):
			return InputErrorf("settings", "%w", SeedRefusal("a name in settings"))
		case name == envoyLoginCiphersOwn:
			return InputErrorf("settings", "settings.%s is a setting of Cipher's, and the program does not start with it", name)
		case written && input == "":
			return InputErrorf("settings", "settings.%s: the component writes this setting itself", name)
		case written:
			return InputErrorf("settings", "settings.%s: the component writes this setting from %s", name, input)
		case !slices.Contains(known, name):
			return InputErrorf("settings", "settings.%s is no setting of %s", name, envoyLoginProgram)
		}
	}
	for _, needed := range envoyLoginRequired {
		if !slices.Contains(names, needed) {
			return missingLoginSetting(needed)
		}
	}
	return w.config.HubTokens.checkPlatforms(func(name string) bool {
		_, written := inputs[name]
		return written || slices.Contains(names, name)
	})
}

// CutWarning is what a setup tells the operator whose settings have these names, where native says that it has
// nativeNatsUrls too. It is empty where the settings name the servers of each list, which the program needs to
// end a connection there.
func (w EnvoyLoginWorkload) CutWarning(names []string, native bool) string {
	switch {
	case !slices.Contains(names, envoyLoginServerNames):
		return "settings." + envoyLoginServerNames + " is not given, so this login ends no connection at the hub. " +
			"It does not learn which accounts have ended either, and lets them in again. " +
			"Name every server of the hub there to have both."
	case native && !slices.Contains(names, envoyLoginNativeNames):
		return "settings." + envoyLoginNativeNames + " is not given, so this login ends no connection at a server of nativeNatsUrls. " +
			"Name every one of those servers there."
	}
	return ""
}

// Input is the operator's name for what gives the program this setting.
func (w EnvoyLoginWorkload) Input(setting string) string {
	if input := envoyLoginWritten[setting]; input != "" {
		return input
	}
	return w.config.HubTokens.named(setting)
}

func (w EnvoyLoginWorkload) checkValues(names []string, settings map[string]string, files EnvoyLoginFiles) error {
	for _, name := range names {
		if bus.HoldsSeed(settings[name]) {
			return InputErrorf("settings", "%w", SeedRefusal("settings."+name))
		}
	}
	for _, needed := range envoyLoginRequired {
		if strings.TrimSpace(settings[needed]) == "" {
			return missingLoginSetting(needed)
		}
	}
	if err := w.config.HubTokens.checkSettings(settings); err != nil {
		return err
	}
	first := func(kind string) string {
		for _, entry := range strings.Fields(settings[envoyLoginServices]) {
			if strings.HasPrefix(entry, kind+"/") {
				return entry
			}
		}
		return ""
	}
	if entry := first(natsgrant.KindDispatch); entry != "" && files.ProgramRecords == "" {
		return InputErrorf("programRecords", "programRecords is required with the entry %q of settings.%s: Dispatch has the rights that the program records give it, and a copy does not start without them", entry, envoyLoginServices)
	}
	servers, named := settings[envoyLoginServerNames]
	nativeServers, nativeNamed := settings[envoyLoginNativeNames]
	cut := first(natsgrant.KindConnectionCut)
	switch {
	case named && strings.TrimSpace(servers) == "":
		return InputErrorf("settings", "settings.%s is empty: name every server of the hub, or leave the setting out for a login that ends no connection", envoyLoginServerNames)
	case nativeNamed && strings.TrimSpace(nativeServers) == "":
		return InputErrorf("settings", "settings.%s is empty: name every server of nativeNatsUrls, or leave the setting out for a login that ends no connection there", envoyLoginNativeNames)
	case named && cut == "":
		return InputErrorf("settings", "settings.%s needs an entry %s/-/*=<the login's own account> in settings.%s: the program ends connections by that entry, and a copy does not start without it", envoyLoginServerNames, natsgrant.KindConnectionCut, envoyLoginServices)
	case !named && cut != "":
		return InputErrorf("settings", "settings.%s is required with the entry %q of settings.%s: a connection has ended only when each server of the hub has said so, and a copy does not start without their names", envoyLoginServerNames, cut, envoyLoginServices)
	case strings.TrimSpace(settings[envoyLoginHoldRead]) == "true":
		return InputErrorf("settings", "settings.%s is true, and a copy does not start with it: the program does not know whom the broker holds", envoyLoginHoldRead)
	}
	return nil
}

var envoyLoginWritten = map[string]string{
	"BROKER_NATIVE_NATS_URLS":         "nativeNatsUrls",
	"BROKER_NATS_ISSUER_SEED_FILE":    envoyLoginSeeds,
	"BROKER_NATS_LOGIN_DATABASE_URL":  "the address of the login's database",
	"BROKER_NATS_SEED_FILE":           envoyLoginSeeds,
	"BROKER_NATS_URLS":                "natsUrls",
	"BROKER_NATS_XKEY_SEED_FILE":      envoyLoginSeeds,
	"ENVOY_LOGIN_CIPHER_ACCOUNTS":     "cipher",
	"ENVOY_LOGIN_CIPHER_PUBLIC_URL":   "cipher",
	"ENVOY_LOGIN_CIPHER_URL":          "cipher or signInService",
	"ENVOY_LOGIN_DATABASE_ID":         "databaseId",
	"ENVOY_LOGIN_HUB_KEYS":            "authCallout and loginUser",
	"ENVOY_LOGIN_LISTEN_ADDR":         "",
	"ENVOY_LOGIN_METRICS_LISTEN_ADDR": "",
	"ENVOY_LOGIN_MODE":                "",
	"ENVOY_LOGIN_WITHOUT_CIPHER":      "signInService",
	"ENVOY_LOGIN_WITHOUT_CUT":         "settings." + envoyLoginServerNames,
	envoyLoginTokenSetting:            "cipher or signInService",
	envoyLoginTradeSetting:            "cipher",
	envoyLoginRecordsFile:             "programRecords",
	EnvNATSServiceTokenFile:           "natsAudience",
}

var envoyLoginRequired = []string{envoyLoginProjects, envoyLoginListeners}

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
				return InputErrorf("settings", "settings.%s is required with %s: the program checks the tokens of %s by both", needed, t.named(platform.settings[first]), platform.tokens)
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
	if issuers := value(envoyLoginPodIssuer); issuers != "" {
		for i, entry := range strings.Split(issuers, ",") {
			issuer := strings.TrimSpace(entry)
			if name, address, named := strings.Cut(issuer, "="); named && !strings.Contains(name, ":") {
				issuer = address
			}
			if err := checkLoginIssuer("settings", fmt.Sprintf("%s entry %d", t.named(envoyLoginPodIssuer), i+1), issuer); err != nil {
				return err
			}
		}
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

func (c EnvoyLoginConfig) database() EnvoyLoginSetting {
	setting := EnvoyLoginSetting{Name: "BROKER_NATS_LOGIN_DATABASE_URL", Value: c.DatabaseURL}
	if c.DatabaseURL == "" {
		setting.SecretEntry = envoyLoginDatabaseEntry
	}
	return setting
}

func (t EnvoyLoginHubTokens) audience() string {
	switch {
	case t.AWS != nil:
		return t.AWS.Audience
	case t.Kubernetes != nil:
		return t.Kubernetes.Audience
	}
	return ""
}

func (t EnvoyLoginHubTokens) settings() []EnvoyLoginSetting {
	if t.AWS != nil {
		return []EnvoyLoginSetting{
			{Name: envoyLoginAWSHub, Value: t.AWS.Audience},
			{Name: envoyLoginAWSIssuer, Value: t.AWS.Issuer},
		}
	}
	return []EnvoyLoginSetting{{Name: envoyLoginPodHub, Value: t.audience()}}
}

func (t EnvoyLoginHubTokens) inputs() map[string]string {
	if t.AWS != nil {
		return map[string]string{envoyLoginAWSHub: "natsAudience", envoyLoginAWSIssuer: "awsOidcIssuer"}
	}
	return map[string]string{envoyLoginPodHub: "natsAudience"}
}

func (t EnvoyLoginHubTokens) check() error {
	if (t.Kubernetes == nil) == (t.AWS == nil) {
		return InputErrorf("natsAudience", "natsAudience is the audience of one platform's tokens: give those of Kubernetes or those of AWS")
	}
	if err := checkLoginAudience("natsAudience", t.audience()); err != nil {
		return err
	}
	if t.AWS != nil {
		return checkLoginIssuer("awsOidcIssuer", "awsOidcIssuer", t.AWS.Issuer)
	}
	return nil
}

func (c EnvoyLoginConfig) tokens() []EnvoyLoginToken {
	hub := EnvoyLoginToken{Setting: EnvNATSServiceTokenFile, File: "nats-token", Audience: c.HubTokens.audience()}
	if c.Cipher == nil {
		return []EnvoyLoginToken{hub, {Setting: envoyLoginTokenSetting, File: "sign-in-token", Audience: c.SignInService.Audience}}
	}
	return []EnvoyLoginToken{
		hub,
		{Setting: envoyLoginTokenSetting, File: "cipher-token", Audience: c.Cipher.Audience},
		{Setting: envoyLoginTradeSetting, File: "exchange-token", Audience: c.Cipher.ExchangeAudience},
	}
}

func (c EnvoyLoginConfig) seededInput() (string, bool) {
	type field struct{ input, value string }
	fields := []field{
		{"name", c.Name}, {"image", c.Image}, {"cpu", c.CPU}, {"memory", c.Memory}, {"natsAudience", c.HubTokens.audience()}, {"databaseUrl", c.DatabaseURL}, {"databaseId", c.DatabaseID},
		{"authCallout.issuer", c.AuthCallout.Issuer}, {"authCallout.xkey", c.AuthCallout.XKey}, {"authCallout.serviceUser", c.AuthCallout.ServiceUser},
		{"loginUser.name", c.LoginUser.Name}, {"loginUser.nkey", c.LoginUser.NKey},
	}
	if s := c.HubTokens.AWS; s != nil {
		fields = append(fields, field{"awsOidcIssuer", s.Issuer})
	}
	if s := c.Cipher; s != nil {
		fields = append(fields, field{"cipher.url", s.URL}, field{"cipher.publicUrl", s.PublicURL},
			field{"cipher.audience", s.Audience}, field{"cipher.exchangeAudience", s.ExchangeAudience})
		for _, account := range s.Accounts {
			fields = append(fields, field{"cipher.accounts", account})
		}
	}
	if s := c.SignInService; s != nil {
		fields = append(fields, field{"signInService.url", s.URL}, field{"signInService.audience", s.Audience})
	}
	for _, f := range fields {
		if bus.HoldsSeed(f.value) {
			return f.input, true
		}
	}
	return "", false
}

func (c EnvoyLoginConfig) check() error {
	if input, ok := c.seededInput(); ok {
		return InputErrorf(input, "%w", SeedRefusal(input))
	}
	if c.Replicas != nil && (*c.Replicas < 1 || *c.Replicas > envoyLoginMaxReplicas) {
		return InputErrorf("replicas", "replicas %d must be between 1 and %d: each copy keeps connections of its own open at the login's database", *c.Replicas, envoyLoginMaxReplicas)
	}
	if c.CPU == "" {
		return InputErrorf("cpu", "cpu is empty: give the processors of one copy")
	}
	if c.Memory == "" {
		return InputErrorf("memory", "memory is empty: give the memory of one copy")
	}
	if err := c.HubTokens.check(); err != nil {
		return err
	}
	if err := checkLoginDatabase(c.DatabaseURL); err != nil {
		return err
	}
	if c.DatabaseID != "" && !envoyLoginDatabaseID.MatchString(c.DatabaseID) {
		return InputErrorf("databaseId", "databaseId %q must be the id of the login's database as Cipher or envoy-login migrate writes it: a UUID in lower case, with its four hyphens", c.DatabaseID)
	}
	switch {
	case !isPublicKey(c.AuthCallout.Issuer, nkeys.PrefixByteAccount):
		return InputErrorf("authCallout.issuer", "authCallout.issuer is not an account public key (A and 55 base32 characters with a valid checksum): give the authCallout that the hub has")
	case !isPublicKey(c.AuthCallout.XKey, nkeys.PrefixByteCurve):
		return InputErrorf("authCallout.xkey", "authCallout.xkey is not a curve public key (X and 55 base32 characters with a valid checksum): give the authCallout that the hub has")
	case c.AuthCallout.ServiceUser == "":
		return InputErrorf("authCallout.serviceUser", "authCallout.serviceUser is required: give the authCallout that the hub has")
	case c.LoginUser.Name != c.AuthCallout.ServiceUser:
		return InputErrorf("loginUser", "loginUser %q is not authCallout.serviceUser %q: give the entry of the hub's users that has this name", c.LoginUser.Name, c.AuthCallout.ServiceUser)
	case !IsUserPublicKey(c.LoginUser.NKey):
		return InputErrorf("loginUser.nkey", "loginUser.nkey is not a user public key (U and 55 base32 characters with a valid checksum): give the entry of the hub's users that authCallout.serviceUser names")
	case c.Cipher != nil && c.SignInService != nil:
		return InputErrorf("signInService", "cipher and signInService are both set: the program asks one service about tokens, so give one of them")
	case c.Cipher != nil:
		return c.checkCipher()
	case c.SignInService != nil:
		if err := checkLoginAddress("signInService.url", c.SignInService.URL); err != nil {
			return err
		}
		return c.checkOtherAudience("signInService.audience", c.SignInService.Audience)
	}
	return InputErrorf("cipher", "cipher or signInService is required: the program asks one of them about each token")
}

func (c EnvoyLoginConfig) checkCipher() error {
	s := c.Cipher
	if err := checkLoginAddress("cipher.url", s.URL); err != nil {
		return err
	}
	if err := checkLoginAddress("cipher.publicUrl", s.PublicURL); err != nil {
		return err
	}
	if err := c.checkOtherAudience("cipher.audience", s.Audience); err != nil {
		return err
	}
	if err := c.checkOtherAudience("cipher.exchangeAudience", s.ExchangeAudience); err != nil {
		return err
	}
	if s.ExchangeAudience == s.Audience {
		return InputErrorf("cipher.exchangeAudience", "cipher.exchangeAudience is cipher.audience too, and Cipher takes no audience for both a question and a trade")
	}
	if len(s.Accounts) == 0 {
		return InputErrorf("cipher.accounts", "cipher.accounts needs at least one account: Cipher asks the program for the path of each session")
	}
	for i, account := range s.Accounts {
		if account == "" || holdsSpace(account) {
			return InputErrorf("cipher.accounts", "cipher.accounts[%d] must be one account, without whitespace", i)
		}
	}
	if c.DatabaseID == "" {
		return InputErrorf("databaseId", "databaseId is required with cipher: Cipher writes the id of the login's database into its log at each start")
	}
	return nil
}

func holdsSpace(value string) bool {
	return strings.ContainsFunc(value, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) })
}

func checkLoginAudience(input, audience string) error {
	switch {
	case audience == "":
		return InputErrorf(input, "%s is required: the program proves itself with a token made for this audience", input)
	case holdsSpace(audience):
		return InputErrorf(input, "%s holds whitespace or a control character", input)
	}
	return nil
}

func (c EnvoyLoginConfig) checkOtherAudience(input, audience string) error {
	if err := checkLoginAudience(input, audience); err != nil {
		return err
	}
	if audience == c.HubTokens.audience() {
		return InputErrorf(input, "%s is natsAudience too: whoever gets such a token from the program could sign in to the hub with it", input)
	}
	return nil
}

func isLoginAddress(address string, schemes ...string) bool {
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
		return InputErrorf(input, "%s must be an https address without a credential, a query or a fragment (not echoed): the program takes from it the keys by which it checks a token", name)
	}
	return nil
}

func checkLoginDatabase(address string) error {
	if address == "" {
		return nil
	}
	parsed, err := url.Parse(address)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") || parsed.Hostname() == "" || holdsSpace(address) {
		return InputErrorf("databaseUrl", "databaseUrl must be a postgres:// address with a host (not echoed)")
	}
	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return InputErrorf("databaseUrl", "databaseUrl has a query that cannot be read (not echoed): write a ; as %%3B and a %% as %%25")
	}
	if _, password := parsed.User.Password(); password || query.Has("password") || query.Has("sslpassword") {
		return InputErrorf("databaseUrl", "databaseUrl holds a password (not echoed), and it becomes a plain setting: give an address without one")
	}
	if natsurl.UserinfoPastHost(parsed) {
		return InputErrorf("databaseUrl", "databaseUrl has an @ behind its host (not echoed), as it does where a password holds a /, a ? or a #: give an address without a password. Any other @ can stand only in the query, as %%40")
	}
	if strings.Contains(address, "#") {
		return InputErrorf("databaseUrl", "databaseUrl has a # (not echoed), and what stands behind it can be a password: give an address without a password, and write any other # as %%23")
	}
	return nil
}

func checkLoginSets(natsURLs, nativeURLs []string) error {
	server := func(address string) string {
		parsed, err := url.Parse(address)
		if err != nil {
			return address
		}
		port := cmp.Or(parsed.Port(), map[string]string{"ws": "80", "wss": "443"}[parsed.Scheme], "4222")
		return net.JoinHostPort(strings.ToLower(parsed.Hostname()), port)
	}
	var first []string
	for _, address := range natsurl.Named(natsURLs) {
		first = append(first, server(address))
	}
	for i, address := range natsurl.Named(nativeURLs) {
		if slices.Contains(first, server(address)) {
			return InputErrorf("nativeNatsUrls", "nativeNatsUrls[%d] is a server of natsUrls too, and a copy does not start with it: name each server in the list of its own set alone", i)
		}
	}
	return nil
}

func checkLoginServers(input, setting string, urls []string) error {
	if err := checkNATSURLs(input, setting, urls); err != nil {
		return err
	}
	for i, server := range urls {
		if holdsSpace(server) || strings.ContainsAny(server, "@?#") {
			return InputErrorf(input, "%s[%d] holds whitespace, a credential, a query or a fragment (not echoed): the program signs in with its own key, so give the address alone", input, i)
		}
	}
	if _, position, reason := natsurl.CheckEntries(urls); reason != "" {
		return InputErrorf(input, "%s[%d]: %s", input, position-1, reason)
	}
	return nil
}
