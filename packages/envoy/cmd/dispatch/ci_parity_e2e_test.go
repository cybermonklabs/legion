//go:build e2e

package main

// The running-server proof of Dispatch's copy of intake's CI evidence revisions, on the real
// envoy-dispatch binary of this checkout, on a Postgres database of its own and a local NATS server
// whose users hold real per-connection grants.
//
// TestCIRevisionsRebindOnTheServer proves the reader of the revisions (internal/dispatch/delivery's
// CIRevisions): it resolves its durable's name at each bind, binds without creating, and keeps
// every revision pending on the stream across a change of the selected durable. The test selects
// the durable through a file the process reads at each bind
// (DISPATCH_TEST_CI_REVISIONS_DURABLE_FILE), the substituted lookup of production's fixed name, and
// shortens the reader's wait after a failed bind from a minute
// (DISPATCH_TEST_CI_REVISIONS_REBIND_AFTER). It publishes each revision as intake does: the
// contract's own text (cievidence.EncodeRevision) on the head's subject (cievidence.HeadSubject).

import (
	"context"
	"fmt"
	"maps"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
)

// declaredCIRevisions is intake's CI evidence revisions stream (cievidence.RevisionsStream) and
// Dispatch's durable on it (cievidence.DispatchDurable) as the topology table declares them, every
// setting the rows make the stream and each durable with: the stream every head's subject, interest
// retention, so a revision stays until each of its consumers acknowledges it, file storage,
// DiscardNew, no age limit, a two-minute duplicate window and a finite byte limit; the durable
// explicit acknowledgement on every head's subject, a two-minute acknowledgement wait and no
// redelivery limit; one replica, all the test's one server holds. It is a copy of that
// declaration, the values internal/dispatch/delivery's and natsgrant's declaredCIRevisions hold.
func declaredCIRevisions() (natsgo.StreamConfig, natsgo.ConsumerConfig) {
	return natsgo.StreamConfig{
		Name:       cievidence.RevisionsStream,
		Subjects:   []string{cievidence.RevisionsSubjects},
		Retention:  natsgo.InterestPolicy,
		Storage:    natsgo.FileStorage,
		Discard:    natsgo.DiscardNew,
		MaxAge:     0,
		Duplicates: 2 * time.Minute,
		MaxBytes:   64 << 20,
		Replicas:   1,
	}, natsgo.ConsumerConfig{
		Durable:       cievidence.DispatchDurable,
		AckPolicy:     natsgo.AckExplicitPolicy,
		DeliverPolicy: natsgo.DeliverAllPolicy,
		FilterSubject: cievidence.RevisionsSubjects,
		AckWait:       2 * time.Minute,
	}
}

// revisionsMachine is the machine id of the rows' grants: Dispatch's (natsgrant.Dispatch) names the
// listener beside envoy-dispatch by it, and the host user's (testnats.HostGrant) is that machine's.
const revisionsMachine = "box-a"

// revisionsRebindAfter is the reader's wait after a failed bind in the rows' processes, in place of
// the minute a deployment waits.
const revisionsRebindAfter = time.Second

// The reader's lines (ci_head_checks.go), by their message.
const (
	revisionsBoundLine   = "dispatch: CI revisions: the reader bound its durable"
	revisionsUnboundLine = "dispatch: CI revisions: the reader cannot bind its durable; it makes none, and binds again in a minute"
	revisionsLostLine    = "dispatch: CI revisions: the reader lost its pull on its durable, and binds again under the name it reads now"
	revisionsHourLine    = "ci_revisions_hour"
)

// ciHeadLockedRead matches the statement of the reader's locked read of a head's row
// (delivery.ApplyCIHeadRevision), as pg_stat_activity shows it to a LIKE.
const ciHeadLockedRead = "%from ci_heads where %for update%"

// TestCIRevisionsRebindOnTheServer runs the reader in the real envoy-dispatch process, as the
// Dispatch NATS user under natsgrant.Dispatch's grant, in two rows (rebindRow, absentRow). The rows
// run one after the other, each on a NATS server, a database and a process of its own, so the test
// holds one Dispatch process at a time.
func TestCIRevisionsRebindOnTheServer(t *testing.T) {
	t.Parallel()
	t.Run("rebind", rebindRow)
	t.Run("absent", absentRow)
}

