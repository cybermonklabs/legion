package daemon

import (
	"context"
	"fmt"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/platform/pg"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

// queueGatedStepsPublish queues the deployment's design-gate steps for the project's Dispatch
// row. The boot queues it rather than writing it, so a Dispatch that is down or has not got the
// route refuses no boot; the outbox's first sweep after attach runs the row.
//
// It queues at every boot, because the daemon stores no list it last published: the route writes
// only a difference (`gated_steps is distinct from`), so a boot on an unchanged list touches no
// row and appends no event. A row of the kind still in the outbox is replaced rather than left
// standing (EnqueueGatedSteps), so the queued row always carries this boot's list: the row can
// have waited there since a boot on a list the operator has changed since, and a restart loop
// still queues no second row.
func (w *workflowRuntime) queueGatedStepsPublish(ctx context.Context) error {
	publish := record.GatedStepsPublish{Project: w.dispatchProject, Steps: w.gatedSteps}
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.records.EnqueueGatedSteps(ctx, tx, publish, time.Now().UTC())
	}); err != nil {
		return fmt.Errorf("queue the gated-steps publish of %s: %w", w.dispatchProject, err)
	}
	return nil
}

// enqueueProjectController runs at boot and inside each controller mint or registration.
func (w *workflowRuntime) enqueueProjectController(ctx context.Context, tx pgx.Tx) error {
	return w.records.EnqueueProjectController(ctx, tx, w.dispatchProject, time.Now().UTC())
}

