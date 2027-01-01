package going

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/cybermonklabs/legion/packages/envoy/dispatchbody/lineending"
	"github.com/cybermonklabs/legion/packages/envoy/going/agentwire"
	"github.com/cybermonklabs/legion/packages/envoy/going/chips"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/access"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core/conversationkit"
	askrows "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/asks/rows"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/goingrun"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/model"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/refs"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	dispatchtext "github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/text"
)

const (
	goingReplyFrame = "reply"
	goingBlockFrame = "block"
)

func goingKeepLinkWords(ctx context.Context, q core.Queryer, run string, caller model.Actor, viewer model.Viewer, frames []goingrun.Frame) (goingrun.Sources, error) {
	results := &goingRunResults{ctx: ctx, q: q, run: run}
	items := &goingAnswerItems{ctx: core.WithHeldViewer(ctx, viewer), q: q, run: run,
		reader: refs.VisibilityArg(caller), sees: access.VisibilityArgument(viewer)}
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
			return goingrun.Sources{}, err
		}
		if kept == reply.Text {
			continue
		}
		var fields map[string]json.RawMessage
		if err := json.Unmarshal(frame.Data, &fields); err != nil {
			return goingrun.Sources{}, fmt.Errorf("read the reply frame of run %s: %w", run, err)
		}
		fields["text"], _ = json.Marshal(kept)
		frames[at].Data, _ = json.Marshal(fields)
	}
	return items.sources, nil
}

func goingStoredAnswer(text string, results *goingRunResults, items *goingAnswerItems) (string, error) {
	text = lineending.ToLF(text)
	dropped := dispatchtext.DropFences(text, results.drawnFence)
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
	q           core.Queryer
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
		return !wordsFollowJSON(body)
	}
	var written any
	if json.Unmarshal([]byte(body), &written) != nil || !r.loadBlocks() {
		return false
	}
	return slices.ContainsFunc(r.blocks, func(block any) bool { return reflect.DeepEqual(block, written) })
}

func wordsFollowJSON(body string) bool {
	values := json.NewDecoder(strings.NewReader(body))
	for held := false; ; held = true {
		var value json.RawMessage
		if err := values.Decode(&value); err != nil {
			return held && !errors.Is(err, io.EOF)
		}
	}
}

var (
	goingAnswerIssueQuery = `select i.project_key, i.status, i.title from issues i where i.key = $1 and ` +
		refs.VisibleKind("issue", "i.key", "$2") + ` and ` + access.ProjectClause("i.project_key", "$3")
	goingAnswerDocumentQuery = `select coalesce(a.project_key, ''), a.name from artifacts a where a.ref_key = $1 and ` +
		refs.VisibleKind("artifact", "a.ref_key", "$2") + ` and ` + access.DocumentClause("a", "$3")
	goingAnswerAskQuery = `select coalesce(k.project_key, ''), k.question from ` + askrows.Seen("$3", askrows.ID, askrows.ProjectKey, askrows.Question) + ` k where k.id = ` + store.CastableUUID("$1::text") + ` and ` +
		refs.VisibleKind("ask", "k.id::text", "$2")
	goingAnswerCommentQuery = `select coalesce(` + access.KeyProjectSQL("c.issue_key") + `, (select d.project_key from artifacts d where d.id = c.artifact_id), ''),
		c.body, coalesce(c.author->>'kind', ''), coalesce(c.author->>'id', '') from comments c
		where c.id = ` + store.CastableUUID("$1::text") + ` and ` +
		refs.VisibleKind("comment", "c.id::text", "$2") + ` and ` + access.ItemClause("c", "$3")
	goingAnswerMessageQuery = `select coalesce(` + access.KeyProjectSQL("m.issue_key") + `, ''), m.body from messages m where m.id = ` + store.CastableUUID("$1::text") +
		` and coalesce(m.issue_key, '') = $2 and ` + refs.VisibleKind("message", "m.id::text", "$3") +
		` and ` + access.MessageClause("m", "$4")
)

type goingAnswerItems struct {
	ctx     context.Context
	q       core.Queryer
	run     string
	reader  any
	sees    []byte
	rows    map[goingItemRead][]string
	sources goingrun.Sources
	err     error
}

type goingItemRead struct {
	query, args string
}

func (r *goingAnswerItems) IssueChip(key string) (string, string, bool) {
	var status, title string
	found := r.read(goingAnswerIssueQuery, []*string{&status, &title}, key)
	return status, title, found
}

func (r *goingAnswerItems) DocumentName(owner, slug string) (string, bool) {
	var name string
	found := r.read(goingAnswerDocumentQuery, []*string{&name}, owner+"/"+slug)
	return name, found
}

func (r *goingAnswerItems) ItemText(kind, issue, id string) (string, bool) {
	var written string
	var found bool
	switch kind {
	case "ask":
		found = r.read(goingAnswerAskQuery, []*string{&written}, id)
	case "comment":
		var author model.Actor
		found = r.read(goingAnswerCommentQuery, []*string{&written, &author.Kind, &author.ID}, id)
		shown := []model.Comment{{Body: written, Author: author}}
		conversationkit.ProjectStatusComments(r.ctx, shown)
		written = shown[0].Body
	case "message":
		found = r.read(goingAnswerMessageQuery, []*string{&written}, id, issue)
	}
	return written, found
}

func (r *goingAnswerItems) read(query string, into []*string, args ...any) bool {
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
	var project string
	scanned := []any{&project}
	for _, value := range into {
		scanned = append(scanned, value)
	}
	err := r.q.QueryRow(r.ctx, query, append(args, r.reader, r.sees)...).Scan(scanned...)
	var row []string
	switch {
	case errors.Is(err, pgx.ErrNoRows):
	case err != nil:
		r.err = fmt.Errorf("read an item the answer of run %s links: %w", r.run, err)
		return false
	default:
		if project == "" {
			r.sources.Every = true
		} else {
			r.sources.Named = append(r.sources.Named, project)
		}
		row = make([]string, len(into))
		for at, value := range into {
			row[at] = *value
			r.sources.Named = append(r.sources.Named, projectsNamedIn([]byte(*value))...)
		}
	}
	if r.rows == nil {
		r.rows = map[goingItemRead][]string{}
	}
	r.rows[key] = row
	return row != nil
}