// rebindRow: the durable dispatch-ci-revisions exists and the lookup names it; the process takes
// revision 1 of a head. The test holds the head's row lock, publishes revision 2, and waits until
// the durable has delivered it unacknowledged and the reader's write of it waits on the lock. It
// then makes a replacement, dispatch-ci-revisions~rebind, in the declared shape from revision 2's
// stream sequence on, publishes revision 3 while both durables exist, writes the replacement's name
// into the lookup, deletes dispatch-ci-revisions and lets the lock go. With no restart the copy ends
// at revision 3, its number, flags and evidence, and the replacement holds nothing pending and
// nothing awaiting acknowledgement, with the stream holding no revision any consumer still owes.
// The log shows the lost pull on the first durable and the bind of the replacement. Throughout the
// row a client of the host user, which every session on a host shares, subscribed to _INBOX.>,
// receives no revision: the reader pulls under natsgrant.DispatchCIRevisionsInbox, outside
// _INBOX.. Once the process stops, the reader's hour line counts four messages, revision 2 applied
// from the first durable and taken again from the replacement as not newer, and no failure.
func rebindRow(t *testing.T) {
	const replacement = cievidence.DispatchDurable + "~rebind"
	ctx := t.Context()
	rig := startRevisionsRig(t, replacement)
	rig.addDurable(t, cievidence.DispatchDurable, 0)
	watch := rig.watchInboxes(t)
	rig.startDispatch(t, cievidence.DispatchDurable, nil)
	rig.awaitReaderLines(t, revisionsBoundLine, cievidence.DispatchDurable, 1)

	head := revisionHead(1)
	key := delivery.CIHeadOf(head.Owner+"/"+head.Repo, head.SHA)
	first, second, third := rebindRevisions(head)
	rig.publish(t, first)
	rig.awaitHeadAt(t, head, 1)
	rig.awaitDurable(t, cievidence.DispatchDurable, "to hold revision 1 acknowledged", settled)

	holder, err := rig.database.Pool.Begin(ctx)
	if err != nil {
		t.Fatalf("begin the transaction that holds the head's row: %v", err)
	}
	t.Cleanup(func() { _ = holder.Rollback(context.Background()) })
	locked, err := holder.Exec(ctx, `select 1 from ci_heads where repo = $1 and head_sha = $2 for update`, key.Repo, key.HeadSHA)
	if err != nil || locked.RowsAffected() != 1 {
		t.Fatalf("lock the head's row: %v (%s), want the one row revision 1 made", err, locked)
	}
	secondSeq := rig.publish(t, second)
	testwait.Until(t, "revision 2 to be delivered from "+cievidence.DispatchDurable+" and unacknowledged, and the reader's write of it to wait on the head's row lock",
		func() (withOutput[string], bool) {
			rig.requireRunning(t)
			info := rig.durable(t, cievidence.DispatchDurable)
			waiting, err := storetest.CountLockWaits(ctx, rig.database, ciHeadLockedRead)
			if err != nil {
				t.Fatal(err)
			}
			return readWith(fmt.Sprintf("%s; %d sessions wait on the head's row", describeDurable(info), waiting), rig.process.Output),
				info.NumAckPending == 1 && info.NumPending == 0 && waiting >= 1
		})

	rig.addDurable(t, replacement, secondSeq)
	thirdSeq := rig.publish(t, third)
	rig.selectDurable(t, replacement)
	if err := rig.admin.DeleteConsumer(cievidence.RevisionsStream, cievidence.DispatchDurable); err != nil {
		t.Fatalf("delete %s: %v", cievidence.DispatchDurable, err)
	}
	if err := holder.Rollback(ctx); err != nil {
		t.Fatalf("let the head's row go: %v", err)
	}

	copied := rig.awaitHeadAt(t, head, 3)
	wantRevision(t, copied, rig.statuses(t, key), third)
	rig.awaitDurable(t, replacement, "to hold revisions 2 and 3 delivered and acknowledged", func(info *natsgo.ConsumerInfo) bool {
		return settled(info) && info.Delivered.Stream == thirdSeq && info.AckFloor.Stream == thirdSeq
	})
	testwait.Until(t, "the stream to hold no revision a consumer still owes (its messages)", func() (uint64, bool) {
		info, err := rig.admin.StreamInfo(cievidence.RevisionsStream)
		if err != nil {
			t.Fatalf("read the revisions stream: %v", err)
		}
		return info.State.Msgs, info.State.Msgs == 0
	})
	if lost := rig.readerLines(revisionsLostLine, cievidence.DispatchDurable); len(lost) == 0 {
		t.Errorf("the process logged no lost pull on %s once it was deleted", cievidence.DispatchDurable)
	}
	if bound := rig.readerLines(revisionsBoundLine, replacement); len(bound) != 1 {
		t.Errorf("the process logged %d binds of %s, want the one after the lookup named it: %v", len(bound), replacement, bound)
	}
	if seen := watch.seen(t); len(seen) > 0 {
		t.Errorf("the host user's subscription to _INBOX.> received %d revisions, pull answers of the reader that a session on the host could read: %v", len(seen), seen)
	}
	if refused := rig.refusedConsumerChanges(); len(refused) > 0 {
		t.Errorf("the NATS server refused %d consumer creates, updates or deletes on %s: the reader tried to change a consumer: %v", len(refused), cievidence.RevisionsStream, refused)
	}

	rig.process.Terminate(t)
	rig.process.WaitExit(t, "SIGTERM")
	hours := rig.process.logLines("msg=" + revisionsHourLine)
	if len(hours) != 1 {
		t.Fatalf("the stopped process logged %d lines %s, want the one of the part of the hour it ran: %v", len(hours), revisionsHourLine, hours)
	}
	counts := logAttributes(hours[0])
	for name, want := range map[string]string{"applied": "3", "not_newer": "1", "not_revisions": "0", "failed": "0"} {
		if counts[name] != want {
			t.Errorf("the reader's hour counts %s=%s, want %s: revisions 1, 2 and 3 each applied once, and revision 2 taken again from %s as not newer: %s",
				name, counts[name], want, replacement, hours[0])
		}
	}
}

