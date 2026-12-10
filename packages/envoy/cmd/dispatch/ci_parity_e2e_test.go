//go:build e2e

package main

// The running-server proofs of Dispatch's copy of intake's CI evidence revisions, each on the real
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
//
// TestCIParityOnTheServer proves the results read's comparison of its CI answer from GitHub with
// that copy (internal/dispatch/api's results_ci_parity.go), beside the base commit's build, which
// has no copy, on recorded revisions and GitHub's answers for the same heads. The revisions are the
// messages intake published, each a subject and a payload whose bytes the test publishes unchanged,
// whichever text of the contract they hold. It shortens the CI head backfill's period from five
// minutes (DISPATCH_TEST_CI_HEAD_BACKFILL_INTERVAL).

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/cmdtest"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/githubapp/githubapptest"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/githubtest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
	"github.com/sjawhar/envoy/natsgrant"
	"github.com/sjawhar/envoy/testcheckout"
)

// declaredCIRevisions is intake's CI evidence revisions stream (cievidence.RevisionsStream) and
// Dispatch's durable on it (cievidence.DispatchDurable) as the topology table declares them, every
// setting the rows make the stream and each durable with: the stream every head's subject, interest
// retention, so a revision stays until each of its consumers acknowledges it, file storage,
// DiscardNew, no age limit, a two-minute duplicate window and a finite byte limit; the durable
// explicit acknowledgement on every head's subject, a two-minute acknowledgement wait and no
// redelivery limit; one replica, all the test's one server holds. It is the interim copy of that
// declaration, the values internal/dispatch/delivery's and natsgrant's declaredCIRevisions hold, not
// a second source: the table's one source, topology.Declared() of github.com/sjawhar/envoy/topology,
// is not on this change's base, and the second of INFRA-7399 and INFRA-8492 to merge replaces this
// copy with topology.Declared() and removes these values.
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
// dispatch-ci-revisions alone, and this base has no grant of the fresh mode's generations, whose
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
	at := func(moment time.Time) string { return moment.UTC().Format(time.RFC3339Nano) }
	for _, field := range []struct {
		name      string
		got, want any
	}{
		{"app id", check.AppID, run.AppID},
		{"check-run id", check.CheckRunID, run.ID},
		{"app slug", check.AppSlug, run.AppSlug},
		{"check-suite id", check.CheckSuiteID, run.CheckSuiteID},
		{"workflow event", check.WorkflowEvent, run.WorkflowEvent},
		{"name", check.Name, run.Name},
		{"status", check.Status, string(run.Status)},
		{"conclusion", check.Conclusion, string(run.Conclusion)},
		{"started at", at(check.StartedAt), at(run.StartedAt)},
		{"completed at", at(check.CompletedAt), at(run.CompletedAt)},
		{"url", check.URL, run.URL},
		{"output title", check.OutputTitle, run.Output.Title},
		{"output summary", check.OutputSummary, run.Output.Summary},
		{"unresolved", check.Unresolved, run.Unresolved},
		{"seq", check.Seq, run.Seq},
		{"revision", check.Revision, revision},
	} {
		if field.got != field.want {
			t.Errorf("the copy's check run %d holds %s %v, want revision %d's %v", run.ID, field.name, field.got, revision, field.want)
		}
	}
	got, ok := statuses[status.Context]
	if !ok || len(statuses) != 1 {
		t.Fatalf("the copy holds the statuses %+v, want revision %d's one of %s", statuses, revision, status.Context)
	}
	for _, field := range []struct {
		name      string
		got, want any
	}{
		{"state", got.State, string(status.State)},
		{"target url", got.TargetURL, status.TargetURL},
		{"description", got.Description, status.Description},
		{"created at", at(got.CreatedAt), at(status.CreatedAt)},
		{"status id", got.StatusID, status.ID},
		{"creator login", got.CreatorLogin, status.CreatorLogin},
		{"creator id", got.CreatorID, status.CreatorID},
		{"revision", got.Revision, revision},
	} {
		if field.got != field.want {
			t.Errorf("the copy's status of %s holds %s %v, want revision %d's %v", status.Context, field.name, field.got, revision, field.want)
		}
	}
}

// ciParityBaseBinEnv names a build of the base commit's envoy-dispatch for TestCIParityOnTheServer,
// in the form of served_addresses_e2e_test.go's e2eBaseBinEnv. Unset, the test builds the merge base
// of HEAD with origin's main itself (ciParityBaseBuild), so a run repeated against one base names the
// build it made once.
const ciParityBaseBinEnv = "CI_PARITY_E2E_BASE_BIN"

// The fixture TestCIParityOnTheServer reads, from this package's directory, recorded as the spec's
// "Fixtures" section says: intake's revisions, each line one message as the recorder beside the
// file (internal/dispatch/delivery/testdata/ci-revisions-recorder) pulled it from a durable on the
// stream, the JSON object {"subject":…,"data":…} whose data is the standard base64 of the exact
// payload, and GitHub's check runs (<sha>.json) and statuses (<sha>-statuses.json) of each head
// they carry, read when the revisions were recorded. A payload can hold any byte, a newline among
// them, since a revision's text can be compressed, so the file keeps no payload as a line of its
// own.
const (
	ciParityRevisionsFile = "../../internal/dispatch/delivery/testdata/ci-revisions.jsonl"
	ciParityGitHubDir     = "../../internal/dispatch/api/testdata/ci-parity"
)

// ciParityBackfillInterval is the CI head backfill's period in this checkout's process
// (DISPATCH_TEST_CI_HEAD_BACKFILL_INTERVAL), in place of a deployment's five minutes: a pass then
// falls due at each tick of the registry prune it runs beside, a minute apart
// (processes.PruneInterval).
const ciParityBackfillInterval = time.Second

