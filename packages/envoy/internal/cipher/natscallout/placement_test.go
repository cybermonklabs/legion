//go:build unix

package natscallout

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/jwt/v2"
	"github.com/nats-io/nats-server/v2/server"
	"github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/cipher/sessionpath"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/natslevel"
)

// placementAccount is the account BROKER_NATS_ACCOUNT names in these tests. It is not $G, so a
// client placed in the configured account is told apart from one placed in the global account by
// default.
const placementAccount = envoyAccount

// The tags a server's render writes for each step this release carries, written by hand apart from
// natslayout.StepTag, so the test holds StepTag to them.
const (
	firstHoldTag   = "envoy-layout-first-hold"
	containmentTag = "envoy-layout-containment"
)

// stepTags are the step tags of the steps this release carries, by the step's name.
var stepTags = map[string]string{"first-hold": firstHoldTag, "containment": containmentTag}

// storeOperatorUsers are the operator users of each step's store accounts, with the account each
// sits in, written by hand apart from the declaration.
var storeOperatorUsers = map[string]map[string]string{
	"first-hold": {"operator-notifications": "JETSTREAM"},
	"containment": {
		"operator-notifications": "JETSTREAM", "operator-mailboxes": "MAILBOXES", "operator-legacy": "LEGACY",
		"operator-roleclaims": "ROLECLAIMS", "operator-cistate": "CISTATE", "operator-roleleases": "ROLELEASES",
		"operator-rolesuccession": "ROLESUCCESSION", "operator-presence": "PRESENCE", "operator-redelivery": "REDELIVERY",
		"operator-store": "STORE",
	},
}

type placementRig struct {
	services   []config.NATSService
	deps       Deps
	hold       *holdStub
	signer     holdSigner
	gen        uint64
	session    *session
	clickHouse string
}

func placementAccountOf(kind config.NATSServiceKind) string {
	if kind == config.NATSFanoutAnswer {
		kind = config.NATSFanout
	}
	return "system:serviceaccount:example-placement:" + string(kind)
}

// placementEntry is the rig's BROKER_NATS_SERVICES entry of kind: a machine id for the kinds whose
// grant takes one, the projects of an edge listener's and a proof-frontier entry, and every project
// for the others.
func placementEntry(kind config.NATSServiceKind) string {
	machineID, scope := "-", "*"
	switch kind {
	case config.NATSDispatch, config.NATSDispatchListener, config.NATSListener, config.NATSWebhookListener:
		machineID = "example-" + string(kind)
	case config.NATSEdgeListener:
		machineID, scope = "edge-a", "PRIV"
	case config.NATSProofFrontier:
		scope = "EXAMPLE"
	}
	return string(kind) + "/" + machineID + "/" + scope + "=" + placementAccountOf(kind)
}

func newPlacementRig(t *testing.T, kinds ...config.NATSServiceKind) *placementRig {
	t.Helper()
	now := time.Now()
	entries := make([]string, len(kinds))
	tokens := map[string]platformToken{}
	for i, kind := range kinds {
		entries[i] = placementEntry(kind)
		tokens[string(kind)+"-token"] = platformToken{account: placementAccountOf(kind), issued: now, expiry: now.Add(time.Hour)}
	}
	services, err := config.ParseNATSServices(strings.Join(entries, " "), boot.Settings{})
	require.NoError(t, err)
	issuer, issuerPublic := newIssuer(t)
	clickHouse, _ := clickHouseJWT(t, issuer, now, now.Add(24*time.Hour))
	r := &placementRig{services: services, hold: &holdStub{}, signer: newHoldSigner(t), session: newSession(t, "ses_a", 15*time.Minute), clickHouse: clickHouse}
	r.deps = Deps{Introspect: introspector(r.session), ServiceToken: serviceTokens(tokens), ClickHouseIssuer: issuerPublic,
		Hold: NewHoldView(r.hold.read, r.signer.HoldKeys, nil, nil)}
	return r
}

// setPhase writes the hold row in phase at the next gen, signed by the operator's key.
func (r *placementRig) setPhase(t *testing.T, phase natsgrant.OperatorPhase) {
	t.Helper()
	r.gen++
	r.hold.set(rowOf(r.signer.reading(t, r.gen, phase, "hold-1")))
}

// The occupants the rig's clients present as: a service by its kind and CONNECT user, a session and
// ClickHouse's reader.
var (
	sessionOccupant    = natslayout.Occupant{Kind: natslayout.KindSession}
	clickHouseOccupant = natslayout.Occupant{Kind: natsgrant.KindClickHouse, User: natscred.ClickHouseUser}
	operatorService    = natslayout.Occupant{Kind: natsgrant.KindOperator, User: natscred.ServiceUser}
	holdCensus         = natslayout.Occupant{Kind: natsgrant.KindOperator, User: natscred.HoldCensusUser}
	holdProbe          = natslayout.Occupant{Kind: natsgrant.KindOperator, User: "hold-probe"}
)

// serviceOccupant is the occupant an entry of kind's client presents as, by the CONNECT user that
// asks for it.
func serviceOccupant(kind config.NATSServiceKind) natslayout.Occupant {
	return natslayout.Occupant{Kind: string(kind), User: config.NATSService{Kind: kind}.User()}
}

// request is the authorization request of occupant's client from a server whose tags are tags: a
// session's token and proof, ClickHouse's JWT, or the platform token of the rig's entry of the
// occupant's kind beside its CONNECT user.
func (r *placementRig) request(t *testing.T, occupant natslayout.Occupant, tags []string) Request {
	t.Helper()
	var req Request
	switch occupant.Kind {
	case natslayout.KindSession:
		req = r.session.request(t, "nonce")
	case natsgrant.KindClickHouse:
		req = Request{UserNkey: "UUSER", ServerID: "NSERVER", User: natscred.ClickHouseUser, Password: r.clickHouse, Host: "10.0.0.7"}
	default:
		req = serviceRequest(occupant.Kind + "-token")
		req.User = occupant.User
	}
	req.Received = r.deps.now()
	req.ServerTags = tags
	return req
}

// placed is the answer to occupant's client from a server whose tags are tags: the decision, and
// the user the answer encodes, placed in the account its audience names, or the refusal.
func (r *placementRig) placed(t *testing.T, occupant natslayout.Occupant, tags ...string) (Decision, *jwt.UserClaims, *Refusal) {
	t.Helper()
	return r.answered(t, r.request(t, occupant, tags))
}

func (r *placementRig) answered(t *testing.T, req Request) (Decision, *jwt.UserClaims, *Refusal) {
	t.Helper()
	decision, err := Decide(t.Context(), r.deps, r.services, req)
	user, refused := admit(placementAccount, fixtureInventory(t), natslevel.Newest(), req, decision, asRefusal(err), r.deps.now(), nil)
	return decision, user, refused
}

