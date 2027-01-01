package core_test

import (
	"errors"
	"maps"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/cybermonklabs/legion/packages/envoy/infra/core"
	"github.com/cybermonklabs/legion/packages/envoy/natsgrant"
	"github.com/cybermonklabs/legion/packages/envoy/natslayout"
)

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

func ackWriterGrant() natsgrant.Permissions {
	return natsgrant.Permissions{Publish: []string{"$JS.ACK.ENVOY_NOTIFICATIONS.example-acker.>"}, Subscribe: []string{"_INBOX.>"}}
}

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
		{"example-acker", ackWriterGrant()},
	} {
		user, _ := permissionsUser(t, u.name, u.grant)
		a.Users = append(a.Users, user)
	}
	return a
}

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
// gets HeldAPI. Row ack-writer: the user whose allow reaches the acknowledgements and no JetStream
// API request is selected too, and its held grant publishes HeldNoPublish alone and denies both. Row
// unknown-kind: a user with no kind is refused as an InputError naming heldRender and the user,
// and renders without Held. Row clickhouse: a hub with a keyed clickHouse user renders with Held,
// and the user keeps the event store's reader's grant, the one Cipher answers the reader's callout
// kind with in every phase. Row clickhouse-input: the same reader marked by the clickHouse input
// alone (core.User.ClickHouse), with no rules and no kind of its own, keeps the same grant. Row
// protected-consumers: each user's held grant keeps every deny that its release grant holds, those of
// a hub's protected consumers among them.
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
		{"ack-writer", "example-acker", func(natsgrant.Permissions) natsgrant.Permissions {
			return natsgrant.Permissions{Publish: []string{"_ENVOY_HELD.none"}, PublishDeny: []string{"$JS.API.>", "$JS.ACK.>"}, Subscribe: []string{"_INBOX.>"}}
		}},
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
	t.Run("protected-consumers", func(t *testing.T) {
		t.Parallel()
		inventory, err := natsgrant.NewProtectedConsumers([]string{"INFRA"}, []string{"gke"})
		require.NoError(t, err)
		a := heldRenderInput(t)
		for i, u := range a.Users {
			grant := core.WithProtectedConsumerDenies(core.Permissions{Publish: *u.Publish, Subscribe: *u.Subscribe}, inventory, natsgrant.ConsumerOwner{})
			grant.Subscribe.Deny = append(grant.Subscribe.Deny, "fixture.denied."+u.Name)
			a.Users[i].Publish, a.Users[i].Subscribe = &grant.Publish, &grant.Subscribe
		}
		release := renderedGrants(t, a)
		require.Greater(t, len(release["example-daemon"].PublishDeny), len(natsgrant.Daemon().PublishDeny), "the inventory adds the daemon no deny")
		a.Held = true
		held := renderedGrants(t, a)
		for name, grant := range release {
			require.Subset(t, held[name].PublishDeny, grant.PublishDeny, "%s's publish denies in the held render", name)
			require.Subset(t, held[name].SubscribeDeny, grant.SubscribeDeny, "%s's subscribe denies in the held render", name)
		}
	})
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
	for _, row := range []struct {
		name string
		user func(*testing.T, string) core.User
	}{{"clickhouse", clickHouseUser}, {"clickhouse-input", clickHouseInputUser}} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			a := kindedRenderInput(t)
			a.Users = append(a.Users, row.user(t, "example-clickhouse"))
			reader := natsgrant.Permissions{
				Publish: []string{
					"$JS.API.CONSUMER.INFO.ENVOY_NOTIFICATIONS.clickhouse-notifications",
					"$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.clickhouse-notifications",
					"$JS.ACK.ENVOY_NOTIFICATIONS.clickhouse-notifications.>",
					"$JS.API.CONSUMER.INFO.ENVOY_CI_EVENTS.clickhouse-ci",
					"$JS.API.CONSUMER.MSG.NEXT.ENVOY_CI_EVENTS.clickhouse-ci",
					"$JS.ACK.ENVOY_CI_EVENTS.clickhouse-ci.>",
				},
				Subscribe: []string{"_INBOX.>"},
			}
			require.Equal(t, reader, renderedGrants(t, a)["example-clickhouse"], "the reader's grant in the release render")
			a.Held = true
			require.Equal(t, reader, renderedGrants(t, a)["example-clickhouse"], "the reader's grant in the held render")
		})
	}
}

// Without Held, a render at no step and at each step does not depend on its users' kinds: a hub
// whose users carry their kinds renders byte for byte the text of the same users with none, and no
// HeldRenderMarker line, and its pod-template annotations, the deny digest among them, are the
// same.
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
				plain.Layout, plain.EdgeMachines, plain.StaticPublishDeny = step, []string{stepEdgeMachine}, fanoutDenies
				kinded.Layout, kinded.EdgeMachines, kinded.StaticPublishDeny = step, []string{stepEdgeMachine}, fanoutDenies
			}
			require.False(t, kinded.Held)
			text, err := kinded.Render(hubHeader)
			require.NoError(t, err)
			want, err := plain.Render(hubHeader)
			require.NoError(t, err)
			requireSameText(t, want, text)
			require.NotContains(t, strings.Split(text, "\n"), core.HeldRenderMarker)
			got, err := core.PodTemplateAnnotations(kinded)
			require.NoError(t, err)
			wantAnnotations, err := core.PodTemplateAnnotations(plain)
			require.NoError(t, err)
			require.Equal(t, wantAnnotations, got)
		})
	}
}

