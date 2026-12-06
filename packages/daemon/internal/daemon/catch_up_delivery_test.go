package daemon

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/config"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/texts"
	"github.com/sjawhar/legion/daemon/internal/workflow"
)

// catchUpDelivery is a root architect's catch-up between its queueing and its delivery: the
// notice tree of LEGION-1, its architect working, and the runner that delivers the row, which
// states the design gate the shipped deployment gates (the single step spec).
type catchUpDelivery struct {
	pool      *store.Pool
	records   record.Store
	publisher *hookPublisher
	runner    *outbox
	now       time.Time
}

func newCatchUpDelivery(t *testing.T) *catchUpDelivery {
	t.Helper()
	pool := isolatedOutboxPool(t)
	records := record.NewStore()
	noticeTree(t, pool, records, false)
	sup, _ := newOutboxSupervisor(t, "legion", t.TempDir())
	architectClaim(t, sup, "LEGION-1", supervise.StateWorking)
	now := time.Now()
	publisher := &hookPublisher{}
	return &catchUpDelivery{pool: pool, records: records, publisher: publisher, now: now,
		runner: &outbox{log: quietLogger(), pool: pool, dispatchProject: "LEGION", records: records, notices: publisher,
			supervisor: sup, project: "legion", gatedSteps: config.DesignGateRootIssues.Steps(), now: func() time.Time { return now },
			engine: workflow.New(records, workflow.Config{Project: "legion", Repositories: testRepositories, Steps: config.DesignGateRootIssues.Steps(),
				Clock: func() time.Time { return now }}, quietLogger())}}
}

// write runs one write against the record between the queueing and the delivery.
func (d *catchUpDelivery) write(t *testing.T, what string, write func(ctx context.Context, tx pgx.Tx) error) {
	t.Helper()
	if err := store.Transact(context.Background(), d.pool, write); err != nil {
		t.Fatalf("%s: %v", what, err)
	}
}

// putSpecGate registers LEGION-1's spec step on artifact at version, as register_gate records it.
func (d *catchUpDelivery) putSpecGate(t *testing.T, artifact string, version int) {
	t.Helper()
	d.write(t, "register the spec gate", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: artifact, LatestVersion: version})
	})
}

// deliver leases the one queued catch-up of LEGION-1 and runs it as a lane does, returning the
// payload the row holds and every notice the run published.
func (d *catchUpDelivery) deliver(t *testing.T) (record.Notice, []record.Notice) {
	t.Helper()
	leased, queued := leaseCatchUp(t, d.pool, d.records, "LEGION-1", d.now)
	if err := d.runner.notice(context.Background(), leased, queued); err != nil {
		t.Fatalf("deliver the catch-up: %v", err)
	}
	var published []record.Notice
	for _, sent := range d.publisher.published() {
		published = append(published, sent.payload.(record.Notice))
	}
	return queued, published
}

// The replay of dispatch://INFRA-2819. A catch-up was composed when the architect's claim was ready
// and delivered from the outbox later; meanwhile the architect registered its design gate again, so
// the delivered payload reported the gate at version 7 while read_record, five seconds on,
// reported version 8, registered about fifteen minutes before. The delivery composes the tree
// again inside its own read (readNoticeTree, workflow.TreeCatchUp), so the catch-up reports the
// registration it was delivered after: the document and its version, whether the step had a
// registration when the row was queued or none.
func TestACatchUpQueuedBeforeAGateRegistrationReportsTheRegistrationItIsDeliveredAfter(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name   string
		before func(*testing.T, *catchUpDelivery)
		queued record.CatchUpGate
	}{
		{name: "registered at a later version", before: func(t *testing.T, d *catchUpDelivery) { d.putSpecGate(t, "artifact-spec", 7) },
			queued: record.CatchUpGate{Step: record.DesignStepSpec, Gated: true, Document: "dispatch://LEGION-1/spec", Artifact: "artifact-spec", Version: 7}},
		{name: "registered for the first time", before: func(*testing.T, *catchUpDelivery) {},
			queued: record.CatchUpGate{Step: record.DesignStepSpec, Gated: true, Unregistered: true, Document: "dispatch://LEGION-1/spec"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newCatchUpDelivery(t)
			tc.before(t, d)
			keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
			d.putSpecGate(t, "artifact-spec", 8)

			queued, published := d.deliver(t)
			if !reflect.DeepEqual(queued.CatchUp.Gates, []record.CatchUpGate{tc.queued}) {
				t.Fatalf("the queued catch-up states the gates %+v, want %+v: the row holds the record of its queueing", queued.CatchUp.Gates, tc.queued)
			}
			if len(published) != 1 {
				t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
			}
			want := record.CatchUpGate{Step: record.DesignStepSpec, Gated: true, Document: "dispatch://LEGION-1/spec", Artifact: "artifact-spec", Version: 8}
			if got := published[0].CatchUp.Gates; !reflect.DeepEqual(got, []record.CatchUpGate{want}) {
				t.Fatalf("the delivered catch-up states the gates %+v, want %+v: the architect is told the registration the "+
					"record holds when the notice is delivered, not the one it held when the row was queued", got, want)
			}
		})
	}
}

// An issue that joins the tree while the catch-up waits in the outbox is in the catch-up the
// architect reads: the delivery lists the tree as it stands then, and names the new issue among
// those that wait in accepting for the architect's acceptance.
func TestACatchUpListsAnIssueItsTreeGainedBeforeItsDelivery(t *testing.T) {
	t.Parallel()
	d := newCatchUpDelivery(t)
	keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
	root := "LEGION-1"
	putOutboxIssue(t, d.pool, d.records, record.Issue{Key: "LEGION-4", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: "Joined", Phase: phase.Accepting, Generation: 1, Status: "in_progress"})

	queued, published := d.deliver(t)
	if slices.ContainsFunc(queued.CatchUp.Issues, func(issue record.CatchUpIssue) bool { return issue.Key == "LEGION-4" }) || slices.Contains(queued.CatchUp.Accepting, "LEGION-4") {
		t.Fatalf("the queued catch-up already names LEGION-4 (%+v, accepting %v): the fixture adds it after the queueing", queued.CatchUp.Issues, queued.CatchUp.Accepting)
	}
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
	}
	delivered := published[0]
	want := record.CatchUpIssue{Key: "LEGION-4", Parent: root, Title: "Joined", Phase: phase.Accepting, Status: "in_progress"}
	if !slices.Contains(delivered.CatchUp.Issues, want) {
		t.Fatalf("the delivered catch-up lists %+v, want it to list %+v: the tree is the one the record holds at the delivery", delivered.CatchUp.Issues, want)
	}
	if !slices.Contains(delivered.CatchUp.Accepting, "LEGION-4") {
		t.Fatalf("the delivered catch-up's accepting is %v, want it to name LEGION-4 waiting for the architect's acceptance", delivered.CatchUp.Accepting)
	}
}

