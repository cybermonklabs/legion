package core_test

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

const stepRenderConf = `authorization {
  users: [
    # example-auth
    {"nkey": "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", "permissions": {"publish": {"allow": ["$SYS._INBOX.>"]}, "subscribe": {"allow": ["$SYS.REQ.USER.AUTH"]}}}
  ]
}
accounts {
  JETSTREAM {
    jetstream: enabled
    users: [
      # example-store
      {"nkey": "UCKA5BQ7T62SA4THAXWQYT3TKRWD6SGKDXMPYZR2D7EQBYBTWA4RPYVW", "permissions": {"publish": {"allow": ["$JS.API.>"]}, "subscribe": {"allow": ["_INBOX_envoy.>"]}}}
    ]
  }
  CLIENTS {
    users: [
      # example-listener
      {"nkey": "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", "permissions": {"publish": {"allow": ["notifications.>"], "deny": ["notifications.dispatch.>"]}, "subscribe": {"allow": ["_INBOX.>"]}}}
      # example-daemon
      {"nkey": "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF", "permissions": {"publish": {"allow": ["$JS.API.CONSUMER.>"]}, "subscribe": {"allow": ["_INBOX.>"]}}}
    ]
  }
}
server_tags: ["envoy-layout-first-hold"]
`

// ConfUsers reads every user of an auth.conf, the top-level block's and then each account's, the
// accounts in sorted order and the users of each in the text's order, each named by the comment
// line before it, with its nkey.
func TestConfUsersReadsEveryBlock(t *testing.T) {
	t.Parallel()
	rules := func(allow, deny []string) *core.Rules { return &core.Rules{Allow: allow, Deny: deny} }
	for _, row := range []struct {
		name string
		conf string
		want []core.ConfUser
	}{
		{"top-level", `authorization {
  users: [
    # example-a
    {"nkey": "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", "permissions": {"publish": {"allow": ["notifications.>"], "deny": ["notifications.ci.>"]}, "subscribe": {"allow": ["_INBOX.>"]}}}
    # example-b
    {"nkey": "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", "permissions": {"publish": {"allow": ["a.>"]}, "subscribe": {"allow": ["b.>"], "deny": ["b.c"]}}}
  ]
}
`, []core.ConfUser{
			{Name: "example-a", NKey: "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", Publish: rules([]string{"notifications.>"}, []string{"notifications.ci.>"}), Subscribe: rules([]string{"_INBOX.>"}, nil)},
			{Name: "example-b", NKey: "UBERXOSHFHFLL7YEXXH7RYEJLK455TF4BOZLIHD5R6NF5FFISNHEXIZO", Publish: rules([]string{"a.>"}, nil), Subscribe: rules([]string{"b.>"}, []string{"b.c"})},
		}},
		{"accounts-block", stepRenderConf, []core.ConfUser{
			{Name: "example-auth", NKey: "UD5BKU3BU7COAOUCXHGXWOSLNVLL4TEXCWPJHDUQE4C47ZNOYFOZVKUN", Publish: rules([]string{"$SYS._INBOX.>"}, nil), Subscribe: rules([]string{"$SYS.REQ.USER.AUTH"}, nil)},
			{Account: "CLIENTS", Name: "example-listener", NKey: "UCVLUXHFBITELHZUNIQG35K5PGQJIP6RX4LUG32L5I22JL7VGXKJQ4BV", Publish: rules([]string{"notifications.>"}, []string{"notifications.dispatch.>"}), Subscribe: rules([]string{"_INBOX.>"}, nil)},
			{Account: "CLIENTS", Name: "example-daemon", NKey: "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF", Publish: rules([]string{"$JS.API.CONSUMER.>"}, nil), Subscribe: rules([]string{"_INBOX.>"}, nil)},
			{Account: "JETSTREAM", Name: "example-store", NKey: "UCKA5BQ7T62SA4THAXWQYT3TKRWD6SGKDXMPYZR2D7EQBYBTWA4RPYVW", Publish: rules([]string{"$JS.API.>"}, nil), Subscribe: rules([]string{"_INBOX_envoy.>"}, nil)},
		}},
		{"no-permissions", `authorization {
  users: [
    {"nkey": "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4"}
  ]
}
`, []core.ConfUser{{Name: "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4", NKey: "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := core.ConfUsers([]byte(row.conf))
			require.NoError(t, err)
			require.Equal(t, row.want, got)
		})
	}
	users, err := core.ConfUsers([]byte(`accounts { a { users: [{nkey: "UA"}] }, A { users: [{nkey: "UB"}] } }`))
	require.NoError(t, err, "two accounts whose names differ in case alone")
	require.Len(t, users, 2)
}

// TestConfUsersTakesOnlyWhatARenderWrites gives a file in a form that no render writes. nats-server takes
// most of them, and reads some in another way than a reader of the known names would.
func TestConfUsersTakesOnlyWhatARenderWrites(t *testing.T) {
	t.Parallel()
	user := func(fields string) string { return `authorization { users: [{nkey: "UA", ` + fields + `}] }` }
	for _, row := range []struct{ name, conf, err string }{
		{"a text that does not parse", "authorization { users: [ {nkey: ", "line 1"},
		{"a carriage return", "authorization { users: [] }\n# a\rAccounts {}\n", "carriage return"},
		{"a variable", user(`permissions: {"ſubscribe": {allow: ["a"]}, publish: $ſubscribe}`), "line 1"},
		{"an unquoted text", `authorization { users: [{nkey: UA}] }`, "line 1"},
		{"the authorization block in capitals", `AUTHORIZATION { users: [] }`, "its top level holds the key AUTHORIZATION"},
		{"the accounts block in capitals beside it", "accounts {}\nAccounts {}", "its top level holds the key Accounts"},
		{"a setting of the server", "authorization {}\nport: 4222", "its top level holds the key port"},
		{"the block's own user", `authorization { user: "a", password: "b" }`, "authorization holds the key password"},
		{"the block's default permissions", `authorization { default_permissions: {publish: {allow: ["b"]}}, users: [] }`, "authorization holds the key default_permissions"},
		{"an account's default permissions", `accounts { A { default_permissions: {}, users: [] } }`, "accounts.A holds the key default_permissions"},
		{"a second users list", `accounts { A { users: [], Users: [] } }`, "accounts.A holds the key Users"},
		{"a second callout block", `authorization { auth_callout: {}, auth_hook: {} }`, "authorization holds the key auth_hook"},
		{"the callout's users under another name", `authorization { auth_callout: {users: ["UA"]} }`, "authorization.auth_callout holds the key users"},
		{"another entry of the metadata", `server_metadata: {"region": "example"}`, "server_metadata holds the key region"},
		{"a user with a password", `authorization { users: [{user: "a", password: "b"}] }`, "authorization.users[0] holds the key password"},
		{"a user with no key", `authorization { users: [{permissions: {}}] }`, "authorization.users[0] holds no nkey"},
		{"a user's key in capitals", `authorization { users: [{NKEY: "UA"}] }`, "authorization.users[0] holds the key NKEY"},
		{"permissions under another name", user(`permission: {}`), "authorization.users[0] holds the key permission"},
		{"publish under another name", user(`permissions: {import: {allow: ["b"]}}`), "permissions holds the key import"},
		{"subscribe under another name", user(`permissions: {sub: {allow: ["b"]}}`), "permissions holds the key sub"},
		{"subscribe in another letter", user(`permissions: {"ſubscribe": {allow: ["b"]}}`), "permissions holds the key ſubscribe"},
		{"a deny in capitals", user(`permissions: {publish: {allow: ["b"], Deny: ["c"]}}`), "publish holds the key Deny"},
		{"rules that are a list", user(`permissions: {publish: ["b"]}`), "permissions.publish is no block"},
		{"rules that are a subject", user(`permissions: {publish: "b"}`), "permissions.publish is no block"},
		{"an allow that is a subject", user(`permissions: {publish: {allow: "b"}}`), "permissions.publish.allow is no list"},
		{"an allow that holds a number", user("permissions: {publish: {allow: [1\n]}}"), "permissions.publish.allow[0] is no text"},
		{"users that are a block", `authorization { users: {} }`, "authorization.users is no list"},
		{"a fallback user that is no text", `no_auth_user: 1`, "no_auth_user is no text"},
		{"a user that is a text", `authorization { users: ["UA"] }`, "authorization.users[0] is no block"},
		{"accounts that are a list", `accounts: []`, "accounts is no block"},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			users, err := core.ConfUsers([]byte(row.conf))
			require.ErrorContains(t, err, "auth.conf: ")
			require.ErrorContains(t, err, row.err)
			require.Empty(t, users)
		})
	}
}

