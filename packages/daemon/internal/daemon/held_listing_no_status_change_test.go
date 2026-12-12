package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/nats-io/nats.go/jetstream"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch/dispatchtest"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testnats"
)

// A boot listing held behind the Dispatch consumer shows a closed child at the status its record
// already observed at 2, raised to 3 only by a person's title edit. The listing's own read of the
// child's event log after the record's sequence (listedWrite, readingSource) covers that whole
// interval and finds no status change, so it certifies the interval
// (intake.ReadingSource.NoStatusChange). The workflow records the reading with the committed close
// kept (KeepListedClosedReadings, keepClosedReading) before admission's pass in the listing's own
// transaction judges the parent from the mirror the listing wrote. The running parent keeps its
// phase, its phase entry, its admission slot and its confirmed task, and the child keeps its close
// with Dispatch's testing at the listing's sequence.
func TestAHeldBootListingOfAnEditOnlyReadingOfAClosedChildKeepsTheParentsWork(t *testing.T) {
	t.Parallel()
	// The board serves the child's event log after its record's sequence: the person's title edit
	// at 3, which leaves the child at testing.
	w, st, token, before := heldClosedChildListing(t, []json.RawMessage{liveChildStatusEvent(3, "person", "testing", "title")})

	if err := w.reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if after := parentWorkOf(t, w.pool, st, token); after != before {
		t.Fatalf("the held boot listing's edit-only reading of its closed child interrupted the parent's work: before %+v, after %+v", before, after)
	}
	child := readIssue(t, w.pool, writeChild)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.DispatchStatus != "testing" || child.LastDispatchSeq != 3 {
		t.Fatalf("%s after the held listing = %+v, want its committed close kept with Dispatch's testing at 3", writeChild, child)
	}
	if row := tickMirrored(t, w.pool)[writeChild]; record.ChildOpen(row, child) {
		t.Fatalf("the mirror's reading %+v still holds the parent open over %+v", row, child)
	}
}

// A boot listing held behind the Dispatch consumer shows a closed child at the status its record
// already observed at 2, raised to 3 only by a person's edit of its links, which links a pull
// request no other issue holds. The listing's own read of the child's event log after the
// record's sequence finds no status change and the child's newest links (listedWrite,
// readingSource), so it certifies the interval with those links known. A child at phase done moves
// on no change of its links, so taking the link covers none of its ancestors (the close
// projection's takeLinks), and the workflow records the reading and its link with the committed
// close kept (KeepListedClosedReadings, keepClosedReading) before admission's pass in the
// listing's own transaction judges the parent from the mirror the listing wrote. The running
// parent keeps its phase, its phase entry, its admission slot and its confirmed task, and the
// child keeps its close with Dispatch's testing at the listing's sequence.
func TestAHeldBootListingOfALinkEditOnAClosedChildKeepsTheParentsWork(t *testing.T) {
	t.Parallel()
	// The board serves the child's event log after its record's sequence: the person's edit of its
	// links at 3, which leaves the child at testing and links a pull request no issue holds.
	w, st, token, before := heldClosedChildListing(t, []json.RawMessage{childLinkEditEvent(t, 3, heldLinkURL())})

	if err := w.reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	if after := parentWorkOf(t, w.pool, st, token); after != before {
		t.Fatalf("the held boot listing's link edit of its closed child interrupted the parent's work: before %+v, after %+v", before, after)
	}
	child := readIssue(t, w.pool, writeChild)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.DispatchStatus != "testing" || child.LastDispatchSeq != 3 {
		t.Fatalf("%s after the held listing = %+v, want its committed close kept with Dispatch's testing at 3", writeChild, child)
	}
	if row := tickMirrored(t, w.pool)[writeChild]; record.ChildOpen(row, child) {
		t.Fatalf("the mirror's reading %+v still holds the parent open over %+v", row, child)
	}
}

