package going

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

func (s *Server) goingBesideLeft(ctx context.Context, tx pgx.Tx, reader *PlanBackend, effect *goingplan.Effect, line goingplan.UndoLine) ([]goingplan.UndoField, error) {
	left, err := s.goingBesideOf(ctx, tx, reader, effect, line)
	return goingMarkedBeside(left), err
}

func goingMarkedBeside(fields []goingplan.UndoField) []goingplan.UndoField {
	for i := range fields {
		fields[i].Beside = true
	}
	return fields
}

func (s *Server) goingBesideOf(ctx context.Context, tx pgx.Tx, reader *PlanBackend, effect *goingplan.Effect, line goingplan.UndoLine) ([]goingplan.UndoField, error) {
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
	if len(beside.Stopped) != 0 && reversed("") {
		stopped, one, err := reader.stoppedBeneath(ctx, beside.Stopped)
		if err != nil {
			return nil, err
		}
		again := "them"
		if one {
			again = "it"
		}
		if stopped != "" {
			left = append(left, goingplan.UndoField{Field: "stops", Message: "told " + stopped + " to stop; Undo does not start " + again + " again"})
		}
	}
	if !reversed("status") {
		return left, nil
	}
	reopened, err := reader.seenOf(ctx, beside.Reopened)
	if err != nil {
		return nil, err
	}
	if len(reopened) != 0 {
		again := "them"
		if len(reopened) == 1 {
			again = "it"
		}
		left = append(left, goingplan.UndoField{Field: "parents", Message: "the reopen also reopened " + goingNamedKeys(reopened) + " above it; Undo does not close " + again + " again"})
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
		issue, err := issuekit.Of(s.Server).LoadIssue(ctx, tx, effect.Item)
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
			where (e.issue_key = c.issue_key or e.artifact_id = c.artifact_id) and e.type = 'comment.anchor_refreshed' and e.payload->>'id' = c.id::text
			and coalesce((e.payload->'anchor'->>'orphaned')::boolean, false) and e.actor->'act'->>'run' = $2
			and (e.payload->>'cleared_block_id' = any($3::text[]) or e.payload->'anchor'->>'block_id' = any($3::text[])))),
	(select count(*) from asks a where a.anchor->>'artifact_id' = $1
		and coalesce((a.anchor->>'orphaned')::boolean, false) and exists (select 1 from events e
			where e.issue_key = a.issue_key and e.type = 'ask.anchor_refreshed' and e.payload->>'id' = a.id::text
			and coalesce((e.payload->'anchor'->>'orphaned')::boolean, false) and e.actor->'act'->>'run' = $2
			and (e.payload->>'cleared_block_id' = any($3::text[]) or e.payload->'anchor'->>'block_id' = any($3::text[]))))`

func goingEditedBlocks(called json.RawMessage) []string {
	var edits []struct {
		Block string `json:"block"`
	}
	if json.Unmarshal(called, &edits) != nil {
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
	artifact, edited := s.GoingAPI.EditedDocument(undo.Method, undo.Path)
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
	case edited:
		var comments, questions int
		if err := pool.QueryRow(ctx, goingDetachedStatement, artifact, run, goingEditedBlocks(effect.After["edits"])).Scan(&comments, &questions); err != nil {
			return nil, err
		}
		return append(goingDetachedField("comments", comments), goingDetachedField("questions", questions)...), nil
	}
	return nil, nil
}

func (b *PlanBackend) sayBeside(ctx context.Context, shown *goingplan.Observation) error {
	if shown.Keeps != goingtools.Field || shown.Issue == "" {
		return nil
	}
	var before, after struct {
		Status *string   `json:"status"`
		Labels *[]string `json:"labels"`
	}
	if json.Unmarshal(shown.Before, &before) != nil || json.Unmarshal(shown.After, &after) != nil {
		return nil
	}
	var also []string
	moves := before.Status != nil && after.Status != nil && *before.Status != *after.Status
	if moves && *after.Status == "done" {
		closing, err := b.closingWords(ctx, shown.Issue)
		if err != nil {
			return err
		}
		also = append(also, closing...)
		if err := b.Q.QueryRow(ctx, `select coalesce(array_agg(id::text), '{}') from asks where issue_key = $1`, shown.Issue).Scan(&shown.Asks); err != nil {
			return err
		}
	}
	if moves && *before.Status == "done" {
		reopened, err := b.reopenedAbove(ctx, shown.Issue)
		if err != nil {
			return err
		}
		if len(reopened) != 0 {
			also = append(also, "reopens "+goingNamedKeys(reopened)+" above it")
		}
	}
	var was, now model.Issue
	if moves {
		was.Status, now.Status = *before.Status, *after.Status
	}
	if before.Labels != nil && after.Labels != nil {
		was.Labels, now.Labels = *before.Labels, *after.Labels
	}
	if _, stops := issuekit.StopCauseOf(was, now, false); stops {
		recipients, err := issuekit.StopFanoutRecipients(ctx, b.Q, shown.Issue)
		if err != nil {
			return err
		}
		if err := b.Q.QueryRow(ctx, goingUnderStatement, shown.Issue, core.ParentDepthCap).Scan(&shown.Under); err != nil {
			return err
		}
		stopped, _, err := b.stoppedBeneath(ctx, recipients)
		if err != nil {
			return err
		}
		if stopped != "" {
			also = append(also, "stops "+stopped)
		}
	}
	if len(also) != 0 {
		shown.Also = "Also " + strings.Join(also, " and ") + "."
	}
	return nil
}

func (b *PlanBackend) stoppedBeneath(ctx context.Context, keys []string) (words string, one bool, err error) {
	seen, err := b.seenOf(ctx, keys)
	switch {
	case err != nil || len(seen) == 0:
		return "", false, err
	case len(seen) < len(keys):
		return "the open issues under it", false, nil
	case len(keys) == 1:
		return "1 open issue under it", true, nil
	}
	return fmt.Sprintf("%d open issues under it", len(keys)), false, nil
}

func (b *PlanBackend) reopenedAbove(ctx context.Context, key string) ([]string, error) {
	above, err := refs.IssueAncestors(ctx, b.Q, key)
	if err != nil {
		return nil, err
	}
	rows, err := issuekit.ReadIssueWriteRows(ctx, b.Q, above)
	if err != nil {
		return nil, err
	}
	var reopened []string
	for row := range b.server.Deps.ParentStatusRule.AncestorsToReopen(above, rows) {
		reopened = append(reopened, row.Key)
	}
	return b.seenOf(ctx, reopened)
}

func (b *PlanBackend) seenOf(ctx context.Context, keys []string) ([]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	visible, err := b.VisibleIssues(ctx, keys)
	if err != nil {
		return nil, err
	}
	return slices.DeleteFunc(slices.Clone(keys), func(key string) bool { return !visible[key] }), nil
}

func goingNamedKeys(keys []string) string {
	if len(keys) == 1 {
		return keys[0]
	}
	return strings.Join(keys[:len(keys)-1], ", ") + " and " + keys[len(keys)-1]
}

func (b *PlanBackend) closingWords(ctx context.Context, key string) ([]string, error) {
	issue, err := b.IssueForAPI(ctx, key)
	if err != nil || issue.ClosedAt != nil {
		return nil, err
	}
	var open int
	if err := b.Q.QueryRow(ctx, `select count(*) from asks a where a.issue_key = $1 and `+askrows.RowOpenOf("a"), issue.Key).Scan(&open); err != nil {
		return nil, err
	}
	var words []string
	switch {
	case open == 1:
		words = append(words, "withdraws 1 open question")
	case open > 1:
		words = append(words, fmt.Sprintf("withdraws %d open questions", open))
	}
	if issue.Claim != nil {
		words = append(words, "releases the claim")
	}
	return words, nil
}

const goingUnderStatement = `with recursive below as (
	select key, 1 as depth, array[$1::text, key] as path from issues where parent_key = $1 and key <> $1
	union all
	select i.key, b.depth + 1, b.path || i.key from below b join issues i on i.parent_key = b.key
	where b.depth < $2 and not (i.key = any(b.path)))
	select coalesce(array_agg(key), '{}') from below`

const goingReopensStatement = `select coalesce((select resolved and not (suggestion is not null and
	jsonb_typeof(suggestion->'accepted') is not distinct from 'boolean') from comments where id = (select coalesce(reply_to, id)
	from comments where id::text = $1 and $2 in (issue_key, artifact_id::text) and deleted_at is null)), false)`

const goingAnchoredStatement = `select
	(select count(*) from comments where deleted_at is null and anchor->>'artifact_id' = $1
		and anchor->>'block_id' = any($2::text[]) and not coalesce((anchor->>'orphaned')::boolean, false)),
	(select count(*) from asks where anchor->>'artifact_id' = $1
		and anchor->>'block_id' = any($2::text[]) and not coalesce((anchor->>'orphaned')::boolean, false))`

func goingCounted(count int, one, many string) []string {
	switch {
	case count == 1:
		return []string{"1 " + one}
	case count > 1:
		return []string{fmt.Sprintf("%d %s", count, many)}
	}
	return nil
}

func (b *PlanBackend) sayCallBeside(ctx context.Context, change agentwire.PlanChange, shown *goingplan.Observation) error {
	var call struct {
		Method string         `json:"method"`
		Path   string         `json:"path"`
		Body   map[string]any `json:"body"`
	}
	if json.Unmarshal(change.Arguments, &call) != nil {
		return nil
	}
	also := ""
	artifact, edited := b.server.GoingAPI.EditedDocument(call.Method, call.Path)
	switch {
	case call.Method == http.MethodPost && (strings.HasPrefix(call.Path, "/api/v2/issues/") || strings.HasPrefix(call.Path, "/api/v2/artifacts/")) && strings.HasSuffix(call.Path, "/comments"):
		root := goingplan.RepliesTo(call.Path, call.Body)
		if root == "" {
			return nil
		}
		var reopens bool
		if err := b.Q.QueryRow(ctx, goingReopensStatement, root, strings.Split(strings.TrimPrefix(call.Path, "/api/v2/"), "/")[1]).Scan(&reopens); err != nil {
			return err
		}
		if reopens {
			also = "opens the resolved thread again"
		}
	case call.Method == http.MethodPut && strings.HasPrefix(call.Path, "/api/v2/issues/") && strings.HasSuffix(call.Path, "/state") && call.Body["state"] != "done":
		key := strings.TrimSuffix(strings.TrimPrefix(call.Path, "/api/v2/issues/"), "/state")
		if !text.IsIssueKey(key) {
			return nil
		}
		issue, err := b.IssueForAPI(ctx, key)
		if err != nil || issue.ClosedAt == nil {
			return err
		}
		reopened, err := b.reopenedAbove(ctx, issue.Key)
		if err != nil {
			return err
		}
		if len(reopened) != 0 {
			also = "reopens " + goingNamedKeys(reopened) + " above it"
		}
	case edited:
		edits, _ := call.Body["edits"].([]any)
		blocks := make([]string, 0, len(edits))
		for _, edit := range edits {
			if named, ok := edit.(map[string]any); ok {
				if block, ok := named["block"].(string); ok {
					blocks = append(blocks, block)
				}
			}
		}
		var comments, questions int
		if err := b.Q.QueryRow(ctx, goingAnchoredStatement, artifact, blocks).Scan(&comments, &questions); err != nil {
			return err
		}
		if anchored := append(goingCounted(comments, "comment", "comments"), goingCounted(questions, "question", "questions")...); len(anchored) != 0 {
			also = "detaches " + strings.Join(anchored, " and ") + " anchored in these blocks"
		}
	}
	if also != "" {
		shown.Also = "Also " + also + "."
	}
	return nil
}

type goingBlockRange struct {
	ID   string `json:"id"`
	From int    `json:"from"`
	To   int    `json:"to"`
}

type goingBlockText struct {
	Block    string `json:"block"`
	Markdown string `json:"markdown"`
}

func (b *PlanBackend) callWas(ctx context.Context, call goingapi.Call) json.RawMessage {
	artifact, edited := b.server.GoingAPI.EditedDocument(call.Method, call.Path)
	edits, _ := call.Body["edits"].([]any)
	if !edited || len(edits) == 0 {
		return nil
	}
	status, body, _, err := b.Get(ctx, "/api/v2/artifacts/"+url.PathEscape(artifact)+"?include=text,blocks")
	if err != nil || status != http.StatusOK {
		return nil
	}
	var read struct {
		Markdown string            `json:"markdown"`
		Blocks   []goingBlockRange `json:"blocks"`
	}
	if json.Unmarshal(body, &read) != nil {
		return nil
	}
	texts := make([]goingBlockText, 0, len(edits))
	for _, edit := range edits {
		named, _ := edit.(map[string]any)
		id, _ := named["block"].(string)
		at := slices.IndexFunc(read.Blocks, func(block goingBlockRange) bool { return block.ID == id })
		if id == "" || at < 0 {
			return nil
		}
		block := read.Blocks[at]
		if block.From < 0 || block.From > block.To || block.To > len(read.Markdown) {
			return nil
		}
		texts = append(texts, goingBlockText{Block: id, Markdown: read.Markdown[block.From:block.To]})
	}
	before, err := json.Marshal(map[string][]goingBlockText{"edits": texts})
	if err != nil {
		return nil
	}
	return before
}