// The facts of what the architect's last process ended, which the ready of a relaunch carried
// into its catch-up (workflow.QueueCatchUp's relaunch, dispatch://INFRA-3276 R3), stay on the
// notice unchanged while the delivery composes the tree again: they say what ended before the
// launch, which no later read of the record restates, while the tree after them is the record at
// the delivery (dispatch://INFRA-2819). The row keeps the facts for that (record.Notice's
// Relaunch), and the publish carries them, so a re-held copy, which carries only what the publish
// carried, keeps them for its own delivery.
func TestACatchUpKeepsTheRelaunchFactsItWasQueuedWithWhenItIsDelivered(t *testing.T) {
	t.Parallel()
	relaunch := texts.RelaunchFacts{Cause: "the process died: gone", Stopped: []string{"subagent"}}
	d := newCatchUpDelivery(t)
	d.write(t, "queue the relaunched architect's catch-up", func(ctx context.Context, tx pgx.Tx) error {
		root, err := d.records.Issue(ctx, tx, "LEGION-1")
		if err != nil || root == nil {
			return fmt.Errorf("read LEGION-1: %w", err)
		}
		return workflow.QueueCatchUp(ctx, tx, d.records, config.DesignGateRootIssues.Steps(), *root, 1, &relaunch, d.now)
	})
	root := "LEGION-1"
	putOutboxIssue(t, d.pool, d.records, record.Issue{Key: "LEGION-4", Repo: "acme/widgets", DefaultBranch: "main", GitHubRepo: "acme/widgets",
		Project: "LEGION", Tree: root, Parent: &root, Title: "Joined", Phase: phase.Accepting, Generation: 1, Status: "in_progress"})

	queued, published := d.deliver(t)
	if !reflect.DeepEqual(queued.Relaunch, &relaunch) {
		t.Fatalf("the queued catch-up holds the relaunch facts %+v, want it to keep %+v", queued.Relaunch, relaunch)
	}
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
	}
	delivered := published[0]
	if delivered.Issue != root || !slices.Contains(delivered.CatchUp.Accepting, "LEGION-4") {
		t.Fatalf("the delivered catch-up is of %q and its accepting is %v, want it of %s, the tree as the delivery reads it, naming LEGION-4", delivered.Issue, delivered.CatchUp.Accepting, root)
	}
	if !reflect.DeepEqual(delivered.Relaunch, &relaunch) {
		t.Fatalf("the delivered catch-up carries the relaunch facts %+v, want %+v for a re-held copy to keep", delivered.Relaunch, relaunch)
	}
	if queued.CatchUp.Relaunch != "" || delivered.CatchUp.Relaunch != "" {
		t.Fatalf("the catch-up holds the sentence %q (delivered %q), want none: this release writes the facts in relaunch and never an earlier release's key",
			queued.CatchUp.Relaunch, delivered.CatchUp.Relaunch)
	}
}

// A catch-up row that an earlier release queued with a relaunch sentence carries the sentence of
// what the architect's last process ended twice: in front of its reason, which that release
// composed again at each delivery as the sentence, a blank line and its prose of the tree, and in
// the catch-up itself (catch_up.relaunch), with no relaunch facts beside it. Such a row can still
// be queued when this release starts: it decodes (the outbox refuses a key it does not know, and a
// row it refuses fails every read of the project's state that passes it and the release of every
// notice of its architect), and it is delivered once, with no reason and the sentence where the row
// holds it, in catch_up.relaunch, and the fields stating the tree as the delivery reads it, never
// the prose of the tree the row was queued with. The row itself keeps the reason and the key.
func TestACatchUpRowAnEarlierReleaseQueuedWithItsRelaunchSentenceIsPublishedWithNoReasonAndTheSentenceInItsRelaunch(t *testing.T) {
	t.Parallel()
	const prose = "the spec of LEGION-1 stands at version 7"
	for _, tc := range []struct {
		name     string
		sentence string
		prose    string
	}{
		{name: "a short sentence", sentence: "Your previous process ended because the process died: gone. The subagent that you started stopped with that process.", prose: prose},
		{name: "a long sentence", sentence: "Your previous process ended because " + strings.Repeat("the process died. ", 300), prose: prose},
		{name: "a reason that is the sentence alone", sentence: "Your previous process ended because the process died: gone."},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newCatchUpDelivery(t)
			reason := tc.sentence
			if tc.prose != "" {
				reason += "\n\n" + tc.prose
			}
			row := queueAnEarlierReleasesCatchUp(t, d, reason, tc.sentence)
			decoded, err := record.DecodeOutboxPayload(row)
			if err != nil {
				t.Fatalf("an earlier release's catch-up row does not decode: %v", err)
			}
			if notice, ok := decoded.(record.Notice); !ok || notice.CatchUp == nil || notice.CatchUp.Relaunch != tc.sentence || notice.Relaunch != nil {
				t.Fatalf("an earlier release's catch-up row decodes as %+v, want the sentence in catch_up.relaunch and no relaunch facts", decoded)
			}

			_, published := d.deliver(t)
			// The delivery leaves the row as it found it (the lane finishes it after the run): the row
			// the store holds after the run still carries the reason an earlier release queued and
			// catch_up.relaunch whole.
			rows := catchUpRows(t, d.pool, "LEGION-1")
			if len(rows) != 1 {
				t.Fatalf("%d catch-ups of LEGION-1 in the outbox after the delivery, want an earlier release's row still queued", len(rows))
			}
			stored, err := record.DecodeOutboxPayload(rows[0])
			if err != nil {
				t.Fatalf("an earlier release's catch-up row does not decode after the delivery: %v", err)
			}
			if notice, ok := stored.(record.Notice); !ok || notice.CatchUp == nil || notice.CatchUp.Relaunch != tc.sentence || notice.Reason != reason {
				t.Fatalf("the row holds %+v after the delivery, want the sentence of %d characters in catch_up.relaunch and the reason as an earlier release queued it", stored, len(tc.sentence))
			}
			if len(published) != 1 {
				t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
			}
			requireTold(t, "an earlier release's catch-up", published[0], tc.sentence, prose)
			want := []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Unregistered: true, Document: "dispatch://LEGION-1/spec"}}
			if got := published[0].CatchUp.Gates; !reflect.DeepEqual(got, want) {
				t.Fatalf("the published catch-up states the gates %+v, want %+v as the delivery reads them", got, want)
			}
		})
	}
}

