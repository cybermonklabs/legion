package daemon

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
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
	effectNoSecondSpawn         = "no second spawn while an incarnation of the claim may exist"
)

const effectLane = "reconcile the upgrade's uncertain effects"

type effectBlockedIssues map[string]bool

type effectMachines interface {
	MachineOf(ctx context.Context, token claim.Token) (*supervise.Machine, func(), bool, error)
}

type effectReconciler struct {
	store    *store.Store
	project  string
	runtime  runtime.Runtime
	machines effectMachines
	log      *slog.Logger
}

type effectReading struct {
	outcome    string
	evidence   map[string]string
	reason     string
	blocks     bool
	obligation int64
}

func effectSettles(outcome string, evidence map[string]string) effectReading {
	return effectReading{outcome: outcome, evidence: evidence}
}

func effectPends(reason string) effectReading { return effectReading{reason: reason} }

func effectBlocks(reason string) effectReading {
	return effectReading{blocks: true, reason: effectTeardownTargetUnknown + ": " + reason}
}

type effectPass struct {
	owed   map[int64]store.ReleaseObligation
	unread error
}

func (s *supervision) reconcileEffects(ctx context.Context) effectBlockedIssues {
	if s.supervisor == nil || s.supervisor.store == nil {
		return nil
	}
	return effectReconciler{store: s.supervisor.store, project: s.supervisor.dispatchProject,
		runtime: s.runtime, machines: s.supervisor, log: s.log}.reconcile(ctx)
}

func withoutBlockedIssues(claims []supervise.Claim, blocked effectBlockedIssues) []supervise.Claim {
	if len(blocked) == 0 {
		return claims
	}
	return slices.DeleteFunc(slices.Clone(claims), func(c supervise.Claim) bool { return blocked[c.Issue] })
}