// queueRecordedGatesPublish queues one design-gates publication for each recorded issue that
// Dispatch does not show as done, an issue whose gates record no document among them, with its
// tree's evaluated gate (record.DesignGatesPublish.Open, TreeGate.Open over its root's rows; nil
// where the root is not recorded): the merge bot reads that verdict for every issue, so an issue
// with no document of its own still carries its tree's. Dispatch may not yet know a recorded
// gate, so this pass publishes it without waiting for its document set to change: a tree waiting
// on approval may otherwise never change that set. A boot that cannot write the rows fails the
// boot, as the project's gated-steps publication does.
//
// A done issue is left out (record.PublicationIssues reads a done root only for its rows):
// Dispatch names a gate while its issue is not done there (api.supersededApprovalGates), so a done
// issue's set is the one set Dispatch would never name, and a closed issue never comes back. An
// issue in `triage`, `icebox` or `backlog` is published, since Dispatch names its gate as it names
// a running one, and its tree answers for it the moment a person brings it back. The status read
// is dispatch_status, what Dispatch last showed, rather than status, which is what the daemon
// means by the issue.
//
// It queues at every boot, as the project's list does, because the daemon keeps no record of what
// it last published, so each boot does cost Dispatch one write for every unfinished issue: the
// enqueue's payload comparison (EnqueueDesignGates) matches only a row still waiting in the
// outbox, and a row the lane has delivered is gone. What it buys is a restart loop, where the
// rows of the boot before are still pending and a second boot queues no row beside them. A boot
// costs the record two queries — the issues to publish, then their gates — and one enqueue each.
// The lane is woken on commit (projectRecords), which before attach reaches nothing: the outbox's
// first sweep runs whatever this pass left.
//
// Each set says which of its rows hold their tree under this boot's steps (record.GateDocuments),
// so a boot on a `gates.design` the operator has changed since corrects what Dispatch holds, and
// a row still pending from an older daemon, whose set says nothing of it, takes this boot's set
// in its place (the enqueue writes a payload that differs).
//
// The same pass over the gates it holds queues one pending-basis seed (record.PendingBasisSeed)
// for each step of the project that waits, closed, on an ancestor's approval request
// (record.DesignGate.PendingOnBasis), whatever phase its root stands in, since the boot's catch-up
// reads no root in a phase of its tree (record.CatchesUp) and the ancestor's events may have come while
// the daemon was down or been dropped: each seed reads Dispatch's state of the ancestor's document
// and issue (readBasis), which the workflow judges by its one verdict (workflow's judgeBasisRead),
// so the person's approval of the version opens the step and a changes request, a newer version,
// the request's close or the ancestor's leave ends its wait. The seeds
// carry their roots' generations, which the pass reads once (record.ReadIssuesAndTreeRoots, the
// read the gate seeds below share) where any step waits so or any gate reads closed, and not at all
// otherwise, and run on each root's lifecycle lane once the outbox attaches. An issue Dispatch
// shows done is left out, as it is left out of the publication. A restart loop that queues a second
// seed beside one still waiting costs one more
// read of Dispatch: the seed's fact is the step, the request, the registration it reads for and
// what the read found, so it applies once.
//
// It queues as well one gate seed (record.GateSeed) for each registered step of a gated document
// that reads closed (record.GateOpen false), carried copies and steps pending on an ancestor's
// request among them, of each issue whose tree's root is in the workflow (record.InWorkflow), so
// a verdict the intake lost is read again from Dispatch. A boot
// after an earlier release's boot has queued the seed of every registered step already, open or
// closed (recordBoot), and this queues none beside one still
// pending. A gate open on the record is read before the starts it holds (the outbox's
// designGateStandsInDispatch), and a step no person approves (record.TakesStep) holds nothing.
// Which closed steps get a seed is the rule the reset's seeds follow too (record.EnqueueGateSeeds).
// The seeds read their issues' generations, and their roots' records, in the same read as the
// pending-basis seeds (record.ReadIssuesAndTreeRoots), and a seed still pending from the boot
// before is that read, so a restart loop queues none beside it (record.EnqueueGateSeed).
func (w *workflowRuntime) queueRecordedGatesPublish(ctx context.Context) error {
	now := time.Now().UTC()
	queued, seeded := 0, 0
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		all, err := w.records.PublicationIssues(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		keysOfAll := make([]string, 0, len(all))
		recorded := make(map[string]bool, len(all))
		for _, issue := range all {
			recorded[issue.Key] = issue.Key == issue.LifecycleTree()
			keysOfAll = append(keysOfAll, issue.Key)
		}
		gates, err := w.records.Gates(ctx, tx, keysOfAll)
		if err != nil {
			return err
		}
		var pending, closed []record.DesignGate
		var keys []string
		for _, item := range all {
			if item.DispatchStatus == record.DoneStatus {
				continue
			}
			issue := item.Key
			tree := item.LifecycleTree()
			var open *bool
			if recorded[tree] {
				open = new((record.TreeGate{Steps: w.gatedSteps, Rows: gates[tree]}).Open())
			}
			var holdingSteps []record.DesignStep
			if issue == tree {
				holdingSteps = w.gatedSteps
			}
			publish := record.DesignGatesPublish{Issue: issue, Gates: record.GateDocuments(holdingSteps, gates[issue]), Open: open}
			if err := w.records.EnqueueDesignGates(ctx, tx, publish, now); err != nil {
				return err
			}
			for _, gate := range gates[issue] {
				wanted := false
				if gate.PendingOnBasis() {
					pending, wanted = append(pending, gate), true
				}
				if !record.GateOpen(gate) {
					closed, wanted = append(closed, gate), true
				}
				if wanted {
					keys = append(keys, issue)
				}
			}
		}
		if len(keys) == 0 {
			return nil
		}
		issues, err := record.ReadIssuesAndTreeRoots(ctx, tx, w.records, w.dispatchProject, keys)
		if err != nil {
			return err
		}
		generations := make(map[string]uint64, len(issues))
		for key, issue := range issues {
			generations[key] = issue.Generation
		}
		if queued, err = queueBasisSeeds(ctx, w.records, tx, pending, generations, now); err != nil {
			return err
		}
		seeded, err = record.EnqueueGateSeeds(ctx, tx, w.records, w.gatedSteps, closed, issues, now)
		return err
	}); err != nil {
		return fmt.Errorf("queue the recorded design-gates publications, pending-basis seeds and gate seeds of %s: %w", w.dispatchProject, err)
	}
	if queued > 0 {
		w.log.Info("legion workflow boot queued a pending-basis seed for each step waiting on an ancestor's request", "steps", queued)
	}
	if seeded > 0 {
		w.log.Info("legion workflow boot queued a gate seed for each closed step of a gated document in a tree in the workflow", "steps", seeded)
	}
	return nil
}

