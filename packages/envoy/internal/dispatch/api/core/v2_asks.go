package core

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asks"
	"github.com/sjawhar/envoy/internal/dispatch/inbox/inboxsql"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

var (
	AskMarkAuthority = AuthorityRuleForAPI{
		Where: AuthorityWhereForAPI{In: PartQueryForAPI, Name: "include"}, Value: "mark", Scopes: RouteScopeSet{model.ScopePerson},
	}
)

var (
	AskInvalidRefusal = apicode.Refusal{Condition: apicode.AskInvalid, Code: apicode.InvalidAsk}
)

func AskOpenRefusals(more ...apicode.Refusal) []apicode.Refusal {
	return append(anchorRefusals([]apicode.Refusal{
		UndeclaredKeyRefusal, ValuePastBoundRefusal, anchorInvalidRefusal, ArtifactNotDocumentRefusal,
		AskInvalidRefusal, AssigneeNotSignedInRefusal,
		{Condition: apicode.AskKindRefused, Code: apicode.AskKindInput},
	}...), more...)
}

const AskRowText = "The ask's own fields at top level, ref (its dispatch:// address, " +
	"\"\" for an ask no address names); include=thread adds its thread and include=mark (the person scope) the " +
	"caller's mark on it."

var V2AskList = ListBoundsForAPI{}

type AskWriteV2 struct {
	ShapedAsk       `dispatch:"private"`
	People          []string            `json:"people,omitempty"`
	OpenedEventID   int64               `json:"opened_event_id"`
	Ref             string              `json:"ref"`
	Issue           *inboxIssue         `json:"issue"`
	Document        *inboxDocument      `json:"document"`
	Priority        *int                `json:"priority"`
	LastReply       *model.AskLastReply `json:"last_reply"`
	QuestionBlockID string              `json:"question_block_id,omitempty"`
	ScopeArtifactID string              `json:"scope_artifact_id,omitempty"`
}

type AskV2 struct {
	AskWriteV2 `dispatch:"private"`
	Thread     *AskThread `json:"thread,omitempty"`
	Mark       *askMarkV2 `json:"mark,omitempty"`
}

type askMarkV2 struct {
	Kind         string  `json:"kind"`
	ID           string  `json:"id"`
	SnoozedUntil *string `json:"snoozed_until"`
}

type IssueAsksV2Query struct {
	PageQuery `dispatch:"private"`
	State     string   `query:"state" enum:"all,open,answered,resolved" default:"all"`
	Include   []string `query:"include,comma" enum:"thread,mark" renders:"thread"`
}

type AskV2Include struct {
	Thread bool   `json:"-" dispatch:"private"`
	MarkOf string `json:"-" dispatch:"private"`
}

func (s *Server) AskIncludeOf(w http.ResponseWriter, r *http.Request, include []string) (AskV2Include, bool) {
	read := AskV2Include{Thread: slices.Contains(include, "thread")}
	if slices.Contains(include, "mark") {
		person, ok := s.ActingPersonWithCredential(w, r)
		if !ok {
			return AskV2Include{}, false
		}
		read.MarkOf = person.ID
	}
	return read, true
}

type AskV2Read struct {
	conditions []string
	Arguments  []any        `json:"-" dispatch:"private"`
	Order      string       `json:"-" dispatch:"private"`
	MarkOf     string       `json:"-" dispatch:"private"`
	ScopeFor   *model.Actor `json:"-" dispatch:"private"`
}

func (read *AskV2Read) Argument(value any) string {
	read.Arguments = append(read.Arguments, value)
	return "$" + strconv.Itoa(len(read.Arguments))
}

func (read *AskV2Read) Where(condition string) {
	read.conditions = append(read.conditions, condition)
}

func (read AskV2Read) clause() string {
	if len(read.conditions) == 0 {
		return "true"
	}
	return strings.Join(read.conditions, " and ")
}

var askV2Columns = `, i.key, i.title, i.status::text, i.assignee, i.priority, ar.project_key, ar.slug, ar.name, ` + AskScopeColumn

