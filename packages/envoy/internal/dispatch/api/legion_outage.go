package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type legionOutageInput struct {
	Action    string `json:"action" required:"true"`
	Item      int64  `json:"item" required:"true"`
	Effect    int64  `json:"effect" required:"true"`
	Kind      string `json:"kind"`
	Subject   string `json:"subject"`
	Episode   int64  `json:"episode"`
	LastError string `json:"last_error"`
}

type legionOutageRecord struct {
	Project string `json:"project"`
	Item    int64  `json:"item"`
	Issue   string `json:"issue"`
	Ended   bool   `json:"ended"`
}

type outageRecovery struct {
	Answer legionOutageRecord `json:"answer"`
}

func (s *server) replayOutage(w http.ResponseWriter, _ *http.Request, point outageRecovery, _ []byte) {
	WriteJSON(w, http.StatusOK, point.Answer)
}

// callerIsProjectDaemon is isIssueDaemon's proven branch, scoped to one project: the caller's broker
// credential proves session legion-daemon:<key>, names project key, holds legion-status and holds
// no person scope. Generic issue-create permission is not consulted and is unchanged.
func (s *server) callerIsProjectDaemon(r *http.Request, key string) bool {
	caller, _, err := s.optionalActor(r)
	if err != nil || caller.Credential.Holds(model.ScopePerson) || !credentialProvesSession(caller) {
		return false
	}
	named, ok := s.callerProject(r)
	return caller.ID == legionDaemonSessionOf(key) && ok && named == key && caller.Credential.Holds(model.ScopeLegionStatus)
}

func (s *server) postLegionOutage(recovery recoveryHandle[outageRecovery]) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) { s.legionOutage(w, r, recovery) }
}

func (s *server) legionOutage(w http.ResponseWriter, r *http.Request, recovery recoveryHandle[outageRecovery]) {
	input := v2Body[legionOutageInput](r)
	writer, err := s.requestWriter(r, nil)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return
	}
	project := r.PathValue("key")
	// A public project of another passes the project check, which narrows private projects
	// alone; it is refused exactly as a key of no project is (outsideProjectScopeError), so the
	// answer says nothing of which keys exist (routeRow.ProjectScopedCallers).
	if covers, scoped := s.callerProject(r); scoped && covers != project {
		s.writeHandlerError(w, r, outsideProjectScopeError(covers))
		return
	}
	if !s.callerIsProjectDaemon(r, project) {
		writeError(w, r, apicode.RoleHolderForbidden, "only the proven daemon of this project can write its outage")
		return
	}
	if input.Item <= 0 || input.Effect <= 0 {
		writeError(w, r, apicode.InvalidBody, "item and effect must be positive")
		return
	}
	switch input.Action {
	case "join":
		if strings.TrimSpace(input.Kind) == "" || strings.TrimSpace(input.Subject) == "" || input.Episode <= 0 {
			writeError(w, r, apicode.InvalidBody, "a join requires its obligation kind, subject and positive episode")
			return
		}
		s.outageJoin(w, r, project, input, writer, recovery)
	case "end":
		if input.Kind != "" || input.Subject != "" || input.Episode != 0 || input.LastError != "" {
			writeError(w, r, apicode.InvalidBody, "an end carries no obligation or start error")
			return
		}
		s.outageEnd(w, r, project, input, writer, recovery)
	default:
		writeError(w, r, apicode.InvalidBody, "action must be join or end")
	}
}

func readOutageItem(ctx context.Context, q queryer, project string, item int64) (issue string, ended, found bool, err error) {
	err = q.QueryRow(ctx, `select dispatch_issue, ended from core_outage_items where project = $1 and item = $2`, project, item).Scan(&issue, &ended)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, false, nil
	}
	if err != nil {
		return "", false, false, fmt.Errorf("read outage item %s/%d: %w", project, item, err)
	}
	return issue, ended, true, nil
}

func outageJoinComment(input legionOutageInput) string {
	return fmt.Sprintf("Obligation %s of %s, episode %d, is in the outage.\n\nLast start error: %s", input.Kind, input.Subject, input.Episode, input.LastError)
}

