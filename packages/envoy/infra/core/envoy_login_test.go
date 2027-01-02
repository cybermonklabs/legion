package core_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/internal/logintest"
	"github.com/sjawhar/envoy/internal/envoylogin/settingnames"
)

const (
	loginImage      = "example.invalid/envoy@sha256:6666666666666666666666666666666666666666666666666666666666666666"
	loginHubURL     = "nats://example-nats.envoy.svc.cluster.local:4222"
	loginNativeURL  = "nats://example-mailboxes.envoy.svc.cluster.local:4222"
	loginDatabaseID = "0f5e3c52-6a0b-4e0e-9a5e-2f1c6f0f7a11"
	loginPodIssuer  = "https://cluster.example.invalid"
	loginTwoIssuers = "first=" + loginPodIssuer + ",second=https://second.example.invalid"
	loginCut        = "connection-cut/-/*=system:serviceaccount:envoy:example-login"
	loginAWSIssuer  = "https://0a1b2c3d-1111-4222-8333-444455556666.tokens.sts.global.api.aws"
	loginAWSAddress = "postgres://example_login@example-login.example.invalid:5432/example?sslmode=verify-full"
)

func loginFiles() core.EnvoyLoginFiles {
	return core.EnvoyLoginFiles{
		SeedDir: "/seeds", ProgramRecords: "/records/program-records.json",
		TokenPath: func(token core.EnvoyLoginToken) string { return "/tokens/" + token.File + "/token" },
	}
}

func loginWithCipher() core.EnvoyLoginConfig {
	return core.EnvoyLoginConfig{
		Name: "example", Image: loginImage, CPU: "2", Memory: "2Gi",
		HubTokens:   core.EnvoyLoginHubTokens{Kubernetes: &core.EnvoyLoginKubernetesTokens{Audience: "example-nats"}},
		AuthCallout: core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
		LoginUser:   core.User{Name: "example-auth", NKey: readmePublicKey},
		Cipher: &core.EnvoyLoginCipher{
			URL: "http://example-cipher.envoy.svc.cluster.local:13380", PublicURL: "https://cipher.example.invalid",
			Audience: "example-cipher", ExchangeAudience: "example-exchange",
			Accounts: []string{"system:serviceaccount:envoy:example-cipher", "system:serviceaccount:other:example-cipher"},
		},
		DatabaseID: loginDatabaseID,
	}
}

func loginWithoutCipher() core.EnvoyLoginConfig {
	c := loginWithCipher()
	c.Cipher, c.DatabaseID = nil, ""
	c.SignInService = &core.EnvoyLoginSignInService{URL: "https://sign-in.example.invalid", Audience: "example-sign-in"}
	return c
}

func loginOnAWS() core.EnvoyLoginConfig {
	c := loginWithoutCipher()
	c.HubTokens = core.EnvoyLoginHubTokens{AWS: &core.EnvoyLoginAWSTokens{Audience: "example-nats-on-aws", Issuer: loginAWSIssuer}}
	c.DatabaseURL = loginAWSAddress
	return c
}

func loginWithCipherOnAWS() core.EnvoyLoginConfig {
	c := loginWithCipher()
	c.HubTokens, c.DatabaseURL = loginOnAWS().HubTokens, loginAWSAddress
	return c
}

func loginSettingsOnAWS(more map[string]string) map[string]string {
	settings := map[string]string{
		"BROKER_NATS_LEGION_PROJECTS":      "EXAMPLE",
		"BROKER_NATS_LISTENER_MACHINE_IDS": "example-listener",
	}
	maps.Copy(settings, more)
	return settings
}

func loginSettings(more map[string]string) map[string]string {
	settings := loginSettingsOnAWS(map[string]string{
		"BROKER_K8S_OIDC_ISSUER": loginPodIssuer, "BROKER_K8S_OIDC_AUDIENCE": "example-login",
	})
	maps.Copy(settings, more)
	return settings
}

func loginSettingsOfBothPlatforms() map[string]string {
	return loginSettings(map[string]string{"BROKER_AWS_OIDC_ISSUER": loginAWSIssuer, "BROKER_NATS_AWS_AUDIENCE": "example-nats-on-aws"})
}

func loginSettingsWithout(name string) map[string]string {
	settings := loginSettings(nil)
	delete(settings, name)
	return settings
}

func loginLines(env []core.EnvoyLoginSetting) []string {
	lines := make([]string, 0, len(env))
	for _, setting := range env {
		if setting.SecretEntry != "" {
			lines = append(lines, setting.Name+" from "+setting.SecretEntry)
			continue
		}
		lines = append(lines, setting.Name+"="+setting.Value)
	}
	slices.Sort(lines)
	return lines
}

type loginSetup struct {
	name     string
	config   core.EnvoyLoginConfig
	native   []string
	settings map[string]string
}