// ciParityStill is the settings both servers run with so that no loop of either moves a pull
// request head's row, whose times each answer names as the moment its head was learned at
// (compared_with's learned_at), between the seed and the last read: the delivery reconcile's pull
// request head pass and the CI reconcile each write the rows they read, and each process would
// otherwise run them at a moment of its own. The delivery reconcile runs its first pass as the
// process starts, which the test waits for before it seeds (awaitStill); its next tick comes at a
// random moment of the day after, and one inside the lease period of the first pass, most of a
// day, runs nothing. The CI reconcile's first tick comes a day after the start.
var ciParityStill = map[string]string{
	"DISPATCH_TEST_RECONCILE_AT_START":          "1",
	"DISPATCH_TEST_DELIVERY_RECONCILE_INTERVAL": (24 * time.Hour).String(),
	"DISPATCH_TEST_CI_RECONCILE_INTERVAL":       (24 * time.Hour).String(),
}

// awaitStill waits until process's delivery reconcile has run the first pass ciParityStill runs as
// the process starts, after which neither reconcile moves a head the test seeds.
func awaitStill(t *testing.T, process *dispatchProcess) {
	t.Helper()
	process.awaitLog(t, `msg="dispatch duty: leased pass ran"`, "lease=delivery-reconcile")
}

// ciParityProject is the project of the issues the test seeds on each server.
const ciParityProject = "CIP"

// ciParitySession is the agent session the dispatch command reads as (DISPATCH_SESSION_ID).
const ciParitySession = "0195d1a0-c1a0-7000-8000-00000000e2e0"

// ciParityMismatchLine is the message of the line the comparison logs for each difference that is
// new or changed (internal/dispatch/api's ciParityMismatchLine).
const ciParityMismatchLine = "ci_parity_mismatch"

// TestCIParityOnTheServer runs the results read's comparison of its CI answer from GitHub with
// Dispatch's copy of intake's CI evidence in the real envoy-dispatch of this checkout, on a
// database of its own and the rig's NATS server as the Dispatch user under natsgrant.Dispatch's
// grant, beside the base commit's envoy-dispatch on a database of its own and no NATS. Both read
// one fake GitHub that answers each head of the fixture as GitHub answered it (ciParityGitHub). The
// test plays intake: it publishes each of the fixture's messages on the stream, its payload
// unchanged on its subject, but holds back those of the head it seeds as merged 30 days ago
// (ciParityMergedHead) until the backfill asks for that head. It seeds the same issues on both
// servers, one for each head, and reads each with `dispatch results --json`, which must answer
// alike on both, three times: with that head absent from the copy, which counts head_absent and
// every other comparison match; once the backfill has brought it, when every comparison counts
// match; and once the fake has moved one run's conclusion to another that proves nothing
// (plantCIParityRun), which counts one mismatch, logs one line ci_parity_mismatch and records one
// row, each with both values. Last, the copy's statuses of each head are the fixture's, the newest
// of each context.
func TestCIParityOnTheServer(t *testing.T) {
	t.Parallel()
	heads := loadCIParityHeads(t)
	merged := ciParityMergedHead(t, heads)
	planted := plantCIParityRun(t, heads, merged)
	for index, head := range heads {
		t.Logf("head %d: %s, %d revisions, %d check runs of %d names, %d statuses", index, head.head, len(head.revisions), len(head.runs), len(head.names), len(head.statuses))
	}
	t.Logf("seeded merged 30 days ago: head %d; the planted run: %d (%q) at head %d, its check %s, %s moved to %s",
		merged, planted.runID, planted.name, planted.head, planted.block, planted.from, planted.to)
	base := ciParityBaseBuild(t)

	// Two Dispatch processes at once: this checkout's and the base commit's.
	dispatchSlots.reserve(t, 2)
	rig := startRevisionsRig(t)
	rig.addDurable(t, cievidence.DispatchDurable, 0)
	ciStore := rig.makeCIStore(t)
	github := newCIParityGitHub(heads)
	_, pemText := githubapptest.Key(t)
	app := map[string]string{
		"DISPATCH_APP_CLIENT_ID":   "Iv1.ciparitye2e",
		"DISPATCH_APP_PEM_B64":     pemText,
		"DISPATCH_GITHUB_API_BASE": githubtest.Server(t, githubtest.Spec{Handle: github.handler(t)}),
	}
	maps.Copy(app, ciParityStill)
	settings := maps.Clone(app)
	settings["DISPATCH_TEST_CI_HEAD_BACKFILL_INTERVAL"] = ciParityBackfillInterval.String()
	rig.startDispatch(t, cievidence.DispatchDurable, settings)
	baseDatabase := storetest.Open(t)
	baseProcess := startDispatchProcessWith(t, baseDatabase.Pool.Config().ConnString(), dispatchOptions{Binary: base, Env: app})
	t.Cleanup(func() {
		if t.Failed() {
			t.Logf("the base commit's output:\n%s", baseProcess.Output.String())
		}
	})
	baseProcess.waitHealthy(t)
	awaitStill(t, rig.process)
	awaitStill(t, baseProcess)

	seededAt := time.Now().UTC().Truncate(time.Second)
	mergedAt := seededAt.Add(-30 * 24 * time.Hour)
	servers := ciParityServers{branch: rig.process, base: baseProcess,
		issues: seedCIParity(t, rig.process, rig.database, heads, merged, seededAt, mergedAt)}
	if issues := seedCIParity(t, baseProcess, baseDatabase, heads, merged, seededAt, mergedAt); !slices.Equal(issues, servers.issues) {
		t.Fatalf("the base commit's server keyed the issues %v, this checkout's %v: want one seed on both", issues, servers.issues)
	}
	var checks int64
	for _, head := range heads {
		checks += int64(len(head.names))
	}
	mergedChecks := int64(len(heads[merged].names))

	for index, head := range heads {
		if index != merged {
			for _, recorded := range head.revisions {
				rig.publishRecorded(t, recorded)
			}
		}
	}
	for index, head := range heads {
		if index != merged {
			rig.awaitHeadAt(t, head.head, head.newest())
		}
	}
	rig.awaitDurable(t, cievidence.DispatchDurable, "to hold every published revision acknowledged", settled)
	wantCounted(t, "the first read, the head merged 30 days ago absent from the copy",
		servers.readAlike(t, "the first read"), map[string]int64{"match": checks - mergedChecks, "head_absent": mergedChecks})

	rig.answerAsk(t, ciStore, heads[merged])
	rig.awaitHeadAt(t, heads[merged].head, heads[merged].newest())
	rig.awaitDurable(t, cievidence.DispatchDurable, "to hold the answer to the backfill's read request acknowledged", settled)
	wantCounted(t, "the second read, after the backfill brought the head merged 30 days ago",
		servers.readAlike(t, "the second read"), map[string]int64{"match": checks})

	rowsBefore := ciParityRows(t, rig.database)
	linesBefore := len(rig.process.logLines("msg=" + ciParityMismatchLine))
	head := heads[planted.head].head
	github.conclude(t, head.SHA, planted.runID, planted.to)
	wantCounted(t, fmt.Sprintf("the third read, run %d (%s) of %s concluded %s in GitHub and %s in the copy", planted.runID, planted.name, head, planted.to, planted.from),
		servers.readAlike(t, "the third read"), map[string]int64{"match": checks - 1, "mismatch": 1})
	want := ciParityRow{
		issue: servers.issues[planted.head], check: planted.block, repo: strings.ToLower(head.Owner + "/" + head.Repo), head: head.SHA,
		field: "ci.case", copyValue: planted.from, githubValue: planted.to,
	}
	newRows := func() []ciParityRow {
		return slices.DeleteFunc(ciParityRows(t, rig.database), func(row ciParityRow) bool { return slices.Contains(rowsBefore, row) })
	}
	testwait.Until(t, "the record of the planted difference: its row of ci_parity_mismatches and its line "+ciParityMismatchLine,
		func() (withOutput[string], bool) {
			rows, lines := newRows(), rig.process.logLines("msg=" + ciParityMismatchLine)[linesBefore:]
			return readWith(fmt.Sprintf("new rows %+v, new lines %q", rows, lines), rig.process.Output), len(rows) > 0 && len(lines) > 0
		})
	// The record commits its rows in one transaction and logs a line for each after the commit, so
	// once one line is logged every row of the record is there to read.
	if rows := newRows(); len(rows) != 1 || rows[0] != want {
		t.Errorf("the planted difference recorded the rows %+v, want the one %+v", rows, want)
	}
	lines := rig.process.logLines("msg=" + ciParityMismatchLine)[linesBefore:]
	if len(lines) != 1 {
		t.Errorf("the planted difference logged %d lines %s, want one: %q", len(lines), ciParityMismatchLine, lines)
	} else {
		line := logAttributes(lines[0])
		for name, value := range map[string]string{
			"level": "INFO", "issue": want.issue, "check": want.check, "repo": want.repo, "head": want.head,
			"field": want.field, "copy": want.copyValue, "github": want.githubValue,
		} {
			if line[name] != value {
				t.Errorf("the line %s holds %s=%q, want %q: %s", ciParityMismatchLine, name, line[name], value, lines[0])
			}
		}
	}

	for _, head := range heads {
		rig.wantStatuses(t, head)
	}
}

