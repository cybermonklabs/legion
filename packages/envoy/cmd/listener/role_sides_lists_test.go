//go:build testhooks

package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	natsgo "github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/internal/bus"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/id"
	"github.com/sjawhar/envoy/internal/logtest"
	"github.com/sjawhar/envoy/internal/roles"
	"github.com/sjawhar/envoy/internal/rolestore"
	"github.com/sjawhar/envoy/internal/rolestore/rolestoretest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/envoy/listenerwire/native"
)

func (r *sidesRig) serve(t *testing.T, small, rest roles.Group) {
	t.Helper()
	before := r.deps.sides.now()
	rolestoretest.Serve(t, r.admin, small, rest)
	testwait.Eventually(t, "the listener to follow the new records of both groups", func() bool {
		now := r.deps.sides.now()
		return now.small.group.Number > before.small.group.Number && now.rest.group.Number > before.rest.group.Number &&
			now.small.group.Side == small.Side && now.rest.group.Side == rest.Side
	})
}

// serveAtOnce has the service read the records again too, which it does by itself within ten seconds.
func (r *sidesRig) serveAtOnce(t *testing.T, small, rest roles.Group) {
	t.Helper()
	r.serve(t, small, rest)
	r.stop()
	r.startService(t)
	r.deps.lists.forget()
}

func TestASessionsRolesAreListedWhileAHubWithoutARoleServiceGivesNoAnswer(t *testing.T) {
	t.Parallel()
	_, url := testnats.StartConfig(t, "", []string{"-js"}, true)
	rig := &sidesRig{privateRig: newPrivateRigWith(t, privateRigOptions{url: url}), serviceLogs: &logtest.Buffer{}}
	rig.admin = testnats.Connect(t, url)
	rig.followSides(t)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	rig.takes(t, token, sidesHolder, sidesRole)
	rig.loseKeys()
	if rig.deps.sides.of(sidesRole).listener() {
		t.Fatal("UNKNOWN: the listener still serves the role, so it has an answer of the hub that counts")
	}
	for _, path := range []string{"/v1/sessions?ids=" + sidesHolder, "/v1/registry/" + sidesHolder} {
		answer := rig.call(t, http.MethodGet, token, path, "")
		requireStatus(t, answer, http.StatusOK, path)
		if !strings.Contains(answer.Body.String(), sidesRole) {
			t.Errorf("%s answers %s, want the session with its role %s", path, answer.Body, sidesRole)
		}
	}
}

func (r *sidesRig) listedRoles(t *testing.T, token, session string) []string {
	t.Helper()
	var answer *httptest.ResponseRecorder
	testwait.Until(t, "the list of the sessions", func() (string, bool) {
		answer = r.call(t, http.MethodGet, token, "/v1/sessions?ids="+session, "")
		return answer.Body.String() + "\n" + r.serviceLogs.String(), answer.Code != http.StatusServiceUnavailable
	})
	row := listed(t, answer)[session]
	return slices.Sorted(slices.Values(row.Roles))
}