// queueBasisSeeds queues, in tx through records, the seed that reads Dispatch again for each of
// gates that rests on an ancestor's document: a pending-basis seed (record.PendingBasisSeedOf) for a
// step that waits, closed, on the ancestor's open approval request, which the person's approval
// opens and a changes request, a newer version, the request's close or the ancestor's leave ends;
// and a gate seed (record.GateSeed) at the step's latest version for a step that stands open on the
// ancestor's approval, which reads the root's own document as ever and the ancestor's reviews of
// the version the basis names, so a changes request on it reaches the root's architect and the step
// stays open. Each seed carries its root's generation (generations); a gate whose issue has none
// there, or that rests on nothing, is left out. It answers how many seeds it queued. The boot
// hands it the steps that wait on a request (queueRecordedGatesPublish), the controller tick every
// step that rests on an issue of another project (queueBasisSeedsOfOtherProjects), and the outbox
// the steps waiting on the issue of a set-back it finishes without writing under a person's
// accepting move (the outbox's finishUnwritten).
func queueBasisSeeds(ctx context.Context, records record.Store, tx pgx.Tx, gates []record.DesignGate, generations map[string]uint64, now time.Time) (int, error) {
	queued := 0
	for _, gate := range gates {
		generation, recorded := generations[gate.Issue]
		if !recorded {
			continue
		}
		seed, ok := basisSeedOf(gate, generation)
		if !ok {
			continue
		}
		row, err := record.NewOutboxRow(gate.Issue, seed, now)
		if err != nil {
			return queued, err
		}
		if err := records.Enqueue(ctx, tx, row); err != nil {
			return queued, err
		}
		queued++
	}
	return queued, nil
}

// basisSeedOf is the seed queueBasisSeeds queues for gate in its root's generation: a
// pending-basis seed for a step that waits on an ancestor's request, a gate seed at the step's
// latest version for one that stands open on an ancestor's approval, and false for one that rests
// on nothing.
func basisSeedOf(gate record.DesignGate, generation uint64) (record.OutboxPayload, bool) {
	switch {
	case gate.PendingOnBasis():
		return record.PendingBasisSeedOf(gate, generation), true
	case gate.OnBasis():
		return record.GateSeed{ArtifactID: gate.ArtifactID, Step: gate.Step.OrSpec(), Version: gate.LatestVersion, Generation: generation}, true
	default:
		return nil, false
	}
}

// queueBasisSeedsOfOtherProjects is the controller tick's read of every step of the project that
// rests on, or waits on, an issue of another project (record.Store.GatesOnBasisOfOtherProjects):
// the daemon drops every event of another project's issue, so nothing else tells such a step that
// the person approved the version it waits on or asked for changes on the version it stands open
// on. It queues one seed for each (queueBasisSeeds), so a pending step opens, and a changes request
// reaches the root's architect, within one controller wake interval, as a blocker of another
// project's close does (readObserved). It queues none for a step a seed of its kind still in the
// outbox reads (record.Store.QueuedSeedSteps), as one waiting out its backoff while Dispatch is
// down does, so the rows do not pile up on the roots' lanes, and none for a root out of the
// workflow or whose tree lingers (record.Stopped), whose tree runs nothing a seed could open or
// tell: its leave ended its steps' waits, and a re-admission keeps nothing of a basis. A read that
// fails is logged, and the next tick reads again.
func (w *workflowRuntime) queueBasisSeedsOfOtherProjects(ctx context.Context) {
	now := time.Now().UTC()
	queued := 0
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		gates, err := w.records.GatesOnBasisOfOtherProjects(ctx, tx, w.dispatchProject)
		if err != nil || len(gates) == 0 {
			return err
		}
		keys := make([]string, 0, len(gates))
		for _, gate := range gates {
			keys = append(keys, gate.Issue)
		}
		roots, err := w.records.IssuesOf(ctx, tx, w.dispatchProject, slices.Compact(keys))
		if err != nil {
			return err
		}
		generations := make(map[string]uint64, len(roots))
		for _, root := range roots {
			if !record.Stopped(root) {
				generations[root.Key] = root.Generation
			}
		}
		seeding, err := w.records.QueuedSeedSteps(ctx, tx, w.dispatchProject)
		if err != nil {
			return err
		}
		gates = slices.DeleteFunc(gates, func(gate record.DesignGate) bool {
			seed, ok := basisSeedOf(gate, 0)
			if !ok {
				return false
			}
			_, seeded := seeding[record.SeedStep{Issue: gate.Issue, Kind: seed.OutboxKind(), Step: gate.Step.OrSpec()}]
			return seeded
		})
		queued, err = queueBasisSeeds(ctx, w.records, tx, gates, generations, now)
		return err
	}); err != nil {
		w.log.Warn("the controller tick could not queue the seeds of the steps resting on an issue of another project; the next tick reads them again", "error", err)
		return
	}
	if queued > 0 {
		w.log.Info("the controller tick queued a seed for each step resting on an issue of another project", "steps", queued)
	}
}

// roleHoldersPublishWindow is how far back the boot looks for a claim change that a release
// before this one made and did not publish (queueRoleHoldersPublish): a claim whose last write is
// older and that does not hold its role is not read. The window bounds the boot's read.
// Each issue inside it costs the boot one outbox row and its lane one PUT, so a longer window
// costs a boot one more of each for every issue whose claims last changed inside the longer span.
const roleHoldersPublishWindow = 7 * 24 * time.Hour