// A catch-up row that an earlier release queued with no relaunch sentence (a launch that no let-go
// of the architect's process preceded, and every catch-up of the tree's owed work or of kept
// decisions handed over) holds the prose of the tree as its reason alone, as the tree stood when
// that release queued it, and no catch_up.relaunch. That release's delivery composed that reason
// again each time, so what the row holds is not what that release published. This release's
// catch-up holds no reason, so the row is delivered with none and with no catch_up.relaunch, the
// fields stating the tree as the delivery reads it, and the row keeps the reason it was queued
// with. A listener's report of a publish of such a row is told the same when it is re-held,
// whether this release published it or an earlier release did, with the tree's prose as its
// reason and no key: the prose is no relaunch sentence.
func TestACatchUpRowAnEarlierReleaseQueuedWithNoRelaunchSentenceIsToldWithNoReasonAndNoRelaunchWhetherHeldOnceOrAgain(t *testing.T) {
	t.Parallel()
	const prose = "the spec of LEGION-1 stands at version 7"
	t.Run("delivered", func(t *testing.T) {
		d := newCatchUpDelivery(t)
		row := queueAnEarlierReleasesCatchUp(t, d, prose, "")
		decoded, err := record.DecodeOutboxPayload(row)
		if err != nil {
			t.Fatalf("an earlier release's catch-up row does not decode: %v", err)
		}
		if notice, ok := decoded.(record.Notice); !ok || notice.CatchUp == nil || notice.CatchUp.Relaunch != "" || notice.Relaunch != nil || notice.Reason != prose {
			t.Fatalf("an earlier release's catch-up row decodes as %+v, want the tree's prose as the reason, no catch_up.relaunch and no relaunch facts", decoded)
		}

		_, published := d.deliver(t)
		if len(published) != 1 {
			t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
		}
		requireTold(t, "an earlier release's catch-up", published[0], "", prose)
		want := []record.CatchUpGate{{Step: record.DesignStepSpec, Gated: true, Unregistered: true, Document: "dispatch://LEGION-1/spec"}}
		if got := published[0].CatchUp.Gates; !reflect.DeepEqual(got, want) {
			t.Fatalf("the published catch-up states the gates %+v, want %+v as the delivery reads them", got, want)
		}
		rows := catchUpRows(t, d.pool, "LEGION-1")
		if len(rows) != 1 {
			t.Fatalf("%d catch-ups of LEGION-1 in the outbox after the delivery, want an earlier release's row still queued", len(rows))
		}
		stored, err := record.DecodeOutboxPayload(rows[0])
		if err != nil {
			t.Fatalf("an earlier release's catch-up row does not decode after the delivery: %v", err)
		}
		if notice, ok := stored.(record.Notice); !ok || notice.Reason != prose {
			t.Fatalf("the row holds %+v after the delivery, want the reason as an earlier release queued it", stored)
		}
	})
	for _, publish := range reportedPublishes("", prose) {
		t.Run("held again after "+publish.name, func(t *testing.T) {
			d := newCatchUpDelivery(t)
			queueAnEarlierReleasesCatchUp(t, d, prose, "")
			first, again := d.heldAgain(t, publish.reported)
			requireTold(t, "the first delivery", first, "", prose)
			requireTold(t, "the copy", again, "", prose)
		})
	}
}

// The copy that the listener's report of a failed forward re-holds (exceptionNotice) decodes the
// catch-up as it was published, and its own delivery tells it as the first delivery did: no
// reason, the relaunch sentence once in catch_up.relaunch, and none of the prose of the tree that
// the row of an earlier release was queued with. So it does whether the report is of the publish
// this release made of the row, which holds the sentence in the key and no reason, or of the one
// an earlier release made, which holds the sentence in front of the tree's prose as its reason
// beside the key.
func TestACatchUpRowAnEarlierReleaseQueuedWithItsRelaunchSentenceHeldAgainAfterItWasPublishedIsToldAsTheFirstTimeWas(t *testing.T) {
	t.Parallel()
	const sentence = "Your previous process ended because the process died: gone."
	const prose = "the spec of LEGION-1 stands at version 7"
	for _, publish := range reportedPublishes(sentence, prose) {
		t.Run(publish.name, func(t *testing.T) {
			d := newCatchUpDelivery(t)
			queueAnEarlierReleasesCatchUp(t, d, sentence+"\n\n"+prose, sentence)
			first, again := d.heldAgain(t, publish.reported)
			requireTold(t, "the first delivery", first, sentence, prose)
			requireTold(t, "the copy", again, sentence, prose)
		})
	}
}

// A catch-up goes out with no reason, whatever reason its row holds, and with catch_up.relaunch as
// the row holds it: the sentence of a row an earlier release queued, whether or not the reason
// starts with it, and no key where the row has none. Telling a notice that was told changes
// nothing, and the row's own payload is never changed.
func TestACatchUpIsToldWithNoReasonAndItsRelaunchSentenceAsTheRowHoldsIt(t *testing.T) {
	t.Parallel()
	const sentence = "Your previous process ended because the process died: gone."
	for _, tc := range []struct {
		name, reason, key string
	}{
		{name: "the reason starts with the sentence and goes on with the tree's prose", reason: sentence + "\n\nthe tree of LEGION-1", key: sentence},
		{name: "the reason is the sentence alone", reason: sentence, key: sentence},
		{name: "the reason does not carry it", reason: "the tree of LEGION-1", key: sentence},
		{name: "the reason carries it past its start", reason: "the tree of LEGION-1\n\n" + sentence, key: sentence},
		{name: "the row has a sentence and no reason", key: sentence},
		{name: "the row has no relaunch sentence and its reason is the tree's prose", reason: "the tree of LEGION-1"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			notice := record.Notice{Kind: texts.CatchUp, Role: claim.RoleArchitect, Reason: tc.reason,
				CatchUp: &record.CatchUp{Generation: 1, Launch: 1, Relaunch: tc.key}}
			told := (&recomposedCatchUp{}).told(notice)
			if told.Reason != "" || told.CatchUp.Relaunch != tc.key {
				t.Fatalf("the notice goes out with the reason %q and the key %q, want none and %q", told.Reason, told.CatchUp.Relaunch, tc.key)
			}
			if again := (&recomposedCatchUp{}).told(told); !reflect.DeepEqual(again, told) {
				t.Fatalf("the notice told twice is %+v, want %+v, as it was told once", again, told)
			}
			if notice.Reason != tc.reason || notice.CatchUp.Relaunch != tc.key {
				t.Fatalf("the row's own payload holds the reason %q and the key %q, want it unchanged", notice.Reason, notice.CatchUp.Relaunch)
			}
		})
	}
}

