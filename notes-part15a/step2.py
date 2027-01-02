"""Step 2 of part 15 A: the three servers, and the target of the tests of both steps."""
P = '/legion/scratch/tmp/impl/part15a/tree/packages/envoy/internal/cipher/natscallout/'


def edit(name, pairs):
    text = open(P + name).read()
    for old, new in pairs:
        assert text.count(old) == 1, (name, text.count(old), old[:100])
        text = text.replace(old, new)
    open(P + name, 'w').write(text)


edit('login_cluster_test.go', [
    ('''	judged      []bool
	judges      loginJudges
}
''', '''	judged      []bool
	known       []testnats.CalloutKeys
	judges      loginJudges
}
'''),
    ('''	h := &levelHubs{levelFiles: files, judged: slices.Repeat([]bool{files.judge}, 3)}
''', '''	h := &levelHubs{levelFiles: files, judged: slices.Repeat([]bool{files.judge}, 3), known: slices.Repeat([]testnats.CalloutKeys{files.keys}, 3)}
'''),
    ('''		if runs[index] == level && h.judged[index] == h.judge {
''', '''		if runs[index] == level && h.judged[index] == h.judge && h.known[index] == h.keys {
'''),
    ('''	h.judged[index] = h.judge
	h.cluster''', '''	h.judged[index], h.known[index] = h.judge, h.keys
	h.cluster'''),
])

text = open(P + 'login_cluster_test.go').read()
text += '''
func (h *levelHubs) startCopyWithNextKeys(t *testing.T, first int, next testnats.CalloutKeys) (*Service, *levelDecisions, *metrics.Registry) {
	t.Helper()
	settings := withNextKeys(t, h.urls(first)[0], h.known[first], next)
	settings.URLs = h.urls(first)
	registry, decisions := metrics.New(), &levelDecisions{}
	return startServiceWith(t, settings, Deps{Metrics: NewMetrics(registry)}, decisions.decide), decisions, registry
}

func awaitKeysAt(t *testing.T, when string, service *Service, first, next string) {
	t.Helper()
	at := func(login *hubLogin) string {
		if !service.HoldsQueue(login.next) {
			return ""
		}
		return login.hub.conn.ConnectedUrl()
	}
	testwait.Until(t, fmt.Sprintf("%s: the first keys to hold a queue at %q and the next at %q", when, first, next), func() ([2]string, bool) {
		stand := [2]string{at(service.logins[0]), at(service.logins[1])}
		return stand, stand == [2]string{first, next}
	})
}

// TestTheKeysChangeServerByServer gives a hub of three servers new login keys as an operator does: the new
// file reaches every running server, and then one server after another restarts. Each copy of the login holds
// both sets, and the sign-ins go on all the while.
func TestTheKeysChangeServerByServer(t *testing.T) {
	t.Parallel()
	level := natslevel.Newest()
	h := startLevelHubs(t, level)
	old, next, urls := h.keys, testnats.NewCalloutKeys(t), h.cluster.URLs()
	var copies []*Service
	var decisions []*levelDecisions
	var registries []*metrics.Registry
	join := func(first int) {
		service, decided, registry := h.startCopyWithNextKeys(t, first, next)
		copies, decisions, registries = append(copies, service), append(decisions, decided), append(registries, registry)
	}
	join(0)
	join(1)
	for index, service := range copies {
		awaitKeysAt(t, "with the old file", service, urls[index], "")
	}
	stop := h.signIns(t)
	change := func(index int, keys testnats.CalloutKeys) {
		h.keys = keys
		h.restart(t, index, level)
		h.requireSignIns(t, fmt.Sprintf("after server %d restarted", index))
	}

	h.keys = next
	h.reload(t, level, false, level, level, level)
	change(0, next)
	for _, service := range copies {
		awaitKeysAt(t, "with the new file at the first server", service, urls[1], urls[0])
	}
	change(0, old)
	for _, service := range copies {
		awaitKeysAt(t, "with the old file at the first server again", service, urls[1], "")
	}
	change(0, next)
	join(1)
	for _, service := range copies {
		awaitKeysAt(t, "with the new file at the first server again", service, urls[1], urls[0])
	}
	change(1, next)
	for _, service := range copies {
		awaitKeysAt(t, "with the new file at two servers", service, urls[2], urls[0])
	}
	change(2, next)
	for _, service := range copies {
		awaitKeysAt(t, "with the new file at every server", service, "", urls[0])
		requireLoginLevel(t, service, level)
	}
	stop()

	for index, url := range urls {
		_, err := testnats.ConnectSeed(t, url, old.ServiceSeed)
		require.ErrorIs(t, err, nats.ErrAuthorization, "the old key at server %d", index)
	}
	own := 0
	for index, decided := range decisions {
		require.Zero(t, decided.of(""), "the decisions of copy %d on a client without a name, as the login's own tries are", index)
		own += strings.Count(scrape(t, registries[index]), `reason="own_key"`)
	}
	require.Positive(t, own, "no server asked the login about its own keys")
}

// TestACopyWithTheOldKeysAloneIsNoUseToARestartedServer is why an operator looks at the names of the copies
// before the first server restarts.
func TestACopyWithTheOldKeysAloneIsNoUseToARestartedServer(t *testing.T) {
	t.Parallel()
	level := natslevel.Newest()
	h := startLevelHubs(t, level)
	old, registry := h.keys, metrics.New()
	settings := serviceSettings(t, h.cluster.URLs()[1], old)
	startServiceWith(t, settings, Deps{Metrics: NewMetrics(registry)}, (&levelDecisions{}).decide)
	h.cluster.AwaitInterest(t, authSubject)
	require.NoError(t, h.signIn(0))
	h.keys = testnats.NewCalloutKeys(t)
	h.restart(t, 0, level)
	client, err := nats.Connect(h.cluster.URLs()[0], levelClient("client")...)
	if err == nil {
		client.Close()
	}
	require.Error(t, err, "a client got in at the server with the new keys")
	testwait.Until(t, "the copy to drop the restarted server's question", func() (int, bool) {
		dropped := droppedFor(t, registry, dropUnopened)
		return dropped, dropped > 0
	})
	require.NoError(t, h.signIn(1))
	var names []string
	for _, connection := range h.cluster.Servers[1].Connections(t) {
		if _, _, offers := natslevel.ParseOffer(connection.Name); offers {
			names = append(names, connection.Name)
		}
	}
	require.Equal(t, []string{fmt.Sprintf("envoy-broker-callout keys=%s levels=0-%d", old.IssuerPublic[:8], level)}, names)
}
'''
open(P + 'login_cluster_test.go', 'w').write(text)

