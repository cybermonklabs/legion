package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/nats-io/nats.go"
	"github.com/sjawhar/envoy/clock/clocktest"
	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/natsauth"
	"github.com/sjawhar/legion/daemon/internal/testnats"
	"github.com/sjawhar/legion/daemon/internal/testnkeys"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

const zetaReview = "review zeta/tools"

func installationMessage(t *testing.T, kind, action, account string, added []string, every bool) *nats.Msg {
	t.Helper()
	payload := map[string]string{"kind": kind, "action": action, "installation_id": "957387", "account": account}
	if len(added) != 0 {
		payload["added_repositories"] = strings.Join(added, ",")
	}
	if every {
		payload["repositories_truncated"] = "true"
	}
	body, err := json.Marshal(payload)
	if err != nil {
		t.Fatal(err)
	}
	subject := "notifications.github.unknown.unknown." + kind
	envelope := listenerwire.Envelope{
		EventID: "installation-event", Source: "github", SourceEventID: "delivery-" + kind + "-" + action,
		Topic: subject, DedupeKey: "github.installation." + action, IssuedAt: time.Now().UnixMilli(),
		PayloadSummary: kind + " " + action, Payload: string(body), TraceID: "installation-trace",
	}
	data, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return &nats.Msg{Subject: subject, Data: data}
}

func publishHandled(t *testing.T, conn *nats.Conn, msg *nats.Msg) {
	t.Helper()
	if err := conn.PublishMsg(msg); err != nil {
		t.Fatal(err)
	}
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	handled := make(chan struct{})
	if err := conn.Barrier(func() { close(handled) }); err != nil {
		t.Fatal(err)
	}
	testwait.Receive(t, "the installation event subscriber to finish", handled)
}

func absenceWaits(w *workflowRuntime) bool {
	w.repositories.mu.RLock()
	defer w.repositories.mu.RUnlock()
	return w.repositories.absenceWaits
}

func liveInstallationEvents(t *testing.T, w *workflowRuntime) func(kind, action, account string, added []string, every bool) {
	t.Helper()
	_, url := testnats.StartInProcess(t)
	conn := testnats.Connect(t, url)
	w.watchInstallations(conn)
	if err := conn.Flush(); err != nil {
		t.Fatal(err)
	}
	if !absenceWaits(w) {
		t.Fatal("the daemon subscribed to the installation events and does not wait for them")
	}
	return func(kind, action, account string, added []string, every bool) {
		t.Helper()
		publishHandled(t, conn, installationMessage(t, kind, action, account, added, every))
	}
}

func refuseInstallationEvents(w *workflowRuntime) { w.installationEventsRefused() }

func reconnectInstallationEvents(w *workflowRuntime) { w.installationEventsReconnected() }

func absentRuntime(t *testing.T, installs *installations) (*workflowRuntime, *clocktest.Fake, func(kind, action, account string, added []string, every bool)) {
	t.Helper()
	clock := clocktest.New(refresherEpoch)
	w := parkingRuntime(t, installs, clock)
	w.rereadWake = make(chan struct{}, 1)
	return w, clock, liveInstallationEvents(t, w)
}

func drained(ch chan struct{}) {
	select {
	case <-ch:
	default:
	}
}

func expectReads(t *testing.T, installs *installations, key string, want int, what string) {
	t.Helper()
	if got := installs.reads(key); got != want {
		t.Fatalf("%s: %d reads of %s, want %d", what, got, key, want)
	}
}