// account is the account the answer places occupant's client in, failing the test on a refusal.
func (r *placementRig) account(t *testing.T, occupant natslayout.Occupant, tags ...string) string {
	t.Helper()
	_, user, refused := r.placed(t, occupant, tags...)
	require.Nil(t, refused, "%+v from a server tagged %q was refused", occupant, tags)
	return user.Audience
}

// refusedAs requires occupant's client from a server whose tags are tags to be refused under label.
func (r *placementRig) refusedAs(t *testing.T, label string, occupant natslayout.Occupant, tags ...string) {
	t.Helper()
	_, user, refused := r.placed(t, occupant, tags...)
	require.NotNil(t, refused, "%+v from a server tagged %q was admitted into %s", occupant, tags, audience(user))
	require.Equal(t, label, refused.Label, "%+v from a server tagged %q: %s", occupant, tags, refused.Reason)
	require.Nil(t, user)
}

// audience is user's audience, for a failure's message.
func audience(user *jwt.UserClaims) string {
	if user == nil {
		return "no account"
	}
	return user.Audience
}

// The step that a request's server names in its tags chooses where its client is placed. With no
// step tag, or with the private-projects tag alone, the client is placed in the configured
// account. Beside the private-projects tag, a step tag places the client as that step
// declares: a JetStream reader in CLIENTS at the first hold, and in JETSTREAM's reader account at
// the containment cut. A tag under the step prefix that names no step this release carries, and two
// step tags, are refused layout_unknown whatever the client: no server is answered under a step
// that its render does not declare.
func TestTheRequestsTagsChooseThePlacement(t *testing.T) {
	t.Parallel()
	listener, jsread := serviceOccupant(config.NATSListener), serviceOccupant(config.NATSJSRead)
	r := newPlacementRig(t, config.NATSListener, config.NATSJSRead)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	everyone := func(account string) map[natslayout.Occupant]string {
		return map[natslayout.Occupant]string{listener: account, jsread: account, sessionOccupant: account}
	}
	for _, row := range []struct {
		name string
		tags []string
		// want is where each occupant is placed; nil refuses every one layout_unknown.
		want map[natslayout.Occupant]string
	}{
		{"no-tag", nil, everyone(placementAccount)},
		{"only-private-projects", []string{natsgrant.PrivateProjectsServerTag}, everyone(placementAccount)},
		{"private-projects-beside-first-hold", []string{natsgrant.PrivateProjectsServerTag, firstHoldTag}, everyone("CLIENTS")},
		{"containment", []string{containmentTag}, map[natslayout.Occupant]string{listener: "CLIENTS", jsread: "READER_JETSTREAM", sessionOccupant: "CLIENTS"}},
		{"unknown-step", []string{"envoy-layout-serving"}, nil},
		{"two-step-tags", []string{firstHoldTag, containmentTag}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, occupant := range []natslayout.Occupant{listener, jsread, sessionOccupant} {
				if row.want == nil {
					r.refusedAs(t, "layout_unknown", occupant, row.tags...)
					continue
				}
				require.Equal(t, row.want[occupant], r.account(t, occupant, row.tags...), "%+v from a server tagged %q", occupant, row.tags)
			}
		})
	}
}

// Each step this release carries places every session in CLIENTS, where no client may publish on
// catch-up's session subjects (TestNoAdmittedKindPublishesACatchupSession), so a session on native is
// refused there. With no step tag it is admitted. A session on legacy and a program too old for native,
// which publishes nothing, are placed where the server's tags say.
func TestASessionOnNativeIsRefusedWhereAStepPlacesItInClients(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name, account string
		tags          []string
	}{
		{"no-tag", placementAccount, nil},
		{"only-private-projects", placementAccount, []string{natsgrant.PrivateProjectsServerTag}},
		{"first-hold", "CLIENTS", []string{firstHoldTag}},
		{"containment", "CLIENTS", []string{containmentTag}},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t)
			r.setPhase(t, natsgrant.OperatorPhaseReleased)
			r.deps.NativeGrant, r.deps.Lists = natsgrant.NativeSession, listAnswer("a-list", nil, nil)
			for _, admission := range []sessionpath.Admission{{Path: sessionpath.Legacy}, {Path: sessionpath.Native, TwoSubscribes: true}} {
				r.deps.Paths = pathAnswer(admission, nil, nil)
				require.Equal(t, row.account, r.account(t, sessionOccupant, row.tags...), "%+v", admission)
			}
			r.deps.Paths = onPath(sessionpath.Native)
			if row.account != "CLIENTS" {
				require.Equal(t, row.account, r.account(t, sessionOccupant, row.tags...))
				return
			}
			decision, user, refused := r.placed(t, sessionOccupant, row.tags...)
			require.NotNil(t, refused, "the session on native was admitted into %s", audience(user))
			require.Equal(t, labelPathTryAgain, refused.Label)
			require.ErrorContains(t, refused.Cause, "places a session on the path native in CLIENTS")
			require.Equal(t, Decision{}, decision)
		})
	}
}

// With no step tag, which the default render carries, the auth service places every client in the
// account BROKER_NATS_ACCOUNT names: a client of each kind config declares (config.NATSServiceKinds),
// ClickHouse's reader, a session, the hold's probe, and the operator in each phase of the
// hold row with that phase's grant (natsgrant.Operator), held included, where its one addition is
// the source rows of the first hold's moves out of the global account that Operator(held) lacks
// (natsgrant.GlobalSourceMoveRows). Each store account's operator user is refused: no account holds
// a store without a step. Two users are the exception, both placed in the system account: the hold's
// census user, while the hold row reads held and refused otherwise, and the connection-cut login, which
// is refused while the row reads held. Every other client but the operator is refused then too.
func TestWithNoTagEveryUserIsPlacedAsOnMain(t *testing.T) {
	t.Parallel()
	kinds := config.NATSServiceKinds()
	require.Contains(t, kinds, config.NATSOperator)
	r := newPlacementRig(t, kinds...)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	for _, kind := range kinds {
		if kind == config.NATSOperator || kind == config.NATSConnectionCut {
			continue
		}
		t.Run(string(kind), func(t *testing.T) {
			require.Equal(t, placementAccount, r.account(t, serviceOccupant(kind)))
		})
	}
	t.Run("clickhouse", func(t *testing.T) {
		require.Equal(t, placementAccount, r.account(t, clickHouseOccupant))
	})
	t.Run("session", func(t *testing.T) {
		require.Equal(t, placementAccount, r.account(t, sessionOccupant))
	})
	t.Run("hold-probe", func(t *testing.T) {
		require.Equal(t, placementAccount, r.account(t, holdProbe))
	})
	t.Run("operator", func(t *testing.T) {
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld} {
			r.setPhase(t, phase)
			decision, user, refused := r.placed(t, operatorService)
			require.Nil(t, refused, "the operator under %s", phase)
			require.Equal(t, placementAccount, user.Audience, "the operator under %s", phase)
			require.Equal(t, noTagOperatorGrant(t, phase), decision.Grant, "the operator's grant under %s", phase)
		}
	})
	t.Run("operator-users", func(t *testing.T) {
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhaseHeld} {
			r.setPhase(t, phase)
			for user := range storeOperatorUsers["containment"] {
				r.refusedAs(t, "operator_user_not_held", natslayout.Occupant{Kind: natsgrant.KindOperator, User: user})
			}
		}
	})
	t.Run("hold-census", func(t *testing.T) {
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		require.Equal(t, "$SYS", r.account(t, holdCensus))
		r.setPhase(t, natsgrant.OperatorPhaseReleased)
		r.refusedAs(t, "operator_user_not_held", holdCensus)
	})
	t.Run("connection-cut", func(t *testing.T) {
		r.setPhase(t, natsgrant.OperatorPhaseReleased)
		require.Equal(t, "$SYS", r.account(t, connectionCut))
	})
	t.Run("held", func(t *testing.T) {
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		r.refusedAs(t, labelHeld, sessionOccupant)
		r.refusedAs(t, labelHeld, clickHouseOccupant)
		for _, kind := range kinds {
			if kind != config.NATSOperator && kind != config.NATSConnectionCut {
				r.refusedAs(t, labelHeld, serviceOccupant(kind))
			}
		}
	})
}

