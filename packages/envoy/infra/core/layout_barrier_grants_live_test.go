package core_test

import (
	"maps"
	"slices"
	"strings"
	"testing"

	natsserver "github.com/nats-io/nats-server/v2/server"
	natsgo "github.com/nats-io/nats.go"
	"github.com/stretchr/testify/require"

	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/natslayout"
	"github.com/sjawhar/envoy/natslayout/reviewed"
	"github.com/sjawhar/envoy/topology"
)

// Every other grant the tree builds or renders is refused both barriers on a server, and stores
// nothing, beside the users TestOnlyTheHeldOperatorStoresABarrier judges: from the held render,
// with a fixture stream capturing both barriers, the held daemon's grant (HeldDaemon), the session
// user's (HeldSession), and HeldAPI of an explicit permissions daemon's grant and of a grant that
// publishes > with the required denies; the intake receiver's grant (IntakeReceiver), the hold
// census's (HoldCensus) and one session's (Session), each a static user of the global account,
// where the fixture stream would capture a publish their grant admitted, though calloutd places the
// census in the system account, where no stream captures; and the prepared operator
// (Operator(prepare)) from calloutd. Each publish of either barrier draws the server's permissions
// violation and leaves the stream's count, while the held operator's JetStream publish of each is
// stored, so the stream ends with those two alone.
func TestNoBuiltOrRenderedGrantStoresABarrier(t *testing.T) {
	t.Parallel()
	h := heldRigHub(t)
	h.auth.Held = true
	admin := adminIn("")
	intake := &rigStatic{name: "fixture-intake-receiver", grant: natsgrant.IntakeReceiver()}
	census := &rigStatic{name: "fixture-hold-census", grant: natsgrant.HoldCensus()}
	sessionGrant, err := natsgrant.Session("layout-barrier-session")
	require.NoError(t, err)
	session := &rigStatic{name: "fixture-session", grant: sessionGrant}
	s := startRigServer(t, "layout-barrier-grants", "", withStatic(t, h.text(t, natslayout.Layout{}), admin, intake, census, session))
	barriers := []string{bus.NotificationsHoldBarrier, bus.MailboxHoldBarrier}
	stream := createIn(t, static(t, s.url, admin.name, admin.seed).Conn, "LAYOUT_BARRIERS", barriers...)

	held := h.startCallout(t, []string{s.url}, "held")
	operator, err := service(t, s.url, natsgrant.KindOperator, "", "")
	require.NoError(t, err)
	for _, barrier := range barriers {
		requireStored(t, operator.Conn, stream, barrier)
	}

	refused := func(t *testing.T, c *rigClient) {
		t.Helper()
		for _, barrier := range barriers {
			before := streamMsgs(t, stream)
			requireRefusedPublish(t, c, barrier, "", []byte("not a barrier"))
			require.Equal(t, before, streamMsgs(t, stream), "a refused publish of %s was stored", barrier)
		}
	}
	for _, row := range []struct {
		name    string
		connect func(t *testing.T) *rigClient
	}{
		{"held-daemon", func(t *testing.T) *rigClient { return static(t, s.url, rigDaemon, h.seeds[rigDaemon]) }},
		{"held-session", func(t *testing.T) *rigClient { return mustConnect(t, s.url, rigSessions) }},
		{"held-explicit-daemon", func(t *testing.T) *rigClient { return static(t, s.url, rigExplicitDaemon, h.seeds[rigExplicitDaemon]) }},
		{"held-wildcard-allow", func(t *testing.T) *rigClient { return static(t, s.url, rigOperator, h.seeds[rigOperator]) }},
		{"intake-receiver", func(t *testing.T) *rigClient { return connectStatic(t, s.url, intake) }},
		{"hold-census", func(t *testing.T) *rigClient { return connectStatic(t, s.url, census) }},
		{"session-grant", func(t *testing.T) *rigClient { return connectStatic(t, s.url, session) }},
	} {
		t.Run(row.name, func(t *testing.T) { refused(t, row.connect(t)) })
	}
	held.stop(t)
	t.Run("prepared-operator", func(t *testing.T) {
		prepared := h.startCallout(t, []string{s.url}, "prepare")
		defer prepared.stop(t)
		c, err := service(t, s.url, natsgrant.KindOperator, "", "")
		require.NoError(t, err)
		refused(t, c)
	})
	require.EqualValues(t, len(barriers), streamMsgs(t, stream), "a barrier publish other than the held operator's was stored")
}