// requireTold fails unless published, a catch-up of an earlier release's row, is told as the
// architect reads it: no `reason` key, `catch_up.relaunch` holding relaunch and said once in the
// whole payload (no such key where relaunch is empty), and none of prose, which the row was queued
// with as the tree's account.
func requireTold(t *testing.T, what string, published record.Notice, relaunch, prose string) {
	t.Helper()
	encoded, err := json.Marshal(published)
	if err != nil {
		t.Fatalf("%s: encode the published catch-up: %v", what, err)
	}
	var wire struct {
		Reason  *string `json:"reason"`
		CatchUp struct {
			Relaunch *string `json:"relaunch"`
		} `json:"catch_up"`
	}
	if err := json.Unmarshal(encoded, &wire); err != nil {
		t.Fatalf("%s: decode %s: %v", what, encoded, err)
	}
	if wire.Reason != nil {
		t.Errorf("%s: the published catch-up carries the reason %q, want none: the fields state the tree", what, *wire.Reason)
	}
	switch got := wire.CatchUp.Relaunch; {
	case relaunch == "" && got != nil:
		t.Errorf("%s: the published catch-up carries catch_up.relaunch %q, want none", what, *got)
	case relaunch != "" && got == nil:
		t.Errorf("%s: the published catch-up carries no catch_up.relaunch, want %q", what, relaunch)
	case relaunch != "" && *got != relaunch:
		t.Errorf("%s: the published catch-up carries catch_up.relaunch %q, want %q", what, *got, relaunch)
	}
	if relaunch != "" && strings.Count(string(encoded), relaunch) != 1 {
		t.Errorf("%s: the published catch-up carries the sentence %d times, want once, in catch_up.relaunch", what, strings.Count(string(encoded), relaunch))
	}
	if strings.Contains(string(encoded), prose) {
		t.Errorf("%s: the published catch-up carries %q, the prose of the tree the row was queued with, want the fields alone to state the tree", what, prose)
	}
}

// publishOfARow is a publish of a catch-up row whose listener report is re-held: reported builds
// the notice the report carries from what this release's delivery published of the row.
type publishOfARow struct {
	name     string
	reported func(published record.Notice) record.Notice
}

// reportedPublishes are the two publishes of a catch-up row of an earlier release that a listener
// can report: this release's own, which the report carries as it was published, and the one an
// earlier release made of the row (anEarlierReleasesPublish). sentence is the row's relaunch
// sentence, "" for none.
func reportedPublishes(sentence, prose string) []publishOfARow {
	return []publishOfARow{
		{name: "this release's publish", reported: func(published record.Notice) record.Notice { return published }},
		{name: "an earlier release's publish", reported: func(published record.Notice) record.Notice {
			return anEarlierReleasesPublish(published, sentence, prose)
		}},
	}
}

// anEarlierReleasesPublish is this release's publish of a catch-up row as an earlier release
// published the row: with the reason that release composed again at each delivery (the relaunch
// sentence where the row has one, a blank line, and its prose of the tree), and catch_up.relaunch
// as the row held it.
func anEarlierReleasesPublish(published record.Notice, sentence, prose string) record.Notice {
	catchUp := *published.CatchUp
	catchUp.Relaunch = sentence
	published.CatchUp = &catchUp
	published.Reason = prose
	if sentence != "" {
		published.Reason = sentence + "\n\n" + prose
	}
	return published
}

// heldAgain delivers the one catch-up row of LEGION-1, which the lane then finishes; has the
// listener report as a failed forward the notice reported builds from what that delivery
// published, since a listener reports only after the lane has finished the row; re-holds it; and
// delivers the copy the re-hold queues. It returns what the first delivery published and what the
// copy published.
func (d *catchUpDelivery) heldAgain(t *testing.T, reported func(published record.Notice) record.Notice) (first, again record.Notice) {
	t.Helper()
	ctx := context.Background()
	leased, queued := leaseCatchUp(t, d.pool, d.records, "LEGION-1", d.now)
	if err := d.runner.notice(ctx, leased, queued); err != nil {
		t.Fatalf("deliver the catch-up: %v", err)
	}
	d.write(t, "finish the catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return d.records.FinishOutbox(ctx, tx, leased.ID, leased.LeaseToken)
	})
	delivered := d.publisher.published()
	if len(delivered) != 1 {
		t.Fatalf("the delivery published %d notices, want the one catch-up", len(delivered))
	}
	first = delivered[0].payload.(record.Notice)
	report := laneReport{"evt-exception", "receipt_timeout", architectTopic(t, "LEGION-1"), "catch-up on LEGION-1", reported(first), record.OutboxKey(leased.ID), "ses_stopped"}
	if err := d.runner.rehold(ctx, report.envelope(t)); err != nil {
		t.Fatalf("re-hold the published catch-up: %v", err)
	}
	held := catchUpRows(t, d.pool, "LEGION-1")
	if len(held) != 1 {
		t.Fatalf("%d catch-ups of LEGION-1 in the outbox after the re-hold, want the copy alone", len(held))
	}
	copyRow, copied := leaseCatchUpRow(t, d.pool, d.records, "LEGION-1", held[0].ID, d.now)
	if copied.ResendOf != leased.ID {
		t.Fatalf("the re-held copy is %+v, want a copy of row %d", copied, leased.ID)
	}
	if err := d.runner.notice(ctx, copyRow, copied); err != nil {
		t.Fatalf("deliver the copy: %v", err)
	}
	published := d.publisher.published()
	if len(published) != 2 {
		t.Fatalf("the two deliveries published %d notices, want the catch-up and its copy", len(published))
	}
	return first, published[1].payload.(record.Notice)
}

