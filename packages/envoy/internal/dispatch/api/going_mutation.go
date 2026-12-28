package api

import (
	"context"
	"encoding/json"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type goingMutationKey struct{}

type goingRouteMutation struct {
	item             string
	automatic        bool
	fields           []string
	sequence         *int
	session          string
	following        *bool
	rank             *string
	beginPublication func(context.Context, pgx.Tx) (pgx.Tx, error)
	beforeIssue      func(context.Context, pgx.Tx) error
	keep             func(context.Context, pgx.Tx, *goingplan.Effect, int) error
	document         *goingDocumentBase
	documentIssue    string
	askAnswer        bool
	review           *goingReviewBase
	restoreDocument  *string
	reject           *goingplan.Effect
	keptRejection    func()
	answerBody       json.RawMessage
}

func goingMutation(ctx context.Context) *goingRouteMutation {
	m, _ := ctx.Value(goingMutationKey{}).(*goingRouteMutation)
	return m
}

func (s *server) beginGoingWrite(ctx context.Context) (pgx.Tx, error) {
	tx, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	return goingMutation(ctx).publicationTx(ctx, tx)
}

func (m *goingRouteMutation) publicationTx(ctx context.Context, tx pgx.Tx) (pgx.Tx, error) {
	if m == nil || m.beginPublication == nil {
		return tx, nil
	}
	writes, err := m.beginPublication(ctx, tx)
	if err != nil {
		_ = tx.Rollback(ctx)
		return nil, err
	}
	return writes, nil
}

func (m *goingRouteMutation) prepareIssueWrite(ctx context.Context, tx pgx.Tx) error {
	if m == nil || m.beforeIssue == nil {
		return nil
	}
	return m.beforeIssue(ctx, tx)
}

func (m *goingRouteMutation) checkIssue(issue model.Issue) error {
	if m == nil {
		return nil
	}
	if m.item != issue.Key {
		return errGoingMutation
	}
	if m.sequence == nil || *m.sequence != issue.LastSeq {
		return errIssueChanged()
	}
	return nil
}

func (m *goingRouteMutation) guardDocument(ctx context.Context, artifact model.Artifact) (context.Context, error) {
	if m == nil {
		return ctx, nil
	}
	if m.document == nil || m.item != artifact.ID || m.documentIssue != artifactIssueKey(artifact) {
		return ctx, errGoingMutation
	}
	return docs.WithReviewedDocument(ctx, m.document.Token), nil
}

func (m *goingRouteMutation) keepSentMessage(ctx context.Context, tx pgx.Tx) error {
	if m == nil {
		return nil
	}
	return m.keep(ctx, tx, &goingplan.Effect{Kind: "message", Item: m.item, Fields: []string{"message"}}, http.StatusCreated)
}

func (s *server) goingIssueCommit(ctx context.Context, kind string, before model.Issue, key string, status int, events ...*model.Event) func(context.Context, pgx.Tx) error {
	m := goingMutation(ctx)
	if m == nil {
		return nil
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		if m.automatic {
			// Inspect the actual event set, including changes on parents and
			// inherited changes. A newly reachable agent requires human review.
			for _, event := range events {
				if event == nil {
					continue
				}
				notifies, err := s.commandNotifiesAgent(ctx, tx, *event)
				if err != nil {
					return err
				}
				if notifies {
					return errIssueChanged()
				}
			}
		}
		after, err := s.loadIssue(ctx, tx, key)
		if err != nil {
			return err
		}
		return m.keepIssue(ctx, tx, kind, before, after, status)
	}
}

func (m *goingRouteMutation) keepIssue(ctx context.Context, tx pgx.Tx, kind string, before, after model.Issue, status int) error {
	if m == nil {
		return nil
	}
	var effect *goingplan.Effect
	switch {
	case kind == "create":
		if m.item != after.Project {
			return errGoingMutation
		}
		effect = &goingplan.Effect{Kind: kind, Item: after.Key, Sequence: after.LastSeq,
			Fields: []string{"status"}, After: goingIssueValues(after, []string{"status"})}
	case m.item != after.Key:
		return errGoingMutation
	case kind == "claim":
		was, now := goingClaimValue(before), goingClaimValue(after)
		if !goingplan.SameValue(was, now) {
			effect = &goingplan.Effect{Kind: kind, Item: after.Key, Sequence: after.LastSeq, Fields: []string{"claim"},
				Before: map[string]json.RawMessage{"claim": was}, After: map[string]json.RawMessage{"claim": now}}
		}
	default:
		was, now := goingIssueValues(before, m.fields), goingIssueValues(after, m.fields)
		var changed []string
		for _, field := range m.fields {
			if !goingplan.SameValue(was[field], now[field]) {
				changed = append(changed, field)
			}
		}
		if len(changed) != 0 {
			effect = &goingplan.Effect{Kind: kind, Item: after.Key, Sequence: after.LastSeq, Fields: changed, Before: was, After: now}
		}
	}
	return m.keep(ctx, tx, effect, status)
}

func goingClaimValue(issue model.Issue) json.RawMessage {
	if issue.Claim == nil {
		return json.RawMessage("null")
	}
	return goingValue(goingplan.Holder{Kind: issue.Claim.Actor.Kind, ID: issue.Claim.Actor.ID})
}

func goingIssueValues(issue model.Issue, fields []string) map[string]json.RawMessage {
	values := make(map[string]json.RawMessage, len(fields))
	for _, field := range fields {
		var value any
		switch field {
		case "title":
			value = issue.Title
		case "status":
			value = issue.Status
		case "parent":
			value = issue.Parent
		case "priority":
			value = issue.Priority
		case "assignee":
			value = issue.Assignee
		case "labels":
			value = append([]string{}, issue.Labels...)
		case "route":
			value = ""
			if issue.Route != nil {
				value = *issue.Route
			}
		case "repo":
			value = issue.Repo
		case "due_date":
			value = issue.DueDate
		case "components":
			value = issue.Components
		case "blocked_by":
			value = append([]string{}, issue.BlockedBy...)
		case "external_links":
			value = append([]model.ExternalLink{}, issue.ExternalLinks...)
		case "advances":
			ids := []string{}
			for _, advance := range issue.Advances {
				if !advance.Inherited {
					ids = append(ids, advance.ID)
				}
			}
			value = ids
		case "rank":
			value = issue.Rank
		}
		values[field] = goingValue(value)
	}
	return values
}

func goingValue(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

func (m *goingRouteMutation) checkFollower(ctx context.Context, tx pgx.Tx, askID, sessionID string) error {
	if m == nil {
		return nil
	}
	if askID != m.item || sessionID != m.session {
		return errGoingMutation
	}
	if m.following == nil {
		return errGoingMutation
	}
	var now bool
	if err := tx.QueryRow(ctx, `select exists(select from ask_followers where ask_id = $1::uuid and session_id = $2)`, askID, sessionID).Scan(&now); err != nil {
		return err
	}
	if now != *m.following {
		return errIssueChanged()
	}
	return nil
}

func (m *goingRouteMutation) keepFollower(ctx context.Context, tx pgx.Tx, follow bool) error {
	if m == nil {
		return nil
	}
	status := http.StatusNoContent
	if follow {
		status = http.StatusOK
	}
	return m.keep(ctx, tx, nil, status)
}
