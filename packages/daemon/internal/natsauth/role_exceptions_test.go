package natsauth_test

import (
	"log/slog"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testnatscallout"

	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

// heldAccount, heldPerson and heldProject are the held daemon of these tests: the account a
// daemon/-/- entry lists, the person its exchange entry acts for, and its one project, which
// Dispatch answers that person sees as a full member.
const (
	heldAccount = "system:serviceaccount:legion-priv:legion-daemon"
	heldPerson  = "ada@example.com"
	heldProject = "PRIV"
)

// publicLane and privateLane are the role-exception lanes natsauth.SubscribeRoleExceptions takes
// for heldProject, in the public form and in the private one; publicReport and privateReport are a
// report's subject on each, for one role, as the listener publishes it.
const (
	publicLane    = "notifications.envoy.exceptions.notifications.role.>"
	privateLane   = "private.PRIV.notifications.envoy.exceptions.notifications.role.>"
	publicReport  = "notifications.envoy.exceptions.notifications.role.example"
	privateReport = "private.PRIV.notifications.envoy.exceptions.notifications.role.example"
)

// laneRefused is the message natsauth.LogEvents logs, at warn, for a refused subscribe of a private
// role-exception lane.
const laneRefused = "NATS refused the daemon the private role-exception lane: the grant of this auth service does not carry it, and the daemon subscribes it again at each reconnect"

// laneSubjects is the subject of each of subscriptions, in order.
func laneSubjects(subscriptions []*nats.Subscription) []string {
	subjects := make([]string, 0, len(subscriptions))
	for _, sub := range subscriptions {
		subjects = append(subjects, sub.Subject)
	}
	return subjects
}

// unsubscribeWhenDone ends each of subscriptions when t ends.
func unsubscribeWhenDone(t *testing.T, subscriptions []*nats.Subscription) {
	t.Helper()
	t.Cleanup(func() {
		for _, sub := range subscriptions {
			_ = sub.Unsubscribe()
		}
	})
}

// connectStaticDaemon is natsauth.Connect, with the options the daemon's workflow gives it
// (LogEvents into logs and ReconnectForever) and connectTimeout, then options, as the static user
// whose seed is seed, to hub; it is closed when t ends.
func connectStaticDaemon(t *testing.T, hub *testnatscallout.Hub, seed string, logs *lockedBuffer, options ...nats.Option) *nats.Conn {
	t.Helper()
	conn, err := natsauth.Connect([]string{hub.URL()}, seed, t.Name(),
		append([]nats.Option{nats.Timeout(connectTimeout), natsauth.LogEvents(slog.New(slog.NewTextHandler(logs, nil))), natsauth.ReconnectForever()}, options...)...)
	if err != nil {
		t.Fatalf("connect as the hub's static user: %v", err)
	}
	t.Cleanup(conn.Close)
	return conn
}

// A connection that presents the daemon's service token hears the role exceptions in both forms
// (natsauth.SubscribeRoleExceptions): under the auth service's held answer for a daemon/-/- entry
// whose exchange entry lists PRIV for a person Dispatch answers sees it as a full member
// (natsgrant.WithinProjects), which subscribes the public lane and PRIV's private lane, a report
// the admin publishes in each form reaches handle with its data. The subscriptions are the public
// lane, then PRIV's private one, and neither the daemon's log nor the server's names a refusal.
func TestATokenConnectionHearsTheRoleExceptionsInBothForms(t *testing.T) {
	t.Parallel()
	hub := testnatscallout.Start(t, "daemon/-/-="+heldAccount, readServiceToken,
		testnatscallout.WithExchange(map[string]testnatscallout.ExchangeEntry{heldAccount: {Person: heldPerson, Projects: []string{heldProject}}}),
		testnatscallout.WithDispatch(testnatscallout.Dispatch{Seen: map[string][]string{heldProject: {heldPerson}}, MemberKinds: map[string]string{heldPerson: "full"}}))
	admin := hub.Admin(t)
	logs := &lockedBuffer{}
	conn := connectService(t, hub, tokenFile(t, testnkeys.ServiceToken(heldAccount, time.Now().Add(time.Hour))), logs)
	if user := authorizedAs(t, hub, conn); user != "daemon/"+heldAccount {
		t.Fatalf("the hub authorized the held daemon's connection as %q, want daemon/%s\nthe auth service's log:\n%s", user, heldAccount, hub.ServiceLog())
	}

	heard := make(chan string, 2)
	subscriptions, err := natsauth.SubscribeRoleExceptions(conn, heldProject, true, func(data []byte) {
		select {
		case heard <- string(data):
		default:
		}
	})
	if err != nil {
		t.Fatalf("subscribe to the role exceptions: %v", err)
	}
	unsubscribeWhenDone(t, subscriptions)
	if got, want := laneSubjects(subscriptions), []string{publicLane, privateLane}; !slices.Equal(got, want) {
		t.Fatalf("SubscribeRoleExceptions on a token connection subscribed %q, want %q", got, want)
	}
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the role exceptions' subscriptions: %v", err)
	}
	sent := map[string]string{publicReport: "the public form's report", privateReport: "the private form's report"}
	for subject, data := range sent {
		if err := admin.Publish(subject, []byte(data)); err != nil {
			t.Fatalf("publish a role exception on %s as the admin: %v", subject, err)
		}
	}
	if err := admin.Flush(); err != nil {
		t.Fatalf("flush the role exceptions: %v", err)
	}
	var got []string
	testwait.Eventually(t, "handle hearing the role exception in each form, or a refusal of its subscriptions", func() bool {
		select {
		case data := <-heard:
			got = append(got, data)
			return len(got) == len(sent)
		default:
			return permissionRefusals(logs, hub) != ""
		}
	})
	slices.Sort(got)
	want := []string{sent[privateReport], sent[publicReport]}
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("handle heard %q, want %q\n%s", got, want, permissionRefusals(logs, hub))
	}
	if refusals := permissionRefusals(logs, hub); refusals != "" {
		t.Fatalf("the held daemon's connection was refused a permission:\n%s", refusals)
	}
}