var undecidedPlacements = []string{"static", "catchup-census"}

// At each step, the auth service places every occupant it decides where the reviewed list of
// placements (natslayout/reviewed, written apart from the declaration) says: while the hold row
// reads released, each kind config admits, under its CONNECT user, the hold's probe, ClickHouse's
// reader and a session; and while it reads held, which refuses every other client, the operator's
// user service, each store account's operator user and the hold's census user. The list's other occupants are
// named in undecidedPlacements, so a placement of a kind the auth service does not decide fails here
// until it does, or the list names it. The census user's row is the system account at each step,
// where the auth service places it with no step tag too.
func TestEachStepPlacesEveryOccupantAsTheReviewedListSays(t *testing.T) {
	t.Parallel()
	for step, tag := range stepTags {
		t.Run(step, func(t *testing.T) {
			rows := reviewed.Placements(step)
			require.NotEmpty(t, rows, "the reviewed list places nothing at %s", step)
			var kinds []config.NATSServiceKind
			var undecided []string
			for _, row := range rows {
				switch {
				case slices.Contains(undecidedPlacements, row.Kind):
					undecided = append(undecided, row.Kind)
				case row.Kind == natsgrant.KindClickHouse, row.Kind == natslayout.KindSession:
				case !slices.Contains(kinds, config.NATSServiceKind(row.Kind)):
					kinds = append(kinds, config.NATSServiceKind(row.Kind))
				}
			}
			require.ElementsMatch(t, undecidedPlacements, undecided, "the reviewed placements at %s this auth service decides none of", step)
			r := newPlacementRig(t, kinds...)
			for _, row := range rows {
				if slices.Contains(undecidedPlacements, row.Kind) {
					continue
				}
				phase := natsgrant.OperatorPhaseReleased
				if row.Kind == natsgrant.KindOperator && row.User != "hold-probe" {
					phase = natsgrant.OperatorPhaseHeld
				}
				r.setPhase(t, phase)
				occupant := natslayout.Occupant{Kind: row.Kind, User: row.User}
				require.Equal(t, row.Account, r.account(t, occupant, tag), "%+v at %s", occupant, step)
			}
			r.setPhase(t, natsgrant.OperatorPhaseHeld)
			require.Equal(t, "$SYS", r.account(t, holdCensus), "the census user with no step tag")
		})
	}
}

// Each store account's operator user, operator-<account word>, is admitted only from a server whose
// tag names a step that declares its store account, and only while the hold row reads held: into
// that store account, under the operator entry's one name, with the held operator's rows of the
// streams that account holds and its side of the step's moves (storeOperatorGrant), and expiring
// as the operator's user does.
// While the row reads released or prepare, or there is no row, it is refused
// operator_user_not_held, and so is a user of another step's store account, and every one with no
// step tag. While the read of the row itself fails, it and the census user are refused
// hold_unknown, as the operator's user service is. A user under the operator prefix that no step
// declares asks for no entry, and is refused as unlisted.
func TestTheStoreAccountsOperatorUserIsAdmittedOnlyWhileHeld(t *testing.T) {
	t.Parallel()
	for _, row := range []struct {
		name string
		set  func(t *testing.T, r *placementRig)
	}{
		{"released", func(t *testing.T, r *placementRig) { r.setPhase(t, natsgrant.OperatorPhaseReleased) }},
		{"prepare", func(t *testing.T, r *placementRig) { r.setPhase(t, natsgrant.OperatorPhasePrepare) }},
		{"unknown", func(_ *testing.T, r *placementRig) { r.hold.set(holdAnswer{}) }},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSOperator)
			row.set(t, r)
			for step, users := range storeOperatorUsers {
				for user := range users {
					r.refusedAs(t, "operator_user_not_held", natslayout.Occupant{Kind: natsgrant.KindOperator, User: user}, stepTags[step])
				}
			}
		})
	}
	t.Run("failed-read", func(t *testing.T) {
		t.Parallel()
		r := newPlacementRig(t, config.NATSOperator)
		r.hold.set(holdAnswer{err: fmt.Errorf("natshold: read the hold row: no answer")})
		for step, users := range storeOperatorUsers {
			for user := range users {
				r.refusedAs(t, "hold_unknown", natslayout.Occupant{Kind: natsgrant.KindOperator, User: user}, stepTags[step])
			}
			r.refusedAs(t, "hold_unknown", holdCensus, stepTags[step])
			r.refusedAs(t, "hold_unknown", operatorService, stepTags[step])
		}
	})
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		r := newPlacementRig(t, config.NATSOperator)
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		for step, users := range storeOperatorUsers {
			layout, err := natslayout.Declared(natslayout.Step(step), natslayout.Inputs{})
			require.NoError(t, err)
			for user, account := range users {
				decided := time.Now()
				decision, answered, refused := r.placed(t, natslayout.Occupant{Kind: natsgrant.KindOperator, User: user}, stepTags[step])
				require.Nil(t, refused, "%s at %s", user, step)
				require.Equal(t, account, answered.Audience, "%s at %s", user, step)
				require.Equal(t, r.services[0].Name(), decision.Name, "%s at %s signs the operator entry's name", user, step)
				declared, ok := layout.Account(account)
				require.True(t, ok, "%s declares no %s", step, account)
				require.Equal(t, storeOperatorGrant(layout, declared), decision.Grant, "%s's grant at %s", user, step)
				require.WithinDuration(t, decided.Add(operatorLife), decision.Expires, time.Second, "%s's user at %s outlives the operator's", user, step)
			}
		}
	})
	t.Run("another-steps-user", func(t *testing.T) {
		t.Parallel()
		r := newPlacementRig(t, config.NATSOperator)
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		for user := range storeOperatorUsers["containment"] {
			if _, both := storeOperatorUsers["first-hold"][user]; !both {
				r.refusedAs(t, "operator_user_not_held", natslayout.Occupant{Kind: natsgrant.KindOperator, User: user}, firstHoldTag)
			}
		}
	})
	t.Run("no-tag", func(t *testing.T) {
		t.Parallel()
		r := newPlacementRig(t, config.NATSOperator)
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		for user := range storeOperatorUsers["containment"] {
			r.refusedAs(t, "operator_user_not_held", natslayout.Occupant{Kind: natsgrant.KindOperator, User: user})
		}
	})
	t.Run("undeclared-user", func(t *testing.T) {
		t.Parallel()
		r := newPlacementRig(t, config.NATSOperator)
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		r.refusedAs(t, labelServiceNotListed, natslayout.Occupant{Kind: natsgrant.KindOperator, User: "operator-nosuch"}, containmentTag)
	})
}