// ciParityHead is one head of the fixture: its revisions as intake published them, in the file's
// order, and what GitHub lists of it, its check runs and its statuses.
type ciParityHead struct {
	head      cievidence.Head
	revisions []ciParityRecorded
	runs      []githubCheckRun
	statuses  []githubStatus
	// rawStatuses is the statuses file whole, which the fake serves as GitHub answered it.
	rawStatuses []byte
	// names is each name of a run GitHub lists at the head, sorted: names[n] is the ci_check of
	// the check c<n+1> of the head's issue (ciParityVerification).
	names []string
}

// ciParityRecorded is one line of the revisions file: the subject and the payload intake published
// on it, and the revision the contract reads the payload as (cievidence.DecodeRevision).
type ciParityRecorded struct {
	subject  string
	data     []byte
	revision cievidence.Revision
}

// githubCheckRun is one check run as GitHub lists it: the object itself, which the fake serves,
// and the fields the test chooses by, movedAt the later of its start and its completion.
type githubCheckRun struct {
	raw                      json.RawMessage
	id                       int64
	name, status, conclusion string
	movedAt                  time.Time
}

// githubStatus is one commit status as GitHub's list of a commit's statuses writes it, the fields
// the copy keeps of it.
type githubStatus struct {
	ID          int64     `json:"id"`
	Context     string    `json:"context"`
	State       string    `json:"state"`
	TargetURL   string    `json:"target_url"`
	Description string    `json:"description"`
	CreatedAt   time.Time `json:"created_at"`
	Creator     struct {
		Login string `json:"login"`
		ID    int64  `json:"id"`
	} `json:"creator"`
}

// newest is the number of the newest revision of the head the fixture carries, the revision the
// copy holds the head at once every one is applied.
func (h *ciParityHead) newest() int64 {
	var newest uint64
	for _, recorded := range h.revisions {
		newest = max(newest, recorded.revision.Seq)
	}
	return int64(newest)
}

// loadCIParityHeads reads the fixture: each head its revisions carry, in the order of the head's
// first revision, with GitHub's check runs and statuses of it. A file that is missing fails the
// test at once, naming it, and so does a line of the revisions file that readCIParityLine refuses,
// naming the file and the line, and a fixture that holds no context with two statuses, the newer
// of which the last step reads in the copy.
func loadCIParityHeads(t *testing.T) []*ciParityHead {
	t.Helper()
	byHead := map[cievidence.Head]*ciParityHead{}
	var heads []*ciParityHead
	for number, line := range bytes.Split(readCIParityFixture(t, ciParityRevisionsFile), []byte("\n")) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		recorded, err := readCIParityLine(line)
		if err != nil {
			t.Fatalf("%s:%d: %v", ciParityRevisionsFile, number+1, err)
		}
		head := byHead[recorded.revision.Head()]
		if head == nil {
			head = loadCIParityGitHub(t, recorded.revision.Head())
			byHead[recorded.revision.Head()] = head
			heads = append(heads, head)
		}
		head.revisions = append(head.revisions, recorded)
	}
	if len(heads) < 2 {
		t.Fatalf("%s carries %d heads, want one the test seeds merged 30 days ago and one at least it seeds open (the spec's \"Fixtures\" section)",
			ciParityRevisionsFile, len(heads))
	}
	if !slices.ContainsFunc(heads, func(head *ciParityHead) bool { return len(head.statuses) > len(newestStatuses(head.statuses)) }) {
		t.Fatalf("no head of the fixture holds two statuses of one context, the newer of which the copy keeps: record the fixture again (the spec's \"Fixtures\" section)")
	}
	return heads
}