// A boot listing held behind the Dispatch consumer shows a closed child at the status its record
// already observed at 2, raised to 3 only by a person's edit of its links, which links a pull
// request another member of the tree holds while it stands in verifying. The listing's read of
// the child's event log certifies the interval, but taking the link moves it from that holder,
// whose set and close are judged again, so the source covers the holder and the parent above it,
// for which a boot listing prepares nothing (closeSourceScope). The workflow does not record the
// reading, the mirror's reading at 3 holds the parent open (record.ChildOpen), and admission's
// pass moves the running parent to awaiting_children, which gives up its slot and retires its
// implementer's task.
func TestAHeldBootListingOfALinkTheClosedChildTakesFromAVerifyingHolderHoldsTheParent(t *testing.T) {
	t.Parallel()
	const holder = "CAPTURE-874"
	w, st, token, before := heldClosedChildListing(t, []json.RawMessage{childLinkEditEvent(t, 3, heldLinkURL())})
	parent := writeRoot
	putOutboxIssue(t, w.pool, w.records, record.Issue{Key: holder, Tree: writeRoot, Project: "CAPTURE", Title: holder, Parent: &parent,
		Phase: phase.Verifying, Generation: 2, Status: "testing", DispatchStatus: "testing", Rank: "D", LastDispatchSeq: 1,
		Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets"})
	seedLinks(t, w.pool, holder, []record.PullRequestLink{{Issue: holder, Repo: "acme/widgets", Number: heldLinkNumber}},
		linkedPullRow(holder, "acme/widgets", heldLinkNumber, "fix/widgets", "holder-head"))

	if err := w.reconcile(t.Context()); err != nil {
		t.Fatalf("reconcile: %v", err)
	}

	child := readIssue(t, w.pool, writeChild)
	if child == nil || child.Phase != phase.Done || child.Status != record.DoneStatus || child.DispatchStatus != "testing" || child.LastDispatchSeq != 2 {
		t.Fatalf("%s after the held listing = %+v, want its reading not recorded: its committed close with Dispatch's testing at 2", writeChild, child)
	}
	if row := tickMirrored(t, w.pool)[writeChild]; !record.ChildOpen(row, child) {
		t.Fatalf("the mirror's reading %+v does not hold the parent open over %+v, want the reading at 3 the record has not taken to hold it", row, child)
	}
	if after := parentWorkOf(t, w.pool, st, token); after.phase != phase.AwaitingChildren || !after.waiting || after.slot != -1 || after.retired != 1 {
		t.Fatalf("the held boot listing's link move from a verifying holder left the parent's work %+v, want awaiting_children waiting on its children, holding no slot, with its implementer's task retired once: before %+v",
			after, before)
	}
}

// heldParentWork is what the parent works on, as the store holds it: its phase, status and
// generation, whether it waits on its children, its admission slot, its implementer's phase entry
// and that entry's task, the delivery its implementer's claim confirmed, and how many retirements
// of that task the outbox holds.
type heldParentWork struct {
	phase         phase.Phase
	status        string
	generation    uint64
	waiting       bool
	slot          int
	admitted      int64
	entry         int64
	entryTask     string
	deliveryID    string
	task          string
	deliveryEntry int64
	confirmed     int64
	retired       int
}

// parentWorkOf reads writeRoot's work (heldParentWork), its implementer's claim being token's.
func parentWorkOf(t *testing.T, pool *store.Pool, st *store.Store, token claim.Token) heldParentWork {
	t.Helper()
	parent := readIssue(t, pool, writeRoot)
	if parent == nil {
		t.Fatalf("%s has no record", writeRoot)
	}
	work := heldParentWork{phase: parent.Phase, status: parent.Status, generation: parent.Generation, waiting: parent.ChildrenWait != nil, slot: -1}
	row := rolePhaseRow(t, pool, writeRoot, claim.RoleImplementer)
	work.entry, work.entryTask = row.Entry, row.EntryTask
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		slots, err := records.Slots(ctx, tx)
		for _, slot := range slots {
			if slot.Issue == writeRoot {
				work.slot, work.admitted = slot.Index, slot.AdmittedAt.UnixMicro()
			}
		}
		return err
	})
	worker, found, err := st.ReadClaim(t.Context(), token)
	if err != nil || !found {
		t.Fatalf("read the parent's implementer: found %t, %v", found, err)
	}
	if pending := worker.Pending; pending != nil {
		work.deliveryID, work.task, work.deliveryEntry = pending.ID, pending.Task, pending.Entry
		if !pending.ConfirmedAt.IsZero() {
			work.confirmed = pending.ConfirmedAt.UnixMicro()
		}
	}
	if err := pool.QueryRow(t.Context(), `select count(*) from outbox where issue = $1 and kind = $2 and payload->>'op' = 'retire_task'`,
		writeRoot, string(record.OutboxKindSupervise)).Scan(&work.retired); err != nil {
		t.Fatalf("read the retirements of %s's tasks: %v", writeRoot, err)
	}
	return work
}