func withDeny(a core.Authorization, name, entry string) core.Authorization {
	users := slices.Clone(a.Users)
	for i, u := range users {
		if u.Name == name {
			publish := *u.Publish
			publish.Deny = append(slices.Clone(publish.Deny), entry)
			users[i].Publish = &publish
		}
	}
	a.Users = users
	return a
}

// The deny digest changes exactly when a render adds or drops a deny of a user (also one whose
// string another user already holds), renames a user with a deny, or gives an explicit permissions
// writer that publishes under the JetStream API its held grant, which adds the denies of $JS.API.>
// and $JS.ACK.>; a step, the held render's marker alone, a user moved into an account, an
// allow-only change, a custom static allow narrowed or widened across a flow-control form among
// them, and a user added with no deny leave it as it was.
func TestTheDenyDigestChangesExactlyWithADeny(t *testing.T) {
	t.Parallel()
	render := func(t *testing.T, a core.Authorization) string {
		t.Helper()
		text, err := a.Render(hubHeader)
		require.NoError(t, err)
		return text
	}
	digest := func(t *testing.T, text string) string {
		t.Helper()
		got, err := core.DenyRenderDigestOf([]byte(text))
		require.NoError(t, err)
		require.NotEmpty(t, got)
		return got
	}
	custom := func(allow string) core.User {
		return core.User{
			Name: "example-custom", NKey: "UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA", Kind: core.KindPermissions,
			Publish:   &core.Rules{Allow: []string{allow}, Deny: core.RequiredDenySubjects()},
			Subscribe: &core.Rules{Allow: []string{"_INBOX.>"}}, HasSeed: true,
		}
	}
	base := defaultRenderInput(t)
	base.Users = append(base.Users, custom(">"))
	baseText := render(t, base)
	before := digest(t, baseText)
	require.Equal(t, before, digest(t, baseText), "the digest of one text is one digest")

	renamed := base
	renamed.Users = slices.Clone(base.Users)
	renamed.Users[0].Name = "example-listener-renamed"
	allowOnly := base
	allowOnly.Users = slices.Clone(base.Users)
	listenerPublish := *base.Users[0].Publish
	listenerPublish.Allow = append(slices.Clone(listenerPublish.Allow), "$JS.API.STREAM.INFO.ENVOY_EXTRA")
	allowOnly.Users[0].Publish = &listenerPublish
	narrowed := base
	narrowed.Users = append(slices.Clone(base.Users[:len(base.Users)-1]), custom("$JS.FC.>"))
	widened := narrowed
	widened.Users = append(slices.Clone(base.Users[:len(base.Users)-1]), custom("$JS.FC.KV_envoy_context_records.epoch-7.>"))
	noDeny := base
	noDeny.Users = append(slices.Clone(base.Users), core.User{
		Name: "example-reader", NKey: "UBZEZDPQNFYMZ4J4XOLTB2IN5PBPZ6FZEGY55R623A4GPBPZLTQFKDYV",
		Publish: &core.Rules{Allow: []string{"$JS.API.INFO"}}, Subscribe: &core.Rules{Allow: []string{"_INBOX_reader.>"}}, HasSeed: true,
	})
	dropped := base
	dropped.Users = slices.Clone(base.Users)
	droppedPublish := *base.Users[0].Publish
	droppedPublish.Deny = droppedPublish.Deny[1:]
	dropped.Users[0].Publish = &droppedPublish
	lines := strings.Split(baseText, "\n")
	at := slices.Index(lines, "    # example-custom")
	require.Positive(t, at, "the render writes no example-custom")
	accountMoved := strings.Join(slices.Concat(lines[:at], lines[at+2:]), "\n") +
		"accounts {\n  CLIENTS {\n    users: [\n  " + lines[at] + "\n  " + lines[at+1] + "\n    ]\n  }\n}\n"
	heldWriter := kindedRenderInput(t)
	heldWriter.Users = append(heldWriter.Users, custom(">"))
	heldWriter.Held = true

	for _, row := range []struct {
		name    string
		text    string
		changes bool
	}{
		{"deny-added", render(t, withDeny(base, "example-daemon", "notifications.envoy.example.>")), true},
		{"deny-dropped", render(t, dropped), true},
		{"shared-deny-string", render(t, withDeny(base, "example-daemon", "notifications.ci.>")), true},
		{"deny-user-renamed", render(t, renamed), true},
		{"held-api-writer", render(t, heldWriter), true},
		{"step-entered", baseText + "server_tags: [\"envoy-layout-first-hold\"]\n", false},
		{"held-render-entered", baseText + core.HeldRenderMarker + "\n", false},
		{"account-moved", accountMoved, false},
		{"grant-only", render(t, allowOnly), false},
		{"custom-allow-narrowed", render(t, narrowed), false},
		{"custom-allow-widened", render(t, widened), false},
		{"no-deny-user-added", render(t, noDeny), false},
		{"header-changed", strings.Replace(baseText, hubHeader[0], "Another header.", 1), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			require.NotEqual(t, baseText, row.text, "the row changes nothing")
			require.Equal(t, row.changes, digest(t, row.text) != before)
		})
	}
	t.Run("step-changed", func(t *testing.T) {
		t.Parallel()
		for _, tags := range []string{
			`["envoy-private-projects", "envoy-layout-first-hold"]`,
			`["envoy-private-projects", "envoy-layout-containment"]`,
			`["envoy-private-projects"]`,
		} {
			require.Equal(t, before, digest(t, baseText+"server_tags: "+tags+"\n"), "server_tags %s", tags)
		}
	})
	t.Run("held-render-left", func(t *testing.T) {
		t.Parallel()
		held := baseText + core.HeldRenderMarker + "\n"
		require.Equal(t, digest(t, held), digest(t, baseText))
	})
	t.Run("step-render-clients-deny", func(t *testing.T) {
		t.Parallel()
		changed := strings.Replace(stepRenderConf, `{"allow": ["$JS.API.CONSUMER.>"]}`, `{"allow": ["$JS.API.CONSUMER.>"], "deny": ["notifications.envoy.hold.barrier"]}`, 1)
		require.NotEqual(t, stepRenderConf, changed)
		require.NotEqual(t, digest(t, stepRenderConf), digest(t, changed))
	})
}

