package harness

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/sjawhar/envoy/dispatchbody/lineending"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	apiasks "github.com/sjawhar/envoy/internal/dispatch/api/asks"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/ownerrule"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/reviewer"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The tools of a harness run: two reads, and the one tool through which the run's model writes the
// result of its feature.
const (
	toolRead              = "dispatch_read"
	toolSearch            = "dispatch_search"
	toolSubmitRewrite     = "submit_rewrite"
	toolRecordDefinitions = "record_definitions"
)

// resultLimit bounds the text of one tool result; a longer answer is cut at a rune's start and says so.
const resultLimit = 32 << 10

// The reads a harness run's tools make, each the route that answers a person's own read of it.
const (
	issueReadPattern      = "/api/v2/issues/{key}"
	askReadPattern        = "/api/v2/asks/{id}"
	commentReadPattern    = "/api/v2/comments/{id}"
	definitionReadPattern = "/api/v2/definitions/{id}"
	searchPattern         = "/api/v2/search-results"
)

var readPatterns = []string{issueReadPattern, askReadPattern, commentReadPattern, definitionReadPattern, searchPattern}

// The rows of the run tools, which no route table holds: only the MCP server calls them, through
// ServerHarnessState.HarnessRoutes, behind every layer a write of the table has.
const (
	submitRewritePattern     = "/harness-runs/{run}/submit-rewrite"
	recordDefinitionsPattern = "/harness-runs/{run}/record-definitions"
)

var readSchema = json.RawMessage(`{"type":"object","properties":{` +
	`"kind":{"type":"string","enum":["issue","ask","comment"]},` +
	`"id":{"type":"string","description":"The issue's key, or the ask's or the comment's id."}},` +
	`"required":["kind","id"]}`)

var searchSchema = json.RawMessage(`{"type":"object","properties":{` +
	`"q":{"type":"string","description":"The words to search for."},` +
	`"project":{"type":"string","description":"A project key, to search that project alone."},` +
	`"kind":{"type":"string","enum":["issue","document","comment","ask","message"]},` +
	`"limit":{"type":"integer","minimum":1,"maximum":50}},` +
	`"required":["q"]}`)

// tools are the tools a run of kind may call, in the order tools/list gives them, with the run's
// rewrite schema for the text its basis holds.
func tools(run Run) []*mcp.Tool {
	listed := []*mcp.Tool{
		{Name: toolRead, Description: "Read one Dispatch issue, ask or comment, as the person this run acts for reads it.", InputSchema: readSchema},
		{Name: toolSearch, Description: "Search Dispatch, as the person this run acts for searches it.", InputSchema: searchSchema},
	}
	switch run.Kind {
	case kindRewrite:
		basis, _ := basisOf(run)
		listed = append(listed, &mcp.Tool{
			Name:        toolSubmitRewrite,
			Description: "Submit the rewritten question. Dispatch applies it once, only where it keeps every rule of what a rewrite keeps.",
			InputSchema: reviewer.RewriteToolSchema(basis.kind(), basis.Instructions != ""),
		})
	case kindDefine:
		listed = append(listed, &mcp.Tool{
			Name:        toolRecordDefinitions,
			Description: "Record the definitions of the selected words. Dispatch records them once.",
			InputSchema: reviewer.DefineToolSchema(),
		})
	}
	return listed
}

// RewriteBasis is what a harness run of Rewrite showed its model, as harness_runs.rewrite_basis keeps
// it: the run, the record and the person's instructions, and on the refine turn what the first turn
// applied with the asking session's answer to the side question.
type RewriteBasis struct {
	Run          string
	Record       reviewer.Record
	Instructions string
	Applied      *AppliedBasis `json:",omitempty"`
	SideAnswer   string        `json:",omitempty"`
	SideMessage  string        `json:",omitempty"`
}

// AppliedBasis is what the first turn of a harness run's Rewrite applied: the ask's edited_at that its
// submit answered, and the wording before it.
type AppliedBasis struct {
	EditedAt string
	Original model.TextWording
}

func (b RewriteBasis) kind() reviewer.Kind {
	if b.Record.Text.Kind == "" {
		return reviewer.KindAsk
	}
	return b.Record.Text.Kind
}

var errNoBasis = errors.New("the run has no wording of the question to rewrite")

func basisOf(run Run) (RewriteBasis, error) {
	var basis RewriteBasis
	if len(run.Basis) == 0 || json.Unmarshal(run.Basis, &basis) != nil || basis.Run != run.ID.String() {
		return RewriteBasis{}, errNoBasis
	}
	return basis, nil
}

