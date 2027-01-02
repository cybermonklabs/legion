//go:build unix

package natscallout

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

const nativeTag = "envoy-layout-native"

func everyOccupant() []natslayout.Occupant {
	occupants := []natslayout.Occupant{sessionOccupant, clickHouseOccupant, programOccupant}
	for _, kind := range config.NATSServiceKinds() {
		for _, user := range (config.NATSService{Kind: kind}).Users() {
			occupants = append(occupants, natslayout.Occupant{Kind: string(kind), User: user})
		}
	}
	return occupants
}

// TestANewServerAdmitsThoseWhoHaveAnAccountThere holds the auth service at the step native to the reviewed list
// of its placements. Whoever is not in the list is refused, since the one account left for it is the auth
// service's own.
func TestANewServerAdmitsThoseWhoHaveAnAccountThere(t *testing.T) {
	t.Parallel()
	accounts := map[natslayout.Occupant]string{}
	for _, row := range reviewed.Placements(string(natslayout.StepNative)) {
		accounts[natslayout.Occupant{Kind: row.Kind, User: row.User}] = row.Account
	}
	r := newPlacementRig(t, config.NATSServiceKinds()...)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	r.deps.NeedsLayout = true
	for _, occupant := range everyOccupant() {
		want, placed := accounts[occupant]
		switch {
		case placed:
			require.Equal(t, want, r.account(t, occupant, nativeTag), "%+v", occupant)
		case occupant.Kind == natsgrant.KindOperator:
			r.refusedAs(t, "operator_user_not_held", occupant, nativeTag)
		default:
			r.refusedAs(t, "no_account", occupant, nativeTag)
		}
	}
}

func TestALoginOfOneStoreAccountIsOnNewServersAlone(t *testing.T) {
	t.Parallel()
	for kind, users := range map[config.NATSServiceKind][]string{
		config.NATSJSRead: natslayout.JSReadUsers(),
		config.NATSBackup: natslayout.BackupUsers(),
	} {
		r := newPlacementRig(t, kind)
		r.setPhase(t, natsgrant.OperatorPhaseReleased)
		for _, tags := range [][]string{nil, {firstHoldTag}, {containmentTag}} {
			for _, user := range users {
				r.refusedAs(t, "no_account", natslayout.Occupant{Kind: string(kind), User: user}, tags...)
			}
		}
	}
}

// TestAServerThatHasToNameItsLayoutLetsNobodyInWithoutIt has each set refuse whoever signs in at a server that
// does not name what the servers of that set name, and answer one that does.
func TestAServerThatHasToNameItsLayoutLetsNobodyInWithoutIt(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name       string
		newServers bool
		own        string
		tags       []string
	}{
		{"the new set and no tag", true, nativeTag, nil},
		{"the new set and no step", true, nativeTag, []string{natsgrant.PrivateProjectsServerTag}},
		{"the new set and first-hold", true, nativeTag, []string{firstHoldTag}},
		{"the new set and containment", true, nativeTag, []string{containmentTag}},
		{"todays set and native", false, firstHoldTag, []string{nativeTag}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSServiceKinds()...)
			r.setPhase(t, natsgrant.OperatorPhaseHeld)
			r.deps.NeedsLayout = row.newServers
			for _, occupant := range everyOccupant() {
				r.refusedAs(t, "layout_unknown", occupant, row.tags...)
			}
			require.Equal(t, "CLIENTS", r.account(t, operatorService, row.own))
		})
	}
}

// rightsOn are the subjects of pattern that allow gives, in a queue or outside one, and deny does not take back.
// An empty allow gives all.
func rightsOn(allow, deny []string, pattern string) []string {
	if len(allow) == 0 {
		allow = []string{">"}
	}
	var rights []string
	for _, entry := range allow {
		subject, _, _ := strings.Cut(entry, " ")
		if meet, ok := natsgrant.SubjectsMeet(subject, pattern); ok && !matchesAny(deny, meet, false) {
			rights = append(rights, meet)
		}
	}
	return rights
}