// absentRow: the lookup names dispatch-ci-revisions, which does not exist. The process starts and
// its reader logs its refused bind at ERROR naming the durable, and binds again after each wait;
// after at least two waits the admin's consumer list holds no consumer of that name, and the NATS
// server refused the process no consumer create, update or delete on the stream, so the reader
// made none and tried to make none. The test then makes the durable as provisioning does and
// publishes a revision, which the same running process commits and acknowledges.
func absentRow(t *testing.T) {
	rig := startRevisionsRig(t)
	rig.startDispatch(t, cievidence.DispatchDurable, nil)
	refusals := rig.awaitReaderLines(t, revisionsUnboundLine, cievidence.DispatchDurable, 3)
	if refusals[0]["level"] != "ERROR" {
		t.Errorf("the reader's line of its absent durable is %v, want it at ERROR", refusals[0])
	}
	var names []string
	for name := range rig.admin.ConsumerNames(cievidence.RevisionsStream) {
		names = append(names, name)
	}
	if slices.Contains(names, cievidence.DispatchDurable) {
		t.Fatalf("after %d refused binds the stream holds the consumers %q: the reader made %s", len(refusals), names, cievidence.DispatchDurable)
	}
	if refused := rig.refusedConsumerChanges(); len(refused) > 0 {
		t.Fatalf("the NATS server refused %d consumer creates, updates or deletes on %s while the durable was absent: the reader tried to make one: %v", len(refused), cievidence.RevisionsStream, refused)
	}

	rig.addDurable(t, cievidence.DispatchDurable, 0)
	head := revisionHead(2)
	revision, _, _ := rebindRevisions(head)
	rig.publish(t, revision)
	rig.awaitHeadAt(t, head, 1)
	rig.awaitDurable(t, cievidence.DispatchDurable, "to hold the revision acknowledged", settled)
	rig.requireRunning(t)
	if refused := rig.refusedConsumerChanges(); len(refused) > 0 {
		t.Errorf("the NATS server refused %d consumer creates, updates or deletes on %s: the reader tried to change a consumer: %v", len(refused), cievidence.RevisionsStream, refused)
	}
}

