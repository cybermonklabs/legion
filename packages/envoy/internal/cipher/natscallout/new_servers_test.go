//go:build unix

package natscallout

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/oauthwire"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/cipher/store/storetest"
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

// TestTheOnlySetAsksForTheStoredPath has sessions sign in where the new servers are the only ones. Every new
// session's first token is told native alone, since its program can run that path. So such a token gets in with nothing
// stored too, and the sign-in stores native.
func TestTheOnlySetAsksForTheStoredPath(t *testing.T) {
	t.Parallel()
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.True(t, err == nil, "the test database's URL does not parse")
	paths := sessionpath.Store{Pool: openPool(t, dsn), Schema: parsed.Query().Get("search_path")}
	offered := sessionpath.Rules{Offer: sessionpath.Offered}
	both, legacyAlone, tooOld := []string{"legacy", "native"}, []string{"legacy"}, string(sessionpath.ProgramTooOld)
	const in, twoSubscribes, notHere, newToken, tryAgain = "in", "the two subscribes alone", "path_not_here", "path_get_new_token", "path_try_again"
	sessions := 0
	for name, row := range map[string]struct {
		told           oauthwire.SessionPath
		asked          int
		native, legacy string
		none           string
	}{
		"native":             {oauthwire.SessionPath{Path: "native", Programs: both}, 0, in, newToken, in},
		"native and too old": {oauthwire.SessionPath{Path: "native", Problem: tooOld, Programs: legacyAlone}, 1, twoSubscribes, notHere, notHere},
		"too old alone":      {oauthwire.SessionPath{Problem: tooOld, Programs: legacyAlone}, 1, newToken, notHere, notHere},
		"nothing":            {oauthwire.SessionPath{}, 1, twoSubscribes, notHere, notHere},
		"legacy":             {oauthwire.SessionPath{Path: "legacy", Programs: both}, 1, newToken, notHere, notHere},
	} {
		for stored, want := range map[string]string{"native": row.native, "legacy": row.legacy, "none": row.none, "an error": tryAgain, "a restore": tryAgain} {
			sessions++
			id := fmt.Sprintf("ses_%d", sessions)
			t.Run("told "+name+", stored "+stored, func(t *testing.T) {
				if path := sessionpath.Path(stored); path.Known() {
					_, refused, err := paths.Admit(t.Context(), offered, sessionpath.Login{Session: id, Told: sessionpath.Told{Path: path},
						Programs: []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}})
					require.NoError(t, err)
					require.Nil(t, refused)
				}
				before, err := paths.Read(t.Context(), id)
				require.NoError(t, err)
				rules, unread := offered, error(nil)
				switch stored {
				case "an error":
					unread = errors.New("no answer")
				case "a restore":
					rules.Offer = sessionpath.Restoring
				}
				asked, judged := 0, 0
				r := newRigOfTheOnlySet(t, id, row.told)
				r.deps.Stored = func(ctx context.Context, login sessionpath.Login) (sessionpath.Standing, error) {
					asked++
					if unread != nil {
						return sessionpath.Standing{}, unread
					}
					return paths.Stored(ctx, rules, login)
				}
				r.deps.Paths = func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					judged++
					if unread != nil {
						return sessionpath.Admission{}, nil, unread
					}
					return paths.Admit(ctx, rules, login)
				}

				decision, _, refused := r.placed(t, sessionOccupant, nativeTag)

				got := in
				switch {
				case refused != nil:
					got = refused.Label
					after, err := paths.Read(t.Context(), id)
					require.NoError(t, err)
					require.Equal(t, before, after, "the refusal changed what is stored")
				case slices.Equal(decision.Grant.PublishDeny, []string{">"}):
					got = twoSubscribes
					require.ElementsMatch(t, []string{"notifications.envoy.deliver." + id, "agentstream." + id + ".control"}, decision.Grant.Subscribe)
				}
				require.Equal(t, want, got)
				require.Equal(t, row.asked, asked)
				if got == notHere {
					require.Zero(t, judged, "the session was judged, which stores a first path")
				}
			})
		}
	}
	t.Run("the question gets no turn", func(t *testing.T) {
		r := newRigOfTheOnlySet(t, "ses_waits", oauthwire.SessionPath{})
		r.deps.Stored = func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			t.Error("the stored path was asked for while other sign-ins had every turn")
			return sessionpath.Standing{Path: "native"}, nil
		}
		r.deps.Paths = onPath(sessionpath.Native)
		taken := make(chan struct{})
		ctx := context.WithValue(t.Context(), turnKey{}, &turn{deciding: taken, committing: taken, ends: time.Now()})
		_, err := Decide(ctx, r.deps, r.services, r.request(t, sessionOccupant, []string{nativeTag}))
		refused := asRefusal(err)
		require.NotNil(t, refused)
		require.Equal(t, tryAgain, refused.Label)
	})
	t.Run("the path changes after the question", func(t *testing.T) {
		r := newRigOfTheOnlySet(t, "ses_changes", oauthwire.SessionPath{})
		r.deps.Stored = func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			return sessionpath.Standing{Path: "native"}, nil
		}
		r.deps.Paths = onPath(sessionpath.Legacy)
		r.refusedAs(t, notHere, sessionOccupant, nativeTag)
	})
}

