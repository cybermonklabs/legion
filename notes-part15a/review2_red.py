"""The red state: the code of the second review without its rules, in tree-red18."""
R = '/legion/scratch/tmp/impl/component/tree-red18/packages/envoy/infra/'


def edit(path, pairs):
    text = open(R + path).read()
    for old, new in pairs:
        assert text.count(old) == 1, (path, text.count(old), old[:90])
        text = text.replace(old, new)
    open(R + path, 'w').write(text)


edit('core/envoy_login.go', [
    ('''	query, err := url.ParseQuery(parsed.RawQuery)
	if err != nil {
		return InputErrorf("databaseUrl", "databaseUrl has a query that cannot be read (not echoed): write a ; as %%3B and a %% as %%25")
	}
''', '''	query := parsed.Query()
'''),
    ('databaseUrl holds a password (not echoed), and it becomes a plain setting: give an address without one', 'databaseUrl holds a password (not echoed): put such an address in the Secret'),
    ('''	case named && strings.TrimSpace(servers) == "":
		return InputErrorf("settings", "settings.%s is empty: name every server of the hub, or leave the setting out for a login that ends no connection", envoyLoginServerNames)
''', ''),
    ('''	servers, named := settings[envoyLoginServerNames]
''', '''	named := strings.TrimSpace(settings[envoyLoginServerNames]) != ""
'''),
    ('range envoyLoginPlatforms {', 'range envoyLoginPlatforms[:0] {'),
    ('if hub := value(envoyLoginPodHub); hub != "" &&', 'if hub := value(envoyLoginPodHub); t.Kubernetes != nil &&'),
    ('if !isLoginAddress(issuer, "https") {', 'if !isLoginAddress(issuer, "http", "https") {'),
    ('''	if c.CPU == "" {
		return InputErrorf("cpu", "cpu is empty: give the processors of one copy")
	}
	if c.Memory == "" {
		return InputErrorf("memory", "memory is empty: give the memory of one copy")
	}
''', ''),
])
edit('gcp/envoy_login.go', [
    ('''	for i, namespace := range args.RoutesNamespaces {
		fields = append(fields, field{fmt.Sprintf("routesNamespaces[%d]", i), namespace})
	}
''', ''),
    ('''	if args.Cipher != nil && len(args.RoutesNamespaces) == 0 {
		return envoyLoginSettings{}, core.InputErrorf("routesNamespaces", "routesNamespaces is required with cipher: without its namespace Cipher cannot ask for the path of a session")
	}
''', ''),
])
edit('gcp/envoy_login_kube.go', [
    ('''		if err == nil {
			err = s.checkOwnCut(settings["BROKER_NATS_SERVICES"])
		}
		if err == nil {
			err = refuseEnvExpansion(env)
		}
''', ''),
])
