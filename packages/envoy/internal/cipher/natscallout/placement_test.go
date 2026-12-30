//go:build unix

package natscallout

import (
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

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/cipher/config"
	"github.com/sjawhar/envoy/internal/cipher/identity"
	"github.com/sjawhar/envoy/internal/cipher/identity/boot"
	"github.com/sjawhar/envoy/internal/metrics"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natscred"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
)

// placementAccount is the account BROKER_NATS_ACCOUNT names in these tests. It is not $G, so a
// client placed in the configured account is told apart from one placed in the global account by
// default.
const placementAccount = envoyAccount

// sessionTag is the tag a server's render writes for the step this release carries, written by
// hand apart from natslayout.StepTag, so the test holds StepTag to it.
const sessionTag = "envoy-layout-session"

// stepTags are the step tags of the steps this release carries, by the step's name.
var stepTags = map[string]string{"session": sessionTag}

// storeOperatorUsers are the operator users of each step's store accounts, with the account each
// sits in, written by hand apart from the declaration.
var storeOperatorUsers = map[string]map[string]string{
	"session": {
		"operator-notifications": "$G", "operator-mailboxes": "MAILBOXES", "operator-roleleases": "ROLELEASES",
		"operator-rolesuccession": "ROLESUCCESSION", "operator-store": "STORE",
	},
}

// readerAccounts is the account of each diagnostic reader's user at the session step, written by hand
// apart from the declaration.
var readerAccounts = map[string]string{
	"jsread-notifications": "READER_NOTIFICATIONS", "jsread-mailboxes": "READER_MAILBOXES", "jsread-roleleases": "READER_ROLELEASES",
	"jsread-rolesuccession": "READER_ROLESUCCESSION", "jsread-store": "READER_STORE",
}

// firstKinds are the kinds that ParseKinds wants named before another may be.
var firstKinds = map[string][]string{
	"listener": {"session"}, "webhook-listener": {"session"}, "edge-listener": {"session"}, "dispatch": {"session"},
	"topology": {"jsread"},
}

// changed are the kinds that words name, read as the auth service reads its setting.
func changed(t testing.TB, words ...string) natslayout.Kinds {
	t.Helper()
	kinds, err := natslayout.ParseKinds(strings.Join(words, " "))
	require.NoError(t, err)
	return kinds
}

// changingWords are the kinds that the reviewed list of placements gives an account of their own at
// step, each once.
func changingWords(t testing.TB, step string) []string {
	t.Helper()
	var words []string
	for _, row := range reviewed.Placements(step) {
		if !row.Always && !slices.Contains(words, row.Kind) {
			words = append(words, row.Kind)
		}
	}
	require.Contains(t, words, natslayout.KindSession)
	return words
}

// placementRig decides as the auth service does, through Decide and the answer's admit, for one
// client of each kind it is made with: a BROKER_NATS_SERVICES entry of each kind, each of its own
// account, read by config.ParseNATSServices, with ClickHouse's reader and a session beside them,
// over a hold row the test signs (setPhase), with BROKER_NATS_ACCOUNT set to placementAccount.
type placementRig struct {
	services   []config.NATSService
	deps       Deps
	hold       *holdStub
	signer     holdSigner
	gen        uint64
	session    *session
	clickHouse string
}

// placementAccountOf is the platform account of the rig's entry of kind.
func placementAccountOf(kind config.NATSServiceKind) string {
	return "system:serviceaccount:example-placement:" + string(kind)
}

