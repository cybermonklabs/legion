package conversations

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/rolesend"
	"github.com/sjawhar/envoy/internal/legionclaim"
	"github.com/sjawhar/envoy/listenerwire"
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
	// limited says that somebody is a limited member.
	limited bool
	// otherMayHaveArrived says that an attempt of the post that is not among the ended ones may have arrived.
	otherMayHaveArrived bool
}

func (s *Server) QueueUndelivered(ctx context.Context, tx pgx.Tx, end rolesend.End) (model.CommitComment, error) {
	sent, owed, err := readUndelivered(ctx, tx, end)
	if sent.otherMayHaveArrived && end.Known.Arrival == rolesend.NotDelivered {
		end.Known = end.Known.AfterLostTry(rolesend.UnconfirmedCause)
	}
	attrs := []any{"role", end.Role, "arrival", end.Known.Arrival, "reason", end.Known.Why}
	if end.EventID != 0 {
		attrs = append(attrs, "event_id", end.EventID)
	} else {
		attrs = append(attrs, "post_kind", end.Post.Kind, "post_id", end.Post.ID, "attempts", end.Attempts, "failure", end.Known.Failure)
	}
	// untold logs the end once it is stored, since the transaction of one that is not can run again.
	untold := func(level slog.Level, why string) (model.CommitComment, error) {
		return func(ctx context.Context, last func(context.Context, pgx.Tx) error) (time.Time, error) {
			if err := last(ctx, tx); err != nil {
				return time.Time{}, err
			}
			if err := tx.Commit(ctx); err != nil {
				return time.Time{}, err
			}
			committed := s.Deps.Events.CommitReturned()
			slog.Log(ctx, level, "dispatch: a delivery to a role ended, and no comment tells of it", append(attrs, "why", why)...)
			return committed, nil
		}, nil
	}
	switch {
	case errors.Is(err, pgx.ErrNoRows):
		return untold(slog.LevelError, "the row of what was sent is gone")
	case errors.Is(err, errLeftToLaterRelease):
		return untold(slog.LevelInfo, "a later release still sends the post to this role")
	case err != nil:
		return nil, fmt.Errorf("read what was undelivered to role %s: %w", end.Role, err)
	case !owed:
		return nil, nil
	case sent.owner == core.Owner{}:
		return untold(slog.LevelError, "what was sent is of neither an issue nor a document")
	}
	told := rolesend.UndeliveredSend{
		What: sent.what, Role: end.Role, Arrival: end.Known.Arrival,
		Began: sent.began, Stopped: sent.stopped,
	}
	if end.Known.Own {
		told.Reason = end.Known.Why
	}
	sight, err := core.RoleSights(ctx, tx, []string{"role:" + end.Role})
	if err != nil {
		return nil, fmt.Errorf("read the Dispatch project of role %s: %w", end.Role, err)
	}
	seen := strings.TrimPrefix(sight("role:"+end.Role), "role:")
	otherProject := roleOfAnotherProject(seen, sent.project)
	var senders []model.Actor
	if sent.limited || otherProject {
		if senders, err = readUndeliveredSenders(ctx, tx, end); err != nil {
			return nil, fmt.Errorf("read who sent what was undelivered to role %s: %w", end.Role, err)
		}
	}
	if otherProject {
		hidden, err := roleHiddenFromASender(ctx, tx, seen, senders)
		switch {
		case err != nil:
			return nil, fmt.Errorf("read what those who sent what was undelivered to role %s see: %w", end.Role, err)
		case hidden:
			return untold(slog.LevelWarn, "one who sent it may not see a project of the role")
		}
		told.Role = ""
	}
	commit, err := s.queueSystemComment(ctx, tx, outboxActor.After(senders...), model.SystemComment{
		IssueKey: sent.owner.IssueKey, ArtifactID: sent.owner.ArtifactID, Body: told.Comment(),
	})
	if errors.Is(err, model.ErrCommentDocumentDeleted) {
		return untold(slog.LevelError, err.Error())
	}
	if err != nil {
		return nil, fmt.Errorf("comment on what was undelivered to role %s: %w", end.Role, err)
	}
	return func(ctx context.Context, last func(context.Context, pgx.Tx) error) (time.Time, error) {
		committed, err := commit(ctx, last)
		if err != nil {
			return time.Time{}, err
		}
		slog.Warn("dispatch: a delivery to a role ended; a comment on its issue or document tells of it", attrs...)
		return committed, nil
	}, nil
}

// roleOfAnotherProject says whether role's name gives another project than project. A comment is stored
// once for everybody who reads its issue or document, and some of them may not see the other project.
// The caller gives role as core.RoleSights spells it, so a role that Dispatch holds gives its own project.
func roleOfAnotherProject(role, project string) bool {
	return slices.ContainsFunc(legionclaim.RoleProjects(role), func(named string) bool { return named != project })
}

func readUndeliveredSenders(ctx context.Context, tx pgx.Tx, end rolesend.End) ([]model.Actor, error) {
	rows, err := tx.Query(ctx, undeliveredSendersQuery, end.EventID, end.Post.Kind, end.Post.ID, "role:"+end.Role, end.Attempts)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (model.Actor, error) {
		var sender model.Actor
		err := row.Scan(&sender, &sender.CausedBy)
		return sender, err
	})
}

// roleHiddenFromASender says whether one of senders may not see a project that the role's name gives. A comment about the
// delivery would tell them whether anybody holds the role (access.ReadsDelivery). The caller gives role as core.RoleSights spells it.
func roleHiddenFromASender(ctx context.Context, tx pgx.Tx, role string, senders []model.Actor) (bool, error) {
	for _, sender := range senders {
		if sender.Kind == "system" {
			continue
		}
		viewer, err := access.RecordedViewer(ctx, tx, sender)
		if err != nil {
			return false, err
		}
		if !access.ReadsDelivery(viewer, "role:"+role, "") {
			return true, nil
		}
	}
	return false, nil
}

func readUndelivered(ctx context.Context, tx pgx.Tx, end rolesend.End) (sent undeliveredSend, owed bool, err error) {
	if end.EventID == 0 {
		return readUndeliveredPost(ctx, tx, end)
	}
	event, err := readUndeliveredEvent(ctx, tx, end.EventID)
	if err != nil {
		return undeliveredSend{}, false, err
	}
	kind := DispatchPostKind(event.EventType)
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
		began: rolesend.FirstTryUnknown, stopped: event.Stopped, limited: event.limited,
	}
	if event.TellsOfAnotherProject() {
		sent.what = ""
	}
	if !end.FirstTried.IsZero() {
		sent.began = rolesend.FirstTriedAt(end.FirstTried)
	}
	return sent, true, nil
}