edit('BUILD.bazel', [
    ('''# keep
LISTENER_ROLES = [
''', '''# keep
LOGIN_KEYS = [
    "TestACopyWithTheOldKeysAloneIsNoUseToARestartedServer",
    "TestItsOwnRefusedTriesCostNothing",
    "TestNeitherSetOfKeysSignsAsClickHouse",
    "TestReadyWithEitherKey",
    "TestTheAnswerIsSignedByTheSetThatOpened",
    "TestTheKeysChangeServerByServer",
    "TestTheNameSaysWhichKeysACopyHolds",
]

# keep
LISTENER_ROLES = [
'''),
    ('''        "holdview.go",
        "hubclock.go",
''', '''        "holdview.go",
        "hub_login.go",
        "hubclock.go",
'''),
    ('''        "login_end_test.go",
''', '''        "login_end_test.go",
        "login_keys_test.go",
'''),
    ('''EACH_GRANT + LOGIN + LISTENER_ROLES''', '''EACH_GRANT + LOGIN + LOGIN_KEYS + LISTENER_ROLES'''),
    ('''# keep
go_test_part(
    name = "natscallout_level_moves_test",
''', '''# keep
go_test_part(
    name = "natscallout_login_keys_test",
    size = "small",
    of = "natscallout_test",
    args = [
        "-test.run",
        anchored(LOGIN_KEYS),
        "-test.parallel=%d" % len(LOGIN_KEYS),
    ],
    data = ["//packages/envoy/infra/core:login_level_goldens"],
    race = "on",
)

# keep
go_test_part(
    name = "natscallout_level_moves_test",
'''),
])