// placementEntry is the rig's BROKER_NATS_SERVICES entry of kind: a machine id for the kinds whose
// grant takes one, the projects of an edge listener's and a proof-frontier entry, and every project
// for the others.
func placementEntry(kind config.NATSServiceKind) string {
	machineID, scope := "-", "*"
	switch kind {
	case config.NATSDispatch, config.NATSListener, config.NATSWebhookListener:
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
)

// serviceOccupant is the occupant an entry of kind's client presents as, by the CONNECT user that
// asks for it.
func serviceOccupant(kind config.NATSServiceKind) natslayout.Occupant {
	return natslayout.Occupant{Kind: string(kind), User: config.NATSService{Kind: kind}.User()}
}

// movedOccupant is the occupant an entry of kind's client presents as at a step once its kind has
// changed over: serviceOccupant, but for the diagnostic reader, whose service user is refused then,
// the reader of the global account's stores.
func movedOccupant(kind config.NATSServiceKind) natslayout.Occupant {
	if kind == config.NATSJSRead {
		return natslayout.Occupant{Kind: natsgrant.KindJSRead, User: "jsread-notifications"}
	}
	return serviceOccupant(kind)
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
	req.ServerTags = tags
	return req
}

// placed is the answer to occupant's client from a server whose tags are tags: the decision, and
// the user the answer encodes, placed in the account its audience names, or the refusal.
func (r *placementRig) placed(t *testing.T, occupant natslayout.Occupant, tags ...string) (Decision, *jwt.UserClaims, *Refusal) {
	t.Helper()
	req := r.request(t, occupant, tags)
	decision, err := Decide(t.Context(), r.deps, r.services, req)
	user, refused := admit(placementAccount, fixtureInventory(t), req, r.deps.now(), decision, asRefusal(err))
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
// account, whatever kinds have changed over. A step tag, alone or beside the private-projects tag,
// places the client of a kind that has changed over as that step declares: the step-down's user in
// the reader account of the global account's stores, a listener in CLIENTS and a session in SESSION. A
// tag under the step prefix that names no step this release carries, and two step tags, are refused
// layout_unknown whatever the client: no server is answered under a step that its render does not
// declare.
func TestTheRequestsTagsChooseThePlacement(t *testing.T) {
	t.Parallel()
	listener, stepdown := serviceOccupant(config.NATSListener), serviceOccupant(config.NATSStepDown)
	r := newPlacementRig(t, config.NATSListener, config.NATSStepDown)
	r.deps.Changed = changed(t, "session", "daemon", "listener", "stepdown")
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	everyone := func(account string) map[natslayout.Occupant]string {
		return map[natslayout.Occupant]string{listener: account, stepdown: account, sessionOccupant: account}
	}
	own := map[natslayout.Occupant]string{listener: "CLIENTS", stepdown: "READER_NOTIFICATIONS", sessionOccupant: "SESSION"}
	for _, row := range []struct {
		name string
		tags []string
		// want is where each occupant is placed; nil refuses every one layout_unknown.
		want map[natslayout.Occupant]string
	}{
		{"no-tag", nil, everyone(placementAccount)},
		{"only-private-projects", []string{natsgrant.PrivateProjectsServerTag}, everyone(placementAccount)},
		{"private-projects-beside-session", []string{natsgrant.PrivateProjectsServerTag, sessionTag}, own},
		{"session", []string{sessionTag}, own},
		{"unknown-step", []string{"envoy-layout-serving"}, nil},
		{"two-step-tags", []string{sessionTag, sessionTag}, nil},
	} {
		t.Run(row.name, func(t *testing.T) {
			for _, occupant := range []natslayout.Occupant{listener, stepdown, sessionOccupant} {
				if row.want == nil {
					r.refusedAs(t, "layout_unknown", occupant, row.tags...)
					continue
				}
				require.Equal(t, row.want[occupant], r.account(t, occupant, row.tags...), "%+v from a server tagged %q", occupant, row.tags)
			}
		})
	}
}

// At a server with a step, each kind stays in the global account until the setting names it, and
// naming it moves that kind alone: for each kind of the reviewed list, with it and the kinds that
// have to go before it named, those are placed in their own accounts and every other client in $G,
// but for a reader of one store account, which has a place in its own account alone and is refused
// before. The users the list places whatever the setting names are in their accounts throughout: an
// operator of one store account, and the hold's census user.
func TestAKindStaysInTheGlobalAccountUntilTheSettingNamesIt(t *testing.T) {
	t.Parallel()
	for step, tag := range stepTags {
		t.Run(step, func(t *testing.T) {
			t.Parallel()
			rows := slices.DeleteFunc(reviewed.Placements(step), func(row reviewed.Placement) bool { return slices.Contains(undecidedPlacements, row.Kind) })
			require.NotEmpty(t, rows)
			r := newPlacementRig(t, hubServiceKinds(t)...)
			r.setPhase(t, natsgrant.OperatorPhaseHeld)
			placedWith := func(words ...string) {
				r.deps.Changed = changed(t, words...)
				for _, row := range rows {
					occupant := natslayout.Occupant{Kind: row.Kind, User: row.User}
					want := "$G"
					switch {
					case row.Always || slices.Contains(words, row.Kind):
						want = row.Account
					case row.Kind == natsgrant.KindJSRead:
						r.refusedAs(t, "reader_user_not_placed", occupant, tag)
						continue
					}
					require.Equal(t, want, r.account(t, occupant, tag), "%+v while the setting names %q", row, words)
				}
			}
			placedWith()
			for _, word := range changingWords(t, step) {
				placedWith(append(slices.Clone(firstKinds[word]), word)...)
			}
		})
	}
}

// momentAt is a moment as the setting writes it.
func momentAt(moment time.Time) string { return moment.UTC().Format("2006-01-02T15:04:05Z") }

// A word with a moment places its kind on one side of the moment as a word without one, and on the
// other as a setting without the word: kind@moment before and from the moment on, and
// kind@until:moment the other way round. A login that starts before the moment ends at it. Every
// other login lasts as it does without a moment: one that starts later, one of another kind and one
// at a server with no step, where nobody changes over.
func TestAWordsMomentMovesItsKindAndEndsItsLogins(t *testing.T) {
	t.Parallel()
	start := time.Now().Truncate(time.Second)
	moment := start.Add(5 * time.Minute)
	reader := natslayout.Occupant{Kind: natsgrant.KindJSRead, User: "jsread-mailboxes"}
	dispatch := serviceOccupant(config.NATSDispatch)
	type placed struct{ account, refused string }
	global := placed{account: "$G"}
	for _, row := range []struct {
		name          string
		occupant      natslayout.Occupant
		word          string
		before, after placed
		lasts         time.Duration
	}{
		{"dispatch", dispatch, "dispatch", global, placed{account: "CLIENTS"}, 15 * time.Minute},
		{"operator", operatorService, "operator", global, placed{account: "CLIENTS"}, 10 * time.Minute},
		{"clickhouse", clickHouseOccupant, "clickhouse", global, placed{account: "CLICKHOUSE"}, 15 * time.Minute},
		{"service of jsread", natslayout.Occupant{Kind: natsgrant.KindJSRead, User: natscred.ServiceUser}, "jsread", global, placed{refused: "reader_user_required"}, 15 * time.Minute},
		{"reader of jsread", reader, "jsread", placed{refused: "reader_user_not_placed"}, placed{account: readerAccounts[reader.User]}, 15 * time.Minute},
	} {
		for _, way := range []struct {
			mark          string
			before, after placed
		}{
			{"@", row.before, row.after},
			{"@until:", row.after, row.before},
		} {
			t.Run(row.name+way.mark, func(t *testing.T) {
				t.Parallel()
				r := newPlacementRig(t, config.NATSDispatch, config.NATSOperator, config.NATSJSRead, config.NATSDaemon)
				r.setPhase(t, natsgrant.OperatorPhaseReleased)
				r.deps.Changed = changed(t, "session", row.word+way.mark+momentAt(moment))
				answer := func(t *testing.T, at time.Time, occupant natslayout.Occupant, tags ...string) (placed, time.Duration) {
					t.Helper()
					r.deps.Now = func() time.Time { return at }
					req := r.request(t, occupant, tags)
					req.IssuedAt = at.Truncate(time.Second)
					decision, err := Decide(t.Context(), r.deps, r.services, req)
					user, refused := admit(placementAccount, fixtureInventory(t), req, at, decision, asRefusal(err))
					if refused != nil {
						return placed{refused: refused.Label}, 0
					}
					return placed{account: user.Audience}, time.Unix(user.Expires, 0).Sub(req.IssuedAt)
				}
				for _, sign := range []struct {
					name  string
					at    time.Time
					want  placed
					lasts time.Duration
				}{
					{"five minutes before", start, way.before, 5 * time.Minute},
					{"a millisecond before", moment.Add(-time.Millisecond), way.before, time.Second},
					{"at the moment", moment, way.after, row.lasts},
					{"a minute after", moment.Add(time.Minute), way.after, row.lasts},
				} {
					got, lasts := answer(t, sign.at, row.occupant, sessionTag)
					require.Equal(t, sign.want, got, sign.name)
					if got.refused == "" {
						require.Equal(t, sign.lasts, lasts, "how long a login lasts that starts %s", sign.name)
					}
				}
				got, lasts := answer(t, start, serviceOccupant(config.NATSDaemon), sessionTag)
				require.Equal(t, global, got, "a kind that the setting does not name")
				require.Equal(t, 15*time.Minute, lasts, "a login of a kind that the setting does not name")
				if row.occupant != reader {
					got, lasts = answer(t, start, row.occupant)
					require.Equal(t, placed{account: placementAccount}, got, "at a server with no step")
					require.Equal(t, row.lasts, lasts, "a login at a server with no step")
				}
			})
		}
	}
}

// A sign-in whose decision begins before its kind's moment and ends after it is decided again: it is
// answered in the account that its kind stands in by then, and not in the one that its kind has left,
// where the server would end it at once. One that is decided in time is decided once.
func TestASignInDecidedOverItsKindsMomentIsDecidedAgain(t *testing.T) {
	t.Parallel()
	moment := time.Now().Truncate(time.Second).Add(time.Minute)
	for _, row := range []struct {
		name    string
		takes   time.Duration
		account string
		asked   int
	}{
		{"in time", time.Millisecond, "$G", 1},
		{"over the moment", time.Second, "CLIENTS", 2},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			r := newPlacementRig(t, config.NATSDispatch)
			r.setPhase(t, natsgrant.OperatorPhaseReleased)
			r.deps.Changed = changed(t, "session", "dispatch@"+momentAt(moment))
			at := moment.Add(-time.Second)
			r.deps.Now = func() time.Time { return at }
			verify, asked := r.deps.ServiceToken, 0
			r.deps.ServiceToken = func(ctx context.Context, raw string) (identity.Caller, error) {
				asked++
				at = at.Add(row.takes)
				return verify(ctx, raw)
			}
			a := &answerer{deps: r.deps, services: r.services, decide: Decide, clock: clock.Real()}
			decision, refused := a.decideWithin(t.Context(), time.Now().Add(time.Minute))(r.request(t, serviceOccupant(config.NATSDispatch), []string{sessionTag}))
			require.Nil(t, refused)
			require.Equal(t, row.account, decision.Account)
			require.Equal(t, row.asked, asked, "how often the sign-in was decided")
		})
	}
}

