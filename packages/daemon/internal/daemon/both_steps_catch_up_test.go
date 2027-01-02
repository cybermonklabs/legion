package daemon

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/listenerwire"
	"github.com/sjawhar/legion/daemon/internal/api"
	"github.com/sjawhar/legion/daemon/internal/notify"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

var (
	bothSteps        = []record.DesignStep{record.DesignStepCriteria, record.DesignStepSpec}
	criteriaApproval = record.KeptApproval{Step: record.DesignStepCriteria, Artifact: "artifact-criteria", Approved: 7, Latest: 8}
	specApproval     = record.KeptApproval{Step: record.DesignStepSpec, Artifact: "artifact-spec", Approved: 7, Latest: 8}
)

type bothApprovals struct {
	*publishedCatchUp
	read []record.DesignStep
}

func approvedOlder(root string, owed record.KeptApproval) record.DesignGate {
	return record.DesignGate{Issue: root, Step: owed.Step, ArtifactID: owed.Artifact, LatestVersion: owed.Latest, ApprovedVersion: new(owed.Approved),
		ApprovedMark: record.EventMark{Seq: int64(owed.Approved)}}
}

func unclassifiedGate(root string, owed record.KeptApproval) record.DesignGate {
	gate := openedByADigest(root, owed)
	gate.LatestVersion++
	gate.ToldOpen = record.ToldOpenAfter(record.ToldStanding(gate), gate)
	return gate
}

func openedByADigest(root string, owed record.KeptApproval) record.DesignGate {
	gate := approvedOlder(root, owed)
	gate.Verdict = &record.GateVerdict{Version: owed.Latest, Current: true}
	gate.ToldOpen = record.ToldOpenAfter(false, gate)
	return gate
}

func newBothApprovals(t *testing.T, criteria record.DesignGate) *bothApprovals {
	t.Helper()
	return newKeptApprovals(t, criteria, criteriaApproval, specApproval)
}

