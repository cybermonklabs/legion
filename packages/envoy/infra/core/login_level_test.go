package core_test

import (
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslevel"
)

type levelMarks struct {
	name, entry, user, metadata string
	level                       *int
}

func loginLevels() []levelMarks {
	zero, one, two, three, four, five, six, seven, eight, nine, ten := 0, 1, 2, 3, 4, 5, 6, 7, 8, 9, 10
	return []levelMarks{
		{name: "none", entry: "$SYS.REQ.USER.AUTH"},
		{"0", "$SYS.REQ.USER.AUTH envoy-auth", "envoy-login-level-0", "0", &zero},
		{"1", "$SYS.REQ.USER.AUTH envoy-auth-1", "envoy-login-level-1", "1", &one},
		{"2", "$SYS.REQ.USER.AUTH envoy-auth-2", "envoy-login-level-2", "2", &two},
		{"3", "$SYS.REQ.USER.AUTH envoy-auth-3", "envoy-login-level-3", "3", &three},
		{"4", "$SYS.REQ.USER.AUTH envoy-auth-4", "envoy-login-level-4", "4", &four},
		{"5", "$SYS.REQ.USER.AUTH envoy-auth-5", "envoy-login-level-5", "5", &five},
		{"6", "$SYS.REQ.USER.AUTH envoy-auth-6", "envoy-login-level-6", "6", &six},
		{"7", "$SYS.REQ.USER.AUTH envoy-auth-7", "envoy-login-level-7", "7", &seven},
		{"8", "$SYS.REQ.USER.AUTH envoy-auth-8", "envoy-login-level-8", "8", &eight},
		{"9", "$SYS.REQ.USER.AUTH envoy-auth-9", "envoy-login-level-9", "9", &nine},
		{"10", "$SYS.REQ.USER.AUTH envoy-auth-10", "envoy-login-level-10", "10", &ten},
	}
}

const (
	declaredQueued = "$SYS.REQ.USER.AUTH envoy-auth"
	judgeEntry     = "$SYS.REQ.USER.AUTH envoy-auth-judge"
	judgeName      = "envoy-login-judge"
)

func declaringQueued(a core.Authorization) core.Authorization {
	a.Users = slices.Clone(a.Users)
	at := slices.IndexFunc(a.Users, func(u core.User) bool { return u.Name == a.Callout.ServiceUser })
	a.Users[at].Subscribe = &core.Rules{Allow: []string{declaredQueued}}
	return a
}

func loginLevelHub(t *testing.T) core.Authorization {
	t.Helper()
	host := rendered(t, core.KindListenerHost, "example-host", false)
	dispatch := rendered(t, core.KindDispatch, "example-dispatch", false)
	service := authService()
	service.Kind = core.KindPermissions
	return core.Authorization{
		Users: []core.User{
			{Name: "example-host", NKey: "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD", Publish: &host.Publish, Subscribe: &host.Subscribe, HasSeed: true, Kind: core.KindListenerHost},
			{Name: "example-dispatch", NKey: "UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ", Publish: &dispatch.Publish, Subscribe: &dispatch.Subscribe, HasSeed: true, Kind: core.KindDispatch},
			service,
		},
		Callout: &core.AuthCallout{Issuer: calloutIssuer, XKey: calloutXKey, ServiceUser: "example-auth"},
	}
}

type levelRender struct {
	name string
	a    core.Authorization
}

func loginLevelRenders(t *testing.T) []levelRender {
	t.Helper()
	private := privateOnly()
	private.Users[0].Kind = core.KindPermissions
	renders := []levelRender{{"private", private}}
	for _, step := range append([]natslayout.Step{natslayout.StepNone}, layoutSteps...) {
		a := kindedRenderInput(t)
		a.Layout = step
		if step != natslayout.StepNone {
			a.EdgeMachines, a.StaticPublishDeny = []string{stepEdgeMachine}, fanoutDenies
		}
		renders = append(renders, levelRender{"step=" + string(step), a})
	}
	for _, render := range slices.Clone(renders) {
		render.name, render.a.Held = render.name+"/held", true
		renders = append(renders, render)
	}
	return append(renders, levelRender{"native", nativeRenderInput()})
}

func replacedOnce(t *testing.T, text, from, to string) string {
	t.Helper()
	require.Equal(t, 1, strings.Count(text, from), "%q stands once in the text", from)
	return strings.Replace(text, from, to, 1)
}

