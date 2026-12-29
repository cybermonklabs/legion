package api

import (
	"context"
	"encoding/json"
	"errors"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/prioritystore"
)

// goingMarkMessage is what a plan row reads of a message: the message, the issue it stands on,
// and whether a correction has already taken its words away.
type goingMarkMessage struct {
	ID       string `json:"id"`
	IssueKey string `json:"issue_key"`
	Deleted  bool   `json:"deleted"`
}

// goingMarkPriority is what a plan row reads of a priority.
type goingMarkPriority struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	Description string `json:"description"`
	Owner       string `json:"owner"`
	Closed      bool   `json:"closed"`
}

// goingMarkResult is what a retracting row reads of a check result.
type goingMarkResult struct {
	ID       string `json:"id"`
	IssueKey string `json:"issue_key"`
}

// goingMarkSession is what a plan row reads of an agent's session.
type goingMarkSession struct {
	SessionID string `json:"session_id"`
	Title     string `json:"title"`
	IssueKey  string `json:"issue_key"`
}

// goingMarkDecision is what an agreeing row reads of a decision: the issue, the block, the text
// the decision was read at, which the route fences on, and who has agreed with it.
type goingMarkDecision struct {
	IssueKey   string `json:"issue_key"`
	BlockID    string `json:"block_id"`
	TextSHA256 string `json:"text_sha256"`
	KeptBy     string `json:"kept_by"`
}

// markMessage reads a message through the person's own visibility. A message Dispatch sent
// straight to an agent stands on no issue, and no plan row reaches it.
func (b *planBackend) markMessage(ctx context.Context, ref string) (json.RawMessage, error) {
	id, whole := postgresUUID(strings.TrimSpace(ref))
	if !whole {
		return nil, planTargetRefusal()
	}
	var read goingMarkMessage
	err := b.q.QueryRow(ctx, `select m.id::text, coalesce(m.issue_key, ''), m.deleted_at is not null
		from messages m where m.id = $1::uuid and m.issue_key is not null and `+
		access.IssueProjectClause("m.issue_key", "$2"), id, b.visibility).
		Scan(&read.ID, &read.IssueKey, &read.Deleted)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, planTargetRefusal()
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(read)
}

// markPriority reads a priority. A priority is a record of the whole Dispatch, which every
// person reads, so the read narrows nothing.
func (b *planBackend) markPriority(ctx context.Context, ref string) (json.RawMessage, error) {
	node, held, err := prioritystore.Read(ctx, b.q, strings.TrimSpace(ref))
	if err != nil {
		return nil, err
	}
	if !held {
		return nil, planTargetRefusal()
	}
	return json.Marshal(goingMarkPriority{ID: node.ID, Title: node.Attributes.Title,
		Description: node.Attributes.Description, Owner: node.Attributes.Owner,
		Closed: node.State != prioritystore.StateLive})
}

// markResult reads a check result through the visibility of the issue it was recorded on.
func (b *planBackend) markResult(ctx context.Context, ref string) (json.RawMessage, error) {
	id, whole := postgresUUID(strings.TrimSpace(ref))
	if !whole {
		return nil, planTargetRefusal()
	}
	var read goingMarkResult
	err := b.q.QueryRow(ctx, `select c.id::text, c.issue_key from check_results c
		where c.id = $1::uuid and `+access.IssueProjectClause("c.issue_key", "$2"), id, b.visibility).
		Scan(&read.ID, &read.IssueKey)
	if errors.Is(err, pgx.ErrNoRows) {
		return nil, planTargetRefusal()
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(read)
}

// markSession reads an agent's session as the person sees it. Who may stop its turn stays the
// route's own rule.
func (b *planBackend) markSession(ctx context.Context, ref string) (json.RawMessage, error) {
	id := strings.TrimSpace(ref)
	if id == "" {
		return nil, planTargetRefusal()
	}
	names, err := b.sessionNames(ctx, []string{id}, "")
	if err != nil {
		return nil, err
	}
	return json.Marshal(goingMarkSession{SessionID: id, Title: names[id]})
}

// markDecision reads a decision of an issue's document, named as "<issue>#<block>", through the
// same read the route makes.
func (b *planBackend) markDecision(ctx context.Context, ref string) (json.RawMessage, error) {
	key, block, cut := strings.Cut(ref, "#")
	if !cut || strings.TrimSpace(key) == "" || strings.TrimSpace(block) == "" {
		return nil, planTargetRefusal()
	}
	issue, err := b.issue(ctx, key)
	if err != nil {
		return nil, err
	}
	_, decision, _, err := b.server.issueDecisionOf(ctx, b.writer.actor, issue.Key, block)
	if err != nil {
		return nil, goingPlanPermission(err)
	}
	read := goingMarkDecision{IssueKey: issue.Key, BlockID: block, TextSHA256: decision.TextSHA256}
	if decision.Kept != nil {
		read.KeptBy = decision.Kept.KeptBy
	}
	return json.Marshal(read)
}

// markPermitted reads the record a mark row names through the person's own visibility, so a
// plan holds no row for a record they cannot see. Who may write it stays the route's own rule.
func (b *planBackend) markPermitted(ctx context.Context, change agentwire.PlanChange) error {
	var args struct {
		Issue    string `json:"issue"`
		Artifact string `json:"artifact"`
		Ask      string `json:"ask"`
		Message  string `json:"message"`
		Priority string `json:"priority"`
		Retract  string `json:"retract"`
		Session  string `json:"session"`
		Decision string `json:"decision"`
	}
	if err := json.Unmarshal(change.Arguments, &args); err != nil {
		return goingplan.Refusal{Reason: "the change's arguments do not match its operation"}
	}
	reads := []struct {
		reference string
		read      func(context.Context, string) (json.RawMessage, error)
	}{
		{args.Message, b.markMessage},
		{args.Retract, b.markResult},
		{args.Session, b.markSession},
	}
	for _, named := range reads {
		if named.reference == "" {
			continue
		}
		if _, err := named.read(ctx, named.reference); err != nil {
			return err
		}
	}
	if args.Priority != "" && change.Tool != "dispatch_priority" {
		if _, err := b.markPriority(ctx, args.Priority); err != nil {
			return err
		}
	}
	if args.Ask != "" {
		if _, err := b.ask(ctx, args.Ask); err != nil {
			return err
		}
	}
	if args.Artifact != "" {
		if _, _, err := b.document(ctx, args.Issue, args.Artifact); err != nil {
			return err
		}
		return nil
	}
	if args.Issue != "" {
		if _, err := b.issue(ctx, args.Issue); err != nil {
			return err
		}
	}
	if args.Decision != "" && args.Issue != "" {
		if _, err := b.markDecision(ctx, args.Issue+"#"+args.Decision); err != nil {
			return err
		}
	}
	return nil
}