func TestAConfirmedAbsenceIsReadAgainOnlyOnceAnInstallationEventNamesIt(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setMissing(true, zetaReview)
	w, clock, event := absentRuntime(t, installs)
	read := readRepo(w, "zeta/tools")

	read(ctx)
	expectReads(t, installs, zetaReview, 1, "the first read")
	for range 12 {
		clock.Advance(10 * time.Minute)
		read(ctx)
	}
	expectReads(t, installs, zetaReview, 1, "the timers' reads over 2 h")
	if entry := w.repositories.entryOf("zeta/tools"); len(entry.missing()) == 0 {
		t.Fatalf("zeta/tools = %+v, want the stored answer that the review App is not installed", entry)
	}

	drained(w.rereadWake)
	event("installation_repositories", "added", "zeta", []string{"zeta/gizmos"}, false)
	event("installation_repositories", "removed", "zeta", nil, false)
	event("installation", "deleted", "zeta", nil, false)
	event("installation", "created", "acme", nil, false)
	if len(w.rereadWake) != 0 {
		t.Fatal("an event that names no confirmed-absent repository woke the reread lane")
	}
	clock.Advance(time.Minute)
	read(ctx)
	expectReads(t, installs, zetaReview, 1, "events that name another repository or account, or end an installation")

	installs.setMissing(false, zetaReview)
	drained(w.rereadWake)
	event("installation_repositories", "added", "zeta", []string{"Zeta/Tools"}, false)
	if len(w.rereadWake) != 1 {
		t.Fatal("the event that names zeta/tools did not wake the reread lane")
	}
	read(ctx)
	expectReads(t, installs, zetaReview, 1, "a read before the event's settle wait")
	clock.Advance(installationEventSettle)
	read(ctx)
	expectReads(t, installs, zetaReview, 2, "the read once the event settled")
	if entry := w.repositories.entryOf("zeta/tools"); !entry.served() || !recordsOn(w, "zeta/tools") {
		t.Fatalf("zeta/tools = %+v after the woken read, want it served and recorded on", entry)
	}
}

func TestAnInstallationEventWakesTheConfirmedAbsencesOfItsAccountOnce(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	for _, tc := range []struct {
		name         string
		kind, action string
		added        []string
		every        bool
	}{
		{name: "a truncated list names every repository", kind: "installation_repositories", action: "added", added: []string{"zeta/elsewhere"}, every: true},
		{name: "an installation created", kind: "installation", action: "created"},
		{name: "new permissions accepted", kind: "installation", action: "new_permissions_accepted"},
		{name: "a suspension lifted", kind: "installation", action: "unsuspend"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			keys := []string{"review zeta/tools", "review zeta/gizmos", "review acme/widgets"}
			installs := &installations{}
			installs.setMissing(true, keys...)
			w, clock, event := absentRuntime(t, installs)
			readAll := func() {
				for _, repo := range []string{"zeta/tools", "zeta/gizmos", "acme/widgets"} {
					readRepo(w, repo)(ctx)
				}
			}
			readAll()
			clock.Advance(time.Hour)
			event(tc.kind, tc.action, "zeta", tc.added, tc.every)
			clock.Advance(installationEventSettle)
			for range 3 {
				readAll()
			}
			for key, want := range map[string]int{"review zeta/tools": 2, "review zeta/gizmos": 2, "review acme/widgets": 1} {
				expectReads(t, installs, key, want, "three rounds of reads after one event for zeta")
			}
		})
	}
}

func TestAWokenReadThatStillFindsNoInstallationWaitsForTheNextEventOnTheLaddersPace(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setMissing(true, zetaReview)
	w, clock, event := absentRuntime(t, installs)
	read := readRepo(w, "zeta/tools")
	retry := w.reads().retry
	confirmed := clock.Now()
	read(ctx)

	event("installation_repositories", "added", "zeta", []string{"zeta/tools"}, false)
	clock.Set(confirmed.Add(retry.Initial - time.Second))
	read(ctx)
	expectReads(t, installs, zetaReview, 1, "a read before the ladder's first wait from the confirming read")
	clock.Set(confirmed.Add(retry.Initial))
	read(ctx)
	read(ctx)
	expectReads(t, installs, zetaReview, 2, "the woken read at the ladder's first wait")
	clock.Advance(time.Hour)
	read(ctx)
	expectReads(t, installs, zetaReview, 2, "a timer read an hour after a woken read that still found no installation")

	woken := clock.Now()
	event("installation", "created", "zeta", nil, false)
	clock.Set(woken.Add(installationEventSettle))
	read(ctx)
	expectReads(t, installs, zetaReview, 3, "the read woken by a second event an hour later")
	event("installation", "created", "zeta", nil, false)
	clock.Advance(4*retry.Initial - time.Second)
	read(ctx)
	expectReads(t, installs, zetaReview, 3, "a third event's read before the ladder's wait after two woken reads")
	clock.Advance(time.Second)
	read(ctx)
	expectReads(t, installs, zetaReview, 4, "the third event's read at the ladder's wait after two woken reads")
}

