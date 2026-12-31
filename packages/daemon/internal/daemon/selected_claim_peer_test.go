package daemon

import (
	"context"
	"fmt"
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/daemon/internal/api"
	"github.com/cybermonklabs/legion/packages/daemon/internal/claim"
	"github.com/cybermonklabs/legion/packages/daemon/internal/phase"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record"
	"github.com/cybermonklabs/legion/packages/daemon/internal/record/recordtest"
	"github.com/cybermonklabs/legion/packages/daemon/internal/store"
	"github.com/cybermonklabs/legion/packages/daemon/internal/supervise"
	"github.com/cybermonklabs/legion/packages/daemon/internal/testpg"
)

const (
	peerClaimRun   = "a4e1c7d2-5b36-4f98-9d0e-7c2b6f1a8e53"
	peerClaimIssue = "OTHER-12"
)

var (
	peerIssueImplementer  = taskAgent{"a", "implementer", claim.RoleImplementer, "legion-legion-other-12-implementer"}
	peerIssueImplementer2 = taskAgent{"b", "implementer-2", claim.RoleImplementer, "legion-legion-other-12-implementer-2"}
)

func startClaimPeer(t *testing.T, r *shownWorkerRig) *shownWorkerRig {
	t.Helper()
	claims, err := testpg.OpenStore(context.Background(), r.pool.Config().ConnString())
	if err != nil {
		t.Fatalf("open the peer daemon's store: %v", err)
	}
	t.Cleanup(claims.Close)
	records := record.NewStore()
	w := &workflowRuntime{pool: claims.Pool(), records: projectRecords{Store: records, project: "OTHER"},
		recordStore: records, projectID: "other", dispatchProject: "OTHER", now: r.clock.Now, log: quietLogger()}
	w.selectedClaims = installSelectedClaimPublication(claims, w.dispatchProject, w.projectID, w.clockNow)
	w.selectedClaims.worker = w
	if err := store.Transact(t.Context(), claims.Pool(), func(ctx context.Context, tx pgx.Tx) error {
		schema, err := claims.SchemaVersionTx(ctx, tx)
		if err != nil {
			return err
		}
		return w.queueStateBoot(ctx, tx, peerClaimRun, api.Settings{}, int64(schema), nil)
	}); err != nil {
		t.Fatalf("boot the peer daemon: %v", err)
	}
	publishRecordStates(w, peerClaimRun)
	return &shownWorkerRig{claims: claims, workflow: w}
}

func putPeerIssue(peer *shownWorkerRig, at phase.Phase, status string) workerUpdate {
	return peer.writeRecords(func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		issue := observedIssue(peerClaimIssue, peerClaimIssue, "", status, at)
		issue.Project = "OTHER"
		_, err := recordtest.SeedAt(ctx, tx, records, issue, at)
		return err
	})
}

func enterPeerIssue(peer *shownWorkerRig, agent taskAgent) workerUpdate {
	return peer.writeRecords(func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		open, err := records.OpenRuns(ctx, tx, []string{peerClaimIssue})
		if err != nil {
			return err
		}
		run, found := recordtest.RunOfRole(open, peerClaimIssue, agent.role)
		if !found {
			return fmt.Errorf("%s has no open run of its %s", peerClaimIssue, agent.role)
		}
		if _, _, err := records.EndRun(ctx, tx, run.Ref, ""); err != nil {
			return err
		}
		started, kept := observedAt, run.Kept
		kept.ID, kept.Agent, kept.StartedAt = uuid.NewString(), string(agent.token), &started
		entered, err := records.StartRun(ctx, tx, run.Ref.Task(), run.Ref.Place().TaskPlace(), record.RunStart{Claim: agent.token, StartedAt: started,
			Entry: record.RunEntry{Entry: 1}, Record: func(record.StepRef) record.StepRecord { return kept }})
		if err != nil {
			return err
		}
		return records.PutPhase(ctx, tx, record.PhaseRow{Issue: peerClaimIssue, Role: agent.role, Claim: agent.token,
			StepTask: entered.Ref.Task().String(), StepPlace: entered.Ref.Position()})
	})
}

func expectPeerWrite(t *testing.T, r *shownWorkerRig, name string, update workerUpdate, events int, phases []string, shown ...taskAgent) {
	t.Helper()
	r.write(t, name, update)
	read := r.read
	expectSelectedPresence(t, r.stateRig, &read, events, phases...)
	r.follow(t, name)
	r.agree(t, name, shown...)
}

