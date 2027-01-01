package going

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/changeplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingapi"
	"github.com/sjawhar/envoy/internal/dispatch/goingplan"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/goingtools"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	goingKeptNotUndoneWords = "not undone: its route has no Undo"
	goingSentNotUndoneWords = "sent, not undone: its route has no Undo"
	goingMadeNotUndoneWords = "made, not undone: its route has no Undo, and what it made stays"
)

var goingNotUndoneWords = map[goingapi.Leaves]string{
	goingapi.LeavesNothing: goingKeptNotUndoneWords,
	goingapi.LeavesSent:    goingSentNotUndoneWords,
	goingapi.LeavesMade:    goingMadeNotUndoneWords,
}

func goingUndoRefusalPasses(status int, code apicode.Code) bool {
	return status == http.StatusUnauthorized || code == apicode.GoingPlanChanged || code == apicode.GoingRunNotEnded
}

func goingCodeWords(code apicode.Code) string {
	if code.IsZero() {
		return "no code"
	}
	return code.Name()
}

const (
	GoingPlanSummaryWords   = "Changes to issues"
	goingRowRefusedWords    = "Dispatch refused this change."
	goingRowWordsLost       = "This change was not made: its words came from something you could no longer see."
	goingRowUnwrittenWords  = "Dispatch failed while it wrote this change, and did not make it."
	goingRowUntriedWords    = "This change was not tried: the run's last try ran out of time before it reached this change."
	goingRowMovedWords      = "It changed after you approved this change, so Dispatch did not make it."
	goingDocumentMovedWords = "The document changed after this plan was made, so nothing was changed in it. Ask again to plan it on the new text."
	GoingKeptRefusedWords   = "kept; Dispatch refused to reverse it"
	GoingUncheckedWords     = "not undone; Dispatch could not read it to check it, so Undo can try it again"
)

var (
	goingWordsKey     = regexp.MustCompile(keyshape.IssueKeyShape)
	goingWordsProject = regexp.MustCompile(`\b[A-Z][A-Z0-9]{1,9}\b`)
)

// GoingSaid is one text that a run shows its reader. In Words only an issue key names anything: a word shaped as
// a project key is prose. Projects are the project keys that the text holds as whole values of its fields.
type GoingSaid struct {
	Words    string
	Projects []string
}

// GoingDispatchSaid is a sentence that Dispatch wrote, such as a refusal, in which each word shaped as a project key
// names that project.
func GoingDispatchSaid(words string) GoingSaid {
	return GoingSaid{Words: words, Projects: goingWordsProject.FindAllString(goingWordsKey.ReplaceAllString(words, " "), -1)}
}

func goingProjectWhole(value string) bool {
	return !text.IsIssueKey(value) && goingWordsProject.FindString(value) == value
}

func (b *PlanBackend) NamesHidden(ctx context.Context, typed string, texts []string) ([]bool, error) {
	said := make([]GoingSaid, len(texts))
	for at, words := range texts {
		said[at].Words = words
	}
	return b.SaidHidden(ctx, typed, said)
}

// SaidHidden reports for each text whether it names an issue or a project that the run's reader may not see now
// and that stood in no text the run read. A key in typed releases only the sentence that says it was not found,
// and a key that the run's person ticked on the page only the note that it was left out.
func (b *PlanBackend) SaidHidden(ctx context.Context, typed string, texts []GoingSaid) ([]bool, error) {
	return b.saidHidden(ctx, typed, texts, nil)
}

// PlanSaidHidden is SaidHidden for the words of a plan, where no name that its person typed hides anything: a name
// in a request of the run's conversation, or in a value that the person changed when they approved a plan of it.
func (b *PlanBackend) PlanSaidHidden(ctx context.Context, texts []GoingSaid) ([]bool, error) {
	typed, err := b.typedNames(ctx)
	if err != nil {
		return nil, err
	}
	return b.saidHidden(ctx, "", texts, typed)
}

