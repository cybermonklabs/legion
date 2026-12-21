package core_test

import (
	"crypto/sha256"
	"encoding/hex"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
)

// stepRenderConf is an auth.conf in the shape a step's render writes, by hand, since the step
// render is not this file's: the auth service's user in the top-level block, then an accounts block
// whose users sit in JETSTREAM and CLIENTS, written out of sorted order, and the step's tag.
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
// line before it, with its nkey, and normalizes each permission from the three forms nats-server
// reads. nkey: each keyed user's NKey is its entry's nkey, in the top-level block and an accounts
// block, and a user with none has "".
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
		{"subject-form", `authorization {
  users: [
    # example-subject
    {
      nkey: UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG
      permissions: { publish: "notifications.>", subscribe: "_INBOX.>" }
    }
  ]
}
`, []core.ConfUser{{Name: "example-subject", NKey: "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG", Publish: rules([]string{"notifications.>"}, nil), Subscribe: rules([]string{"_INBOX.>"}, nil)}}},
		{"list-form", `authorization {
  users: [
    # example-list
    {nkey: UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD, permissions: {publish: ["a.>", "b.>"], subscribe: ["_INBOX.>"]}}
  ]
}
`, []core.ConfUser{{Name: "example-list", NKey: "UDCQRANOFSHHJXENVBTXNFSRUDIUXGXPNWC5ABJFJ7GBPO27F7UIBVXD", Publish: rules([]string{"a.>", "b.>"}, nil), Subscribe: rules([]string{"_INBOX.>"}, nil)}}},
		{"map-form", `authorization {
  users: [
    # example-map
    {nkey: UD466L6EBCM3YY5HEGHJANNTN4LSKTSUXTH7RILHCKEQMQHTBNLHJJXT, permissions: {publish: {allow: ">", deny: ["notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"]}, subscribe: {allow: ["_INBOX.>"], deny: "_INBOX.x"}}}
  ]
}
`, []core.ConfUser{{Name: "example-map", NKey: "UD466L6EBCM3YY5HEGHJANNTN4LSKTSUXTH7RILHCKEQMQHTBNLHJJXT", Publish: rules([]string{">"}, []string{"notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}), Subscribe: rules([]string{"_INBOX.>"}, []string{"_INBOX.x"})}}},
		{"no-permissions", `authorization {
  users: [
    # example-open
    {nkey: UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4}
    {user: example-password, password: placeholder}
  ]
}
`, []core.ConfUser{{Name: "example-open", NKey: "UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4"}, {Name: "example-password"}}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			got, err := core.ConfUsers([]byte(row.conf))
			require.NoError(t, err)
			require.Equal(t, row.want, got)
		})
	}
	t.Run("nkey", func(t *testing.T) {
		t.Parallel()
		got, err := core.ConfUsers([]byte(`authorization {
  users: [
    {nkey: UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4}
    {user: example-password, password: placeholder}
  ]
}
accounts {
  CLIENTS {
    users: [
      {nkey: UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG}
    ]
  }
}
`))
		require.NoError(t, err)
		var keys []string
		for _, u := range got {
			keys = append(keys, u.NKey)
		}
		require.Equal(t, []string{"UDOLL5K64CAO7IWO3XJTHILQNTX2L4MQ7IWIAATEEPU42KK2I4QTPOT4", "", "UCYF4CJJNU55NFRALQXGPOAZRM5R5JBXI6OAZB2BHWJ4QTTB5XHFENDG"}, keys,
			"each keyed user's nkey, in the top-level block and an accounts block, and none for a user with none")
	})
	_, err := core.ConfUsers([]byte("authorization { users: [ {nkey: "))
	require.Error(t, err, "a text nats-server cannot parse")
}

// withDeny is a's user name with entry added to its publish deny.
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
// string another user already holds), renames a user with a deny, changes step, or enters or
// leaves the held render; an allow-only change, a custom static allow narrowed or widened across a
// flow-control form among them, and a user added with no deny leave it as it was.
func TestTheDenyDigestChangesExactlyWithADenyAStepOrTheHeldRender(t *testing.T) {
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
			Name: "example-custom", NKey: "UCNPQVMRWOOJWCD7XDVLH6MEOVFBMTV4LAQSKZYROSETYJVFAWDMNKVA",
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

	for _, row := range []struct {
		name    string
		text    string
		changes bool
	}{
		{"deny-added", render(t, withDeny(base, "example-daemon", "notifications.envoy.writer.>")), true},
		{"deny-dropped", render(t, dropped), true},
		{"shared-deny-string", render(t, withDeny(base, "example-daemon", "notifications.ci.>")), true},
		{"deny-user-renamed", render(t, renamed), true},
		{"step-entered", baseText + "server_tags: [\"envoy-layout-first-hold\"]\n", true},
		{"held-render-entered", baseText + core.HeldRenderMarker + "\n", true},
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
		first := digest(t, baseText+"server_tags: [\"envoy-private-projects\", \"envoy-layout-first-hold\"]\n")
		containment := digest(t, baseText+"server_tags: [\"envoy-private-projects\", \"envoy-layout-containment\"]\n")
		require.NotEqual(t, first, containment)
		require.Equal(t, before, digest(t, baseText+"server_tags: [\"envoy-private-projects\"]\n"), "a tag that names no step is no step")
	})
	t.Run("held-render-left", func(t *testing.T) {
		t.Parallel()
		held := baseText + core.HeldRenderMarker + "\n"
		require.NotEqual(t, digest(t, held), digest(t, baseText))
	})
	t.Run("step-render-clients-deny", func(t *testing.T) {
		t.Parallel()
		changed := strings.Replace(stepRenderConf, `{"allow": ["$JS.API.CONSUMER.>"]}`, `{"allow": ["$JS.API.CONSUMER.>"], "deny": ["notifications.envoy.hold.barrier"]}`, 1)
		require.NotEqual(t, stepRenderConf, changed)
		require.NotEqual(t, digest(t, stepRenderConf), digest(t, changed))
	})
	t.Run("unknown-step", func(t *testing.T) {
		t.Parallel()
		_, err := core.DenyRenderDigestOf([]byte(baseText + "server_tags: [\"envoy-layout-serving\"]\n"))
		require.ErrorContains(t, err, "envoy-layout-serving")
	})
}

// The release render's pod-template annotations are main's, the session user's key and the
// callout lines' digest, with the deny-render annotation added, so the release changes the pod
// template once and rolls each clustered hub's pods once. main's render and the release's carry
// different deny digests.
func TestTheReleaseRenderRollsTheHubOnce(t *testing.T) {
	t.Parallel()
	require.Equal(t, "envoy-infra.sjawhar.dev/deny-render", core.DenyRenderAnnotation)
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
