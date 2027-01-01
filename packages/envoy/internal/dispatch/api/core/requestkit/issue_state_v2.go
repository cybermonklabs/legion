package requestkit

import (
	"context"
	"encoding/json"
	"errors"

	"reflect"

	"time"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchwire/issues"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/checkkit"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/docs"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
)

const (
	IssueStateSettleAttempts   = 3
	IssueStateSettleBudget     = 3 * time.Second
	IssueStateSettleRetryPause = 20 * time.Millisecond
)

func IssueStateArms() map[string]reflect.Type {
	arms := make(map[string]reflect.Type, len(model.IssueStatuses))
	for _, status := range model.IssueStatuses {
		arms[status] = reflect.TypeFor[issues.StateInput]()
	}
	return arms
}

func IssueStateActor(sent *issues.Actor) *model.Actor {
	if sent == nil {
		return nil
	}
	actor := model.Actor{Kind: sent.Kind, ID: sent.ID, Owner: sent.Owner, Service: sent.Service, Project: sent.Project, Proven: sent.Proven}
	if sent.Origin != nil {
		actor.Origin = &model.ActorOrigin{
			Host: sent.Origin.Host, Machine: sent.Origin.Machine, Cwd: sent.Origin.Cwd,
			Tmux: sent.Origin.Tmux, Pane: sent.Origin.Pane, SessionTitle: sent.Origin.SessionTitle,
		}
	}
	if sent.Act != nil {
		actor.Act = &model.ActorAct{
			Session: sent.Act.Session, SessionProven: sent.Act.SessionProven, TokenID: sent.Act.TokenID,
			TokenName: sent.Act.TokenName, Scopes: sent.Act.Scopes, Agent: sent.Act.Agent, Run: sent.Act.Run,
		}
	}
	return &actor
}

type IssueStateCheck struct {
	Read       *core.CloseCheckRead             `json:"-" dispatch:"private"`
	Projection *checkkit.IssueStateVerification `json:"-" dispatch:"private"`
}

type IssueStateDiscovery struct {
	Projections   map[string]*checkkit.IssueStateVerification `json:"-" dispatch:"private"`
	Keys          []string                                    `json:"-" dispatch:"private"`
	ChecksChanged bool                                        `json:"-" dispatch:"private"`
}

func IssueStateReadError(key string, err error) error {
	if errors.Is(err, pgx.ErrNoRows) {
		return core.Errorf(apicode.IssueNotFound, "no issue %s", key)
	}
	return err
}

func LatestIssueStatusSetter(ctx context.Context, tx pgx.Tx, key string) (*model.Actor, error) {
	var raw []byte
	err := tx.QueryRow(ctx, `
		select actor from events where issue_key = $1
		and (type in ('issue.created', 'issue.closed') or (type = 'issue.updated' and payload->'changed' ? 'status'))
		order by seq desc limit 1
	`, key).Scan(&raw)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var actor model.Actor
	if err := json.Unmarshal(raw, &actor); err != nil {
		return nil, err
	}
	return &actor, nil
}

func (s *Server) PreparedIssueVerification(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, key string) (*checkkit.IssueStateVerification, error) {
	artifact, held, err := checkkit.Of(s.Server).VerificationDocument(ctx, tx, key, "")
	if err != nil || !held {
		return nil, err
	}
	markdown, version, prepared := ledger.PreparedDocumentMarkdown(artifact.ID)
	if !prepared {
		return nil, nil
	}
	projection := &checkkit.IssueStateVerification{Artifact: artifact.ID, Markdown: markdown, Version: version}
	if review, queued := ledger.PendingReview(artifact.ID); queued && review.State == "approved" {
		projection.Approved = review.Version
	}
	return projection, nil
}

func SameIssueStateVerification(left, right *checkkit.IssueStateVerification) bool {
	return left == nil && right == nil || left != nil && right != nil && *left == *right
}