func (s *server) outageJoin(w http.ResponseWriter, r *http.Request, project string, input legionOutageInput, writer issueWriter, recovery recoveryHandle[outageRecovery]) {
	ctx := r.Context()
	issue, _, found, err := readOutageItem(ctx, s.deps.Store.Pool, project, input.Item)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if found {
		s.joinExistingOutage(w, r, project, issue, input, writer, recovery)
		return
	}
	title := fmt.Sprintf("Legion outage %d", input.Item)
	body := fmt.Sprintf("Legion opened this outage for project %s. Its undelivered obligations are recorded in the comments until the outage ends.", project)
	actor := model.Actor{Kind: "session", ID: legionDaemonSessionPrefix + project}
	create := createIssueInput{Project: project, Title: title, Force: true, Spec: &body, Actor: &actor}
	outage := &outageCreate{
		Item:    input.Item,
		Comment: outageJoinComment(input),
		Before: func(ctx context.Context, tx pgx.Tx) (bool, error) {
			_, _, found, err := readOutageItem(ctx, tx, project, input.Item)
			if err != nil || found {
				return found, err
			}
			var other int64
			err = tx.QueryRow(ctx, `select item from core_outage_items where project = $1 and not ended`, project).Scan(&other)
			if err == nil {
				return false, errorf(apicode.OutageNotReady, "project %s already has open outage item %d; this join lands once it ends", project, other)
			}
			if !errors.Is(err, pgx.ErrNoRows) {
				return false, err
			}
			return false, nil
		},
		Retry: func() { s.outageJoin(w, r, project, input, writer, recovery) },
		After: func(b *store.WriteBatch, issue, assignee string) error {
			b.Queue("insert outage item", `insert into core_outage_items (project, item, assignee, dispatch_issue) values ($1, $2, $3, $4)`, project, input.Item, assignee, issue)
			queueOutageEffect(b, project, input)
			return recovery.queue(ctx, b, outageRecovery{Answer: legionOutageRecord{Project: project, Item: input.Item, Issue: issue}})
		},
	}
	s.createIssueFrom(w, r, create, outage)
}

func queueOutageEffect(b *store.WriteBatch, project string, input legionOutageInput) {
	b.Queue("insert outage effect", `insert into core_outage_effects (project,item,effect,operation,kind,subject,episode,last_error) values ($1,$2,$3,$4,$5,$6,$7,$8)`, project, input.Item, input.Effect, input.Action, input.Kind, input.Subject, input.Episode, input.LastError)
}

// readOutageEffect checks the complete request, not only the identity: an effect key may not
// acknowledge a different obligation or error, even if a caller uses a different HTTP request key.
func readOutageEffect(ctx context.Context, tx pgx.Tx, project string, input legionOutageInput) (bool, error) {
	var same bool
	err := tx.QueryRow(ctx, `select operation = $4 and kind = $5 and subject = $6 and episode = $7 and last_error = $8 from core_outage_effects where project = $1 and item = $2 and effect = $3`, project, input.Item, input.Effect, input.Action, input.Kind, input.Subject, input.Episode, input.LastError).Scan(&same)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	if !same {
		return false, errorf(apicode.KeyReused, "outage effect %s/%d/%d was already used with different content", project, input.Item, input.Effect)
	}
	return true, nil
}

func (s *server) joinExistingOutage(w http.ResponseWriter, r *http.Request, project, issue string, input legionOutageInput, writer issueWriter, recovery recoveryHandle[outageRecovery]) {
	ctx := r.Context()
	tx, err := s.begin(ctx)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	defer tx.Rollback(ctx)
	if err := store.LockOwner(ctx, tx, store.ProjectOwner(project)); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	current, ended, found, err := readOutageItem(ctx, tx, project, input.Item)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if !found || current != issue {
		s.writeHandlerError(w, r, pgx.ErrNoRows)
		return
	}
	seen, err := readOutageEffect(ctx, tx, project, input)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	answer := legionOutageRecord{Project: project, Item: input.Item, Issue: issue, Ended: ended}
	if seen {
		if err := recovery.bind(ctx, tx, outageRecovery{Answer: answer}); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if err := tx.Commit(ctx); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		WriteJSON(w, http.StatusOK, answer)
		return
	}
	_, ledger := s.deps.Docs.Join(ctx, tx)
	defer ledger.Discard()
	// A join can come after its item ended: the daemon queues joins under other issues than the
	// end's, and its rows of different issues run as they come due. The join is applied with no
	// comment, since the issue it would go on is closed, and its effect is recorded, so it answers
	// ended as a repeat of an earlier join does. A refusal here would be sent again for ever.
	var event *model.Event
	if !ended {
		if err := store.LockOwner(ctx, tx, store.IssueOwner(issue)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if event, _, err = s.queueIssueComment(ctx, tx, ledger, issue, writer.actor, outageJoinComment(input)); err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
	}
	if err := ledger.AfterWrites(func(b *store.WriteBatch) error {
		queueOutageEffect(b, project, input)
		return recovery.queue(ctx, b, outageRecovery{Answer: answer})
	}); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := ledger.Commit(ctx); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if event != nil {
		s.publish(ctx, *event)
	}
	WriteJSON(w, http.StatusOK, answer)
}