func AskV2RowsQuery(read AskV2Read, page *PageQuery) (string, []any) {
	read.Arguments = slices.Clone(read.Arguments)
	snooze, snoozeJoin := `null::timestamptz`, ``
	if read.MarkOf != "" {
		snooze = `sn.snoozed_until`
		snoozeJoin = `
		left join user_ask_snooze sn on sn.ask_id = a.id and sn.login = ` + read.Argument(read.MarkOf)
	}
	scope := ``
	if read.ScopeFor != nil {
		read.Arguments = append(read.Arguments, refs.VisibilityArg(*read.ScopeFor))
		scope = `, ` + AskReaderScopeColumn(len(read.Arguments))
	}
	conditions, paging := read.clause(), ``
	if page != nil {
		paging = ` limit ` + read.Argument(page.Limit) + ` offset ` + read.Argument(page.Offset)
	}
	return `select ` + inboxsql.AskReadColumns + askV2Columns + `, ` + snooze + scope + `
		` + inboxsql.AskReadFrom + AskScopeJoin + snoozeJoin + `
		where ` + conditions + `
		order by ` + read.Order + paging, read.Arguments
}

func (s *Server) AskV2Rows(ctx context.Context, q Queryer, read AskV2Read, page *PageQuery) ([]AskV2, error) {
	statement, args := AskV2RowsQuery(read, page)
	rows, err := q.Query(ctx, statement, args...)
	if err != nil {
		return nil, fmt.Errorf("read the asks: %w", err)
	}
	return ScanAskV2Rows(rows, read.MarkOf != "", read.ScopeFor != nil)
}

func QueueAskV2Rows(b *pgx.Batch, read AskV2Read, page *PageQuery, listed *[]AskV2) {
	statement, args := AskV2RowsQuery(read, page)
	b.Queue(statement, args...).Query(func(rows pgx.Rows) error {
		var err error
		*listed, err = ScanAskV2Rows(rows, read.MarkOf != "", read.ScopeFor != nil)
		return err
	})
}

func ScanAskV2Rows(rows pgx.Rows, marked, scoped bool) ([]AskV2, error) {
	defer rows.Close()
	listed := []AskV2{}
	var row AskV2
	var issueKey, issueTitle, issueStatus, issueAssignee, documentProject, documentSlug, documentName, scopeArtifact, askScope *string
	var snoozedUntil *time.Time
	extra := []any{&issueKey, &issueTitle, &issueStatus, &issueAssignee, &row.Priority,
		&documentProject, &documentSlug, &documentName, &scopeArtifact, &snoozedUntil}
	if scoped {
		extra = append(extra, &askScope)
	}
	for rows.Next() {
		row = AskV2{}
		ask, reply, err := ScanAskRead(rows, extra...)
		if err != nil {
			return nil, err
		}
		if scoped {
			ask.Scope = model.ScopeNamed(askScope)
		}
		row.Ask, row.LastReply, row.ScopeArtifactID = ask, reply, Deref(scopeArtifact)
		if issueKey != nil {
			row.Issue = &inboxIssue{Key: *issueKey, Title: *issueTitle, Status: issueStatus, Assignee: issueAssignee}
		}
		if documentProject != nil {
			row.Document = &inboxDocument{Project: *documentProject, Slug: *documentSlug, Name: *documentName}
		}
		if marked {
			row.Mark = &askMarkV2{Kind: "ask", ID: ask.ID}
			if snoozedUntil != nil {
				stamp := TimestampValue(*snoozedUntil)
				row.Mark.SnoozedUntil = &stamp
			}
		}
		listed = append(listed, row)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read the asks: %w", err)
	}
	return listed, nil
}

func (s *Server) CompleteAsksV2(ctx context.Context, r *http.Request, who model.Actor, rows []AskV2, thread bool) error {
	trees := WantsDisplayTrees(r)
	threads, err := s.ReadAsksV2Details(ctx, nil, who, rows, thread, trees)
	if err != nil {
		return err
	}
	return s.FinishAsksV2Read(ctx, rows, threads, trees)
}

func (s *Server) ReadAsksV2Details(ctx context.Context, tx pgx.Tx, who model.Actor, rows []AskV2, thread, trees bool) (*ListedAskThreadRows, error) {
	var threads *ListedAskThreadRows
	if thread {
		threads = &ListedAskThreadRows{IncludeAnswers: true}
	}
	return threads, s.ReadAskListDetails(ctx, tx, who, askV2Pointers(rows), threads, trees)
}

func (s *Server) FinishAsksV2Read(ctx context.Context, rows []AskV2, threads *ListedAskThreadRows, trees bool) error {
	reader := s.ReadDisplayTrees(ctx, trees)
	if threads != nil {
		for index := range rows {
			shaped := threads.Shape(rows[index].ID, reader)
			rows[index].Thread = &shaped
		}
	}
	if err := FinishAsksV2(rows, reader); err != nil {
		return err
	}
	reader.Resolve()
	return nil
}