// seedImplementersConfirmedTask gives writeRoot's implementer the work of its phase: entry 1 of
// implementing with its task on the phases row, and a working claim whose delivery of that task a
// turn confirmed. It answers the claim store and the claim's token.
func seedImplementersConfirmedTask(t *testing.T, pool *store.Pool) (*store.Store, claim.Token) {
	t.Helper()
	project, err := claim.ProjectToken("CAPTURE")
	if err != nil {
		t.Fatal(err)
	}
	token, err := claim.NewToken(project, writeRoot, claim.RoleImplementer)
	if err != nil {
		t.Fatal(err)
	}
	const task = "Continue CAPTURE-870. Issue: CAPTURE-870. Phase: implementing."
	now := time.Now().UTC()
	seedCatchUp(t, pool, func(ctx context.Context, tx pgx.Tx, records *record.Postgres) error {
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: writeRoot, Role: claim.RoleImplementer, Claim: token, Entry: 1,
			EntryTask: task, EntryRaisedAt: now})
	})
	ctx := context.Background()
	st, err := store.Open(ctx, pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the store: %v", err)
	}
	t.Cleanup(st.Close)
	if err := st.PutClaim(ctx, supervise.Claim{Token: token, Project: project, Tree: writeRoot, TreeEpoch: 1, Issue: writeRoot,
		Role: claim.RoleImplementer, State: supervise.StateWorking, Generation: 1, GivenEntry: 1,
		Session: "ses-root-implementer", SessionFile: "/sessions/root-implementer.jsonl"}); err != nil {
		t.Fatalf("seed the implementer of %s: %v", writeRoot, err)
	}
	if err := st.PutDelivery(ctx, token, supervise.Delivery{ID: "outbox:1", Task: task, Generation: 1, Phase: phase.Implementing,
		Entry: 1, QueuedAt: now, DeliveredAt: now, ConfirmedAt: now}); err != nil {
		t.Fatalf("seed the confirmed task of %s's implementer: %v", writeRoot, err)
	}
	return st, token
}

// consumersBehindAnEvent opens the reconcile's durable consumers, as bootClaimConsumers opens
// them, and puts one Dispatch issue envelope on their notification stream that no consumer takes
// here. The boot's listing then reads the stream's end past the Dispatch consumer's ack floor, so
// admission holds each summary whose record is behind it (admit's Reconcile) while its pass judges
// each parent from the mirror the listing wrote. writeBoard's consumers stand on the package's
// server, which a test takes once (testnats.URL), with nothing on its stream, so this stream is on
// a server of the test's own (testnats.StartInProcess).
func consumersBehindAnEvent(t *testing.T, pool *store.Pool) *intake.Consumers {
	t.Helper()
	_, url := testnats.StartInProcess(t)
	js, err := jetstream.New(testnats.Connect(t, url))
	if err != nil {
		t.Fatalf("open JetStream: %v", err)
	}
	testnats.CreateStream(t, js, jetstream.StreamConfig{Name: "ENVOY_NOTIFICATIONS", Subjects: []string{"notifications.>"}})
	consumers, err := intake.OpenConsumers(context.Background(), js, pool, intake.ConsumerSpec{
		Project: "CAPTURE", Repositories: []ghrepo.Repository{ghrepo.MustParse("acme/widgets")},
		AckWait: time.Second, NakDelay: time.Millisecond, Logger: quietLogger(),
		ReadDispatchEvent:        dispatchtest.NoStoredEventsReader(t, "consumersBehindAnEvent"),
		ReadDispatchProjectEvent: dispatchtest.NoStoredProjectEventsReader(t, "consumersBehindAnEvent"),
	})
	if err != nil {
		t.Fatalf("OpenConsumers: %v", err)
	}
	if _, err := js.Publish(t.Context(), "notifications.dispatch.issue."+writeTodo+".issue.updated", []byte(`{}`)); err != nil {
		t.Fatalf("publish an event the Dispatch consumer has not taken: %v", err)
	}
	return consumers
}