func withLevelMarks(t *testing.T, text string, level levelMarks) string {
	t.Helper()
	text = replacedOnce(t, text, `{"allow": ["$SYS.REQ.USER.AUTH"]}`, `{"allow": ["`+level.entry+`"]}`)
	text = replacedOnce(t, text, "\"]\n    xkey: ", `", "`+level.user+"\"]\n    xkey: ")
	return text + `server_metadata: {"envoy-login-level": "` + level.metadata + `"}` + "\n"
}

func (l levelMarks) entryBesideTheJudges() string {
	if l.level == nil {
		return declaredQueued
	}
	return l.entry
}

func withJudgeMarks(t *testing.T, text string, level levelMarks) string {
	t.Helper()
	text = replacedOnce(t, text, `{"allow": ["`+level.entry+`"]}`, `{"allow": ["`+level.entryBesideTheJudges()+`", "`+judgeEntry+`"]}`)
	return replacedOnce(t, text, "\"]\n    xkey: ", `", "`+judgeName+"\"]\n    xkey: ")
}

func requireServerReadsLevel(t *testing.T, text string, level levelMarks) {
	t.Helper()
	opts := parsedHubOptions(t, text)
	at := slices.IndexFunc(opts.Nkeys, func(u *natsserver.NkeyUser) bool { return u.Nkey == authServiceKey })
	require.GreaterOrEqual(t, at, 0, "nats-server reads no login user")
	require.Equal(t, &natsserver.SubjectPermission{Allow: []string{level.entry}}, opts.Nkeys[at].Permissions.Subscribe)
	names := opts.AuthCallout.AuthUsers
	if level.level == nil {
		require.Empty(t, opts.Metadata)
		require.NotContains(t, strings.Join(names, " "), "envoy-login-level")
		return
	}
	require.Equal(t, map[string]string{"envoy-login-level": level.metadata}, opts.Metadata)
	require.Equal(t, level.user, names[len(names)-1])
	require.Len(t, names, len(opts.Nkeys)+1, "auth_users is each keyed user and the level's one name")
}

func TestLoginLevelRender(t *testing.T) {
	t.Parallel()
	t.Run("golden/none-queued", func(t *testing.T) {
		t.Parallel()
		text, err := declaringQueued(loginLevelHub(t)).Render(hubHeader)
		require.NoError(t, err)
		const name = "authorization-login-level-none-queued.golden"
		if *updateStepGoldens {
			require.NoError(t, os.WriteFile(filepath.Join("testdata", name), []byte(text), 0o644))
		}
		requireSameText(t, golden(t, name), text)
		requireServerReadsLevel(t, text, levelMarks{name: "none-queued", entry: declaredQueued})
	})
	for _, level := range loginLevels() {
		t.Run("golden/"+level.name, func(t *testing.T) {
			t.Parallel()
			a := loginLevelHub(t)
			a.LoginLevel = level.level
			text, err := a.Render(hubHeader)
			require.NoError(t, err)
			name := "authorization-login-level-" + level.name + ".golden"
			if *updateStepGoldens {
				require.NoError(t, os.WriteFile(filepath.Join("testdata", name), []byte(text), 0o644))
			}
			requireSameText(t, golden(t, name), text)
			requireServerReadsLevel(t, text, level)

			script, err := a.StartScript(hubHeader, nil, "/tmp/nats-server.conf")
			require.NoError(t, err)
			require.Contains(t, script, core.ShellQuote(text), "the start script writes another text")
		})
		for _, render := range loginLevelRenders(t) {
			t.Run(render.name+"/"+level.name, func(t *testing.T) {
				t.Parallel()
				want, err := render.a.Render(hubHeader)
				require.NoError(t, err)
				if level.level != nil {
					want = withLevelMarks(t, want, level)
				}
				a := render.a
				a.LoginLevel = level.level
				text, err := a.Render(hubHeader)
				require.NoError(t, err)
				requireSameText(t, want, text)
				requireServerReadsLevel(t, text, level)
				if level.level != nil {
					queued, err := declaringQueued(a).Render(hubHeader)
					require.NoError(t, err)
					requireSameText(t, text, queued)
				}
			})
		}
	}
}

func judgedLevels() []levelMarks {
	levels := loginLevels()
	return []levelMarks{levels[0], levels[7], levels[len(levels)-1]}
}