func newRigOfTheOnlySet(t *testing.T, session string, told oauthwire.SessionPath) *placementRig {
	t.Helper()
	r := newPlacementRig(t)
	r.session = newSession(t, session, 15*time.Minute)
	r.session.answer.Path = told
	r.deps.Introspect, r.deps.Hold = introspector(r.session), nil
	r.deps.LetsIn, r.deps.NeedsLayout = []sessionpath.Path{sessionpath.Native}, true
	r.deps.NativeGrant, r.deps.Lists = natsgrant.NativeSession, listAnswer(strings.Repeat("ab", 32), nil, nil)
	return r
}

func TestFault_unasked_TheOnlySetAsksForTheStoredPath(t *testing.T) {
	t.Setenv("ONESET_FAULT", "unasked")
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.True(t, err == nil, "the test database's URL does not parse")
	paths := sessionpath.Store{Pool: openPool(t, dsn), Schema: parsed.Query().Get("search_path")}
	offered := sessionpath.Rules{Offer: sessionpath.Offered}
	both, legacyAlone, tooOld := []string{"legacy", "native"}, []string{"legacy"}, string(sessionpath.ProgramTooOld)
	const in, twoSubscribes, notHere, newToken, tryAgain = "in", "the two subscribes alone", "path_not_here", "path_get_new_token", "path_try_again"
	sessions := 0
	for name, row := range map[string]struct {
		told           oauthwire.SessionPath
		asked          int
		native, legacy string
		none           string
	}{
		"native":             {oauthwire.SessionPath{Path: "native", Programs: both}, 0, in, newToken, in},
		"native and too old": {oauthwire.SessionPath{Path: "native", Problem: tooOld, Programs: legacyAlone}, 1, twoSubscribes, notHere, notHere},
		"too old alone":      {oauthwire.SessionPath{Problem: tooOld, Programs: legacyAlone}, 1, newToken, notHere, notHere},
		"nothing":            {oauthwire.SessionPath{}, 1, twoSubscribes, notHere, notHere},
		"legacy":             {oauthwire.SessionPath{Path: "legacy", Programs: both}, 1, newToken, notHere, notHere},
	} {
		for stored, want := range map[string]string{"native": row.native, "legacy": row.legacy, "none": row.none, "an error": tryAgain, "a restore": tryAgain} {
			sessions++
			id := fmt.Sprintf("ses_%d", sessions)
			t.Run("told "+name+", stored "+stored, func(t *testing.T) {
				if path := sessionpath.Path(stored); path.Known() {
					_, refused, err := paths.Admit(t.Context(), offered, sessionpath.Login{Session: id, Told: sessionpath.Told{Path: path},
						Programs: []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}})
					require.NoError(t, err)
					require.Nil(t, refused)
				}
				before, err := paths.Read(t.Context(), id)
				require.NoError(t, err)
				rules, unread := offered, error(nil)
				switch stored {
				case "an error":
					unread = errors.New("no answer")
				case "a restore":
					rules.Offer = sessionpath.Restoring
				}
				asked, judged := 0, 0
				r := newRigOfTheOnlySet(t, id, row.told)
				r.deps.Stored = func(ctx context.Context, login sessionpath.Login) (sessionpath.Standing, error) {
					asked++
					if unread != nil {
						return sessionpath.Standing{}, unread
					}
					return paths.Stored(ctx, rules, login)
				}
				r.deps.Paths = func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					judged++
					if unread != nil {
						return sessionpath.Admission{}, nil, unread
					}
					return paths.Admit(ctx, rules, login)
				}

				decision, _, refused := r.placed(t, sessionOccupant, nativeTag)

				got := in
				switch {
				case refused != nil:
					got = refused.Label
					after, err := paths.Read(t.Context(), id)
					require.NoError(t, err)
					require.Equal(t, before, after, "the refusal changed what is stored")
				case slices.Equal(decision.Grant.PublishDeny, []string{">"}):
					got = twoSubscribes
					require.ElementsMatch(t, []string{"notifications.envoy.deliver." + id, "agentstream." + id + ".control"}, decision.Grant.Subscribe)
				}
				require.Equal(t, want, got)
				require.Equal(t, row.asked, asked)
				if got == notHere {
					require.Zero(t, judged, "the session was judged, which stores a first path")
				}
			})
		}
	}
	t.Run("the question gets no turn", func(t *testing.T) {
		r := newRigOfTheOnlySet(t, "ses_waits", oauthwire.SessionPath{})
		r.deps.Stored = func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			t.Error("the stored path was asked for while other sign-ins had every turn")
			return sessionpath.Standing{Path: "native"}, nil
		}
		r.deps.Paths = onPath(sessionpath.Native)
		taken := make(chan struct{})
		ctx := context.WithValue(t.Context(), turnKey{}, &turn{deciding: taken, committing: taken, ends: time.Now()})
		_, err := Decide(ctx, r.deps, r.services, r.request(t, sessionOccupant, []string{nativeTag}))
		refused := asRefusal(err)
		require.NotNil(t, refused)
		require.Equal(t, tryAgain, refused.Label)
	})
	t.Run("the path changes after the question", func(t *testing.T) {
		r := newRigOfTheOnlySet(t, "ses_changes", oauthwire.SessionPath{})
		r.deps.Stored = func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			return sessionpath.Standing{Path: "native"}, nil
		}
		r.deps.Paths = onPath(sessionpath.Legacy)
		r.refusedAs(t, notHere, sessionOccupant, nativeTag)
	})
}