// The held render's pod-template annotations are the release render's with HeldRenderAnnotation
// added, so applying the held render rolls the pods and applying the release render after it rolls
// them back. Its deny-render annotation is its own text's deny digest: it differs from the release
// render's on default, whose explicit permissions writers take HeldAPI's denies, and on
// ack-writer, marker-alone's hub with one writer whose allow reaches the acknowledgements and no
// JetStream API request; it equals it on marker-alone, a hub with no such writer, and on that hub
// at each step, where the held grants change no deny.
func TestTheHeldRenderRollsThePods(t *testing.T) {
	t.Parallel()
	markerAlone := func(t *testing.T) core.Authorization {
		t.Helper()
		a := kindedRenderInput(t)
		a.Users = slices.DeleteFunc(slices.Clone(a.Users), func(u core.User) bool { return u.Name == "example-edge" })
		return a
	}
	type row struct {
		a           core.Authorization
		denyChanges bool
	}
	ackWriter := markerAlone(t)
	acker, _ := permissionsUser(t, "example-acker", ackWriterGrant())
	ackWriter.Users = append(ackWriter.Users, acker)
	rows := map[string]row{"default": {heldRenderInput(t), true}, "marker-alone": {markerAlone(t), false}, "ack-writer": {ackWriter, true}}
	for _, step := range layoutSteps {
		a := markerAlone(t)
		a.Layout, a.EdgeMachines, a.StaticPublishDeny = step, []string{stepEdgeMachine}, fanoutDenies
		rows[string(step)] = row{a, false}
	}
	denies := func(t *testing.T, text string) map[string][2][]string {
		t.Helper()
		users, err := core.ConfUsers([]byte(text))
		require.NoError(t, err)
		out := map[string][2][]string{}
		for _, u := range users {
			out[u.Name] = [2][]string{u.Publish.Deny, u.Subscribe.Deny}
		}
		return out
	}
	for name, r := range rows {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			a := r.a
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
			require.Equal(t, r.denyChanges, !maps.EqualFunc(denies(t, releaseText), denies(t, heldText), func(x, y [2][]string) bool {
				return slices.Equal(x[0], y[0]) && slices.Equal(x[1], y[1])
			}), "whether the held grants change a deny")

			digest, err := core.DenyRenderDigestOf([]byte(heldText))
			require.NoError(t, err)
			require.Equal(t, digest, held[core.DenyRenderAnnotation], "the held render's annotation names another text's deny digest")
			require.NotContains(t, release, core.HeldRenderAnnotation, "the release render carries the held render's annotation")
			require.NotEmpty(t, held[core.HeldRenderAnnotation], "the held render carries no annotation of its own, so its apply rolls no pod")
			want := maps.Clone(release)
			want[core.HeldRenderAnnotation] = held[core.HeldRenderAnnotation]
			if r.denyChanges {
				require.NotEqual(t, release[core.DenyRenderAnnotation], held[core.DenyRenderAnnotation], "the held grants add a deny and the deny digest stays")
				want[core.DenyRenderAnnotation] = held[core.DenyRenderAnnotation]
			}
			require.Equal(t, want, held, "the held render's annotations are not the release render's with its own")
		})
	}
}

// StaticPublishDeny reaches every user the render writes, in the release render and the held
// render, with no step and at each layout step: each held grant keeps it, as it keeps every deny of
// the grant it replaces. An entry that is no subject pattern is refused as an InputError naming
// staticPublishDeny, as a user's own deny entry would be.
func TestStaticPublishDenyReachesEveryUserOfEachRender(t *testing.T) {
	t.Parallel()
	const deny = "notifications.envoy.deliver.registered.*"
	for _, step := range []natslayout.Step{natslayout.StepNone, natslayout.StepFirstHold, natslayout.StepContainment} {
		for _, held := range []bool{false, true} {
			t.Run("step="+string(step)+"/held="+strconv.FormatBool(held), func(t *testing.T) {
				t.Parallel()
				a := kindedRenderInput(t)
				if step != natslayout.StepNone {
					a.Layout, a.EdgeMachines = step, []string{stepEdgeMachine}
				}
				a.Held = held
				a.StaticPublishDeny = append([]string{deny}, fanoutDenies...)
				text, err := a.Render(hubHeader)
				require.NoError(t, err)
				users, err := core.ConfUsers([]byte(text))
				require.NoError(t, err)
				require.NotEmpty(t, users)
				for _, u := range users {
					require.NotNil(t, u.Publish, "%s has no publish rules", u.Name)
					require.Contains(t, u.Publish.Deny, deny, "%s in %q lacks the static publish deny", u.Name, u.Account)
				}
			})
		}
	}
	for _, bad := range []string{"notifications..x", "notifications.a>", "notifications.x queue"} {
		a := kindedRenderInput(t)
		a.StaticPublishDeny = []string{"notifications.y", bad}
		_, err := a.Render(hubHeader)
		var refused *core.InputError
		require.ErrorAs(t, err, &refused, "%q", bad)
		require.Equal(t, "staticPublishDeny", refused.Input)
		require.ErrorContains(t, err, "staticPublishDeny[1]")
	}
}