// A step and the held render each roll the pods through an annotation of their own and keep the
// deny-render annotation: defaultRenderInput's render at no step and at each layout step carries a
// callout annotation of its own and one deny-render annotation; a release render and its held
// render carry one callout annotation, and HeldRenderAnnotation on the held render alone.
func TestEachRenderStateRollsThroughItsOwnAnnotation(t *testing.T) {
	t.Parallel()
	annotations := func(t *testing.T, a core.Authorization) map[string]string {
		t.Helper()
		got, err := core.PodTemplateAnnotations(a)
		require.NoError(t, err)
		return got
	}
	base := defaultRenderInput(t)
	base.StaticPublishDeny = fanoutDenies
	release := annotations(t, base)
	callouts := map[string]natslayout.Step{release[core.AuthCalloutAnnotation]: natslayout.StepNone}
	for _, step := range layoutSteps {
		a := base
		a.Layout = step
		got := annotations(t, a)
		require.NotContains(t, callouts, got[core.AuthCalloutAnnotation], "%s and %q carry one callout annotation", step, callouts[got[core.AuthCalloutAnnotation]])
		callouts[got[core.AuthCalloutAnnotation]] = step
		require.Equal(t, release[core.DenyRenderAnnotation], got[core.DenyRenderAnnotation], "%s carries a deny-render annotation of its own", step)
		require.NotContains(t, got, core.HeldRenderAnnotation, "%s, no held render, carries the held render's annotation", step)
	}

	a := kindedRenderInput(t)
	unheld := annotations(t, a)
	a.Held = true
	held := annotations(t, a)
	require.NotContains(t, unheld, core.HeldRenderAnnotation, "the release render carries the held render's annotation")
	require.NotEmpty(t, held[core.HeldRenderAnnotation], "the held render carries no annotation of its own")
	require.Equal(t, unheld[core.AuthCalloutAnnotation], held[core.AuthCalloutAnnotation], "the held render changes the callout annotation")
}