// No containment-cut writer writes a family through the context records' alias: on the
// containment render with the fixture context-source rows, which import the epoch consumer's info
// and its reset into JETSTREAM under the envoyctx alias, each grant reviewed.CutWriters gives at
// the cut, held by a static user of JETSTREAM, the one account whose imports carry the alias, sends
// each alias request with its reply aimed at a kept session subject, which the notification stream
// in JETSTREAM captures, and draws the server's permissions violation, the stream's count
// unchanged; a client of CLIENTS allowed every subject draws the server's no-responders status on
// each alias request, since CLIENTS imports no alias, the count unchanged. The twins: a fixture
// requester of JETSTREAM whose grant admits the alias has each request answered once on its own
// inbox, by STORE's JetStream about the epoch consumer, and its same info request with its reply
// aimed at the kept session subject is stored there.
func TestNoCutWriterWritesAFamilyThroughTheContextAlias(t *testing.T) {
	t.Parallel()
	const target = "notifications.envoy.kept.session.p.s"
	store := epochOwner(natslayout.StoreAccount)
	side := &rigStatic{name: "layout-admin-jetstream", account: natslayout.JetStreamAccount, grant: adminGrant}
	requester := &rigStatic{name: "fixture-alias-requester", account: natslayout.JetStreamAccount,
		grant: natsgrant.Permissions{Publish: []string{epochAPI + ".>"}, Subscribe: []string{"_INBOX.>"}}}
	everything := everythingIn(natslayout.ClientsAccount)
	added := []*rigStatic{store, side, requester, everything}
	cut := reviewed.CutWriters(string(natslayout.StepContainment))
	require.NotEmpty(t, cut, "reviewed holds no cut writer grant at the containment cut")
	writers := map[string]*rigStatic{}
	for occupant, grant := range cut {
		name := occupant.Kind + "-" + occupant.User
		writers[name] = &rigStatic{name: "fixture-cut-" + name, account: natslayout.JetStreamAccount, grant: grant}
		added = append(added, writers[name])
	}
	l, s := startContextRig(t, nil, false, added...)
	require.Equal(t, natslayout.JetStreamAccount, holderOf(t, l, bus.Stream))
	createEpoch(t, static(t, s.url, store.name, store.seed).Conn)
	notifications := createIn(t, static(t, s.url, side.name, side.seed).Conn, "ENVOY_NOTIFICATIONS", bus.StreamCarriedSubjects()...)
	aliases := []string{contextInfoRow.Local, contextResetRow.Local}
	for _, alias := range aliases {
		require.True(t, strings.HasPrefix(alias, epochAPI+"."), "the fixture row %s crosses under no envoyctx alias", alias)
	}

	for _, name := range slices.Sorted(maps.Keys(writers)) {
		t.Run(name, func(t *testing.T) {
			c := connectStatic(t, s.url, writers[name])
			for _, alias := range aliases {
				before := streamMsgs(t, notifications)
				requireRefusedPublish(t, c, alias, target, nil)
				require.Equal(t, before, streamMsgs(t, notifications), "the alias request %s stored its answer", alias)
			}
		})
	}
	t.Run("clients", func(t *testing.T) {
		c := static(t, s.url, everything.name, everything.seed)
		for _, alias := range aliases {
			before := streamMsgs(t, notifications)
			requireNoRespondersTo(t, c.Conn, alias, nil)
			require.Equal(t, before, streamMsgs(t, notifications), "CLIENTS' alias request %s stored its answer", alias)
		}
	})
	t.Run("twin", func(t *testing.T) {
		c := static(t, s.url, requester.name, requester.seed)
		for _, alias := range aliases {
			got := answered(t, c.Conn, alias, nil)
			require.Len(t, got, 1, "the request on the alias %s", alias)
			requireTheExportersAnswer(t, got[0])
		}
		before := streamMsgs(t, notifications)
		require.NoError(t, c.PublishRequest(contextInfoRow.Local, target, nil))
		require.NoError(t, c.Flush())
		testwait.Until(t, "the alias answer aimed at "+target+" to be stored", func() (uint64, bool) {
			n := streamMsgs(t, notifications)
			return n, n == before+1
		})
	})
}