func (s *Server) completeWrittenAskV2(ctx context.Context, r *http.Request, rows []AskV2) (AskWriteV2, error) {
	if err := s.AnchorAsksV2(ctx, rows); err != nil {
		return AskWriteV2{}, err
	}
	reader := s.ReadDisplayTrees(ctx, WantsDisplayTrees(r))
	if err := FinishAsksV2(rows, reader); err != nil {
		return AskWriteV2{}, err
	}
	reader.Resolve()
	return rows[0].AskWriteV2, nil
}

func askV2Pointers(rows []AskV2) []*model.Ask {
	pointers := make([]*model.Ask, len(rows))
	for index := range rows {
		pointers[index] = &rows[index].Ask
	}
	return pointers
}

func (s *Server) AnchorAsksV2(ctx context.Context, rows []AskV2) error {
	for index := range rows {
		position, err := s.AnchorBlock(ctx, rows[index].Anchor)
		if err != nil {
			return err
		}
		rows[index].AnchorPosition = position
	}
	return nil
}

func FinishAsksV2(rows []AskV2, reader *DisplayTreeReader) error {
	for index := range rows {
		row := &rows[index]
		if row.Ask.OpenedEventID == nil {
			return fmt.Errorf("the /api/v2 read of ask %s found no ask.opened event id, which every ask row carries", row.ID)
		}
		row.OpenedEventID = *row.Ask.OpenedEventID
		row.Ref = askV2Ref(*row)
		row.Shape(reader)
	}
	return nil
}

func askV2Ref(row AskV2) string {
	ref := text.Ref{Kind: "ask", ID: row.ID}
	switch {
	case row.IssueKey != nil:
		ref.IssueKey = *row.IssueKey
	case row.Document != nil:
		ref.Project, ref.Document = row.Document.Project, row.Document.Slug
	}
	return refs.AskRef(ref)
}

func AskNotFoundV2(id string) *ApiError {
	return &ApiError{Code: apicode.AskNotFound, Message: "no ask has the id " + id}
}

func (s *Server) writtenAskRowsV2(ctx context.Context, q Queryer, who model.Actor, id string) ([]AskV2, error) {
	read := AskV2Read{Order: "a.id"}
	read.Where("a.id = " + read.Argument(id))
	rows, err := s.AskV2Rows(ctx, q, read, nil)
	if err != nil {
		return nil, err
	}
	if len(rows) == 0 {
		return nil, AskNotFoundV2(id)
	}
	if err := loadAskDetails(ctx, q, who, askV2Pointers(rows)); err != nil {
		return nil, err
	}
	return rows, nil
}

type writtenAskV2 struct {
	server *Server
	reader model.Actor
	rows   []AskV2
	People []string `json:"-" dispatch:"private"`
}

func (s *Server) NewWrittenAskV2(r *http.Request) *writtenAskV2 {
	return &writtenAskV2{server: s, reader: s.RequestReader(r)}
}

func (written *writtenAskV2) ReadBack(ctx context.Context, q Queryer, id string) (err error) {
	written.rows, err = written.server.writtenAskRowsV2(ctx, q, written.reader, id)
	return err
}

func (written *writtenAskV2) Answer(r *http.Request) (AskWriteV2, error) {
	row, err := written.server.completeWrittenAskV2(r.Context(), r, written.rows)
	row.People = written.People
	return row, err
}

func (written *writtenAskV2) Write(w http.ResponseWriter, r *http.Request, status int) {
	row, err := written.Answer(r)
	if err != nil {
		written.server.WriteHandlerError(w, r, err)
		return
	}
	WriteJSON(w, status, row)
}

func (written *writtenAskV2) WriteUnchanged(w http.ResponseWriter, r *http.Request, status int, id string) {
	if err := written.ReadBack(r.Context(), written.server.Deps.Store.Pool, id); err != nil {
		written.server.WriteHandlerError(w, r, err)
		return
	}
	written.Write(w, r, status)
}

const AskHeldSQL = `select exists (select 1 from asks where id = $1)`

func (s *Server) RequireAskV2(w http.ResponseWriter, r *http.Request, id string) bool {
	return s.RequireHeldV2(w, r, id, "ask", AskHeldSQL, AskNotFoundV2(id))
}

func (s *Server) RequireIssueV2(w http.ResponseWriter, r *http.Request, key string) bool {
	err := pgx.ErrNoRows
	if !HidesIssue(r.Context(), key) {
		err = s.RefuseMissingIssueOnPool(r.Context(), key)
	}
	if err != nil {
		s.WriteHandlerError(w, r, IssueNotFoundOf(err, key))
		return false
	}
	return true
}