// revisionsRig is one row's server: a NATS server of its own whose users hold real grants
// (dispatchGrant, testnats.HostGrant), its admin's JetStream context, which makes the stream and the
// durables, publishes and reads them, a Postgres database of its own, and, once started
// (startDispatch), the envoy-dispatch process and the file that names the durable its reader binds.
type revisionsRig struct {
	nats                   *testnats.Granted
	admin                  natsgo.JetStreamContext
	database               *store.Store
	dispatchSeed, hostSeed string
	lookup                 string
	process                *dispatchProcess
}

// startRevisionsRig starts the row's NATS server, with the Dispatch user under dispatchGrant of
// replacements and a host user under the host grant, and makes the declared stream with no durable
// on it, and opens the row's database.
func startRevisionsRig(t *testing.T, replacements ...string) *revisionsRig {
	t.Helper()
	dispatchSeed, dispatchPublic := testnats.User(t)
	hostSeed, hostPublic := testnats.User(t)
	server := testnats.StartGranted(t,
		testnats.GrantedUser{Public: dispatchPublic, Grant: dispatchGrant(replacements...)},
		testnats.GrantedUser{Public: hostPublic, Grant: testnats.HostGrant(t, revisionsMachine)},
	)
	conn := testnats.Connect(t, server.AdminURL)
	t.Cleanup(conn.Close)
	admin, err := conn.JetStream(testnats.MaxWait(t))
	if err != nil {
		t.Fatalf("open the admin's JetStream: %v", err)
	}
	stream, _ := declaredCIRevisions()
	if _, err := admin.AddStream(&stream); err != nil {
		t.Fatalf("make the revisions stream: %v", err)
	}
	return &revisionsRig{nats: server, admin: admin, database: storetest.Open(t), dispatchSeed: dispatchSeed, hostSeed: hostSeed}
}

// dispatchGrant is Dispatch's grant (natsgrant.Dispatch) as a user of the test server holds it, with
// the reader's three calls on each of replacements beside those on its own durable: the info its
// bind reads, the pull and the acknowledgements. The grant of the fixed consumer-name mode names
// dispatch-ci-revisions alone, and natsgrant.Dispatch grants no generation of the fresh mode, whose
// names a replacement would take, so the rebind row grants the one replacement it makes here.
func dispatchGrant(replacements ...string) testnats.Grant {
	permissions := natsgrant.Dispatch(revisionsMachine)
	publish := slices.Clone(permissions.Publish)
	for _, durable := range replacements {
		publish = append(publish,
			"$JS.API.CONSUMER.INFO."+cievidence.RevisionsStream+"."+durable,
			"$JS.API.CONSUMER.MSG.NEXT."+cievidence.RevisionsStream+"."+durable,
			"$JS.ACK."+cievidence.RevisionsStream+"."+durable+".>",
		)
	}
	return testnats.Grant{
		Publish:   testnats.GrantRules{Allow: publish, Deny: permissions.PublishDeny},
		Subscribe: testnats.GrantRules{Allow: permissions.Subscribe, Deny: permissions.SubscribeDeny},
	}
}

// startDispatch writes selected into the file the reader reads at each bind, and starts
// envoy-dispatch on the row's database and NATS server as the Dispatch user, with the test hooks,
// that file as its lookup, revisionsRebindAfter as its wait after a failed bind and settings beside
// them; it returns once the process serves. A failed row logs the process's output.
func (rig *revisionsRig) startDispatch(t *testing.T, selected string, settings map[string]string) {
	t.Helper()
	rig.lookup = writeFile(t, "ci-revisions-durable", selected+"\n")
	seed := writeFile(t, "dispatch-seed", rig.dispatchSeed+"\n")
	env := map[string]string{
		"NATS_NKEY_SEED_FILE":                     seed,
		"DISPATCH_TEST_HOOKS":                     "1",
		"DISPATCH_TEST_CI_REVISIONS_DURABLE_FILE": rig.lookup,
		"DISPATCH_TEST_CI_REVISIONS_REBIND_AFTER": revisionsRebindAfter.String(),
	}
	maps.Copy(env, settings)
	rig.process = startDispatchProcessWith(t, rig.database.Pool.Config().ConnString(), dispatchOptions{NATSURL: rig.nats.URL(), Env: env})
	process := rig.process
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("Dispatch's output:\n%s", process.Output.String())
		}
	})
	process.waitHealthy(t)
}