// With no step tag, which the default render carries, the auth service places every client in the
// account BROKER_NATS_ACCOUNT names, though every kind has changed over: a client of each kind with
// a grant there (hubServiceKinds), ClickHouse's reader, a session, and the operator in each phase
// of the hold row with that phase's grant (natsgrant.Operator). Each store account's operator user
// is refused: no account holds a store without a step. The one exception is the hold's census user,
// placed in the system account while the hold row reads held and refused otherwise.
func TestWithNoTagEveryUserIsPlacedAsOnMain(t *testing.T) {
	t.Parallel()
	kinds := hubServiceKinds(t)
	require.Contains(t, kinds, config.NATSOperator)
	r := newPlacementRig(t, kinds...)
	r.deps.Changed = changed(t, changingWords(t, "session")...)
	r.setPhase(t, natsgrant.OperatorPhaseReleased)
	for _, kind := range kinds {
		if kind == config.NATSOperator {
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
	t.Run("operator", func(t *testing.T) {
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare, natsgrant.OperatorPhaseHeld} {
			r.setPhase(t, phase)
			decision, user, refused := r.placed(t, operatorService)
			require.Nil(t, refused, "the operator under %s", phase)
			require.Equal(t, placementAccount, user.Audience, "the operator under %s", phase)
			require.Equal(t, natsgrant.Operator(phase), decision.Grant, "the operator's grant under %s", phase)
		}
	})
	t.Run("operator-users", func(t *testing.T) {
		for _, phase := range []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhaseHeld} {
			r.setPhase(t, phase)
			for user := range storeOperatorUsers["session"] {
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
}

// A jsread entry, a service's and an agent's alike, admits service and the reader's user of each
// store account, but never both at one time. The readers have changed over once the server names a
// layout step and the setting names jsread. Before that, which one of the two alone does not end,
// service reads the stores where they stand and each reader's user is refused. After it each
// reader's user has the reader's grant in the reader account of its store, and service is refused:
// it would answer one account's streams as though they were all, so the refusal names the users to
// ask with instead. A reader of no store account is refused as unlisted.
func TestServiceIsRefusedForJSReadOnceTheReadersHaveAccounts(t *testing.T) {
	t.Parallel()
	readers := natslayout.JSReadUsers()
	require.ElementsMatch(t, slices.Collect(maps.Keys(readerAccounts)), readers)
	reader := func(user string) natslayout.Occupant {
		return natslayout.Occupant{Kind: natsgrant.KindJSRead, User: user}
	}
	holders := map[string]string{
		"a-service": "system:serviceaccount:example-readers:stream-viewer",
		"an-agent":  "system:serviceaccount:example-agents:agent-7",
	}
	var entries []string
	for _, account := range holders {
		entries = append(entries, "jsread/-/*="+account)
	}
	services, err := config.ParseNATSServices(strings.Join(entries, " "), boot.Settings{})
	require.NoError(t, err)
	for name, account := range holders {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			now := time.Now()
			r := newPlacementRig(t, config.NATSJSRead)
			r.setPhase(t, natsgrant.OperatorPhaseReleased)
			r.services = services
			r.deps.ServiceToken = serviceTokens(map[string]platformToken{"jsread-token": {account: account, issued: now, expiry: now.Add(time.Hour)}})
			requireReads := func(t *testing.T, user, in string, tags ...string) {
				t.Helper()
				decision, answered, refused := r.placed(t, reader(user), tags...)
				require.Nil(t, refused, "%s from a server tagged %q was refused", user, tags)
				require.Equal(t, in, answered.Audience, user)
				require.Equal(t, natsgrant.JSRead(), decision.Grant, user)
				require.Equal(t, "jsread/"+account, decision.Name, user)
			}
			for _, before := range []struct {
				name    string
				tags    []string
				setting string
				in      string
			}{
				{"no step and no setting", nil, "", placementAccount},
				{"the setting alone", nil, "jsread", placementAccount},
				{"the step alone", []string{sessionTag}, "stepdown", "$G"},
			} {
				t.Run(before.name, func(t *testing.T) {
					r.deps.Changed = changed(t, before.setting)
					for _, user := range readers {
						r.refusedAs(t, "reader_user_not_placed", reader(user), before.tags...)
					}
					requireReads(t, "service", before.in, before.tags...)
				})
			}
			t.Run("the step and the setting", func(t *testing.T) {
				r.deps.Changed = changed(t, "jsread")
				r.refusedAs(t, "reader_user_required", reader("service"), sessionTag)
				_, _, refused := r.placed(t, reader("service"), sessionTag)
				for _, user := range readers {
					require.Contains(t, refused.Reason, user)
					requireReads(t, user, readerAccounts[user], sessionTag)
				}
				r.refusedAs(t, labelServiceNotListed, reader("jsread-nosuch"), sessionTag)
			})
		})
	}
}

// undecidedPlacements are the kinds of the reviewed placements that this auth service decides no
// client of: the static users, which the hub's render places, and fan-out's and catch-up's kinds,
// which it does not admit.
var undecidedPlacements = []string{"static", "fanout", "catchup-store", "catchup-answer"}

// At each step, with every kind changed over, the auth service places every occupant it decides
// where the reviewed list of placements (natslayout/reviewed, written apart from the declaration)
// says: each kind config
// admits, under its CONNECT user, each store account's operator user and the hold's census user,
// while the hold row reads held, ClickHouse's reader and a session. The list's other occupants are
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
			r.deps.Changed = changed(t, changingWords(t, step)...)
			r.setPhase(t, natsgrant.OperatorPhaseHeld)
			for _, row := range rows {
				if slices.Contains(undecidedPlacements, row.Kind) {
					continue
				}
				occupant := natslayout.Occupant{Kind: row.Kind, User: row.User}
				require.Equal(t, row.Account, r.account(t, occupant, tag), "%+v at %s", occupant, step)
			}
			require.Equal(t, "$SYS", r.account(t, holdCensus), "the census user with no step tag")
		})
	}
}