// readCIParityLine reads one line of the revisions file, the JSON object {"subject":…,"data":…}
// the recorder writes: strictly, with both members, no other and nothing after the object, data
// the standard base64 of the payload. It takes the payload as the bytes intake published and reads
// it as a revision of the head the line's subject names (cievidence.DecodeRevision), whichever text
// of the contract it holds. DecodeRevision refuses a payload that is no revision of the head its
// subject names, so the replay, which publishes each payload on its line's subject, replays no
// message intake could not have sent.
func readCIParityLine(line []byte) (ciParityRecorded, error) {
	var given struct {
		Subject *string `json:"subject"`
		Data    *[]byte `json:"data"`
	}
	decoder := json.NewDecoder(bytes.NewReader(line))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&given); err != nil {
		return ciParityRecorded{}, fmt.Errorf("is no line {subject, data}: %w", err)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return ciParityRecorded{}, errors.New("holds more than the one object {subject, data}")
	}
	switch {
	case given.Subject == nil:
		return ciParityRecorded{}, errors.New("holds no member subject")
	case given.Data == nil:
		return ciParityRecorded{}, errors.New("holds no member data")
	}
	revision, err := cievidence.DecodeRevision(*given.Subject, *given.Data)
	if err != nil {
		return ciParityRecorded{}, err
	}
	return ciParityRecorded{subject: *given.Subject, data: *given.Data, revision: revision}, nil
}

// loadCIParityGitHub is head as GitHub lists it: its check runs, every one of them, and its
// statuses.
func loadCIParityGitHub(t *testing.T, head cievidence.Head) *ciParityHead {
	t.Helper()
	path := filepath.Join(ciParityGitHubDir, head.SHA+".json")
	var listed struct {
		TotalCount int               `json:"total_count"`
		CheckRuns  []json.RawMessage `json:"check_runs"`
	}
	if err := json.Unmarshal(readCIParityFixture(t, path), &listed); err != nil {
		t.Fatalf("read GitHub's check runs %s: %v", path, err)
	}
	if listed.TotalCount != len(listed.CheckRuns) {
		t.Fatalf("%s lists %d of the %d check runs GitHub holds at %s: record every page", path, len(listed.CheckRuns), listed.TotalCount, head)
	}
	fixture := &ciParityHead{head: head}
	names := map[string]bool{}
	for _, raw := range listed.CheckRuns {
		var run struct {
			ID          int64     `json:"id"`
			Name        string    `json:"name"`
			Status      string    `json:"status"`
			Conclusion  string    `json:"conclusion"`
			StartedAt   time.Time `json:"started_at"`
			CompletedAt time.Time `json:"completed_at"`
		}
		if err := json.Unmarshal(raw, &run); err != nil {
			t.Fatalf("read a check run of %s: %v", path, err)
		}
		moved := run.StartedAt
		if run.CompletedAt.After(moved) {
			moved = run.CompletedAt
		}
		fixture.runs = append(fixture.runs, githubCheckRun{raw: raw, id: run.ID, name: run.Name, status: run.Status, conclusion: run.Conclusion, movedAt: moved})
		names[run.Name] = true
	}
	fixture.names = slices.Sorted(maps.Keys(names))
	path = filepath.Join(ciParityGitHubDir, head.SHA+"-statuses.json")
	fixture.rawStatuses = readCIParityFixture(t, path)
	if err := json.Unmarshal(fixture.rawStatuses, &fixture.statuses); err != nil {
		t.Fatalf("read GitHub's statuses %s: %v", path, err)
	}
	return fixture
}

// readCIParityFixture reads the fixture's file path, failing the test at once where it is missing.
func readCIParityFixture(t *testing.T, path string) []byte {
	t.Helper()
	data, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		t.Fatalf("the fixture's file %s is missing: record the fixture as the spec's \"Fixtures\" section says", path)
	}
	if err != nil {
		t.Fatalf("read the fixture's file %s: %v", path, err)
	}
	return data
}

// ciParityMergedHead is the index of the head the test seeds as the one merged 30 days ago and
// holds the revisions of back until the backfill asks for it: of the heads GitHub lists a run at,
// the one whose runs last moved earliest, the head of the fixture longest settled.
func ciParityMergedHead(t *testing.T, heads []*ciParityHead) int {
	t.Helper()
	merged, earliest := -1, time.Time{}
	for index, head := range heads {
		if len(head.runs) == 0 {
			continue
		}
		var moved time.Time
		for _, run := range head.runs {
			if run.movedAt.After(moved) {
				moved = run.movedAt
			}
		}
		if merged < 0 || moved.Before(earliest) {
			merged, earliest = index, moved
		}
	}
	if merged < 0 {
		t.Fatalf("GitHub lists no check run at any head of the fixture: record the fixture again (the spec's \"Fixtures\" section)")
	}
	return merged
}

// ciParityPlanted is the run the third read finds changed in GitHub: run runID, named name, at the
// head of index head, whose check is block of its issue, concluded from in GitHub's fixture and in
// the copy, which the fake moves to to.
type ciParityPlanted struct {
	head        int
	runID       int64
	name, block string
	from, to    string
}