// TestASessionsCallIsItsServicesAlone holds every login that stands in CLIENTS on the new servers, where the two
// services answer the calls of the sessions. None sends such a call, and only the service that answers it hears
// it or sends to the address of its answer.
func TestASessionsCallIsItsServicesAlone(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSServiceKinds()...)
	r.deps.NeedsLayout, r.deps.StreamsOperatorMade = true, true
	r.deps.Hold = nil
	stood := map[string]bool{}
	for _, occupant := range everyOccupant() {
		_, user, refused := r.placed(t, occupant, nativeTag)
		if refused != nil || user.Audience != "CLIENTS" {
			continue
		}
		stood[occupant.Kind] = true
		for _, side := range []struct{ service, calls, answers string }{
			{natsgrant.KindRoleService, "envoy.roles.v1.*.session.>", "_INBOX_envoy.session.*.*.roles.>"},
			{natsgrant.KindCatchupAnswer, "envoy.catchup.v1.*.session.>", "_INBOX_envoy.session.*.*.catchup.>"},
		} {
			require.Empty(t, rightsOn(user.Pub.Allow, user.Pub.Deny, side.calls), "%+v sends a session's call", occupant)
			hears, answers := rightsOn(user.Sub.Allow, user.Sub.Deny, side.calls), rightsOn(user.Pub.Allow, user.Pub.Deny, side.answers)
			if occupant.Kind == side.service {
				require.NotEmpty(t, hears, "%+v hears no session's call", occupant)
				require.NotEmpty(t, answers, "%+v answers no session", occupant)
				continue
			}
			require.Empty(t, hears, "%+v hears a session's call", occupant)
			require.Empty(t, answers, "%+v sends to the address of a session's answer", occupant)
		}
	}
	require.Equal(t, map[string]bool{
		"role-service": true, "catchup-answer": true, "fanout-answer": true, "dispatch": true, "dispatch-listener": true, "operator": true, "audit-read": true,
		"listener": true, "webhook-listener": true, "session-watch": true, "capture-read": true, "consumer-age": true, "consumer-drill": true,
	}, stood)
}

// TestTheNewServersGiveNothingOfTheOldWay signs Dispatch and each listener in at a server of every step. Today's
// servers give each its whole grant. The new servers give it the right that their layout is made from: nothing
// that only the old way of delivery needs, and the rest as it is.
func TestTheNewServersGiveNothingOfTheOldWay(t *testing.T) {
	t.Parallel()
	lost := []string{
		"$KV.envoy_sessions.>", "$JS.API.STREAM.MSG.GET.KV_envoy_sessions",
		"$JS.API.STREAM.CREATE.ENVOY_NOTIFICATIONS", "$JS.API.STREAM.UPDATE.KV_envoy_ci_state", "$JS.API.CONSUMER.NAMES.ENVOY_NOTIFICATIONS",
		"notifications.envoy.kept.role.>", "notifications.envoy.takeover.>", "notifications.legion.wake",
	}
	lostByListeners := slices.Concat(lost, []string{
		"$JS.API.CONSUMER.PAUSE.ENVOY_NOTIFICATIONS.*", "$KV.envoy_presence.>", "$JS.API.STREAM.INFO.KV_envoy_role_leases",
		"_INBOX_envoy.role-service.>", "notifications.envoy.resume.>",
	})
	kept := []string{"$KV.envoy_ci_state.>", "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", "notifications.agent.>"}
	keptByListeners := slices.Concat(kept, []string{
		"$KV.legion_agents.>", "$KV.envoy_dpop_proofs.>", "$JS.API.STREAM.MSG.GET.KV_envoy_presence", "envoy.roles.v1.send.listener.>",
	})
	questions := []string{"envoy.sessions.v1.roles.dispatch.>", "envoy.sends.v1.resolve.dispatch.>"}
	handOvers := []string{"envoy.roles.v1.pass.send", "envoy.roles.v1.pass.read"}
	for _, row := range []struct {
		kind                       string
		lost, kept, unheard, heard []string
	}{
		{natsgrant.KindDispatch,
			slices.Concat(lost, []string{"_INBOX_envoy.dispatch.*.endpoints.>", "$KV.legion_agents.>", "$KV.envoy_dpop_proofs.>"}),
			slices.Concat(kept, []string{
				"notifications.dispatch.>", "notifications.github.>", "$KV.envoy_private_projects.>",
				"$JS.API.CONSUMER.CREATE.ENVOY_NOTIFICATIONS.delivery-events", "envoy.roles.v1.send.dispatch.>",
			}), questions, nil},
		{natsgrant.KindDispatchListener,
			slices.Concat(lost, []string{"$JS.API.STREAM.INFO.KV_envoy_role_leases"}),
			[]string{
				"_INBOX_envoy.dispatch.*.endpoints.>",
				"$KV.legion_agents.>", "$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", "notifications.agent.>", "notifications.dispatch.*.*.*",
				"$JS.API.STREAM.MSG.GET.KV_envoy_presence", "$JS.API.STREAM.INFO.KV_envoy_private_projects", "envoy.roles.v1.send.listener.>",
			}, nil, questions},
		{natsgrant.KindListener, lostByListeners, keptByListeners, handOvers, nil},
		{natsgrant.KindWebhookListener, lostByListeners,
			slices.Concat(keptByListeners, []string{"notifications.github.>", "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.listener-ci-repairs"}), handOvers, nil},
	} {
		t.Run(row.kind, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSServiceKind(row.kind))
			r.deps.Hold = nil
			whole, err := natsgrant.ListenerEntry(row.kind, r.services[0].MachineID, natslayout.StoreAccountWords(), true, nil)
			require.NoError(t, err)
			occupant := natslayout.Occupant{Kind: row.kind, User: natscred.ServiceUser}
			for _, tags := range [][]string{nil, {firstHoldTag}, {containmentTag}} {
				decision, user, refused := r.placed(t, occupant, tags...)
				require.Nil(t, refused, "from a server tagged %q", tags)
				for _, subject := range slices.Concat(row.lost, row.kept) {
					require.NotEmpty(t, rightsOn(user.Pub.Allow, user.Pub.Deny, subject), "may not send to %s from a server tagged %q", subject, tags)
				}
				for _, subject := range slices.Concat(row.unheard, row.heard) {
					require.NotEmpty(t, rightsOn(user.Sub.Allow, user.Sub.Deny, subject), "does not hear %s from a server tagged %q", subject, tags)
				}
				require.Equal(t, whole, decision.Grant, "from a server tagged %q", tags)
			}
			r.deps.NeedsLayout = true
			decision, user, refused := r.placed(t, occupant, nativeTag)
			require.Nil(t, refused)
			for _, subject := range row.lost {
				require.Empty(t, rightsOn(user.Pub.Allow, user.Pub.Deny, subject), "may send to %s on the new servers", subject)
			}
			for _, subject := range row.unheard {
				require.Empty(t, rightsOn(user.Sub.Allow, user.Sub.Deny, subject), "hears %s on the new servers", subject)
			}
			for _, subject := range row.heard {
				require.NotEmpty(t, rightsOn(user.Sub.Allow, user.Sub.Deny, subject), "does not hear %s on the new servers", subject)
			}
			for _, subject := range row.kept {
				require.NotEmpty(t, rightsOn(user.Pub.Allow, user.Pub.Deny, subject), "may not send to %s on the new servers", subject)
			}
			require.Equal(t, natslayout.AtNative(row.kind, whole), decision.Grant)
		})
	}
}

