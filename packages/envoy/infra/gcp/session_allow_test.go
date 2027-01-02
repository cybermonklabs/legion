package gcp_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/pulumi/pulumi/sdk/v3/go/property"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/infra/gcp"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/natsgrant"
)

const sessionAllowReply = "_INBOX.example"

var (
	sessionAllowPublish   = []string{contracts.AgentStreamFramesSubject("example")}
	sessionAllowSubscribe = []string{bus.DeliverSubject("example")}
)

func withSessionAllow(args *gcp.ClusteredNatsHubArgs, publish, subscribe []string) *gcp.ClusteredNatsHubArgs {
	args.SessionUser.Allow = &gcp.SessionUserAllowArgs{Publish: publish, Subscribe: subscribe}
	return args
}

func confUserOf(t *testing.T, authConf, nkey string) core.ConfUser {
	t.Helper()
	users, err := core.ConfUsers([]byte(authConf))
	require.NoError(t, err)
	for _, u := range users {
		if u.NKey == nkey {
			return u
		}
	}
	t.Fatalf("auth.conf has no user with nkey %s:\n%s", nkey, authConf)
	return core.ConfUser{}
}

func changedLines(t *testing.T, before, after string) []string {
	t.Helper()
	was, is := strings.Split(before, "\n"), strings.Split(after, "\n")
	require.Len(t, is, len(was), "the two texts have different numbers of lines")
	var changed []string
	for i := range was {
		if was[i] != is[i] {
			changed = append(changed, is[i])
		}
	}
	return changed
}

// sessionUser.allow puts its two lists in the session user's entry in place of its grant's allow
// lists, and keeps the entry's denies: so the one line of auth.conf that changes is that entry, and
// nothing else of the hub changes, its pod annotations included, which a server's restart follows.
// In the held render, each entry that lies within an entry the held render cuts from the session
// grant's publish is cut from the given publish list too, a literal reply subject as well as the
// wildcard, and a list left empty publishes natsgrant.HeldNoPublish alone. Each list may name
// natsgrant.HeldNoPublish, and a subscribe entry may name a queue group within its grant.
func TestTheSessionUsersAllowListsStandInItsEntryAlone(t *testing.T) {
	t.Parallel()
	inert := []string{natsgrant.HeldNoPublish}
	for _, c := range []struct {
		name                            string
		held                            bool
		publish, subscribe, wantPublish []string
	}{
		{"the release render", false, []string{"_INBOX.>", sessionAllowPublish[0]}, sessionAllowSubscribe, []string{"_INBOX.>", sessionAllowPublish[0]}},
		{"the held render", true, []string{"_INBOX.>", sessionAllowPublish[0]}, sessionAllowSubscribe, sessionAllowPublish},
		{"the held render of a reply literal", true, []string{sessionAllowReply, sessionAllowPublish[0]}, sessionAllowSubscribe, sessionAllowPublish},
		{"the held render of a reply publish alone", true, []string{"_INBOX.>"}, sessionAllowSubscribe, inert},
		{"the held render of a reply literal alone", true, []string{sessionAllowReply}, sessionAllowSubscribe, inert},
		{"the release render of the inert subject", false, inert, inert, inert},
		{"the held render of the inert subject", true, inert, inert, inert},
		{"a queue group", false, sessionAllowPublish, []string{sessionAllowSubscribe[0] + " example"}, sessionAllowPublish},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			unset, set := heldRenderArgs(), heldRenderArgs()
			unset.HeldRender, set.HeldRender = c.held, c.held
			before, err := gcp.ResolveClusteredNatsHub(unset)
			require.NoError(t, err)
			after, err := gcp.ResolveClusteredNatsHub(withSessionAllow(set, c.publish, c.subscribe))
			require.NoError(t, err)

			was, is := confUserOf(t, before.AuthConf, keySessions), confUserOf(t, after.AuthConf, keySessions)
			require.Equal(t, c.wantPublish, is.Publish.Allow, "the session user's publish allow list")
			require.Equal(t, c.subscribe, is.Subscribe.Allow, "the session user's subscribe allow list")
			require.Equal(t, was.Publish.Deny, is.Publish.Deny, "the session user's publish denies")
			require.Equal(t, was.Subscribe.Deny, is.Subscribe.Deny, "the session user's subscribe denies")
			changed := changedLines(t, before.AuthConf, after.AuthConf)
			require.Len(t, changed, 1, "auth.conf changes in another line than the session user's entry: %q", changed)
			require.Contains(t, changed[0], `"nkey": "`+keySessions+`"`)

			before.AuthConf, after.AuthConf = "", ""
			require.Equal(t, before, after, "the allow lists change more of the hub than the session user's entry")
		})
	}
}

