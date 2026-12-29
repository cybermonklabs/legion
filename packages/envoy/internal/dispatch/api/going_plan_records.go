package api

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// goingRecordKind marks a landing of a row that changed a record a person reads beside an
// issue rather than the issue itself: a document, a thread on one, or an ask.
const goingRecordKind = "record"

// goingRecordSnapshot is the record a Record row acts on as the person reads it before the
// change. It is the shape goingplan decodes, so its member names are that package's.
type goingRecordSnapshot struct {
	ID       string `json:"id"`
	Issue    string `json:"issue,omitempty"`
	Name     string `json:"name,omitempty"`
	State    string `json:"state,omitempty"`
	Body     string `json:"body,omitempty"`
	Question string `json:"question,omitempty"`
}

// goingRecordTargets names, for each operation of the Record class, the kind of record it acts
// on: the document, thread or ask its arguments name, or the issue or document an ask is
// opened on.
var goingRecordTargets = map[string]string{
	"dispatch_artifact_rename":   "document",
	"dispatch_artifact_delete":   "document",
	"dispatch_request_approval":  "document",
	"dispatch_review":            "document",
	"dispatch_plan_approve":      "document",
	"dispatch_artifact_rebuild":  "document",
	"dispatch_artifact_version":  "document",
	"dispatch_resolve_comment":   "thread",
	"dispatch_reopen_comment":    "thread",
	"dispatch_accept_suggestion": "thread",
	"dispatch_reject_suggestion": "thread",
	"dispatch_edit_comment":      "thread",
	"dispatch_delete_comment":    "thread",
	"dispatch_comment_deliver":   "thread",
	"dispatch_ask":               "opened_on",
	"dispatch_edit_ask":          "ask",
	"dispatch_resolve_ask":       "ask",
	"dispatch_decline_ask":       "ask",
	"dispatch_answer":            "ask",
}

// recordPermitted reads the record the row names through the person's own visibility. Who may
// write it is the route's own check, which the row's call meets or is refused by.
func (b *planBackend) recordPermitted(ctx context.Context, change agentwire.PlanChange) error {
	var raw map[string]any
	if err := json.Unmarshal(change.Arguments, &raw); err != nil {
		return goingplan.Refusal{Reason: "the change's arguments do not match its operation"}
	}
	_, err := b.record(ctx, change.Tool, raw)
	return err
}

// record reads the record a Record row acts on through the person's own visibility. A record
// the person does not read is refused as a target that does not exist.
func (b *planBackend) record(ctx context.Context, tool string, raw map[string]any) (json.RawMessage, error) {
	args := goingPostArguments(raw)
	var snapshot goingRecordSnapshot
	var err error
	switch goingRecordTargets[tool] {
	case "document":
		snapshot, err = b.recordDocument(ctx, args.text("issue"), args.text("artifact"))
	case "thread":
		snapshot, err = b.recordThread(ctx, args.text("comment"))
	case "ask":
		snapshot, err = b.recordAsk(ctx, args.text("ask"))
	case "opened_on":
		if issue := args.text("issue"); issue != "" {
			var read model.Issue
			if read, err = b.issue(ctx, issue); err == nil {
				snapshot = goingRecordSnapshot{ID: read.Key, Issue: read.Key}
			}
			break
		}
		snapshot, err = b.recordDocument(ctx, "", args.text("artifact"))
	default:
		return nil, goingplan.Refusal{Reason: "the command bar has no record read for this operation"}
	}
	if err != nil {
		return nil, err
	}
	return json.Marshal(snapshot)
}

// recordDocument reads a document of an issue or of a project. A row that names the issue may
// name the document by slug or filename; a row that names no issue names it by its id, which
// is how a project's own document is reached.
func (b *planBackend) recordDocument(ctx context.Context, issueRef, ref string) (goingRecordSnapshot, error) {
	if issueRef != "" {
		issue, artifact, err := b.document(ctx, issueRef, ref)
		if err != nil {
			return goingRecordSnapshot{}, err
		}
		return goingRecordSnapshot{ID: artifact.ID, Issue: issue.Key, Name: artifact.Name}, nil
	}
	if _, whole := postgresUUID(ref); !whole {
		return goingRecordSnapshot{}, planTargetRefusal()
	}
	artifact, err := loadLiveArtifactRowByID(ctx, b.q, ref)
	if err != nil {
		var refused *apiError
		if errors.As(err, &refused) || errors.Is(err, pgx.ErrNoRows) {
			return goingRecordSnapshot{}, planTargetRefusal()
		}
		return goingRecordSnapshot{}, err
	}
	if artifact.Kind != "doc" || artifact.Retired {
		return goingRecordSnapshot{}, planTargetRefusal()
	}
	var visible bool
	if err := b.q.QueryRow(ctx, `select `+access.ItemOwnerClause("a.issue_key", "a.id", "$2")+
		` from artifacts a where a.id = $1::uuid`, artifact.ID, b.visibility).Scan(&visible); err != nil {
		return goingRecordSnapshot{}, err
	}
	if !visible {
		return goingRecordSnapshot{}, planTargetRefusal()
	}
	snapshot := goingRecordSnapshot{ID: artifact.ID, Name: artifact.Name}
	if artifact.IssueKey != nil {
		snapshot.Issue = *artifact.IssueKey
	}
	return snapshot, nil
}

// recordThread reads a post and the state of the thread or the suggestion it carries.
func (b *planBackend) recordThread(ctx context.Context, ref string) (goingRecordSnapshot, error) {
	if _, whole := postgresUUID(ref); !whole {
		return goingRecordSnapshot{}, planTargetRefusal()
	}
	var visible bool
	err := b.q.QueryRow(ctx, `select `+access.ItemClause("c", "$2")+` from comments c where c.id = $1::uuid`,
		ref, b.visibility).Scan(&visible)
	if errors.Is(err, pgx.ErrNoRows) || err == nil && !visible {
		return goingRecordSnapshot{}, planTargetRefusal()
	}
	if err != nil {
		return goingRecordSnapshot{}, err
	}
	comment, err := b.server.loadComment(ctx, b.q, ref)
	if errors.Is(err, pgx.ErrNoRows) {
		return goingRecordSnapshot{}, planTargetRefusal()
	}
	if err != nil {
		return goingRecordSnapshot{}, err
	}
	if comment.DeletedAt != nil {
		return goingRecordSnapshot{}, planTargetRefusal()
	}
	snapshot := goingRecordSnapshot{ID: comment.ID, Body: comment.Body, State: goingThreadState(comment)}
	if comment.IssueKey != nil {
		snapshot.Issue = *comment.IssueKey
	}
	return snapshot, nil
}

// goingThreadState is the state a person reads on a post: the state of the suggestion it
// carries, or whether its thread is resolved.
func goingThreadState(comment model.Comment) string {
	if comment.Suggestion != nil {
		switch {
		case comment.Suggestion.Accepted == nil:
			return "open"
		case *comment.Suggestion.Accepted:
			return "accepted"
		default:
			return "rejected"
		}
	}
	if comment.Resolved {
		return "resolved"
	}
	return "open"
}

// recordAsk reads an ask, its state and the question it puts.
func (b *planBackend) recordAsk(ctx context.Context, ref string) (goingRecordSnapshot, error) {
	ask, err := b.ask(ctx, ref)
	if err != nil {
		return goingRecordSnapshot{}, err
	}
	snapshot := goingRecordSnapshot{ID: ask.ID, State: ask.State, Question: ask.Question}
	if ask.IssueKey != nil {
		snapshot.Issue = *ask.IssueKey
	}
	return snapshot, nil
}