// kickSubject is a KICK request to one server, which natsgrant.HoldCensusKick matches.
const kickSubject = "$SYS.REQ.SERVER.NSERVER.KICK"

// holdCensusGrant is the hold census user's grant, written by hand apart from natsgrant.HoldCensus,
// which Decide answers with, so the test holds that builder to it.
var holdCensusGrant = natsgrant.Permissions{
	Publish:   []string{"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.PING.ACCOUNTZ", "$SYS.REQ.SERVER.PING.JSZ", "$SYS.REQ.SERVER.*.KICK"},
	Subscribe: []string{"_INBOX_envoy._hold_census.>"},
}

// The hold's probe presents the operator's token and is decided as every other client is, not by the
// operator's phase. While the hold row reads released or prepare it is admitted with natsgrant's
// HoldProbe grant alone, written here by hand, under the operator entry's one name: into CLIENTS at
// each step, and into the configured account with no step tag. While the row reads held it is refused
// held, though the same token's user service is admitted at that moment, and while there is no row or
// its read fails it is refused hold_unknown. On a server (live) a held row refuses the probe's
// connect, and the operator's connection beside it stays up and is answered.
func TestTheHoldProbeIsDecidedAsEveryOtherClient(t *testing.T) {
	t.Parallel()
	grant := natsgrant.Permissions{Publish: []string{"_ENVOY_HOLD_PROBE.none"}, Subscribe: []string{"_ENVOY_HOLD_PROBE.none"}}
	places := []struct {
		tags    []string
		account string
	}{{nil, placementAccount}, {[]string{firstHoldTag}, "CLIENTS"}, {[]string{containmentTag}, "CLIENTS"}}
	for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare} {
		t.Run(string(phase), func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSOperator)
			r.setPhase(t, phase)
			for _, place := range places {
				decision, user, refused := r.placed(t, holdProbe, place.tags...)
				require.Nil(t, refused, "the probe from a server tagged %q", place.tags)
				require.Equal(t, place.account, user.Audience, "the probe from a server tagged %q", place.tags)
				require.Equal(t, grant, decision.Grant, "the probe from a server tagged %q", place.tags)
				require.Equal(t, r.services[0].Name(), decision.Name)
			}
		})
	}
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		r := newPlacementRig(t, config.NATSOperator)
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		for _, place := range places {
			r.refusedAs(t, "held", holdProbe, place.tags...)
			require.Equal(t, place.account, r.account(t, operatorService, place.tags...), "the operator beside the refused probe, from a server tagged %q", place.tags)
		}
	})
	for name, answer := range map[string]holdAnswer{
		"no-row":      {},
		"failed-read": {err: fmt.Errorf("natshold: read the hold row: no answer")},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSOperator)
			r.hold.set(answer)
			for _, place := range places {
				r.refusedAs(t, "hold_unknown", holdProbe, place.tags...)
			}
		})
	}
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		keys := testnats.NewCalloutKeys(t)
		url := testnats.StartWithCallout(t, keys)
		r := newPlacementRig(t, config.NATSOperator)
		r.setPhase(t, natsgrant.OperatorPhasePrepare)
		settings := serviceSettings(t, url, keys)
		settings.Services = r.services
		startServiceWith(t, settings, r.deps, Decide)
		connect := func(user string) (*nats.Conn, error) {
			nc, err := nats.Connect(url, nats.UserInfo(user, string(config.NATSOperator)+"-token"),
				nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())
			if err == nil {
				t.Cleanup(nc.Close)
			}
			return nc, err
		}
		_, err := connect("hold-probe")
		require.NoError(t, err, "the probe was refused outside the hold")
		operator, err := connect(natscred.ServiceUser)
		require.NoError(t, err, "the operator was refused outside the hold")
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		_, err = connect("hold-probe")
		require.ErrorIs(t, err, nats.ErrAuthorization, "the probe was admitted while the row reads held")
		require.NoError(t, operator.FlushWithContext(testnats.Context(t)), "the operator's connection did not outlive the probe's refusal")
		_, err = connect(natscred.ServiceUser)
		require.NoError(t, err, "the operator was refused while the row reads held")
	})
}