func (b *PlanBackend) saidHidden(ctx context.Context, typed string, texts []GoingSaid, known []string) ([]bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	named := make([][]string, len(texts))
	var issues, projects []string
	for at, said := range texts {
		keys := goingWordsKey.FindAllString(strings.ToUpper(said.Words), -1)
		issues, projects = append(issues, keys...), append(projects, said.Projects...)
		named[at] = append(keys, said.Projects...)
	}
	hides := make([]bool, len(texts))
	hidden, err := b.hiddenNames(ctx, issues, projects)
	if err != nil || len(hidden) == 0 {
		return hides, err
	}
	mentioned, err := b.mentionsRead(ctx)
	if err != nil {
		return nil, err
	}
	hidden = slices.DeleteFunc(hidden, func(name string) bool { return slices.Contains(mentioned, name) || slices.Contains(known, name) })
	for at, said := range texts {
		hides[at] = slices.ContainsFunc(named[at], func(key string) bool { return slices.Contains(hidden, key) }) &&
			!slices.ContainsFunc(goingWordsKey.FindAllString(strings.ToUpper(typed), -1),
				func(key string) bool { return said.Words == changeplan.Unfound(key) })
		if hides[at] {
			if hides[at], err = b.hidesPastNotes(ctx, said, hidden); err != nil {
				return nil, err
			}
		}
	}
	return hides, nil
}

func (b *PlanBackend) hidesPastNotes(ctx context.Context, said GoingSaid, hidden []string) (bool, error) {
	lines := strings.Split(said.Words, "\n")
	isNote := func(line string) bool {
		_, noted := changeplan.SelectedUnseen(line)
		return noted
	}
	if !slices.ContainsFunc(lines, isNote) {
		return true, nil
	}
	ticked, err := b.tickedRead(ctx)
	if err != nil {
		return false, err
	}
	kept := slices.DeleteFunc(lines, func(line string) bool {
		keys, noted := changeplan.SelectedUnseen(line)
		return noted && !slices.ContainsFunc(keys, func(key string) bool { return !slices.Contains(ticked, key) })
	})
	names := append(goingWordsKey.FindAllString(strings.ToUpper(strings.Join(kept, "\n")), -1), said.Projects...)
	return slices.ContainsFunc(names, func(name string) bool { return slices.Contains(hidden, name) }), nil
}

func (b *PlanBackend) tickedRead(ctx context.Context) ([]string, error) {
	if b.Run == "" || b.tickedKnown {
		return b.ticked, nil
	}
	var chip []byte
	if err := b.Q.QueryRow(ctx, `select context from going_runs where id = $1::uuid`, b.Run).Scan(&chip); err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return nil, err
	}
	page, err := goingrun.DecodeContext(chip)
	if err != nil {
		return nil, err
	}
	if page != nil {
		b.ticked = page.Issues
	}
	b.tickedKnown = true
	return b.ticked, nil
}

const goingRunTypedText = `with conversation as (select r.id, r.words from going_runs this
	join going_runs r on coalesce(r.conversation_id, r.id) = coalesce(this.conversation_id, this.id) and r.created_at <= this.created_at
	where this.id = $1::uuid)
	select coalesce((select string_agg(c.words, E'\n') from conversation c), ''),
	coalesce((select string_agg(p.proposal::text, E'\n') from going_plans p join conversation c on c.id = p.run_id), ''),
	coalesce((select string_agg(n.change::text, E'\n') from going_plan_rows n join conversation c on c.id = n.run_id), '')`

func (b *PlanBackend) typedNames(ctx context.Context) ([]string, error) {
	defer core.AuthTimeOf(ctx).Span()()
	if b.Run == "" {
		return nil, nil
	}
	var words, proposed, approved string
	if err := b.Q.QueryRow(ctx, goingRunTypedText, b.Run).Scan(&words, &proposed, &approved); err != nil {
		return nil, err
	}
	planned := goingNamesIn(strings.ToUpper(goingAnswerWords([]byte(proposed))))
	edited := slices.DeleteFunc(goingTypedNames(goingAnswerWords([]byte(approved))), func(name string) bool {
		_, found := slices.BinarySearch(planned, name)
		return found
	})
	return append(goingTypedNames(words), edited...), nil
}

func goingTypedNames(words string) []string {
	names := append(goingWordsKey.FindAllString(strings.ToUpper(words), -1), goingWordsProject.FindAllString(goingWordsKey.ReplaceAllString(words, " "), -1)...)
	slices.Sort(names)
	return slices.Compact(names)
}