func loginSetups() []loginSetup {
	known := loginWithoutCipher()
	known.DatabaseID = loginDatabaseID
	return []loginSetup{
		{name: "with Cipher on one set of servers", config: loginWithCipher(), settings: loginSettings(nil)},
		{
			name: "with Cipher on two sets of servers", config: loginWithCipher(), native: []string{loginNativeURL},
			settings: loginSettings(map[string]string{
				"BROKER_NATS_SERVER_NAMES": "example-nats-0", "BROKER_NATIVE_NATS_SERVER_NAMES": "example-mailboxes-0", "BROKER_NATS_SERVICES": loginCut,
			}),
		},
		{name: "without Cipher", config: loginWithoutCipher(), settings: loginSettings(nil)},
		{
			name: "without Cipher on two clusters", config: loginWithoutCipher(),
			settings: loginSettings(map[string]string{"BROKER_K8S_OIDC_ISSUER": loginTwoIssuers}),
		},
		{name: "without Cipher and with the database's id", config: known, settings: loginSettings(nil)},
		{name: "without Cipher on AWS", config: loginOnAWS(), settings: loginSettingsOnAWS(nil)},
		{
			name: "with Cipher, and the roles of AWS sign in too", config: loginWithCipher(),
			settings: loginSettingsOfBothPlatforms(),
		},
		{
			name: "without Cipher on AWS, and the accounts of a cluster sign in too", config: loginOnAWS(),
			settings: loginSettings(map[string]string{"BROKER_NATS_K8S_AUDIENCE": "example-nats"}),
		},
	}
}

func TestEachLoginSetupGivesItsSettings(t *testing.T) {
	t.Parallel()
	always := []string{
		"BROKER_NATS_ISSUER_SEED_FILE=/seeds/account.nk",
		"BROKER_NATS_LEGION_PROJECTS=EXAMPLE",
		"BROKER_NATS_LISTENER_MACHINE_IDS=example-listener",
		"BROKER_NATS_PROGRAM_RECORDS_FILE=/records/program-records.json",
		"BROKER_NATS_SEED_FILE=/seeds/callout.nk",
		"BROKER_NATS_URLS=" + loginHubURL,
		"BROKER_NATS_XKEY_SEED_FILE=/seeds/xkey.nk",
		"ENVOY_LOGIN_HUB_KEYS=user=" + readmePublicKey + ",issuer=" + calloutIssuer + ",xkey=" + calloutXKey,
		"ENVOY_LOGIN_LISTEN_ADDR=0.0.0.0:13390",
		"ENVOY_LOGIN_METRICS_LISTEN_ADDR=0.0.0.0:13392",
		"ENVOY_LOGIN_MODE=answer",
		"NATS_SERVICE_TOKEN_FILE=/tokens/nats-token/token",
	}
	pods := []string{"BROKER_K8S_OIDC_AUDIENCE=example-login", "BROKER_K8S_OIDC_ISSUER=" + loginPodIssuer, "BROKER_NATS_K8S_AUDIENCE=example-nats"}
	cluster := append([]string{"BROKER_NATS_LOGIN_DATABASE_URL from database-url"}, pods...)
	aws := []string{
		"BROKER_AWS_OIDC_ISSUER=" + loginAWSIssuer, "BROKER_NATS_AWS_AUDIENCE=example-nats-on-aws", "BROKER_NATS_LOGIN_DATABASE_URL=" + loginAWSAddress,
	}
	cipher := []string{
		"ENVOY_LOGIN_CIPHER_ACCOUNTS=system:serviceaccount:envoy:example-cipher system:serviceaccount:other:example-cipher",
		"ENVOY_LOGIN_CIPHER_PUBLIC_URL=https://cipher.example.invalid",
		"ENVOY_LOGIN_CIPHER_TOKEN_FILE=/tokens/cipher-token/token",
		"ENVOY_LOGIN_CIPHER_URL=http://example-cipher.envoy.svc.cluster.local:13380",
		"ENVOY_LOGIN_DATABASE_ID=" + loginDatabaseID,
		"ENVOY_LOGIN_EXCHANGE_TOKEN_FILE=/tokens/exchange-token/token",
	}
	signIn := []string{
		"ENVOY_LOGIN_CIPHER_TOKEN_FILE=/tokens/sign-in-token/token",
		"ENVOY_LOGIN_CIPHER_URL=https://sign-in.example.invalid",
		"ENVOY_LOGIN_WITHOUT_CIPHER=true",
	}
	const withoutCut = "ENVOY_LOGIN_WITHOUT_CUT=true"
	lines := map[string][]string{
		"with Cipher on one set of servers": slices.Concat(cluster, cipher, []string{withoutCut}),
		"with Cipher on two sets of servers": slices.Concat(cluster, cipher, []string{
			"BROKER_NATIVE_NATS_SERVER_NAMES=example-mailboxes-0", "BROKER_NATIVE_NATS_URLS=" + loginNativeURL, "BROKER_NATS_SERVER_NAMES=example-nats-0",
			"BROKER_NATS_SERVICES=" + loginCut,
		}),
		"without Cipher": slices.Concat(cluster, signIn, []string{withoutCut}),
		"without Cipher on two clusters": slices.Concat(signIn, []string{
			withoutCut, "BROKER_NATS_LOGIN_DATABASE_URL from database-url", "BROKER_K8S_OIDC_AUDIENCE=example-login", "BROKER_K8S_OIDC_ISSUER=" + loginTwoIssuers, "BROKER_NATS_K8S_AUDIENCE=example-nats",
		}),
		"without Cipher and with the database's id":                        slices.Concat(cluster, signIn, []string{withoutCut, "ENVOY_LOGIN_DATABASE_ID=" + loginDatabaseID}),
		"without Cipher on AWS":                                            slices.Concat(aws, signIn, []string{withoutCut}),
		"with Cipher, and the roles of AWS sign in too":                    slices.Concat(cluster, cipher, []string{withoutCut, "BROKER_AWS_OIDC_ISSUER=" + loginAWSIssuer, "BROKER_NATS_AWS_AUDIENCE=example-nats-on-aws"}),
		"without Cipher on AWS, and the accounts of a cluster sign in too": slices.Concat(aws, signIn, pods, []string{withoutCut}),
	}
	for _, setup := range loginSetups() {
		t.Run(setup.name, func(t *testing.T) {
			more, listed := lines[setup.name]
			require.True(t, listed, "this setup has no lines above")
			w, err := setup.config.Workload()
			require.NoError(t, err)
			env, err := w.Env([]string{loginHubURL}, setup.native, setup.settings, loginFiles())
			require.NoError(t, err)
			require.Equal(t, slices.Sorted(slices.Values(slices.Concat(always, more))), loginLines(env))
		})
	}
}