func TestNewWorkReadsAConfirmedAbsenceEachTime(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setMissing(true, zetaReview)
	w, _, _ := absentRuntime(t, installs)
	read := readRepo(w, "zeta/tools")
	read(ctx)
	read(forNewWork(ctx))
	read(forNewWork(ctx))
	read(ctx)
	expectReads(t, installs, zetaReview, 3, "the first read, two for new work and one of the timers")
	installs.setMissing(false, zetaReview)
	read(forNewWork(ctx))
	if entry := w.repositories.entryOf("zeta/tools"); !entry.served() {
		t.Fatalf("zeta/tools = %+v after a read for new work found the App installed, want it served", entry)
	}
}

func TestAWokenReadThatFailsStartsTheFailedReadLadder(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setMissing(true, zetaReview)
	w, clock, event := absentRuntime(t, installs)
	read := readRepo(w, "zeta/tools")
	read(ctx)
	event("installation_repositories", "added", "zeta", []string{"zeta/tools"}, false)
	installs.setMissing(false, zetaReview)
	installs.setFailing(errors.New("GitHub answered 502"), zetaReview)
	clock.Advance(w.reads().retry.Initial)
	read(ctx)
	rereads := w.reads().rereads
	for range rereads + 3 {
		read(ctx)
	}
	expectReads(t, installs, zetaReview, 2+rereads, "the first read, the woken read that failed, and the ladder's re-reads until it parks")
}

func TestARefusedInstallationSubscriptionReadsAConfirmedAbsenceAsBefore(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setMissing(true, zetaReview)
	w := parkingRuntime(t, installs, clocktest.New(refresherEpoch))
	logs := &syncBuffer{}
	w.log = slog.New(slog.NewTextHandler(logs, nil))
	seed, public := testnkeys.User(t)
	_, url := testnats.StartNkeyAuthorizedUsersInProcess(t, testnats.NkeyUser{
		Public:      public,
		Permissions: `{ subscribe: { deny: ["notifications.github.*.*.installation_repositories"] } }`,
	})
	conn, err := natsauth.Connect([]string{url}, seed, t.Name(), nats.Timeout(5*time.Second), natsauth.LogEvents(w.log), w.installationEventOption())
	if err != nil {
		t.Fatalf("connect: %v", err)
	}
	t.Cleanup(conn.Close)
	read := readRepo(w, "zeta/tools")
	read(ctx)
	w.watchInstallations(conn)
	testwait.Eventually(t, "NATS refusing the installation events and the daemon ending its wait", func() bool {
		return !absenceWaits(w) && strings.Contains(logs.String(), "installation events unavailable")
	})
	for range 3 {
		read(ctx)
	}
	expectReads(t, installs, zetaReview, 4, "each read once NATS refused the events, as on main")
}