func TestTheListOfASessionsRolesHoldsTheRolesOfBothSides(t *testing.T) {
	t.Parallel()
	both := []string{sidesRole, sidesSmall}
	small, rest := onListener(sidesSmall), onService()
	rig := newSidesRig(t, small, rest)
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	for _, role := range both {
		requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": role}), http.StatusOK, "the claim of "+role)
	}
	require := func(when string, want ...string) {
		t.Helper()
		if got := rig.listedRoles(t, token, sidesHolder); !slices.Equal(got, want) {
			t.Errorf("%s the list names %v, want %v\n%s", when, got, want, rig.serviceLogs)
		}
		rig.deps.lists.forget()
		calls := rig.watchCalls(t)
		if got := rig.heartbeat(t, token, sidesHolder, "epoch-1"); !slices.Equal(got, want) {
			t.Errorf("%s the heartbeat names %v, want %v", when, got, want)
		}
		rig.heardNothing(t, when+" the heartbeat", calls)
	}
	require("with one group on each side", both...)

	rig.serveAtOnce(t, small, movingFrom(roles.GroupService))
	require("while a group leaves the service", both...)

	rig.serveAtOnce(t, movingFrom(roles.GroupListener, sidesSmall), onService())
	require("while a group leaves the listener", both...)

	rig.serveAtOnce(t, small, rest)
	for _, change := range []struct{ small, rest roles.Group }{
		{small, movingFrom(roles.GroupService)},
		{movingFrom(roles.GroupListener, sidesSmall), rest},
	} {
		rig.serveAtOnce(t, small, rest)
		inner, listing, moved := *rig.readKeys.Load(), atomic.Bool{}, atomic.Bool{}
		changing := readKey(func(ctx context.Context, key string) (rolestore.GroupRead, error) {
			if listing.Load() && moved.CompareAndSwap(false, true) {
				rolestoretest.Serve(t, rig.admin, change.small, change.rest)
			}
			return inner(ctx, key)
		})
		rig.readKeys.Store(&changing)
		listing.Store(true)
		between := rig.call(t, http.MethodGet, token, "/v1/sessions?ids="+sidesHolder, "")
		listing.Store(false)
		if !moved.Load() {
			t.Fatal("UNKNOWN: the list read no record again, so nothing changed between its halves")
		}
		if between.Code != http.StatusOK {
			requireTryAgain(t, between, "a list whose group changes its record between the two halves", listenerwire.CodeBusUnanswered, "the role service", "changed their side")
		} else if got := slices.Sorted(slices.Values(listed(t, between)[sidesHolder].Roles)); !slices.Equal(got, both) {
			t.Errorf("where a group changes its record between the two halves the list names %v, want %v", got, both)
		}
		rig.serveAtOnce(t, change.small, change.rest)
		require("once both sides go by the new record", both...)
	}

	other := "INFRA.fresh"
	rig.serveAtOnce(t, small, rest)
	keep := func(want ...string) {
		t.Helper()
		if got := rig.listedRoles(t, token, sidesHolder); !slices.Equal(got, want) {
			t.Fatalf("the list to keep names %v, want %v", got, want)
		}
	}
	keep(both...)
	requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": other}), http.StatusOK, "the claim of "+other)
	require("right after a claim that was passed on", other, sidesRole, sidesSmall)
	keep(other, sidesRole, sidesSmall)
	requireStatus(t, rig.claimRole(t, token, "/v1/interests/unsubscribe", map[string]any{
		"session_id": sidesHolder, "topics": []string{"notifications.role." + other}, "client_instance_id": "epoch-1",
	}), http.StatusOK, "the release of "+other)
	require("right after a release that was passed on", both...)

	keep(both...)
	requireStatus(t, rig.release(t, token, sidesHolder, "epoch-1", sidesSmall), http.StatusOK, "the release of "+sidesSmall)
	require("right after a release on the listener's own side", sidesRole)
	keep(sidesRole)
	rig.takes(t, token, sidesHolder, sidesSmall)
	require("right after a claim on the listener's own side", both...)
}

func TestARunningSessionWithoutAnEntryIsListedWithItsRolesOfBothSides(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onService())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	both := []string{sidesRole, sidesSmall}
	for _, role := range both {
		rig.takes(t, token, sidesHolder, role)
	}
	startSessionStandIn(t, rig.url, sidesHolder, answerDone)
	deleteSessionEntry(t, rig.privateRig, sidesHolder)
	row := listed(t, rig.call(t, http.MethodGet, token, "/v1/sessions?include=unresponsive&ids="+sidesHolder, ""))[sidesHolder]
	if !row.FromRecord {
		t.Fatalf("UNKNOWN: the list answers %+v, want the session by its record", row)
	}
	if got := slices.Sorted(slices.Values(row.Roles)); !slices.Equal(got, both) {
		t.Errorf("the list names %v, want the roles of both sides", got)
	}
}

func TestTheListOfRolesAsksTheServiceNothingWhileTheListenerServesEveryRole(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	both := []string{sidesRole, sidesSmall}
	for _, role := range both {
		rig.takes(t, token, sidesHolder, role)
	}
	calls := rig.watchCalls(t)
	if got := rig.listedRoles(t, token, sidesHolder); !slices.Equal(got, both) {
		t.Errorf("the list names %v, want %v", got, both)
	}
	rig.heardNothing(t, "the list", calls)
	rig.stopService(t)
	if got := rig.listedRoles(t, token, sidesHolder); !slices.Equal(got, both) {
		t.Errorf("with no service running the list names %v, want %v", got, both)
	}
}