// Catch-up's records land in the streams named for them, at the first hold: on its render with
// catch-up's storage calls as a fixture input, ENVOY_NOTIFICATIONS, which captures the visibility
// record and the witness beside the notification stream's own subjects, and ENVOY_CONTROL, which
// captures notifications.envoy.control.>, sit in their holders. catchup-store, under its reviewed
// grant in its account, publishes the visibility record and the witness and gets each PubAck from
// ENVOY_NOTIFICATIONS, whose count rises; from every other account with no JetStream a client
// allowed every subject draws the server's no-responders status on each, and the held operator's
// user of the stream's account its permissions violation, ENVOY_NOTIFICATIONS's count unchanged
// (records). No identity's publish of the control store's two catch-up records stores in
// ENVOY_CONTROL: the client of every account with no JetStream, catchup-store's own among them,
// draws no-responders on each, and the held operator's user its permissions violation, the count
// unchanged; the twin, the control store's own side, stores each there (control).
func TestCatchupsRecordsLandInTheStreamsNamedForThem(t *testing.T) {
	t.Parallel()
	step := natslayout.StepFirstHold
	in := catchupInputs(t, nil)
	l := declaredStep(t, step, in)
	sides, added := storeSides(t, l, bus.Stream, topology.ControlStream)
	writer := fixture(reviewed.IdentityCatchupStore, reviewedWriterAccount(t, string(step), reviewed.IdentityCatchupStore))
	added = append(added, writer)
	everything := map[string]*rigStatic{}
	for _, a := range l.Accounts {
		if a.JetStream == nil {
			everything[a.Name] = everythingIn(a.Name)
			added = append(added, everything[a.Name])
		}
	}
	r := startStepRig(t, step, &in, "held", added...)
	records := []string{"notifications.envoy.catchup.visibility", "notifications.envoy.catchup.witness"}
	controlRecords := []string{"notifications.envoy.control.catchup.visibility", "notifications.envoy.control.catchup.witness"}
	notifications := createIn(t, static(t, r.s.url, sides[bus.Stream].name, sides[bus.Stream].seed).Conn, "ENVOY_NOTIFICATIONS", append(bus.StreamCarriedSubjects(), records...)...)
	controlSide := static(t, r.s.url, sides[topology.ControlStream].name, sides[topology.ControlStream].seed)
	control := createIn(t, controlSide.Conn, "ENVOY_CONTROL", "notifications.envoy.control.>")
	writerAccounts := map[string]bool{}
	for _, f := range reviewed.Families() {
		if slices.Contains(records, f.Pattern) {
			for _, account := range f.WriterAccounts[string(step)] {
				writerAccounts[account] = true
			}
		}
	}
	require.Equal(t, map[string]bool{writer.account: true}, writerAccounts, "the family table's writer accounts of catch-up's records")

	t.Run("records", func(t *testing.T) {
		t.Run("catchup-store", func(t *testing.T) {
			c := connectStatic(t, r.s.url, writer)
			for _, record := range records {
				requireStored(t, c.Conn, notifications, record)
			}
		})
		for _, account := range slices.Sorted(maps.Keys(everything)) {
			if writerAccounts[account] {
				continue
			}
			t.Run(strings.ToLower(account), func(t *testing.T) {
				c := static(t, r.s.url, everything[account].name, everything[account].seed)
				for _, record := range records {
					requireNotStored(t, c.Conn, notifications, record)
				}
			})
		}
		t.Run("held-operator", func(t *testing.T) {
			c, err := operatorUserIn(t, r.s.url, sides[bus.Stream].account)
			require.NoError(t, err)
			for _, record := range records {
				before := streamMsgs(t, notifications)
				requireRefusedPublish(t, c, record, "", []byte("not a record"))
				require.Equal(t, before, streamMsgs(t, notifications), "a refused publish of %s was stored", record)
			}
		})
	})
	t.Run("control", func(t *testing.T) {
		for _, account := range slices.Sorted(maps.Keys(everything)) {
			t.Run(strings.ToLower(account), func(t *testing.T) {
				c := static(t, r.s.url, everything[account].name, everything[account].seed)
				for _, record := range controlRecords {
					requireNotStored(t, c.Conn, control, record)
				}
			})
		}
		t.Run("held-operator", func(t *testing.T) {
			c, err := operatorUserIn(t, r.s.url, sides[topology.ControlStream].account)
			require.NoError(t, err)
			for _, record := range controlRecords {
				before := streamMsgs(t, control)
				requireRefusedPublish(t, c, record, "", []byte("not a record"))
				require.Equal(t, before, streamMsgs(t, control), "a refused publish of %s was stored", record)
			}
		})
		t.Run("twin", func(t *testing.T) {
			for _, record := range controlRecords {
				requireStored(t, controlSide.Conn, control, record)
			}
		})
	})
}