// The default render's pod-template annotations are the session user's key, the callout lines'
// digest and the deny-render annotation, which names the render's own deny digest; that digest
// differs from the one of default-render-main.golden, a render without the barrier deny.
func TestTheReleaseRenderRollsTheHubOnce(t *testing.T) {
	t.Parallel()
	a := defaultRenderInput(t)
	text, err := a.Render(nil)
	require.NoError(t, err)
	release, err := core.DenyRenderDigestOf([]byte(text))
	require.NoError(t, err)
	callout := sha256.Sum256([]byte(a.CalloutLines()))
	mains := map[string]string{
		"envoy-infra.sjawhar.dev/no-auth-user": "UAZUULVPMGDGSEXFS26DBYEAMLBGWFX6HKOCQGIWTDBZARXTK3VRF5W5",
		"envoy-infra.sjawhar.dev/auth-callout": hex.EncodeToString(callout[:]),
	}
	got, err := core.PodTemplateAnnotations(a)
	require.NoError(t, err)
	require.Equal(t, release, got[core.DenyRenderAnnotation], "the release render's annotation names its own deny digest")
	delete(got, core.DenyRenderAnnotation)
	require.Equal(t, mains, got, "the release render's other annotations are main's")

	mainDigest, err := core.DenyRenderDigestOf([]byte(golden(t, defaultRenderGolden)))
	require.NoError(t, err)
	require.NotEqual(t, mainDigest, release, "main's render and the release's hold the same denies")
}