// selectDurable makes name the durable the reader's lookup gives, by a rename over the file, so no
// bind reads it half written.
func (rig *revisionsRig) selectDurable(t *testing.T, name string) {
	t.Helper()
	next := rig.lookup + ".next"
	if err := os.WriteFile(next, []byte(name+"\n"), 0o600); err != nil {
		t.Fatalf("write the durable's name %s: %v", name, err)
	}
	if err := os.Rename(next, rig.lookup); err != nil {
		t.Fatalf("select the durable %s: %v", name, err)
	}
}

// addDurable makes the durable name in the declared shape, as provisioning makes Dispatch's, from
// the stream sequence from on, or from the stream's start where from is 0.
func (rig *revisionsRig) addDurable(t *testing.T, name string, from uint64) {
	t.Helper()
	_, durable := declaredCIRevisions()
	durable.Durable = name
	if from > 0 {
		durable.DeliverPolicy = natsgo.DeliverByStartSequencePolicy
		durable.OptStartSeq = from
	}
	if _, err := rig.admin.AddConsumer(cievidence.RevisionsStream, &durable); err != nil {
		t.Fatalf("make the durable %s: %v", name, err)
	}
}

// publish publishes rev as intake does, its contract's text on its head's subject, and answers its
// stream sequence.
func (rig *revisionsRig) publish(t *testing.T, rev cievidence.Revision) uint64 {
	t.Helper()
	data, err := cievidence.EncodeRevision(rev)
	if err != nil {
		t.Fatalf("encode revision %d of %s: %v", rev.Seq, rev.Head(), err)
	}
	ack, err := rig.admin.Publish(cievidence.HeadSubject(rev.Head()), data)
	if err != nil {
		t.Fatalf("publish revision %d of %s: %v", rev.Seq, rev.Head(), err)
	}
	return ack.Sequence
}

// durable is the durable name as the server holds it.
func (rig *revisionsRig) durable(t *testing.T, name string) *natsgo.ConsumerInfo {
	t.Helper()
	info, err := rig.admin.ConsumerInfo(cievidence.RevisionsStream, name)
	if err != nil {
		t.Fatalf("read the durable %s: %v", name, err)
	}
	return info
}

// awaitDurable waits until the durable name holds what holds reports, which what says.
func (rig *revisionsRig) awaitDurable(t *testing.T, name, what string, holds func(*natsgo.ConsumerInfo) bool) {
	t.Helper()
	testwait.Until(t, "the durable "+name+" "+what, func() (withOutput[string], bool) {
		rig.requireRunning(t)
		info := rig.durable(t, name)
		return readWith(describeDurable(info), rig.process.Output), holds(info)
	})
}

// settled reports whether a durable holds nothing pending and nothing awaiting its acknowledgement.
func settled(info *natsgo.ConsumerInfo) bool { return info.NumPending == 0 && info.NumAckPending == 0 }

// describeDurable is what a wait on a durable reads of it.
func describeDurable(info *natsgo.ConsumerInfo) string {
	return fmt.Sprintf("%d pending, %d awaiting acknowledgement, delivered to stream sequence %d, acknowledged to %d",
		info.NumPending, info.NumAckPending, info.Delivered.Stream, info.AckFloor.Stream)
}

// copied is what the copy holds of head and of its check runs named go-checks.
func (rig *revisionsRig) copied(t *testing.T, head cievidence.Head) delivery.CopiedHead {
	t.Helper()
	key := delivery.CIHeadOf(head.Owner+"/"+head.Repo, head.SHA)
	copies, err := delivery.ReadCIHeadCopies(t.Context(), rig.database.Pool, []delivery.CIHead{key}, []string{revisionRunName})
	if err != nil {
		t.Fatalf("read the copy of %s: %v", head, err)
	}
	return copies[key]
}

// awaitHeadAt waits until the copy holds head at revision, failing at once where the process has
// exited, and answers what the copy holds of it.
func (rig *revisionsRig) awaitHeadAt(t *testing.T, head cievidence.Head, revision int64) delivery.CopiedHead {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("Postgres to hold revision %d of %s (what the copy holds)", revision, head), func() (withOutput[delivery.CopiedHead], bool) {
		rig.requireRunning(t)
		copied := rig.copied(t, head)
		return readWith(copied, rig.process.Output), copied.Held && copied.Revision == revision
	}).read
}