func TestEachLoginSetupIsOneThatTheProgramReads(t *testing.T) {
	t.Parallel()
	for _, setup := range loginSetups() {
		t.Run(setup.name, func(t *testing.T) {
			w, err := setup.config.Workload()
			require.NoError(t, err)
			env, err := w.Env([]string{loginHubURL}, setup.native, setup.settings, loginFiles())
			require.NoError(t, err)
			values := map[string]string{}
			for _, setting := range env {
				values[setting.Name] = setting.Value
				if setting.SecretEntry != "" {
					values[setting.Name] = loginAWSAddress
				}
			}
			require.NoError(t, logintest.Refusal(t, values))
		})
	}
}

func TestALoginSetupSaysThatItEndsNoConnection(t *testing.T) {
	t.Parallel()
	w, err := loginWithCipher().Workload()
	require.NoError(t, err)
	for _, native := range []bool{false, true} {
		require.Contains(t, w.CutWarning([]string{"BROKER_NATS_SERVICES"}, native), "settings.BROKER_NATS_SERVER_NAMES is not given, so this login ends no connection at the hub.")
		require.Empty(t, w.CutWarning([]string{"BROKER_NATS_SERVER_NAMES", "BROKER_NATIVE_NATS_SERVER_NAMES"}, native))
	}
	require.Empty(t, w.CutWarning([]string{"BROKER_NATS_SERVER_NAMES"}, false))
	require.Contains(t, w.CutWarning([]string{"BROKER_NATS_SERVER_NAMES"}, true), "settings.BROKER_NATIVE_NATS_SERVER_NAMES is not given, so this login ends no connection at a server of nativeNatsUrls.")
}

func TestALoginSetupWritesAnAddressWithoutAPasswordAsASetting(t *testing.T) {
	t.Parallel()
	c := loginWithoutCipher()
	c.DatabaseURL = loginAWSAddress
	w, err := c.Workload()
	require.NoError(t, err)
	env, err := w.Env([]string{loginHubURL}, nil, loginSettings(nil), loginFiles())
	require.NoError(t, err)
	_, migration := w.Migration()
	for name, settings := range map[string][]core.EnvoyLoginSetting{"a copy": env, "the tables": migration} {
		require.Contains(t, settings, core.EnvoyLoginSetting{Name: "BROKER_NATS_LOGIN_DATABASE_URL", Value: loginAWSAddress}, name)
		for _, setting := range settings {
			require.Empty(t, setting.SecretEntry, "%s: %s needs an entry of the Secret", name, setting.Name)
		}
	}
}

func TestALoginSetupWithDispatchNeedsTheProgramRecords(t *testing.T) {
	t.Parallel()
	w, err := loginWithCipher().Workload()
	require.NoError(t, err)
	files := loginFiles()
	files.ProgramRecords = ""
	const listener = "dispatch-listener/example/*=system:serviceaccount:envoy:example-listener"
	env, err := w.Env([]string{loginHubURL}, nil, loginSettings(map[string]string{"BROKER_NATS_SERVICES": listener}), files)
	require.NoError(t, err)
	require.NotContains(t, strings.Join(loginLines(env), "\n"), "BROKER_NATS_PROGRAM_RECORDS_FILE")
	services := loginSettings(map[string]string{"BROKER_NATS_SERVICES": listener + "\n  dispatch/example/*=system:serviceaccount:envoy:example"})
	_, err = w.Env([]string{loginHubURL}, nil, services, files)
	requireInputError(t, err, "programRecords", `programRecords is required with the entry "dispatch/example/*=system:serviceaccount:envoy:example" of settings.BROKER_NATS_SERVICES`)
	_, err = w.Env([]string{loginHubURL}, nil, services, loginFiles())
	require.NoError(t, err)
}