// plantCIParityRun chooses the run whose conclusion the fake moves: at a head the test seeds open,
// in the order of the heads and then of the names, the run GitHub's read chooses of its name (the
// highest id), completed with a conclusion that proves nothing (cievidence.Conclusion's class no
// result or cancelled), moved to another that proves nothing, neutral, or skipped from neutral. So
// the two answers differ in their case alone (ci.case), where a conclusion that decides makes the
// state, the verdict and the observed text too, each a row of its own.
func plantCIParityRun(t *testing.T, heads []*ciParityHead, merged int) ciParityPlanted {
	t.Helper()
	for index, head := range heads {
		if index == merged {
			continue
		}
		chosen := map[string]githubCheckRun{}
		for _, run := range head.runs {
			if held, ok := chosen[run.name]; !ok || run.id > held.id {
				chosen[run.name] = run
			}
		}
		for block, name := range head.names {
			run := chosen[name]
			class := cievidence.Conclusion(run.conclusion).Class()
			if run.status != string(cievidence.RunCompleted) || (class != cievidence.ClassNoResult && class != cievidence.ClassCancelled) {
				continue
			}
			to := cievidence.ConclusionNeutral
			if run.conclusion == string(to) {
				to = cievidence.ConclusionSkipped
			}
			return ciParityPlanted{head: index, runID: run.id, name: name, block: fmt.Sprintf("c%d", block+1), from: run.conclusion, to: string(to)}
		}
	}
	t.Fatalf("no head of the fixture but the one seeded merged holds a completed run, chosen of its name, whose conclusion proves nothing (skipped, neutral or cancelled): record the fixture again (the spec's \"Fixtures\" section)")
	return ciParityPlanted{}
}

// ciParityBaseBuild answers the base commit's envoy-dispatch: the build ciParityBaseBinEnv names,
// or one built here from the tree of the merge base of HEAD with origin's main, taken out of the
// repository with `git archive` into a directory of the test's own, so the build is that commit's
// and not this working copy's (as cmd/dispatch's basebuild tests' baseBuildOf builds one). A build
// that fails fails the test, naming the commit in the binary's name.
func ciParityBaseBuild(t *testing.T) string {
	t.Helper()
	if binary := os.Getenv(ciParityBaseBinEnv); binary != "" {
		t.Logf("the base commit's envoy-dispatch is %s=%s", ciParityBaseBinEnv, binary)
		return binary
	}
	root := ciParityGit(t, "-C", testcheckout.Dir(t), "rev-parse", "--show-toplevel")
	commit := ciParityGit(t, "-C", root, "merge-base", "HEAD", "refs/remotes/origin/main")
	source := t.TempDir()
	archive := ciParityGitCommand(t, "-C", root, "archive", commit)
	extract := exec.Command("tar", "-x", "-C", source)
	pipe, err := archive.StdoutPipe()
	if err != nil {
		t.Fatalf("read the tree of %s: %v", commit, err)
	}
	// The archive's stdout is the pipe tar reads, so its own failure is read from its stderr alone.
	var problems strings.Builder
	archive.Stderr = &problems
	extract.Stdin = pipe
	if err := extract.Start(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	if err := archive.Run(); err != nil {
		t.Fatalf("read the tree of %s: %v\n%s", commit, err, problems.String())
	}
	if err := extract.Wait(); err != nil {
		t.Fatalf("extract the tree of %s: %v", commit, err)
	}
	binary := cmdtest.BuildCommand(t, cmdtest.Command{
		Name: "envoy-dispatch-" + commit, Dir: filepath.Join(source, "packages", "envoy"), Target: "./cmd/dispatch",
	})
	t.Logf("the base commit's envoy-dispatch is %s, built from %s, the merge base of HEAD with origin's main", binary, commit)
	return binary
}

// ciParityGitCommand is git with args, standing in a directory of the test's own and with no
// variable of git's or jj's in its environment: a pod's would name another repository or
// configuration than the one -C names (docs/testing.md, "A test that starts jj or git").
func ciParityGitCommand(t *testing.T, args ...string) *exec.Cmd {
	t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = t.TempDir()
	cmd.Env = slices.DeleteFunc(os.Environ(), func(variable string) bool {
		return strings.HasPrefix(variable, "GIT_") || strings.HasPrefix(variable, "JJ_")
	})
	return cmd
}

// ciParityGit runs git with args (ciParityGitCommand) and answers what it printed, trimmed.
func ciParityGit(t *testing.T, args ...string) string {
	t.Helper()
	cmd := ciParityGitCommand(t, args...)
	var problems strings.Builder
	cmd.Stderr = &problems
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, problems.String())
	}
	return strings.TrimSpace(string(out))
}

// ciParityGitHub stands in for GitHub to both servers: the App's installation on every repository
// and its token, and each head's check runs, a hundred a page as GitHub pages them, and statuses,
// as the fixture holds them. Any other request answers 404, logged.
type ciParityGitHub struct {
	mu       sync.Mutex
	runs     map[string][]json.RawMessage
	statuses map[string][]byte
}

func newCIParityGitHub(heads []*ciParityHead) *ciParityGitHub {
	github := &ciParityGitHub{runs: map[string][]json.RawMessage{}, statuses: map[string][]byte{}}
	for _, head := range heads {
		for _, run := range head.runs {
			github.runs[head.head.SHA] = append(github.runs[head.head.SHA], run.raw)
		}
		github.statuses[head.head.SHA] = head.rawStatuses
	}
	return github
}

func (g *ciParityGitHub) handler(t *testing.T) http.HandlerFunc {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /repos/{owner}/{repo}/installation", func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, `{"id":1,"app_slug":"ci-parity-e2e","permissions":{"checks":"read","contents":"read","pull_requests":"read"}}`)
	})
	mux.HandleFunc("POST /app/installations/{id}/access_tokens", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusCreated)
		_, _ = fmt.Fprintf(w, `{"token":"ghs_ciparity","expires_at":%q}`, time.Now().Add(time.Hour).Format(time.RFC3339))
	})
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/check-runs", g.checkRuns)
	mux.HandleFunc("GET /repos/{owner}/{repo}/commits/{sha}/statuses", g.listStatuses)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		t.Logf("the GitHub stand-in answered 404 to %s %s", r.Method, r.URL)
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"Not Found"}`)
	})
	return mux.ServeHTTP
}

// checkRuns answers the page the request names of a head's check runs, a hundred a page.
func (g *ciParityGitHub) checkRuns(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	runs, held := g.runs[r.PathValue("sha")]
	runs = slices.Clone(runs)
	g.mu.Unlock()
	page, err := strconv.Atoi(r.URL.Query().Get("page"))
	if err != nil {
		page = 1
	}
	if !held || page < 1 {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"No commit found for SHA"}`)
		return
	}
	from := min((page-1)*100, len(runs))
	body, err := json.Marshal(struct {
		TotalCount int               `json:"total_count"`
		CheckRuns  []json.RawMessage `json:"check_runs"`
	}{len(runs), append([]json.RawMessage{}, runs[from:min(from+100, len(runs))]...)})
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	_, _ = w.Write(body)
}