func TestAListOfRolesNeverShortensWhereTheServiceDoesNotAnswer(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onService())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole}), http.StatusOK, "the claim")
	list := func() *httptest.ResponseRecorder {
		rig.deps.lists.forget()
		return rig.call(t, http.MethodGet, token, "/v1/sessions?ids="+sidesHolder, "")
	}

	leases, err := rig.harness.client.JS().KeyValue(bus.RoleLeasesBucket)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := leases.Get(sidesRole)
	if err != nil {
		t.Fatal(err)
	}
	write := func(role string, value []byte, over uint64) uint64 {
		t.Helper()
		revision, err := leases.Update(role, value, over)
		if err != nil {
			t.Fatalf("write the lease of %s: %v", role, err)
		}
		return revision
	}
	awaitAnswer := func(want string) {
		t.Helper()
		testwait.Until(t, "the service to answer "+want+" for the list", func() (string, bool) {
			page, err := rig.deps.sides.service.holders(testwait.Context(t), "")
			return fmt.Sprintf("%s %v\n%s", page.Result, err, rig.serviceLogs), page.Result == want
		})
	}
	ofALaterRelease := []byte(`{"v":99}`)
	for i := range native.RoleHoldersMaxUnreadable {
		write(fmt.Sprintf("INFRA.unread%d", i), ofALaterRelease, 0)
	}
	unread := write(sidesRole, ofALaterRelease, lease.Revision())
	awaitAnswer(native.RoleHoldersResultUnavailable)
	requireTryAgain(t, list(), "a list that the service cannot give", listenerwire.CodeBusUnanswered, "the role service", "it cannot list the held roles now")
	write(sidesRole, lease.Value(), unread)
	awaitAnswer(native.RoleHoldersResultPage)
	rig.deps.lists.forget()
	if got := rig.listedRoles(t, token, sidesHolder); !slices.Equal(got, []string{sidesRole}) {
		t.Errorf("once the service lists the roles again the list names %v, want %s", got, sidesRole)
	}

	rig.stopService(t)
	requireTryAgain(t, list(), "a list whose half at the service is not read", listenerwire.CodeBusUnanswered, "the role service", "did not say who holds its roles")
	rig.serve(t, onListener(sidesSmall), onListener())
	if got := rig.listedRoles(t, token, sidesHolder); len(got) != 0 {
		t.Errorf("with both groups on the listener the list names %v, want the listener's own claims alone, and those are none", got)
	}
}

