package gcp_test

import (
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/infra/gcp"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
)

func heldRenderArgs() *gcp.ClusteredNatsHubArgs {
	args := clusteredArgs()
	args.Users = append(args.Users, gcp.NATSUserArgs{Name: "example-daemon", NKey: "UBHS7ZOUV24G5LDHYM4H4PBRLBEYK62JIFJVBMFBRCY63D3XC45MCRKF", Daemon: true})
	return args
}

// heldRender set renders the held render into the hub's auth.conf: its marker line, the held
// session grant for the session user, the held daemon grant for the daemon user and HeldAPI of
// example-operator's rules, which publish >, while the host's, Dispatch's, the listener host's and
// the hub's own listener's users keep theirs. The held render's pod template carries
// core.HeldRenderAnnotation and the release render's does not, so applying either rolls the pods;
// each carries its own text's deny digest, and the two differ, since example-operator's held grant
// adds HeldAPI's denies.
func TestTheClusteredHubHeldRenderRollsThePods(t *testing.T) {
	t.Parallel()
	release := chartValues(t, runClusteredHub(t, heldRenderArgs()))
	args := heldRenderArgs()
	args.HeldRender = true
	held := chartValues(t, runClusteredHub(t, args))

	releaseConf, heldConf := chartAuthConf(release), chartAuthConf(held)
	require.NotContains(t, strings.Split(releaseConf, "\n"), core.HeldRenderMarker, "the release render writes the held render's marker")
	require.Contains(t, strings.Split(heldConf, "\n"), core.HeldRenderMarker, "heldRender renders no held render")
	users := func(conf string) map[string]core.ConfUser {
		t.Helper()
		read, err := core.ConfUsers([]byte(conf))
		require.NoError(t, err)
		byName := map[string]core.ConfUser{}
		for _, u := range read {
			byName[u.Name] = u
		}
		return byName
	}
	releaseUsers, heldUsers := users(releaseConf), users(heldConf)
	require.Equal(t, natsgrant.HeldSession().Publish, heldUsers["example-sessions"].Publish.Allow)
	require.Equal(t, natsgrant.HeldDaemon().Publish, heldUsers["example-daemon"].Publish.Allow)
	require.Greater(t, len(releaseUsers["example-daemon"].Publish.Deny), len(natsgrant.Daemon().PublishDeny), "the hub's protected consumers add the daemon no deny")
	for name, user := range releaseUsers {
		require.Subset(t, heldUsers[name].Publish.Deny, user.Publish.Deny, "%s's publish denies in the held render", name)
		require.Subset(t, heldUsers[name].Subscribe.Deny, user.Subscribe.Deny, "%s's subscribe denies in the held render", name)
	}
	operator := releaseUsers["example-operator"]
	want := natsgrant.HeldAPI(natsgrant.Permissions{
		Publish: operator.Publish.Allow, PublishDeny: operator.Publish.Deny,
		Subscribe: operator.Subscribe.Allow, SubscribeDeny: operator.Subscribe.Deny,
	})
	require.Equal(t, &core.Rules{Allow: want.Publish, Deny: want.PublishDeny}, heldUsers["example-operator"].Publish)
	for _, name := range []string{"example-host-a", "example-dispatch", "example-listener-a", "envoy-hub"} {
		require.Contains(t, releaseUsers, name)
		require.Equal(t, releaseUsers[name], heldUsers[name], "%s's grant changes in the held render", name)
	}

	releaseDigest, err := core.DenyRenderDigestOf([]byte(releaseConf))
	require.NoError(t, err)
	heldDigest, err := core.DenyRenderDigestOf([]byte(heldConf))
	require.NoError(t, err)
	require.Equal(t, releaseDigest, podAnnotations(release)[core.DenyRenderAnnotation], "the release render's pods carry another deny digest")
	require.Equal(t, heldDigest, podAnnotations(held)[core.DenyRenderAnnotation], "the held render's pods carry another deny digest")
	require.NotEqual(t, releaseDigest, heldDigest, "example-operator's held grant adds no deny")
	require.NotContains(t, podAnnotations(release), core.HeldRenderAnnotation, "the release render's pods carry the held render's annotation")
	require.NotEmpty(t, podAnnotations(held)[core.HeldRenderAnnotation], "the held render's pods carry no annotation of their own, so its apply rolls no pod")
}