func TestALoginSetupRollsOutOneCopyAtATime(t *testing.T) {
	t.Parallel()
	w, err := loginWithCipher().Workload()
	require.NoError(t, err)
	require.Equal(t, "example-login", w.Name, "the name of the Deployment and of its account")
	require.Equal(t, loginImage, w.Image)
	require.Equal(t, 3, w.Replicas, "the copies")
	require.Equal(t, []string{"2", "2Gi"}, []string{w.CPU, w.Memory}, "the request and the limit of a copy")
	require.Equal(t, []int{0, 1}, []int{w.MaxUnavailable, w.MaxSurge}, "how many copies a rollout may take away and add")
	require.Equal(t, []int{13390, 13392}, []int{w.RoutesPort, w.HealthPort}, "the ports of the routes and of the health")
	require.Equal(t, 30, w.GraceSeconds, "the grace of a pod")
	require.Equal(t, 30, w.SettleSeconds, "how long a new copy is ready before it counts")

	c := loginWithCipher()
	c.Replicas, c.CPU, c.Memory = ptr(1), "3", "4Gi"
	w, err = c.Workload()
	require.NoError(t, err)
	require.Equal(t, 1, w.Replicas)
	require.Equal(t, []string{"3", "4Gi"}, []string{w.CPU, w.Memory})
}

func TestALoginSetupHasATokenForEachWhoChecksOne(t *testing.T) {
	t.Parallel()
	for _, setup := range []struct {
		name   string
		config core.EnvoyLoginConfig
		tokens map[string]string
	}{
		{"with Cipher", loginWithCipher(), map[string]string{"nats-token": "example-nats", "cipher-token": "example-cipher", "exchange-token": "example-exchange"}},
		{"without Cipher", loginWithoutCipher(), map[string]string{"nats-token": "example-nats", "sign-in-token": "example-sign-in"}},
		{"without Cipher on AWS", loginOnAWS(), map[string]string{"nats-token": "example-nats-on-aws", "sign-in-token": "example-sign-in"}},
	} {
		t.Run(setup.name, func(t *testing.T) {
			w, err := setup.config.Workload()
			require.NoError(t, err)
			tokens := map[string]string{}
			for _, token := range w.Tokens {
				tokens[token.File] = token.Audience
			}
			require.Equal(t, setup.tokens, tokens, "the audience of each token's file")
		})
	}
}

func TestOnlyASetupWithoutCipherMakesItsTables(t *testing.T) {
	t.Parallel()
	w, err := loginWithoutCipher().Workload()
	require.NoError(t, err)
	command, env := w.Migration()
	require.Equal(t, []string{"envoy-login", "migrate"}, command)
	require.Equal(t, []string{"BROKER_NATS_LOGIN_DATABASE_URL from database-url"}, loginLines(env), "it gets no key")

	w, err = loginWithCipher().Workload()
	require.NoError(t, err)
	command, env = w.Migration()
	require.Empty(t, command, "Cipher makes the tables")
	require.Empty(t, env)
}

func TestALoginSetupCanGiveEverySettingOfTheProgram(t *testing.T) {
	t.Parallel()
	names := settingnames.All()
	require.IsIncreasing(t, names)
	for _, platform := range []struct {
		name     string
		setups   []core.EnvoyLoginConfig
		settings func(more map[string]string) map[string]string
	}{
		{"Kubernetes", []core.EnvoyLoginConfig{loginWithCipher(), loginWithoutCipher()}, func(more map[string]string) map[string]string {
			settings := loginSettingsOfBothPlatforms()
			maps.Copy(settings, more)
			return settings
		}},
		{"AWS", []core.EnvoyLoginConfig{loginWithCipherOnAWS(), loginOnAWS()}, func(more map[string]string) map[string]string {
			settings := loginSettings(map[string]string{"BROKER_NATS_K8S_AUDIENCE": "example-nats"})
			maps.Copy(settings, more)
			return settings
		}},
	} {
		t.Run(platform.name, func(t *testing.T) {
			t.Parallel()
			written := map[string]bool{}
			for _, config := range platform.setups {
				w, err := config.Workload()
				require.NoError(t, err)
				env, err := w.Env([]string{loginHubURL}, []string{loginNativeURL}, platform.settings(nil), loginFiles())
				require.NoError(t, err)
				for _, setting := range env {
					written[setting.Name] = true
				}
			}
			for name := range platform.settings(nil) {
				delete(written, name)
			}
			w, err := platform.setups[0].Workload()
			require.NoError(t, err)
			for _, name := range names {
				if name == "BROKER_NATS_LOGIN_URL" {
					continue
				}
				given := slices.Collect(maps.Keys(platform.settings(map[string]string{name: ""})))
				taken := w.CheckSettings(given) == nil
				require.NotEqual(t, written[name], taken, "%s is written by the component (%t) or taken in settings (%t), and never both", name, written[name], taken)
				delete(written, name)
			}
			require.Empty(t, written, "the component writes no setting that the program does not read")
		})
	}
}

