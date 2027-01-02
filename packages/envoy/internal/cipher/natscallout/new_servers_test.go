//go:build unix

package natscallout

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

const nativeTag = "envoy-layout-native"

func everyOccupant() []natslayout.Occupant {
	occupants := []natslayout.Occupant{sessionOccupant, clickHouseOccupant}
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

func TestTheReaderOfOneStoreAccountIsOnNewServersAlone(t *testing.T) {
	t.Parallel()
	r := newPlacementRig(t, config.NATSJSRead)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	for _, tags := range [][]string{nil, {firstHoldTag}, {containmentTag}} {
		for _, user := range natslayout.JSReadUsers() {
			r.refusedAs(t, "no_account", natslayout.Occupant{Kind: natsgrant.KindJSRead, User: user}, tags...)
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
	require.Equal(t, map[string]bool{"role-service": true, "catchup-answer": true, "fanout-answer": true, "dispatch": true, "operator": true, "audit-read": true}, stood)
}

// TestTheOperatorInAStoresAccount holds the login of each store account on the new servers to a right that is
// written by hand: the state of its account's stores, and the delete of those that are the role service's.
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
		{"operator-store", "STORE",
			[]string{"KV_envoy_fanout", "KV_envoy_fanout_liveness", "KV_envoy_session_records", "KV_envoy_role_outcomes"}, []string{"KV_envoy_role_outcomes"}},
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
			grant := decision.Grant
			if row.account == "MAILBOXES" {
				grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(entry string) bool {
					return slices.Contains(strings.Split(entry, "."), "ENVOY_ROLE_MAILBOXES")
				})
			}
			require.ElementsMatch(t, want, grant.Publish)
			require.Equal(t, []string{"_INBOX_envoy._operator.>"}, grant.Subscribe)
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
		path   oauthwire.SessionPath
		onlyAt sessionpath.Path
	}{
		"told legacy":                  {oauthwire.SessionPath{Path: "legacy"}, sessionpath.Legacy},
		"told native":                  {oauthwire.SessionPath{Path: "native"}, sessionpath.Native},
		"told nothing":                 {oauthwire.SessionPath{}, sessionpath.Legacy},
		"told native, but is too old":  {oauthwire.SessionPath{Path: "native", Problem: string(sessionpath.ProgramTooOld)}, ""},
		"told only that it is too old": {oauthwire.SessionPath{Problem: string(sessionpath.ProgramTooOld)}, ""},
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
				{[]sessionpath.Path{}, told.onlyAt == ""},
				{[]sessionpath.Path{sessionpath.Legacy}, told.onlyAt != sessionpath.Native},
				{[]sessionpath.Path{sessionpath.Native}, told.onlyAt != sessionpath.Legacy},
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

// TestAProgramThatNamesNoPathGetsInByItsStoredPath has sessions sign in at servers that let in native alone.
// A token that was told something is refused before its session's path is read.
func TestAProgramThatNamesNoPathGetsInByItsStoredPath(t *testing.T) {
	t.Parallel()
	link := strings.Repeat("ab", 32)
	onNative := sessionpath.Admission{Path: sessionpath.Native, Link: link, TwoSubscribes: true}
	for name, row := range map[string]struct {
		told    oauthwire.SessionPath
		stored  sessionpath.Admission
		refused *sessionpath.Refused
		err     error
		asked   int
		want    string
	}{
		"native is stored":                      {stored: onNative, asked: 1},
		"legacy is stored":                      {stored: sessionpath.Admission{Path: sessionpath.Legacy, Link: link}, asked: 1, want: "path_not_here"},
		"nothing is stored":                     {asked: 1, want: "path_not_here"},
		"the path cannot be read":               {err: errors.New("no answer"), asked: 1, want: "path_try_again"},
		"the path cannot be told now":           {refused: &sessionpath.Refused{Code: sessionpath.RefusedTryAgain}, asked: 1, want: "path_try_again"},
		"the token was told legacy":             {told: oauthwire.SessionPath{Path: "legacy"}, stored: onNative, want: "path_not_here"},
		"the token was told that none is known": {told: oauthwire.SessionPath{Problem: string(sessionpath.TryAgain)}, stored: onNative, want: "path_not_here"},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t)
			r.setPhase(t, natsgrant.OperatorPhaseReleased)
			r.session.answer.Path = row.told
			asked := 0
			r.deps.LetsIn = []sessionpath.Path{sessionpath.Native}
			r.deps.Paths = func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
				t.Error("the session was judged in the way that stores a path")
				return row.stored, row.refused, row.err
			}
			r.deps.StoredPath = func(context.Context, sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
				asked++
				return row.stored, row.refused, row.err
			}
			decision, _, refused := r.placed(t, sessionOccupant)
			require.Equal(t, row.asked, asked)
			if row.want != "" {
				require.NotNil(t, refused)
				require.Equal(t, row.want, refused.Label)
				return
			}
			require.Nil(t, refused)
			require.ElementsMatch(t, []string{"notifications.envoy.deliver.ses_a", "agentstream.ses_a.control"}, decision.Grant.Subscribe)
			require.Equal(t, []string{">"}, decision.Grant.PublishDeny)
		})
	}
}

func TestFaultOldASetLetsInTheSessionsOfItsPathsAlone(t *testing.T) {
	t.Setenv("ONESET_FAULT", "old")
	for name, told := range map[string]struct {
		path   oauthwire.SessionPath
		onlyAt sessionpath.Path
	}{
		"told legacy":                  {oauthwire.SessionPath{Path: "legacy"}, sessionpath.Legacy},
		"told native":                  {oauthwire.SessionPath{Path: "native"}, sessionpath.Native},
		"told nothing":                 {oauthwire.SessionPath{}, sessionpath.Legacy},
		"told native, but is too old":  {oauthwire.SessionPath{Path: "native", Problem: string(sessionpath.ProgramTooOld)}, ""},
		"told only that it is too old": {oauthwire.SessionPath{Problem: string(sessionpath.ProgramTooOld)}, ""},
	} {
		t.Run(name, func(t *testing.T) {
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
				{[]sessionpath.Path{}, told.onlyAt == ""},
				{[]sessionpath.Path{sessionpath.Legacy}, told.onlyAt != sessionpath.Native},
				{[]sessionpath.Path{sessionpath.Native}, told.onlyAt != sessionpath.Legacy},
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
