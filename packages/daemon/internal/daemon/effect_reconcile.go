package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
)

const (
	effectAdopted     = "adopted"
	effectRunning     = "running"
	effectAbsent      = "absent"
	effectGone        = "gone"
	effectStopped     = "stopped"
	effectDeleted     = "deleted"
	effectReplacement = "replacement"
	effectPresent     = "present"
	effectRemoved     = "removed"
)

const (
	effectTeardownTargetUnknown = "teardown target unknown"
	effectReceiptUnreadable     = "receipt not readable"
)

const effectLane = "reconcile the upgrade's uncertain effects"

type effectBlockedIssues map[string]bool

type effectReconciler struct {
	store   *store.Store
	project string
	runtime runtime.Runtime
	log     *slog.Logger
}

type effectReading struct {
	outcome  string
	evidence map[string]string
	reason   string
	blocks   bool
}

func effectSettles(outcome string, evidence map[string]string) effectReading {
	return effectReading{outcome: outcome, evidence: evidence}
}

func effectPends(reason string) effectReading { return effectReading{reason: reason} }

type effectPass struct {
	owed map[int64]store.ReleaseObligation
}

func (s *supervision) reconcileEffects(ctx context.Context) effectBlockedIssues {
	if s.supervisor == nil || s.supervisor.store == nil {
		return nil
	}
	return effectReconciler{store: s.supervisor.store, project: s.supervisor.dispatchProject,
		runtime: s.runtime, log: s.log}.reconcile(ctx)
}

func withoutBlockedIssues(claims []supervise.Claim, blocked effectBlockedIssues) []supervise.Claim {
	if len(blocked) == 0 {
		return claims
	}
	return slices.DeleteFunc(slices.Clone(claims), func(c supervise.Claim) bool { return blocked[c.Issue] })
}

func (r effectReconciler) reconcile(ctx context.Context) effectBlockedIssues {
	rows, err := r.store.PendingEffects(ctx, r.project)
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error(effectLane+": read the pending rows", "error", err)
		}
		return nil
	}
	if len(rows) == 0 {
		return nil
	}
	pass := r.openPass(ctx, rows)
	blocked := effectBlockedIssues{}
	for _, row := range rows {
		if ctx.Err() != nil {
			return blocked
		}
		read := r.read(ctx, row, pass)
		if read.blocks {
			blocked[row.Issue] = true
		}
		if read.outcome == "" {
			r.keepPending(ctx, row, read.reason)
			continue
		}
		r.settle(ctx, row, read)
	}
	return blocked
}

func (r effectReconciler) openPass(ctx context.Context, rows []store.EffectReconciliation) effectPass {
	pass := effectPass{owed: map[int64]store.ReleaseObligation{}}
	if !slices.ContainsFunc(rows, func(row store.EffectReconciliation) bool {
		return row.Operation == store.EffectReleaseTeardown
	}) {
		return pass
	}
	owed, err := r.store.PendingReleaseObligations(ctx, r.project)
	if err != nil && ctx.Err() == nil {
		r.log.Error(effectLane+": read the pending release obligations", "error", err)
	}
	for _, obligation := range owed {
		pass.owed[obligation.ReleaseID] = obligation
	}
	return pass
}

func (r effectReconciler) read(ctx context.Context, row store.EffectReconciliation, pass effectPass) effectReading {
	switch row.Operation {
	case store.EffectSuspend:
		return r.suspended(ctx, row)
	case store.EffectLaunchUncertain:
		return r.launched(ctx, row, effectAdopted)
	case store.EffectSuperviseStart:
		return r.launched(ctx, row, effectRunning)
	case store.EffectReleaseTeardown:
		return r.tornDown(ctx, row, pass)
	case store.EffectWorkspaceRemoval:
		return r.workspaceRemoved(ctx, row)
	case store.EffectNotice:
		return r.noticed(row)
	}
	return effectPends("this daemon reconciles no operation named " + string(row.Operation))
}

type effectProcess struct {
	locator  *runtime.Locator
	observed runtime.Observation
	recorded bool
	unread   string
}