func TestLoginJudgeRender(t *testing.T) {
	t.Parallel()
	requireRendered := func(t *testing.T, want string, a core.Authorization, level levelMarks) string {
		t.Helper()
		a.LoginLevel, a.LoginJudge = level.level, true
		text, err := a.Render(hubHeader)
		require.NoError(t, err)
		requireSameText(t, want, text)
		queued, err := declaringQueued(a).Render(hubHeader)
		require.NoError(t, err)
		requireSameText(t, text, queued)

		opts := parsedHubOptions(t, text)
		at := slices.IndexFunc(opts.Nkeys, func(u *natsserver.NkeyUser) bool { return u.Nkey == authServiceKey })
		require.GreaterOrEqual(t, at, 0, "nats-server reads no login user")
		require.Equal(t, &natsserver.SubjectPermission{Allow: []string{level.entryBesideTheJudges(), judgeEntry}}, opts.Nkeys[at].Permissions.Subscribe)
		names := opts.AuthCallout.AuthUsers
		require.Equal(t, judgeName, names[len(names)-1])
		return text
	}
	for _, level := range judgedLevels() {
		t.Run("golden/"+level.name, func(t *testing.T) {
			t.Parallel()
			text := requireRendered(t, withJudgeMarks(t, golden(t, "authorization-login-level-"+level.name+".golden"), level), loginLevelHub(t), level)
			name := "authorization-login-level-" + level.name + "-judge.golden"
			if *updateStepGoldens {
				require.NoError(t, os.WriteFile(filepath.Join("testdata", name), []byte(text), 0o644))
			}
			requireSameText(t, golden(t, name), text)
		})
		for _, render := range loginLevelRenders(t) {
			t.Run(render.name+"/"+level.name, func(t *testing.T) {
				t.Parallel()
				a := render.a
				a.LoginLevel = level.level
				without, err := a.Render(hubHeader)
				require.NoError(t, err)
				requireRendered(t, withJudgeMarks(t, without, level), a, level)
			})
		}
	}
}

