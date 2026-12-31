package conversations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/rolesend"
	"github.com/cybermonklabs/legion/packages/envoy/internal/legionclaim"
	"github.com/cybermonklabs/legion/packages/envoy/listenerwire"
)

var outboxActor = model.Actor{Kind: "system", ID: "dispatch-outbox"}

type undeliveredSend struct {
	owner core.Owner
	// project is the owner's, and empty for a document of no project.
	project string
	// what is empty for an event that tells of another project (rolesend.UndeliveredSend.What).
	what    string
	began   rolesend.SendBegan
	stopped time.Time
}

func (s *Server) QueueUndelivered(ctx context.Context, tx pgx.Tx, end rolesend.End) (model.CommitComment, error) {
	attrs := []any{"role", end.Role, "arrival", end.Known.Arrival, "reason", end.Known.Why}
	if end.EventID != 0 {
		attrs = append(attrs, "event_id", end.EventID)
	} else {
		attrs = append(attrs, "post_kind", end.Post.Kind, "post_id", end.Post.ID, "attempts", end.Attempts)
	}
	untold := func(why string) (model.CommitComment, error) {
		slog.Error("dispatch: a delivery to a role ended, and no comment tells of it", append(attrs, "why", why)...)
		return nil, nil
	}
	sent, owed, err := readUndelivered(ctx, tx, end)
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return untold("the row of what was sent is gone")
	case errors.Is(err, errLeftToLaterRelease):
		slog.Info("dispatch: a delivery to a role ended, and no comment tells of it",
			append(attrs, "why", "a later release still sends the post to this role")...)
		return nil, nil
	case err != nil:
		return nil, fmt.Errorf("read what was undelivered to role %s: %w", end.Role, err)
	case !owed:
		return nil, nil
	case sent.owner == core.Owner{}:
		return untold("what was sent is of neither an issue nor a document")
	}
	told := rolesend.UndeliveredSend{
		What: sent.what, Role: end.Role, Arrival: end.Known.Arrival,
		Began: sent.began, Stopped: sent.stopped, Reason: end.Known.Why,
	}
	if roleOfAnotherProject(end.Role, sent.project) {
		told.Role = ""
		if !end.Known.Own {
			told.Reason = ""
		}
	}
	commit, err := s.queueSystemComment(ctx, tx, outboxActor, model.SystemComment{
		IssueKey: sent.owner.IssueKey, ArtifactID: sent.owner.ArtifactID, Body: told.Comment(),
	})
	if errors.Is(err, model.ErrCommentDocumentDeleted) {
		return untold(err.Error())
	}
	if err != nil {
		return nil, fmt.Errorf("comment on what was undelivered to role %s: %w", end.Role, err)
	}
	return func(ctx context.Context, last func(context.Context, pgx.Tx) error) error {
		if err := commit(ctx, last); err != nil {
			return err
		}
		slog.Warn("dispatch: a delivery to a role ended; a comment on its issue or document tells of it", attrs...)
		return nil
	}, nil
}

// roleOfAnotherProject says whether role's name gives another project than project. A comment is stored
// once for everybody who reads its issue or document, and some of them may not see the other project.
func roleOfAnotherProject(role, project string) bool {
	return slices.ContainsFunc(legionclaim.RoleProjects(role), func(named string) bool { return named != project })
}

func readUndelivered(ctx context.Context, tx pgx.Tx, end rolesend.End) (sent undeliveredSend, owed bool, err error) {
	if end.EventID == 0 {
		return readUndeliveredPost(ctx, tx, end)
	}
	event, err := readUndeliveredEvent(ctx, tx, end.EventID)
	if err != nil {
		return undeliveredSend{}, false, err
	}
	kind := core.DispatchPostKind(event.EventType)
	if (kind == listenerwire.DispatchPostComment || kind == listenerwire.DispatchPostMessage) && event.PostID != "" {
		var leftToLaterRelease bool
		if err := tx.QueryRow(ctx, `
			select exists (
				select 1 from comment_deliveries d
				where d.comment_id = $1 and d.target = $2 and `+model.MentionLeftToLaterReleaseSQL("d")+`
			)
		`, event.PostID, "role:"+end.Role).Scan(&leftToLaterRelease); err != nil {
			return undeliveredSend{}, false, err
		}
		if leftToLaterRelease {
			return undeliveredSend{}, false, errLeftToLaterRelease
		}
	}
	sent = undeliveredSend{
		owner: core.OwnerOf(event.Owner()), project: event.Project(), what: event.Name(),
		began: rolesend.WrittenAt(event.WrittenAt), stopped: event.Stopped,
	}
	if event.TellsOfAnotherProject() {
		sent.what = ""
	}
	if !end.FirstKept.IsZero() {
		sent.began = rolesend.FirstKeptAt(end.FirstKept)
	}
	return sent, true, nil
}
