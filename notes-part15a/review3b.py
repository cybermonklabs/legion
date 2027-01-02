R = '/legion/scratch/tmp/impl/component/tree3/packages/envoy/'
def edit(path, pairs):
    text = open(R + path).read()
    for old, new in pairs:
        assert text.count(old) == 1, (path, text.count(old), old[:100])
        text = text.replace(old, new)
    open(R + path, 'w').write(text)
edit('infra/gcp/envoy_login_kube.go', [('''			input := s.Input(setting.Name)
			return core.InputErrorf(input, "%s holds $( or $$ (not echoed), which Kubernetes replaces in the settings of a pod", input)
''', '''			name := s.Input(setting.Name)
			input, _, _ := strings.Cut(name, ".")
			return core.InputErrorf(input, "%s holds $( or $$ (not echoed), which Kubernetes replaces in the settings of a pod", name)
''')])
edit('infra/core/envoy_login_test.go', [
    ('''		"without Cipher and with the database's id":''', '''		"without Cipher on two clusters": slices.Concat(signIn, []string{
			withoutCut, "BROKER_NATS_LOGIN_DATABASE_URL from database-url", "BROKER_K8S_OIDC_AUDIENCE=example-login", "BROKER_K8S_OIDC_ISSUER=" + loginTwoIssuers, "BROKER_NATS_K8S_AUDIENCE=example-nats",
		}),
		"without Cipher and with the database's id":'''),
    ('''	loginPodIssuer  = "https://cluster.example.invalid"
''', '''	loginPodIssuer  = "https://cluster.example.invalid"
	loginTwoIssuers = "first=" + loginPodIssuer + ",second=https://second.example.invalid"
'''),
])