func TestFault_turn_TheOnlySetAsksForTheStoredPath(t *testing.T) {
	t.Setenv("ONESET_FAULT", "turn")
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.True(t, err == nil, "the test database's URL does not parse")
	paths := sessionpath.Store{Pool: openPool(t, dsn), Schema: parsed.Query().Get("search_path")}
	offered := sessionpath.Rules{Offer: sessionpath.Offered}
	both, legacyAlone, tooOld := []string{"legacy", "native"}, []string{"legacy"}, string(sessionpath.ProgramTooOld)
	const in, twoSubscribes, notHere, newToken, tryAgain = "in", "the two subscribes alone", "path_not_here", "path_get_new_token", "path_try_again"
	sessions := 0
	for name, row := range map[string]struct {
		told           oauthwire.SessionPath
		asked          int
		native, legacy string
		none           string
	}{
		"native":             {oauthwire.SessionPath{Path: "native", Programs: both}, 0, in, newToken, in},
		"native and too old": {oauthwire.SessionPath{Path: "native", Problem: tooOld, Programs: legacyAlone}, 1, twoSubscribes, notHere, notHere},
		"too old alone":      {oauthwire.SessionPath{Problem: tooOld, Programs: legacyAlone}, 1, newToken, notHere, notHere},
		"nothing":            {oauthwire.SessionPath{}, 1, twoSubscribes, notHere, notHere},
		"legacy":             {oauthwire.SessionPath{Path: "legacy", Programs: both}, 1, newToken, notHere, notHere},
	} {
		for stored, want := range map[string]string{"native": row.native, "legacy": row.legacy, "none": row.none, "an error": tryAgain, "a restore": tryAgain} {
			sessions++
			id := fmt.Sprintf("ses_%d", sessions)
			t.Run("told "+name+", stored "+stored, func(t *testing.T) {
				if path := sessionpath.Path(stored); path.Known() {
					_, refused, err := paths.Admit(t.Context(), offered, sessionpath.Login{Session: id, Told: sessionpath.Told{Path: path},
						Programs: []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}})
					require.NoError(t, err)
					require.Nil(t, refused)
				}
				before, err := paths.Read(t.Context(), id)
				require.NoError(t, err)
				rules, unread := offered, error(nil)
				switch stored {
				case "an error":
					unread = errors.New("no answer")
				case "a restore":
					rules.Offer = sessionpath.Restoring
				}
				asked, judged := 0, 0
				r := newRigOfTheOnlySet(t, id, row.told)
				r.deps.Stored = func(ctx context.Context, login sessionpath.Login) (sessionpath.Standing, error) {
					asked++
					if unread != nil {
						return sessionpath.Standing{}, unread
					}
					return paths.Stored(ctx, rules, login)
				}
				r.deps.Paths = func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					judged++
					if unread != nil {
						return sessionpath.Admission{}, nil, unread
					}
					return paths.Admit(ctx, rules, login)
				}

				decision, _, refused := r.placed(t, sessionOccupant, nativeTag)

				got := in
				switch {
				case refused != nil:
					got = refused.Label
					after, err := paths.Read(t.Context(), id)
					require.NoError(t, err)
					require.Equal(t, before, after, "the refusal changed what is stored")
				case slices.Equal(decision.Grant.PublishDeny, []string{">"}):
					got = twoSubscribes
					require.ElementsMatch(t, []string{"notifications.envoy.deliver." + id, "agentstream." + id + ".control"}, decision.Grant.Subscribe)
				}
				require.Equal(t, want, got)
				require.Equal(t, row.asked, asked)
				if got == notHere {
					require.Zero(t, judged, "the session was judged, which stores a first path")
				}
			})
		}
	}
	t.Run("the question gets no turn", func(t *testing.T) {
		r := newRigOfTheOnlySet(t, "ses_waits", oauthwire.SessionPath{})
		r.deps.Stored = func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			t.Error("the stored path was asked for while other sign-ins had every turn")
			return sessionpath.Standing{Path: "native"}, nil
		}
		r.deps.Paths = onPath(sessionpath.Native)
		taken := make(chan struct{})
		ctx := context.WithValue(t.Context(), turnKey{}, &turn{deciding: taken, committing: taken, ends: time.Now()})
		_, err := Decide(ctx, r.deps, r.services, r.request(t, sessionOccupant, []string{nativeTag}))
		refused := asRefusal(err)
		require.NotNil(t, refused)
		require.Equal(t, tryAgain, refused.Label)
	})
	t.Run("the path changes after the question", func(t *testing.T) {
		r := newRigOfTheOnlySet(t, "ses_changes", oauthwire.SessionPath{})
		r.deps.Stored = func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			return sessionpath.Standing{Path: "native"}, nil
		}
		r.deps.Paths = onPath(sessionpath.Legacy)
		r.refusedAs(t, notHere, sessionOccupant, nativeTag)
	})
}