// A seed's connection subscribes no private role-exception lane, since a hub's static users carry
// no private project. As a static user holding natsgrant.Daemon(), the seed's grant an older hub
// renders, whose subscriptions the hub's grant of one project (natsgrant.DaemonOfProject) keeps,
// the connection natsauth.SubscribeRoleExceptions subscribes with serviceToken false holds the
// public lane alone: the server's subscription list for it (/connz?subs=1) is that lane, with no
// private. entry, and the server refused nothing: once a flush has passed the subscribe, the
// connection has no last error, and neither the daemon's log nor the server's names a refusal. The
// hub's daemon/-/- entry (daemonServices) decides no client here.
//
// Negative control, run when this was written: SubscribeRoleExceptions subscribing the private lane
// on a seed's connection too; the server refuses that subscribe, and the test fails at the refusal.
func TestASeedConnectionSubscribesNoPrivateExceptionLane(t *testing.T) {
	t.Parallel()
	seed, public := testnkeys.User(t)
	hub := testnatscallout.Start(t, daemonServices, readServiceToken, testnatscallout.WithStaticUser(public, natsgrant.Daemon()))
	logs := &lockedBuffer{}
	conn := connectStaticDaemon(t, hub, seed, logs)

	subscriptions, err := natsauth.SubscribeRoleExceptions(conn, heldProject, false, func([]byte) {})
	if err != nil {
		t.Fatalf("subscribe to the role exceptions: %v", err)
	}
	unsubscribeWhenDone(t, subscriptions)
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the role exceptions' subscriptions: %v", err)
	}
	if err := conn.LastError(); err != nil {
		t.Fatalf("the server refused the seed's connection: %v\n%s", err, permissionRefusals(logs, hub))
	}
	cid, err := conn.GetClientID()
	if err != nil {
		t.Fatalf("the connection's client id: %v", err)
	}
	listed := hubConnections(t, hub, "subs=1&cid="+strconv.FormatUint(cid, 10))
	if len(listed) != 1 || listed[0].CID != cid {
		t.Fatalf("the hub lists %d open connections for client id %d, want the connection's one", len(listed), cid)
	}
	if got := listed[0].Subscriptions; !slices.Equal(got, []string{publicLane}) {
		t.Fatalf("the server holds the seed's connection subscribed to %q, want %q alone and no private. entry", got, publicLane)
	}
	if refusals := permissionRefusals(logs, hub); refusals != "" {
		t.Fatalf("the seed's connection was refused a permission:\n%s", refusals)
	}
}

