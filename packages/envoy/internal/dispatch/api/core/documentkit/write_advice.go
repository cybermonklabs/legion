package documentkit

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	askrows "github.com/sjawhar/envoy/internal/dispatch/asks/rows"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"

	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type adviceQueryError struct {
	query string
	err   error
}

func (e *adviceQueryError) Error() string {
	return fmt.Sprintf("%s: %v", e.query, e.err)
}

func (e *adviceQueryError) Unwrap() error {
	return e.err
}

var sessionWriteTypes = []string{"message.created", "comment.created", "ask.opened"}

var cadenceRecordLineForms = []string{
	`^Accepted for the merge train: [A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+#[0-9]+ at ` + commitid.EitherCasePattern() + `$`,
}

var cadenceRecordLinePattern = regexp.MustCompile(strings.Join(cadenceRecordLineForms, "|"))

func IsCadenceRecord(body string) bool {
	firstLine, _, _ := strings.Cut(body, "\n")
	return cadenceRecordLinePattern.MatchString(firstLine)
}

var sessionWritesSinceHumanQuery = `
	select count(*) from (
		select from events
		where issue_key = $1 and actor->>'kind' = 'session' and actor->>'id' = $2
		  and type in (` + store.QuoteLiterals(sessionWriteTypes) + `)
		  and (type <> 'comment.created' or not coalesce(
			split_part(payload->>'body', E'\n', 1) ~ any(array[` + store.QuoteLiterals(cadenceRecordLineForms) + `]), false
		  ))
		  and id > (
			select coalesce(max(id), 0) from events
			where issue_key = $1 and actor->>'kind' = 'user'
		  )
		order by id desc
		limit ` + strconv.Itoa(contracts.SessionWritesSinceHumanMax) + `
	) writes
`

const adviceOpenAskLimit = 2

type AdviceAsks struct {
	Excluded []string `json:"-" dispatch:"private"`
	Opened   []string `json:"-" dispatch:"private"`
}

func (s *Server) computeWriteAdvice(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	moved AdviceAsks,
	status string,
	appending string,
	opensAQuestion bool,
	row *AdviceIssueRow,
) (*displaymodel.WriteAdvice, error) {
	advice := &displaymodel.WriteAdvice{YourOpenAsks: []displaymodel.AdviceAsk{}, IssueStatus: status}
	if err := s.runAdviceQueryHook(ctx, tx, "session_writes_since_human"); err != nil {
		return nil, &adviceQueryError{query: "session_writes_since_human", err: err}
	}
	count := 0
	if err := tx.QueryRow(ctx, sessionWritesSinceHumanQuery, issueKey, actor.ID).Scan(&count); err != nil {
		return nil, &adviceQueryError{query: "session_writes_since_human", err: err}
	}
	if slices.Contains(sessionWriteTypes, appending) {
		count = min(count+1, contracts.SessionWritesSinceHumanMax)
	}
	advice.SessionWritesSinceHuman = &count
	if err := s.runAdviceQueryHook(ctx, tx, "your_open_asks"); err != nil {
		return nil, &adviceQueryError{query: "your_open_asks", err: err}
	}
	rows, err := tx.Query(ctx, `
		select a.id::text, a.question from `+askrows.Judged(askrows.ID, askrows.IssueKey, askrows.Author, askrows.Question, askrows.CreatedAt, askrows.NodeOpen)+` a
		where a.issue_key = $1
		  and a.author->>'kind' = 'session' and a.author->>'id' = $2
		  and ((a.node_open and a.id::text <> all(coalesce($3::text[], '{}')))
		    or a.id::text = any(coalesce($5::text[], '{}')))
		order by a.created_at, a.id
		limit $4
	`, issueKey, actor.ID, moved.Excluded, adviceOpenAskLimit, moved.Opened)
	if err != nil {
		return nil, &adviceQueryError{query: "your_open_asks", err: err}
	}
	defer rows.Close()
	for rows.Next() {
		var ask displaymodel.AdviceAsk
		if err := rows.Scan(&ask.ID, &ask.Question); err != nil {
			return nil, &adviceQueryError{query: "your_open_asks", err: err}
		}
		advice.YourOpenAsks = append(advice.YourOpenAsks, ask)
	}
	if err := rows.Err(); err != nil {
		return nil, &adviceQueryError{query: "your_open_asks", err: err}
	}
	if opensAQuestion {
		if advice.DeclinedAsks, err = s.declinedAsksAdvice(ctx, tx, route, issueKey); err != nil {
			return nil, err
		}
	}
	if status == model.IssueStatusTriage {
		if advice.LegionManagedStatus, err = s.legionManagedStatusAdvice(ctx, tx, route, issueKey, row); err != nil {
			return nil, err
		}
	}
	return advice, nil
}