func IssueHeld(ctx context.Context, q Queryer, key string) (bool, error) {
	if HidesIssue(ctx, key) {
		return false, nil
	}
	err := RefuseMissingIssue(ctx, q, key)
	if errors.Is(err, pgx.ErrNoRows) {
		return false, nil
	}
	return err == nil, err
}

func IssueNotFoundV2(key string) error {
	return Errorf(apicode.IssueNotFound, "no issue %s", key)
}

func AskStateCondition(state string, acrossProjects bool) string {
	switch state {
	case "open":
		if acrossProjects {
			return inboxsql.AskOpenOf("a") + " and (i.key is null or i.closed_at is null)"
		}
		return asks.NodeStateOf("a") + " = '" + asks.StateOpen + "'"
	case "answered":
		return asks.NodeStateOf("a") + " = '" + asks.StateAnswered + "'"
	case "resolved":
		return asks.NodeStateOf("a") + " = '" + asks.StateResolved + "'"
	}
	return ""
}

func (read AskV2Read) CountsQuery() string {
	return `select count(*),
				count(*) filter (where ` + asks.NodeStateOf("a") + ` = 'open' and ` + inboxsql.WaitingOnExpression + ` = 'human'),
				count(*) filter (where ` + asks.NodeStateOf("a") + ` = 'open' and ` + inboxsql.WaitingOnExpression + ` = 'agent')
			` + inboxsql.AskReadFrom + `
			where ` + read.clause()
}

func (read AskV2Read) OwnerCountQuery() string {
	return `select count(*) from asks a where ` + read.clause()
}

func ActorIdentity(actor model.Actor) string {
	if actor.Kind == "user" {
		return "user:" + model.CanonicalLogin(actor.ID)
	}
	return actor.Kind + ":" + actor.ID
}

type EditAskV2Input struct {
	EditAskInput `dispatch:"private"`
	AskedOf      *string `json:"asked_of"`
}

type AnswerAskStateInput struct {
	State          string `json:"state"`
	AnswerAskInput `dispatch:"private"`
}

type ResolveAskStateInput struct {
	State  string       `json:"state"`
	Reason string       `json:"reason" required:"true"`
	Actor  *model.Actor `json:"actor"`
}

type DeclineAskStateInput struct {
	State  string       `json:"state"`
	Reason *string      `json:"reason"`
	Actor  *model.Actor `json:"actor"`
}

func AskEditShapeRefusal(input EditAskV2Input) error {
	reword := input.Question != nil || input.Options != nil || input.Multiple != nil || input.Urgency != nil
	if input.AskedOf != nil && reword {
		return Errorf(apicode.InvalidAsk, "a PATCH of an ask rewords it or hands it on (asked_of), not both; send them as two requests")
	}
	return nil
}

func AnswerChangesNothing(ask model.Ask, body AnswerAskStateInput, actor model.Actor) bool {
	sent, current := body, body
	if sent.Text != nil {
		lined := pmdoc.LineFeeds(*sent.Text)
		sent.Text = &lined
	}
	current.Selected, current.Text = ask.Answer.Selected, ask.Answer.Text
	return PutChangesNothing(sent, current, SetBy(model.CanonicalLogin(ask.Answer.User)), actor.ID)
}

func ResolveChangesNothing(ask model.Ask, body ResolveAskStateInput, actor model.Actor) bool {
	resolution := ask.Resolution
	if ask.State != "resolved" || resolution == nil || resolution.Kind != body.State {
		return false
	}
	sent, current := body, body
	sent.Reason, current.Reason = strings.TrimSpace(pmdoc.LineFeeds(sent.Reason)), pmdoc.LineFeeds(resolution.Reason)
	return PutChangesNothing(sent, current, SetBy(ActorIdentity(resolution.Actor)), ActorIdentity(actor))
}

func DeclineChangesNothing(ask model.Ask, body DeclineAskStateInput, actor model.Actor) bool {
	resolution := ask.Resolution
	if ask.State != "resolved" || resolution == nil || resolution.Kind != model.AskResolutionDeclined {
		return false
	}
	note := DeclineNote(body.Reason)
	stored := pmdoc.LineFeeds(resolution.Reason)
	sent, current := body, body
	sent.Reason, current.Reason = &note, &stored
	return PutChangesNothing(sent, current, SetBy(ActorIdentity(resolution.Actor)), ActorIdentity(actor))
}