// heldClosedChildListing is the board of a boot listing of writeChild held behind the Dispatch
// consumer: the child closed with Dispatch's testing observed at 2 (closedWriteChild), its listing
// at 3, and log its event log after its record; writeRoot's implementer on its confirmed task
// (seedImplementersConfirmedTask); and one Dispatch envelope on the stream that the consumer has
// not taken (consumersBehindAnEvent), so admission holds the listing. It checks those premises and
// answers the board, the claim store, the claim's token and the parent's work before the listing.
func heldClosedChildListing(t *testing.T, log []json.RawMessage) (*workflowRuntime, *store.Store, claim.Token, heldParentWork) {
	t.Helper()
	w, _, _ := writeBoard(t, noIdentity, "", "testing", 3, log, nil)
	closed := closedWriteChild()
	closed.DispatchStatus, closed.LastDispatchSeq = "testing", 2
	putOutboxIssue(t, w.pool, w.records, closed)
	st, token := seedImplementersConfirmedTask(t, w.pool)
	w.consumers = consumersBehindAnEvent(t, w.pool)
	target, err := w.consumers.DispatchTarget(t.Context())
	if err != nil {
		t.Fatalf("read the notification stream's target: %v", err)
	}
	position, err := w.consumers.ReconcilePosition(t.Context())
	if err != nil {
		t.Fatalf("read the Dispatch consumer's position: %v", err)
	}
	if position.Reached(target) {
		t.Fatalf("the Dispatch consumer at %+v has reached the target %d, want it behind so admission holds the listing: the fixture's own premise", position, target)
	}
	before := parentWorkOf(t, w.pool, st, token)
	if before.phase != phase.Implementing || before.waiting || before.slot != 0 || before.entry != 1 || before.deliveryEntry != 1 ||
		before.confirmed == 0 || before.retired != 0 {
		t.Fatalf("the parent's work before the listing = %+v, want implementing in slot 0 on entry 1 with that entry's confirmed task: the fixture's own premise", before)
	}
	return w, st, token, before
}

// heldLinkNumber is the number of the acme/widgets pull request a person's edit of the closed
// child's links links (heldLinkURL).
const heldLinkNumber = 41

// heldLinkURL is the URL of acme/widgets#heldLinkNumber as Dispatch's external_links names it.
func heldLinkURL() string {
	return fmt.Sprintf("https://github.com/acme/widgets/pull/%d", heldLinkNumber)
}

// childLinkEditEvent is a person's edit of writeChild's links at seq, as EventsAfter serves it:
// liveChildStatusEvent's live event at testing, naming external_links as the field it changed,
// with its links replaced by one link to url.
func childLinkEditEvent(t *testing.T, seq int64, url string) json.RawMessage {
	t.Helper()
	var event map[string]any
	if err := json.Unmarshal(liveChildStatusEvent(seq, "person", "testing", "external_links"), &event); err != nil {
		t.Fatalf("decode the child's event at %d: %v", seq, err)
	}
	payload, ok := event["payload"].(map[string]any)
	if !ok {
		t.Fatalf("the child's event at %d carries no payload object: %v", seq, event)
	}
	payload["external_links"] = []map[string]string{{"url": url}}
	raw, err := json.Marshal(event)
	if err != nil {
		t.Fatalf("encode the child's link edit at %d: %v", seq, err)
	}
	return raw
}
