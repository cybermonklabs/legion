"""The rows for points 1 to 9 of the second review of #22914, and two sentences of the code."""
import re

R = '/legion/scratch/tmp/impl/component/tree/packages/envoy/infra/'


def edit(path, pairs):
    text = open(R + path).read()
    for old, new in pairs:
        assert text.count(old) == 1, (path, text.count(old), old[:90])
        text = text.replace(old, new)
    open(R + path, 'w').write(text)


edit('core/envoy_login.go', [
    ('the program checks the tokens of %s by both, and a copy does not start with one alone"', 'the program checks the tokens of %s by both"'),
])
edit('gcp/envoy_login_kube.go', [
    ('the login ends connections with this account, and the hub gives it that right by such an entry alone"', 'the login ends connections with this account, and only such an entry gives it that right"'),
])

T = 'core/envoy_login_test.go'
edit(T, [
    ('''		Name: "example", Image: loginImage,
''', '''		Name: "example", Image: loginImage, CPU: "2", Memory: "2Gi",
'''),
    ('''		DatabaseID: loginDatabaseID, RoutesNamespaces: []string{"envoy"},
''', '''		DatabaseID: loginDatabaseID,
'''),
    ('''	c.Cipher, c.DatabaseID, c.RoutesNamespaces = nil, "", nil
''', '''	c.Cipher, c.DatabaseID = nil, ""
'''),
    ('''func loginSettingsWithout(name string) map[string]string {
''', '''func loginSettingsOfBothPlatforms() map[string]string {
	return loginSettings(map[string]string{"BROKER_AWS_OIDC_ISSUER": loginAWSIssuer, "BROKER_NATS_AWS_AUDIENCE": "example-nats-on-aws"})
}

func loginSettingsWithout(name string) map[string]string {
'''),
    ('''			settings: loginSettings(map[string]string{"BROKER_AWS_OIDC_ISSUER": loginAWSIssuer, "BROKER_NATS_AWS_AUDIENCE": "example-nats-on-aws"}),
''', '''			settings: loginSettingsOfBothPlatforms(),
'''),
    # The pairs of a setup and its lines
    ('''	setups := loginSetups()
	for i, more := range [][]string{
		slices.Concat(cluster, cipher, []string{withoutCut}),
		slices.Concat(cluster, cipher, []string{
''', '''	lines := map[string][]string{
		"with Cipher on one set of servers": slices.Concat(cluster, cipher, []string{withoutCut}),
		"with Cipher on two sets of servers": slices.Concat(cluster, cipher, []string{
'''),
    ('''		slices.Concat(cluster, signIn, []string{withoutCut}),
''', '''		"without Cipher":                            slices.Concat(cluster, signIn, []string{withoutCut}),
'''),
    ('''		slices.Concat(cluster, signIn, []string{withoutCut, "ENVOY_LOGIN_DATABASE_ID=" + loginDatabaseID}),
''', '''		"without Cipher and with the database's id": slices.Concat(cluster, signIn, []string{withoutCut, "ENVOY_LOGIN_DATABASE_ID=" + loginDatabaseID}),
'''),
    ('''		slices.Concat(aws, signIn, []string{withoutCut}),
''', '''		"without Cipher on AWS":                     slices.Concat(aws, signIn, []string{withoutCut}),
'''),
    ('''		slices.Concat(cluster, cipher, []string{withoutCut, "BROKER_AWS''', '''		"with Cipher, and the roles of AWS sign in too": slices.Concat(cluster, cipher, []string{withoutCut, "BROKER_AWS'''),
    ('''		slices.Concat(aws, signIn, pods, []string{withoutCut}),
	} {
		setup := setups[i]
		t.Run(setup.name, func(t *testing.T) {
''', '''		"without Cipher on AWS, and the accounts of a cluster sign in too": slices.Concat(aws, signIn, pods, []string{withoutCut}),
	}
	for _, setup := range loginSetups() {
		t.Run(setup.name, func(t *testing.T) {
			more, listed := lines[setup.name]
			require.True(t, listed, "this setup has no lines above")
'''),
    ('''	c.Replicas, c.CPU, c.Memory = ptr(1), ptr("3"), ptr("4Gi")
''', '''	c.Replicas, c.CPU, c.Memory = ptr(1), "3", "4Gi"
'''),
    # Every setting of the program
    ('''	for platform, setups := range map[string][]core.EnvoyLoginConfig{
		"Kubernetes": {loginWithCipher(), loginWithoutCipher()},
		"AWS":        {loginWithCipherOnAWS(), loginOnAWS()},
	} {
		t.Run(platform, func(t *testing.T) {
			t.Parallel()
			written := map[string]bool{}
			for _, config := range setups {
''', '''	for _, platform := range []struct {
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
'''),
    ('''[]string{loginNativeURL}, loginSettings(nil), loginFiles())
				require.NoError(t, err)
				for _, setting''', '''[]string{loginNativeURL}, platform.settings(nil), loginFiles())
				require.NoError(t, err)
				for _, setting'''),
    ('''			for name := range loginSettings(nil) {
''', '''			for name := range platform.settings(nil) {
'''),
    ('''			w, err := setups[0].Workload()
''', '''			w, err := platform.setups[0].Workload()
'''),
    ('''maps.Keys(loginSettings(map[string]string{name: ""})))''', '''maps.Keys(platform.settings(map[string]string{name: ""})))'''),
    # Wrong inputs
    ('''		{"no audience for the hub", ''', '''		{"no processors", func(c *C) { c.CPU = "" }, "cpu", "cpu is empty"},
		{"no memory", func(c *C) { c.Memory = "" }, "memory", "memory is empty"},
		{"no audience for the hub", '''),
    ('''"awsOidcIssuer", "awsOidcIssuer must be an http or https address"},
''', '''"awsOidcIssuer", "awsOidcIssuer must be an https address"},
		{"AWS with an issuer whose keys anybody can replace", func(c *C) { *c = loginOnAWS(); c.HubTokens.AWS.Issuer = "http://issuer.example.invalid" }, "awsOidcIssuer", "awsOidcIssuer must be an https address"},
'''),
    ('''		{"a password with a slash", ''', '''		{"a password with a semicolon behind the address", func(c *C) { c.DatabaseURL = "postgres://example@example.invalid/example?password=secret;more" }, "databaseUrl", "databaseUrl has a query that cannot be read (not echoed)"},
		{"a password with a percent sign behind the address", func(c *C) { c.DatabaseURL = "postgres://example@example.invalid/example?password=secret%zz" }, "databaseUrl", "databaseUrl has a query that cannot be read (not echoed)"},
		{"a password with a slash", '''),
    ('''		{"Cipher without a namespace at the routes", func(c *C) { c.RoutesNamespaces = nil }, "routesNamespaces", "routesNamespaces is required with cipher"},
''', ''),
    ('''			require.NotContains(t, err.Error(), readmeSeed)
			require.NotContains(t, err.Error(), "secret")
		})
	}
}

func TestALoginSetupRefusesAWrongSettingByItsName''', '''			require.NotContains(t, err.Error(), readmeSeed)
			require.NotContains(t, strings.ToLower(err.Error()), "secret")
		})
	}
}

func TestALoginSetupRefusesAWrongSettingByItsName'''),
    ('''				require.NotContains(t, err.Error(), "secret")
				require.NotContains(t, err.Error(), readmeSeed)
''', '''				require.NotContains(t, strings.ToLower(err.Error()), "secret")
				require.NotContains(t, err.Error(), readmeSeed)
'''),
])