// queueAnEarlierReleasesCatchUp queues the catch-up of LEGION-1 as an earlier release's
// queueCatchUp wrote it: reason as the payload's reason, relaunch (where there is one) in
// catch_up.relaunch, no relaunch facts beside it, and no gate or issue, which the delivery states
// as it reads them. It returns the row.
func queueAnEarlierReleasesCatchUp(t *testing.T, d *catchUpDelivery, reason, relaunch string) record.OutboxRow {
	t.Helper()
	var generation uint64
	d.write(t, "read the root", func(ctx context.Context, tx pgx.Tx) error {
		root, err := d.records.Issue(ctx, tx, "LEGION-1")
		if err != nil || root == nil {
			return fmt.Errorf("read LEGION-1: %w", err)
		}
		generation = root.Generation
		return nil
	})
	catchUp := map[string]any{"generation": generation, "launch": 1, "gates": []any{}, "issues": []any{}}
	if relaunch != "" {
		catchUp["relaunch"] = relaunch
	}
	payload, err := json.Marshal(map[string]any{"kind": "catch-up", "role": "architect", "reason": reason, "catch_up": catchUp})
	if err != nil {
		t.Fatalf("write an earlier release's catch-up row: %v", err)
	}
	queuedAt := time.Date(2026, 11, 27, 9, 0, 0, 0, time.UTC)
	row := record.OutboxRow{Kind: record.OutboxKindNotice, Issue: "LEGION-1", Payload: payload, NextAt: queuedAt, CreatedAt: queuedAt}
	enqueueOutbox(t, d.pool, d.records, row)
	return row
}

// Whether a hand-over created the root at its generation (HandedOver) and whether its old root's
// gate came with it (Carried) are the record's at the delivery, as the gates and the issues are:
// they tell the architect whether its workers already run their phases and whether it registers a
// spec of its own, so a catch-up that stated them as they stood at its queueing would send it to
// decompose a tree that is already running, or to register a gate it carried. Each case moves one
// of them in the record (handed_over_roots, which workflow.TreeCatchUp reads) between the queueing
// and the delivery, at the root's own generation, so that nothing supersedes the row.
func TestACatchUpStatesTheHandOverItsRootRecordsWhenItIsDelivered(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name              string
		before, after     *record.HandedOverRoot
		queued, delivered record.CatchUpTree
	}{
		{name: "the root is handed over after the queueing",
			after:  &record.HandedOverRoot{Issue: "LEGION-1", Generation: 1},
			queued: record.CatchUpTree{}, delivered: record.CatchUpTree{HandedOver: true}},
		{name: "the handed-over root's gate is carried after the queueing",
			before: &record.HandedOverRoot{Issue: "LEGION-1", Generation: 1},
			after:  &record.HandedOverRoot{Issue: "LEGION-1", Generation: 1, GateCarried: true},
			queued: record.CatchUpTree{HandedOver: true}, delivered: record.CatchUpTree{HandedOver: true, Carried: true}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := newCatchUpDelivery(t)
			handOver := func(root *record.HandedOverRoot) {
				if root == nil {
					return
				}
				d.write(t, "record the hand-over of LEGION-1", func(ctx context.Context, tx pgx.Tx) error {
					return d.records.PutHandedOverRoot(ctx, tx, *root)
				})
			}
			handOver(tc.before)
			keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
			handOver(tc.after)

			queued, published := d.deliver(t)
			if queued.CatchUp.HandedOver != tc.queued.HandedOver || queued.CatchUp.Carried != tc.queued.Carried {
				t.Fatalf("the queued catch-up states handed over %t, carried %t, want %t, %t: the row holds the record of its queueing",
					queued.CatchUp.HandedOver, queued.CatchUp.Carried, tc.queued.HandedOver, tc.queued.Carried)
			}
			if len(published) != 1 {
				t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
			}
			got := published[0].CatchUp
			if got.HandedOver != tc.delivered.HandedOver || got.Carried != tc.delivered.Carried {
				t.Fatalf("the delivered catch-up states handed over %t, carried %t, want %t, %t: the architect is told the hand-over "+
					"the record holds when the notice is delivered, not the one it held when the row was queued",
					got.HandedOver, got.Carried, tc.delivered.HandedOver, tc.delivered.Carried)
			}
		})
	}
}

// A catch-up whose root advanced a generation between its queueing and its delivery is superseded
// (catchUpSuperseded): the re-admission's start writes the fresh one. The fence reads the row's
// generation, as the row holds it, against the root's now, before the delivery composes the tree
// again, so the recomposition, which states the root's generation now, cannot hide the advance.
// Nothing is published.
func TestACatchUpWhoseRootAdvancedAGenerationBeforeItsDeliveryIsStillSuperseded(t *testing.T) {
	t.Parallel()
	d := newCatchUpDelivery(t)
	keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
	d.write(t, "re-admit the root at generation 2", func(ctx context.Context, tx pgx.Tx) error {
		stored, err := d.records.Issue(ctx, tx, "LEGION-1")
		if err != nil {
			return err
		}
		stored.Generation = 2
		return d.records.PutIssue(ctx, tx, *stored)
	})

	queued, published := d.deliver(t)
	if queued.CatchUp.Generation != 1 {
		t.Fatalf("the queued catch-up is of generation %d, want 1", queued.CatchUp.Generation)
	}
	if len(published) != 0 {
		t.Fatalf("the delivery published %+v, want nothing: a newer catch-up supersedes the one queued at generation 1", published)
	}
}

// The decisions a catch-up's queueing named are the ones its delivery tells and settles. The
// queueing claimed them for its row (workflow.EnqueueNaming), and the publish forgets exactly what
// the row names (settleTold), so the delivery composes the tree again and tells Kept from the
// row's own, which names the same while no approval followed any of them. A decision kept after
// the queueing is no part of this telling: the catch-up does not name it, and it stays kept,
// unclaimed, for the architect's next start or catch-up to name.
func TestACatchUpPublishesAndSettlesTheKeptDecisionsItNamedWhenItWasQueued(t *testing.T) {
	t.Parallel()
	d := newCatchUpDelivery(t)
	named, later := "dispatch://LEGION-1/ask/ask-named", "dispatch://LEGION-1/ask/ask-later"
	keepDecision(t, d.pool, d.records, "LEGION-1", named, time.Date(2026, 10, 24, 9, 0, 0, 0, time.UTC))
	keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
	keepDecision(t, d.pool, d.records, "LEGION-1", later, time.Date(2026, 10, 24, 9, 5, 0, 0, time.UTC))

	queued, published := d.deliver(t)
	if refs := keptRefsOf(queued.CatchUp.Kept); !slices.Equal(refs, []string{named}) {
		t.Fatalf("the queued catch-up keeps the decisions %v (kept %+v), want %s alone", refs, queued.CatchUp.Kept, named)
	}
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
	}
	delivered := published[0].CatchUp
	mustTell(t, "the delivered catch-up", delivered, record.KeptApproval{}, named)
	if !reflect.DeepEqual(delivered.Kept, queued.CatchUp.Kept) {
		t.Fatalf("the delivered catch-up tells %+v, want what its row named, %+v: the row's queueing claimed that decision",
			delivered.Kept, queued.CatchUp.Kept)
	}
	if delivered.Launch != queued.CatchUp.Launch || delivered.Generation != queued.CatchUp.Generation {
		t.Fatalf("the delivered catch-up is of launch %d at generation %d, want the row's, launch %d at generation %d",
			delivered.Launch, delivered.Generation, queued.CatchUp.Launch, queued.CatchUp.Generation)
	}
	left := keptDecisions(t, d.pool, d.records, "LEGION-1")
	if len(left) != 1 || left[0].Ref != later || left[0].ClaimedBy != 0 {
		t.Fatalf("kept after the publish = %s, want %s alone, unclaimed: the publish forgets what its row named and nothing else", keptRefs(left), later)
	}
}

