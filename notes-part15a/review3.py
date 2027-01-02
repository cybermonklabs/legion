"""Points 1 to 3, 5 and 6 of the approving review of #22914."""
R = '/legion/scratch/tmp/impl/component/tree3/packages/envoy/'


def edit(path, pairs):
    text = open(R + path).read()
    for old, new in pairs:
        assert text.count(old) == 1, (path, text.count(old), old[:100])
        text = text.replace(old, new)
    open(R + path, 'w').write(text)


edit('infra/core/envoy_login.go', [
    ('''	envoyLoginServerNames   = "BROKER_NATS_SERVER_NAMES"
''', '''	envoyLoginServerNames   = "BROKER_NATS_SERVER_NAMES"
	envoyLoginNativeNames   = "BROKER_NATIVE_NATS_SERVER_NAMES"
'''),
    ('''// CutWarning is what a setup tells the operator whose settings have these names. It is empty where they name
// the hub's servers, which the program needs to end a connection.
func (w EnvoyLoginWorkload) CutWarning(names []string) string {
	if slices.Contains(names, envoyLoginServerNames) {
		return ""
	}
	return "settings." + envoyLoginServerNames + " is not given, so this login ends no connection at the hub. " +
		"It does not learn which accounts have ended either, and lets them in again. " +
		"Name every server of the hub there to have both."
}
''', '''// CutWarning is what a setup tells the operator whose settings have these names, where native says that it has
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
'''),
    ('''	servers, named := settings[envoyLoginServerNames]
''', '''	servers, named := settings[envoyLoginServerNames]
	nativeServers, nativeNamed := settings[envoyLoginNativeNames]
'''),
    ('''or leave the setting out for a login that ends no connection", envoyLoginServerNames)
''', '''or leave the setting out for a login that ends no connection", envoyLoginServerNames)
	case nativeNamed && strings.TrimSpace(nativeServers) == "":
		return InputErrorf("settings", "settings.%s is empty: name every server of nativeNatsUrls, or leave the setting out for a login that ends no connection there", envoyLoginNativeNames)
'''),
    ('''	if issuer := value(envoyLoginAWSIssuer); issuer != "" {
		return checkLoginIssuer("settings", t.named(envoyLoginAWSIssuer), issuer)
	}
	return nil
}
''', '''	if issuers := value(envoyLoginPodIssuer); issuers != "" {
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
'''),
    ('the program takes from it the keys by which it lets AWS roles in"', 'the program takes from it the keys by which it checks a token"'),
    ('''give an address without a password, and write any other @ as %%40")
	}
''', '''give an address without a password. Any other @ can stand only in the query, as %%40")
	}
	if strings.Contains(address, "#") {
		return InputErrorf("databaseUrl", "databaseUrl has a # (not echoed), and what stands behind it can be a password: give an address without a password, and write any other # as %%23")
	}
'''),
])
edit('infra/core/envoy_login_test.go', [
    ('''		{"a database's id of another form",''', '''		{"a password behind a hash", func(c *C) { c.DatabaseURL = "postgres://example@example.invalid/example?application_name=ops#1&password=secret" }, "databaseUrl", "databaseUrl has a # (not echoed)"},
		{"an at sign in the database's name", func(c *C) { c.DatabaseURL = "postgres://example@example.invalid/ex%40mple" }, "databaseUrl", "Any other @ can stand only in the query, as %40"},
		{"a database's id of another form",'''),
    ('''	require.Contains(t, w.CutWarning([]string{"BROKER_NATS_SERVICES"}), "settings.BROKER_NATS_SERVER_NAMES is not given, so this login ends no connection at the hub.")
	require.Empty(t, w.CutWarning([]string{"BROKER_NATS_SERVER_NAMES"}))
''', '''	for _, native := range []bool{false, true} {
		require.Contains(t, w.CutWarning([]string{"BROKER_NATS_SERVICES"}, native), "settings.BROKER_NATS_SERVER_NAMES is not given, so this login ends no connection at the hub.")
		require.Empty(t, w.CutWarning([]string{"BROKER_NATS_SERVER_NAMES", "BROKER_NATIVE_NATS_SERVER_NAMES"}, native))
	}
	require.Empty(t, w.CutWarning([]string{"BROKER_NATS_SERVER_NAMES"}, false))
	require.Contains(t, w.CutWarning([]string{"BROKER_NATS_SERVER_NAMES"}, true), "settings.BROKER_NATIVE_NATS_SERVER_NAMES is not given, so this login ends no connection at a server of nativeNatsUrls.")
'''),
    ('''			{"an empty list of the servers' names", ''', '''			{"an issuer of the cluster whose keys anybody can replace", loginSettings(map[string]string{"BROKER_K8S_OIDC_ISSUER": "http://cluster.example.invalid"}), "settings.BROKER_K8S_OIDC_ISSUER entry 1 must be an https address"},
			{"a second cluster whose keys anybody can replace", loginSettings(map[string]string{"BROKER_K8S_OIDC_ISSUER": "first=" + loginPodIssuer + ", second=http://cluster.example.invalid"}), "settings.BROKER_K8S_OIDC_ISSUER entry 2 must be an https address"},
			{"an empty list of the new servers' names", loginSettings(map[string]string{"BROKER_NATS_SERVER_NAMES": "example-nats-0", "BROKER_NATIVE_NATS_SERVER_NAMES": " ", "BROKER_NATS_SERVICES": loginCut}), "settings.BROKER_NATIVE_NATS_SERVER_NAMES is empty"},
			{"an empty list of the servers' names", '''),
    ('''		{name: "without Cipher", config: loginWithoutCipher(), settings: loginSettings(nil)},
''', '''		{name: "without Cipher", config: loginWithoutCipher(), settings: loginSettings(nil)},
		{
			name: "without Cipher on two clusters", config: loginWithoutCipher(),
			settings: loginSettings(map[string]string{"BROKER_K8S_OIDC_ISSUER": loginTwoIssuers}),
		},
'''),
])
edit('infra/gcp/envoy_login.go', [
    ('s.CutWarning(slices.Collect(maps.Keys(args.Settings)))', 's.CutWarning(slices.Collect(maps.Keys(args.Settings)), args.NativeNatsUrls != nil)'),
])
edit('infra/gcp/envoy_login_kube.go', [
    ('err = refuseEnvExpansion(env)', 'err = s.refuseEnvExpansion(env)'),
    ('''func refuseEnvExpansion(env []core.EnvoyLoginSetting) error {
''', '''func (s envoyLoginSettings) refuseEnvExpansion(env []core.EnvoyLoginSetting) error {
'''),
    ('''			return core.InputErrorf("settings", "the value of %s holds $( or $$ (not echoed), which Kubernetes replaces in the settings of a pod", setting.Name)
''', '''			input := s.Input(setting.Name)
			return core.InputErrorf(input, "%s holds $( or $$ (not echoed), which Kubernetes replaces in the settings of a pod", input)
'''),
])
edit('infra/gcp/envoy_login_test.go', [
    ('''		}, "the value of BROKER_NATS_LEGION_PROJECTS holds $( or $$ (not echoed)"},
''', '''		}, "settings.BROKER_NATS_LEGION_PROJECTS holds $( or $$ (not echoed)"},
		{"an audience that Kubernetes would change", func(a *gcp.EnvoyLoginArgs) { a.NatsAudience = "example$$nats" }, "natsAudience holds $( or $$ (not echoed)"},
'''),
    ('''	inputs["settings"] = object(map[string]property.Value{"BROKER_DATABASE_URL": unknown})
''', '''	inputs["settings"] = object(map[string]property.Value{
		"BROKER_K8S_OIDC_AUDIENCE": unknown, "BROKER_K8S_OIDC_ISSUER": unknown, "BROKER_NATS_LEGION_PROJECTS": unknown, "BROKER_NATS_LISTENER_MACHINE_IDS": unknown,
		"BROKER_NATS_SERVER_NAMES": unknown, "BROKER_NATS_SERVICES": unknown,
	})
	engine.warnings = nil
	_, _, err = build(inputs, true)
	require.NoError(t, err)
	require.Empty(t, engine.warnings, "the servers of the one list have their names")
	inputs["nativeNatsUrls"] = unknown
	_, _, err = build(inputs, true)
	require.NoError(t, err)
	require.Len(t, engine.warnings, 1, "the preview warns of a login that ends no connection at the new servers")
	require.Contains(t, engine.warnings[0], "settings.BROKER_NATIVE_NATS_SERVER_NAMES is not given")

	inputs["settings"] = object(map[string]property.Value{"BROKER_DATABASE_URL": unknown})
'''),
])