func TestLoginLevelRefusals(t *testing.T) {
	t.Parallel()
	const level, judge, service = "loginLevel", "loginJudge", "users[2]"
	setLevel := func(level int) func(*core.Authorization) {
		return func(a *core.Authorization) { a.LoginLevel = &level }
	}
	serviceEntries := func(entries ...string) func(*core.Authorization) {
		return func(a *core.Authorization) { a.Users[2].Subscribe = &core.Rules{Allow: entries} }
	}
	other := func(allow, deny []string) func(*core.Authorization) {
		return func(a *core.Authorization) { a.Users[0].Subscribe = &core.Rules{Allow: allow, Deny: deny} }
	}
	both := func(changes ...func(*core.Authorization)) func(*core.Authorization) {
		return func(a *core.Authorization) {
			for _, change := range changes {
				change(a)
			}
		}
	}
	unset := func(a *core.Authorization) { a.LoginLevel = nil }
	judged := func(a *core.Authorization) { a.LoginJudge = true }
	noCallout := func(a *core.Authorization) { a.Callout = nil }
	daemon := func(a *core.Authorization) {
		a.Users[0].Kind = core.KindDaemon
		a.Users[0].Subscribe = &core.Rules{Allow: []string{">"}}
	}
	const exact = `users[2] "example-auth": with loginLevel, subscribe must be the one allow "$SYS.REQ.USER.AUTH", alone or with the queue "envoy-auth", and no deny`
	const exactJudge = `users[2] "example-auth": with loginJudge, subscribe must be the one allow "$SYS.REQ.USER.AUTH", alone or with the queue "envoy-auth", and no deny`
	const reaches = `users[0] "example-host" may subscribe to $SYS.REQ.USER.AUTH`
	levels := fmt.Sprintf("the levels of this release are 0 to %d", natslevel.Newest())
	for _, row := range []struct {
		name       string
		change     func(*core.Authorization)
		input, err string
	}{
		{"level 1 with no callout", func(a *core.Authorization) { a.Callout = nil }, level, "loginLevel 1 needs authCallout"},
		{"level 0 with no callout", both(setLevel(0), func(a *core.Authorization) { a.Callout = nil }), level, "loginLevel 0 needs authCallout"},
		{"a negative level", setLevel(-1), level, "loginLevel -1: " + levels},
		{"a level with no record", setLevel(natslevel.Newest() + 1), level, fmt.Sprintf("loginLevel %d: %s", natslevel.Newest()+1, levels)},

		{"a second subject of the login user", serviceEntries("$SYS.REQ.USER.AUTH", "_INBOX.>"), service, exact},
		{"a second plain entry of the login user", serviceEntries("$SYS.REQ.USER.AUTH", "$SYS.REQ.USER.AUTH"), service, exact},
		{"a wildcard of the login user", serviceEntries("$SYS.REQ.USER.*"), service, exact},
		{"another subject of the login user", serviceEntries("_INBOX.>"), service, exact},
		{"the level's own queue declared", serviceEntries("$SYS.REQ.USER.AUTH envoy-auth-1"), service, exact},
		{"the old queue declared beside the plain entry", serviceEntries("$SYS.REQ.USER.AUTH", declaredQueued), service, exact},
		{"the old queue declared twice", serviceEntries(declaredQueued, declaredQueued), service, exact},
		{"the old queue declared on a wildcard", serviceEntries("$SYS.REQ.USER.* envoy-auth"), service, exact},
		{"the old queue declared with a deny", both(serviceEntries(declaredQueued), func(a *core.Authorization) { a.Users[2].Subscribe.Deny = []string{"notifications.>"} }), service, exact},
		{"a queue of no level declared", serviceEntries("$SYS.REQ.USER.AUTH auth-service"), service, exact},
		{"a deny of the login user", func(a *core.Authorization) { a.Users[2].Subscribe.Deny = []string{"notifications.>"} }, service, exact},
		{"level 0 with a deny of the login user", both(setLevel(0), func(a *core.Authorization) { a.Users[2].Subscribe.Deny = []string{"$SYS.REQ.USER.AUTH"} }), service, exact},

		{"a numbered queue without a level", both(unset, serviceEntries("$SYS.REQ.USER.AUTH envoy-auth-1")), service,
			`users[2] "example-auth": subscribe.allow[0] "$SYS.REQ.USER.AUTH envoy-auth-1" names the queue of login level 1 without loginLevel`},
		{"an unknown level's queue on a wildcard, without a level", both(unset, serviceEntries("$SYS.REQ.USER.AUTH", "$SYS.REQ.USER.* envoy-auth-99")), service,
			`users[2] "example-auth": subscribe.allow[1] "$SYS.REQ.USER.* envoy-auth-99" names the queue of login level 99 without loginLevel`},

		{"another user by the subject's name", other([]string{"_INBOX.>", "$SYS.REQ.USER.AUTH"}, nil), level, reaches},
		{"another user by $SYS.>", other([]string{"$SYS.>"}, nil), level, reaches},
		{"another user by >", other([]string{">"}, nil), level, reaches},
		{"another user by the old queue", other([]string{"$SYS.REQ.USER.AUTH envoy-auth"}, nil), level, reaches},
		{"another user by any queue on a wildcard", other([]string{"$SYS.REQ.*.AUTH >"}, nil), level, reaches},
		{"another user whose deny covers another subject", other([]string{">"}, []string{"$SYS.REQ.USER.AUTH.>", "$SYS.REQ.SERVER.>"}), level, reaches},
		{"another user at level 0", both(setLevel(0), other([]string{">"}, nil)), level, reaches},
		{"a daemon whose own rules reach the subject", daemon, level, reaches},

		{"the judge with no callout", both(unset, judged, noCallout), judge, "loginJudge needs authCallout"},
		{"the judge beside a level with no callout", both(judged, noCallout), level, "loginLevel 1 needs authCallout"},
		{"the judge with a second entry of the login user", both(unset, judged, serviceEntries("$SYS.REQ.USER.AUTH", "_INBOX.>")), service, exactJudge},
		{"the judge with its own entry declared", both(unset, judged, serviceEntries(declaredQueued, judgeEntry)), service, exactJudge},
		{"the judge with a deny of the login user", both(unset, judged, func(a *core.Authorization) { a.Users[2].Subscribe.Deny = []string{"notifications.>"} }), service, exactJudge},
		{"the judge with a queue of no level declared", both(unset, judged, serviceEntries("$SYS.REQ.USER.AUTH auth-service")), service, exactJudge},
		{"the judge with another user that reaches the subject", both(unset, judged, other([]string{">"}, nil)), judge, "loginJudge: " + reaches},
		{"the judge's queue written by hand", both(unset, serviceEntries(declaredQueued, judgeEntry)), service,
			`users[2] "example-auth": subscribe.allow[1] "$SYS.REQ.USER.AUTH envoy-auth-judge" names the judge's queue without loginJudge`},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := loginLevelHub(t)
			setLevel(1)(&a)
			require.NoError(t, a.Validate(), "the row's base must be accepted for its refusal to mean anything")
			row.change(&a)
			requireInputError(t, a.Validate(), row.input, row.err)
			_, err := a.Render(hubHeader)
			requireInputError(t, err, row.input, row.err)
			_, err = core.PodTemplateAnnotations(a)
			requireInputError(t, err, row.input, row.err)
		})
	}
	for _, row := range []struct {
		name   string
		change func(*core.Authorization)
	}{
		{"another user whose deny is the subject", other([]string{">"}, []string{"$SYS.REQ.USER.AUTH"})},
		{"another user whose deny covers the subject", other([]string{">"}, []string{"$SYS.>"})},
		{"a pending user", func(a *core.Authorization) {
			a.Users = append(a.Users, core.User{Name: "example-pending", HasSeed: true})
		}},
		{"another user by > without a level", both(unset, other([]string{">"}, nil))},
		{"the old queue without a level", both(unset, serviceEntries(declaredQueued))},
		{"a queue of no level without a level", both(unset, serviceEntries("$SYS.REQ.USER.AUTH auth-service"))},
		{"no callout and no level", both(unset, func(a *core.Authorization) { a.Callout = nil })},
	} {
		t.Run("accepts "+row.name, func(t *testing.T) {
			t.Parallel()
			a := loginLevelHub(t)
			setLevel(1)(&a)
			row.change(&a)
			_, err := a.Render(hubHeader)
			require.NoError(t, err)
		})
	}
}