// A kept changes request a catch-up was queued naming, which the person's approval of that version
// followed while the row waited (on its wake pacing, or behind a failed forward), is not told by
// the catch-up the architect is delivered: its kept decisions are told again at the delivery from
// the row's Kept, each asked of the gates the delivery's own read holds
// (workflow.SupersedingApproval), as the tree beside it is. What the row claimed is still the row's
// to settle, so the row's Kept stays whole and the publish forgets that row as it would have. The
// control is the same row delivered with no approval, which tells the request.
func TestACatchUpDeliveredAfterAnApprovalNamesNoChangesRequestTheApprovalFollowed(t *testing.T) {
	t.Parallel()
	for _, approve := range []bool{true, false} {
		t.Run(fmt.Sprintf("approved before the delivery: %v", approve), func(t *testing.T) {
			d := newCatchUpDelivery(t)
			ref := "dispatch://LEGION-1/spec"
			requested := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
			d.putSpecGate(t, "artifact-1", 3)
			d.write(t, "keep the person's changes request", func(ctx context.Context, tx pgx.Tx) error {
				return d.records.AddParkedDecision(ctx, tx, record.ParkedDecision{Issue: "LEGION-1", Ref: ref,
					Decision: record.DecisionDesignChangesRequested, Actor: "user:alice", At: requested, Seq: 10})
			})
			keptCatchUp(t, d.pool, d.records, "LEGION-1", 1, d.now)
			if approve {
				version := 3
				d.write(t, "approve version 3", func(ctx context.Context, tx pgx.Tx) error {
					return d.records.PutGate(ctx, tx, record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: "artifact-1",
						LatestVersion: 3, ApprovedVersion: &version, ApprovedMark: record.EventMark{Seq: 12, At: requested.Add(time.Hour)}})
				})
			}
			queued, published := d.deliver(t)
			if refs := keptRefsOf(queued.CatchUp.Kept); !slices.Equal(refs, []string{ref}) {
				t.Fatalf("the queued catch-up keeps the decisions %v (kept %+v), want %s, which stood when it was queued", refs, queued.CatchUp.Kept, ref)
			}
			if len(published) != 1 {
				t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
			}
			var told []string
			if !approve {
				told = []string{ref}
			}
			mustTell(t, "the delivered catch-up", published[0].CatchUp, record.KeptApproval{}, told...)
			if left := keptDecisions(t, d.pool, d.records, "LEGION-1"); len(left) != 0 {
				t.Fatalf("kept after the publish = %s, want nothing: the publish forgets what its row claimed", keptRefs(left))
			}
		})
	}
}

// keptRefsOf is the Dispatch reference of each decision kept names, in its order.
func keptRefsOf(kept *record.KeptDecisions) []string {
	if kept == nil {
		return nil
	}
	refs := make([]string, 0, len(kept.Decisions))
	for _, decision := range kept.Decisions {
		refs = append(refs, decision.Ref)
	}
	return refs
}

// fillWindowApproved is the field a kept-decisions task names the kept approval (7, 8) with,
// fillWindowAsk the reference of the person's decision the fill window (fillWindow) keeps beside it.
const (
	fillWindowApproved = "\napproved: 7\n"
	fillWindowAsk      = "dispatch://LEGION-1/ask/ask-named"
)

// fillWindowLatest is the field that names version as the latest version of the kept approval's
// document in a kept-decisions task, which the architect requests approval of. It is the last
// field of the kept-decisions record, so the task ends with it and carries no newline after it.
func fillWindowLatest(version int) string {
	return fmt.Sprintf("\nlatest: %d", version)
}

// mustTell fails the test unless catchUp, as the architect is delivered it, tells the kept approval
// approval (the zero approval for none) and the decisions refs, in order, as fields of Kept, and
// writes none of them as the text an older daemon wrote (Decided).
func mustTell(t *testing.T, what string, catchUp *record.CatchUp, approval record.KeptApproval, refs ...string) {
	t.Helper()
	if catchUp.Decided != "" {
		t.Errorf("%s writes the text %q, want none: this daemon tells the decisions as fields of kept", what, catchUp.Decided)
	}
	var told record.KeptApproval
	if catchUp.Kept != nil {
		told = catchUp.Kept.KeptApproval
	}
	if got := keptRefsOf(catchUp.Kept); told != approval || !slices.Equal(got, refs) {
		t.Fatalf("%s tells the kept approval %+v and the decisions %v (kept %+v), want the approval %+v and the decisions %v",
			what, told, got, catchUp.Kept, approval, refs)
	}
}

// fillWindow is a catch-up of LEGION-1 that waits for its delivery in a fill window. It is queued
// before the new generation registers the step, so it names the pair (7, 8) beside a person's
// decision and claims both rows. The step then registers in hash mode on the person's approval of
// 7, which Dispatch reports current for version 8, and is told open; version 9 is written and owes
// its digest, which leaves the step told open while its gate reads closed. There the told standing
// alone withholds the approval (workflow.KeptApprovalWithheld). gate is the spec gate as last
// written.
type fillWindow struct {
	*catchUpDelivery
	pair record.KeptApproval
	gate record.DesignGate
}

// told is the pair as a catch-up carries it: the pair the store keeps, with the link to the
// document the approval is of, which the catch-up gives and the store does not keep
// (record.KeptApproval.Document).
func (w *fillWindow) told() record.KeptApproval {
	pair := w.pair
	pair.Document = "dispatch://LEGION-1/spec"
	return pair
}