// statuses is each commit status the copy holds of key, by its context.
func (rig *revisionsRig) statuses(t *testing.T, key delivery.CIHead) map[string]delivery.CopiedStatus {
	t.Helper()
	rows, err := rig.database.Pool.Query(t.Context(), `
		select context, state, target_url, description, created_at, status_id, creator_login, coalesce(creator_id, 0), revision
		from ci_head_statuses where repo = $1 and head_sha = $2`, key.Repo, key.HeadSHA)
	if err != nil {
		t.Fatalf("read the statuses of %s@%s: %v", key.Repo, key.HeadSHA, err)
	}
	defer rows.Close()
	statuses := map[string]delivery.CopiedStatus{}
	for rows.Next() {
		var status delivery.CopiedStatus
		if err := rows.Scan(&status.Context, &status.State, &status.TargetURL, &status.Description, &status.CreatedAt,
			&status.StatusID, &status.CreatorLogin, &status.CreatorID, &status.Revision); err != nil {
			t.Fatalf("read the statuses of %s@%s: %v", key.Repo, key.HeadSHA, err)
		}
		statuses[status.Context] = status
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read the statuses of %s@%s: %v", key.Repo, key.HeadSHA, err)
	}
	return statuses
}

// requireRunning fails the test where the process has exited.
func (rig *revisionsRig) requireRunning(t *testing.T) {
	t.Helper()
	select {
	case <-rig.process.Exited:
		t.Fatalf("Dispatch exited (%s):\n%s", rig.process.Cmd.ProcessState, rig.process.Output.String())
	default:
	}
}

// readerLines is each line of the process's log whose message is msg and whose durable is durable,
// as its attributes (logAttributes).
func (rig *revisionsRig) readerLines(msg, durable string) []map[string]string {
	var matched []map[string]string
	for _, line := range rig.process.logLines(`msg="` + msg + `"`) {
		if attributes := logAttributes(line); attributes["durable"] == durable {
			matched = append(matched, attributes)
		}
	}
	return matched
}

// awaitReaderLines waits until the process has logged at least n lines readerLines matches, failing
// at once where it has exited, and answers them.
func (rig *revisionsRig) awaitReaderLines(t *testing.T, msg, durable string, n int) []map[string]string {
	t.Helper()
	return testwait.Until(t, fmt.Sprintf("Dispatch to log %d lines %q naming the durable %s", n, msg, durable), func() (withOutput[[]map[string]string], bool) {
		rig.requireRunning(t)
		lines := rig.readerLines(msg, durable)
		return readWith(lines, rig.process.Output), len(lines) >= n
	}).read
}

// refusedConsumerChanges is each create, update or delete of a consumer on the revisions stream the
// NATS server refused a client, as its log records the refusal: a reader that tried to make its
// durable is refused there, since no grant of the rows holds such a call.
func (rig *revisionsRig) refusedConsumerChanges() []string {
	var refused []string
	for line := range strings.Lines(rig.nats.Log()) {
		if !strings.Contains(line, "Publish Violation") {
			continue
		}
		for _, call := range []string{"CONSUMER.CREATE.", "CONSUMER.DURABLE.CREATE.", "CONSUMER.DELETE."} {
			if strings.Contains(line, `"$JS.API.`+call+cievidence.RevisionsStream) {
				refused = append(refused, strings.TrimSpace(line))
			}
		}
	}
	return refused
}

// inboxWatch is a client of the host user (testnats.HostGrant), the NATS user every session on a
// host shares, subscribed to _INBOX.>, which that grant lets any session subscribe: each revision it
// receives is a pull answer of the reader a session could read.
type inboxWatch struct {
	conn      *natsgo.Conn
	mu        sync.Mutex
	revisions []string
	marks     chan string
}

// inboxMark is the subject of the mark the watch publishes to itself (seen).
const inboxMark = natsgo.InboxPrefix + "ci-revisions-watch.mark"