func (s *Server) legionManagedStatusAdvice(ctx context.Context, tx pgx.Tx, route, issueKey string, row *AdviceIssueRow) (*bool, error) {
	var managed bool
	readErr, lostErr := ReadOnSavepoint(ctx, tx, func(walk pgx.Tx) error {
		if err := s.runAdviceQueryHook(ctx, walk, "legion_managed_status"); err != nil {
			return err
		}
		var err error
		if row != nil {
			managed, err = legionManagedStatusOfRow(ctx, walk, issueKey, row.Project, row.Parent, row.Labels)
		} else {
			managed, err = core.LegionManagedStatus(ctx, walk, issueKey)
		}
		return err
	})
	if lostErr != nil {
		return nil, &adviceQueryError{query: "legion_managed_status", err: errors.Join(readErr, lostErr)}
	}
	if readErr != nil {
		s.LogAdviceError(route, issueKey, "legion_managed_status", readErr)
		return nil, nil
	}
	return &managed, nil
}

func (s *Server) declinedAsksAdvice(ctx context.Context, tx pgx.Tx, route, issueKey string) ([]displaymodel.AdviceDeclinedAsk, error) {
	var declined []displaymodel.AdviceDeclinedAsk
	readErr, lostErr := ReadOnSavepoint(ctx, tx, func(read pgx.Tx) error {
		var err error
		declined, err = s.readDeclinedAsks(ctx, read, issueKey)
		return err
	})
	if lostErr != nil {
		return nil, &adviceQueryError{query: "declined_asks", err: errors.Join(readErr, lostErr)}
	}
	if readErr != nil {
		s.LogAdviceError(route, issueKey, "declined_asks", readErr)
		return nil, nil
	}
	return declined, nil
}

const declinedAskHeadUnits = 200

func declinedAskHead(body string) string {
	head, cut := text.HeadUnits16(strings.Join(strings.Fields(body), " "), declinedAskHeadUnits)
	if cut {
		return head + "…"
	}
	return head
}

const declinedResolution = `resolution->>'kind' = '` + model.AskResolutionDeclined + `'`