func (b *PlanBackend) hiddenNames(ctx context.Context, issues, projects []string) ([]string, error) {
	if len(issues) == 0 && len(projects) == 0 {
		return nil, nil
	}
	slices.Sort(issues)
	slices.Sort(projects)
	rows, err := b.Q.Query(ctx, `select k.key from unnest($1::text[]) as k(key) where `+access.IssueKeyHiddenClause("k.key", "$3")+`
		union all select p.key from projects p where p.key = any($2::text[]) and not `+access.ProjectClause("p.key", "$3"),
		slices.Compact(issues), slices.Compact(projects), b.visibility)
	if err != nil {
		return nil, err
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

const (
	goingReadNames      = "read"
	goingMentionedNames = "mentioned"
)

const goingRunInputNames = `select coalesce(string_agg(distinct named[1], ' '), '') from going_runs this
	join going_runs r on coalesce(r.conversation_id, r.id) = coalesce(this.conversation_id, this.id) and r.created_at <= this.created_at
	join going_run_steps s on s.run_id = r.id and (s.kind = $2 or s.body->>'` + goingReadNames + `' is not null)
	cross join lateral regexp_matches(coalesce(s.body->>'` + goingReadNames + `', coalesce(s.whole, '') || ' ' || coalesce(s.body->>'result', '')),
		'(\m[A-Z][A-Z0-9]{1,9}(?:-[0-9]+)?\M)', 'g') as named
	where this.id = $1::uuid`

const goingRunMentionedNames = `select coalesce(string_agg(distinct named[1], ' '), '') from going_runs this
	join going_runs r on coalesce(r.conversation_id, r.id) = coalesce(this.conversation_id, this.id) and r.created_at <= this.created_at
	join going_run_steps s on s.run_id = r.id and s.body->>'` + goingMentionedNames + `' is not null
	cross join lateral regexp_matches(s.body->>'` + goingMentionedNames + `', '(\m[A-Z][A-Z0-9]{1,9}(?:-[0-9]+)?\M)', 'g') as named
	where this.id = $1::uuid`

func goingNamesIn(text string) []string {
	var names []string
	for start := 0; start < len(text); {
		if goingNamesApart(text[start]) {
			start++
			continue
		}
		end, capitals := start+1, false
		for end < len(text) && !goingNamesApart(text[end]) {
			capitals = capitals || goingCapital(text[end-1]) && (goingCapital(text[end]) || '0' <= text[end] && text[end] <= '9')
			end++
		}
		if capitals {
			part := text[start:end]
			names = append(names, goingWordsKey.FindAllString(part, -1)...)
			names = append(names, goingWordsProject.FindAllString(goingWordsKey.ReplaceAllString(part, " "), -1)...)
		}
		start = end
	}
	slices.Sort(names)
	return slices.Compact(names)
}

func goingNamesApart(b byte) bool {
	return b < utf8.RuneSelf && b != '-' && b != '_' && !goingCapital(b) && !('a' <= b && b <= 'z') && !('0' <= b && b <= '9')
}

func goingCapital(b byte) bool {
	return 'A' <= b && b <= 'Z'
}

func goingAnswerWords(answer []byte) string {
	words, _ := goingAnswerRead(answer, false)
	return words
}

var goingAnswerText = map[string]bool{"title": true, "name": true, "body": true, "question": true, "snippet": true,
	"markdown": true, "text": true, "label": true, "labels": true, "quote": true}

var goingAnswerReferences = map[string]bool{"blocked_by": true, "needs": true}

var goingAnswerEchoes = map[string]bool{"filters": true}

var goingProseFields = func() map[string]bool {
	prose := maps.Clone(goingAnswerText)
	for _, field := range []string{"summary", "reply", "reason", "message", "description", "words", "diff", "result"} {
		prose[field] = true
	}
	return prose
}()

const goingProjectList = "/api/v2/projects"

func goingNameWhole(value string) bool {
	return value != "" && (text.IsIssueKey(value) || goingCapital(value[0]) && goingWordsProject.FindString(value) == value)
}

func goingAnswerRead(answer []byte, identities bool) (string, []string) {
	type container struct {
		object, wantKey, echo bool
		field                 string
	}
	var open []container
	var words, names []string
	decoder := json.NewDecoder(bytes.NewReader(answer))
	for {
		token, err := decoder.Token()
		if err != nil {
			if !errors.Is(err, io.EOF) {
				words = append(words, string(answer))
			}
			break
		}
		if word, isText := token.(string); isText {
			words = append(words, word)
		}
		if !identities {
			continue
		}
		top := len(open) - 1
		if delim, isDelim := token.(json.Delim); isDelim {
			if delim == '{' || delim == '[' {
				field, echo := "", false
				if top >= 0 {
					field, echo = open[top].field, open[top].echo || goingAnswerEchoes[open[top].field]
				}
				open = append(open, container{object: delim == '{', wantKey: delim == '{', field: field, echo: echo})
				continue
			}
			open = open[:top]
			if top > 0 && open[top-1].object {
				open[top-1].wantKey = true
			}
			continue
		}
		if top >= 0 && open[top].object && open[top].wantKey {
			open[top].field, _ = token.(string)
			open[top].wantKey = false
			continue
		}
		if value, isText := token.(string); isText && (top < 0 || !open[top].echo && !goingAnswerText[open[top].field] && !goingAnswerReferences[open[top].field]) && goingNameWhole(value) {
			names = append(names, value)
		}
		if top >= 0 && open[top].object {
			open[top].wantKey = true
		}
	}
	slices.Sort(names)
	return strings.Join(words, "\n"), slices.Compact(names)
}

func goingNamesSplit(names []string) (issues, projects []string) {
	for _, name := range names {
		if goingWordsKey.FindString(name) == name {
			issues = append(issues, name)
		} else {
			projects = append(projects, name)
		}
	}
	return issues, projects
}

var goingNamesSeenSQL = `with viewers as (select distinct given.viewer from unnest($3::jsonb[]) as given(viewer))
	select k.key, bool_or(not ` + access.IssueKeyHiddenClause("k.key", "v.viewer") + `),
		exists (select 1 from issues i where i.key = k.key) from unnest($1::text[]) as k(key) cross join viewers v group by k.key
	union all select p.key, bool_or(` + access.ProjectClause("p.key", "v.viewer") + `), true
		from projects p cross join viewers v where p.key = any($2::text[]) group by p.key`

func (s *Server) namesSeen(ctx context.Context, reader model.Actor, names []string, before ...model.Viewer) (seen, mentioned, lost []string, err error) {
	if len(names) == 0 {
		return nil, nil, nil, nil
	}
	after, err := s.ViewerOf(ctx, reader)
	if err != nil {
		return nil, nil, nil, err
	}
	return s.namesSeenBy(ctx, names, append(slices.Clone(before), after))
}

func (s *Server) namesSeenBy(ctx context.Context, names []string, viewers []model.Viewer) (seen, mentioned, lost []string, err error) {
	issues, projects := goingNamesSplit(names)
	arguments := make([]string, len(viewers))
	for i, viewer := range viewers {
		arguments[i] = string(access.VisibilityArgument(viewer))
	}
	visible, stands := make(map[string]bool, len(names)), make(map[string]bool, len(names))
	rows, err := s.Deps.Store.Pool.Query(ctx, goingNamesSeenSQL, issues, projects, arguments)
	if err != nil {
		return nil, nil, nil, err
	}
	var name string
	var sees, held bool
	if _, err := pgx.ForEachRow(rows, []any{&name, &sees, &held}, func() error {
		visible[name], stands[name] = visible[name] || sees, stands[name] || held
		return nil
	}); err != nil {
		return nil, nil, nil, err
	}
	for name, sees := range visible {
		switch {
		case sees && stands[name]:
			seen = append(seen, name)
		case stands[name]:
			mentioned, lost = append(mentioned, name), append(lost, name)
		default:
			mentioned = append(mentioned, name)
		}
	}
	slices.Sort(seen)
	slices.Sort(mentioned)
	slices.Sort(lost)
	return seen, mentioned, lost, nil
}

func (s *Server) readNames(ctx context.Context, reader model.Actor, before model.Viewer, path string, query url.Values, answer []byte) (read, mentioned []string, err error) {
	words, returned := goingAnswerRead(answer, path != goingProjectList)
	answered, addressed := goingNamesIn(words), goingNamesIn(path)
	seen, unseen, lost, err := s.namesSeen(ctx, reader, slices.Concat(goingNamesIn(query.Encode()), answered, returned, addressed), before)
	if err != nil {
		return nil, nil, err
	}
	held := func(name string) bool {
		_, sees := slices.BinarySearch(seen, name)
		_, gone := slices.BinarySearch(lost, name)
		return sees || gone
	}
	read = slices.Concat(seen, slices.DeleteFunc(slices.Concat(returned, addressed), func(name string) bool { return !held(name) && !text.IsIssueKey(name) }))
	mentioned = slices.DeleteFunc(unseen, func(name string) bool {
		_, found := slices.BinarySearch(answered, name)
		_, identity := slices.BinarySearch(returned, name)
		return !found || identity
	})
	return read, mentioned, nil
}

func (b *PlanBackend) InputsHidden(ctx context.Context, run string) (bool, error) {
	defer core.AuthTimeOf(ctx).Span()()
	if listed, err := runsMadeFrom(ctx, b.Q, []string{run}); err != nil || len(listed) > 0 {
		return false, err
	}
	var named string
	if err := b.Q.QueryRow(ctx, goingRunInputNames, run, agentwire.StepTool).Scan(&named); err != nil {
		return false, err
	}
	issues, projects := goingNamesSplit(strings.Fields(named))
	hidden, err := b.hiddenNames(ctx, issues, projects)
	return len(hidden) != 0, err
}

func (b *PlanBackend) mentionsRead(ctx context.Context) ([]string, error) {
	if b.Run == "" || b.mentionsKnown {
		return b.mentions, nil
	}
	hidden, err := b.InputsHidden(ctx, b.Run)
	if err != nil {
		return nil, err
	}
	if !hidden {
		var named string
		if err := b.Q.QueryRow(ctx, goingRunMentionedNames, b.Run).Scan(&named); err != nil {
			return nil, err
		}
		b.mentions = strings.Fields(named)
	}
	b.mentionsKnown = true
	return b.mentions, nil
}

func (b *PlanBackend) landedAnswer(answer agentwire.CallAnswer) agentwire.CallAnswer {
	if code, withheld := b.withheldRefusal(answer); withheld {
		answer.Body = apirefusal.AgentBody(code, goingRowRefusedWords)
	}
	return answer
}

func (b *PlanBackend) withheldRefusal(answer agentwire.CallAnswer) (apicode.Code, bool) {
	var refused struct{ Code string }
	if b.viewer.Open || json.Unmarshal(answer.Body, &refused) != nil {
		return apicode.Code{}, false
	}
	for _, code := range core.PriorityRefusals {
		if refused.Code == code.Name() {
			return code, true
		}
	}
	return apicode.Code{}, false
}

func (b *PlanBackend) TellForAPI(ctx context.Context, plan *goingplan.Plan) error {
	if !b.HidesNoWords() {
		if hidden, err := b.InputsHidden(ctx, plan.Run); err != nil || hidden {
			if err == nil {
				err = PlanTargetRefusal()
			}
			return err
		}
	}
	b.Run = plan.Run
	landings, err := b.Landings(ctx, plan.Run)
	if err != nil {
		return err
	}
	var keys []string
	name := func(key string) {
		if text.IsIssueKey(key) {
			keys = append(keys, key)
		}
	}
	reasons, told, unchanged, retries := make(map[int]string), make(map[int]bool), make(map[int]bool), make(map[int]bool)
	made := make(map[int]string)
	for _, landing := range landings {
		if landing.Plan != plan.Number {
			continue
		}
		if landing.Effect != nil {
			name(landing.Effect.Item)
			if landing.Effect.Kind == "made" {
				made[landing.Row] = landing.Effect.Item
			}
			continue
		}
		var answer goingUnchanged
		told[landing.Row] = json.Unmarshal(b.landedAnswer(landing.Answer).Body, &answer) == nil && answer.Message != ""
		unchanged[landing.Row] = answer.Unchanged
		retries[landing.Row] = goingRowRetries(landing.Answer.Status, answer.Code)
		if !told[landing.Row] {
			answer.Message = goingRowRefusedWords
		}
		reasons[landing.Row] = answer.Message
		for _, key := range core.IssueKeyInText.FindAllString(answer.Message, -1) {
			name(key)
		}
	}
	if err := b.NameRows(ctx, plan, keys...); err != nil {
		return err
	}
	delivered, err := goingDelivered(ctx, b.Q, made)
	if err != nil {
		return err
	}
	said := []GoingSaid{{Words: plan.Summary}}
	for i := range plan.Rows {
		if plan.Rows[i].State == "done" {
			plan.Rows[i].Delivered = delivered[plan.Rows[i].Number]
		}
		if reason, refused := reasons[plan.Rows[i].Number]; refused && (plan.Rows[i].State != "done" || told[plan.Rows[i].Number]) {
			plan.Rows[i].Reason = toldReason(reason, plan.Titles)
		}
		plan.Rows[i].Unchanged = plan.Rows[i].State == "done" && unchanged[plan.Rows[i].Number]
		plan.Rows[i].Retry = plan.Rows[i].State == "failed" && retries[plan.Rows[i].Number]
		said = append(said, GoingDispatchSaid(plan.Rows[i].Reason))
	}
	written, err := GoingRowWords(plan.Rows)
	if err != nil {
		return err
	}
	hides := make([]bool, len(said)+len(written))
	if !b.HidesNoWords() {
		if hides, err = b.PlanSaidHidden(ctx, append(slices.Clone(said), written...)); err != nil {
			return err
		}
	}
	if slices.Contains(hides[len(said):], true) {
		return PlanTargetRefusal()
	}
	if hides[0] {
		plan.Summary = GoingPlanSummaryWords
	}
	for i := range plan.Rows {
		if hides[i+1] {
			plan.Rows[i].Reason = goingRowRefusedWords
		}
	}
	for _, landing := range landings {
		if landing.Plan != plan.Number || landing.Effect == nil || landing.Effect.Kind != "create" || landing.Row >= len(plan.Rows) {
			continue
		}
		if _, visible := plan.Titles[landing.Effect.Item]; visible {
			plan.Rows[landing.Row].Created = landing.Effect.Item
		}
	}
	return nil
}

const goingDeliveredStatement = `with made as (select unnest($1::uuid[]) as id),
	sent as (
		select made.id as made, m.id, m.target from made join messages m on m.id = made.id
		union all
		select made.id, m.id, m.target from made join messages m on m.broadcast_id = made.id
	),
	outcome as (
		select s.made, case
			when not exists (select from message_deliveries d where d.message_id = s.id)
				then case when s.target is null then '` + goingplan.DeliveredPosted + `' else '` + goingplan.DeliveredUnknown + `' end
			when exists (select from message_deliveries d where d.message_id = s.id and d.state = '` + model.DeliveryStateSent + `') then '` + goingplan.DeliveredSent + `'
			when exists (select from message_deliveries d where d.message_id = s.id and d.state = '` + model.DeliveryStateQueued + `') then '` + goingplan.DeliveredQueued + `'
			when exists (select from message_deliveries d where d.message_id = s.id and d.state = '` + model.DeliveryStatePending + `') then '` + goingplan.DeliveredPending + `'
			else '` + goingplan.DeliveredFailed + `' end as outcome
		from sent s
	)
	select made::text, outcome, count(*)::int from outcome group by made, outcome`

var goingDeliveredOrder = []string{goingplan.DeliveredSent, goingplan.DeliveredQueued, goingplan.DeliveredPending,
	goingplan.DeliveredFailed, goingplan.DeliveredUnknown, goingplan.DeliveredPosted}

func goingDelivered(ctx context.Context, q core.Queryer, made map[int]string) (map[int][]goingplan.Delivered, error) {
	rowsOf := make(map[string][]int)
	for row, item := range made {
		if id, err := uuid.Parse(item); err == nil {
			rowsOf[id.String()] = append(rowsOf[id.String()], row)
		}
	}
	delivered := make(map[int][]goingplan.Delivered)
	if len(rowsOf) == 0 {
		return delivered, nil
	}
	rows, err := q.Query(ctx, goingDeliveredStatement, slices.Collect(maps.Keys(rowsOf)))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var one goingplan.Delivered
		if err := rows.Scan(&id, &one.Outcome, &one.Count); err != nil {
			return nil, err
		}
		for _, row := range rowsOf[id] {
			delivered[row] = append(delivered[row], one)
		}
	}
	for _, outcomes := range delivered {
		slices.SortFunc(outcomes, func(a, b goingplan.Delivered) int {
			return slices.Index(goingDeliveredOrder, a.Outcome) - slices.Index(goingDeliveredOrder, b.Outcome)
		})
	}
	return delivered, rows.Err()
}

func (b *PlanBackend) ReadableUndo(ctx context.Context, lines []goingplan.UndoLine) ([]goingplan.UndoLine, error) {
	readable := slices.Clone(lines)
	var fields []*goingplan.UndoField
	var said []string
	for i := range readable {
		readable[i].Fields = slices.Clone(readable[i].Fields)
		for j := range readable[i].Fields {
			fields = append(fields, &readable[i].Fields[j])
			said = append(said, readable[i].Fields[j].Message)
		}
	}
	hides, err := b.NamesHidden(ctx, "", said)
	if err != nil {
		return nil, err
	}
	for at, field := range fields {
		if hides[at] {
			field.Message = GoingKeptRefusedWords
		}
	}
	return readable, nil
}

func goingRowShown(row goingplan.Row) []string {
	var shown []string
	for _, value := range row.Values {
		if value.Shown != "" {
			shown = append(shown, value.Shown)
		}
	}
	return shown
}

func GoingRowWords(rows []goingplan.Row) ([]GoingSaid, error) {
	words := make([]GoingSaid, 0, 5*len(rows))
	for _, row := range rows {
		var source json.RawMessage
		if row.Source != nil {
			var err error
			if source, err = json.Marshal(row.Source); err != nil {
				return nil, err
			}
		}
		var called json.RawMessage
		if shown := goingRowShown(row); len(shown) != 0 {
			var err error
			if called, err = json.Marshal(shown); err != nil {
				return nil, err
			}
		}
		for _, written := range []json.RawMessage{row.Arguments, row.Before, row.After, row.Was, source, called} {
			if len(written) == 0 {
				continue
			}
			said, err := GoingFrameWords(written)
			if err != nil {
				return nil, err
			}
			words = append(words, said)
		}
	}
	return words, nil
}

// TellKeptForAPI takes out of a plan that a kept answer holds what TellForAPI leaves out of a fresh read for the
// backend's person now: the title of each issue that they no longer see, the words of a reason that names one, and the
// words of a refusal about priorities that they no longer read. It says whether it took anything out.
func (b *PlanBackend) TellKeptForAPI(ctx context.Context, plan *goingplan.Plan) (bool, error) {
	keys := slices.Collect(maps.Keys(plan.Titles))
	for _, row := range plan.Rows {
		keys = append(keys, core.IssueKeyInText.FindAllString(row.Reason, -1)...)
	}
	visible, err := b.VisibleTitles(ctx, keys)
	if err != nil {
		return false, err
	}
	told, err := b.withholdPriorityReasons(ctx, plan)
	if err != nil {
		return false, err
	}
	for key := range plan.Titles {
		if _, seen := visible[key]; !seen {
			delete(plan.Titles, key)
			told = true
		}
	}
	for i := range plan.Rows {
		if reason := toldReason(plan.Rows[i].Reason, visible); reason != plan.Rows[i].Reason {
			plan.Rows[i].Reason, told = reason, true
		}
	}
	return told, nil
}

func (b *PlanBackend) withholdPriorityReasons(ctx context.Context, plan *goingplan.Plan) (bool, error) {
	if b.viewer.Open || !slices.ContainsFunc(plan.Rows, func(row goingplan.Row) bool { return row.Reason != "" }) {
		return false, nil
	}
	landings, err := goingplan.Landings(ctx, b.Q, plan.Run)
	if err != nil {
		return false, err
	}
	told := false
	for i := range plan.Rows {
		row := &plan.Rows[i]
		if row.Reason != "" && slices.ContainsFunc(landings, func(landing goingplan.Landing) bool {
			_, withheld := b.withheldRefusal(landing.Answer)
			return withheld && landing.Plan == plan.Number && landing.Row == row.Number && landing.Effect == nil
		}) {
			row.Reason, told = goingRowRefusedWords, true
		}
	}
	return told, nil
}

func toldReason(reason string, titles map[string]string) string {
	for _, key := range core.IssueKeyInText.FindAllString(reason, -1) {
		if _, visible := titles[key]; !visible {
			return goingRowRefusedWords
		}
	}
	return reason
}

func (b *PlanBackend) VisibleTitles(ctx context.Context, keys []string) (map[string]string, error) {
	if len(keys) == 0 {
		return nil, nil
	}
	rows, err := b.Q.Query(ctx, `select i.key, i.title from issues i where i.key = any($1::text[]) and `+
		access.IssueProjectClause("i.key", "$2"), keys, b.visibility)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	titles := make(map[string]string, len(keys))
	for rows.Next() {
		var key, title string
		if err := rows.Scan(&key, &title); err != nil {
			return nil, err
		}
		titles[key] = title
	}
	return titles, rows.Err()
}

// NameRows reads, as the person, the titles of the issues that the plan's rows and keys name
// (plan.Titles) and the names of the people that its rows name (NamePeople): the words that a key
// and a login of a row are shown with.
func (b *PlanBackend) NameRows(ctx context.Context, plan *goingplan.Plan, keys ...string) error {
	named, _ := goingPlanNamed(*plan)
	var err error
	if plan.Titles, err = b.VisibleTitles(ctx, append(keys, named...)); err != nil {
		return err
	}
	return b.NamePeople(ctx, plan)
}

// NamePeople reads the name that each person the plan's rows name goes by into plan.People.
func (b *PlanBackend) NamePeople(ctx context.Context, plan *goingplan.Plan) error {
	_, logins := goingPlanNamed(*plan)
	plan.People = nil
	if len(logins) == 0 {
		return nil
	}
	rows, err := b.Q.Query(ctx, `select email, name from people where email = any($1::text[]) and coalesce(name, '') <> ''`, logins)
	if err != nil {
		return err
	}
	defer rows.Close()
	plan.People = make(map[string]string, len(logins))
	for rows.Next() {
		var login, name string
		if err := rows.Scan(&login, &name); err != nil {
			return err
		}
		plan.People[login] = name
	}
	return rows.Err()
}

func goingPlanNamed(plan goingplan.Plan) (keys, logins []string) {
	for _, row := range plan.Rows {
		named, people := goingRowNamed(row)
		keys, logins = append(keys, named...), append(logins, people...)
	}
	return keys, logins
}

func goingRowNamed(row goingplan.Row) (keys, logins []string) {
	key := func(value json.RawMessage) {
		if named := goingtools.ArgumentText(value); text.IsIssueKey(named) {
			keys = append(keys, named)
		}
	}
	if text.IsIssueKey(row.Issue) {
		keys = append(keys, row.Issue)
	}
	for _, written := range []json.RawMessage{row.Arguments, row.Before, row.After} {
		var fields goingtools.Arguments
		if json.Unmarshal(written, &fields) != nil {
			continue
		}
		for field, value := range fields {
			switch goingplan.IssueField(field) {
			case "parent", "before", "after", "blocked_by":
				key(value)
				several, _ := goingtools.ArgumentList[json.RawMessage](value)
				for _, one := range several {
					key(one)
				}
			}
		}
		if login := goingtools.ArgumentText(fields["assignee"]); login != "" {
			logins = append(logins, login)
		}
	}
	if row.Claim != nil && row.Claim.Kind == "user" {
		logins = append(logins, row.Claim.ID)
	}
	return keys, logins
}

func GoingFrameWords(data []byte) (GoingSaid, error) {
	var held any
	if err := json.Unmarshal(data, &held); err != nil {
		return GoingSaid{}, err
	}
	var said GoingSaid
	var words []string
	var read func(string, any)
	read = func(field string, value any) {
		switch value := value.(type) {
		case string:
			words = append(words, value)
			if field != "" && !goingProseFields[field] && goingProjectWhole(value) {
				said.Projects = append(said.Projects, value)
			}
		case []any:
			for _, one := range value {
				read(field, one)
			}
		case map[string]any:
			for name, one := range value {
				if name != "text" {
					words = append(words, name)
				}
				read(name, one)
			}
		}
	}
	read("", held)
	said.Words = strings.Join(words, "\n")
	return said, nil
}