// listStatuses answers a head's statuses, the fixture's file as GitHub answered it.
func (g *ciParityGitHub) listStatuses(w http.ResponseWriter, r *http.Request) {
	g.mu.Lock()
	statuses, held := g.statuses[r.PathValue("sha")]
	g.mu.Unlock()
	if !held {
		w.WriteHeader(http.StatusNotFound)
		_, _ = io.WriteString(w, `{"message":"No commit found for SHA"}`)
		return
	}
	_, _ = w.Write(statuses)
}

// conclude moves the conclusion of run id at sha to conclusion in every read after it.
func (g *ciParityGitHub) conclude(t *testing.T, sha string, id int64, conclusion string) {
	t.Helper()
	g.mu.Lock()
	defer g.mu.Unlock()
	for index, raw := range g.runs[sha] {
		var run map[string]json.RawMessage
		if err := json.Unmarshal(raw, &run); err != nil {
			t.Fatalf("read a check run at %s: %v", sha, err)
		}
		if string(run["id"]) != strconv.FormatInt(id, 10) {
			continue
		}
		run["conclusion"] = json.RawMessage(strconv.Quote(conclusion))
		changed, err := json.Marshal(run)
		if err != nil {
			t.Fatalf("write run %d at %s: %v", id, sha, err)
		}
		g.runs[sha][index] = changed
		return
	}
	t.Fatalf("GitHub's stand-in lists no run %d at %s", id, sha)
}

// makeCIStore makes intake's CI store (cievidence.BucketName) as the listener makes it
// (internal/cistore's Open: one replica, file storage, seven days a key), where Dispatch's backfill
// puts its read requests, and answers the admin's handle of it.
func (rig *revisionsRig) makeCIStore(t *testing.T) natsgo.KeyValue {
	t.Helper()
	bucket, err := rig.admin.CreateKeyValue(&natsgo.KeyValueConfig{
		Bucket: cievidence.BucketName, Replicas: 1, Storage: natsgo.FileStorage, TTL: 7 * 24 * time.Hour,
	})
	if err != nil {
		t.Fatalf("make the CI store %s: %v", cievidence.BucketName, err)
	}
	return bucket
}

// publishRecorded publishes a recorded revision as intake published it: its line's payload,
// unchanged, on its line's subject.
func (rig *revisionsRig) publishRecorded(t *testing.T, recorded ciParityRecorded) {
	t.Helper()
	if _, err := rig.admin.Publish(recorded.subject, recorded.data); err != nil {
		t.Fatalf("publish revision %d of %s on %s: %v", recorded.revision.Seq, recorded.revision.Head(), recorded.subject, err)
	}
}

// answerAsk plays intake for head: once the read request for the head waits at its key of the CI
// store (cievidence.AskKey of the head as Dispatch's copy keys it, the repository lower-cased),
// it publishes the head's recorded revisions and deletes the request, as intake does once it has
// answered one.
func (rig *revisionsRig) answerAsk(t *testing.T, bucket natsgo.KeyValue, head *ciParityHead) {
	t.Helper()
	key := cievidence.AskKey(cievidence.Head{Owner: strings.ToLower(head.head.Owner), Repo: strings.ToLower(head.head.Repo), SHA: head.head.SHA})
	var asked natsgo.KeyValueEntry
	testwait.Until(t, "the CI head backfill to ask intake for "+head.head.String()+" at "+key, func() (withOutput[string], bool) {
		rig.requireRunning(t)
		entry, err := bucket.Get(key)
		if errors.Is(err, natsgo.ErrKeyNotFound) {
			return readWith("no read request", rig.process.Output), false
		}
		if err != nil {
			t.Fatalf("read %s: %v", key, err)
		}
		asked = entry
		return readWith(string(entry.Value()), rig.process.Output), true
	})
	var request cievidence.ReadRequest
	if err := json.Unmarshal(asked.Value(), &request); err != nil || request.Head.SHA != head.head.SHA || request.Reason == "" {
		t.Fatalf("the read request at %s is %s (%v), want one asking for %s with a reason", key, asked.Value(), err, head.head)
	}
	for _, recorded := range head.revisions {
		rig.publishRecorded(t, recorded)
	}
	if err := bucket.Delete(key, natsgo.LastRevision(asked.Revision())); err != nil {
		t.Fatalf("delete the answered read request %s: %v", key, err)
	}
}

// wantStatuses fails the test unless the copy's statuses of head are GitHub's, one for each
// context, the newest of each (newestStatuses), each field the copy keeps.
func (rig *revisionsRig) wantStatuses(t *testing.T, head *ciParityHead) {
	t.Helper()
	got := rig.statuses(t, delivery.CIHeadOf(head.head.Owner+"/"+head.head.Repo, head.head.SHA))
	want := newestStatuses(head.statuses)
	if !slices.Equal(slices.Sorted(maps.Keys(got)), slices.Sorted(maps.Keys(want))) {
		t.Errorf("ci_head_statuses holds the contexts %v of %s, want GitHub's %v", slices.Sorted(maps.Keys(got)), head.head, slices.Sorted(maps.Keys(want)))
		return
	}
	at := func(moment time.Time) string { return moment.UTC().Format(time.RFC3339Nano) }
	for context, status := range want {
		copied := got[context]
		for _, field := range []struct {
			name      string
			got, want any
		}{
			{"state", copied.State, status.State},
			{"target url", copied.TargetURL, status.TargetURL},
			{"description", copied.Description, status.Description},
			{"created at", at(copied.CreatedAt), at(status.CreatedAt)},
			{"status id", copied.StatusID, status.ID},
			{"creator login", copied.CreatorLogin, status.Creator.Login},
			{"creator id", copied.CreatorID, status.Creator.ID},
		} {
			if field.got != field.want {
				t.Errorf("ci_head_statuses holds %s %v for %s of %s, want GitHub's newest status's %v", field.name, field.got, context, head.head, field.want)
			}
		}
	}
}