func TestAListShowsNoRoleOfAProjectThatItsReaderMayNotSee(t *testing.T) {
	t.Parallel()
	const private = "PRIV.reviewer"
	rig := newSidesRig(t, onListener(sidesSmall), onService())
	owner := rig.registerAs(t, sidesHolder, sidesPerson, native.TokenMemberFull, "INFRA", "PRIV")
	reader := rig.register(t, sidesOther, "epoch-1", "INFRA")
	for _, role := range []string{sidesRole, private} {
		requireStatus(t, rig.claimRole(t, owner, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": role}), http.StatusOK, "the claim of "+role)
	}
	rig.makePrivate(t, "PRIV")
	if got := rig.listedRoles(t, owner, sidesHolder); !slices.Equal(got, []string{sidesRole, private}) {
		t.Errorf("the owner reads %v, want both roles", got)
	}
	for _, path := range []string{"/v1/sessions", "/v1/sessions?ids=" + sidesHolder} {
		answer := rig.call(t, http.MethodGet, reader, path, "")
		if got := listed(t, answer)[sidesHolder].Roles; !slices.Equal(got, []string{sidesRole}) || strings.Contains(answer.Body.String(), private) {
			t.Errorf("%s tells a reader with no right to PRIV %s, want %s as the one role of %s", path, answer.Body, sidesRole, sidesHolder)
		}
	}
	for _, act := range []struct{ name, method, path, body string }{
		{"a lookup", http.MethodGet, "/v1/roles/" + private, ""},
		{"a claim", http.MethodPost, "/v1/roles/set", fmt.Sprintf(`{"session_id":%q,"role":%q}`, sidesOther, private)},
	} {
		if answer := rig.call(t, act.method, reader, act.path, act.body); answer.Code != http.StatusForbidden || strings.Contains(answer.Body.String(), "no holder") {
			t.Errorf("%s of a role of a private project answered %d %s, want it refused and nothing said about a holder", act.name, answer.Code, answer.Body)
		}
	}
}

func TestARefusalNamesTheRolesOfTheSameNameOnWhicheverSideTheyAreHeld(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onListener())
	holder := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	refused := func(held string) {
		t.Helper()
		requireBareRoleRefusal(t, rig.daemonSends(t, "reviewer", map[string]any{"keep": false}), held)
	}
	const named = "; a role of this name is held as notifications.role." + sidesRole
	refused("")
	rig.takes(t, holder, sidesHolder, sidesRole)
	refused(named)
	rig.serveAtOnce(t, onListener(sidesSmall), onService())
	refused("")
	rig.takes(t, holder, sidesHolder, sidesRole)
	refused(named)
}

func TestAClaimWhoseAnswerIsLostEndsTheKeptListOfRoles(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onService())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	both := slices.Sorted(slices.Values([]string{sidesRole, sidesSmall}))
	requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesSmall}), http.StatusOK, "the claim of a role of the listener")
	if before := rig.listedRoles(t, token, sidesHolder); !slices.Equal(before, []string{sidesSmall}) {
		t.Fatalf("before the claim the list names %v, want %s", before, sidesSmall)
	}
	service := rig.deps.sides.service
	hears := service.conn
	loses := func() {
		t.Helper()
		deaf := &atomic.Bool{}
		conn, err := natsgo.Connect(rig.url, natsgo.SetCustomDialer(deafDialer{deaf}), natsgo.NoReconnect())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(conn.Close)
		calls := rig.watchCalls(t)
		service.conn = func() *natsgo.Conn { return conn }
		rig.atCall(2, func() { deaf.Store(true) })
		answered := make(chan *httptest.ResponseRecorder, 1)
		go func() {
			answered <- rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": sidesRole})
		}()
		for _, call := range []string{"the read before the claim", "the claim"} {
			testwait.Receive(t, call, calls)
		}
		rig.harness.sessionClock.Advance(listenerSendRequestBudget)
		requireLostClaim(t, testwait.Receive(t, "the claim to end with its caller's time", answered), "a claim whose answer is lost")
		service.conn = hears
		for _, key := range roleKeys {
			rig.looksAgain(t, key)
		}
		testwait.Eventually(t, "the service to grant the claim whose answer is lost", func() bool { return rig.lease(t, sidesRole).Holder != nil })
	}
	loses()
	if after := rig.listedRoles(t, token, sidesHolder); !slices.Equal(after, both) {
		t.Errorf("after the claim that the service granted the list names %v, want %v", after, both)
	}
	if got := rig.stampedRoles(t, token, sidesHolder, "before-the-second"); !slices.Equal(got, both) {
		t.Errorf("by the list that was read the stamp names %v, want %v", got, both)
	}
	loses()
	if got := rig.stampedRoles(t, token, sidesHolder, "after-the-second"); !slices.Equal(got, []string{sidesSmall}) {
		t.Errorf("after a claim with no clear answer the stamp names %v, want the listener's own role alone", got)
	}
}

func (r *sidesRig) stampedRoles(t *testing.T, token, session, key string) []string {
	t.Helper()
	answered := make(chan *httptest.ResponseRecorder, 1)
	go func() { answered <- r.publish(t, token, session, sidesSmall, key) }()
	answer := testwait.Receive(t, "the send to a role of the listener to be answered", answered)
	requireStatus(t, answer, http.StatusOK, "a send to a role of the listener")
	var sent contracts.Envelope
	if err := json.Unmarshal(answer.Body.Bytes(), &sent); err != nil {
		t.Fatal(err)
	}
	if sent.Sender == nil || sent.Sender.SessionID != session {
		t.Fatalf("the message is stamped with %+v, want its sender %s", sent.Sender, session)
	}
	return sent.Sender.Roles
}