func newFillWindow(t *testing.T) *fillWindow {
	t.Helper()
	ctx := context.Background()
	w := &fillWindow{catchUpDelivery: newCatchUpDelivery(t),
		pair: record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: 7, Latest: 8}}
	w.write(t, "keep the re-admission's approval", func(ctx context.Context, tx pgx.Tx) error {
		return w.records.KeepReadmittedApproval(ctx, tx, "LEGION-1", w.pair)
	})
	keepDecision(t, w.pool, w.records, "LEGION-1", fillWindowAsk, time.Date(2026, 11, 29, 9, 0, 0, 0, time.UTC))
	keptCatchUp(t, w.pool, w.records, "LEGION-1", 1, w.now)
	if row, kept := readKeptApproval(t, w.pool, "LEGION-1"); !kept || row.claimedBy == 0 {
		t.Fatalf("the kept approval after the queueing = %+v (kept %t), want its row claimed by the catch-up", row, kept)
	}
	// The step registers: Dispatch reports the approval of 7 current for version 8. No digest is
	// owed, so the write rule tells the step what the gate reads, open.
	w.gate = record.DesignGate{Issue: "LEGION-1", Step: record.DesignStepSpec, ArtifactID: w.pair.Artifact, LatestVersion: 8,
		ApprovedVersion: new(7), ApprovedMark: record.EventMark{Seq: 7}, Verdict: &record.GateVerdict{Version: 8, Current: true}}
	w.gate.ToldOpen = record.ToldOpenAfter(false, w.gate)
	if open, err := w.put(ctx, w.gate); err != nil || !record.GateOpen(open) || !record.ToldStanding(open) {
		t.Fatalf("the gate after the registration = %#v (%v), want it open on the approval of 7, and told open", open, err)
	}
	// Version 9 is written and owes its digest, which leaves the standing told as it was.
	told := record.ToldStanding(w.gate)
	w.gate.LatestVersion = 9
	w.gate.ToldOpen = record.ToldOpenAfter(told, w.gate)
	if window, err := w.put(ctx, w.gate); err != nil || record.GateOpen(window) || !record.ToldStanding(window) || !record.DigestOwed(window) {
		t.Fatalf("the gate after version 9 = %#v (%v), want it closed and told open while version 9 owes its digest", window, err)
	}
	return w
}

// put writes LEGION-1's spec gate, and returns it as the record holds it.
func (w *fillWindow) put(ctx context.Context, gate record.DesignGate) (record.DesignGate, error) {
	var gates map[record.DesignStep]record.DesignGate
	err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		if err := w.records.PutGate(ctx, tx, gate); err != nil {
			return err
		}
		var err error
		gates, err = w.records.GatesOf(ctx, tx, gate.Issue)
		return err
	})
	return gates[record.DesignStepSpec], err
}

// digest writes the digest of version 9, which reports the approval of 7 not current: version 9
// owes no digest then, so the write rule tells the step what the gate reads, closed. It answers an
// error rather than failing the test, so that it can be the operation a publish runs
// (hookPublisher.hook).
func (w *fillWindow) digest(ctx context.Context) error {
	told := record.ToldStanding(w.gate)
	w.gate.Verdict = &record.GateVerdict{Version: 9, Current: false}
	w.gate.ToldOpen = record.ToldOpenAfter(told, w.gate)
	closed, err := w.put(ctx, w.gate)
	if err != nil {
		return fmt.Errorf("write the digest of version 9: %w", err)
	}
	if record.GateOpen(closed) || record.ToldStanding(closed) || record.DigestOwed(closed) {
		return fmt.Errorf("the gate after the digest of version 9 = %#v, want it closed and told closed", closed)
	}
	return nil
}

// keptUnclaimed fails the test unless the decision the catch-up named is forgotten and the kept
// approval's row stands as the pair (7, 8), claimed and held by nothing, after the settle; why says
// why the row stands.
func (w *fillWindow) keptUnclaimed(t *testing.T, why string) {
	t.Helper()
	if left := keptDecisions(t, w.pool, w.records, "LEGION-1"); len(left) != 0 {
		t.Fatalf("kept after the publish = %s, want nothing: the publish forgets the decision its text named", keptRefs(left))
	}
	want := keptApprovalRow{approved: w.pair.Approved, latest: w.pair.Latest}
	if row, kept := readKeptApproval(t, w.pool, "LEGION-1"); !kept || row != want {
		t.Fatalf("the kept approval after the settle = %+v (kept %t), want its row standing as %+v, claimed and held by nothing: %s",
			row, kept, want, why)
	}
}

// A catch-up that claimed the kept approval and is delivered in a fill window does not name it,
// and its row stays kept. The catch-up is queued before the new generation registers the step, so
// it names the pair (7, 8) beside a person's decision and claims both rows. The step then
// registers in hash mode on the person's approval of 7, which Dispatch reports current for version
// 8, and is told open; version 9 is written and owes its digest, which leaves the step told open
// while its gate reads closed (fillWindow). There the told standing alone withholds the approval
// (workflow.KeptApprovalWithheld): the delivery tells the person's decision and no approval, and
// the row's own Kept stays whole. The settle forgets the decision the catch-up told and leaves the
// approval's row standing, claimed and held by nothing (settleTold). The digest of version 9 then
// reports the approval not current and the step is told closed, and the next catch-up names the
// pair at version 9.
func TestACatchUpDeliveredInAFillWindowKeepsTheKeptApprovalItWithholds(t *testing.T) {
	t.Parallel()
	w := newFillWindow(t)

	queued, published := w.deliver(t)
	if queued.CatchUp.Kept == nil || queued.CatchUp.Kept.KeptApproval != w.told() {
		t.Fatalf("the queued catch-up keeps %+v, want the pair %+v", queued.CatchUp.Kept, w.told())
	}
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
	}
	mustTell(t, "the catch-up delivered in the fill window", published[0].CatchUp, record.KeptApproval{}, fillWindowAsk)
	w.keptUnclaimed(t, "the catch-up delivered did not tell it")

	if err := w.digest(context.Background()); err != nil {
		t.Fatal(err)
	}
	keptCatchUp(t, w.pool, w.records, "LEGION-1", 2, w.now)
	leased, next := leaseNewestCatchUp(t, w.pool, w.records, "LEGION-1", w.now)
	if next.CatchUp.Launch != 2 {
		t.Fatalf("the newest catch-up of LEGION-1 is of launch %d, want the one queued after the digest, of launch 2", next.CatchUp.Launch)
	}
	if next.CatchUp.Kept == nil || next.CatchUp.Kept.KeptApproval != w.told() {
		t.Fatalf("the next catch-up keeps %+v, want the pair as it was kept, %+v", next.CatchUp.Kept, w.told())
	}
	// A catch-up tells its kept decisions as the delivery reads them again, from Kept and the gates
	// as they stand then (readNoticeTree, workflow.CatchUpKept), and the first catch-up's row
	// stands beside this one until the architect confirms it, so it is read as the delivery tells
	// it: the digest settled version 9, so it tells the pair at version 9.
	_, _, recomposed, err := w.runner.readNoticeTree(context.Background(), leased, next)
	if err != nil {
		t.Fatalf("read the tree of the next catch-up: %v", err)
	}
	want := w.told()
	want.Latest = 9
	mustTell(t, "the next catch-up", recomposed.told(next).CatchUp, want)
	if recomposed.withheld {
		t.Fatal("the next catch-up withholds the kept approval, want it told: the step is told closed")
	}
}