func (s *Server) readDeclinedAsks(ctx context.Context, tx pgx.Tx, issueKey string) ([]displaymodel.AdviceDeclinedAsk, error) {
	if err := s.runAdviceQueryHook(ctx, tx, "declined_asks"); err != nil {
		return nil, err
	}
	rows, err := tx.Query(ctx, `
		select a.id::text, a.question, coalesce(a.resolution->>'reason', '')
		from `+askrows.Judged(askrows.ID, askrows.IssueKey, askrows.Question, askrows.CreatedAt, askrows.Resolution)+` a
		where a.issue_key = $1 and a.`+declinedResolution+`
		order by a.created_at, a.id
	`, issueKey)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var declined []displaymodel.AdviceDeclinedAsk
	for rows.Next() {
		var ask displaymodel.AdviceDeclinedAsk
		if err := rows.Scan(&ask.ID, &ask.Question, &ask.Note); err != nil {
			return nil, err
		}
		ask.Question = declinedAskHead(ask.Question)
		ask.Note = declinedAskHead(ask.Note)
		declined = append(declined, ask)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return declined, nil
}

func (s *Server) runAdviceQueryHook(ctx context.Context, tx pgx.Tx, query string) error {
	if s.AdviceQueryHook == nil {
		return nil
	}
	return s.AdviceQueryHook(ctx, tx, query)
}

func (s *Server) WriteAdvice(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	asks AdviceAsks,
	status string,
	appending string,
	opensAQuestion bool,
) *displaymodel.WriteAdvice {
	return s.adviseWrite(ctx, tx, route, issueKey, actor, asks, status, appending, opensAQuestion, nil)
}

type AdviceIssueRow struct {
	Project string   `json:"-" dispatch:"private"`
	Parent  *string  `json:"-" dispatch:"private"`
	Labels  []string `json:"-" dispatch:"private"`
}

func (s *Server) WriteAdviceBefore(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	status string,
	row AdviceIssueRow,
	asks AdviceAsks,
) *displaymodel.WriteAdvice {
	return s.adviseWrite(ctx, tx, route, issueKey, actor, asks, status, "", false, &row)
}

func (s *Server) adviseWrite(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	actor model.Actor,
	asks AdviceAsks,
	status string,
	appending string,
	opensAQuestion bool,
	row *AdviceIssueRow,
) *displaymodel.WriteAdvice {
	if actor.Kind != "session" {
		return &displaymodel.WriteAdvice{YourOpenAsks: []displaymodel.AdviceAsk{}, IssueStatus: status, SessionWritesSinceHuman: new(int)}
	}
	var advice *displaymodel.WriteAdvice
	readErr, lostErr := ReadOnSavepoint(ctx, tx, ReadUnderBound(ctx, s.BoundAdvice(), func(adviceTx pgx.Tx) error {
		var err error
		advice, err = s.computeWriteAdvice(ctx, adviceTx, route, issueKey, actor, asks, status, appending, opensAQuestion, row)
		return err
	}))
	if err := errors.Join(readErr, lostErr); err != nil {
		query := "savepoint"
		if queryErr := (*adviceQueryError)(nil); lostErr == nil && errors.As(readErr, &queryErr) {
			query = queryErr.query
		}
		s.LogAdviceError(route, issueKey, query, err)
		return nil
	}
	return advice
}

func (s *Server) LogAdviceError(route, issueKey, query string, err error) {
	s.Log().Warn("dispatch: write advice omitted", "route", route, "issue", issueKey, "query", query, "error", docs.LoggedError(err))
}

const adviceBound = 500 * time.Millisecond

func (s *Server) BoundAdvice() string {
	return store.StatementTimeoutSetting(cmp.Or(s.Deps.AdviceBound, adviceBound))
}

var readSavepoints atomic.Uint64

func ReadOnSavepoint(ctx context.Context, tx pgx.Tx, read func(pgx.Tx) error) (readErr, lostErr error) {
	savepoint := "read_on_savepoint_" + strconv.FormatUint(readSavepoints.Add(1), 10)
	if _, err := tx.Exec(ctx, "savepoint "+savepoint); err != nil {
		return nil, err
	}
	readErr = read(tx)
	end := "rollback to savepoint " + savepoint + "; release savepoint " + savepoint
	_, err := tx.Exec(ctx, end)
	if store.ReadCancellation(ctx, err) == store.TimedOut {
		if readErr == nil {
			readErr = fmt.Errorf("the rollback to the read's savepoint was cancelled, so it ran again: %w", err)
		}
		_, err = tx.Exec(ctx, end)
	}
	return readErr, err
}

func ReadUnderBound(ctx context.Context, bound string, read func(pgx.Tx) error) func(pgx.Tx) error {
	return func(tx pgx.Tx) error {
		if _, err := tx.Exec(ctx, bound); err != nil {
			return &adviceQueryError{query: "statement_timeout", err: err}
		}
		err := read(tx)
		if store.ReadSQLState(err).PgError() != nil {
			return err
		}
		if _, resetErr := tx.Exec(ctx, "set local statement_timeout = default"); resetErr != nil && err == nil {
			return &adviceQueryError{query: "statement_timeout_reset", err: resetErr}
		}
		return err
	}
}

func (s *Server) AnsweredAsksRevertingAdvice(
	ctx context.Context,
	tx pgx.Tx,
	route string,
	issueKey string,
	artifactID string,
	edit docs.EditOutcome,
) []displaymodel.AdviceAsk {
	var reverting []displaymodel.AdviceAsk
	readErr, lostErr := ReadOnSavepoint(ctx, tx, ReadUnderBound(ctx, s.BoundAdvice(), func(adviceTx pgx.Tx) error {
		reworded, err := edit.RewordedAnsweredAsks(ctx, adviceTx, artifactID)
		for _, ask := range reworded {
			reverting = append(reverting, displaymodel.AdviceAsk{ID: ask.ID, Question: ask.Question})
		}
		return err
	}))
	if err := errors.Join(readErr, lostErr); err != nil {
		s.LogAdviceError(route, issueKey, "answered_asks_reverting", err)
		return nil
	}
	return reverting
}

const (
	unparsedOpenerExamples = 3
	unparsedOpenerContext  = 16
	unparsedOpenerSpan     = 80
)

var typedOpening = regexp.MustCompile(`:{3,}[A-Za-z0-9_-]+\{`)

func readDocumentBlocks(markdown string) *displaymodel.DocumentBlocks {
	tree, err := pmdoc.ParseRendering(markdown)
	if err != nil {
		slog.Warn("dispatch: ask block count failed", "error", docs.LoggedError(err))
		return nil
	}
	return documentBlocksOf(tree)
}

func documentBlocksOf(tree *pmdoc.Node) *displaymodel.DocumentBlocks {
	blocks := &displaymodel.DocumentBlocks{}
	pmdoc.Walk(tree, func(node *pmdoc.Node) bool {
		switch {
		case pmdoc.TypeWaitsOnPerson(node.Type):
			blocks.DecisionBlocks++
		case node.Type == "code_block":
			return true
		}
		readOpenersAsText(blocks, node)
		return true
	})
	return blocks
}

func DocumentBlocksFor(readBack *pmdoc.Node, markdown string) *displaymodel.DocumentBlocks {
	if readBack != nil {
		return documentBlocksOf(readBack)
	}
	return readDocumentBlocks(markdown)
}

func readOpenersAsText(blocks *displaymodel.DocumentBlocks, node *pmdoc.Node) {
	var run strings.Builder
	flush := func() {
		text := run.String()
		run.Reset()
		for _, match := range typedOpening.FindAllStringIndex(text, -1) {
			if blocks.UnparsedOpeners == nil {
				blocks.UnparsedOpeners = &displaymodel.UnparsedOpeners{Examples: []string{}}
			}
			blocks.UnparsedOpeners.Count++
			if len(blocks.UnparsedOpeners.Examples) < unparsedOpenerExamples {
				blocks.UnparsedOpeners.Examples = append(blocks.UnparsedOpeners.Examples, openerExample(text, match[0], match[1]))
			}
		}
	}
	for _, child := range node.Children {
		if child.Type == "text" && !slices.ContainsFunc(child.Marks, func(mark pmdoc.Mark) bool { return mark.Type == "inlineCode" }) {
			run.WriteString(child.Text)
			continue
		}
		flush()
	}
	flush()
}

func openerExample(text string, start, end int) string {
	from := max(0, start-unparsedOpenerContext)
	for from > 0 && !utf8.RuneStart(text[from]) {
		from--
	}
	to := min(len(text), max(end, start+unparsedOpenerSpan))
	if brace := strings.IndexByte(text[end:to], '}'); brace >= 0 {
		to = end + brace + 1
	}
	for to < len(text) && !utf8.RuneStart(text[to]) {
		to++
	}
	example := text[from:to]
	if from > 0 {
		example = "…" + example
	}
	return example
}