// routeCall is one call of a route through HarnessRoutes.
type routeCall struct {
	method, path string
	body         []byte
	key          string
}

// routeAnswer is what a route answered a call, which becomes the tool's result.
type routeAnswer struct {
	header http.Header
	body   bytes.Buffer
	status int
}

func (a *routeAnswer) Header() http.Header { return a.header }
func (a *routeAnswer) WriteHeader(status int) {
	if a.status == 0 {
		a.status = status
	}
}
func (a *routeAnswer) Write(p []byte) (int, error) {
	a.WriteHeader(http.StatusOK)
	return a.body.Write(p)
}

// callRoute serves call as caller through HarnessRoutes: the route's own layers resolve nothing
// again, since the caller is resolved already, and a write carries its key, so the route's keyed
// writes (usecases.KeyedWrites) keep its answer under it.
func (s *Server) callRoute(ctx context.Context, caller core.ResolvedCaller, call routeCall) *routeAnswer {
	ctx = core.WithoutAuthTime(ctx)
	ctx = accesslog.WithCaller(context.WithValue(ctx, core.ResolvedCallerKey{}, caller), accesslog.KindUser, caller.Actor.ID)
	answer := &routeAnswer{header: make(http.Header)}
	r, err := http.NewRequestWithContext(ctx, call.method, s.Deps.Origins.Canonical()+call.path, bytes.NewReader(call.body))
	if err != nil {
		answer.status = http.StatusBadRequest
		answer.body.WriteString("the tool's arguments name no address Dispatch serves")
		return answer
	}
	if len(call.body) != 0 {
		r.Header.Set("Content-Type", "application/json")
	}
	if call.key != "" {
		r.Header.Set(contracts.IdempotencyKeyHeader, call.key)
	}
	s.HarnessRoutes.ServeHTTP(answer, r)
	return answer
}

// result is the tool result of a route's answer: its body as text, an error for a refusal and for a
// run tool's answer that names why nothing was written, and the replay of a kept answer marked.
func (a *routeAnswer) result() *mcp.CallToolResult {
	text := a.body.String()
	failed := a.status < 200 || a.status >= 300
	if !failed {
		var outcome runToolAnswer
		if json.Unmarshal(a.body.Bytes(), &outcome) == nil && outcome.NotWritten != "" {
			text, failed = outcome.NotWritten, true
		}
	}
	if len(text) > resultLimit {
		cut := resultLimit
		for cut > 0 && !utf8.RuneStart(text[cut]) {
			cut--
		}
		text = text[:cut] + "\n[Dispatch cut this answer at " + strconv.Itoa(resultLimit) + " bytes]"
	}
	result := &mcp.CallToolResult{IsError: failed, Content: []mcp.Content{&mcp.TextContent{Text: text}}}
	if a.header.Get(contracts.IdempotencyReplayedHeader) != "" {
		result.Meta = mcp.Meta{"dev.theorem.dispatch/replayed": true}
	}
	return result
}

func toolError(message string) *mcp.CallToolResult {
	return &mcp.CallToolResult{IsError: true, Content: []mcp.Content{&mcp.TextContent{Text: message}}}
}

type readArguments struct {
	Kind string `json:"kind"`
	ID   string `json:"id"`
}

type searchArguments struct {
	Q       string `json:"q"`
	Project string `json:"project"`
	Kind    string `json:"kind"`
	Limit   int    `json:"limit"`
}

// readCall is the route a read tool's arguments name.
func readCall(name string, raw json.RawMessage) (routeCall, string) {
	switch name {
	case toolRead:
		var args readArguments
		if json.Unmarshal(raw, &args) != nil || strings.TrimSpace(args.ID) == "" {
			return routeCall{}, "dispatch_read takes {kind, id}"
		}
		patterns := map[string]string{"issue": issueReadPattern, "ask": askReadPattern, "comment": commentReadPattern}
		pattern, known := patterns[args.Kind]
		if !known {
			return routeCall{}, "dispatch_read reads an issue, an ask or a comment"
		}
		placeholder := "{id}"
		if args.Kind == "issue" {
			placeholder = "{key}"
		}
		return routeCall{method: http.MethodGet, path: strings.Replace(pattern, placeholder, url.PathEscape(strings.TrimSpace(args.ID)), 1)}, ""
	case toolSearch:
		var args searchArguments
		if json.Unmarshal(raw, &args) != nil || strings.TrimSpace(args.Q) == "" {
			return routeCall{}, "dispatch_search takes {q, project?, kind?, limit?}"
		}
		query := url.Values{"q": {args.Q}}
		if args.Project != "" {
			query.Set("project", args.Project)
		}
		if args.Kind != "" {
			query.Set("kind", args.Kind)
		}
		if args.Limit > 0 {
			query.Set("limit", strconv.Itoa(args.Limit))
		}
		return routeCall{method: http.MethodGet, path: searchPattern + "?" + query.Encode()}, ""
	}
	return routeCall{}, "this run has no tool " + name
}