func TestALoginSetupRefusesAWrongInputByItsName(t *testing.T) {
	t.Parallel()
	type C = core.EnvoyLoginConfig
	for _, row := range []struct {
		name  string
		edit  func(*C)
		input string
		says  string
	}{
		{"no copy", func(c *C) { c.Replicas = ptr(0) }, "replicas", "replicas 0 must be between 1 and 10"},
		{"more copies than the database has room for", func(c *C) { c.Replicas = ptr(11) }, "replicas", "replicas 11 must be between 1 and 10"},
		{"no processors", func(c *C) { c.CPU = "" }, "cpu", "cpu is empty"},
		{"no memory", func(c *C) { c.Memory = "" }, "memory", "memory is empty"},
		{"no audience for the hub", func(c *C) { c.HubTokens.Kubernetes.Audience = "" }, "natsAudience", "natsAudience is required"},
		{"an audience with a space", func(c *C) { c.HubTokens.Kubernetes.Audience = "example nats" }, "natsAudience", "natsAudience holds whitespace or a control character"},
		{"tokens of no platform", func(c *C) { c.HubTokens.Kubernetes = nil }, "natsAudience", "natsAudience is the audience of one platform's tokens"},
		{"tokens of two platforms", func(c *C) { c.HubTokens.AWS = loginOnAWS().HubTokens.AWS }, "natsAudience", "natsAudience is the audience of one platform's tokens"},
		{"AWS without an audience", func(c *C) { *c = loginOnAWS(); c.HubTokens.AWS.Audience = "" }, "natsAudience", "natsAudience is required"},
		{"AWS without its issuer", func(c *C) { *c = loginOnAWS(); c.HubTokens.AWS.Issuer = "" }, "awsOidcIssuer", "awsOidcIssuer must be an https address"},
		{"AWS with an issuer whose keys anybody can replace", func(c *C) { *c = loginOnAWS(); c.HubTokens.AWS.Issuer = "http://issuer.example.invalid" }, "awsOidcIssuer", "awsOidcIssuer must be an https address"},
		{"a seed as the issuer of AWS", func(c *C) { *c = loginOnAWS(); c.HubTokens.AWS.Issuer = readmeSeed }, "awsOidcIssuer", "awsOidcIssuer holds an nkey seed (not echoed)"},
		{"a database without a host", func(c *C) { c.DatabaseURL = "postgres:///example" }, "databaseUrl", "databaseUrl must be a postgres:// address with a host"},
		{"a database of another kind", func(c *C) { c.DatabaseURL = "https://example.invalid/example" }, "databaseUrl", "databaseUrl must be a postgres:// address with a host"},
		{"a database's address with a password", func(c *C) { c.DatabaseURL = "postgres://example:secret@example.invalid/example" }, "databaseUrl", "databaseUrl holds a password (not echoed)"},
		{"a database's address with a password behind it", func(c *C) { c.DatabaseURL = "postgres://example@example.invalid/example?password=secret" }, "databaseUrl", "databaseUrl holds a password (not echoed)"},
		{"a password with a semicolon behind the address", func(c *C) { c.DatabaseURL = "postgres://example@example.invalid/example?password=secret;more" }, "databaseUrl", "databaseUrl has a query that cannot be read (not echoed)"},
		{"a password with a percent sign behind the address", func(c *C) { c.DatabaseURL = "postgres://example@example.invalid/example?password=secret%zz" }, "databaseUrl", "databaseUrl has a query that cannot be read (not echoed)"},
		{"a password with a slash", func(c *C) { c.DatabaseURL = "postgres://example:/secret@example.invalid/example" }, "databaseUrl", "databaseUrl has an @ behind its host (not echoed)"},
		{"a password with a question mark", func(c *C) { c.DatabaseURL = "postgres://example:12?secret@example.invalid/example" }, "databaseUrl", "databaseUrl has an @ behind its host (not echoed)"},
		{"a password with a hash", func(c *C) { c.DatabaseURL = "postgres://example:#secret@example.invalid/example" }, "databaseUrl", "databaseUrl has an @ behind its host (not echoed)"},
		{"a password behind a hash", func(c *C) {
			c.DatabaseURL = "postgres://example@example.invalid/example?application_name=ops#1&password=secret"
		}, "databaseUrl", "databaseUrl has a # (not echoed)"},
		{"an at sign in the database's name", func(c *C) { c.DatabaseURL = "postgres://example@example.invalid/ex%40mple" }, "databaseUrl", "Any other @ can stand only in the query, as %40"},
		{"a database's id of another form", func(c *C) { c.DatabaseID = strings.ToUpper(loginDatabaseID) }, "databaseId", "must be the id of the login's database"},
		{"a name as the database's id", func(c *C) { *c = loginWithoutCipher(); c.DatabaseID = "example" }, "databaseId", `databaseId "example" must be the id of the login's database`},
		{"no issuer", func(c *C) { c.AuthCallout.Issuer = "" }, "authCallout.issuer", "authCallout.issuer is not an account public key"},
		{"a user's key as the issuer", func(c *C) { c.AuthCallout.Issuer = readmePublicKey }, "authCallout.issuer", "authCallout.issuer is not an account public key"},
		{"an account's key as the xkey", func(c *C) { c.AuthCallout.XKey = calloutIssuer }, "authCallout.xkey", "authCallout.xkey is not a curve public key"},
		{"another user than the hub's", func(c *C) { c.LoginUser.Name = "example-other" }, "loginUser", `loginUser "example-other" is not authCallout.serviceUser "example-auth"`},
		{"no name of the login user", func(c *C) { c.LoginUser.Name, c.AuthCallout.ServiceUser = "", "" }, "authCallout.serviceUser", "authCallout.serviceUser is required"},
		{"the login user without its key", func(c *C) { c.LoginUser.NKey = "" }, "loginUser.nkey", "loginUser.nkey is not a user public key"},
		{"a seed as the login user's key", func(c *C) { c.LoginUser.NKey = readmeSeed }, "loginUser.nkey", "loginUser.nkey holds an nkey seed (not echoed)"},
		{"neither Cipher nor a sign-in service", func(c *C) { c.Cipher = nil }, "cipher", "cipher or signInService is required"},
		{"Cipher and a sign-in service", func(c *C) { c.SignInService = loginWithoutCipher().SignInService }, "signInService", "cipher and signInService are both set"},
		{"Cipher without an address", func(c *C) { c.Cipher.URL = "" }, "cipher.url", "cipher.url must be an http or https address"},
		{"Cipher at a hub's address", func(c *C) { c.Cipher.URL = loginHubURL }, "cipher.url", "cipher.url must be an http or https address"},
		{"Cipher's address with a credential", func(c *C) { c.Cipher.URL = "https://someone:secret@cipher.example.invalid" }, "cipher.url", "cipher.url must be an http or https address"},
		{"Cipher without its public address", func(c *C) { c.Cipher.PublicURL = "" }, "cipher.publicUrl", "cipher.publicUrl must be an http or https address"},
		{"Cipher without the audience for a question", func(c *C) { c.Cipher.Audience = "" }, "cipher.audience", "cipher.audience is required"},
		{"Cipher without the audience for the trade", func(c *C) { c.Cipher.ExchangeAudience = "" }, "cipher.exchangeAudience", "cipher.exchangeAudience is required"},
		{"one audience for both", func(c *C) { c.Cipher.ExchangeAudience = c.Cipher.Audience }, "cipher.exchangeAudience", "cipher.exchangeAudience is cipher.audience too"},
		{"the hub's audience for a question to Cipher", func(c *C) { c.Cipher.Audience = "example-nats" }, "cipher.audience", "cipher.audience is natsAudience too"},
		{"the hub's audience for the trade", func(c *C) { c.Cipher.ExchangeAudience = "example-nats" }, "cipher.exchangeAudience", "cipher.exchangeAudience is natsAudience too"},
		{"the hub's audience for the sign-in service", func(c *C) { *c = loginWithoutCipher(); c.SignInService.Audience = "example-nats" }, "signInService.audience", "signInService.audience is natsAudience too"},
		{"Cipher without an account", func(c *C) { c.Cipher.Accounts = nil }, "cipher.accounts", "cipher.accounts needs at least one account"},
		{"two accounts in one", func(c *C) { c.Cipher.Accounts = []string{"example-one example-two"} }, "cipher.accounts", "cipher.accounts[0] must be one account"},
		{"a seed as an account", func(c *C) { c.Cipher.Accounts = []string{readmeSeed} }, "cipher.accounts", "cipher.accounts holds an nkey seed (not echoed)"},
		{"Cipher without the database's id", func(c *C) { c.DatabaseID = "" }, "databaseId", "databaseId is required with cipher"},
		{"a sign-in service without an address", func(c *C) { *c = loginWithoutCipher(); c.SignInService.URL = "" }, "signInService.url", "signInService.url must be an http or https address"},
		{"a sign-in service without an audience", func(c *C) { *c = loginWithoutCipher(); c.SignInService.Audience = "" }, "signInService.audience", "signInService.audience is required"},
	} {
		t.Run(row.name, func(t *testing.T) {
			c := loginWithCipher()
			row.edit(&c)
			_, err := c.Workload()
			requireInputError(t, err, row.input, row.says)
			require.NotContains(t, err.Error(), readmeSeed)
			require.NotContains(t, strings.ToLower(err.Error()), "secret")
		})
	}
}