# The settings' table gets a group of rows for each platform.
text = open(R + T).read()
start = text.index('func TestALoginSetupRefusesAWrongSettingByItsName')
end = text.index('func TestALoginSetupRefusesAWrongServerByItsInput')
body = text[start:end]
rows = re.search(r'\n\t\}\{\n(.*?)\n\t\} \{\n', body, re.S).group(1).split('\n')
rows += [
    '\t\t{"the audience of AWS roles without their issuer", loginSettings(map[string]string{"BROKER_NATS_AWS_AUDIENCE": "example-nats-on-aws"}), "settings.BROKER_AWS_OIDC_ISSUER is required with settings.BROKER_NATS_AWS_AUDIENCE"},',
    '\t\t{"the issuer of AWS roles without their audience", loginSettings(map[string]string{"BROKER_AWS_OIDC_ISSUER": loginAWSIssuer}), "settings.BROKER_NATS_AWS_AUDIENCE is required with settings.BROKER_AWS_OIDC_ISSUER"},',
    '\t\t{"an issuer of AWS roles whose keys anybody can replace", loginSettings(map[string]string{"BROKER_AWS_OIDC_ISSUER": "http://issuer.example.invalid", "BROKER_NATS_AWS_AUDIENCE": "example-nats-on-aws"}), "settings.BROKER_AWS_OIDC_ISSUER must be an https address"},',
    '\t\t{"an empty list of the servers\' names", loginSettings(map[string]string{"BROKER_NATS_SERVER_NAMES": " "}), "settings.BROKER_NATS_SERVER_NAMES is empty"},',
]
aws = [
    '\t\t{"the audience of a cluster without its issuer", loginSettingsOnAWS(map[string]string{"BROKER_NATS_K8S_AUDIENCE": "example-nats"}), "settings.BROKER_K8S_OIDC_ISSUER is required with settings.BROKER_NATS_K8S_AUDIENCE"},',
    '\t\t{"a cluster without its audience for the hub", loginSettings(nil), "settings.BROKER_NATS_K8S_AUDIENCE is required with settings.BROKER_K8S_OIDC_ISSUER"},',
    '\t\t{"one audience of a cluster for the hub and for the program\'s routes", loginSettings(map[string]string{"BROKER_NATS_K8S_AUDIENCE": "example-login"}), "settings.BROKER_K8S_OIDC_AUDIENCE lists settings.BROKER_NATS_K8S_AUDIENCE"},',
]
indent = lambda lines: '\n'.join('\t' + line for line in lines)
body = '''func TestALoginSetupRefusesAWrongSettingByItsName(t *testing.T) {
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
''' + indent(rows) + '''
		}},
		{"AWS", loginOnAWS(), []row{
''' + indent(aws) + '''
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

'''
open(R + T, 'w').write(text[:start] + body + text[end:])