// queueRoleHoldersPublish queues one role-holder publication for each issue of the project that has
// a claim that holds its role (supervise.HoldsRole), or a claim that changed in the last
// roleHoldersPublishWindow (RecentClaimIssues), in one transaction. Every claim write of this
// release that changes a holder queues its own publication in its own transaction (store's
// putClaim), so this pass recovers no change of this release. It publishes what a release that
// published nothing, or another set, left: a daemon that upgrades from such a release starts over
// sessions that Dispatch has never been told of, or, from a release that left a claim the idle
// release suspended out of the set, over such a claim whose role Dispatch no longer names, and a
// roll forward after a rollback to one finds the claims that release changed. A claim that release
// ended longer than roleHoldersPublishWindow before the roll forward stays listed on Dispatch
// until the next change of a claim on its issue. A boot that cannot write the rows fails the boot,
// as the design-gates pass does, and queueing rather than writing means a Dispatch that is down
// refuses no boot. The lane is woken on commit (enqueueRoleHolders), which before attach reaches
// nothing: the outbox's first sweep runs whatever this pass left.
func (w *workflowRuntime) queueRoleHoldersPublish(ctx context.Context) error {
	now := time.Now().UTC()
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		issues, err := w.records.RecentClaimIssues(ctx, tx, w.dispatchProject, now.Add(-roleHoldersPublishWindow), now)
		if err != nil {
			return err
		}
		for _, issue := range issues {
			if err := w.enqueueRoleHolders(ctx, tx, issue, now); err != nil {
				return err
			}
		}
		return nil
	}); err != nil {
		return fmt.Errorf("queue the role-holder publications of %s: %w", w.dispatchProject, err)
	}
	return nil
}

// roleHoldersChanged queues the publication of c's issue's role sessions for the ready route
// (api's Options.RoleHoldersChanged), before the claim takes a boot's or a role-regain's ready, in
// a transaction of its own, which owns the commit hook its write registers, so the board lane is
// woken once it commits; it queues none for an issue of another project (enqueueRoleHolders).
// An error is the route's to answer: it refuses the ready with 503, so no task goes first.
func (w *workflowRuntime) roleHoldersChanged(ctx context.Context, c supervise.Claim) error {
	if err := store.Transact(ctx, w.pool, func(ctx context.Context, tx pgx.Tx) error {
		return w.enqueueRoleHolders(ctx, tx, c.Issue, time.Now().UTC())
	}); err != nil {
		return fmt.Errorf("queue the role-holder publication of %s: %w", c.Issue, err)
	}
	return nil
}

// enqueueRoleHolders queues the publication of issue's role sessions in tx
// (store.EnqueueRoleHolders), and wakes the issue's board lane once tx commits, through the commit
// scope of ctx (store.Transact), which every caller opens. An issue of another project
// queues nothing and wakes nothing, since only that project's daemon runs a row keyed by its issue
// (claim.KeyOfProject). That is an ordinary path, not a fault: every ready of the operator's spawn
// of such an issue takes it, so it is passed over here, before the store, and logs nothing. The
// store's own refusal of such a key stands behind it for every other caller.
func (w *workflowRuntime) enqueueRoleHolders(ctx context.Context, tx pgx.Tx, issue string, nextAt time.Time) error {
	if !claim.KeyOfProject(w.dispatchProject, issue) {
		return nil
	}
	if _, err := store.EnqueueRoleHolders(ctx, tx, w.dispatchProject, issue, nextAt); err != nil {
		return err
	}
	pg.OnCommit(ctx, func() { w.wakeRoleHolders(issue) })
	return nil
}

// wakeRoleHolders wakes the board lane of issue, which runs the issue's role-holder publication:
// the wake the store calls once a claim write that queued the publication commits
// (store.Store.PublishRoleHolders), and the one enqueueRoleHolders registers.
func (w *workflowRuntime) wakeRoleHolders(issue string) {
	w.wakeOutbox(issue, record.OutboxKindRoleHoldersPublish)
}

// wakeClaimRelease wakes the claim lane of issue, which runs the release of the Dispatch claim a
// session the daemon left behind holds: the wake the store calls once a claim write that queued
// that release commits (store.Store.ReleaseLeftSessionClaims).
func (w *workflowRuntime) wakeClaimRelease(issue string) {
	w.wakeOutbox(issue, record.OutboxKindClaimRelease)
}