func TestFault_restore_TheOnlySetAsksForTheStoredPath(t *testing.T) {
	t.Setenv("ONESET_FAULT", "restore")
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.True(t, err == nil, "the test database's URL does not parse")
	paths := sessionpath.Store{Pool: openPool(t, dsn), Schema: parsed.Query().Get("search_path")}
	offered := sessionpath.Rules{Offer: sessionpath.Offered}
	both, legacyAlone, tooOld := []string{"legacy", "native"}, []string{"legacy"}, string(sessionpath.ProgramTooOld)
	const in, twoSubscribes, notHere, newToken, tryAgain = "in", "the two subscribes alone", "path_not_here", "path_get_new_token", "path_try_again"
	sessions := 0
	for name, row := range map[string]struct {
		told           oauthwire.SessionPath
		asked          int
		native, legacy string
		none           string
	}{
		"native":             {oauthwire.SessionPath{Path: "native", Programs: both}, 0, in, newToken, in},
		"native and too old": {oauthwire.SessionPath{Path: "native", Problem: tooOld, Programs: legacyAlone}, 1, twoSubscribes, notHere, notHere},
		"too old alone":      {oauthwire.SessionPath{Problem: tooOld, Programs: legacyAlone}, 1, newToken, notHere, notHere},
		"nothing":            {oauthwire.SessionPath{}, 1, twoSubscribes, notHere, notHere},
		"legacy":             {oauthwire.SessionPath{Path: "legacy", Programs: both}, 1, newToken, notHere, notHere},
	} {
		for stored, want := range map[string]string{"native": row.native, "legacy": row.legacy, "none": row.none, "an error": tryAgain, "a restore": tryAgain} {
			sessions++
			id := fmt.Sprintf("ses_%d", sessions)
			t.Run("told "+name+", stored "+stored, func(t *testing.T) {
				if path := sessionpath.Path(stored); path.Known() {
					_, refused, err := paths.Admit(t.Context(), offered, sessionpath.Login{Session: id, Told: sessionpath.Told{Path: path},
						Programs: []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}})
					require.NoError(t, err)
					require.Nil(t, refused)
				}
				before, err := paths.Read(t.Context(), id)
				require.NoError(t, err)
				rules, unread := offered, error(nil)
				switch stored {
				case "an error":
					unread = errors.New("no answer")
				case "a restore":
					rules.Offer = sessionpath.Restoring
				}
				asked, judged := 0, 0
				r := newRigOfTheOnlySet(t, id, row.told)
				r.deps.Stored = func(ctx context.Context, login sessionpath.Login) (sessionpath.Standing, error) {
					asked++
					if unread != nil {
						return sessionpath.Standing{}, unread
					}
					return paths.Stored(ctx, rules, login)
				}
				r.deps.Paths = func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					judged++
					if unread != nil {
						return sessionpath.Admission{}, nil, unread
					}
					return paths.Admit(ctx, rules, login)
				}

				decision, _, refused := r.placed(t, sessionOccupant, nativeTag)

				got := in
				switch {
				case refused != nil:
					got = refused.Label
					after, err := paths.Read(t.Context(), id)
					require.NoError(t, err)
					require.Equal(t, before, after, "the refusal changed what is stored")
				case slices.Equal(decision.Grant.PublishDeny, []string{">"}):
					got = twoSubscribes
					require.ElementsMatch(t, []string{"notifications.envoy.deliver." + id, "agentstream." + id + ".control"}, decision.Grant.Subscribe)
				}
				require.Equal(t, want, got)
				require.Equal(t, row.asked, asked)
				if got == notHere {
					require.Zero(t, judged, "the session was judged, which stores a first path")
				}
			})
		}
	}
	t.Run("the question gets no turn", func(t *testing.T) {
		r := newRigOfTheOnlySet(t, "ses_waits", oauthwire.SessionPath{})
		r.deps.Stored = func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			t.Error("the stored path was asked for while other sign-ins had every turn")
			return sessionpath.Standing{Path: "native"}, nil
		}
		r.deps.Paths = onPath(sessionpath.Native)
		taken := make(chan struct{})
		ctx := context.WithValue(t.Context(), turnKey{}, &turn{deciding: taken, committing: taken, ends: time.Now()})
		_, err := Decide(ctx, r.deps, r.services, r.request(t, sessionOccupant, []string{nativeTag}))
		refused := asRefusal(err)
		require.NotNil(t, refused)
		require.Equal(t, tryAgain, refused.Label)
	})
	t.Run("the path changes after the question", func(t *testing.T) {
		r := newRigOfTheOnlySet(t, "ses_changes", oauthwire.SessionPath{})
		r.deps.Stored = func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			return sessionpath.Standing{Path: "native"}, nil
		}
		r.deps.Paths = onPath(sessionpath.Legacy)
		r.refusedAs(t, notHere, sessionOccupant, nativeTag)
	})
}