edit('gcp/envoy_login_test.go', [
    ('''		{"a setting that the program does not know", ''', '''		{"a seed as a namespace at the routes", func(a *A) { a.RoutesNamespaces = []string{strings.ToLower(seed)} }, "routesNamespaces", "routesNamespaces[0] holds an nkey seed (not echoed)"},
		{"a setting that the program does not know", '''),
    ('''		{"a seed as a setting", ''', '''		{"the right to end a connection for another account alone", func(a *gcp.EnvoyLoginArgs) {
			a.Settings["BROKER_NATS_SERVICES"] = pulumi.String("connection-cut/-/*=system:serviceaccount:envoy:example-cipher")
		}, `settings.BROKER_NATS_SERVICES has the entry "connection-cut/-/*=system:serviceaccount:envoy:example-cipher" and none for system:serviceaccount:envoy:example-login`},
		{"a setting in which Kubernetes would put the database's address", func(a *gcp.EnvoyLoginArgs) {
			a.Settings["BROKER_NATS_LEGION_PROJECTS"] = pulumi.String("$(BROKER_NATS_LOGIN_DATABASE_URL)")
		}, "the value of BROKER_NATS_LEGION_PROJECTS holds $( or $$ (not echoed)"},
		{"a seed as a setting", '''),
])