// TestLoginLevelOfAFileWhoseLevelIsAVariable gives the variable a value in this process's environment, which
// says nothing of the server's.
func TestLoginLevelOfAFileWhoseLevelIsAVariable(t *testing.T) {
	// Not parallel: t.Setenv.
	t.Setenv("EXAMPLE_LOGIN_LEVEL", `"1"`)
	text := replacedOnce(t, golden(t, "authorization-login-level-1.golden"), `{"envoy-login-level": "1"}`, `{"envoy-login-level": $EXAMPLE_LOGIN_LEVEL}`)
	_, _, err := core.LoginLevelOf([]byte(text))
	require.ErrorContains(t, err, "variable")
}

func TestLoginLevelOf(t *testing.T) {
	t.Parallel()
	requireLevel := func(t *testing.T, text string, want levelMarks) {
		t.Helper()
		level, set, err := core.LoginLevelOf([]byte(text))
		require.NoError(t, err)
		require.Equal(t, want.level != nil, set)
		if set {
			require.Equal(t, *want.level, level)
		}
	}
	for _, level := range loginLevels() {
		t.Run("golden/"+level.name, func(t *testing.T) {
			t.Parallel()
			requireLevel(t, golden(t, "authorization-login-level-"+level.name+".golden"), level)
		})
		for _, render := range loginLevelRenders(t) {
			t.Run(render.name+"/"+level.name, func(t *testing.T) {
				t.Parallel()
				a := render.a
				a.LoginLevel = level.level
				text, err := a.Render(hubHeader)
				require.NoError(t, err)
				requireLevel(t, text, level)

				a.LoginJudge = true
				text, err = a.Render(hubHeader)
				require.NoError(t, err)
				requireLevel(t, text, level)
			})
		}
	}
	for _, level := range judgedLevels() {
		t.Run("golden/"+level.name+"-judge", func(t *testing.T) {
			t.Parallel()
			requireLevel(t, golden(t, "authorization-login-level-"+level.name+"-judge.golden"), level)
		})
	}
	none := loginLevels()[0]
	t.Run("golden/none-queued", func(t *testing.T) {
		t.Parallel()
		requireLevel(t, golden(t, "authorization-login-level-none-queued.golden"), none)
	})
	t.Run("no callout", func(t *testing.T) {
		t.Parallel()
		requireLevel(t, golden(t, "authorization-no-callout-before-timeout.golden"), none)
	})
	t.Run("a queue of no level", func(t *testing.T) {
		t.Parallel()
		requireLevel(t, replacedOnce(t, golden(t, "authorization-login-level-none.golden"), `"$SYS.REQ.USER.AUTH"`, `"$SYS.REQ.USER.AUTH auth-service"`), none)
	})
	t.Run("a comment that names the marks", func(t *testing.T) {
		t.Parallel()
		text := replacedOnce(t, golden(t, "authorization-login-level-1.golden"), "    auth_users: ", "    # auth_users: [\"envoy-login-level-0\"]\n    auth_users: ")
		requireLevel(t, "# server_metadata: {\"envoy-login-level\": \"0\"}\n"+text, loginLevels()[2])
	})

	const (
		metadata  = `server_metadata: {"envoy-login-level": "1"}` + "\n"
		levelName = `, "envoy-login-level-1"]`
		entry     = `["$SYS.REQ.USER.AUTH envoy-auth-1"]`
		plain     = `["$SYS.REQ.USER.AUTH"]`
	)
	change := func(from, to string) func(*testing.T, string) string {
		return func(t *testing.T, text string) string { return replacedOnce(t, text, from, to) }
	}
	hostSubscribes := func(rules string) func(*testing.T, string) string {
		return func(t *testing.T, text string) string {
			lines := strings.Split(text, "\n")
			at := slices.Index(lines, "    # example-host") + 1
			require.Positive(t, at)
			before, _, found := strings.Cut(lines[at], `"subscribe": `)
			require.True(t, found)
			lines[at] = before + rules + "}}"
			return strings.Join(lines, "\n")
		}
	}
	t.Run("a level's queue on another subject", func(t *testing.T) {
		t.Parallel()
		text := hostSubscribes(`"subscribe": {"allow": ["orders.new envoy-auth-1"]}`)(t, golden(t, "authorization-login-level-none.golden"))
		requireLevel(t, text, none)
	})
	t.Run("a subject that holds a mark's words", func(t *testing.T) {
		t.Parallel()
		for _, subject := range []string{"orders.auth_users", "orders.envoy-login-level.events", "orders.server_metadata"} {
			for _, level := range loginLevels() {
				text := hostSubscribes(`"subscribe": {"allow": ["_INBOX.>", "`+subject+`"]}`)(t, golden(t, "authorization-login-level-"+level.name+".golden"))
				requireLevel(t, text, level)
			}
		}
	})
	t.Run("two metadata lines, of which nats-server keeps the last", func(t *testing.T) {
		t.Parallel()
		text := replacedOnce(t, golden(t, "authorization-login-level-1.golden"), "server_metadata: ", "server_metadata: {\"envoy-login-level\": \"0\"}\nserver_metadata: ")
		requireLevel(t, text, loginLevels()[2])
		requireServerReadsLevel(t, text, loginLevels()[2])
	})
	t.Run("the keys of the users in another order", func(t *testing.T) {
		t.Parallel()
		const first, second = "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD", "UAUK2YFQ7SM5YNV4VH6NPEKN3UZVY43S4JUE5767FR4CX76R7E7JTWYJ"
		text := replacedOnce(t, golden(t, "authorization-login-level-1.golden"), `"`+first+`", "`+second+`"`, `"`+second+`", "`+first+`"`)
		requireLevel(t, text, loginLevels()[2])
	})
	t.Run("a user with an empty entry", func(t *testing.T) {
		t.Parallel()
		text := hostSubscribes(`"subscribe": {"allow": ["", "_INBOX.>"]}`)(t, golden(t, "authorization-login-level-1.golden"))
		requireLevel(t, text, loginLevels()[2])
	})
	type refusedFile struct {
		name, golden string
		change       func(*testing.T, string) string
		err          string
	}
	rows := []refusedFile{
		{"a text cut in the authorization block", "1", func(_ *testing.T, text string) string { return text[:len(text)/2] }, "auth.conf: "},
		{"a text cut in the metadata", "1", change(metadata, `server_metadata: {"envoy-login-level": "1`), "auth.conf: "},

		{"the entry alone at another level", "1", change(entry, `["$SYS.REQ.USER.AUTH envoy-auth-2"]`), "example-auth"},
		{"the entry alone at level 0", "1", change(entry, `["$SYS.REQ.USER.AUTH envoy-auth"]`), "example-auth"},
		{"the entry alone without its queue", "1", change(entry, plain), "example-auth"},
		{"the entry alone with a queue of no level", "1", change(entry, `["$SYS.REQ.USER.AUTH envoy-auth-none"]`), "example-auth"},
		{"the entry alone with every queue", "1", change(entry, `["$SYS.REQ.USER.AUTH >"]`), "example-auth"},
		{"the entry alone on a wildcard", "1", change(entry, `["$SYS.REQ.USER.* envoy-auth-1"]`), "example-auth"},
		{"the entry gone", "1", change(entry, `["_INBOX.>"]`), "no user"},

		{"the metadata alone at another level", "1", change(metadata, `server_metadata: {"envoy-login-level": "0"}`+"\n"), "auth_users"},
		{"the metadata alone gone", "1", change(metadata, ""), "server_metadata"},
		{"the metadata alone a number", "1", change(metadata, `server_metadata: {"envoy-login-level": 1}`+"\n"), "server_metadata"},
		{"the metadata of level 0 alone a number", "0", change(`{"envoy-login-level": "0"}`, `{"envoy-login-level": 0}`), "server_metadata"},
		{"the metadata alone in another spelling", "1", change(metadata, `server_metadata: {"envoy-login-level": "01"}`+"\n"), "server_metadata"},
		{"the metadata alone under another key", "1", change(metadata, `server_metadata: {"login-level": "1"}`+"\n"), "server_metadata"},
		{"the metadata alone no map", "1", change(metadata, "server_metadata: \"envoy\"\n"), "server_metadata is no block"},

		{"the name alone at another level", "1", change(levelName, `, "envoy-login-level-0"]`), "auth_users"},
		{"the name alone gone", "1", change(levelName, "]"), "auth_users"},
		{"the name alone in another spelling", "1", change(levelName, `, "envoy-login-level-01"]`), "auth_users"},
		{"the name alone twice", "1", change(levelName, `, "envoy-login-level-1", "envoy-login-level-1"]`), "auth_users"},
		{"the name alone after another level's", "1", change(levelName, `, "envoy-login-level-0", "envoy-login-level-1"]`), "auth_users"},
		{"the name alone not last", "1", change(levelName, `, "envoy-login-level-1", "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF"]`), "auth_users"},

		{"the login user as the user of a client with no credential", "1", func(_ *testing.T, text string) string {
			return text + `no_auth_user: "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN"` + "\n"
		}, "no_auth_user is example-auth"},
		{"no curve key", "1", change("    xkey: \"XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL\"\n", ""), "auth_callout holds no xkey"},
		{"no issuer", "1", change("    issuer: \"AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G\"\n", ""), "auth_callout holds no issuer"},
		{"an issuer that is no account key", "1", change("issuer: \"AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G\"", `issuer: "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF"`), "auth_callout holds no issuer"},
		{"an issuer with a wrong checksum", "1", change("AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3G", "AB2TCXFBYSIN24KFPVJARBN5CHCL4ZCV5SBWSONTZ2WYXS3XTAEK6S3A"), "auth_callout holds no issuer"},
		{"a curve key that is a user's", "1", change("XBVCTZK3PV5Y7TBIVYTDZBP3O2YGHUUL7MMENN4DTZIREJCPGLTAF6EL", "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF"), "auth_callout holds no xkey"},
		{"a callout in an account beside the login user's", "1", change("    auth_users: ", "    account: \"STORE\"\n    auth_users: "), `auth_callout names the account "STORE"`},
		{"a callout in an account with no name", "1", change("    auth_users: ", "    account: \"\"\n    auth_users: "), `auth_callout names the account ""`},
		{"the login user judged by the auth service", "1", change(`, "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", "envoy-login-level-1"`, `, "envoy-login-level-1"`), "auth_users does not hold"},
		{"a key of no user past the auth service", "1", change(levelName, `, "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF", "envoy-login-level-1"]`), "auth_users does not hold"},
		{"another rule beside the entry", "1", change(`"subscribe": {"allow": `+entry, `"sub": {"allow": [">"]}, "subscribe": {"allow": `+entry), "holds the key sub"},

		{"a queue and nothing else", "none", change(plain, entry), "server_metadata"},
		{"the old queue and a name", "none-queued", change("\"]\n    xkey: ", `", "envoy-login-level-0"]`+"\n    xkey: "), "server_metadata"},
		{"the old queue and the metadata", "none-queued", func(_ *testing.T, text string) string {
			return text + `server_metadata: {"envoy-login-level": "0"}` + "\n"
		}, "auth_users"},
		{"a name and nothing else", "none", change("\"]\n    xkey: ", "\""+levelName+"\n    xkey: "), "server_metadata"},
		{"the metadata and nothing else", "none", func(_ *testing.T, text string) string { return text + metadata }, "auth_users"},
		{"the metadata and the name, and no queue", "1", change(entry, plain), "example-auth"},
		{"the metadata of a hub whose callout is gone", "1", func(t *testing.T, text string) string {
			start, end := strings.Index(text, "  auth_callout {\n"), strings.Index(text, "  timeout: 2\n")
			require.Positive(t, start)
			require.Greater(t, end, start)
			return text[:start] + text[end:]
		}, "auth_users"},

		{"a second entry of the login user", "1", change(entry, `["$SYS.REQ.USER.AUTH envoy-auth-1", "_INBOX.>"]`), "example-auth"},
		{"a second plain entry of the login user", "1", change(entry, `["$SYS.REQ.USER.AUTH envoy-auth-1", "$SYS.REQ.USER.AUTH"]`), "example-auth"},
		{"a deny of the login user", "1", change(entry, entry+`, "deny": ["notifications.>"]`), "example-auth"},
		{"a second user by >", "1", hostSubscribes(`"subscribe": {"allow": [">"]}`), "example-host"},
		{"a second user on the level's queue", "1", hostSubscribes(`"subscribe": {"allow": ["$SYS.REQ.USER.AUTH envoy-auth-1"]}`), "example-host"},
		{"a second user whose deny covers one queue", "1", hostSubscribes(`"subscribe": {"allow": [">"], "deny": ["$SYS.REQ.USER.AUTH envoy-auth-1"]}`), "example-host"},
		{"a second user with no subscribe rules", "1", hostSubscribes(`"publish": {}`), "example-host"},

		{"two metadata lines, the last one at another level", "1", change(metadata, metadata+`server_metadata: {"envoy-login-level": "0"}`+"\n"), "auth_users"},
		{"two auth_users lines, the last one without the level", "1", change("    auth_users: ", "    auth_users: [\"envoy-login-level-1\"]\n    auth_users: [\"UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF\"]\n    # auth_users: "), "auth_users"},
		{"the login user's rules under another name", "1", change(`"subscribe": {"allow": `+entry, `"sub": {"allow": `+entry), "the key sub"},
		{"a block's rules for its users", "1", change("  users: [\n", "  default_permissions: {}\n  users: [\n"), "the key default_permissions"},
	}
	const (
		judge     = `, "` + judgeEntry + `"]`
		named     = `, "` + judgeName + `"]`
		oneMark   = "one of the judge's two marks without the other"
		misplaced = "twice or before its end"
	)
	for _, level := range judgedLevels() {
		answers := `["` + level.entryBesideTheJudges() + `"`
		for _, row := range []refusedFile{
			{name: "its name alone", change: change(judge, "]"), err: oneMark},
			{name: "its queue alone", change: change(named, "]"), err: oneMark},
			{name: "its name twice", change: change(named, `, "`+judgeName+`"`+named), err: misplaced},
			{name: "its name before a key", change: change(named, `, "`+judgeName+`", "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF"]`), err: misplaced},
			{name: "a plain entry beside its own", change: change(answers+judge, `["$SYS.REQ.USER.AUTH"`+judge), err: "example-auth"},
			{name: "its entry first", change: change(answers+judge, `["`+judgeEntry+`", "`+level.entryBesideTheJudges()+`"]`), err: "example-auth"},
			{name: "a third entry", change: change(judge, `, "`+judgeEntry+`", "_INBOX.>"]`), err: "example-auth"},
			{name: "a second user in its queue", change: hostSubscribes(`"subscribe": {"allow": ["` + judgeEntry + `"]}`), err: "example-host"},
		} {
			row.name, row.golden = "the judge at level "+level.name+": "+row.name, level.name+"-judge"
			rows = append(rows, row)
		}
	}
	for _, row := range rows {
		t.Run("refuses "+row.name, func(t *testing.T) {
			t.Parallel()
			text := row.change(t, golden(t, "authorization-login-level-"+row.golden+".golden"))
			for range 50 {
				level, set, err := core.LoginLevelOf([]byte(text))
				require.ErrorContains(t, err, row.err)
				require.ErrorContains(t, err, "auth.conf: ")
				require.False(t, set)
				require.Zero(t, level)
			}
		})
	}
}

