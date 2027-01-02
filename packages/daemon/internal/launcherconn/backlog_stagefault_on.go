//go:build legion_stagefault

package launcherconn

import (
	"context"
	"errors"
	"log/slog"

	"github.com/sjawhar/legion/daemon/internal/shimwire"
	"github.com/sjawhar/legion/daemon/internal/stagefault"
)

func stagedBacklogShutdown(ctx context.Context, log *slog.Logger, session *Session, frame shimwire.Frame) (func(shimwire.Frame), error) {
	seam := stagefault.Active()
	stop, ok := frame.(shimwire.LauncherStop)
	if seam == nil || !ok {
		return nil, nil
	}
	seq, event, row := stagefault.BacklogStopIdentity(ctx, session.Issue, session.Token)
	if row == 0 {
		return nil, nil
	}
	backlog, selected := seam.BacklogFor(session.Issue)
	if !selected || backlog.DispatchSeq != 0 && backlog.DispatchSeq != seq {
		return nil, nil
	}
	pid, agentSession, processKey := 0, "", ""
	if child := session.reported.Child; child != nil && child.Generation == stop.Generation {
		pid, processKey = child.PID, child.ProcessKey
		if child.Agent != nil {
			agentSession = child.Agent.Session
		}
	}
	attrs := []any{"issue", session.Issue, "dispatch_seq", seq, "dispatch_event", event, "outbox_row", row,
		"claim", session.Token, "generation", stop.Generation, "pod_uid", session.PodUID,
		"launcher_id", session.id, "request_id", stop.ID, "pid", pid, "session", agentSession, "process_key", processKey, "prove_scope", stop.ProveScope}
	if backlog.OmitShutdown != nil && backlog.OmitShutdown.Claim == session.Token && backlog.OmitShutdown.Generation == stop.Generation {
		log.Warn("stagefault: backlog shutdown omitted", attrs...)
		return nil, RequestNotWritten{errors.New("stagefault: omitted the selected launcher shutdown")}
	}
	return func(answer shimwire.Frame) {
		if answer == nil {
			log.Info("stagefault: backlog shutdown request", attrs...)
		} else if result, ok := answer.(shimwire.LauncherStopResult); ok {
			log.Info("stagefault: backlog shutdown result", append(attrs, "ok", result.OK, "scope_ended", result.ScopeEnded)...)
		}
	}, nil
}