// The hold's census user is admitted only while the hold row reads held, with no step tag and at
// each step alike, into the system account alone, with exactly the census's grant
// (holdCensusGrant): CONNZ, ACCOUNTZ and JSZ of every server, the KICK of a connection, and its own
// inbox, under the operator entry's one name. While the row reads released or prepare, or there is
// no row, the census user is refused operator_user_not_held, and no answer to the operator entry
// holds the census's KICK (kick-outside-hold). On a server, the census user so admitted sits in
// $SYS, asks CONNZ and is answered, asks JSZ with stream detail and is answered by every server, the
// one this test runs, may send a KICK, is refused an LDM, which its grant does not name, and once
// the row reads released its connect gets an authorization violation that the auth service counts
// as operator_user_not_held (live).
func TestTheHoldCensusUserIsAdmittedOnlyWhileHeldInSYS(t *testing.T) {
	t.Parallel()
	tagged := [][]string{nil, {firstHoldTag}, {containmentTag}, {natsgrant.PrivateProjectsServerTag}}
	t.Run("held", func(t *testing.T) {
		t.Parallel()
		r := newPlacementRig(t, config.NATSOperator)
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		for _, tags := range tagged {
			decision, user, refused := r.placed(t, holdCensus, tags...)
			require.Nil(t, refused, "the census user from a server tagged %q", tags)
			require.Equal(t, "$SYS", user.Audience, "the census user from a server tagged %q", tags)
			require.Equal(t, holdCensusGrant, decision.Grant, "the census user from a server tagged %q", tags)
			require.Equal(t, r.services[0].Name(), decision.Name)
		}
	})
	t.Run("kick-outside-hold", func(t *testing.T) {
		t.Parallel()
		for name, set := range map[string]func(t *testing.T, r *placementRig){
			"released": func(t *testing.T, r *placementRig) { r.setPhase(t, natsgrant.OperatorPhaseReleased) },
			"prepare":  func(t *testing.T, r *placementRig) { r.setPhase(t, natsgrant.OperatorPhasePrepare) },
			"unknown":  func(_ *testing.T, r *placementRig) { r.hold.set(holdAnswer{}) },
		} {
			r := newPlacementRig(t, config.NATSOperator)
			set(t, r)
			for _, tags := range tagged {
				r.refusedAs(t, "operator_user_not_held", holdCensus, tags...)
				decision, _, refused := r.placed(t, operatorService, tags...)
				require.Nil(t, refused, "the operator under %s from a server tagged %q", name, tags)
				require.False(t, matchesAny(decision.Grant.Publish, kickSubject, false), "the operator under %s holds a KICK: %q", name, decision.Grant.Publish)
			}
		}
	})
	t.Run("live", func(t *testing.T) {
		t.Parallel()
		keys := testnats.NewCalloutKeys(t)
		url := testnats.StartWithCallout(t, keys)
		r := newPlacementRig(t, config.NATSOperator)
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		settings := serviceSettings(t, url, keys)
		settings.Services = r.services
		registry := metrics.New()
		deps := r.deps
		deps.Metrics = NewMetrics(registry)
		startServiceWith(t, settings, deps, Decide)
		token := string(config.NATSOperator) + "-token"
		errs := make(chan error, 8)
		census, err := nats.Connect(url, nats.UserInfo(natscred.HoldCensusUser, token), nats.CustomInboxPrefix(natsgrant.HoldCensusInbox),
			nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect(), nats.ErrorHandler(func(_ *nats.Conn, _ *nats.Subscription, err error) {
				select {
				case errs <- err:
				default:
				}
			}))
		require.NoError(t, err, "the census user was not admitted while the row reads held")
		t.Cleanup(census.Close)
		require.Equal(t, "$SYS", testnats.ConnAccount(t, census))
		ctx := testnats.Context(t)
		answer, err := census.RequestWithContext(ctx, natsgrant.HoldCensusConnz, []byte(`{}`))
		require.NoError(t, err, "the census user's CONNZ was not answered")
		require.Contains(t, string(answer.Data), `"connections"`)
		answer, err = census.Request(natsgrant.HoldCensusJsz, []byte(`{"streams": true}`), 10*time.Second)
		require.NoError(t, err, "the census user's JSZ was not answered")
		var jsz server.ServerAPIJszResponse
		require.NoError(t, json.Unmarshal(answer.Data, &jsz))
		require.Nil(t, jsz.Error, "%s", answer.Data)
		require.Equal(t, census.ConnectedServerId(), jsz.Server.ID, "the server that answered the JSZ")
		require.NotNil(t, jsz.Data, "%s", answer.Data)
		kick := strings.Replace(natsgrant.HoldCensusKick, "*", census.ConnectedServerId(), 1)
		_, err = census.RequestWithContext(ctx, kick, []byte(`{"cid":4294967295}`))
		require.NoError(t, err, "the census user's KICK was not answered")
		ldm := strings.Replace(natsgrant.HoldCensusKick, "KICK", "LDM", 1)
		ldm = strings.Replace(ldm, "*", census.ConnectedServerId(), 1)
		require.NoError(t, census.Publish(ldm, nil))
		require.NoError(t, census.FlushWithContext(ctx))
		require.ErrorContains(t, testwait.Receive(t, "the census user's publish of "+ldm+" to be refused", errs), fmt.Sprintf("Permissions Violation for Publish to %q", ldm))
		r.setPhase(t, natsgrant.OperatorPhaseReleased)
		again, err := nats.Connect(url, nats.UserInfo(natscred.HoldCensusUser, token), nats.Timeout(testwait.UntilGiveUp(t)), nats.NoReconnect())
		if err == nil {
			again.Close()
		}
		require.ErrorIs(t, err, nats.ErrAuthorization, "the census user was admitted while the row reads released")
		testwait.Until(t, "the census user's refusal counted "+labelOperatorNotHeld, func() (int, bool) {
			refused := refusedFor(t, registry, labelOperatorNotHeld)
			return refused, refused == 1
		})
	})
}

// Under a step, the operator entry's user service sits in CLIENTS, which holds no store, so while
// the hold row reads held it is answered with natsgrant.HeldClientsOperator and none of the rows only
// the held phase adds: those go to each store account's operator user. Once the row reads released
// again, it holds Operator(released) whole at the same step, the deletes of the role service's stores
// included. With no step tag, its held grant is the full list (natsgrant.Operator), as before any
// step, with the global account's side of the first hold's moves (noTagOperatorGrant).
func TestTheClientsOperatorHoldsNoHeldRowUnderAStep(t *testing.T) {
	t.Parallel()
	clients := natsgrant.HeldClientsOperator()
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	heldOnly := slices.DeleteFunc(slices.Clone(held.Publish), func(entry string) bool { return slices.Contains(clients.Publish, entry) })
	require.NotEmpty(t, heldOnly, "the held phase adds no row")
	r := newPlacementRig(t, config.NATSOperator)
	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	for step, tag := range stepTags {
		decision, user, refused := r.placed(t, operatorService, tag)
		require.Nil(t, refused, "the operator's service user at %s", step)
		require.Equal(t, "CLIENTS", user.Audience, "the operator's service user at %s", step)
		require.Equal(t, clients, decision.Grant, "the operator's service user's held grant at %s", step)
		for _, row := range heldOnly {
			require.NotContains(t, decision.Grant.Publish, row, "the operator's service user at %s", step)
		}
	}
	decision, user, refused := r.placed(t, operatorService)
	require.Nil(t, refused)
	require.Equal(t, placementAccount, user.Audience)
	require.Equal(t, noTagOperatorGrant(t, natsgrant.OperatorPhaseHeld), decision.Grant, "the operator's held grant with no step tag")
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	for step, tag := range stepTags {
		decision, _, refused := r.placed(t, operatorService, tag)
		require.Nil(t, refused, "the operator's service user at %s after the hold", step)
		require.Equal(t, natsgrant.Operator(natsgrant.OperatorPhaseReleased), decision.Grant, "the operator's service user's grant at %s after the hold", step)
		for _, store := range roleServiceStores {
			require.Contains(t, decision.Grant.Publish, "$JS.API.STREAM.DELETE."+store, "the operator's service user at %s after the hold", step)
		}
	}
}