// The production render of the clustered hub with sessionUser.allow differs from the one without it
// only in lines that hold the session user's entry with the given lists: no resource, pod template or
// annotation of the hub changes but the text of that entry.
func TestTheSessionUsersAllowListsChangeOnlyItsEntryOfTheRender(t *testing.T) {
	t.Parallel()
	shapes := prodRenderShapes()
	i := slices.IndexFunc(shapes, func(s prodRenderShape) bool { return s.shape == "clustered-hub-with-tailnet" })
	require.GreaterOrEqual(t, i, 0, "the production render has no clustered hub with a tailnet")
	unset, set := shapes[i], shapes[i]
	set.inputs = maps.Clone(unset.inputs)
	set.inputs["sessionUser"] = prodRenderObject(map[string]property.Value{
		"name": prodRenderString("example-members"), "nkey": prodRenderString(prodRenderKeySessions),
		"allow": prodRenderObject(map[string]property.Value{
			"publish": prodRenderStrings(sessionAllowPublish...), "subscribe": prodRenderStrings(sessionAllowSubscribe...),
		}),
	})
	changed := changedLines(t, string(prodRenderDocument(t, []prodRenderShape{unset})), string(prodRenderDocument(t, []prodRenderShape{set})))
	require.NotEmpty(t, changed, "sessionUser.allow changes nothing of the render")
	for _, line := range changed {
		for _, want := range []string{prodRenderKeySessions, sessionAllowPublish[0], sessionAllowSubscribe[0]} {
			require.Contains(t, line, want, "a line that sessionUser.allow changes is not the session user's entry with the given lists")
		}
	}
}

// Each list of sessionUser.allow must name at least one subject, since nats-server reads an empty
// allow list as every subject, and each entry must be a subject pattern with no seed; each refusal
// names sessionUser.
func TestTheSessionUsersAllowListsAreRefusedEmptyOrMalformed(t *testing.T) {
	t.Parallel()
	seed, _ := testnats.User(t)
	for _, c := range []struct {
		name               string
		publish, subscribe []string
		want               string
	}{
		{"an empty publish list", nil, sessionAllowSubscribe, "its publish rules admit"},
		{"an empty subscribe list", sessionAllowPublish, []string{}, "subscribe.allow must name at least one entry"},
		{"an entry that is no subject pattern", []string{"_INBOX..example"}, sessionAllowSubscribe, `publish.allow[0] "_INBOX..example" is neither a subject pattern`},
		{"a seed", sessionAllowPublish, []string{seed}, "subscribe.allow[0] holds an nkey seed (not echoed)"},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := gcp.ResolveClusteredNatsHub(withSessionAllow(clusteredArgs(), c.publish, c.subscribe))
			var input *core.InputError
			require.ErrorAs(t, err, &input)
			require.Equal(t, "sessionUser", input.Input)
			require.ErrorContains(t, err, c.want)
			require.NotContains(t, err.Error(), seed, "the refusal echoes the seed")
		})
	}
}

// sessionUser.allow may only narrow the session user's grant: an entry that no entry of the grant's
// allow list in its direction admits, an unrelated subject or a wildcard wider than the grant's own,
// is refused, naming sessionUser and the entry.
func TestTheSessionUsersAllowListsAreRefusedOutsideItsGrant(t *testing.T) {
	t.Parallel()
	for _, c := range []struct {
		name               string
		publish, subscribe []string
		want               string
	}{
		{"an unrelated publish literal", []string{"_EXAMPLE_SESSION.publish"}, sessionAllowSubscribe, `publish.allow[0] "_EXAMPLE_SESSION.publish" is outside the session user's grant`},
		{"a widening publish wildcard", []string{sessionAllowPublish[0], contracts.AgentStreamSubjectPrefix + ">"}, sessionAllowSubscribe, `publish.allow[1] "` + contracts.AgentStreamSubjectPrefix + `>" is outside the session user's grant`},
		{"an unrelated subscribe literal", sessionAllowPublish, []string{"_EXAMPLE_SESSION.subscribe"}, `subscribe.allow[0] "_EXAMPLE_SESSION.subscribe" is outside the session user's grant`},
		{"a widening subscribe wildcard", sessionAllowPublish, []string{sessionAllowSubscribe[0], bus.DeliverSubjectPrefix + ">"}, `subscribe.allow[1] "` + bus.DeliverSubjectPrefix + `>" is outside the session user's grant`},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Parallel()
			_, err := gcp.ResolveClusteredNatsHub(withSessionAllow(clusteredArgs(), c.publish, c.subscribe))
			var input *core.InputError
			require.ErrorAs(t, err, &input)
			require.Equal(t, "sessionUser", input.Input)
			require.ErrorContains(t, err, c.want)
		})
	}
}
