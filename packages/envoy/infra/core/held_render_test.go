package core_test

import (
	"errors"
	"maps"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/infra/core"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
)

// renderKinds are the kinds of defaultRenderInput's users as a hub builds each. No builder kind
// makes an edge listener's user or the auth service's, so each is an explicit permissions user.
var renderKinds = map[string]core.UserKind{
	"example-listener":      core.KindListener,
	"example-listener-host": core.KindListenerHost,
	"example-webhook":       core.KindListenerHost,
	"example-dispatch":      core.KindDispatch,
	"example-host":          core.KindHost,
	"example-daemon":        core.KindDaemon,
	"example-edge":          core.KindPermissions,
	"example-sessions":      core.KindSession,
	"example-auth":          core.KindPermissions,
}

// kindedRenderInput is defaultRenderInput with each user's kind (renderKinds).
func kindedRenderInput(t *testing.T) core.Authorization {
	t.Helper()
	a := defaultRenderInput(t)
	a.Users = slices.Clone(a.Users)
	for i, u := range a.Users {
		kind, ok := renderKinds[u.Name]
		require.True(t, ok, "renderKinds names no kind for %s", u.Name)
		a.Users[i].Kind = kind
	}
	return a
}

// heldRenderInput is kindedRenderInput with three more explicit permissions users of no stop path
// whose grants hold a JetStream request: a daemon configured through explicit permissions, the
// measuring job's, and one that publishes >.
func heldRenderInput(t *testing.T) core.Authorization {
	t.Helper()
	a := kindedRenderInput(t)
	for _, u := range []struct {
		name  string
		grant natsgrant.Permissions
	}{
		{"example-explicit-daemon", explicitDaemonGrant()},
		{"example-measure", natsgrant.Measure()},
		{"example-operator", wildcardGrant()},
	} {
		user, _ := permissionsUser(t, u.name, u.grant)
		a.Users = append(a.Users, user)
	}
	return a
}

// renderedGrants are the grants a's render gives its users, as nats-server reads them, by name.
func renderedGrants(t *testing.T, a core.Authorization) map[string]natsgrant.Permissions {
	t.Helper()
	text, err := a.Render(hubHeader)
	require.NoError(t, err)
	users, err := core.ConfUsers([]byte(text))
	require.NoError(t, err)
	grants := map[string]natsgrant.Permissions{}
	for _, u := range users {
		grants[u.Name] = natsgrant.Permissions{Publish: u.Publish.Allow, PublishDeny: u.Publish.Deny, Subscribe: u.Subscribe.Allow, SubscribeDeny: u.Subscribe.Deny}
	}
	return grants
}

// The held render gives the session user the held session grant, the daemon the held daemon grant,
// and each explicit permissions user whose publish allow overlaps the JetStream API or the
// acknowledgements HeldAPI of its rules: the daemon configured through explicit permissions, the
// measuring job's and the edge listener's user, which the component cannot tell from a writer of
// no stop path, among them. A listener's, a host's and Dispatch's users, which have a stop path,
// and the auth service's, which overlaps neither, keep the release render's grants. Row
// wildcard-allow: the user publishing > with the four protected denies is selected by overlap and
// gets HeldAPI. Row unknown-kind: a user with no kind is refused as an InputError naming
// heldRender and the user, and renders without Held.
func TestTheHeldRenderReplacesOnlyWritersWithNoStopPath(t *testing.T) {
	t.Parallel()
	a := heldRenderInput(t)
	release := renderedGrants(t, a)
	a.Held = true
	held := renderedGrants(t, a)
	require.ElementsMatch(t, slices.Collect(maps.Keys(release)), slices.Collect(maps.Keys(held)), "the held render renders other users")

	session := func(natsgrant.Permissions) natsgrant.Permissions { return natsgrant.HeldSession() }
	daemon := func(natsgrant.Permissions) natsgrant.Permissions { return natsgrant.HeldDaemon() }
	keeps := func(given natsgrant.Permissions) natsgrant.Permissions { return given }
	for _, row := range []struct {
		name, user string
		want       func(natsgrant.Permissions) natsgrant.Permissions
	}{
		{"session", "example-sessions", session},
		{"daemon", "example-daemon", daemon},
		{"explicit-daemon", "example-explicit-daemon", natsgrant.HeldAPI},
		{"measure", "example-measure", natsgrant.HeldAPI},
		{"edge", "example-edge", natsgrant.HeldAPI},
		{"wildcard-allow", "example-operator", natsgrant.HeldAPI},
		{"listener", "example-listener", keeps},
		{"listener-host", "example-listener-host", keeps},
		{"webhook", "example-webhook", keeps},
		{"dispatch", "example-dispatch", keeps},
		{"host", "example-host", keeps},
		{"auth-service", "example-auth", keeps},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			given, ok := release[row.user]
			require.True(t, ok, "the release render renders no %s", row.user)
			require.Equal(t, row.want(given), held[row.user], "%s's grant in the held render", row.user)
		})
	}
	t.Run("unknown-kind", func(t *testing.T) {
		t.Parallel()
		a := heldRenderInput(t)
		a.Users = slices.Clone(a.Users)
		a.Users[0].Kind = ""
		_, err := a.Render(hubHeader)
		require.NoError(t, err, "a user with no kind is refused without the held render")
		a.Held = true
		for _, render := range []func() error{
			func() error { _, err := a.Render(hubHeader); return err },
			func() error { _, err := core.PodTemplateAnnotations(a); return err },
		} {
			err := render()
			var refused *core.InputError
			require.True(t, errors.As(err, &refused), "%v is no core.InputError", err)
			require.Equal(t, "heldRender", refused.Input)
			require.ErrorContains(t, err, `"example-listener"`)
		}
	})
}