// A fan-out client under fan-out's grant (natsgrant.Fanout) reads its liveness: on the first hold's
// render, with the liveness bucket in its holder, a client of FANOUT has its stored-message get of a
// liveness key answered once, with that key and no JetStream API error (fanout-grant); with FANOUT's
// $JS.API.INFO import dropped from the declaration, the server gives the JetStream-disabled account
// its own $JS.API.> import, and the same request draws JetStream's 10039 among its answers
// (without-info).
func TestTheFanoutGrantReadsItsLiveness(t *testing.T) {
	t.Parallel()
	buckets := []string{"KV_envoy_fanout_liveness"}
	reader := func(t *testing.T, mutate func(*natslayout.Layout)) *rigClient {
		t.Helper()
		h := newRigHub(t, natslayout.StepFirstHold)
		l := h.layout(t, nil)
		if mutate != nil {
			mutate(&l)
		}
		sides, added := storeSides(t, l, buckets...)
		fanout := &rigStatic{name: "fixture-fanout-current", account: natslayout.FanoutAccount, grant: natsgrant.Fanout()}
		s := startRigServer(t, "layout-first-hold", "", withStatic(t, h.text(t, l), append(added, fanout)...))
		for _, b := range buckets {
			side := static(t, s.url, sides[b].name, sides[b].seed)
			createIn(t, side.Conn, b, "$KV."+strings.TrimPrefix(b, "KV_")+".>")
			storeOn(t, side.Conn, "$KV.envoy_fanout_liveness.node", "live")
		}
		return connectStatic(t, s.url, fanout)
	}
	t.Run("fanout-grant", func(t *testing.T) {
		c := reader(t, nil)
		for _, b := range buckets {
			got := answered(t, c.Conn, "$JS.API.STREAM.MSG.GET."+b, []byte(`{"last_by_subj":"$KV.envoy_fanout_liveness.node"}`))
			require.Len(t, got, 1, "%s's stored-message get", b)
			require.Nil(t, apiErrorOf(got[0]), "%s's stored-message get: %s", b, got[0].Data)
			require.Contains(t, string(got[0].Data), `"subject":"$KV.envoy_fanout_liveness.node"`)
		}
	})
	t.Run("without-info", func(t *testing.T) {
		c := reader(t, func(l *natslayout.Layout) {
			a := layoutAccount(t, l, natslayout.FanoutAccount)
			before := len(a.ServiceImports)
			a.ServiceImports = slices.DeleteFunc(a.ServiceImports, func(i natslayout.ServiceImport) bool { return i.Subject == "$JS.API.INFO" })
			require.Less(t, len(a.ServiceImports), before, "FANOUT imports no $JS.API.INFO")
		})
		got := answered(t, c.Conn, "$JS.API.STREAM.MSG.GET."+buckets[0], []byte(`{"last_by_subj":"$KV.envoy_fanout_liveness.node"}`))
		require.True(t, slices.ContainsFunc(got, func(msg *natsgo.Msg) bool {
			apiErr := apiErrorOf(msg)
			return apiErr != nil && apiErr.ErrorCode == apiErrorCode(natsserver.JSNotEnabledForAccountErr)
		}), "no 10039 among %d answers", len(got))
	})
}
