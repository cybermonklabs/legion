//go:build legion_stagefault

package daemon

import (
	"context"
	"log/slog"
	"os"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/dispatch"
	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/runtime"
	"github.com/sjawhar/legion/daemon/internal/stagefault"
	"github.com/sjawhar/legion/daemon/internal/supervise"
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