// Without Held, a render is the text it was before the held render existed, at no step and at
// each step: a hub whose users carry their kinds renders byte for byte the text of the same users
// with none, the step goldens, and no HeldRenderMarker line, and its pod-template annotations, the
// deny digest among them, are the same.
func TestWithoutHeldTheRenderIsUnchanged(t *testing.T) {
	t.Parallel()
	for _, step := range append([]natslayout.Step{natslayout.StepNone}, layoutSteps...) {
		name := string(step)
		if step == natslayout.StepNone {
			name = "default"
		}
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			plain, kinded := defaultRenderInput(t), kindedRenderInput(t)
			if step != natslayout.StepNone {
				plain.Layout, plain.EdgeMachines = step, []string{stepEdgeMachine}
				kinded.Layout, kinded.EdgeMachines = step, []string{stepEdgeMachine}
			}
			require.False(t, kinded.Held)
			text, err := kinded.Render(hubHeader)
			require.NoError(t, err)
			want, err := plain.Render(hubHeader)
			require.NoError(t, err)
			requireSameText(t, want, text)
			if step != natslayout.StepNone {
				requireSameText(t, golden(t, "authorization-"+string(step)+".golden"), text)
			}
			require.NotContains(t, strings.Split(text, "\n"), core.HeldRenderMarker)
			got, err := core.PodTemplateAnnotations(kinded)
			require.NoError(t, err)
			wantAnnotations, err := core.PodTemplateAnnotations(plain)
			require.NoError(t, err)
			require.Equal(t, wantAnnotations, got)
		})
	}
}

// The held render's deny-render annotation names its own text's deny digest, which holds
// HeldRenderMarker, and differs from the release render's, so applying the held render rolls the
// pods and applying the release render after it rolls them back; the other annotations stay the
// same. It holds at no step and at each step, and for a hub whose held grants change no deny of any
// user (marker-alone), where only the marker tells the two renders apart.
func TestTheHeldRenderRollsThePods(t *testing.T) {
	t.Parallel()
	markerAlone := kindedRenderInput(t)
	markerAlone.Users = slices.DeleteFunc(slices.Clone(markerAlone.Users), func(u core.User) bool { return u.Name == "example-edge" })
	rows := map[string]core.Authorization{"default": heldRenderInput(t), "marker-alone": markerAlone}
	for _, step := range layoutSteps {
		a := kindedRenderInput(t)
		a.Layout, a.EdgeMachines = step, []string{stepEdgeMachine}
		rows[string(step)] = a
	}
	for name, a := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			release, err := core.PodTemplateAnnotations(a)
			require.NoError(t, err)
			releaseText, err := a.Render(nil)
			require.NoError(t, err)
			a.Held = true
			held, err := core.PodTemplateAnnotations(a)
			require.NoError(t, err)
			heldText, err := a.Render(nil)
			require.NoError(t, err)
			require.Contains(t, strings.Split(heldText, "\n"), core.HeldRenderMarker, "the held render writes no marker")
			require.NotContains(t, strings.Split(releaseText, "\n"), core.HeldRenderMarker, "the release render writes the marker")
			digest, err := core.DenyRenderDigestOf([]byte(heldText))
			require.NoError(t, err)
			require.Equal(t, digest, held[core.DenyRenderAnnotation], "the held render's annotation names another text's deny digest")
			require.NotEqual(t, release[core.DenyRenderAnnotation], held[core.DenyRenderAnnotation], "the held render carries the release render's annotation, so its apply rolls no pod")
			if name == "marker-alone" {
				denies := func(text string) map[string][2][]string {
					users, err := core.ConfUsers([]byte(text))
					require.NoError(t, err)
					out := map[string][2][]string{}
					for _, u := range users {
						out[u.Name] = [2][]string{u.Publish.Deny, u.Subscribe.Deny}
					}
					return out
				}
				require.Equal(t, denies(releaseText), denies(heldText), "the held grants change a deny")
			}
			delete(release, core.DenyRenderAnnotation)
			delete(held, core.DenyRenderAnnotation)
			require.Equal(t, release, held, "the held render changes another annotation")
		})
	}
}
