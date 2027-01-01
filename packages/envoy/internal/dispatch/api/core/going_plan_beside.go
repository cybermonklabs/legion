package core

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
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// Withdrew keeps the ids of the open questions the close of the row's issue withdrew, for the
// row's landing. A close of another issue in the same write is no change of the row's.
func (m *GoingRouteMutation) Withdrew(key string, withdrawn []asks.Ask) {
	if m != nil && m.Item == key {
		m.withdrawn = AskIDs(withdrawn)
	}
}

// Stopped keeps how many open issues under the row's issue its write told to stop, for the row's
// landing.
func (m *GoingRouteMutation) Stopped(key string, recipients []string) {
	if m != nil && m.Item == key {
		m.stopped = len(recipients)
	}
}

func (m *GoingRouteMutation) beside(before, after model.Issue) *goingplan.Beside {
	beside := goingplan.Beside{Withdrawn: m.withdrawn, Stopped: m.stopped}
	if before.Claim != nil && after.Claim == nil && !slices.Contains(m.Fields, "claim") {
		beside.Released = &goingplan.Holder{Kind: before.Claim.Actor.Kind, ID: before.Claim.Actor.ID}
	}
	if len(beside.Withdrawn) == 0 && beside.Released == nil && beside.Stopped == 0 {
		return nil
	}
	return &beside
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
	}
	if moves && isBacklogStatus(*after.Status) && !isBacklogStatus(*before.Status) ||
		before.Labels != nil && after.Labels != nil && carriesLegion(*before.Labels) && !carriesLegion(*after.Labels) {
		rows, err := b.Q.Query(ctx, stopFanoutWalkStatement, shown.Issue)
		if err != nil {
			return err
		}
		recipients, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return err
		}
		switch {
		case len(recipients) == 1:
			also = append(also, "stops 1 open issue under it")
		case len(recipients) > 1:
			also = append(also, fmt.Sprintf("stops %d open issues under it", len(recipients)))
		}
	}
	if len(also) != 0 {
		shown.Also = "Also " + strings.Join(also, " and ") + "."
	}
	return nil
}

func (b *PlanBackend) closingWords(ctx context.Context, key string) ([]string, error) {
	issue, err := b.Issue(ctx, key)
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

const goingReopensStatement = `select coalesce((select resolved and not (suggestion is not null and
	jsonb_typeof(suggestion->'accepted') is not distinct from 'boolean') from comments where id::text = $1 and deleted_at is null), false)`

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
	switch {
	case call.Method == http.MethodPost && (strings.HasPrefix(call.Path, "/api/v2/issues/") || strings.HasPrefix(call.Path, "/api/v2/artifacts/")) && strings.HasSuffix(call.Path, "/comments"):
		root, _ := call.Body["reply_to"].(string)
		if root == "" {
			return nil
		}
		var reopens bool
		if err := b.Q.QueryRow(ctx, goingReopensStatement, root).Scan(&reopens); err != nil {
			return err
		}
		if reopens {
			also = "opens the resolved thread again"
		}
	case call.Method == http.MethodPost && strings.HasPrefix(call.Path, "/api/v2/artifacts/") && strings.HasSuffix(call.Path, "/block-edits"):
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
		artifact := strings.TrimSuffix(strings.TrimPrefix(call.Path, "/api/v2/artifacts/"), "/block-edits")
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
	rest, document := strings.CutPrefix(call.Path, "/api/v2/artifacts/")
	artifact, edited := strings.CutSuffix(rest, "/block-edits")
	edits, _ := call.Body["edits"].([]any)
	if call.Method != http.MethodPost || !document || !edited || artifact == "" || strings.Contains(artifact, "/") || len(edits) == 0 {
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
