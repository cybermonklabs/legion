package legion

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/writequeue"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) replayOutage(w http.ResponseWriter, _ *http.Request, point core.OutageRecovery, _ []byte) {
	core.WriteJSON(w, http.StatusOK, point.Answer)
}

func (s *Server) postLegionOutage(w http.ResponseWriter, r *http.Request, _ core.RecoveryHandle[core.OutageRecovery]) {
	record, err := s.recordOutage(r.Context(), r.PathValue("key"), core.V2Body[core.LegionOutageInput](r),
		func(_ context.Context, supplied *model.Actor) (core.IssueWriter, error) {
			return s.RequestWriter(r, supplied)
		})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, record)
}

// outageWrite is one join or end of an outage. writerAs resolves the writer of the request where its body
// names an actor, or nil where it names none.
type outageWrite struct {
	project  string
	input    core.LegionOutageInput
	writer   core.IssueWriter
	writerAs func(ctx context.Context, supplied *model.Actor) (core.IssueWriter, error)
	recovery core.RecoveryHandle[core.OutageRecovery]
}

func (s *Server) recordOutage(ctx context.Context, project string, input core.LegionOutageInput, writerAs func(context.Context, *model.Actor) (core.IssueWriter, error)) (core.LegionOutageRecord, error) {
	writer, err := writerAs(ctx, nil)
	if err != nil {
		return core.LegionOutageRecord{}, err
	}
	refuse := func(why string) (core.LegionOutageRecord, error) {
		return core.LegionOutageRecord{}, core.Errorf(apicode.InvalidBody, "%s", why)
	}
	if input.Item <= 0 || input.Effect <= 0 {
		return refuse("item and effect must be positive")
	}
	write := outageWrite{project: project, input: input, writer: writer, writerAs: writerAs}
	switch input.Action {
	case "join":
		if strings.TrimSpace(input.Kind) == "" || strings.TrimSpace(input.Subject) == "" || input.Episode <= 0 {
			return refuse("a join requires its obligation kind, subject and positive episode")
		}
		return s.outageJoin(ctx, write)
	case "end":
		if input.Kind != "" || input.Subject != "" || input.Episode != 0 || input.LastError != "" {
			return refuse("an end carries no obligation or start error")
		}
		return s.outageEnd(ctx, write)
	}
	return refuse("action must be join or end")
}

func outageJoinComment(input core.LegionOutageInput) string {
	return fmt.Sprintf("Obligation %s of %s, episode %d, is in the outage.\n\nLast start error: %s", input.Kind, input.Subject, input.Episode, input.LastError)
}

// outageJoin opens the outage's issue, or adds to the one that is open. Another join can open the issue
// between the two reads of it, and this one then adds to that.
func (s *Server) outageJoin(ctx context.Context, write outageWrite) (core.LegionOutageRecord, error) {
	return core.WithinWriteSchema(ctx, s.Server, func(ctx context.Context) (core.LegionOutageRecord, error) {
		for {
			issue, _, found, err := core.ReadOutageItem(ctx, s.Deps.Store.Pool, write.project, write.input.Item)
			if err != nil {
				return core.LegionOutageRecord{}, err
			}
			if found {
				return s.joinExistingOutage(ctx, write, issue)
			}
			record, err := s.openOutage(ctx, write)
			if !errors.Is(err, issuekit.ErrOutageIssueExists) {
				return record, err
			}
		}
	})
}

func (s *Server) openOutage(ctx context.Context, write outageWrite) (core.LegionOutageRecord, error) {
	project, input := write.project, write.input
	title := fmt.Sprintf("Legion outage %d", input.Item)
	body := fmt.Sprintf("Legion opened this outage for project %s. Its undelivered obligations are recorded in the comments until the outage ends.", project)
	actor := model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefix + project}
	create := issuekit.CreateIssueInput{Project: project, Title: title, Force: true, Spec: &body, Actor: &actor}
	daemon, err := write.writerAs(ctx, create.Actor)
	if err != nil {
		return core.LegionOutageRecord{}, err
	}
	outage := &issuekit.OutageCreate{
		Comment: outageJoinComment(input),
		Before: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			_, _, found, err := core.ReadOutageItem(ctx, tx, project, input.Item)
			if err != nil || found {
				return found, err
			}
			var other int64
			err = tx.QueryRow(ctx, `select item from core_outage_items where project = $1 and not ended`, project).Scan(&other)
			if err == nil {
				return false, core.Errorf(apicode.OutageNotReady, "project %s already has open outage item %d; this join lands once it ends", project, other)
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return false, err
			}
			return false, nil
		},
		After: func(b *store.WriteBatch, issue, assignee string) error {
			b.Queue("insert outage item", `insert into core_outage_items (project, item, assignee, dispatch_issue) values ($1, $2, $3, $4)`, project, input.Item, assignee, issue)
			core.QueueOutageEffect(b, project, input)
			return write.recovery.Queue(ctx, b, core.OutageRecovery{Answer: core.LegionOutageRecord{Project: project, Item: input.Item, Issue: issue}})
		},
	}
	created, err := issuekit.Of(s.Server).CreateIssue(ctx, daemon, create, outage)
	if err != nil {
		return core.LegionOutageRecord{}, err
	}
	return core.LegionOutageRecord{Project: project, Item: input.Item, Issue: created.Issue.Key}, nil
}

func (s *Server) joinExistingOutage(ctx context.Context, write outageWrite, issue string) (core.LegionOutageRecord, error) {
	project, input := write.project, write.input
	var ended, seen bool
	tx, err := s.BeginInTurn(ctx, func(ctx context.Context, tx pgx.Tx) (err error) {
		ended, seen = false, false
		if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
			return err
		}
		if err := store.LockOwner(ctx, tx, store.ProjectOwner(project)); err != nil {
			return err
		}
		var current string
		var found bool
		current, ended, found, err = core.ReadOutageItem(ctx, tx, project, input.Item)
		if err != nil {
			return err
		}
		if !found || current != issue {
			return pgx.ErrNoRows
		}
		seen, err = core.ReadOutageEffect(ctx, tx, project, input)
		return err
	})
	if err != nil {
		return core.LegionOutageRecord{}, err
	}
	defer tx.Rollback(ctx)
	answer := core.LegionOutageRecord{Project: project, Item: input.Item, Issue: issue, Ended: ended}
	if seen {
		if err := write.recovery.Bind(ctx, tx, core.OutageRecovery{Answer: answer}); err != nil {
			return core.LegionOutageRecord{}, err
		}
		if err := tx.Commit(ctx); err != nil {
			return core.LegionOutageRecord{}, err
		}
		return answer, nil
	}
	writes := writequeue.New(tx, writequeue.Hooks{})
	var event *model.Event
	if !ended {
		if event, _, err = conversationkit.Of(s.Server).QueueIssueComment(ctx, tx, writes, core.IssueOwner(issue), write.writer.Actor, outageJoinComment(input)); err != nil {
			return core.LegionOutageRecord{}, err
		}
	}
	if err := writes.AfterWrites(func(b *store.WriteBatch) error {
		core.QueueOutageEffect(b, project, input)
		return write.recovery.Queue(ctx, b, core.OutageRecovery{Answer: answer})
	}); err != nil {
		return core.LegionOutageRecord{}, err
	}
	if err := writes.Commit(ctx); err != nil {
		return core.LegionOutageRecord{}, err
	}
	if event != nil {
		s.Publish(ctx, *event)
	}
	return answer, nil
}
