//go:build legion_stagefault

package daemon

import (
	"context"
	"errors"
	"log/slog"
	"os"

	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/stagefault"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/wait"
)

func stagedSupervision(conns runtime.Conns, specs supervise.Specs, sup *supervisor, log *slog.Logger) (runtime.Conns, supervise.Specs) {
	path := os.Getenv(stagefault.FileVariable)
	if path == "" {
		return conns, specs
	}
	seam := stagefault.New(path, log)
	stagefault.SetActive(seam)
	log.Warn("stagefault: this daemon is a staging candidate build, and its fault seam applies the faults file", "file", path)
	published := func(token claim.Token) (supervise.Claim, bool) {
		held, ok := sup.supervisedMember(token)
		if !ok {
			return supervise.Claim{}, false
		}
		return held.machine.Published(), true
	}
	return seam.Conns(conns, published), seam.Specs(specs)
}

func stagedNoInstall(c supervise.Claim) bool {
	seam := stagefault.Active()
	return seam != nil && seam.Pinned(c)
}

func stagedBacklogRead(snapshot dispatch.WorkflowSnapshot, source string) bool {
	seam := stagefault.Active()
	if seam == nil || !snapshot.Open || snapshot.Status != "backlog" || snapshot.People == nil {
		return false
	}
	status := snapshot.People.Status
	if status.Value != snapshot.Status || status.IssueRevision != snapshot.Revision || status.Changed == nil {
		return false
	}
	change := status.Changed
	return seam.ObserveBacklog(snapshot.Issue, change.Sequence, change.EventID, snapshot.Revision, change.At, source)
}

func stagedBacklogStopContext(ctx context.Context, snapshot dispatch.WorkflowSnapshot, seq, event int64) context.Context {
	seam := stagefault.Active()
	if seam == nil || snapshot.People == nil || snapshot.Status != "backlog" {
		return ctx
	}
	status := snapshot.People.Status
	if status.Value != "backlog" || status.IssueRevision != snapshot.Revision || status.Changed == nil {
		return ctx
	}
	change := status.Changed
	if change.Sequence != seq || (event != 0 && event != change.EventID) {
		return ctx
	}
	return seam.WithBacklogStop(ctx, snapshot.Issue, seq, change.EventID)
}

func stagedBacklogStart(project string, row record.OutboxRow) (action string, token claim.Token) {
	seam := stagefault.Active()
	if seam == nil || row.Kind != record.OutboxKindSupervise {
		return "", ""
	}
	backlog, ok := seam.BacklogFor(row.Issue)
	if !ok || backlog.HoldStart == nil || backlog.HoldStart.OutboxRow != row.ID {
		return "", ""
	}
	value, err := record.DecodeOutboxPayload(row)
	start, ok := value.(record.SuperviseRequest)
	if err != nil || !ok || start.Op != "start" || start.FirstMessage {
		return "", ""
	}
	token, _, err = claim.ResolveSlot(project, row.Issue, start.Role, start.Claim)
	if err != nil || token != backlog.HoldStart.Claim {
		return "", ""
	}
	return backlog.HoldStart.Action, token
}

type stagedBacklogWaitDueKey struct{}

type stagedBacklogWaitDue struct {
	issue string
	row   int64
	wait  report.TaskWait
	seq   int64
}

func stagedBacklogWaitDueConsumed(ctx context.Context, log *slog.Logger, row record.OutboxRow, snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait) context.Context {
	seam := stagefault.Active()
	if seam == nil || row.ID <= 0 || row.Issue != snapshot.Issue {
		return ctx
	}
	fixture, ok := seam.BacklogFor(row.Issue)
	if !ok {
		return ctx
	}
	trace := stagedBacklogWaitDue{issue: row.Issue, row: row.ID, wait: taskWait, seq: fixture.DispatchSeq}
	trace.log(log, snapshot, "", "", false)
	return context.WithValue(ctx, stagedBacklogWaitDueKey{}, trace)
}

func stagedBacklogWaitDueEnded(ctx context.Context, log *slog.Logger, snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait, passed, gone bool) {
	if _, ok := ctx.Value(stagedBacklogWaitDueKey{}).(stagedBacklogWaitDue); !ok {
		return
	}
	reason := "scope_ended"
	switch {
	case passed:
		reason = "turn_started"
	case gone:
		reason = "process_ended"
	}
	stagedBacklogWaitDueResult(ctx, log, snapshot, taskWait, reason, nil)
}

func stagedBacklogWaitDueResult(ctx context.Context, log *slog.Logger, snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait, reason string, result error) error {
	trace, ok := ctx.Value(stagedBacklogWaitDueKey{}).(stagedBacklogWaitDue)
	if !ok || !trace.matches(snapshot, taskWait) || (reason == "end_failed" && result == nil) {
		return result
	}
	retry := errors.Is(result, wait.ErrWaiting)
	outcome := "no_wake"
	switch {
	case reason == "sender_accepted":
		outcome = "wake_sent"
	case result != nil && !retry, reason == "launch_unavailable":
		outcome = "unresolved"
	case reason == "not_current" && taskWait.EndedAt != nil:
		outcome = "already_ended"
	case reason == "not_current" && taskWaitHasReport(snapshot, taskWait):
		outcome = "already_completed"
	case (reason == "not_current" || reason == "scope_ended" || reason == "process_ended") && trace.stopped(snapshot):
		outcome = "wake_suppressed"
	case retry:
		outcome = "deferred"
	}
	trace.log(log, snapshot, outcome, reason, retry)
	return result
}

func taskWaitHasReport(snapshot dispatch.WorkflowSnapshot, taskWait report.TaskWait) bool {
	attempt, found := taskAttemptOf(snapshot, taskWait.Attempt)
	return found && attempt.Report != nil
}

func (t stagedBacklogWaitDue) matches(snapshot dispatch.WorkflowSnapshot, w report.TaskWait) bool {
	return t.issue == snapshot.Issue && t.wait.ID == w.ID && t.wait.Task == w.Task && t.wait.Attempt == w.Attempt &&
		t.wait.Launch == w.Launch && t.wait.Session == w.Session && t.wait.WakeAt.Equal(w.WakeAt)
}

func (t stagedBacklogWaitDue) stopped(snapshot dispatch.WorkflowSnapshot) bool {
	status := snapshot.People.Status
	event := status.Changed
	return snapshot.Status == "backlog" && status.Value == snapshot.Status && status.IssueRevision == snapshot.Revision &&
		event != nil && event.EventID > 0 && event.Sequence > 0 && event.Sequence <= snapshot.Revision &&
		(t.seq == 0 || t.seq == event.Sequence)
}

func (t stagedBacklogWaitDue) log(log *slog.Logger, snapshot dispatch.WorkflowSnapshot, outcome, reason string, retry bool) {
	status := snapshot.People.Status
	attrs := []any{"issue", t.issue, "outbox_row", t.row, "wait", t.wait.ID, "attempt", t.wait.Attempt,
		"launch", t.wait.Launch, "session", t.wait.Session, "wake_at", t.wait.WakeAt.UTC(), "source", "task_wait_due",
		"status", snapshot.Status, "revision", snapshot.Revision, "status_revision", status.IssueRevision}
	if event := status.Changed; event != nil {
		attrs = append(attrs, "dispatch_event", event.EventID, "dispatch_seq", event.Sequence)
	}
	if outcome == "" {
		log.Info("stagefault: backlog wait due consumed", attrs...)
		return
	}
	log.Info("stagefault: backlog wait due disposition", append(attrs, "outcome", outcome, "reason", reason, "retry", retry)...)
}