// with is grant with publish and subscribe added to its allow lists.
func with(grant natsgrant.Permissions, publish, subscribe []string) natsgrant.Permissions {
	grant.Publish = append(slices.Clone(grant.Publish), publish...)
	grant.Subscribe = append(slices.Clone(grant.Subscribe), subscribe...)
	return grant
}

// The guard admits a grant that names a system subject only as the hold census's exact grant
// (natsgrant.IsHoldCensus) or as the connection cut's (natsgrant.IsConnectionCut), each placed in the
// system account, and places nothing else there. It refuses the census's grant in any other account,
// the callout account included, whether that is the configured account or a step's CLIENTS, the
// census's grant without its JSZ, and the census's grant with anything added: a $NRG or a reply-inbox
// subscribe, any $SYS subscribe, or another system request. It refuses the PING requests' wildcard
// form, the census's literals or its KICK in another kind's grant, and another kind placed in $SYS. It
// holds the connection cut's grant to the same: any other account, and any subject more or less, is
// refused.
// The one other exception is a connection's request about its own login, in the exact grants of the
// role service's two sign-ins (natsgrant.RoleStorage, natsgrant.RoleService) and of the read service's
// (natsgrant.CatchupAnswer), and outside $SYS.
func TestTheGuardAdmitsOnlyTheHoldCensusException(t *testing.T) {
	t.Parallel()
	census := natsgrant.HoldCensus()
	pingWildcard := census
	pingWildcard.Publish = []string{"$SYS.REQ.SERVER.PING.*", natsgrant.HoldCensusKick}
	withoutJsz := census
	withoutJsz.Publish = []string{"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.PING.ACCOUNTZ", "$SYS.REQ.SERVER.*.KICK"}
	topology := natsgrant.Topology()
	cut := natsgrant.ConnectionCut()
	cutWithoutKick := cut
	cutWithoutKick.Publish = []string{"$SYS.REQ.SERVER.PING.CONNZ"}
	cutPingWildcard := cut
	cutPingWildcard.Publish = []string{"$SYS.REQ.SERVER.PING.*", "$SYS.REQ.SERVER.*.KICK"}
	for _, row := range []struct {
		name string
		// account is the decision's; "" places it in the configured callout account.
		account  string
		grant    natsgrant.Permissions
		admitted bool
	}{
		{"topology-in-callout-account", "", topology, true},
		{"topology-in-clients", "CLIENTS", topology, true},
		{"topology-with-its-denies", "", natsgrant.FamilyDeny(topology, natsgrant.FamilyGrantListener), true},
		{"topology-in-sys", "$SYS", topology, false},
		{"topology-with-another-system-request", "", with(topology, []string{"$SYS.REQ.USER.AUTH"}, nil), false},
		{"topology-with-a-system-subscribe", "", with(topology, nil, []string{"$SYS.REQ.USER.AUTH"}), false},
		{"census-in-sys", "$SYS", census, true},
		{"census-in-callout-account", "", census, false},
		{"census-in-clients", "CLIENTS", census, false},
		{"census-in-another-account", "JETSTREAM", census, false},
		{"added-nrg-subscribe", "$SYS", with(census, nil, []string{"$NRG.>"}), false},
		{"added-inbox-subscribe", "$SYS", with(census, nil, []string{"_INBOX.>"}), false},
		{"sys-subscribe", "$SYS", with(census, nil, []string{"$SYS.ACCOUNT.>"}), false},
		{"ldm", "$SYS", with(census, []string{"$SYS.REQ.SERVER.*.LDM"}, nil), false},
		{"ping-wildcard", "$SYS", pingWildcard, false},
		{"without-jsz", "$SYS", withoutJsz, false},
		{"ping-in-another-kind", "$SYS", with(natsgrant.JSRead(), []string{natsgrant.HoldCensusConnz, natsgrant.HoldCensusAccountz}, nil), false},
		{"kick-in-another-kind", "$SYS", with(natsgrant.Listener("example-hub", natslayout.StoreAccountWords()), []string{natsgrant.HoldCensusKick}, nil), false},
		{"another-kind-in-sys", "$SYS", natsgrant.Daemon(), false},
		{"cut-in-sys", "$SYS", cut, true},
		{"cut-in-callout-account", "", cut, false},
		{"cut-in-clients", "CLIENTS", cut, false},
		{"cut-in-another-account", "JETSTREAM", cut, false},
		{"cut-with-ldm", "$SYS", with(cut, []string{"$SYS.REQ.SERVER.*.LDM"}, nil), false},
		{"cut-with-accountz", "$SYS", with(cut, []string{"$SYS.REQ.SERVER.PING.ACCOUNTZ"}, nil), false},
		{"cut-with-a-plain-publish", "$SYS", with(cut, []string{"notifications.example"}, nil), false},
		{"cut-with-sys-subscribe", "$SYS", with(cut, nil, []string{"$SYS.ACCOUNT.>"}), false},
		{"cut-with-inbox-subscribe", "$SYS", with(cut, nil, []string{"_INBOX.>"}), false},
		{"cut-ping-wildcard", "$SYS", cutPingWildcard, false},
		{"cut-without-kick", "$SYS", cutWithoutKick, false},
		{"role-storage", "ROLE", natsgrant.RoleStorage(), true},
		{"role-storage-in-sys", "$SYS", natsgrant.RoleStorage(), false},
		{"role-storage-with-a-ping", "ROLE", with(natsgrant.RoleStorage(), []string{natsgrant.HoldCensusConnz}, nil), false},
		{"role-storage-with-a-sys-subscribe", "ROLE", with(natsgrant.RoleStorage(), nil, []string{"$SYS.ACCOUNT.>"}), false},
		{"catchup-answer", "SERVING", natsgrant.CatchupAnswer(), true},
		{"catchup-answer-in-sys", "$SYS", natsgrant.CatchupAnswer(), false},
		{"catchup-answer-with-a-ping", "SERVING", with(natsgrant.CatchupAnswer(), []string{natsgrant.HoldCensusConnz}, nil), false},
		{"login-info-in-the-storage-login", "CATCHUP_STORE", with(natsgrant.CatchupStore(), []string{natsgrant.LoginSubject}, nil), false},
		{"login-info-in-another-kind", "CLIENTS", with(natsgrant.Daemon(), []string{natsgrant.LoginSubject}, nil), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now()
			decision := Decision{Name: "operator/" + operatorAccount, Grant: row.grant, Account: row.account, Expires: now.Add(time.Hour)}
			user, refused := admit(config.GlobalNATSAccount, fixtureInventory(t), natslevel.Newest(), Request{UserNkey: "UUSER", ServerID: "NSERVER", Received: now}, decision, nil, now, nil)
			if row.admitted {
				require.Nil(t, refused, "the guard refused %q in %q", row.grant, row.account)
				require.Equal(t, cmp.Or(row.account, config.GlobalNATSAccount), user.Audience)
				return
			}
			require.NotNil(t, refused, "the guard admitted %q into %s", row.grant, audience(user))
			require.Equal(t, labelSystemSubject, refused.Label, refused.Reason)
			require.Nil(t, user)
		})
	}
}