func TestTheNATSOptionEndsTheWaitOnARefusalAndWakesEachAbsenceOnAReconnect(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	installs := &installations{}
	installs.setMissing(true, zetaReview, "review acme/widgets")
	w, clock, _ := absentRuntime(t, installs)
	read, other := readRepo(w, "zeta/tools"), readRepo(w, "acme/widgets")
	read(ctx)
	other(ctx)
	var prior []string
	options := nats.Options{
		AsyncErrorCB:  func(*nats.Conn, *nats.Subscription, error) { prior = append(prior, "error") },
		ReconnectedCB: func(*nats.Conn) { prior = append(prior, "reconnected") },
	}
	if err := w.installationEventOption()(&options); err != nil {
		t.Fatal(err)
	}

	options.AsyncErrorCB(nil, nil, fmt.Errorf("%w: %s", nats.ErrPermissionViolation, `permissions violation for subscription to "notifications.github.repository_cache"`))
	options.AsyncErrorCB(nil, nil, nats.ErrSlowConsumer)
	if !absenceWaits(w) {
		t.Fatal("a refusal of another subject or a slow consumer ended the wait for installation events")
	}
	drained(w.rereadWake)
	options.ReconnectedCB(nil)
	if len(w.rereadWake) != 1 {
		t.Fatal("a reconnect did not wake the reread lane")
	}
	clock.Advance(w.reads().retry.Initial)
	for range 3 {
		read(ctx)
		other(ctx)
	}
	expectReads(t, installs, zetaReview, 2, "reads of zeta/tools after a reconnect")
	expectReads(t, installs, "review acme/widgets", 2, "reads of acme/widgets after a reconnect")

	options.AsyncErrorCB(nil, nil, fmt.Errorf("%w: %s", nats.ErrPermissionViolation, `Permissions Violation for Subscription to "notifications.github.*.*.installation"`))
	if absenceWaits(w) {
		t.Fatal("a refusal of the installation events left the daemon waiting for them")
	}
	read(ctx)
	read(ctx)
	expectReads(t, installs, zetaReview, 4, "reads once the events were refused, as on main")
	options.ReconnectedCB(nil)
	if absenceWaits(w) {
		t.Fatal("a reconnect after a refusal made the daemon wait for the events again")
	}
	if want := []string{"error", "error", "reconnected", "error", "reconnected"}; !slices.Equal(prior, want) {
		t.Fatalf("the callbacks the option wraps ran %q, want %q", prior, want)
	}
}

func TestADaemonStartReadsAConfirmedAbsenceOnceAndArmsNoTimerForIt(t *testing.T) {
	t.Parallel()
	installs := &installations{}
	installs.setMissing(true, zetaReview)
	before, clock, _ := absentRuntime(t, installs)
	readRepo(before, "zeta/tools")(context.Background())
	clock.Advance(13 * time.Hour)
	readRepo(before, "zeta/tools")(context.Background())
	expectReads(t, installs, zetaReview, 1, "the reads before the restart")

	refresher := newRefresherFake()
	w, _, _, _ := repositoryRigWith(t, installs, refresher.install, func(w *workflowRuntime) { liveInstallationEvents(t, w) })
	expectReads(t, installs, zetaReview, 2, "the restarted daemon's start")
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed %v while zeta/tools waits for an installation event, want nothing", armed)
	}
	refresher.run(t, 2*time.Hour)
	expectReads(t, installs, zetaReview, 2, "two hours of the restarted daemon's timers")
	if entry := w.repositories.entryOf("zeta/tools"); len(entry.missing()) == 0 {
		t.Fatalf("zeta/tools = %+v, want the stored answer that the review App is not installed", entry)
	}
}

func TestARepositoryThatFailsWhileAnotherWaitsForAnInstallationIsReReadAtTheLanesCap(t *testing.T) {
	t.Parallel()
	refresher := newRefresherFake()
	installs := &installations{}
	installs.setMissing(true, zetaReview)
	var event func(kind, action, account string, added []string, every bool)
	w, _, installs, _ := repositoryRigWith(t, installs, refresher.install, func(w *workflowRuntime) { event = liveInstallationEvents(t, w) })
	rigHandlers(w)
	if armed := refresher.settle(t); len(armed) != 0 {
		t.Fatalf("the refresher armed %v while zeta/tools waits for an installation event, want nothing", armed)
	}
	installs.setFailing(errors.New("GitHub answered 502"), "implement acme/widgets")
	readRepo(w, "acme/widgets")(t.Context())
	if got, want := refresher.tick(t), w.reads().retry.Max; got != want {
		t.Fatalf("acme/widgets's first re-read came %s after its failure, want the reread lane's cap %s, the pace main keeps while zeta/tools's answer stands", got, want)
	}
	installs.setFailing(nil, "implement acme/widgets")
	installs.setMissing(false, zetaReview)
	event("installation_repositories", "added", "zeta", []string{"zeta/tools"}, false)
	refresher.run(t, w.reads().retry.Max+time.Minute)
	for _, repo := range []string{"acme/widgets", "zeta/tools"} {
		if entry := w.repositories.entryOf(repo); !entry.served() {
			t.Fatalf("%s = %+v one reread lane cap after the event, want it served", repo, entry)
		}
	}
}