func TestLoginLevelOfACalloutInAnotherAccount(t *testing.T) {
	t.Parallel()
	level := loginLevels()[2]
	for _, render := range loginLevelRenders(t) {
		if render.a.Layout == natslayout.StepNone || render.a.Layout == natslayout.StepNative {
			continue
		}
		t.Run(render.name, func(t *testing.T) {
			t.Parallel()
			a := render.a
			a.LoginLevel = level.level
			text, err := a.Render(hubHeader)
			require.NoError(t, err)
			line := "    account: \"" + natslayout.ClientsAccount + "\"\n"
			for _, other := range []string{"", "    account: \"STORE\"\n"} {
				_, set, err := core.LoginLevelOf([]byte(replacedOnce(t, text, line, other)))
				require.ErrorContains(t, err, `is a user of the account "`+natslayout.ClientsAccount+`"`, "the callout's line %q", other)
				require.False(t, set)
			}
		})
	}
}

func TestLoginLevelAnnotation(t *testing.T) {
	t.Parallel()
	for _, render := range loginLevelRenders(t) {
		t.Run(render.name, func(t *testing.T) {
			t.Parallel()
			callouts := map[string]string{}
			var others map[string]string
			for _, level := range loginLevels() {
				for _, judge := range []bool{false, true} {
					name := fmt.Sprintf("level %s, judge %t", level.name, judge)
					a := render.a
					a.LoginLevel, a.LoginJudge = level.level, judge
					annotations, err := core.PodTemplateAnnotations(a)
					require.NoError(t, err)
					callout := annotations[core.AuthCalloutAnnotation]
					require.NotEmpty(t, callout)
					require.NotContains(t, callouts, callout, "%s and %s carry one callout annotation", callouts[callout], name)
					callouts[callout] = name
					delete(annotations, core.AuthCalloutAnnotation)
					if others == nil {
						others = annotations
						require.NotEmpty(t, others[core.DenyRenderAnnotation])
					}
					require.Equal(t, others, annotations, "%s changes another annotation, the deny digest among them", name)
				}
			}
		})
	}
}
