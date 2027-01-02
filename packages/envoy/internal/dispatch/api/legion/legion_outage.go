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

func (s *Server) postLegionOutage(w http.ResponseWriter, r *http.Request, recovery core.RecoveryHandle[core.OutageRecovery]) {
	input := core.V2Body[core.LegionOutageInput](r)
	writer, err := s.RequestWriter(r, nil)
	if err != nil {
		s.WriteAuthenticationError(w, r, err)
		return
	}
	project := r.PathValue("key")
	if input.Item <= 0 || input.Effect <= 0 {
		core.WriteError(w, r, apicode.InvalidBody, "item and effect must be positive")
		return
	}
	switch input.Action {
	case "join":
		if strings.TrimSpace(input.Kind) == "" || strings.TrimSpace(input.Subject) == "" || input.Episode <= 0 {
			core.WriteError(w, r, apicode.InvalidBody, "a join requires its obligation kind, subject and positive episode")
			return
		}
		s.outageJoin(w, r, project, input, writer, recovery)
	case "end":
		if input.Kind != "" || input.Subject != "" || input.Episode != 0 || input.LastError != "" {
			core.WriteError(w, r, apicode.InvalidBody, "an end carries no obligation or start error")
			return
		}
		s.OutageEnd(w, r, project, input, writer, recovery)
	default:
		core.WriteError(w, r, apicode.InvalidBody, "action must be join or end")
	}
}

func outageJoinComment(input core.LegionOutageInput) string {
	return fmt.Sprintf("Obligation %s of %s, episode %d, is in the outage.\n\nLast start error: %s", input.Kind, input.Subject, input.Episode, input.LastError)
}

func (s *Server) outageJoin(w http.ResponseWriter, r *http.Request, project string, input core.LegionOutageInput, writer core.IssueWriter, recovery core.RecoveryHandle[core.OutageRecovery]) {
	if s.AnsweredUnderWriteSchema(w, r, func(w http.ResponseWriter, r *http.Request) {
		s.outageJoin(w, r, project, input, writer, recovery)
	}) {
		return
	}
	ctx := r.Context()
	issue, _, found, err := core.ReadOutageItem(ctx, s.Deps.Store.Pool, project, input.Item)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if found {
		s.joinExistingOutage(w, r, project, issue, input, writer, recovery)
		return
	}
	title := fmt.Sprintf("Legion outage %d", input.Item)
	body := fmt.Sprintf("Legion opened this outage for project %s. Its undelivered obligations are recorded in the comments until the outage ends.", project)
	actor := model.Actor{Kind: "session", ID: core.LegionDaemonSessionPrefix + project}
	create := issuekit.CreateIssueInput{Project: project, Title: title, Force: true, Spec: &body, Actor: &actor}
	daemon, err := s.RequestWriter(r, create.Actor)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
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
			return recovery.Queue(ctx, b, core.OutageRecovery{Answer: core.LegionOutageRecord{Project: project, Item: input.Item, Issue: issue}})
		},
	}
	recorded := func(created issuekit.CreatedIssue) core.LegionOutageRecord {
		return core.LegionOutageRecord{Project: project, Item: input.Item, Issue: created.Issue.Key}
	}
	created, err := issuekit.Of(s.Server).CreateIssue(ctx, daemon, create, outage, func(tx pgx.Tx, created issuekit.CreatedIssue, stored []model.Event, _ ...string) error {
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: recorded(created), Events: stored})
	})
	if errors.Is(err, issuekit.ErrOutageIssueExists) {
		s.outageJoin(w, r, project, input, writer, recovery)
		return
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, recorded(created))
}

func (s *Server) joinExistingOutage(w http.ResponseWriter, r *http.Request, project, issue string, input core.LegionOutageInput, writer core.IssueWriter, recovery core.RecoveryHandle[core.OutageRecovery]) {
	ctx := r.Context()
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
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	answer := core.LegionOutageRecord{Project: project, Item: input.Item, Issue: issue, Ended: ended}
	if seen {
		if err := recovery.Bind(ctx, tx, core.OutageRecovery{Answer: answer}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		s.CommitAnswer(w, r, tx, http.StatusOK, answer)
		return
	}
	writes := writequeue.New(tx, writequeue.Hooks{})
	var event *model.Event
	if !ended {
		if event, _, err = conversationkit.Of(s.Server).QueueIssueComment(ctx, tx, writes, core.IssueOwner(issue), writer.Actor, outageJoinComment(input)); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	if err := writes.AfterWrites(func(b *store.WriteBatch) error {
		core.QueueOutageEffect(b, project, input)
		return recovery.Queue(ctx, b, core.OutageRecovery{Answer: answer})
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	appended := func() []model.Event {
		if event == nil {
			return nil
		}
		return core.AppendedEvents(event)
	}
	if err := writes.CommitReading(ctx, func(_ context.Context, tx pgx.Tx) error {
		return core.HandOver(w, r, tx, core.WriteAnswer{Status: http.StatusOK, Body: answer, Events: appended()})
	}); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.Publish(ctx, appended()...)
	core.WriteJSON(w, http.StatusOK, answer)
}