// RegisterRoutes makes the mux of the routes the MCP server's tools call.
func RegisterRoutes(s *core.Server) *http.ServeMux {
	routes := http.NewServeMux()
	s.HarnessRoutes = routes
	return routes
}

// RegisterRead mounts the route of pattern ("METHOD path") on routes where a read tool reads it,
// with the handler of its mount.
func RegisterRead(routes *http.ServeMux, pattern string, handler http.Handler) {
	method, path, _ := strings.Cut(pattern, " ")
	if method != http.MethodGet {
		return
	}
	for _, read := range readPatterns {
		if path == read {
			routes.Handle(pattern, handler)
		}
	}
}

// runToolAnswer is a run tool's answer: what it wrote, or NotWritten, why it wrote nothing, which is
// the tool's error. Either is kept under the call's key, so a repeat of the call answers the same.
type runToolAnswer struct {
	EditedAt    string                `json:"edited_at,omitempty"`
	Definitions []reviewer.Definition `json:"definitions,omitempty"`
	NotWritten  string                `json:"not_written,omitempty"`
}

type rewriteInput struct {
	Title    string            `json:"title"`
	Body     string            `json:"body"`
	Options  []model.AskOption `json:"options"`
	Multiple bool              `json:"multiple"`
	Kept     []string          `json:"kept"`
}

type definitionsInput struct {
	Definitions []reviewer.Definition `json:"definitions"`
}

// RunToolRows are the rows of the run tools. The api package mounts each on HarnessRoutes behind the
// layers of a mounted write, the keyed writes among them, and on no other mux. A row reads its run
// and its grant again before it writes and before it commits (Server.stands), and writes the run's
// result.
func (s *Server) RunToolRows() []core.RouteRow {
	row := func(pattern, description string, body any, handler http.HandlerFunc) core.RouteRow {
		return core.RouteRow{
			Method: http.MethodPost, Pattern: pattern, Caller: routing.Caller{Kind: routing.CallerPerson}, Versions: routing.OnlyV2,
			Sight: routing.SightFiltered, OwnerRules: []ownerrule.Rule{store.OwnerReadsHarnessRun, store.OwnerRecordsHarnessRunResult},
			Description: description, Handler: handler, RequiresRequestKey: true, Scope: routing.ScopeSession,
			Body:  routing.RequestBody{Kind: routing.BodyJSON, Type: body},
			Shape: core.RouteShape{Status: http.StatusOK, Response: runToolAnswer{}},
		}
	}
	return []core.RouteRow{
		row(submitRewritePattern, "The submit_rewrite tool of a harness run of Rewrite: applies the rewrite once, on the run's first turn or its refine turn.",
			rewriteInput{}, s.submitRewrite),
		row(recordDefinitionsPattern, "The record_definitions tool of a harness run of Define: records the definitions once.",
			definitionsInput{}, s.recordDefinitions),
	}
}

// resolvedActor is the person the run acts for, as ServeMCP resolved its grant for this call.
func resolvedActor(ctx context.Context) (model.Actor, bool) {
	caller, ok := ctx.Value(core.ResolvedCallerKey{}).(core.ResolvedCaller)
	return caller.Actor, ok && caller.Err == nil
}

func notWritten(w http.ResponseWriter, reason string) {
	routing.WriteJSON(w, http.StatusOK, runToolAnswer{NotWritten: reason})
}