// Each store account's operator user, operator-<account word>, is admitted only from a server whose
// tag names a step that declares its store account, and only while the hold row reads held: into
// that store account, under the operator entry's one name, with the held operator's rows of the
// streams that account holds and of no other account's (natsgrant.OperatorHeldIn), and expiring as
// the operator's user does. While the row reads released or
// prepare, or cannot be read, it is refused operator_user_not_held, and so is every one with no
// step tag. A user under the operator prefix that no step declares asks for no entry, and is
// refused as unlisted.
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
				require.Equal(t, natsgrant.OperatorHeldIn(declared.JetStream.Streams), decision.Grant, "%s's grant at %s", user, step)
				require.WithinDuration(t, decided.Add(operatorLife), decision.Expires, time.Second, "%s's user at %s outlives the operator's", user, step)
			}
		}
	})
	t.Run("no-tag", func(t *testing.T) {
		t.Parallel()
		r := newPlacementRig(t, config.NATSOperator)
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		for user := range storeOperatorUsers["session"] {
			r.refusedAs(t, "operator_user_not_held", natslayout.Occupant{Kind: natsgrant.KindOperator, User: user})
		}
	})
	t.Run("undeclared-user", func(t *testing.T) {
		t.Parallel()
		r := newPlacementRig(t, config.NATSOperator)
		r.setPhase(t, natsgrant.OperatorPhaseHeld)
		r.refusedAs(t, labelServiceNotListed, natslayout.Occupant{Kind: natsgrant.KindOperator, User: "operator-nosuch"}, sessionTag)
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

// The hold's census user is admitted only while the hold row reads held, with no step tag and at
// each step alike, into the system account alone, with exactly the census's grant
// (holdCensusGrant): CONNZ, ACCOUNTZ and JSZ of every server, the KICK of a connection, and its own
// inbox, under the operator entry's one name. While the row reads released or prepare, or cannot be
// read, the census user is refused operator_user_not_held, and no answer to the operator entry
// holds the census's KICK (kick-outside-hold). On a server, the census user so admitted sits in
// $SYS, asks CONNZ and is answered, asks JSZ with stream detail and is answered by every server, the
// one this test runs, may send a KICK, is refused an LDM, which its grant does not name, and once
// the row reads released its connect gets an authorization violation that the auth service counts
// as operator_user_not_held (live).
func TestTheHoldCensusUserIsAdmittedOnlyWhileHeldInSYS(t *testing.T) {
	t.Parallel()
	tagged := [][]string{nil, {sessionTag}, {natsgrant.PrivateProjectsServerTag}}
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

// Once the operator has changed over, its user service sits in CLIENTS, which holds no store, so
// while the hold row reads held it is answered with the prepare phase's grant and none of the rows
// only the held phase adds: those go to each store account's operator user. Before that, and with no
// step tag, its held grant is the full list (natsgrant.Operator), in the account that holds today's
// stores.
func TestTheClientsOperatorHoldsNoHeldRowUnderAStep(t *testing.T) {
	t.Parallel()
	prepare := natsgrant.Operator(natsgrant.OperatorPhasePrepare)
	held := natsgrant.Operator(natsgrant.OperatorPhaseHeld)
	heldOnly := slices.DeleteFunc(slices.Clone(held.Publish), func(entry string) bool { return slices.Contains(prepare.Publish, entry) })
	require.NotEmpty(t, heldOnly, "the held phase adds no row")
	r := newPlacementRig(t, config.NATSOperator)
	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	for step, tag := range stepTags {
		r.deps.Changed = changed(t)
		decision, user, refused := r.placed(t, operatorService, tag)
		require.Nil(t, refused, "the operator's service user at %s before it changes over", step)
		require.Equal(t, "$G", user.Audience, "the operator's service user at %s before it changes over", step)
		require.Equal(t, held, decision.Grant, "the operator's service user's held grant at %s before it changes over", step)
		r.deps.Changed = changed(t, "operator")
		decision, user, refused = r.placed(t, operatorService, tag)
		require.Nil(t, refused, "the operator's service user at %s", step)
		require.Equal(t, "CLIENTS", user.Audience, "the operator's service user at %s", step)
		require.Equal(t, prepare, decision.Grant, "the operator's service user's held grant at %s", step)
		for _, row := range heldOnly {
			require.NotContains(t, decision.Grant.Publish, row, "the operator's service user at %s", step)
		}
	}
	decision, user, refused := r.placed(t, operatorService)
	require.Nil(t, refused)
	require.Equal(t, placementAccount, user.Audience)
	require.Equal(t, held, decision.Grant, "the operator's held grant with no step tag")
}

// with is grant with publish and subscribe added to its allow lists.
func with(grant natsgrant.Permissions, publish, subscribe []string) natsgrant.Permissions {
	grant.Publish = append(slices.Clone(grant.Publish), publish...)
	grant.Subscribe = append(slices.Clone(grant.Subscribe), subscribe...)
	return grant
}

// The guard admits a grant that names a system subject only as the hold census's exact grant
// (natsgrant.IsHoldCensus) placed in the system account, and places nothing else there. It
// refuses the census's grant in any other account, the callout account included, whether that is
// the configured account or a step's CLIENTS, the census's grant without its JSZ, and the census's
// grant with anything added: a $NRG or a reply-inbox subscribe, any $SYS subscribe, or another
// system request. It refuses the PING requests' wildcard form, the census's literals or its KICK in
// another kind's grant, and another kind placed in $SYS.
func TestTheGuardAdmitsOnlyTheHoldCensusException(t *testing.T) {
	t.Parallel()
	census := natsgrant.HoldCensus()
	pingWildcard := census
	pingWildcard.Publish = []string{"$SYS.REQ.SERVER.PING.*", natsgrant.HoldCensusKick}
	withoutJsz := census
	withoutJsz.Publish = []string{"$SYS.REQ.SERVER.PING.CONNZ", "$SYS.REQ.SERVER.PING.ACCOUNTZ", "$SYS.REQ.SERVER.*.KICK"}
	for _, row := range []struct {
		name string
		// account is the decision's; "" places it in the configured callout account.
		account  string
		grant    natsgrant.Permissions
		admitted bool
	}{
		{"census-in-sys", "$SYS", census, true},
		{"census-in-callout-account", "", census, false},
		{"census-in-clients", "CLIENTS", census, false},
		{"census-in-another-account", "MAILBOXES", census, false},
		{"added-nrg-subscribe", "$SYS", with(census, nil, []string{"$NRG.>"}), false},
		{"added-inbox-subscribe", "$SYS", with(census, nil, []string{"_INBOX.>"}), false},
		{"sys-subscribe", "$SYS", with(census, nil, []string{"$SYS.ACCOUNT.>"}), false},
		{"ldm", "$SYS", with(census, []string{"$SYS.REQ.SERVER.*.LDM"}, nil), false},
		{"ping-wildcard", "$SYS", pingWildcard, false},
		{"without-jsz", "$SYS", withoutJsz, false},
		{"ping-in-another-kind", "$SYS", with(natsgrant.JSRead(), []string{natsgrant.HoldCensusConnz, natsgrant.HoldCensusAccountz}, nil), false},
		{"kick-in-another-kind", "$SYS", with(natsgrant.Listener("example-hub", natslayout.StoreAccountWords()), []string{natsgrant.HoldCensusKick}, nil), false},
		{"another-kind-in-sys", "$SYS", natsgrant.Daemon(), false},
	} {
		t.Run(row.name, func(t *testing.T) {
			t.Parallel()
			now := time.Now()
			decision := Decision{Name: "operator/" + operatorAccount, Grant: row.grant, Account: row.account, Expires: now.Add(time.Hour)}
			user, refused := admit(config.GlobalNATSAccount, fixtureInventory(t), Request{UserNkey: "UUSER", ServerID: "NSERVER"}, now, decision, nil)
			if row.admitted {
				require.Nil(t, refused, "the guard refused %q in %q", row.grant, row.account)
				require.Equal(t, "$SYS", user.Audience)
				return
			}
			require.NotNil(t, refused, "the guard admitted %q into %s", row.grant, audience(user))
			require.Equal(t, labelSystemSubject, refused.Label, refused.Reason)
			require.Nil(t, user)
		})
	}
}

// During a roll from the default render to a step's, each server's requests are placed by that
// server's own tag: on a server that names no step, in the configured account; on a server whose
// render names the step, in the own account of each kind that has changed over. The two servers carry
// their own configuration, as the pods of a rolling hub do, and the auth service's replicas decide
// with the same Decide and BROKER_NATS_ACCOUNT, $G, for both.
func TestServersOfTwoStepsAreEachAnsweredByTheirOwn(t *testing.T) {
	t.Parallel()
	before := testnats.NewCalloutKeys(t)
	beforeURL := testnats.StartWithCallout(t, before)
	after := testnats.NewCalloutKeys(t)
	_, afterURL := testnats.StartConfig(t,
		"server_tags: ["+fmt.Sprintf("%q", sessionTag)+"]\n"+testnats.CalloutAccountsConfig(after, testnats.CalloutAccounts{JetStream: "SESSION", Clients: "CLIENTS"}),
		[]string{"-js"}, false, testnats.AwaitSeed(after.ServiceSeed))
	r := newPlacementRig(t, config.NATSListener)
	for _, server := range []struct {
		url  string
		keys testnats.CalloutKeys
	}{{beforeURL, before}, {afterURL, after}} {
		settings := serviceSettings(t, server.url, server.keys)
		settings.Services = r.services
		settings.Account = config.GlobalNATSAccount
		startServiceWith(t, settings, Deps{Introspect: r.deps.Introspect, ServiceToken: r.deps.ServiceToken, Changed: changed(t, "session", "daemon", "listener")}, Decide)
	}
	for url, want := range map[string][2]string{beforeURL: {"$G", "$G"}, afterURL: {"CLIENTS", "SESSION"}} {
		listener, err := connectWithServiceToken(t, url, string(config.NATSListener)+"-token")
		require.NoError(t, err, "the listener was not admitted into %s", want[0])
		require.Equal(t, want[0], testnats.ConnAccount(t, listener), "the listener")
		session, err := connectSession(t, url, r.session, nil)
		require.NoError(t, err, "the session was not admitted into %s", want[1])
		require.Equal(t, want[1], testnats.ConnAccount(t, session), "the session")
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

// ungranted are the subjects of the operations that no grant of their kind among grants admits,
// whether or not they cross.
func ungranted(operations []reviewed.SupportedOperation, grants map[string][]natsgrant.Permissions) []string {
	var subjects []string
	for _, operation := range operations {
		if !slices.ContainsFunc(grants[operation.Kind], func(grant natsgrant.Permissions) bool { return admits(grant, operation.Subject) }) {
			subjects = append(subjects, operation.Subject)
		}
	}
	return subjects
}

// Each store operation that the reviewed supported operations (natslayout/reviewed, written apart
// from the grants and the declaration) assign to a kind this auth service admits is, at each step,
// admitted by that kind's grant and crosses from the kind's own account, where the auth service
// places it once it has changed over, into the store account that holds what it names, through a
// service import. Before that the kind stands in the global account beside today's stores, so an
// operation on one of those crosses out of that account by nothing, else it would be answered twice. A
// kind's grants are read as admittedServiceGrants reads them (the operator's in the phases its
// service user holds under a step), built for the reviewed rows' projects, beside ClickHouse's and
// the reviewed rows' session's. An operation the list marks as one that does not cross, a lane that
// stays in the kind's account, is admitted too and crosses through no service import at all. The two
// barrier publishes alone are admitted by no grant: the listener's denies them. No issued grant of a
// listener admits a subject of a protected family that another client writes, such as a role's kept
// session or daemon lane, and no service import carries one out of its account. Only the reviewed
// operations are checked: no operation is read off a grant's wildcards, since notifications.> is no
// evidence of a publisher. The control rows drop from the proof-frontier grant the pull of its
// durable, which crosses, and from the edge listener's its project's role lanes, which do not, and
// the grant check then names each.
func TestEveryAdmittedKindsStoreOperationCrossesIntoItsAccount(t *testing.T) {
	t.Parallel()
	kinds := hubServiceKinds(t)
	require.Contains(t, kinds, config.NATSListener)
	session, err := natsgrant.Session("s1")
	require.NoError(t, err)
	grants := map[string][]natsgrant.Permissions{natsgrant.KindClickHouse: {natsgrant.ClickHouse()}, natslayout.KindSession: {session}}
	occupants := map[string]natslayout.Occupant{natsgrant.KindClickHouse: clickHouseOccupant, natslayout.KindSession: sessionOccupant}
	for _, kind := range kinds {
		if admitted := admittedServiceGrants(t, kind, []natsgrant.OperatorPhase{natsgrant.OperatorPhaseReleased, natsgrant.OperatorPhasePrepare}); len(admitted) > 0 {
			grants[string(kind)] = admitted
			occupants[string(kind)] = movedOccupant(kind)
		}
	}
	operations := reviewed.SupportedOperations()
	require.NotEmpty(t, operations)
	barriers := []string{"notifications.envoy.hold.barrier", "notifications.envoy.mailbox.hold.barrier"}
	refusedToListeners := []string{
		"notifications.envoy.kept.session.p1.s1",
		"notifications.envoy.kept.daemon.p1.r1",
		"notifications.envoy.mailbox.session.s1",
		"notifications.envoy.mailbox.fence.p0",
		"notifications.envoy.mailbox.role.p1.r1",
		"notifications.envoy.fanout.p0",
		"notifications.envoy.authority.pass",
		"notifications.envoy.retire.s1",
		"notifications.envoy.deadletter.s1.c1",
		"notifications.envoy.deadletter.r.p1.r1",
		"notifications.envoy.catchup.visibility",
		"notifications.envoy.agentinput.cut",
		"notifications.envoy.context.p1",
	}
	r := newPlacementRig(t, kinds...)
	r.setPhase(t, natsgrant.OperatorPhaseHeld)
	for step, tag := range stepTags {
		t.Run(step, func(t *testing.T) {
			r.deps.Changed = changed(t, changingWords(t, step)...)
			require.ElementsMatch(t, barriers, ungranted(operations, grants), "operations that their kind's grant does not admit")
			layout, err := natslayout.Declared(natslayout.Step(step), natslayout.Inputs{})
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
				if slices.ContainsFunc(via, func(imported natslayout.ServiceImport) bool { return imported.From == "$G" }) {
					require.Empty(t, crossings(layout, "$G", operation.Subject), "%s's %s of %s, which $G answers itself, also crosses out of it at %s",
						operation.Kind, operation.Operation, operation.Subject, step)
				}
			}
			for _, kind := range []string{natsgrant.KindListener, natsgrant.KindWebhookListener, natsgrant.KindEdgeListener} {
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
			require.ElementsMatch(t, append(slices.Clone(barriers), dropped), ungranted(operations, narrowed), kind)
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
		natsgrant.KindClickHouse, natsgrant.KindFanout, natsgrant.KindCatchupStore, natsgrant.KindCatchupAnswer,
		natslayout.KindSession, natslayout.KindStatic,
	}
	for _, kind := range kinds {
		known = append(known, string(kind))
	}
	for step := range stepTags {
		layout, err := natslayout.Declared(natslayout.Step(step), natslayout.Inputs{})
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
