package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/going/chips"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	goingReplyFrame = "reply"
	goingBlockFrame = "block"
)

func (s *server) goingKeepLinkWords(ctx context.Context, q queryer, run string, caller model.Actor, frames []goingrun.Frame) error {
	viewer, err := access.Resolve(ctx, q, caller)
	if err != nil {
		return err
	}
	results := &goingRunResults{ctx: ctx, q: q, run: run}
	items := &goingAnswerItems{ctx: ctx, q: q, run: run, reader: refs.VisibilityArg(caller),
		visibility: access.VisibilityArgument(viewer)}
	stored := map[int][]byte{}
	for at, frame := range frames {
		var reply struct {
			Text  string   `json:"text"`
			Tools []string `json:"tools"`
		}
		if frame.Name != goingReplyFrame || json.Unmarshal(frame.Data, &reply) != nil || reply.Text == "" || len(reply.Tools) > 0 {
			continue
		}
		kept, err := goingStoredAnswer(reply.Text, results, items)
		if err != nil {
			return err
		}
		if kept == reply.Text {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(frame.Data, &fields); err != nil {
			return fmt.Errorf("read the reply frame of run %s: %w", run, err)
		}
		fields["text"], _ = json.Marshal(kept)
		stored[at], _ = json.Marshal(fields)
	}
	if len(items.unfilled) != 0 {
		return &goingUnfilledSources{sources: items.unfilled}
	}
	for at, data := range stored {
		frames[at].Data = data
	}
	return nil
}

func goingStoredAnswer(text string, results *goingRunResults, items *goingAnswerItems) (string, error) {
	dropped := chips.DropCodeBlocks(text, results.drawnFence)
	if results.err != nil {
		return "", results.err
	}
	linked := chips.LinkBareKeys(dropped, func(key string) bool {
		if !results.returned(key) {
			return false
		}
		_, _, issue := items.IssueChip(key)
		return issue
	})
	if results.err != nil {
		return "", results.err
	}
	if items.err != nil {
		return "", items.err
	}
	kept := chips.KeepLinkWords(linked, items)
	if items.err != nil {
		return "", items.err
	}
	return kept, nil
}

type goingRunResults struct {
	ctx         context.Context
	q           queryer
	run         string
	results     []string
	blocks      []any
	read, drawn bool
	err         error
}

func (r *goingRunResults) returned(key string) bool {
	if !r.read && r.err == nil {
		r.read = true
		rows, err := r.q.Query(r.ctx, `
			select body->>'result' from going_run_steps
			where run_id = $1::uuid and kind = $2 and body->>'result' is not null
			order by step
		`, r.run, agentwire.StepTool)
		if err == nil {
			r.results, err = pgx.CollectRows(rows, pgx.RowTo[string])
		}
		if err != nil {
			r.err = fmt.Errorf("read the tool results of run %s: %w", r.run, err)
		}
	}
	return r.err == nil && slices.ContainsFunc(r.results, func(result string) bool { return chips.HoldsKey(result, key) })
}

func (r *goingRunResults) loadBlocks() bool {
	if r.drawn || r.err != nil {
		return r.err == nil
	}
	r.drawn = true
	rows, err := r.q.Query(r.ctx, `select data from going_run_events where run_id = $1::uuid and name = $2`, r.run, goingBlockFrame)
	var frames [][]byte
	if err == nil {
		frames, err = pgx.CollectRows(rows, pgx.RowTo[[]byte])
	}
	if err != nil {
		r.err = fmt.Errorf("read the blocks run %s drew: %w", r.run, err)
		return false
	}
	for _, data := range frames {
		var block any
		if json.Unmarshal(data, &block) == nil {
			r.blocks = append(r.blocks, block)
		}
	}
	return true
}

const goingDrawFence = "draw"

func (r *goingRunResults) drawnFence(info, body string) bool {
	if words := strings.Fields(info); len(words) > 0 && strings.EqualFold(words[0], goingDrawFence) {
		return true
	}
	var written any
	if json.Unmarshal([]byte(body), &written) != nil || !r.loadBlocks() {
		return false
	}
	return slices.ContainsFunc(r.blocks, func(block any) bool { return reflect.DeepEqual(block, written) })
}

var (
	goingAnswerIssueQuery = `select i.status, i.title, i.project_key, null::text, null::text[], '{}'::text[], false, '{}'::text[], i.key from issues i where i.key = $1 and ` +
		refs.VisibleKind("issue", "i.key", "$2") + ` and ` + access.StoredRowReadable("issues", "i", "$3")
	goingAnswerDocumentQuery = `select a.name, a.subject_project, a.owner, a.parties, '{}'::text[], false, '{}'::text[], a.id::text from artifacts a where a.ref_key = $1 and ` +
		refs.VisibleKind("artifact", "a.ref_key", "$2") + ` and ` + access.StoredRowReadable("artifacts", "a", "$3")
	goingAnswerAskQuery = `select k.question, k.project_key, null::text, null::text[], '{}'::text[], false, '{}'::text[], k.id::text from asks k where k.id = ` + store.BoundUUID("$1") + ` and ` +
		refs.VisibleKind("ask", "k.id::text", "$2") + ` and ` + access.StoredRowReadable("asks", "k", "$3")
	goingAnswerCommentQuery = `select c.body, c.project_key, null::text, null::text[], '{}'::text[], false, '{}'::text[], c.id::text from comments c where c.id = ` + store.BoundUUID("$1") + ` and ` +
		refs.VisibleKind("comment", "c.id::text", "$2") + ` and ` + access.StoredRowReadable("comments", "c", "$3")
	goingAnswerMessageQuery = `select m.body, m.project_key, m.owner, m.parties, m.target_project_keys, coalesce(m.target_owner_required, false), m.target_parties, m.id::text from messages m where m.id = ` + store.BoundUUID("$1") +
		` and coalesce(m.issue_key, '') = $2 and ` + refs.VisibleKind("message", "m.id::text", "$3") + ` and ` + access.StoredRowReadable("messages", "m", "$4")
)

<<<<<<< 05a4f6ee
func goingStoredSourceSeen(table, alias, parameter string) string {
	predicate, err := store.RowSecurityPredicate(store.RowSecurityClasses, table, alias, store.RowSecurityViewer{
		Projects: access.ViewerProjects(parameter),
		Open:     access.ViewerFlag(parameter, "open"),
		Parties:  `array_remove(array['person:' || (` + access.ViewerPerson(parameter) + `)], null)`,
	})
	if err != nil {
		panic(err)
	}
	return predicate
}

||||||| d853902591c6066fe414bd7f2036c97f2a665487
func goingStoredSourceSeen(table, alias, parameter string) string {
	predicate, err := store.RowSecurityPredicate(store.RowSecurityClasses, table, alias, store.RowSecurityViewer{
		Projects: `array(select jsonb_array_elements_text(` + parameter + `::jsonb->'sees'))`,
		Open:     access.ViewerFlag(parameter, "open"),
		Parties:  `array_remove(array['person:' || (` + access.ViewerPerson(parameter) + `)], null)`,
	})
	if err != nil {
		panic(err)
	}
	return predicate
}

=======
>>>>>>> origin/legion/i19-e812
type goingAnswerItems struct {
	ctx        context.Context
	q          queryer
	run        string
	reader     any
	rows       map[goingItemRead][]string
	unfilled   []displaymodel.SearchProtection
	err        error
	visibility []byte
}

type goingItemRead struct {
	query, args string
}

func (r *goingAnswerItems) IssueChip(key string) (string, string, bool) {
	var status, title string
	found := r.read("issues", goingAnswerIssueQuery, []*string{&status, &title}, key)
	return status, title, found
}

func (r *goingAnswerItems) DocumentName(owner, slug string) (string, bool) {
	var name string
	found := r.read("artifacts", goingAnswerDocumentQuery, []*string{&name}, owner+"/"+slug)
	return name, found
}

func (r *goingAnswerItems) ItemText(kind, issue, id string) (string, bool) {
	var written string
	var found bool
	switch kind {
	case "ask":
		found = r.read("asks", goingAnswerAskQuery, []*string{&written}, id)
	case "comment":
		found = r.read("comments", goingAnswerCommentQuery, []*string{&written}, id)
	case "message":
		found = r.read("messages", goingAnswerMessageQuery, []*string{&written}, id, issue)
	}
	return written, found
}

func (r *goingAnswerItems) read(table, query string, into []*string, args ...any) bool {
	if r.err != nil {
		return false
	}
	key := goingItemRead{query: query, args: fmt.Sprintf("%q", args)}
	if row, held := r.rows[key]; held {
		for at, value := range row {
			*into[at] = value
		}
		return row != nil
	}
	scanned := make([]any, len(into), len(into)+7)
	for at, value := range into {
		scanned[at] = value
	}
	var source displaymodel.SearchProtection
	scanned = append(scanned, &source.Project, &source.Owner, &source.Parties,
		&source.TargetProjectKeys, &source.TargetOwnerRequired, &source.TargetParties, &source.ID)
	err := r.q.QueryRow(r.ctx, query, append(args, r.reader, r.visibility)...).Scan(scanned...)
	var row []string
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		r.err = fmt.Errorf("read an item the answer of run %s links: %w", r.run, err)
		return false
	default:
		var protection goingCopyProtection
		protection.add(store.SourceOf(table, source.ID, source))
		r.unfilled = append(r.unfilled, protection.unfilled...)
		protection.unfilled = nil
		if err := keepGoingCopyProtection(r.ctx, r.q, keepGoingRunProtection, r.run, protection); err != nil {
			r.err = err
			return false
		}
		row = make([]string, len(into))
		for at, value := range into {
			row[at] = *value
		}
	}
	if r.rows == nil {
		r.rows = map[goingItemRead][]string{}
	}
	r.rows[key] = row
	return row != nil
}