func TestALoginSetupRefusesAWrongSettingByItsName(t *testing.T) {
	t.Parallel()
	type row struct {
		name     string
		settings map[string]string
		says     string
	}
	for _, platform := range []struct {
		name   string
		config core.EnvoyLoginConfig
		rows   []row
	}{
		{"Kubernetes", loginWithCipher(), []row{
			{"one that the program does not know", loginSettings(map[string]string{"BROKER_DATABASE_URL": "example"}), "settings.BROKER_DATABASE_URL is no setting of envoy-login"},
			{"one that an input gives", loginSettings(map[string]string{"BROKER_NATS_URLS": loginHubURL}), "settings.BROKER_NATS_URLS: the component writes this setting from natsUrls"},
			{"the audience of its own platform", loginSettings(map[string]string{"BROKER_NATS_K8S_AUDIENCE": "example"}), "settings.BROKER_NATS_K8S_AUDIENCE: the component writes this setting from natsAudience"},
			{"one that no input gives", loginSettings(map[string]string{"ENVOY_LOGIN_MODE": "judge"}), "settings.ENVOY_LOGIN_MODE: the component writes this setting itself"},
			{"Cipher's address of the program", loginSettings(map[string]string{"BROKER_NATS_LOGIN_URL": "http://example.invalid"}), "settings.BROKER_NATS_LOGIN_URL is a setting of Cipher's"},
			{"the path of a file that an input gives", loginSettings(map[string]string{"BROKER_NATS_PROGRAM_RECORDS_FILE": "/etc/example/records.json"}), "settings.BROKER_NATS_PROGRAM_RECORDS_FILE: the component writes this setting from programRecords"},
			{"a seed as a value", loginSettings(map[string]string{"BROKER_NATS_SERVICES": readmeSeed}), "settings.BROKER_NATS_SERVICES holds an nkey seed (not echoed)"},
			{"a seed as a name", loginSettings(map[string]string{readmeSeed: "example"}), "a name in settings holds an nkey seed (not echoed)"},
			{"no projects", map[string]string{"BROKER_NATS_LISTENER_MACHINE_IDS": "example-listener"}, "settings.BROKER_NATS_LEGION_PROJECTS is required"},
			{"no listeners", map[string]string{"BROKER_NATS_LEGION_PROJECTS": "EXAMPLE"}, "settings.BROKER_NATS_LISTENER_MACHINE_IDS is required"},
			{"no issuer of the cluster", loginSettingsWithout("BROKER_K8S_OIDC_ISSUER"), "settings.BROKER_K8S_OIDC_ISSUER is required"},
			{"no audience of the program's routes", loginSettingsWithout("BROKER_K8S_OIDC_AUDIENCE"), "settings.BROKER_K8S_OIDC_AUDIENCE is required"},
			{"an empty issuer of the cluster", loginSettings(map[string]string{"BROKER_K8S_OIDC_ISSUER": " "}), "settings.BROKER_K8S_OIDC_ISSUER is required"},
			{"the hub's audience for the program's routes", loginSettings(map[string]string{"BROKER_K8S_OIDC_AUDIENCE": "example-login example-nats"}), "settings.BROKER_K8S_OIDC_AUDIENCE lists natsAudience"},
			{"the names of the servers without the right to end a connection", loginSettings(map[string]string{"BROKER_NATS_SERVER_NAMES": "example-nats-0"}), "settings.BROKER_NATS_SERVER_NAMES needs an entry connection-cut/-/*="},
			{"the right to end a connection without the names of the servers", loginSettings(map[string]string{"BROKER_NATS_SERVICES": loginCut}), `settings.BROKER_NATS_SERVER_NAMES is required with the entry "connection-cut/-/*=`},
			{"whom the broker holds", loginSettings(map[string]string{"BROKER_NATS_HOLD_READ": "true"}), "settings.BROKER_NATS_HOLD_READ is true"},
			{"an empty list of projects", loginSettings(map[string]string{"BROKER_NATS_LEGION_PROJECTS": " "}), "settings.BROKER_NATS_LEGION_PROJECTS is required"},
			{"the audience of AWS roles without their issuer", loginSettings(map[string]string{"BROKER_NATS_AWS_AUDIENCE": "example-nats-on-aws"}), "settings.BROKER_AWS_OIDC_ISSUER is required with settings.BROKER_NATS_AWS_AUDIENCE"},
			{"the issuer of AWS roles without their audience", loginSettings(map[string]string{"BROKER_AWS_OIDC_ISSUER": loginAWSIssuer}), "settings.BROKER_NATS_AWS_AUDIENCE is required with settings.BROKER_AWS_OIDC_ISSUER"},
			{"an issuer of AWS roles whose keys anybody can replace", loginSettings(map[string]string{"BROKER_AWS_OIDC_ISSUER": "http://issuer.example.invalid", "BROKER_NATS_AWS_AUDIENCE": "example-nats-on-aws"}), "settings.BROKER_AWS_OIDC_ISSUER must be an https address"},
			{"an issuer of the cluster whose keys anybody can replace", loginSettings(map[string]string{"BROKER_K8S_OIDC_ISSUER": "http://cluster.example.invalid"}), "settings.BROKER_K8S_OIDC_ISSUER entry 1 must be an https address"},
			{"a second cluster whose keys anybody can replace", loginSettings(map[string]string{"BROKER_K8S_OIDC_ISSUER": "first=" + loginPodIssuer + ", second=http://cluster.example.invalid"}), "settings.BROKER_K8S_OIDC_ISSUER entry 2 must be an https address"},
			{"an empty list of the new servers' names", loginSettings(map[string]string{"BROKER_NATS_SERVER_NAMES": "example-nats-0", "BROKER_NATIVE_NATS_SERVER_NAMES": " ", "BROKER_NATS_SERVICES": loginCut}), "settings.BROKER_NATIVE_NATS_SERVER_NAMES is empty"},
			{"an empty list of the servers' names", loginSettings(map[string]string{"BROKER_NATS_SERVER_NAMES": " "}), "settings.BROKER_NATS_SERVER_NAMES is empty"},
		}},
		{"AWS", loginOnAWS(), []row{
			{"the audience of a cluster without its issuer", loginSettingsOnAWS(map[string]string{"BROKER_NATS_K8S_AUDIENCE": "example-nats"}), "settings.BROKER_K8S_OIDC_ISSUER is required with settings.BROKER_NATS_K8S_AUDIENCE"},
			{"a cluster without its audience for the hub", loginSettings(nil), "settings.BROKER_NATS_K8S_AUDIENCE is required with settings.BROKER_K8S_OIDC_ISSUER"},
			{"one audience of a cluster for the hub and for the program's routes", loginSettings(map[string]string{"BROKER_NATS_K8S_AUDIENCE": "example-login"}), "settings.BROKER_K8S_OIDC_AUDIENCE lists settings.BROKER_NATS_K8S_AUDIENCE"},
		}},
	} {
		w, err := platform.config.Workload()
		require.NoError(t, err)
		for _, row := range platform.rows {
			t.Run(platform.name+"/"+row.name, func(t *testing.T) {
				_, err := w.Env([]string{loginHubURL}, nil, row.settings, loginFiles())
				requireInputError(t, err, "settings", row.says)
				require.NotContains(t, err.Error(), readmeSeed)
			})
		}
	}
}

