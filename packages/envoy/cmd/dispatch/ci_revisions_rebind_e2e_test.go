//go:build e2e

package main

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
	"slices"
	"sync"
	"testing"
	"time"

	natsgo "github.com/nats-io/nats.go"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store/storetest"
	"github.com/sjawhar/envoy/internal/testnats"
	"github.com/sjawhar/envoy/internal/testwait"
)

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
	key := delivery.CIHeadOf(refs.Renames{}, head.Owner+"/"+head.Repo, head.SHA)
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

// wantRevision checks that the copy holds the head at rev.Seq with Held true and rev's settled
// and complete flags, one check run, and one status under rev's context. It compares the check-run
// and status fields named in the tables below, including each row's revision.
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
		{"check-run id", check.ID, run.ID},
		{"app slug", check.AppSlug, run.AppSlug},
		{"check-suite id", check.CheckSuiteID, run.CheckSuiteID},
		{"workflow event", check.WorkflowEvent, run.WorkflowEvent},
		{"name", check.Name, run.Name},
		{"status", check.Status, run.Status},
		{"conclusion", check.Conclusion, run.Conclusion},
		{"started at", at(check.StartedAt), at(run.StartedAt)},
		{"completed at", at(check.CompletedAt), at(run.CompletedAt)},
		{"url", check.URL, run.URL},
		{"output title", check.Output.Title, run.Output.Title},
		{"output summary", check.Output.Summary, run.Output.Summary},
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
		{"state", got.State, status.State},
		{"target url", got.TargetURL, status.TargetURL},
		{"description", got.Description, status.Description},
		{"created at", at(got.CreatedAt), at(status.CreatedAt)},
		{"status id", got.ID, status.ID},
		{"creator login", got.CreatorLogin, status.CreatorLogin},
		{"creator id", got.CreatorID, status.CreatorID},
		{"revision", got.Revision, revision},
	} {
		if field.got != field.want {
			t.Errorf("the copy's status of %s holds %s %v, want revision %d's %v", status.Context, field.name, field.got, revision, field.want)
		}
	}
}
