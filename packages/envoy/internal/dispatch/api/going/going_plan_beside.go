package going

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

func (s *Server) goingBesideLeft(ctx context.Context, tx pgx.Tx, effect *goingplan.Effect, line goingplan.UndoLine) ([]goingplan.UndoField, error) {
	left, err := s.goingBesideOf(ctx, tx, effect, line)
	return goingMarkedBeside(left), err
}

func goingMarkedBeside(fields []goingplan.UndoField) []goingplan.UndoField {
	for i := range fields {
		fields[i].Beside = true
	}
	return fields
}

func (s *Server) goingBesideOf(ctx context.Context, tx pgx.Tx, effect *goingplan.Effect, line goingplan.UndoLine) ([]goingplan.UndoField, error) {
	reversed := func(name string) bool {
		return slices.ContainsFunc(line.Fields, func(field goingplan.UndoField) bool { return field.OK && (name == "" || field.Field == name) })
	}
	var left []goingplan.UndoField
	if effect.Kind == "create" && reversed("status") {
		left = append(left, goingplan.UndoField{Field: "issue", Message: "the issue it made stays, closed; Undo does not delete an issue"})
	}
	beside := effect.Beside
	if beside == nil {
		return left, nil
	}
	switch {
	case beside.Stopped == 1 && reversed(""):
		left = append(left, goingplan.UndoField{Field: "stops", Message: "told 1 open issue under it to stop; Undo does not start it again"})
	case beside.Stopped > 1 && reversed(""):
		left = append(left, goingplan.UndoField{Field: "stops", Message: fmt.Sprintf("told %d open issues under it to stop; Undo does not start them again", beside.Stopped)})
	}
	if !reversed("status") {
		return left, nil
	}
	if len(beside.Withdrawn) != 0 {
		var closed int
		if err := tx.QueryRow(ctx, `select count(*) from asks a where a.id = any($1::uuid[]) and not (`+askrows.RowOpenOf("a")+`)`,
			beside.Withdrawn).Scan(&closed); err != nil {
			return nil, err
		}
		if closed != 0 {
			left = append(left, goingplan.UndoField{Field: "questions", Message: fmt.Sprintf("the close withdrew %d that Undo does not open again", closed)})
		}
	}
	if held := beside.Released; held != nil {
		issue, err := s.LoadIssue(ctx, tx, effect.Item)
		if err != nil {
			return nil, err
		}
		if claim := issue.Claim; claim == nil || claim.Actor.Kind != held.Kind || model.CanonicalLogin(claim.Actor.ID) != model.CanonicalLogin(held.ID) {
			left = append(left, goingplan.UndoField{Field: "claim", Message: "released by the close; Undo does not take it again"})
		}
	}
	return left, nil
}

const goingDetachedStatement = `select
	(select count(*) from comments c where c.deleted_at is null and c.anchor->>'artifact_id' = $1
		and coalesce((c.anchor->>'orphaned')::boolean, false) and exists (select 1 from events e
			where e.issue_key = c.issue_key and e.type = 'comment.anchor_refreshed' and e.payload->>'id' = c.id::text
			and coalesce((e.payload->'anchor'->>'orphaned')::boolean, false) and e.actor->'act'->>'run' = $2
			and (e.payload->>'cleared_block_id' = any($3::text[]) or e.payload->'anchor'->>'block_id' = any($3::text[])))),
	(select count(*) from asks a where a.anchor->>'artifact_id' = $1
		and coalesce((a.anchor->>'orphaned')::boolean, false) and exists (select 1 from events e
			where e.issue_key = a.issue_key and e.type = 'ask.anchor_refreshed' and e.payload->>'id' = a.id::text
			and coalesce((e.payload->'anchor'->>'orphaned')::boolean, false) and e.actor->'act'->>'run' = $2
			and (e.payload->>'cleared_block_id' = any($3::text[]) or e.payload->'anchor'->>'block_id' = any($3::text[]))))`

func goingEditedBlocks(body map[string]any) []string {
	var edits []struct {
		Block string `json:"block"`
	}
	encoded, err := json.Marshal(body["edits"])
	if err != nil || json.Unmarshal(encoded, &edits) != nil {
		return nil
	}
	blocks := make([]string, 0, len(edits))
	for _, edit := range edits {
		blocks = append(blocks, edit.Block)
	}
	return blocks
}

const goingReopenedStatement = `select exists (select 1 from comments c join comments root on root.id = c.reply_to
	join events e on (e.issue_key = root.issue_key or e.artifact_id = root.artifact_id) and e.type = 'comment.reopened' and e.payload->>'id' = root.id::text
	where c.id = $1::uuid and not root.resolved and e.actor->'act'->>'run' = $2)`

func goingDetachedField(field string, count int) []goingplan.UndoField {
	switch {
	case count == 1:
		return []goingplan.UndoField{{Field: field, Message: "1 anchored in the edited blocks stays detached from its words; Undo does not attach it again"}}
	case count > 1:
		return []goingplan.UndoField{{Field: field, Message: fmt.Sprintf("%d anchored in the edited blocks stay detached from their words; Undo does not attach them again", count)}}
	}
	return nil
}

func (s *Server) goingCallLeft(ctx context.Context, run string, effect *goingplan.Effect, line goingplan.UndoLine) ([]goingplan.UndoField, error) {
	left, err := s.goingCallBesideOf(ctx, run, effect, line)
	return goingMarkedBeside(left), err
}

func (s *Server) goingCallBesideOf(ctx context.Context, run string, effect *goingplan.Effect, line goingplan.UndoLine) ([]goingplan.UndoField, error) {
	if effect.Undo == nil || !slices.ContainsFunc(line.Fields, func(field goingplan.UndoField) bool { return field.OK }) {
		return nil, nil
	}
	pool, undo := s.Deps.Store.Pool, *effect.Undo
	comment, onComment := strings.CutPrefix(undo.Path, "/api/v2/comments/")
	artifact, onArtifact := strings.CutPrefix(undo.Path, "/api/v2/artifacts/")
	switch {
	case undo.Method == http.MethodDelete && onComment && !strings.Contains(comment, "/"):
		left := []goingplan.UndoField{{Field: "comment", Message: "deleted; the conversation keeps its place as a deleted comment"}}
		var reopened bool
		if err := pool.QueryRow(ctx, goingReopenedStatement, comment, run).Scan(&reopened); err != nil {
			return nil, err
		}
		if reopened {
			left = append(left, goingplan.UndoField{Field: "thread", Message: "the reply opened its resolved thread again; Undo does not resolve it"})
		}
		return left, nil
	case undo.Method == http.MethodPut && onComment && strings.HasSuffix(comment, "/body"):
		return []goingplan.UndoField{{Field: "comment", Message: "marked edited; its earlier words stay in its history"}}, nil
	case undo.Method == http.MethodPut && onComment && strings.HasSuffix(comment, "/state") && undo.Body["state"] == "rejected":
		return []goingplan.UndoField{{Field: "comment", Message: "rejected; the suggestion stays in the conversation as rejected"}}, nil
	case undo.Method == http.MethodPost && onArtifact && strings.HasSuffix(artifact, "/block-edits"):
		var comments, questions int
		if err := pool.QueryRow(ctx, goingDetachedStatement, strings.TrimSuffix(artifact, "/block-edits"), run, goingEditedBlocks(undo.Body)).Scan(&comments, &questions); err != nil {
			return nil, err
		}
		return append(goingDetachedField("comments", comments), goingDetachedField("questions", questions)...), nil
	}
	return nil, nil
}