// newestStatuses is the newest of statuses of each context, by the contract's order of two statuses
// of one context (cievidence.CompareStatus): the status the copy keeps of the context.
func newestStatuses(statuses []githubStatus) map[string]githubStatus {
	contract := func(status githubStatus) cievidence.Status {
		return cievidence.Status{ID: status.ID, Context: status.Context, State: cievidence.StatusState(status.State), CreatedAt: status.CreatedAt}
	}
	newest := map[string]githubStatus{}
	for _, status := range statuses {
		if held, ok := newest[status.Context]; !ok || cievidence.CompareStatus(contract(held), contract(status)) == cievidence.Newer {
			newest[status.Context] = status
		}
	}
	return newest
}

// seedCIParity seeds process, on its database, with the test's issues, the same on both servers:
// through the process's own routes the project ciParityProject, whose default repository is the
// first head's, and for each head an issue whose Verification document holds one check CI proves
// for each name of a run GitHub lists there (ciParityVerification); and each issue's pull request,
// written as the results read's own tests write one (internal/dispatch/api's writeHeadOnBase): open
// at its head, or for the head of index merged, merged at mergedAt, each learned at seededAt, so
// both servers serve a basis of the same times. It answers the issues' keys, in the heads' order.
func seedCIParity(t *testing.T, process *dispatchProcess, database *store.Store, heads []*ciParityHead, merged int, seededAt, mergedAt time.Time) []string {
	t.Helper()
	process.createProject(t, ciParityProject, "CI parity")
	process.call(t, http.MethodPut, "/api/v1/projects/"+ciParityProject+"/default-repository",
		fmt.Sprintf(`{"repo":%q}`, heads[0].head.Owner+"/"+heads[0].head.Repo), http.StatusOK)
	keys := make([]string, len(heads))
	for index, head := range heads {
		key, _ := process.createIssueIn(t, ciParityProject, "CI parity at "+head.head.String(), "A spec\n")
		// The document's first version, which replaces nothing and so names no precondition.
		upload, err := json.Marshal(map[string]string{"name": "verification.md", "content": ciParityVerification(head.names)})
		if err != nil {
			t.Fatalf("encode the Verification document of %s: %v", key, err)
		}
		process.call(t, http.MethodPost, "/api/v1/issues/"+key+"/artifacts", string(upload), http.StatusCreated)
		state, at, rule := "open", (*time.Time)(nil), 0
		if index == merged {
			state, at, rule = "merged", &mergedAt, delivery.AttributionRuleVersion
		}
		if _, err := database.Pool.Exec(t.Context(), `
			insert into pull_request_heads (repo, number, head_sha, head_ref, base_ref, state, issue_key, event_at, checked_at,
				merged_at, attribution_rule)
			values ($1, $2, $3, 'legion/work', 'main', $4, $5, $6, $6, $7, $8)`,
			strings.ToLower(head.head.Owner+"/"+head.head.Repo), 100+index, head.head.SHA, state, key, seededAt, at, rule); err != nil {
			t.Fatalf("store the pull request of %s at %s: %v", key, head.head, err)
		}
		keys[index] = key
	}
	return keys
}

// ciParityVerification is a Verification document holding, for each of names, a check CI proves
// whose ci_check names it, c1 for names[0] and on, each opener's attributes written as the
// document's own writer writes them (pmdoc.RenderTypedDirectiveAttributes), so a name holding a
// quote or an ampersand, as a job a GitHub expression names does, reads back as GitHub names the run.
func ciParityVerification(names []string) string {
	var document strings.Builder
	for index, name := range names {
		fmt.Fprintf(&document, ":::check{%s}\nThe run of check %d passes at the head.\n:::\n\n",
			pmdoc.RenderTypedDirectiveAttributes("check", pmdoc.BlockValues{
				pmdoc.BlockIDAttr: fmt.Sprintf("c%d", index+1), "ci_check": name,
				"negative_control": "A head whose run fails fails the check.",
			}), index+1)
	}
	return document.String()
}

// ciParityServers is the two servers of TestCIParityOnTheServer, this checkout's, whose
// comparisons the test counts, and the base commit's, which has no copy, and the issues both hold.
type ciParityServers struct {
	branch, base *dispatchProcess
	issues       []string
}

// readAlike reads each issue's results with the dispatch command through both servers, and fails
// the test where the two answers differ, what naming the reads. It answers what this checkout's
// server's comparisons counted over the reads, by outcome.
func (s ciParityServers) readAlike(t *testing.T, what string) map[string]int64 {
	t.Helper()
	before := ciParityCounts(t, s.branch)
	for _, issue := range s.issues {
		got := withMintedIDsNumbered(ciParityResults(t, s.branch, issue))
		want := withMintedIDsNumbered(ciParityResults(t, s.base, issue))
		if difference := ciParityDifference("", got, want); difference != "" {
			t.Errorf("%s: dispatch results --issue %s --json answers otherwise through this checkout's server than through the base commit's at %s", what, issue, difference)
		}
	}
	counted := map[string]int64{}
	for outcome, count := range ciParityCounts(t, s.branch) {
		if added := count - before[outcome]; added != 0 {
			counted[outcome] = added
		}
	}
	return counted
}

// wantCounted fails the test unless counted, by outcome, is want, outcomes of no count left out.
func wantCounted(t *testing.T, what string, counted, want map[string]int64) {
	t.Helper()
	maps.DeleteFunc(want, func(_ string, count int64) bool { return count == 0 })
	if !maps.Equal(counted, want) {
		t.Fatalf("%s: envoy_dispatch_ci_parity_total counted %v over the reads, want %v", what, counted, want)
	}
	t.Logf("%s: envoy_dispatch_ci_parity_total counted %v over the reads", what, counted)
}