// forwardStore is the listener as a repeat of a dedupe key meets it: the first publish under a key
// is the forward it stores for the architect's session, and every later publish under that key is
// answered from that stored forward, with nothing new sent (forwardRepeat,
// packages/envoy/cmd/listener/confirmed.go). answers is what each publish is answered, in turn,
// and nil once they run out, so an answer can be an error for a publish whose forward was stored,
// as a client timeout or a reset loses the listener's 200. Its role read is fakeRoleListener's.
type forwardStore struct {
	fakeRoleListener
	mu        sync.Mutex
	answers   []error
	stored    map[string]record.Notice
	publishes []record.Notice
}

func (l *forwardStore) Publish(_ context.Context, _, _ string, payload any, _ texts.Urgency, key string) (string, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	notice := payload.(record.Notice)
	l.publishes = append(l.publishes, notice)
	if _, repeat := l.stored[key]; !repeat {
		if l.stored == nil {
			l.stored = map[string]record.Notice{}
		}
		l.stored[key] = notice
	}
	if len(l.answers) == 0 {
		return "", nil
	}
	answer := l.answers[0]
	l.answers = l.answers[1:]
	return "", answer
}

func (l *forwardStore) PublishKept(ctx context.Context, topic, message string, payload any, urgency texts.Urgency, key string) (bool, error) {
	_, err := l.Publish(ctx, topic, message, payload, urgency, key)
	return false, err
}

// read is the notice the architect's session holds under key, the forward stored first, and
// whether there is one.
func (l *forwardStore) read(key string) (record.Notice, bool) {
	l.mu.Lock()
	defer l.mu.Unlock()
	notice, stored := l.stored[key]
	return notice, stored
}

// sent is every notice published to the listener, in order, repeats included.
func (l *forwardStore) sent() []record.Notice {
	l.mu.Lock()
	defer l.mu.Unlock()
	return slices.Clone(l.publishes)
}

// A catch-up whose first publish the listener stored, but whose answer the daemon lost, keeps the
// kept approval that publish withheld, although the retry the daemon sees answered names it. The
// catch-up is delivered in a fill window (fillWindow), so its text withholds the approval, and the
// listener answers that publish with an error after it stored the forward: the row retries, and
// nothing is told. Before the retry, the digest of version 9 reports the approval not current and
// the step is told closed, so the retry tells the pair at version 9. The
// listener answers that repeat of the key from the forward it stored, so the architect's session
// holds only the first text, which withheld the approval. The delivery marked the key withheld
// before that first publish (withheldKept), so the settle after the telling forgets the decision
// and leaves the approval's row standing, claimed and held by nothing, for the next start or ready
// to name (settleTold). A mark written with the telling would answer for the retry's text, which
// named the approval, and the settle would forget its row untold.
func TestACatchUpWhoseFirstAnswerIsLostKeepsTheKeptApprovalItsStoredForwardWithheld(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	w := newFillWindow(t)
	listener := &forwardStore{answers: []error{errors.New(`Post "http://listener/v1/publish": read: connection reset by peer`)}}
	w.runner.notices = listener

	leased, queued := leaseCatchUp(t, w.pool, w.records, "LEGION-1", w.now)
	_, key := queued.Published(leased.ID)
	lost := w.runner.notice(ctx, leased, queued)
	if lost == nil {
		t.Fatal("the delivery whose answer was lost finished, want it to fail so that the row retries")
	}
	stored, held := listener.read(key)
	if !held {
		t.Fatalf("the listener stored no forward under %s", key)
	}
	mustTell(t, "the forward the listener stored", stored.CatchUp, record.KeptApproval{}, fillWindowAsk)

	// The lane retries the row whose run failed, and the digest of version 9 settles the step
	// before the retry.
	w.write(t, "retry the catch-up", func(ctx context.Context, tx pgx.Tx) error {
		return w.records.RetryOutbox(ctx, tx, leased.ID, leased.LeaseToken, w.now, lost.Error(), nil)
	})
	if err := w.digest(ctx); err != nil {
		t.Fatal(err)
	}
	leased, queued = leaseCatchUp(t, w.pool, w.records, "LEGION-1", w.now)
	if err := w.runner.notice(ctx, leased, queued); err != nil {
		t.Fatalf("retry the catch-up: %v", err)
	}
	sent := listener.sent()
	if len(sent) != 2 {
		t.Fatalf("the listener was sent %d publishes, want the first and its retry", len(sent))
	}
	retried := w.told()
	retried.Latest = 9
	mustTell(t, "the retry the daemon saw answered", sent[1].CatchUp, retried, fillWindowAsk)
	w.keptUnclaimed(t, "the forward the session holds withheld it")
}

// A catch-up whose owed digest settles while its publish is in flight keeps the kept approval its
// text withheld. The catch-up is delivered in a fill window (fillWindow), so the attempt the daemon
// sees answered read the gates before the settle and withholds the approval. During the publish,
// the digest of version 9 reports the approval not current and the step is told closed, so the
// gates as the settle finds them are those of an approval the text named. The delivery marked the
// key withheld before the publish (withheldKept), and the settle reads that mark, not the gates:
// it forgets the decision the text named and leaves the approval's row standing, claimed and held
// by nothing (settleTold).
func TestACatchUpWhoseDigestSettlesDuringItsPublishKeepsTheKeptApprovalItWithheld(t *testing.T) {
	t.Parallel()
	w := newFillWindow(t)
	w.publisher.hook = func() error { return w.digest(context.Background()) }

	_, published := w.deliver(t)
	w.publisher.ranHook(t)
	if len(published) != 1 {
		t.Fatalf("the delivery published %d notices, want the one catch-up", len(published))
	}
	mustTell(t, "the catch-up published while its digest settled", published[0].CatchUp, record.KeptApproval{}, fillWindowAsk)
	w.keptUnclaimed(t, "the text delivered, read before the digest, did not name it")
}