func newKeptApprovals(t *testing.T, criteria record.DesignGate, kept ...record.KeptApproval) *bothApprovals {
	t.Helper()
	c := &bothApprovals{publishedCatchUp: &publishedCatchUp{storedNoticeRig: newStoredNoticeRig(t)}}
	c.root(phase.Implementing, "in_progress")
	c.gates(bothSteps...)
	c.runner.gatedSteps = bothSteps
	c.write("register both gates, keep both approvals and queue the catch-up", func(ctx context.Context, tx pgx.Tx) error {
		for _, gate := range []record.DesignGate{criteria, approvedOlder("INFRA-12", specApproval)} {
			if err := c.runner.records.PutGate(ctx, tx, gate); err != nil {
				return err
			}
		}
		for _, owed := range kept {
			if err := c.runner.records.KeepReadmittedApproval(ctx, tx, "INFRA-12", owed); err != nil {
				return err
			}
		}
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
	return c
}

func (c *bothApprovals) names(want record.KeptApproval) {
	c.t.Helper()
	c.queuedOne()
	if named := c.notice.CatchUp.Kept; named == nil || named.KeptApproval != want {
		c.t.Fatalf("the queued catch-up names %+v, want the approval %+v", named, want)
	}
}

func (c *bothApprovals) reads() {
	c.t.Helper()
	c.sends(notify.Published{}, nil)
	c.read = append(c.read, c.notice.CatchUp.Kept.Step)
}

func (c *bothApprovals) owesSteps(want ...record.DesignStep) {
	c.t.Helper()
	rows, err := c.pool.Query(c.t.Context(), "select step from kept_approvals where issue = 'INFRA-12' order by step")
	if err != nil {
		c.t.Fatalf("read the approvals owed: %v", err)
	}
	owed, err := pgx.CollectRows(rows, pgx.RowTo[record.DesignStep])
	if err != nil {
		c.t.Fatalf("read the approvals owed: %v", err)
	}
	if !slices.Equal(owed, want) {
		c.t.Fatalf("the approvals owed are those of %q, want %q", owed, want)
	}
}

func (c *bothApprovals) drained(want ...record.DesignStep) {
	c.t.Helper()
	c.row = record.OutboxRow{}
	for range 6 {
		if len(catchUpRows(c.t, c.pool, "INFRA-12")) == 0 {
			break
		}
		c.queuedOne()
		if c.notice.CatchUp.Kept == nil {
			c.t.Fatalf("the queued catch-up of row %d names nothing", c.row.ID)
		}
		c.reads()
	}
	if left := catchUpRows(c.t, c.pool, "INFRA-12"); len(left) != 0 {
		c.t.Fatalf("%d catch-ups are still queued after %q were read", len(left), c.read)
	}
	if !slices.Equal(c.read, want) {
		c.t.Fatalf("the architect read the approvals of %q, want %q", c.read, want)
	}
	c.owesSteps()
}

func (c *bothApprovals) readsTheSpecBeforeTheWithheldCriteria() {
	c.t.Helper()
	c.names(specApproval)
	c.reads()
	c.owesSteps(record.DesignStepCriteria)
	if queued := slices.DeleteFunc(catchUpRows(c.t, c.pool, "INFRA-12"), func(row record.OutboxRow) bool { return row.ID == c.row.ID }); len(queued) != 0 {
		c.t.Fatalf("%d catch-ups are queued while the approval left is withheld, want none", len(queued))
	}
	c.write("close the criteria's gate and queue what is owed", func(ctx context.Context, tx pgx.Tx) error {
		if err := c.runner.records.PutGate(ctx, tx, approvedOlder("INFRA-12", criteriaApproval)); err != nil {
			return err
		}
		return c.runner.engine.CatchUpTheTreesOwed(ctx, tx, []string{"INFRA-12"}, c.clock)
	})
	c.drained(record.DesignStepSpec, record.DesignStepCriteria)
}

func TestBothKeptApprovalsReachTheArchitectOnce(t *testing.T) {
	t.Parallel()
	for _, tc := range []struct {
		name string
		run  func(t *testing.T)
	}{
		{"a new architect's start, then a catch-up", aStartTellsBothApprovalsAcrossARestart},
		{"a newer task replaces the start that a provider error took back", aReplacedStartLosesNoApproval},
		{"a newer task replaces a start whose approval cannot be told now", aReplacedStartQueuesNothingToTell},
		{"a newer task replaces a start whose take-back the store refused", aStartWhoseTakeBackTheStoreRefusedLosesNothingKept},
		{"the store goes on refusing the take-back of a start", aStartIsReplacedOnlyOnceTheStoreTakesItBack},
		{"what changed during the turn of a start that a provider error took back", aTakenBackStartRestoresNoOldApproval},
		{"a start of an earlier run that a provider error took back", aStartOfAnEarlierRunTellsWhatItHolds},
		{"a task launch that took a start over tells nothing kept", aTaskLaunchThatTookAStartOverTellsNothingKept},
		{"a start that an earlier release gave to a task launch", aStartThatAnEarlierReleaseGaveToALaunch},
		{"a start that an import marked tells what it holds", aStartThatAnImportMarkedTellsWhatItHolds},
		{"a start that no turn takes", aStartThatNoTurnTakesLosesNoApproval},
		{"a start of an earlier release that holds an approval it does not name", aStartThatHoldsAnApprovalItDoesNotNameLosesNone},
		{"an approval that a newer one replaced while a start held it", aReplacedApprovalThatAStartHeldIsNeverTold},
		{"each write that takes a task back", eachWriteThatTakesATaskBackRestoresItsApproval},
		{"the store that the daemon opens takes a task back", theStoreTheDaemonOpensRestoresAnApproval},
		{"an earlier release runs in between", anApprovalThatAnEarlierReleaseCannotKeepIsToldOnceTheDaemonIsBack},
		{"a start of the daemon while an approval is withheld", anApprovalThatCannotBeToldNowQueuesNothingAtAStart},
		{"an unread end restores one approval beside the other", anUnreadEndRestoresOneApprovalBesideTheOther},
		{"one catch-up after the other", func(t *testing.T) {
			c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
			c.names(criteriaApproval)
			c.reads()
			c.owesSteps(record.DesignStepSpec)
			c.names(specApproval)
			c.drained(record.DesignStepCriteria, record.DesignStepSpec)
		}},
		{"one catch-up after the other, and neither approval names a document", func(t *testing.T) {
			criteria, spec := criteriaApproval, specApproval
			criteria.Artifact, spec.Artifact = "", ""
			c := newKeptApprovals(t, approvedOlder("INFRA-12", criteriaApproval), criteria, spec)
			c.names(criteria)
			c.reads()
			c.owesSteps(record.DesignStepSpec)
			c.names(spec)
			c.drained(record.DesignStepCriteria, record.DesignStepSpec)
		}},
		{"a start, then a catch-up, and neither approval names a document", aStartAndACatchUpWithNoDocumentTellBoth},
		{"the daemon stops between the told mark and the settlement", func(t *testing.T) {
			c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
			c.names(criteriaApproval)
			c.publishedCatchUp.told()
			c.owesSteps(record.DesignStepCriteria, record.DesignStepSpec)
			c.settled()
			c.owesSteps(record.DesignStepSpec)
			c.drained(record.DesignStepSpec)
		}},
		{"the settlement runs twice", func(t *testing.T) {
			c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
			c.names(criteriaApproval)
			c.sendsUnfinished(notify.Published{}, nil)
			c.settled()
			c.names(specApproval)
			c.drained(record.DesignStepSpec)
		}},
		{"the first approval is withheld", func(t *testing.T) {
			c := newBothApprovals(t, unclassifiedGate("INFRA-12", criteriaApproval))
			c.readsTheSpecBeforeTheWithheldCriteria()
		}},
		{"the first approval is withheld once its catch-up is queued", func(t *testing.T) {
			c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
			c.names(criteriaApproval)
			c.write("open the criteria's gate on a version whose digest is not read", func(ctx context.Context, tx pgx.Tx) error {
				return c.runner.records.PutGate(ctx, tx, unclassifiedGate("INFRA-12", criteriaApproval))
			})
			c.sends(notify.Published{}, nil)
			c.owesSteps(record.DesignStepCriteria, record.DesignStepSpec)
			c.readsTheSpecBeforeTheWithheldCriteria()
		}},
		{"both gates open before an approval is told", func(t *testing.T) {
			c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
			c.names(criteriaApproval)
			c.dropsTheQueued(c.row.ID)
			c.write("open both gates and queue what is owed", func(ctx context.Context, tx pgx.Tx) error {
				for _, owed := range []record.KeptApproval{criteriaApproval, specApproval} {
					if err := c.runner.records.PutGate(ctx, tx, openedByADigest("INFRA-12", owed)); err != nil {
						return err
					}
				}
				return c.runner.engine.CatchUpOnWhatTheTreeIsOwed(ctx, tx, "INFRA-12")
			})
			c.drained()
		}},
		{"the first catch-up expires unread once the second is queued", func(t *testing.T) {
			c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
			c.run(c.connect(), c.handler())
			c.names(criteriaApproval)
			c.sends(notify.Published{}, nil)
			c.ends(listenerwire.ReasonExpired)
			c.owesSteps(record.DesignStepCriteria, record.DesignStepSpec)
			c.drainedInAnyOrder()
		}},
		{"the first catch-up is refused once the second is queued", func(t *testing.T) {
			c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
			c.run(c.connect(), c.handler())
			c.names(criteriaApproval)
			c.sends(notify.Published{}, nil)
			c.ends(listenerwire.ReasonRecipientRefused)
			c.owesSteps(record.DesignStepCriteria, record.DesignStepSpec)
			c.names(specApproval)
			c.drained(record.DesignStepSpec, record.DesignStepCriteria)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			tc.run(t)
		})
	}
}

type storedApproval struct {
	Step      record.DesignStep
	ClaimedBy int64
	Delivery  string
}

func (c *bothApprovals) custody() []storedApproval {
	c.t.Helper()
	rows, err := c.pool.Query(c.t.Context(), `select step, coalesce(claimed_by, 0), coalesce(held_by_delivery, '')
		from kept_approvals where issue = 'INFRA-12' order by step`)
	if err != nil {
		c.t.Fatalf("read the custody of the approvals: %v", err)
	}
	stored, err := pgx.CollectRows(rows, pgx.RowToStructByPos[storedApproval])
	if err != nil {
		c.t.Fatalf("read the custody of the approvals: %v", err)
	}
	return stored
}

func (c *bothApprovals) dropsTheQueued(id int64) {
	c.t.Helper()
	c.write("take the queued catch-up away", func(ctx context.Context, tx pgx.Tx) error {
		if _, err := c.runner.records.ReleaseKeptClaims(ctx, tx, id); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, "delete from outbox where id = $1", id)
		return err
	})
}

func (c *bothApprovals) endsAtItsNextSend(reason string) {
	c.t.Helper()
	c.runner.notices = &answeredSend{answer: func(outboxPublish) (notify.Published, error) {
		return notify.Published{}, &notify.EndedError{Reason: reason}
	}}
	var row record.OutboxRow
	c.write("lease the told catch-up for its next send", func(ctx context.Context, tx pgx.Tx) error {
		leased, claimed, err := c.runner.records.ClaimRow(ctx, tx, c.row.ID, c.clock.Add(time.Hour), time.Minute)
		if err == nil && !claimed {
			return fmt.Errorf("outbox row %d was not claimed", c.row.ID)
		}
		row = leased
		return err
	})
	if err := c.runner.notice(c.t.Context(), row, c.notice); err != nil {
		c.t.Fatalf("send the told catch-up again: %v", err)
	}
	c.finished()
}

func anUnreadEndRestoresOneApprovalBesideTheOther(t *testing.T) {
	const answer, stored = "the answer to its next send", "a stored notice"
	for _, reason := range []string{listenerwire.ReasonExpired, listenerwire.ReasonRecipientRefused} {
		for route, tell := range map[string]func(c *bothApprovals) (end func()){
			answer: func(c *bothApprovals) func() {
				c.tellsAndStops()
				return func() { c.endsAtItsNextSend(reason) }
			},
			stored: func(c *bothApprovals) func() {
				c.run(c.connect(), c.handler())
				c.sends(notify.Published{}, nil)
				return func() { c.ends(reason) }
			},
		} {
			for _, other := range []string{"stored", "claimed", "held"} {
				t.Run(reason+" by "+route+", the spec's approval "+other, func(t *testing.T) {
					t.Parallel()
					c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
					c.names(criteriaApproval)
					end := tell(c)
					queued := slices.DeleteFunc(catchUpRows(t, c.pool, "INFRA-12"), func(row record.OutboxRow) bool { return row.ID == c.row.ID })
					if len(queued) != 1 {
						t.Fatalf("%d catch-ups are queued once the criteria's approval was told, want the spec's", len(queued))
					}
					spec := storedApproval{Step: record.DesignStepSpec, ClaimedBy: queued[0].ID}
					switch other {
					case "stored":
						c.dropsTheQueued(queued[0].ID)
						spec.ClaimedBy = 0
					case "held":
						c.dropsTheQueued(queued[0].ID)
						spec = storedApproval{Step: record.DesignStepSpec, Delivery: c.startHolds().Delivery}
					}
					if got := c.custody(); !slices.Equal(got, []storedApproval{spec}) {
						t.Fatalf("the approvals before the unread end = %+v, want %+v alone", got, spec)
					}
					end()
					criteria := storedApproval{Step: record.DesignStepCriteria}
					left := catchUpRows(t, c.pool, "INFRA-12")
					if reason == listenerwire.ReasonExpired && route == stored {
						c.row = record.OutboxRow{}
						c.names(criteriaApproval)
						criteria.ClaimedBy = c.row.ID
						if other == "claimed" {
							spec.ClaimedBy = 0
						}
					} else if want := map[string]int{"claimed": 1}[other]; len(left) != want {
						t.Fatalf("%d catch-ups are queued after the end, want %d: only an expired stored notice queues one", len(left), want)
					}
					if got, want := c.custody(), []storedApproval{criteria, spec}; !slices.Equal(got, want) {
						t.Fatalf("the approvals after the unread end = %+v, want the criteria's back and the spec's untouched: %+v", got, want)
					}
				})
			}
		}
	}
}

func (c *bothApprovals) drainedInAnyOrder() {
	c.t.Helper()
	c.queuedOne()
	first := c.notice.CatchUp.Kept
	if first == nil || first.Approved == 0 {
		c.t.Fatalf("the catch-up queued once the first expired names %+v, want one of the two approvals", first)
	}
	if first.Step == record.DesignStepSpec {
		c.drained(record.DesignStepSpec, record.DesignStepCriteria)
		return
	}
	c.drained(record.DesignStepCriteria, record.DesignStepSpec)
}

func (r *mainPathRig) catchUpApprovals() []record.KeptApproval {
	r.t.Helper()
	var named []record.KeptApproval
	for _, row := range catchUpRows(r.t, r.pool, r.key) {
		payload, err := record.DecodeOutboxPayload(row)
		if err != nil {
			r.t.Fatalf("decode the catch-up of row %d: %v", row.ID, err)
		}
		catchUp := payload.(record.Notice).CatchUp
		if catchUp.Kept == nil || catchUp.Kept.Approved == 0 {
			continue
		}
		if !strings.Contains(catchUp.Decided, "A person approved version") {
			r.t.Fatalf("the catch-up of row %d claims the approval %+v and says %q", row.ID, catchUp.Kept.KeptApproval, catchUp.Decided)
		}
		named = append(named, catchUp.Kept.KeptApproval)
	}
	return named
}

func (c *bothApprovals) starts() {
	c.t.Helper()
	w := &workflowRuntime{pool: c.pool, records: projectRecords{Store: c.runner.records, project: storedNoticeProject}, projectID: "infra",
		dispatchProject: storedNoticeProject, gatedSteps: bothSteps, log: c.runner.log, engine: c.runner.engine}
	if err := w.recordBoot(c.t.Context(), c.sup.store, stateTestRun, api.Settings{}); err != nil {
		c.t.Fatalf("start the daemon: %v", err)
	}
}

func anApprovalThatAnEarlierReleaseCannotKeepIsToldOnceTheDaemonIsBack(t *testing.T) {
	c := newBothApprovals(t, approvedOlder("INFRA-12", criteriaApproval))
	c.starts()
	newer := specApproval
	newer.Approved, newer.Latest = 8, 9
	c.write("an earlier release starts, drops the queued catch-ups and keeps a newer approval of the spec", func(ctx context.Context, tx pgx.Tx) error {
		if err := c.runner.records.PutGate(ctx, tx, approvedOlder("INFRA-12", newer)); err != nil {
			return err
		}
		_, err := tx.Exec(ctx, `insert into daemon_boot (project, started_at) values ('INFRA', now());
			delete from outbox where issue = 'INFRA-12' and kind = 'notice';
			update readmitted_approvals set approved_version = 8, latest_version = 9 where issue = 'INFRA-12' and step = 'spec'`)
		return err
	})
	if left := catchUpRows(t, c.pool, "INFRA-12"); len(left) != 0 {
		t.Fatalf("%d catch-ups are queued while the earlier release runs, want none", len(left))
	}
	c.starts()
	c.drained(bothSteps...)
	if told := c.notice.CatchUp.Kept.KeptApproval; told != newer {
		t.Fatalf("the last catch-up told %+v, want the approval that the earlier release kept: %+v", told, newer)
	}
	c.starts()
	c.drained(bothSteps...)
}

func anApprovalThatCannotBeToldNowQueuesNothingAtAStart(t *testing.T) {
	c := newBothApprovals(t, unclassifiedGate("INFRA-12", criteriaApproval))
	c.names(specApproval)
	c.reads()
	c.starts()
	if queued := slices.DeleteFunc(catchUpRows(t, c.pool, "INFRA-12"), func(row record.OutboxRow) bool { return row.ID == c.row.ID }); len(queued) != 0 {
		t.Fatalf("a start queued %d catch-ups while the approval left is withheld, want none", len(queued))
	}
	c.owesSteps(record.DesignStepCriteria)
}