func effectLaunchGate(st *store.Store, next func(context.Context, supervise.Claim) error) func(context.Context, supervise.Claim) error {
	return func(ctx context.Context, c supervise.Claim) error {
		held := ""
		if c.Locator != nil {
			held = c.Locator.Incarnation
		}
		effect, pending, err := st.PendingProcessEffectOf(ctx, c.Token, held)
		if err != nil {
			return fmt.Errorf("launch %s: %w", c.Token, err)
		}
		if pending {
			return wait.Routine(wait.Errorf("launch %s waits: its %s effect %d may still run incarnation %s; %s",
				c.Token, effect.Operation, effect.ID, effect.Incarnation, effectNoSecondSpawn))
		}
		if next == nil {
			return nil
		}
		return next(ctx, c)
	}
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
	if err != nil {
		pass.unread = err
		return pass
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
	locator  runtime.Locator
	observed runtime.Observation
	machine  *supervise.Machine
	session  string
	unread   string
}

func (r effectReconciler) process(ctx context.Context, row store.EffectReconciliation) (effectProcess, func()) {
	done := func() {}
	switch {
	case row.Claim == "":
		return effectProcess{unread: "the row names no claim, so the runtime cannot be asked about a process of it"}, done
	case row.Incarnation == "":
		return effectProcess{unread: fmt.Sprintf("the row names no incarnation of claim %s, so the runtime cannot be asked whether one runs",
			row.Claim)}, done
	}
	m, release, found, err := r.machines.MachineOf(ctx, row.Claim)
	if err != nil {
		return effectProcess{unread: "the claim could not be read: " + err.Error()}, done
	}
	var held supervise.Claim
	if found {
		done, held = release, m.View().Claim
	}
	p := effectProcess{session: held.Session}
	captured := row.Locator
	switch {
	case held.Locator != nil && held.Locator.Claim == row.Claim && held.Locator.Incarnation == row.Incarnation:
		p.locator, p.machine = *held.Locator, m
	case captured == nil:
		p.unread = fmt.Sprintf("no locator of incarnation %s is recorded, and claim %s runs %s, so the runtime cannot be asked whether it runs",
			row.Incarnation, row.Claim, effectHeldWord(held.Locator))
		return p, done
	case captured.Claim != row.Claim || captured.Incarnation != row.Incarnation:
		p.unread = fmt.Sprintf("the captured locator names incarnation %s of %s, not the row's incarnation %s of %s",
			captured.Incarnation, captured.Claim, row.Incarnation, row.Claim)
		return p, done
	default:
		p.locator = *captured
	}
	if p.session == "" {
		if namer, ok := r.runtime.(runtime.LaunchSessionNamer); ok {
			p.session, _ = namer.LaunchSession(p.locator)
		}
	}
	observed, err := r.runtime.Probe(ctx, p.locator)
	if err != nil {
		p.unread = fmt.Sprintf("the runtime could not be asked about incarnation %s: %s", row.Incarnation, err)
		return p, done
	}
	p.observed = observed
	return p, done
}

func effectHeldWord(held *runtime.Locator) string {
	if held == nil {
		return "no process"
	}
	return "incarnation " + held.Incarnation
}

func (r effectReconciler) suspended(ctx context.Context, row store.EffectReconciliation) effectReading {
	p, done := r.process(ctx, row)
	defer done()
	if p.unread != "" {
		return effectPends(p.unread)
	}
	evidence := map[string]string{"incarnation": row.Incarnation, "probe": string(p.observed.Kind),
		"session": cmp.Or(p.session, "none recorded")}
	if p.observed.Kind == runtime.Gone && p.session != "" {
		return effectSettles(effectGone, evidence)
	}
	if p.machine != nil {
		err := p.machine.Handle(ctx, supervise.RequestEnd{Claim: row.Claim, Incarnation: row.Incarnation, Suspend: true,
			CutsTurn: true, Reason: "the reconciler completes a suspend whose lease ended before it finished"})
		if err != nil {
			return effectPends("the claim's machine could not stop the incarnation: " + err.Error())
		}
		evidence["stoppedBy"] = "machine"
		return effectSettles(effectStopped, evidence)
	}
	if err := r.runtime.Stop(ctx, p.locator); err != nil {
		return effectPends("the incarnation could not be stopped: " + err.Error())
	}
	evidence["stoppedBy"] = "runtime"
	return effectSettles(effectStopped, evidence)
}

func (r effectReconciler) launched(ctx context.Context, row store.EffectReconciliation, alive string) effectReading {
	p, done := r.process(ctx, row)
	defer done()
	if p.unread != "" {
		return effectPends(p.unread + "; " + effectNoSecondSpawn)
	}
	switch p.observed.Kind {
	case runtime.Alive:
		if p.machine != nil {
			return effectSettles(alive, map[string]string{"incarnation": row.Incarnation, "probe": string(runtime.Alive)})
		}
		return effectPends(fmt.Sprintf("the runtime runs incarnation %s, which claim %s does not hold; %s",
			row.Incarnation, row.Claim, effectNoSecondSpawn))
	case runtime.Gone, runtime.NotRecordedProcess:
		return effectSettles(effectAbsent, map[string]string{"incarnation": row.Incarnation, "probe": string(p.observed.Kind)})
	}
	return effectPends(fmt.Sprintf("the runtime reads incarnation %s as %s (%s); %s",
		row.Incarnation, p.observed.Kind, p.observed.Detail, effectNoSecondSpawn))
}

func (r effectReconciler) tornDown(ctx context.Context, row store.EffectReconciliation, pass effectPass) effectReading {
	if pass.unread != nil {
		return effectBlocks("the release obligations could not be read, so the delete waits for the record it settles with: " +
			pass.unread.Error())
	}
	pods, ok := r.runtime.(runtime.IssuePodReader)
	if !ok {
		return effectBlocks("this runtime cannot read the pod of an issue")
	}
	now, read := pods.IssuePod(row.Issue)
	owed, owes := pass.owed[row.ReleaseID]
	target := row.PodUID
	if target == "" && owes && owed.Stage == "recorded" {
		target = owed.PodUID
	}
	settles := func(outcome string, evidence map[string]string) effectReading {
		read := effectSettles(outcome, evidence)
		if owes {
			read.obligation = owed.ID
		}
		return read
	}
	if read && now == "" {
		return settles(effectAbsent, map[string]string{"target": cmp.Or(target, "none recorded"), "pod": "none"})
	}
	if target == "" {
		return effectBlocks(fmt.Sprintf("release %d recorded no pod, and the issue runs in %s",
			row.ReleaseID, effectPodWord(now, read)))
	}
	if !read {
		return effectBlocks(fmt.Sprintf("the pod of %s could not be read, so the delete of %s has no verified target",
			row.Issue, target))
	}
	if now != target {
		return settles(effectReplacement, map[string]string{"target": target, "pod": now})
	}
	suspender, ok := r.runtime.(runtime.IssueSuspender)
	if !ok {
		return effectBlocks("this runtime cannot delete the pod of an issue")
	}
	tree, unnamed := r.treeOf(ctx, row)
	if tree == "" {
		return effectPends(fmt.Sprintf("the delete of %s waits: %s", target, unnamed))
	}
	deleted := false
	err := suspender.SuspendIssue(ctx, row.Issue, tree, func(context.Context) (bool, error) {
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
	return settles(effectDeleted, map[string]string{"target": target, "pod": target})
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

func (r effectReconciler) treeOf(ctx context.Context, row store.EffectReconciliation) (string, string) {
	var payload struct {
		Tree string `json:"tree"`
	}
	if len(row.Payload) > 0 {
		if err := json.Unmarshal(row.Payload, &payload); err != nil {
			return "", "the row's payload, which names the tree to delete under, could not be read: " + err.Error()
		}
		if payload.Tree != "" {
			return payload.Tree, ""
		}
	}
	if row.Claim == "" {
		return "", "the row names no tree and no claim, so the tree to delete under is not known"
	}
	c, found, err := r.store.ReadClaim(ctx, row.Claim)
	if err != nil {
		return "", "the claim, which names the tree to delete under, could not be read: " + err.Error()
	}
	if !found || c.Tree == "" {
		return "", fmt.Sprintf("the row names no tree, and claim %s names none", row.Claim)
	}
	return c.Tree, ""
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
		return effectPends("the runtime holds no pod of " + row.Issue +
			", and a kept issue volume brings the workspace back in the issue's next pod, so whether it is removed cannot be read")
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
		Outcome: read.outcome, Evidence: read.evidence, ReleaseObligation: read.obligation})
	if err != nil {
		if ctx.Err() == nil {
			r.log.Error(effectLane+": settle a call the old executor may have sent", "row", row.ID,
				"operation", row.Operation, "outcome", read.outcome, "obligation", read.obligation, "error", err)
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
		"evidence", read.evidence, "obligation", read.obligation)
}

func (r effectReconciler) keepPending(ctx context.Context, row store.EffectReconciliation, reason string) {
	if reason == "" {
		reason = "this sweep read no evidence that settles the call"
	}
	if reason != row.Reason {
		if err := r.store.KeepEffectPending(ctx, row.ID, row.LeaseToken, reason); err != nil && ctx.Err() == nil {
			r.log.Error(effectLane+": record why a call stays unsettled", "row", row.ID,
				"operation", row.Operation, "reason", reason, "error", err)
		}
	}
	r.log.Info(effectLane+": outstanding work", "row", row.ID, "operation", row.Operation,
		"issue", row.Issue, "claim", row.Claim, "reason", reason)
}