func TestAPeerDaemonsIssueWriteMovesTheClaimThatAnotherLaneShows(t *testing.T) {
	t.Parallel()
	r := newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	peer := startClaimPeer(t, r)
	r.issue = peerClaimIssue
	r.write(t, "the peer's issue", putPeerIssue(peer, phase.Admitted, "in_progress"))
	r.write(t, "the queue of the claim on it", r.put(peerIssueImplementer, supervise.StateQueued))
	r.startFromTheObservedState(t)
	r.agree(t, "the queue of the claim on it", peerIssueImplementer)

	expectPeerWrite(t, r, "the peer's end of its issue", putPeerIssue(peer, phase.Done, "done"),
		1, []string{`OTHER-12 "unrecorded" -> null`})
	expectPeerWrite(t, r, "the peer's return of its issue", putPeerIssue(peer, phase.Admitted, "todo"),
		1, []string{`OTHER-12 null -> "unrecorded"`}, peerIssueImplementer)
}

func TestAPeerDaemonsStateRowCarriesTheRunOfTheLaneThatSendsIt(t *testing.T) {
	t.Parallel()
	r := newShownWorkerRig(t, taskImplementer)
	r.publish(t)
	peer := startClaimPeer(t, r)
	r.receive(t)
	r.write(t, "the peer's slot write", peer.writeRecords(func(ctx context.Context, tx pgx.Tx, records record.Store) error {
		return records.PutSlot(ctx, tx, record.Slot{Issue: r.issue, Index: 4, AdmittedAt: observedAt})
	}))
	r.drain(t)
	var changes []string
	for _, state := range statesPublished(t, r.publisher, r.read) {
		if state.message.Project != "LEGION" || state.message.Run != stateTestRun {
			t.Fatalf("the peer's slot write went out for project %q under run %q, want LEGION and its own run %s", state.message.Project, state.message.Run, stateTestRun)
		}
		for _, event := range state.events {
			for _, change := range event.Changes {
				changes = append(changes, fmt.Sprintf("%s %s %s -> %s", event.Issue, change.Field, change.Old, change.New))
			}
		}
	}
	if want := []string{"LEGION-404 slot null -> 4"}; !slices.Equal(changes, want) {
		t.Fatalf("the peer's slot write told %q, want %q", changes, want)
	}
}

func TestAPeerDaemonsWriteLeavesTheShownAgentToTheLanesOwnRecords(t *testing.T) {
	t.Parallel()

	t.Run("the lane's project records the issue", func(t *testing.T) {
		r := newShownWorkerRig(t, taskImplementer, taskImplementer2)
		r.publish(t)
		r.launchTasks(t, taskImplementer, taskImplementer2)
		peer := startClaimPeer(t, r)
		r.write(t, "implementer's turn", r.put(taskImplementer, supervise.StateWorking))
		r.write(t, "implementer-2's queue", r.put(taskImplementer2, supervise.StateQueued))
		r.write(t, "implementer-2's phase entry", r.enter(taskImplementer2, 1))
		r.startFromTheObservedState(t)
		r.agree(t, "implementer-2's phase entry", taskImplementer2)

		expectPeerWrite(t, r, "the turn of the peer's own implementer on the issue", func(ctx context.Context) error {
			token, err := claim.AgentToken("other", r.issue, "a")
			if err != nil {
				return err
			}
			_, err = peer.claims.PutClaim(ctx, supervise.Claim{Token: token, Project: "other", Tree: r.issue, Issue: r.issue,
				Role: claim.RoleImplementer, Generation: 1, Session: "ses-peer-implementer", State: supervise.StateWorking})
			return err
		}, 0, nil, taskImplementer2)
	})

	t.Run("the peer's project records the issue", func(t *testing.T) {
		r := newShownWorkerRig(t, taskImplementer)
		r.publish(t)
		peer := startClaimPeer(t, r)
		r.issue = peerClaimIssue
		r.write(t, "the peer's ended issue", putPeerIssue(peer, phase.Done, "done"))
		r.write(t, "implementer's queue", r.put(peerIssueImplementer, supervise.StateQueued))
		r.write(t, "implementer-2's turn", r.put(peerIssueImplementer2, supervise.StateWorking))
		r.startFromTheObservedState(t)
		r.agree(t, "implementer-2's turn", peerIssueImplementer2)

		expectPeerWrite(t, r, "the peer's return of its issue with a run of implementer-2",
			peer.together(putPeerIssue(peer, phase.Implementing, "in_progress"), enterPeerIssue(peer, peerIssueImplementer2)),
			1, nil, peerIssueImplementer)
	})
}