func TestTheStampOfASenderNamesItsRolesOfBothSidesAndWaitsForNoList(t *testing.T) {
	t.Parallel()
	rig := newSidesRig(t, onListener(sidesSmall), onService())
	token := rig.register(t, sidesHolder, "epoch-1", "INFRA")
	both := slices.Sorted(slices.Values([]string{sidesRole, sidesSmall}))
	for _, role := range both {
		requireStatus(t, rig.claimRole(t, token, "/v1/roles/set", map[string]any{"session_id": sidesHolder, "role": role}), http.StatusOK, "the claim of "+role)
	}
	deaf := &atomic.Bool{}
	conn, err := natsgo.Connect(rig.url, natsgo.SetCustomDialer(deafDialer{deaf}), natsgo.NoReconnect())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(conn.Close)
	deaf.Store(true)
	service := rig.deps.sides.service
	hears := service.conn
	service.conn = func() *natsgo.Conn { return conn }
	later := func() {
		rig.harness.sessionClock.Advance(roleListServes)
		for _, key := range roleKeys {
			rig.looksAgain(t, key)
		}
	}
	rig.deps.lists = newRoleLists(rig.deps.registry, rig.deps.sides)
	asked := rig.watchCalls(t)
	if got := rig.stampedRoles(t, token, sidesHolder, "no-list-yet"); !slices.Equal(got, []string{sidesSmall}) {
		t.Errorf("right after a start the stamp names %v, want the listener's own role alone", got)
	}
	testwait.Receive(t, "the read of the list beside that send", asked)
	if got := rig.stampedRoles(t, token, sidesHolder, "no-list-yet-again"); !slices.Equal(got, []string{sidesSmall}) {
		t.Errorf("while the service gives no list the stamp names %v, want the listener's own role alone", got)
	}
	rig.heardNothing(t, "the second send within ten seconds", asked)
	service.conn = hears
	later()
	testwait.Eventually(t, "the read beside a send to bring the list", func() bool {
		return slices.Equal(rig.stampedRoles(t, token, sidesHolder, id.New()), both)
	})
	requireStatus(t, rig.release(t, token, sidesHolder, "epoch-1", sidesRole), http.StatusOK, "the release of the service's role")
	if got := rig.stampedRoles(t, token, sidesHolder, "just-released"); !slices.Equal(got, []string{sidesSmall}) {
		t.Errorf("right after the release the stamp names %v, want the listener's own role alone", got)
	}
	rig.takes(t, token, sidesHolder, sidesRole)
	if got := rig.stampedRoles(t, token, sidesHolder, "just-claimed"); !slices.Equal(got, both) {
		t.Errorf("right after the claim the stamp names %v, want %v", got, both)
	}
	rig.deps.lists.forget()
	service.conn = func() *natsgo.Conn { return conn }
	later()
	if got := rig.stampedRoles(t, token, sidesHolder, "an-old-list"); !slices.Equal(got, both) {
		t.Errorf("by the last list that was read the stamp names %v, want %v", got, both)
	}
}

func TestARoleWhoseLeaseTheServiceCannotReadStaysInTheListOfItsLastHolder(t *testing.T) {
	t.Parallel()
	rig := onlyService(t)
	holder, other := rig.register(t, sidesHolder, "epoch-1", "INFRA"), rig.register(t, sidesOther, "epoch-1", "INFRA")
	rig.takes(t, holder, sidesHolder, sidesRole)
	rig.takes(t, other, sidesOther, sidesFree)
	lists := func(when string) {
		t.Helper()
		rig.deps.lists.forget()
		for session, want := range map[string]string{sidesHolder: sidesRole, sidesOther: sidesFree} {
			if got := rig.listedRoles(t, holder, session); !slices.Equal(got, []string{want}) {
				t.Errorf("%s the list of %s names %v, want %s alone", when, session, got, want)
			}
		}
	}
	lists("while the service reads each lease")

	leases, err := rig.harness.client.JS().KeyValue(bus.RoleLeasesBucket)
	if err != nil {
		t.Fatal(err)
	}
	lease, err := leases.Get(sidesRole)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := leases.Update(sidesRole, []byte(`{"v":99}`), lease.Revision()); err != nil {
		t.Fatalf("write a lease of a later release: %v", err)
	}
	testwait.Until(t, "the service to name the role whose lease it cannot read", func() (string, bool) {
		page, err := rig.deps.sides.service.holders(testwait.Context(t), "")
		return fmt.Sprintf("%+v %v\n%s", page, err, rig.serviceLogs), slices.Equal(page.Unreadable, []native.RoleName{{Project: "INFRA", Role: "reviewer"}})
	})
	lists("once it cannot read the lease of " + sidesRole)
	lists("at the next read after that")
}