func TestFault_change_TheOnlySetAsksForTheStoredPath(t *testing.T) {
	t.Setenv("ONESET_FAULT", "change")
	dsn := storetest.URL(t)
	parsed, err := url.Parse(dsn)
	require.True(t, err == nil, "the test database's URL does not parse")
	paths := sessionpath.Store{Pool: openPool(t, dsn), Schema: parsed.Query().Get("search_path")}
	offered := sessionpath.Rules{Offer: sessionpath.Offered}
	both, legacyAlone, tooOld := []string{"legacy", "native"}, []string{"legacy"}, string(sessionpath.ProgramTooOld)
	const in, twoSubscribes, notHere, newToken, tryAgain = "in", "the two subscribes alone", "path_not_here", "path_get_new_token", "path_try_again"
	sessions := 0
	for name, row := range map[string]struct {
		told           oauthwire.SessionPath
		asked          int
		native, legacy string
		none           string
	}{
		"native":             {oauthwire.SessionPath{Path: "native", Programs: both}, 0, in, newToken, in},
		"native and too old": {oauthwire.SessionPath{Path: "native", Problem: tooOld, Programs: legacyAlone}, 1, twoSubscribes, notHere, notHere},
		"too old alone":      {oauthwire.SessionPath{Problem: tooOld, Programs: legacyAlone}, 1, newToken, notHere, notHere},
		"nothing":            {oauthwire.SessionPath{}, 1, twoSubscribes, notHere, notHere},
		"legacy":             {oauthwire.SessionPath{Path: "legacy", Programs: both}, 1, newToken, notHere, notHere},
	} {
		for stored, want := range map[string]string{"native": row.native, "legacy": row.legacy, "none": row.none, "an error": tryAgain, "a restore": tryAgain} {
			sessions++
			id := fmt.Sprintf("ses_%d", sessions)
			t.Run("told "+name+", stored "+stored, func(t *testing.T) {
				if path := sessionpath.Path(stored); path.Known() {
					_, refused, err := paths.Admit(t.Context(), offered, sessionpath.Login{Session: id, Told: sessionpath.Told{Path: path},
						Programs: []sessionpath.Path{sessionpath.Legacy, sessionpath.Native}})
					require.NoError(t, err)
					require.Nil(t, refused)
				}
				before, err := paths.Read(t.Context(), id)
				require.NoError(t, err)
				rules, unread := offered, error(nil)
				switch stored {
				case "an error":
					unread = errors.New("no answer")
				case "a restore":
					rules.Offer = sessionpath.Restoring
				}
				asked, judged := 0, 0
				r := newRigOfTheOnlySet(t, id, row.told)
				r.deps.Stored = func(ctx context.Context, login sessionpath.Login) (sessionpath.Standing, error) {
					asked++
					if unread != nil {
						return sessionpath.Standing{}, unread
					}
					return paths.Stored(ctx, rules, login)
				}
				r.deps.Paths = func(ctx context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
					judged++
					if unread != nil {
						return sessionpath.Admission{}, nil, unread
					}
					return paths.Admit(ctx, rules, login)
				}

				decision, _, refused := r.placed(t, sessionOccupant, nativeTag)

				got := in
				switch {
				case refused != nil:
					got = refused.Label
					after, err := paths.Read(t.Context(), id)
					require.NoError(t, err)
					require.Equal(t, before, after, "the refusal changed what is stored")
				case slices.Equal(decision.Grant.PublishDeny, []string{">"}):
					got = twoSubscribes
					require.ElementsMatch(t, []string{"notifications.envoy.deliver." + id, "agentstream." + id + ".control"}, decision.Grant.Subscribe)
				}
				require.Equal(t, want, got)
				require.Equal(t, row.asked, asked)
				if got == notHere {
					require.Zero(t, judged, "the session was judged, which stores a first path")
				}
			})
		}
	}
	t.Run("the question gets no turn", func(t *testing.T) {
		r := newRigOfTheOnlySet(t, "ses_waits", oauthwire.SessionPath{})
		r.deps.Stored = func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			t.Error("the stored path was asked for while other sign-ins had every turn")
			return sessionpath.Standing{Path: "native"}, nil
		}
		r.deps.Paths = onPath(sessionpath.Native)
		taken := make(chan struct{})
		ctx := context.WithValue(t.Context(), turnKey{}, &turn{deciding: taken, committing: taken, ends: time.Now()})
		_, err := Decide(ctx, r.deps, r.services, r.request(t, sessionOccupant, []string{nativeTag}))
		refused := asRefusal(err)
		require.NotNil(t, refused)
		require.Equal(t, tryAgain, refused.Label)
	})
	t.Run("the path changes after the question", func(t *testing.T) {
		r := newRigOfTheOnlySet(t, "ses_changes", oauthwire.SessionPath{})
		r.deps.Stored = func(context.Context, sessionpath.Login) (sessionpath.Standing, error) {
			return sessionpath.Standing{Path: "native"}, nil
		}
		r.deps.Paths = onPath(sessionpath.Legacy)
		r.refusedAs(t, notHere, sessionOccupant, nativeTag)
	})
}
