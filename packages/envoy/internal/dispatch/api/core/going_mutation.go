package core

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

type GoingRouteMutation struct {
	Item          string   `json:"-" dispatch:"private"`
	Fields        []string `json:"-" dispatch:"private"`
	Sequence      *int     `json:"-" dispatch:"private"`
	session       string
	following     *bool
	Rank          *string                                                     `json:"-" dispatch:"private"`
	BeforeIssue   func(context.Context, pgx.Tx) error                         `json:"-" dispatch:"private"`
	Keep          func(context.Context, pgx.Tx, *goingplan.Effect, int) error `json:"-" dispatch:"private"`
	document      *goingDocumentBase
	documentAfter *goingDocumentBase
	documentIssue string
	Reject        *goingplan.Effect   `json:"-" dispatch:"private"`
	KeptRejection func(reason string) `json:"-" dispatch:"private"`
	answerBody    json.RawMessage
	made          []string
	post          string
	target        string
	Deletes       string            `json:"-" dispatch:"private"`
	MadeDocument  *goingplan.Effect `json:"-" dispatch:"private"`
	rewrite       *goingplan.Rewrite
	Restores      *goingplan.Effect `json:"-" dispatch:"private"`
}

func GoingMutation(ctx context.Context) *GoingRouteMutation {
	m, _ := ctx.Value(goingMutationKey{}).(*GoingRouteMutation)
	return m
}

func (m *GoingRouteMutation) PrepareIssueWrite(ctx context.Context, tx pgx.Tx) error {
	if m == nil || m.BeforeIssue == nil {
		return nil
	}
	return m.BeforeIssue(ctx, tx)
}

func (m *GoingRouteMutation) CheckIssue(issue model.Issue) error {
	if m == nil {
		return nil
	}
	if m.Item != issue.Key {
		return ErrGoingMutation
	}
	if m.Sequence == nil || *m.Sequence != issue.LastSeq {
		return ErrIssueChanged()
	}
	return nil
}

func (m *GoingRouteMutation) guardDocument(ctx context.Context, artifact model.Artifact) (context.Context, error) {
	if m == nil {
		return ctx, nil
	}
	if m.document == nil || m.Item != artifact.ID || m.documentIssue != artifactIssueKey(artifact) {
		return ctx, ErrGoingMutation
	}
	return docs.WithReviewedDocument(ctx, m.document.Token), nil
}

func (s *Server) goingIssueCommit(ctx context.Context, kind string, before model.Issue, key string, status int) func(context.Context, pgx.Tx) error {
	m := GoingMutation(ctx)
	if m == nil {
		return nil
	}
	return func(ctx context.Context, tx pgx.Tx) error {
		after, err := s.LoadIssue(ctx, tx, key)
		if err != nil {
			return err
		}
		return m.KeepIssue(ctx, tx, kind, before, after, status)
	}
}

func (m *GoingRouteMutation) KeepIssue(ctx context.Context, tx pgx.Tx, kind string, before, after model.Issue, status int) error {
	if m == nil {
		return nil
	}
	var effect *goingplan.Effect
	switch {
	case kind == "create":
		if m.Item != after.Project {
			return ErrGoingMutation
		}
		effect = &goingplan.Effect{Kind: kind, Item: after.Key, Sequence: after.LastSeq,
			Fields: []string{"status"}, After: GoingIssueValues(after, []string{"status"})}
	case m.Item != after.Key:
		return ErrGoingMutation
	case kind == "claim":
		was, now := GoingClaimValue(before), GoingClaimValue(after)
		if !goingplan.SameValue(was, now) {
			effect = &goingplan.Effect{Kind: kind, Item: after.Key, Sequence: after.LastSeq, Fields: []string{"claim"},
				Before: map[string]json.RawMessage{"claim": was}, After: map[string]json.RawMessage{"claim": now}}
		}
	default:
		was, now := GoingIssueValues(before, m.Fields), GoingIssueValues(after, m.Fields)
		var changed []string
		for _, field := range m.Fields {
			if !goingplan.SameValue(was[field], now[field]) {
				changed = append(changed, field)
			}
		}
		if len(changed) != 0 {
			effect = &goingplan.Effect{Kind: kind, Item: after.Key, Sequence: after.LastSeq, Fields: changed, Before: was, After: now}
		}
	}
	return m.Keep(ctx, tx, effect, status)
}

func GoingClaimValue(issue model.Issue) json.RawMessage {
	if issue.Claim == nil {
		return json.RawMessage("null")
	}
	return GoingValue(goingplan.Holder{Kind: issue.Claim.Actor.Kind, ID: issue.Claim.Actor.ID})
}

func GoingIssueValues(issue model.Issue, fields []string) map[string]json.RawMessage {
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
		values[field] = GoingValue(value)
	}
	return values
}

func GoingValue(value any) json.RawMessage {
	encoded, err := json.Marshal(value)
	if err != nil {
		panic(err)
	}
	return encoded
}

func (m *GoingRouteMutation) CheckFollower(ctx context.Context, tx pgx.Tx, askID, sessionID string) error {
	if m == nil {
		return nil
	}
	if askID != m.Item || sessionID != m.session {
		return ErrGoingMutation
	}
	if m.following == nil {
		return ErrGoingMutation
	}
	var now bool
	if err := tx.QueryRow(ctx, `select exists(select from ask_followers where ask_id = $1::uuid and session_id = $2)`, askID, sessionID).Scan(&now); err != nil {
		return err
	}
	if now != *m.following {
		return ErrIssueChanged()
	}
	return nil
}

func (m *GoingRouteMutation) KeepFollower(ctx context.Context, tx pgx.Tx, follow bool) error {
	if m == nil {
		return nil
	}
	status := http.StatusNoContent
	if follow {
		status = http.StatusOK
	}
	return m.Keep(ctx, tx, nil, status)
}