func (s *Server) submitRewrite(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	run, ok := runOf(r)
	actor, resolved := resolvedActor(ctx)
	if !ok || !resolved || run.Kind != kindRewrite {
		notWritten(w, "this call is no submit of the run's Rewrite")
		return
	}
	basis, err := basisOf(run)
	if err != nil {
		notWritten(w, err.Error())
		return
	}
	input := core.V2Body[rewriteInput](r)
	options := make([]model.AskOption, len(input.Options))
	for i, option := range input.Options {
		options[i] = model.AskOption{Label: lineending.ToLF(option.Label), Description: lineending.ToLF(option.Description)}
	}
	submit := apiasks.HarnessRewrite{
		AskID: run.Ref, Run: run.ID.String(), By: actor, Instructions: basis.Instructions, Shown: basis.Record,
		Rewrite: reviewer.Text{Kind: basis.kind(), Title: lineending.ToLF(input.Title), Body: lineending.ToLF(input.Body), Options: options, Multiple: input.Multiple},
		Kept:    input.Kept, SideAnswer: basis.SideAnswer, SideMessage: basis.SideMessage,
	}
	if input.Options == nil {
		submit.Rewrite.Options = nil
	}
	result := "applied"
	if basis.Applied != nil {
		submit.Applied, result = &apiasks.HarnessApplied{EditedAt: basis.Applied.EditedAt, Original: basis.Applied.Original}, "refined"
	}
	editedAt, reason, err := apiasks.Of(s.Server).SubmitHarnessRewrite(ctx, submit)
	switch {
	case err != nil:
		s.WriteHandlerError(w, r, err)
		return
	case reason != "":
		notWritten(w, reason)
		return
	}
	if err := s.recordResult(ctx, run, result); err != nil {
		s.Log().Warn("dispatch: record what a harness run's Rewrite applied", "run", run.ID, "error", err)
	}
	routing.WriteJSON(w, http.StatusOK, runToolAnswer{EditedAt: editedAt})
}

// recordResult keeps on the run's row what its Rewrite applied. The ask took the rewrite in a
// transaction of its own (asking.Asks.RewordInRun), which the run's row of the ask holds, so this
// record follows that commit and decides nothing.
func (s *Server) recordResult(ctx context.Context, run Run, result string) error {
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsHarnessRunResult, func(tx pgx.Tx) error {
		_, err := tx.Exec(ctx, `update harness_runs set result = to_jsonb($2::text) where id = $1 and state = 'open'`, run.ID, result)
		return err
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}

var errDefinitionTaken = errors.New("the definition is finished already, or no longer one its person reads")

func (s *Server) recordDefinitions(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	run, ok := runOf(r)
	actor, resolved := resolvedActor(ctx)
	if !ok || !resolved || run.Kind != kindDefine {
		notWritten(w, "this call is no record of the run's Define")
		return
	}
	input := core.V2Body[definitionsInput](r)
	if len(input.Definitions) == 0 {
		notWritten(w, "the call defines none of the words")
		return
	}
	for i, definition := range input.Definitions {
		if strings.TrimSpace(definition.Words) == "" || strings.TrimSpace(definition.Meaning) == "" {
			notWritten(w, "each definition needs its words and a meaning")
			return
		}
		input.Definitions[i].Words, input.Definitions[i].Meaning = lineending.ToLF(definition.Words), lineending.ToLF(definition.Meaning)
		if definition.Links == nil {
			input.Definitions[i].Links = []string{}
		}
	}
	err := s.finishDefinition(ctx, run, actor, input.Definitions)
	switch {
	case errors.Is(err, errDefinitionTaken):
		notWritten(w, err.Error())
	case err != nil:
		s.WriteHandlerError(w, r, err)
	default:
		routing.WriteJSON(w, http.StatusOK, runToolAnswer{Definitions: input.Definitions})
	}
}

// finishDefinition writes the definitions to the run's definition where id = the run's ref and
// finished_at is null, and to the run's result, in one transaction: a second call writes nothing.
func (s *Server) finishDefinition(ctx context.Context, run Run, actor model.Actor, definitions []reviewer.Definition) error {
	encoded, err := json.Marshal(definitions)
	if err != nil {
		return err
	}
	viewer, err := s.ViewerOf(ctx, actor)
	if err != nil {
		return err
	}
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	tag, err := tx.Exec(ctx, `
		update definitions set definitions = $4, finished_at = clock_timestamp(), draft = null
		where id = $1 and finished_at is null and person = $2 and `+core.DefinitionVisible("definitions", "$3"),
		run.Ref, run.Grant.Login, access.VisibilityArgument(viewer), encoded)
	if err != nil {
		return err
	}
	if tag.RowsAffected() != 1 {
		return errDefinitionTaken
	}
	if err := store.AsOwner(ctx, tx, store.OwnerRecordsHarnessRunResult, func(tx pgx.Tx) error {
		tag, err := tx.Exec(ctx, `update harness_runs set result = $2 where id = $1 and state = 'open' and result is null`, run.ID, encoded)
		if err == nil && tag.RowsAffected() != 1 {
			return errDefinitionTaken
		}
		return err
	}); err != nil {
		return err
	}
	return tx.Commit(ctx)
}