// Under the answer of an auth service earlier than the private subjects, natsgrant.Daemon() whole,
// the server refuses the private role-exception lane a token connection subscribes, and
// natsauth.LogEvents logs that refusal at warn, in words of its own, once for each connect, where
// it logs every other refusal at error. The connection is that earlier answer as the held intake's
// test connects it in its "earlier token grant" row: a static user holding natsgrant.Daemon(), with
// the token path's inbox prefix (natsgrant.InboxPrefix), subscribing the role exceptions as a token
// connection does; the hub's daemon/-/- entry (daemonServices) decides no client here. At the
// connect one warn line names the lane, the server's log names its refusal once, and no line of the
// daemon's log is an error. After the server stops and starts again the connection reconnects and
// sends the subscribe again, which the server refuses again, and one more warn line names the lane,
// still with no error.
//
// Negative control, run when this was written: LogEvents logging that refusal at error, as it logs
// every other; the test fails at the first connect, naming the error line.
func TestARefusedPrivateExceptionLaneIsLoggedAtWarnOnceForEachConnect(t *testing.T) {
	t.Parallel()
	seed, public := testnkeys.User(t)
	hub := testnatscallout.Start(t, daemonServices, readServiceToken, testnatscallout.WithStaticUser(public, natsgrant.Daemon()))
	logs := &lockedBuffer{}
	conn := connectStaticDaemon(t, hub, seed, logs,
		nats.CustomInboxPrefix(natsgrant.InboxPrefix(daemonAccount)), nats.ReconnectWait(100*time.Millisecond))

	subscriptions, err := natsauth.SubscribeRoleExceptions(conn, heldProject, true, func([]byte) {})
	if err != nil {
		t.Fatalf("subscribe to the role exceptions: %v", err)
	}
	unsubscribeWhenDone(t, subscriptions)
	if err := conn.Flush(); err != nil {
		t.Fatalf("flush the role exceptions' subscriptions: %v", err)
	}

	// requireRefusedAtWarn waits for the daemon's log to name the private lane connects times, and
	// fails t unless each of those lines is laneRefused at warn, the server's log names a refusal
	// of the lane connects times, and no line of the daemon's log is an error.
	requireRefusedAtWarn := func(connects int) {
		t.Helper()
		named := func() []string { return linesNaming(logs.String(), "subject="+privateLane) }
		testwait.Eventually(t, "the daemon's log naming the refused private lane "+strconv.Itoa(connects)+" times", func() bool {
			return len(named()) >= connects
		})
		lines := named()
		warned := linesNaming(strings.Join(lines, "\n"), `level=WARN msg="`+laneRefused+`"`)
		if len(lines) != connects || len(warned) != connects {
			t.Fatalf("after %d connects the daemon's log names the private lane in %d lines, %d of them its warn; want %d, each the warn:\n%s",
				connects, len(lines), len(warned), connects, strings.Join(lines, "\n"))
		}
		if refused := linesNaming(hub.ServerLog(), "Subscription Violation", privateLane); len(refused) != connects {
			t.Fatalf("after %d connects the server's log names %d refusals of the private lane, want %d:\n%s",
				connects, len(refused), connects, strings.Join(refused, "\n"))
		}
		if errors := linesNaming(logs.String(), "level=ERROR"); len(errors) != 0 {
			t.Fatalf("after %d connects the daemon's log holds an error:\n%s", connects, strings.Join(errors, "\n"))
		}
	}
	requireRefusedAtWarn(1)

	hub.StopServer(t)
	hub.StartServer(t)
	requireRefusedAtWarn(2)
}
