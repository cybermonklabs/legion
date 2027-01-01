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
	if refusal := outageInputRefusal(input); refusal != nil {
		s.WriteHandlerError(w, r, refusal)
		return
	}
	if input.Action == "join" {
		s.outageJoin(w, r, project, input, writer, recovery)
		return
	}
	s.OutageEnd(w, r, project, input, writer, recovery)
}

func outageInputRefusal(input core.LegionOutageInput) *apicode.Refused {
	const counts = "item and effect must be positive"
	const join = "a join requires its obligation kind, subject and positive episode"
	const end = "an end carries no obligation or start error"
	refuse := func(member, words string) *apicode.Refused {
		return core.InputErrorf(member, apicode.InvalidBody, "%s", words)
	}
	joins := input.Action == "join"
	switch {
	case input.Item <= 0:
		return refuse("item", counts)
	case input.Effect <= 0:
		return refuse("effect", counts)
	case !joins && input.Action != "end":
		return refuse("action", "action must be join or end")
	case joins && strings.TrimSpace(input.Kind) == "":
		return refuse("kind", join)
	case joins && strings.TrimSpace(input.Subject) == "":
		return refuse("subject", join)
	case joins && input.Episode <= 0:
		return refuse("episode", join)
	case !joins && input.Kind != "":
		return refuse("kind", end)
	case !joins && input.Subject != "":
		return refuse("subject", end)
	case !joins && input.Episode != 0:
		return refuse("episode", end)
	case !joins && input.LastError != "":
		return refuse("last_error", end)
	}
	return nil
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
	outage := &issuekit.OutageCreate{
		Item:    input.Item,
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
		Retry: func() { s.outageJoin(w, r, project, input, writer, recovery) },
		After: func(b *store.WriteBatch, issue, assignee string) error {
			b.Queue("insert outage item", `insert into core_outage_items (project, item, assignee, dispatch_issue) values ($1, $2, $3, $4)`, project, input.Item, assignee, issue)
			core.QueueOutageEffect(b, project, input)
			return recovery.Queue(ctx, b, core.OutageRecovery{Answer: core.LegionOutageRecord{Project: project, Item: input.Item, Issue: issue}})
		},
	}
	issuekit.Of(s.Server).CreateIssueFrom(w, r, create, outage)
}

func (s *Server) joinExistingOutage(w http.ResponseWriter, r *http.Request, project, issue string, input core.LegionOutageInput, writer core.IssueWriter, recovery core.RecoveryHandle[core.OutageRecovery]) {
	ctx := r.Context()
	tx, err := s.Begin(ctx)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(project)); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	current, ended, found, err := core.ReadOutageItem(ctx, tx, project, input.Item)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !found || current != issue {
		s.WriteHandlerError(w, r, pgx.ErrNoRows)
		return
	}
	seen, err := core.ReadOutageEffect(ctx, tx, project, input)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer := core.LegionOutageRecord{Project: project, Item: input.Item, Issue: issue, Ended: ended}
	if seen {
		if err := recovery.Bind(ctx, tx, core.OutageRecovery{Answer: answer}); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		core.WriteJSON(w, http.StatusOK, answer)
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
	if err := writes.Commit(ctx); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if event != nil {
		s.Publish(ctx, *event)
	}
	core.WriteJSON(w, http.StatusOK, answer)
}