// TestTheOperatorsRightOnTheNewServersIgnoresTheHold signs the operator's login `service` in at a new server in
// each phase of the hold, which is that of today's servers alone. It has the right that the layout is made from in
// each phase: it moves no lead and deletes no store of the role service, which two other logins do there.
func TestTheOperatorsRightOnTheNewServersIgnoresTheHold(t *testing.T) {
	t.Parallel()
	refusedCalls := []string{"$JS.API.STREAM.LEADER.STEPDOWN.>", "$JS.API.CONSUMER.LEADER.STEPDOWN.>"}
	for _, store := range roleServiceStores {
		refusedCalls = append(refusedCalls, "$JS.API.STREAM.DELETE."+store)
	}
	for _, phase := range operatorPhases {
		t.Run(string(phase), func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSOperator)
			r.setPhase(t, phase)
			r.deps.NeedsLayout = true
			decision, user, refused := r.placed(t, operatorService, nativeTag)
			require.Nil(t, refused)
			require.Equal(t, "CLIENTS", user.Audience)
			for _, call := range refusedCalls {
				require.Empty(t, rightsOn(user.Pub.Allow, user.Pub.Deny, call), "may call %s", call)
			}
			for _, call := range []string{"$JS.API.STREAM.MSG.GET.ENVOY_NOTIFICATIONS", "$KV.envoy_fanout.sign.*"} {
				require.NotEmpty(t, rightsOn(user.Pub.Allow, user.Pub.Deny, call), "may not call %s", call)
			}
			require.Equal(t, natslayout.OperatorAtNative(), decision.Grant)
			require.Equal(t, natsgrant.OperatorOwner(natsgrant.OperatorPhaseReleased), decision.Owner)
		})
	}
}