// During a roll from the default render to a step's, each server's requests are placed by that
// server's own tag: on a server that names no step, in the configured account;
// on a server whose render names the first hold, in that step's CLIENTS. The two servers carry
// their own configuration, as the pods of a rolling hub do, and the auth service's replicas decide
// with the same Decide and BROKER_NATS_ACCOUNT, $G, for both. A session on native gets into the first
// server alone.
func TestServersOfTwoStepsAreEachAnsweredByTheirOwn(t *testing.T) {
	t.Parallel()
	before := testnats.NewCalloutKeys(t)
	beforeURL := startPatientCallout(t, before)
	after := testnats.NewCalloutKeys(t)
	_, afterURL := testnats.StartConfig(t,
		withHubTimeout(t, "server_tags: ["+fmt.Sprintf("%q", firstHoldTag)+"]\n"+testnats.CalloutAccountsConfig(after, testnats.CalloutAccounts{JetStream: "JETSTREAM", Clients: "CLIENTS"}), patientTimeout(t)),
		[]string{"-js"}, false, testnats.AwaitSeed(after.ServiceSeed))
	r := newPlacementRig(t, config.NATSListener)
	onNative := newSession(t, "ses_native", 15*time.Minute)
	for _, server := range []struct {
		url  string
		keys testnats.CalloutKeys
	}{{beforeURL, before}, {afterURL, after}} {
		settings := serviceSettings(t, server.url, server.keys)
		settings.Services = r.services
		settings.Account = config.GlobalNATSAccount
		startServiceWith(t, settings, Deps{Introspect: introspector(r.session, onNative), ServiceToken: r.deps.ServiceToken, NativeGrant: natsgrant.NativeSession, Lists: listAnswer("a-list", nil, nil),
			Paths: func(_ context.Context, login sessionpath.Login) (sessionpath.Admission, *sessionpath.Refused, error) {
				if login.Session == onNative.id {
					return sessionpath.Admission{Path: sessionpath.Native}, nil, nil
				}
				return sessionpath.Admission{Path: sessionpath.Legacy}, nil, nil
			}}, Decide)
	}
	for url, want := range map[string]string{beforeURL: config.GlobalNATSAccount, afterURL: "CLIENTS"} {
		listener, err := connectWithServiceToken(t, url, string(config.NATSListener)+"-token")
		require.NoError(t, err, "the listener was not admitted by the server whose account is %s", want)
		require.Equal(t, want, testnats.ConnAccount(t, listener), "the listener")
		session, err := connectSession(t, url, r.session, nil)
		require.NoError(t, err, "the session was not admitted by the server whose account is %s", want)
		require.Equal(t, want, testnats.ConnAccount(t, session), "the session")
		native, err := connectSession(t, url, onNative, nil)
		if want == "CLIENTS" {
			require.ErrorIs(t, err, nats.ErrAuthorization, "the session on native at the server whose account is %s", want)
			continue
		}
		require.NoError(t, err, "the session on native was not admitted by the server whose account is %s", want)
		require.Equal(t, want, testnats.ConnAccount(t, native), "the session on native")
	}
}

// storeOf is the store a subject reaches: the stream or bucket a JetStream API, acknowledgement or
// key subject names among streams, the declared streams, and "" for a subject that names none, such
// as a stored publish of a notification or the account's own JetStream info.
func storeOf(subject string, streams []string) string {
	tokens := strings.Split(subject, ".")
	if len(tokens) > 1 && tokens[0] == "$KV" {
		return "KV_" + tokens[1]
	}
	for _, token := range tokens {
		if slices.Contains(streams, token) {
			return token
		}
	}
	return ""
}

// crossings are the service imports of account that carry a publish of subject out of it, each to
// the account it names. A stream import carries nothing out of its importing account.
func crossings(layout natslayout.Layout, account, subject string) []natslayout.ServiceImport {
	importing, ok := layout.Account(account)
	if !ok {
		return nil
	}
	return slices.DeleteFunc(importing.ServiceImports, func(imported natslayout.ServiceImport) bool {
		return !server.SubjectMatchesFilter(subject, imported.LocalSubject())
	})
}

// intoStore reports whether one of imports crosses into the account that holds store, or into any
// account that holds a store when store is "".
func intoStore(layout natslayout.Layout, imports []natslayout.ServiceImport, store string) bool {
	return slices.ContainsFunc(imports, func(imported natslayout.ServiceImport) bool {
		from, ok := layout.Account(imported.From)
		return ok && from.JetStream != nil && (store == "" || slices.Contains(from.JetStream.Streams, store))
	})
}

// admits reports whether grant's publish allow admits subject and its deny does not refuse it.
func admits(grant natsgrant.Permissions, subject string) bool {
	return matchesAny(grant.Publish, subject, false) && !matchesAny(grant.PublishDeny, subject, false)
}

// ungranted are the subjects of the operations at step that no grant of their kind among grants
// admits, whether or not they cross.
func ungranted(operations []reviewed.SupportedOperation, grants map[string][]natsgrant.Permissions, step string) []string {
	var subjects []string
	for _, operation := range operations {
		if !operation.AppliesTo(step) {
			continue
		}
		if !slices.ContainsFunc(grants[operation.Kind], func(grant natsgrant.Permissions) bool { return admits(grant, operation.Subject) }) {
			subjects = append(subjects, operation.Subject)
		}
	}
	return subjects
}

