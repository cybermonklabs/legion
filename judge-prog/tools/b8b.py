import sys
exec(open('/legion/scratch/tmp/impl/judge-prog/tools/b8a.py').read())
s=sub(s,
('''	s := &judgeStand{servers: servers, loginURL: storetest.DatabaseURL(t), secrets: []string{keys.ServiceSeed, keys.IssuerSeed, keys.XKeySeed}}
	t.Cleanup(func() { s.requireNoSecretLogged(t) })
	s.pathStand = newPathStandAt(t, storetest.DatabaseURL(t), deployedTimesBuild(), keys, strings.Join(urls, ","))
	s.settings = []string{
		offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + s.loginURL, "BROKER_NATS_LOGIN_ACCOUNT=" + judgeAccount,
		"BROKER_NATS_SERVICES=" +''','''	s := newLoginBeside(t, newPathStandAt(t, storetest.DatabaseURL(t), deployedTimesBuild(), keys, strings.Join(urls, ",")))
	s.servers = servers
	s.settings = append(s.settings,
		"BROKER_NATS_SERVICES=" +'''),
('''		natscred.ServiceTokenFileEnvVar + "=" + writeTempFile(t, "nats-token", []byte(s.kept(s.platformToken(t, cutBroker))+"\\n")),
	}
	return s
}
''','''		natscred.ServiceTokenFileEnvVar+"="+writeTempFile(t, "nats-token", []byte(s.kept(s.platformToken(t, cutBroker))+"\\n")))
	return s
}

// newLoginBeside is a judgeStand at the hub of another stand, without the cut.
func newLoginBeside(t *testing.T, beside *pathStand, settings ...string) *judgeStand {
	t.Helper()
	s := &judgeStand{pathStand: beside, loginURL: storetest.DatabaseURL(t), secrets: []string{beside.keys.ServiceSeed, beside.keys.IssuerSeed, beside.keys.XKeySeed}}
	t.Cleanup(func() { s.requireNoSecretLogged(t) })
	s.settings = append([]string{offersNative, startsOnNative, config.NATSLoginDatabaseVariable + "=" + s.loginURL, "BROKER_NATS_LOGIN_ACCOUNT=" + judgeAccount}, settings...)
	return s
}
'''),
)
wr(C+'envoy_login_live_test.go',s)