func TestALoginSetupRefusesAWrongServerByItsInput(t *testing.T) {
	t.Parallel()
	w, err := loginWithCipher().Workload()
	require.NoError(t, err)
	_, err = w.Env(nil, []string{loginNativeURL}, loginSettings(nil), loginFiles())
	requireInputError(t, err, "natsUrls", "natsUrls needs at least one URL")
	for _, same := range []string{loginHubURL, "EXAMPLE-nats.envoy.svc.cluster.local", "tls://example-nats.envoy.svc.cluster.local"} {
		_, err = w.Env([]string{loginHubURL}, []string{loginNativeURL, same}, loginSettings(nil), loginFiles())
		requireInputError(t, err, "nativeNatsUrls", "nativeNatsUrls[1] is a server of natsUrls too")
	}
	for _, row := range []struct{ name, url, says string }{
		{"empty", "", "[1] is empty"},
		{"a seed", "nats://" + readmeSeed + "@example.invalid:4222", "[1] holds an nkey seed (not echoed)"},
		{"a credential", "nats://someone:secret@example.invalid:4222", "[1] holds whitespace, a credential, a query or a fragment (not echoed)"},
		{"a space", "nats://example.invalid:4222 ", "[1] holds whitespace, a credential, a query or a fragment (not echoed)"},
		{"two in one", "nats://a.example.invalid:4222,nats://b.example.invalid:4222", "[1] contains a comma"},
		{"a scheme of another kind", "wss://example.invalid", "[1]: the list mixes websocket"},
	} {
		for input, urls := range map[string][2][]string{
			"natsUrls":       {{loginHubURL, row.url}, nil},
			"nativeNatsUrls": {{loginHubURL}, {loginNativeURL, row.url}},
		} {
			t.Run(row.name+" in "+input, func(t *testing.T) {
				_, err := w.Env(urls[0], urls[1], loginSettings(nil), loginFiles())
				requireInputError(t, err, input, input+row.says)
				require.NotContains(t, strings.ToLower(err.Error()), "secret")
				require.NotContains(t, err.Error(), readmeSeed)
			})
		}
	}
}