// TestTheOperatorInAStoresAccount holds the login of each store account on the new servers to a right that is
// written by hand: the state of its account's stores, and the delete of those that are the role service's. At
// today's servers, which have some of these accounts too, each such login is refused outside a hold.
func TestTheOperatorInAStoresAccount(t *testing.T) {
	t.Parallel()
	state := func(stream string) []string {
		return []string{"$JS.API.STREAM.INFO." + stream, "$JS.API.CONSUMER.LIST." + stream, "$JS.API.CONSUMER.INFO." + stream + ".*"}
	}
	for _, row := range []struct {
		user, account string
		stores        []string
		deletes       []string
	}{
		{"operator-mailboxes", "MAILBOXES",
			[]string{"ENVOY_MAILBOXES", "ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3"},
			[]string{"ENVOY_ROLE_MAILBOXES_0", "ENVOY_ROLE_MAILBOXES_1", "ENVOY_ROLE_MAILBOXES_2", "ENVOY_ROLE_MAILBOXES_3"}},
		{"operator-roleleases", "ROLELEASES", []string{"KV_envoy_role_leases"}, []string{"KV_envoy_role_leases"}},
		{"operator-rolesuccession", "ROLESUCCESSION", []string{"KV_envoy_role_succession"}, []string{"KV_envoy_role_succession"}},
		{"operator-notifications", "JETSTREAM", []string{"ENVOY_NOTIFICATIONS"}, nil},
		{"operator-cistate", "CISTATE", []string{
			"KV_envoy_ci_state", "KV_envoy_merge_state", "KV_envoy_private_projects", "KV_envoy_webhook_redelivery", "KV_legion_agents", "KV_envoy_dpop_proofs",
		}, nil},
		{"operator-store", "STORE", []string{
			"KV_envoy_fanout", "KV_envoy_fanout_liveness", "KV_envoy_session_records", "KV_envoy_role_outcomes", "KV_envoy_presence", "KV_envoy_transfers",
			"KV_envoy_role_groups", "KV_envoy_role_groups_copy", "KV_envoy_listener", "KV_envoy_webhook_handled",
			"ENVOY_CI_COPIES", "ENVOY_CI_RECEIPTS", "ENVOY_CI_EVENTS",
		}, []string{"KV_envoy_role_outcomes", "KV_envoy_role_groups", "KV_envoy_role_groups_copy"}},
	} {
		t.Run(row.user, func(t *testing.T) {
			t.Parallel()
			want := []string{"$JS.API.INFO"}
			for _, store := range row.stores {
				want = append(want, state(store)...)
			}
			for _, store := range row.deletes {
				want = append(want, "$JS.API.STREAM.DELETE."+store)
			}
			occupant := natslayout.Occupant{Kind: natsgrant.KindOperator, User: row.user}
			r := newPlacementRig(t, config.NATSOperator)
			r.deps.Hold, r.deps.NeedsLayout = nil, true
			decision, user, refused := r.placed(t, occupant, nativeTag)
			require.Nil(t, refused)
			require.Equal(t, row.account, user.Audience)
			require.ElementsMatch(t, want, decision.Grant.Publish)
			require.Equal(t, []string{"_INBOX_envoy._operator.>"}, decision.Grant.Subscribe)
			r.deps.NeedsLayout = false
			for _, tags := range [][]string{nil, {firstHoldTag}, {containmentTag}} {
				r.refusedAs(t, "operator_user_not_held", occupant, tags...)
			}
		})
	}
}

// TestASetLetsInTheSessionsOfItsPathsAlone has each token refused before anything of its session is read or
// stored, by the path that the token was told.
func TestASetLetsInTheSessionsOfItsPathsAlone(t *testing.T) {
	t.Parallel()
	for name, told := range map[string]struct {
		path oauthwire.SessionPath
		as   sessionpath.Path
	}{
		"told legacy":                  {oauthwire.SessionPath{Path: "legacy"}, sessionpath.Legacy},
		"told native":                  {oauthwire.SessionPath{Path: "native"}, sessionpath.Native},
		"told nothing":                 {oauthwire.SessionPath{}, sessionpath.Legacy},
		"told native, but is too old":  {oauthwire.SessionPath{Path: "native", Problem: string(sessionpath.ProgramTooOld)}, sessionpath.Legacy},
		"told only that it is too old": {oauthwire.SessionPath{Problem: string(sessionpath.ProgramTooOld)}, sessionpath.Legacy},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t)
			r.setPhase(t, natsgrant.OperatorPhaseReleased)
			r.session.answer.Path = told.path
			asked := 0
			r.deps.Paths = func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
				asked++
				return sessionpath.Admission{Path: sessionpath.Legacy}, nil, nil
			}
			for _, row := range []struct {
				letsIn []sessionpath.Path
				in     bool
			}{
				{nil, true},
				{[]sessionpath.Path{}, false},
				{[]sessionpath.Path{sessionpath.Legacy}, told.as == sessionpath.Legacy},
				{[]sessionpath.Path{sessionpath.Native}, told.as == sessionpath.Native},
			} {
				asked, r.deps.LetsIn = 0, row.letsIn
				_, _, refused := r.placed(t, sessionOccupant)
				if row.in {
					require.Nil(t, refused, "servers that let in %q", row.letsIn)
					require.Equal(t, 1, asked)
					continue
				}
				require.NotNil(t, refused, "servers that let in %q", row.letsIn)
				require.Equal(t, "path_not_here", refused.Label)
				require.Zero(t, asked, "the path of a session that is refused was asked for, which stores a first one")
			}
		})
	}
}