// watchInboxes connects as the host user and subscribes to _INBOX.>, recording each message that
// the contract's revision type takes (cievidence.DecodeRevision) and handing on its own mark.
func (rig *revisionsRig) watchInboxes(t *testing.T) *inboxWatch {
	t.Helper()
	conn, err := testnats.AwaitConnectSeed(t, rig.nats.URL(), rig.hostSeed, natsgo.Name(t.Name()+"/host"))
	if err != nil {
		t.Fatalf("connect as the host user: %v", err)
	}
	t.Cleanup(conn.Close)
	watch := &inboxWatch{conn: conn, marks: make(chan string, 1)}
	if _, err := conn.Subscribe(natsgo.InboxPrefix+">", func(msg *natsgo.Msg) {
		if msg.Subject == inboxMark {
			watch.marks <- msg.Subject
			return
		}
		if rev, err := cievidence.DecodeRevision(msg.Subject, msg.Data); err == nil {
			watch.mu.Lock()
			defer watch.mu.Unlock()
			watch.revisions = append(watch.revisions, fmt.Sprintf("revision %d of %s", rev.Seq, rev.Head()))
		}
	}); err != nil {
		t.Fatalf("subscribe the host user to _INBOX.>: %v", err)
	}
	if err := conn.FlushWithContext(testnats.Context(t)); err != nil {
		t.Fatalf("flush the host user's subscription: %v", err)
	}
	return watch
}

// seen is each revision the watch has received, once it has handled every message the server sent
// it before its own mark: the server delivers to one subscription in order.
func (w *inboxWatch) seen(t *testing.T) []string {
	t.Helper()
	if err := w.conn.Publish(inboxMark, nil); err != nil {
		t.Fatalf("publish the watch's mark: %v", err)
	}
	testwait.Receive(t, "the host user's subscription to _INBOX.> to receive its own mark", w.marks)
	w.mu.Lock()
	defer w.mu.Unlock()
	return slices.Clone(w.revisions)
}

// revisionRunName is the name of each revision's one check run.
const revisionRunName = "go-checks"

// revisionHead is the head of acme/widgets whose commit is n, written as 40 hex digits.
func revisionHead(n int) cievidence.Head {
	return cievidence.Head{Owner: "acme", Repo: "widgets", SHA: fmt.Sprintf("%040x", n)}
}

// rebindRevisions is revisions 1, 2 and 3 of head, each carrying the head's whole record: its check
// run go-checks queued, then in progress beside a pending status of deploy/preview, then completed
// with success beside that context's success, the record settled.
func rebindRevisions(head cievidence.Head) (first, second, third cievidence.Revision) {
	start := time.Date(2026, time.December, 1, 9, 0, 0, 0, time.UTC)
	run := func(seq uint64, status cievidence.RunStatus) cievidence.CheckRun {
		return cievidence.CheckRun{
			ID: 4101, AppID: 15368, AppSlug: "github-actions", Name: revisionRunName, Status: status,
			URL: "https://github.com/acme/widgets/runs/4101", CheckSuiteID: 9100, WorkflowEvent: "pull_request", Seq: seq,
		}
	}
	status := func(id int64, state cievidence.StatusState, createdAt time.Time) cievidence.Status {
		return cievidence.Status{
			ID: id, Context: "deploy/preview", State: state, CreatedAt: createdAt,
			TargetURL: fmt.Sprintf("https://preview.example/%d", id), Description: "Preview " + string(state),
			CreatorLogin: "deploy-bot", CreatorID: 49699333,
		}
	}
	revision := func(seq uint64, settled bool, runs []cievidence.CheckRun, statuses ...cievidence.Status) cievidence.Revision {
		return cievidence.Revision{
			Seq: seq, LowestSeq: seq, Settled: settled, Complete: true,
			Record: cievidence.Record{Head: head, CheckRuns: runs, Statuses: statuses},
		}
	}
	inProgress := run(2, cievidence.RunInProgress)
	inProgress.StartedAt = start.Add(time.Minute)
	completed := run(3, cievidence.RunCompleted)
	completed.Conclusion = cievidence.ConclusionSuccess
	completed.StartedAt, completed.CompletedAt = start.Add(time.Minute), start.Add(5*time.Minute)
	completed.Output = cievidence.Output{Title: "go-checks passed", Summary: "412 tests, 0 failures"}
	return revision(1, false, []cievidence.CheckRun{run(1, cievidence.RunQueued)}),
		revision(2, false, []cievidence.CheckRun{inProgress}, status(7301, cievidence.StatePending, start.Add(time.Minute))),
		revision(3, true, []cievidence.CheckRun{completed}, status(7302, cievidence.StateSuccess, start.Add(6*time.Minute)))
}