func (r effectReconciler) process(ctx context.Context, row store.EffectReconciliation) effectProcess {
	if row.Claim == "" || row.Incarnation == "" {
		return effectProcess{}
	}
	c, found, err := r.store.ReadClaim(ctx, row.Claim)
	if err != nil {
		return effectProcess{unread: "the claim could not be read: " + err.Error()}
	}
	if !found || c.Locator == nil || c.Locator.Incarnation != row.Incarnation {
		return effectProcess{}
	}
	observed, err := r.runtime.Probe(ctx, *c.Locator)
	if err != nil {
		return effectProcess{locator: c.Locator, recorded: true,
			unread: "the runtime could not be asked about the incarnation: " + err.Error()}
	}
	return effectProcess{locator: c.Locator, observed: observed, recorded: true}
}

func (r effectReconciler) suspended(ctx context.Context, row store.EffectReconciliation) effectReading {
	process := r.process(ctx, row)
	if process.unread != "" {
		return effectPends(process.unread)
	}
	if !process.recorded {
		return effectSettles(effectGone, map[string]string{"incarnation": row.Incarnation,
			"claim": "records no process of this incarnation"})
	}
	if session, named := r.launchSession(*process.locator); process.observed.Kind == runtime.Gone && named {
		return effectSettles(effectGone, map[string]string{"incarnation": row.Incarnation,
			"probe": string(process.observed.Kind), "session": session})
	}
	if err := r.runtime.Stop(ctx, *process.locator); err != nil {
		return effectPends("the incarnation could not be stopped: " + err.Error())
	}
	return effectSettles(effectStopped, map[string]string{"incarnation": row.Incarnation,
		"probe": string(process.observed.Kind), "session": "kept"})
}

func (r effectReconciler) launchSession(loc runtime.Locator) (string, bool) {
	namer, ok := r.runtime.(runtime.LaunchSessionNamer)
	if !ok {
		return "", false
	}
	return namer.LaunchSession(loc)
}

func (r effectReconciler) launched(ctx context.Context, row store.EffectReconciliation, alive string) effectReading {
	process := r.process(ctx, row)
	if process.unread != "" {
		return effectPends(process.unread + "; no second spawn while an incarnation of the claim may exist")
	}
	if !process.recorded {
		return effectSettles(effectAbsent, map[string]string{"incarnation": row.Incarnation,
			"claim": "records no process of this incarnation"})
	}
	switch process.observed.Kind {
	case runtime.Alive:
		return effectSettles(alive, map[string]string{"incarnation": row.Incarnation, "probe": string(runtime.Alive)})
	case runtime.Gone:
		return effectSettles(effectAbsent, map[string]string{"incarnation": row.Incarnation, "probe": string(runtime.Gone)})
	}
	return effectPends(fmt.Sprintf("the runtime reads incarnation %s as %s (%s); no second spawn while an incarnation of the claim may exist",
		row.Incarnation, process.observed.Kind, process.observed.Detail))
}

func (r effectReconciler) tornDown(ctx context.Context, row store.EffectReconciliation, pass effectPass) effectReading {
	pods, ok := r.runtime.(runtime.IssuePodReader)
	if !ok {
		return effectReading{blocks: true,
			reason: effectTeardownTargetUnknown + ": this runtime cannot read the pod of an issue"}
	}
	now, read := pods.IssuePod(row.Issue)
	target := row.PodUID
	if target == "" {
		if owed, found := pass.owed[row.ReleaseID]; found && owed.Stage == "recorded" {
			target = owed.PodUID
		}
	}
	if target == "" {
		return effectReading{blocks: true, reason: fmt.Sprintf("%s: release %d recorded no pod, and the issue runs in %s",
			effectTeardownTargetUnknown, row.ReleaseID, effectPodWord(now, read))}
	}
	if !read {
		return effectPends(fmt.Sprintf("the pod of %s could not be read, so the delete of %s has no verified target",
			row.Issue, target))
	}
	if now == "" {
		r.settleObligation(ctx, row, pass, effectAbsent)
		return effectSettles(effectAbsent, map[string]string{"target": target, "pod": "none"})
	}
	if now != target {
		r.settleObligation(ctx, row, pass, effectReplacement)
		return effectSettles(effectReplacement, map[string]string{"target": target, "pod": now})
	}
	suspender, ok := r.runtime.(runtime.IssueSuspender)
	if !ok {
		return effectReading{blocks: true,
			reason: effectTeardownTargetUnknown + ": this runtime cannot delete the pod of an issue"}
	}
	deleted := false
	err := suspender.SuspendIssue(ctx, row.Issue, r.treeOf(ctx, row), func(context.Context) (bool, error) {
		at, read := pods.IssuePod(row.Issue)
		deleted = read && at == target
		return deleted, nil
	})
	if err != nil {
		return effectPends(fmt.Sprintf("the delete of %s failed: %s", target, err))
	}
	if !deleted {
		return effectPends(fmt.Sprintf("the pod of %s was no longer %s when the delete took its turn", row.Issue, target))
	}
	r.settleObligation(ctx, row, pass, effectDeleted)
	return effectSettles(effectDeleted, map[string]string{"target": target, "pod": target})
}