// Each store operation that the reviewed supported operations (natslayout/reviewed, written apart
// from the grants and the declaration) assign to a kind this auth service admits, at each step the
// row holds at, is admitted by that kind's grant and crosses from the account the auth service
// places the kind in into the store account that holds what it names, through a service import. A
// kind's grants are read as admittedServiceGrants reads them (the operator's in the phases its
// service user holds under a step), built for the reviewed rows' projects, beside ClickHouse's and
// the reviewed rows' session's. An operation the list marks as one that does not cross, a lane that
// stays in the kind's account, is admitted too and crosses through no service import at all. The three
// barrier publishes and a project's instructions alone are admitted by no grant: the listener's denies
// them. No issued grant of a listener admits a subject of a protected family that another client
// writes, such as a role's kept session or daemon lane, and no service import carries one out of its
// account. Only the reviewed
// operations are checked: no operation is read off a grant's wildcards, since notifications.> is no
// evidence of a publisher. The control rows drop from the proof-frontier grant the pull of its
// durable, which crosses, and from the edge listener's its project's role lanes, which do not, and
// the grant check then names each.
func TestEveryAdmittedKindsStoreOperationCrossesIntoItsAccount(t *testing.T) {
	t.Parallel()
	kinds := config.NATSServiceKinds()
	require.Contains(t, kinds, config.NATSListener)
	session := sessionAnswer(t, newSession(t, "s1", time.Hour))
	grants := map[string][]natsgrant.Permissions{natsgrant.KindClickHouse: {natsgrant.ClickHouse()}, natslayout.KindSession: {session}}
	occupants := map[string]natslayout.Occupant{natsgrant.KindClickHouse: clickHouseOccupant, natslayout.KindSession: sessionOccupant}
	for _, kind := range kinds {
		if kind == config.NATSConnectionCut {
			continue
		}
		if admitted := admittedServiceGrants(t, kind, []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare}); len(admitted) > 0 {
			grants[string(kind)] = admitted
			occupants[string(kind)] = serviceOccupant(kind)
		}
	}
	operations := reviewed.SupportedOperations()
	require.NotEmpty(t, operations)
	refused := []string{"notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier", "notifications.envoy.mailbox.role.hold.barrier", "notifications.legion.p1.input.v1.x"}
	refusedToListeners := []string{
		"notifications.envoy.kept.session.p1.s1",
		"notifications.envoy.kept.daemon.p1.r1",
		"notifications.envoy.mailbox.session.s1",
		"notifications.envoy.mailbox.fence.p0",
		"notifications.envoy.mailbox.role.p1.r1.c1",
		"notifications.envoy.fanout.p0",
		"notifications.envoy.authority.pass",
		"notifications.envoy.retire.s1",
		"notifications.envoy.deadletter.s1.c1",
		"notifications.envoy.deadletter.r.p1.r1",
		"notifications.envoy.catchup.visibility",
		"notifications.envoy.agentinput.cut",
		"notifications.envoy.context.p1",
		"notifications.legion.p1.input.v1.x",
	}
	r := newPlacementRig(t, kinds...)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	for step, tag := range stepTags {
		t.Run(step, func(t *testing.T) {
			require.ElementsMatch(t, refused, ungranted(operations, grants, step), "operations at %s that their kind's grant does not admit", step)
			inputs, err := natslayout.TopologyInputs(nil)
			require.NoError(t, err)
			layout, err := natslayout.Declared(natslayout.Step(step), inputs)
			require.NoError(t, err)
			var streams []string
			for _, store := range layout.StoreAccounts() {
				streams = append(streams, store.JetStream.Streams...)
			}
			placed := map[string]string{}
			for kind, occupant := range occupants {
				placed[kind] = r.account(t, occupant, tag)
			}
			for _, operation := range operations {
				if !operation.AppliesTo(step) {
					continue
				}
				account, admitted := placed[operation.Kind]
				require.True(t, admitted, "the supported operation %+v names a kind this auth service admits no client of", operation)
				via := crossings(layout, account, operation.Subject)
				if !operation.Crosses {
					require.Empty(t, via, "%s's %s of %s crosses out of %s at %s", operation.Kind, operation.Operation, operation.Subject, account, step)
					continue
				}
				store := storeOf(operation.Subject, streams)
				require.True(t, intoStore(layout, via, store), "%s's %s of %s does not cross from %s into the account that holds %q at %s: %+v",
					operation.Kind, operation.Operation, operation.Subject, account, store, step, via)
			}
			for _, kind := range []string{natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindEdgeListener, natsgrant.KindDispatchListener} {
				require.NotEmpty(t, grants[kind], "the auth service issues no grant to a %s", kind)
				for _, subject := range refusedToListeners {
					for _, grant := range grants[kind] {
						require.False(t, admits(grant, subject), "a %s's issued grant admits %s", kind, subject)
					}
					require.Empty(t, crossings(layout, placed[kind], subject), "%s crosses out of a %s's account at %s", subject, kind, step)
				}
			}
		})
	}
	t.Run("dropped-grant", func(t *testing.T) {
		for kind, dropped := range map[string]string{
			natsgrant.KindProofFrontier: "$JS.API.CONSUMER.MSG.NEXT.ENVOY_NOTIFICATIONS.proof-frontier-dispatch-" + reviewedProject,
			natsgrant.KindEdgeListener:  "notifications.role." + reviewedEdgeProject + ".r1",
		} {
			narrowed := maps.Clone(grants)
			narrowed[kind] = nil
			for _, grant := range grants[kind] {
				grant.Publish = slices.DeleteFunc(slices.Clone(grant.Publish), func(entry string) bool { return server.SubjectMatchesFilter(dropped, entry) })
				narrowed[kind] = append(narrowed[kind], grant)
			}
			require.ElementsMatch(t, append(slices.Clone(refused), dropped), ungranted(operations, narrowed, "containment"), kind)
		}
	})
}

// unknownPlacedKinds are the placements whose kind is none of known.
func unknownPlacedKinds(placements []natslayout.Placement, known []string) []natslayout.Placement {
	return slices.DeleteFunc(slices.Clone(placements), func(p natslayout.Placement) bool { return slices.Contains(known, p.Kind) })
}

// Each placement of each step's declaration names a kind this auth service knows: a kind config
// declares (config.NATSServiceKinds), a kind natsgrant names that config does not admit,
// ClickHouse's reader, a session or a static user; a misspelt kind is caught. Each placement of a
// kind config declares names a CONNECT user that asks for an entry of that kind, so the occupant
// it places is one a client can present.
func TestEveryPlacedKindIsAKindCipherKnows(t *testing.T) {
	t.Parallel()
	kinds := config.NATSServiceKinds()
	require.Contains(t, kinds, config.NATSListener)
	known := []string{
		natsgrant.KindClickHouse, natsgrant.KindCatchupCensus, natslayout.KindSession, natslayout.KindStatic,
	}
	for _, kind := range kinds {
		known = append(known, string(kind))
	}
	for _, step := range []natslayout.Step{natslayout.StepFirstHold, natslayout.StepContainment} {
		layout, err := natslayout.Declared(step, natslayout.Inputs{})
		require.NoError(t, err)
		require.NotEmpty(t, layout.Placements, "%s places nothing", step)
		require.Empty(t, unknownPlacedKinds(layout.Placements, known), "%s places a kind this auth service does not know", step)
		misspelt := append(slices.Clone(layout.Placements), natslayout.Placement{Occupant: natslayout.Occupant{Kind: "lsitener", User: natscred.ServiceUser}, Account: "CLIENTS"})
		require.Len(t, unknownPlacedKinds(misspelt, known), 1, "a misspelt kind at %s", step)
		for _, p := range layout.Placements {
			if kind := config.NATSServiceKind(p.Kind); slices.Contains(kinds, kind) {
				require.Contains(t, config.NATSService{Kind: kind}.Users(), p.User, "%s places %+v, a user no entry of its kind is asked for by", step, p.Occupant)
			}
		}
	}
}