// ciParityResults runs `dispatch results --issue <issue> --json`, the dispatch command of this
// checkout (packages/envoy-client/bin/dispatch.ts) run with bun, against process as the agent
// session ciParitySession, and answers the JSON it printed, each number as written.
func ciParityResults(t *testing.T, process *dispatchProcess, issue string) any {
	t.Helper()
	cli, err := filepath.Abs("../../../envoy-client/bin/dispatch.ts")
	if err != nil {
		t.Fatal(err)
	}
	bun, err := exec.LookPath("bun")
	if err != nil {
		t.Fatalf("bun runs the dispatch command: %v", err)
	}
	home := t.TempDir()
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, bun, cli, "results", "--issue", issue, "--json")
	cmd.Dir = home
	cmd.Env = []string{
		"PATH=" + os.Getenv("PATH"), "HOME=" + home, "XDG_CONFIG_HOME=" + home, "TMPDIR=" + home,
		"DISPATCH_HOST=omp", "DISPATCH_SESSION_ID=" + ciParitySession,
		"DISPATCH_URL=" + process.url(""), "DISPATCH_TOKEN=" + dispatchTestAgentToken,
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		t.Fatalf("dispatch results --issue %s --json: %v\n%s%s", issue, err, stdout.String(), stderr.String())
	}
	decoder := json.NewDecoder(&stdout)
	decoder.UseNumber()
	var answer any
	if err := decoder.Decode(&answer); err != nil {
		t.Fatalf("decode dispatch results --issue %s --json: %v\n%s", issue, err, stdout.String())
	}
	return answer
}

// ciParityMinted matches an id a server's own database mints, a UUID: a document's id, which an
// answer names as the Verification document's, each check's and each derived result's.
var ciParityMinted = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$`)

// withMintedIDsNumbered is answer with each id its server's database minted (ciParityMinted)
// replaced by the order it first appears in, the members of each object read in sorted order: two
// servers that made the same documents then answer the same numbers, each server's ids its own.
func withMintedIDsNumbered(answer any) any {
	numbers := map[string]string{}
	var number func(value any) any
	number = func(value any) any {
		switch value := value.(type) {
		case map[string]any:
			numbered := make(map[string]any, len(value))
			for _, key := range slices.Sorted(maps.Keys(value)) {
				numbered[key] = number(value[key])
			}
			return numbered
		case []any:
			numbered := make([]any, len(value))
			for index, item := range value {
				numbered[index] = number(item)
			}
			return numbered
		case string:
			if !ciParityMinted.MatchString(value) {
				return value
			}
			if _, seen := numbers[value]; !seen {
				numbers[value] = fmt.Sprintf("<minted id %d>", len(numbers)+1)
			}
			return numbers[value]
		}
		return value
	}
	return number(answer)
}

// ciParityDifference is the path of the first member at or below path where got, this checkout's
// server's answer, and want, the base commit's, differ, two decoded JSON values, with both values;
// "" where they are one value.
func ciParityDifference(path string, got, want any) string {
	shown := func(value any, present bool) string {
		if !present {
			return "no such member"
		}
		text, _ := json.Marshal(value)
		return string(text)
	}
	differ := func(path string, got any, inGot bool, want any, inWant bool) string {
		return fmt.Sprintf("%s: this checkout's server answers %s, the base commit's %s", cmp.Or(path, "the answer"), shown(got, inGot), shown(want, inWant))
	}
	switch got := got.(type) {
	case map[string]any:
		want, ok := want.(map[string]any)
		if !ok {
			break
		}
		members := maps.Collect(maps.All(want))
		maps.Copy(members, got)
		for _, key := range slices.Sorted(maps.Keys(members)) {
			gotValue, inGot := got[key]
			wantValue, inWant := want[key]
			if inGot != inWant {
				return differ(path+"."+key, gotValue, inGot, wantValue, inWant)
			}
			if difference := ciParityDifference(path+"."+key, gotValue, wantValue); difference != "" {
				return difference
			}
		}
		return ""
	case []any:
		want, ok := want.([]any)
		if !ok {
			break
		}
		for index := range max(len(got), len(want)) {
			at := fmt.Sprintf("%s[%d]", path, index)
			if index >= len(got) || index >= len(want) {
				return differ(at, nil, index < len(got), nil, index < len(want))
			}
			if difference := ciParityDifference(at, got[index], want[index]); difference != "" {
				return difference
			}
		}
		return ""
	default:
		if reflect.DeepEqual(got, want) {
			return ""
		}
	}
	return differ(path, got, true, want, true)
}

// ciParitySeries is one series of envoy_dispatch_ci_parity_total as /metrics serves it.
var ciParitySeries = regexp.MustCompile(`(?m)^envoy_dispatch_ci_parity_total\{outcome="([a-z_]+)"\} (\d+)$`)

// ciParityCounts is what process's counter of comparisons holds, by outcome (GET /metrics).
func ciParityCounts(t *testing.T, process *dispatchProcess) map[string]int64 {
	t.Helper()
	answer := process.send(t, http.MethodGet, "/metrics", "", nil)
	if answer.status != http.StatusOK {
		t.Fatalf("GET /metrics: %s", answer)
	}
	counts := map[string]int64{}
	for _, series := range ciParitySeries.FindAllStringSubmatch(string(answer.body), -1) {
		count, err := strconv.ParseInt(series[2], 10, 64)
		if err != nil {
			t.Fatalf("read the count of %s: %v", series[1], err)
		}
		counts[series[1]] = count
	}
	return counts
}

// ciParityRow is one row of ci_parity_mismatches: the issue, the check and the head of a
// difference, its field and both values.
type ciParityRow struct {
	issue, check, repo, head, field, copyValue, githubValue string
}

// ciParityRows is every row of ci_parity_mismatches of database.
func ciParityRows(t *testing.T, database *store.Store) []ciParityRow {
	t.Helper()
	rows, err := database.Pool.Query(t.Context(), `
		select issue_key, check_block_id, repo, head_sha, field, copy_value, github_value
		from ci_parity_mismatches order by issue_key, check_block_id, repo, head_sha, field`)
	if err != nil {
		t.Fatalf("read ci_parity_mismatches: %v", err)
	}
	defer rows.Close()
	var read []ciParityRow
	for rows.Next() {
		var row ciParityRow
		if err := rows.Scan(&row.issue, &row.check, &row.repo, &row.head, &row.field, &row.copyValue, &row.githubValue); err != nil {
			t.Fatalf("read ci_parity_mismatches: %v", err)
		}
		read = append(read, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("read ci_parity_mismatches: %v", err)
	}
	return read
}