// wantRevision fails the test for each fact of rev, a revision with one check run and one status,
// that the copy does not hold as rev's: the head's number and flags, each field of the check run
// and each field of the status, each row written by rev.
func wantRevision(t *testing.T, copied delivery.CopiedHead, statuses map[string]delivery.CopiedStatus, rev cievidence.Revision) {
	t.Helper()
	revision := int64(rev.Seq)
	if !copied.Held || copied.Revision != revision || copied.Settled != rev.Settled || copied.Complete != rev.Complete {
		t.Errorf("the copy holds the head at revision %d (held %t), settled %t, complete %t; want revision %d, settled %t, complete %t",
			copied.Revision, copied.Held, copied.Settled, copied.Complete, revision, rev.Settled, rev.Complete)
	}
	run, status := rev.Record.CheckRuns[0], rev.Record.Statuses[0]
	if len(copied.Checks) != 1 {
		t.Fatalf("the copy holds %d check runs named %s, want revision %d's one: %+v", len(copied.Checks), run.Name, revision, copied.Checks)
	}
	check := copied.Checks[0]
	for _, field := range append(copiedRunFields(check, run), copiedField{"revision", check.Revision, revision}) {
		if field.got != field.want {
			t.Errorf("the copy's check run %d holds %s %v, want revision %d's %v", run.ID, field.name, field.got, revision, field.want)
		}
	}
	got, ok := statuses[status.Context]
	if !ok || len(statuses) != 1 {
		t.Fatalf("the copy holds the statuses %+v, want revision %d's one of %s", statuses, revision, status.Context)
	}
	for _, field := range append(copiedStatusFields(got, status), copiedField{"revision", got.Revision, revision}) {
		if field.got != field.want {
			t.Errorf("the copy's status of %s holds %s %v, want revision %d's %v", status.Context, field.name, field.got, revision, field.want)
		}
	}
}

// copiedField is one field of a row of the copy, got, beside want, that field of the revision's
// check run or status the row copies, under the field's name.
type copiedField struct {
	name      string
	got, want any
}

// copiedRunFields is each field of check, a check run the copy holds, beside that field of run, the
// check run of a revision it copies, every field but the revision that wrote the row.
func copiedRunFields(check delivery.CopiedCheck, run cievidence.CheckRun) []copiedField {
	return []copiedField{
		{"app id", check.AppID, run.AppID},
		{"check-run id", check.CheckRunID, run.ID},
		{"app slug", check.AppSlug, run.AppSlug},
		{"check-suite id", check.CheckSuiteID, run.CheckSuiteID},
		{"workflow event", check.WorkflowEvent, run.WorkflowEvent},
		{"name", check.Name, run.Name},
		{"status", check.Status, string(run.Status)},
		{"conclusion", check.Conclusion, string(run.Conclusion)},
		{"started at", copiedAt(check.StartedAt), copiedAt(run.StartedAt)},
		{"completed at", copiedAt(check.CompletedAt), copiedAt(run.CompletedAt)},
		{"url", check.URL, run.URL},
		{"output title", check.OutputTitle, run.Output.Title},
		{"output summary", check.OutputSummary, run.Output.Summary},
		{"unresolved", check.Unresolved, run.Unresolved},
		{"seq", check.Seq, run.Seq},
	}
}

// copiedStatusFields is each field of got, a commit status the copy holds, beside that field of
// status, the status of a revision it copies, every field but the revision that wrote the row.
func copiedStatusFields(got delivery.CopiedStatus, status cievidence.Status) []copiedField {
	return []copiedField{
		{"state", got.State, string(status.State)},
		{"target url", got.TargetURL, status.TargetURL},
		{"description", got.Description, status.Description},
		{"created at", copiedAt(got.CreatedAt), copiedAt(status.CreatedAt)},
		{"status id", got.StatusID, status.ID},
		{"creator login", got.CreatorLogin, status.CreatorLogin},
		{"creator id", got.CreatorID, status.CreatorID},
	}
}

// copiedAt is moment as the field tables compare it: RFC 3339 with nanoseconds, in UTC.
func copiedAt(moment time.Time) string { return moment.UTC().Format(time.RFC3339Nano) }