func effectPodWord(pod string, read bool) string {
	if !read {
		return "a pod the runtime could not read"
	}
	if pod == "" {
		return "no pod"
	}
	return pod
}

func (r effectReconciler) settleObligation(ctx context.Context, row store.EffectReconciliation, pass effectPass, as string) {
	owed, found := pass.owed[row.ReleaseID]
	if !found {
		return
	}
	if _, err := r.store.SettleReleaseObligation(ctx, owed.ID, as); err != nil && ctx.Err() == nil {
		r.log.Error(effectLane+": settle the release obligation of a teardown", "obligation", owed.ID,
			"release", row.ReleaseID, "as", as, "error", err)
	}
}

func (r effectReconciler) treeOf(ctx context.Context, row store.EffectReconciliation) string {
	var payload struct {
		Tree string `json:"tree"`
	}
	if len(row.Payload) > 0 && json.Unmarshal(row.Payload, &payload) == nil && payload.Tree != "" {
		return payload.Tree
	}
	if row.Claim != "" {
		if c, found, err := r.store.ReadClaim(ctx, row.Claim); err == nil && found && c.Tree != "" {
			return c.Tree
		}
	}
	return row.Issue
}

func (r effectReconciler) workspaceRemoved(ctx context.Context, row store.EffectReconciliation) effectReading {
	reader, ok := r.runtime.(runtime.PodWorkspaceReader)
	if !ok {
		return effectPends("this runtime cannot read the workspace in a pod")
	}
	work, err := reader.PodWorkspaceWork(ctx, row.Issue, nil)
	if err != nil {
		return effectPends("the workspace in the pod of " + row.Issue + " could not be read: " + err.Error())
	}
	if work.PodUID == "" {
		return effectSettles(effectRemoved, map[string]string{"pod": "none"})
	}
	if work.Head == "" {
		return effectSettles(effectRemoved, map[string]string{"pod": work.PodUID, "workspace": "absent"})
	}
	return effectSettles(effectPresent, map[string]string{"pod": work.PodUID, "workspaceHead": work.Head})
}

func (r effectReconciler) noticed(row store.EffectReconciliation) effectReading {
	if row.OutboxRow == 0 {
		return effectPends(effectReceiptUnreadable + ": the notice names no outbox row, so it has no idempotency key")
	}
	return effectPends(fmt.Sprintf("%s: no client of this daemon reads the receiver's record of %s",
		effectReceiptUnreadable, record.OutboxKey(row.OutboxRow)))
}

func (r effectReconciler) settle(ctx context.Context, row store.EffectReconciliation, read effectReading) {
	settled, err := r.store.SettleEffect(ctx, store.EffectSettlement{ID: row.ID, LeaseToken: row.LeaseToken,
		Outcome: read.outcome, Evidence: read.evidence})
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error(effectLane+": settle a call the old executor may have sent", "row", row.ID,
				"operation", row.Operation, "outcome", read.outcome, "error", err)
		}
		return
	}
	if !settled {
		r.log.Info(effectLane+": the row was settled under its lease before this sweep reached it; this sweep settles nothing more",
			"row", row.ID, "operation", row.Operation, "issue", row.Issue)
		return
	}
	r.log.Info(effectLane+": settled a call the old executor may have sent", "row", row.ID,
		"operation", row.Operation, "issue", row.Issue, "claim", row.Claim, "outcome", read.outcome,
		"evidence", read.evidence)
}

func (r effectReconciler) keepPending(ctx context.Context, row store.EffectReconciliation, reason string) {
	if reason == "" {
		reason = "this sweep read no evidence that settles the call"
	}
	if err := r.store.KeepEffectPending(ctx, row.ID, row.LeaseToken, reason); err != nil && ctx.Err() == nil {
		r.log.Error(effectLane+": record why a call stays unsettled", "row", row.ID,
			"operation", row.Operation, "reason", reason, "error", err)
	}
	r.log.Info(effectLane+": outstanding work", "row", row.ID, "operation", row.Operation,
		"issue", row.Issue, "claim", row.Claim, "reason", reason)
}
