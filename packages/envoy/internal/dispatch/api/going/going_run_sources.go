package going

import (
	"cmp"
	"context"
	"encoding/json"
	jsonv2 "encoding/json/v2"
	"fmt"
	"maps"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/contracts/keyshape"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/graphstore"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	goingEarlierTurns = 8
	GoingWordsHidden  = "You can no longer see something this answer was made from."

	sourceProject  = "project"
	sourceIssue    = "issue"
	sourcePlace    = "place_issue"
	sourceDocument = "artifact"
	sourceComment  = "comment"
	sourceAsk      = "ask"
	sourceMessage  = "message"
	sourceSession  = "session"
	sourcePerson   = "person"
	sourceOpen     = "open"
	sourceOwn      = "own"
	sourceUnknown  = "unknown"
)

type goingSource struct{ kind, id string }

type goingSources map[goingSource]bool

func (g goingSources) MarshalJSON() ([]byte, error) {
	lists := make(map[string][]string)
	for source := range g {
		lists[source.kind] = append(lists[source.kind], source.id)
	}
	for _, ids := range lists {
		slices.Sort(ids)
	}
	return json.Marshal(lists)
}

func (g *goingSources) UnmarshalJSON(encoded []byte) error {
	var lists map[string][]string
	if err := json.Unmarshal(encoded, &lists); err != nil {
		return err
	}
	*g = make(goingSources)
	for kind, ids := range lists {
		for _, id := range ids {
			(*g)[goingSource{kind, id}] = true
		}
	}
	return nil
}

func (g goingSources) add(kind, id string) {
	if id != "" {
		g[goingSource{kind, id}] = true
	}
}

func (g goingSources) addNames(names []string) {
	issues, projects := goingNamesSplit(names)
	for _, key := range issues {
		g.add(sourceIssue, key)
	}
	for _, key := range projects {
		g.add(sourceProject, key)
	}
}

type goingAnswerBody struct {
	raw          []byte
	tree         any
	read, strict bool
}

func (b *goingAnswerBody) strictTree() (any, bool) {
	if !b.read {
		b.read = true
		b.strict = jsonv2.Unmarshal(b.raw, &b.tree) == nil
		if !b.strict {
			b.tree = nil
		}
	}
	return b.tree, b.strict
}

func (b *goingAnswerBody) value() (any, error) {
	if tree, strict := b.strictTree(); strict {
		return tree, nil
	}
	var answer any
	err := json.Unmarshal(b.raw, &answer)
	return answer, err
}

func (b *goingAnswerBody) words(identities bool) (string, []string) {
	tree, strict := b.strictTree()
	if !strict {
		return goingAnswerRead(b.raw, identities)
	}
	reader := goingTreeReader{identities: identities}
	reader.value(tree, "", false, true)
	slices.Sort(reader.names)
	return strings.Join(reader.words, "\n"), slices.Compact(reader.names)
}

type goingTreeReader struct {
	identities   bool
	words, names []string
}

func (r *goingTreeReader) value(value any, field string, echo, top bool) {
	switch value := value.(type) {
	case string:
		r.words = append(r.words, value)
		if r.identities && (top || !echo && !goingAnswerText[field] && !goingAnswerReferences[field]) && goingNameWhole(value) {
			r.names = append(r.names, value)
		}
	case map[string]any:
		inner := echo || goingAnswerEchoes[field]
		for key, each := range value {
			r.words = append(r.words, key)
			r.value(each, key, inner, false)
		}
	case []any:
		inner := echo || goingAnswerEchoes[field]
		for _, each := range value {
			r.value(each, field, inner, false)
		}
	}
}

func (g goingSources) readFrom(sources map[string]core.GoingReadRows, pattern, path string, decoded *goingAnswerBody) (everyProject bool) {
	rows, listed := sources[pattern]
	asked, err := url.Parse(path)
	if !listed || err != nil {
		g.add(sourceUnknown, pattern)
		return false
	}
	if rows.Open || rows.Unheld {
		g.add(sourceOpen, pattern)
	}
	if rows.Nothing || rows.Projects {
		return false
	}
	if rows.Members != nil {
		return g.readMembers(rows.Members, pattern, decoded.raw)
	}
	named := strings.Split(asked.Path, "/")
	addressed := false
	segments := strings.Split(pattern, "/")
	for at, segment := range segments {
		switch {
		case segment == "{key}" && at > 0 && (segments[at-1] == "issues" || segments[at-1] == "projects"):
			project, _, _ := strings.Cut(named[at], "-")
			g.add(sourceProject, project)
			addressed = true
		case segment == "{id}" && rows.Item != "":
			g.add(rows.Item, named[at])
			addressed = true
		case segment == "{session_id}":
			g.add(sourceSession, named[at])
			addressed = true
		}
	}
	if rows.IssueQuery != "" {
		key := asked.Query().Get(rows.IssueQuery)
		if !text.IsIssueKey(key) {
			g.add(sourceUnknown, pattern)
			return false
		}
		project, _, _ := strings.Cut(key, "-")
		g.add(sourceProject, project)
		addressed = true
	}
	answer, err := decoded.value()
	if err != nil {
		if !addressed {
			g.add(sourceUnknown, pattern)
		}
		return false
	}
	g.addNamed(answer)
	items := []any{answer}
	page, _ := answer.(map[string]any)
	if list, isList := answer.([]any); isList {
		items = list
	} else if page["items"] != nil {
		items, _ = page["items"].([]any)
	}
	if rows.Events {
		g.addEvents(items)
	} else {
		g.addRows(rows, items)
	}
	total, _ := page["total"].(float64)
	if addressed || int(total) <= len(items) {
		return false
	}
	projects := asked.Query()["project"]
	for _, each := range projects {
		for project := range strings.SplitSeq(each, ",") {
			g.add(sourceProject, project)
		}
	}
	return len(projects) == 0
}

func (g goingSources) readMembers(members *core.GoingReadMembers, pattern string, body []byte) (everyProject bool) {
	var answer struct {
		Items []struct {
			Read   string          `json:"read"`
			Status int             `json:"status"`
			Body   json.RawMessage `json:"body"`
		} `json:"items"`
	}
	if json.Unmarshal(body, &answer) != nil {
		g.add(sourceUnknown, pattern)
		return false
	}
	for _, member := range answer.Items {
		if member.Status/100 != 2 {
			continue
		}
		asked, err := url.Parse(member.Read)
		if err != nil {
			g.add(sourceUnknown, pattern)
			continue
		}
		read := members.Match(asked.Path)
		if _, decided := members.Rows[read]; !decided {
			g.add(sourceUnknown, cmp.Or(read, pattern))
			continue
		}
		everyProject = g.readFrom(members.Rows, read, member.Read, &goingAnswerBody{raw: member.Body}) || everyProject
	}
	return everyProject
}

func (g goingSources) addRows(rows core.GoingReadRows, items []any) {
	for _, item := range items {
		row, _ := item.(map[string]any)
		kind := rows.Kind
		if kind == "" {
			kind, _ = row["kind"].(string)
		}
		id, _ := row[rows.ID].(string)
		if !rowDeleted(row) {
			switch kind {
			case "document":
				g.add(sourceDocument, id)
			case sourceProject, sourceDocument, sourceComment, sourceAsk, sourceMessage, sourceSession:
				g.add(kind, id)
			}
		}
		if replies, _ := row["replies"].([]any); len(replies) != 0 {
			g.addRows(core.GoingReadRows{Kind: cmp.Or(rows.Replies, kind), ID: rows.ID}, replies)
		}
	}
}

func rowDeleted(row map[string]any) bool {
	if deleted, isFlag := row["deleted"].(bool); isFlag && deleted {
		return true
	}
	at, isText := row["deleted_at"].(string)
	return isText && at != ""
}

func (g goingSources) addEvents(items []any) {
	for _, item := range items {
		event, _ := item.(map[string]any)
		payload, _ := event["payload"].(map[string]any)
		name, _ := event["type"].(string)
		id, _ := payload["id"].(string)
		if kind, holdsWords := refs.EventPostKinds[name]; holdsWords && !rowDeleted(payload) {
			g.add(string(kind), id)
		}
	}
}

func (g goingSources) addNamed(value any) {
	switch value := value.(type) {
	case string:
		if text.IsIssueKey(value) {
			project, _, _ := strings.Cut(value, "-")
			g.add(sourceProject, project)
		}
	case []any:
		for _, each := range value {
			g.addNamed(each)
		}
	case map[string]any:
		for field, each := range value {
			named, _ := each.(string)
			counted, _ := each.(map[string]any)
			switch {
			case goingAnswerText[field] || goingAnswerReferences[field]:
				continue
			case field == "project" || field == "project_key":
				g.add(sourceProject, named)
			case goingDocumentFields[field]:
				g.add(sourceDocument, named)
			case field == "block_artifact":
				id, _ := counted["id"].(string)
				g.add(sourceDocument, id)
			case goingNodeFields[field] && counted["kind"] != nil:
				if rowDeleted(counted) {
					continue
				}
				g.addNode(counted)
			case field == "by_project":
				for project := range counted {
					g.add(sourceProject, project)
				}
			}
			g.addNamed(each)
		}
	}
}

var (
	goingDocumentFields = map[string]bool{"artifact_id": true, "question_document": true, "ask_question_document": true, "scope_artifact_id": true}
	goingNodeFields     = map[string]bool{"node": true, "block": true, "parent": true}
)

type goingNodeRule struct{ source, holder, open, unknown string }

const (
	goingHeldByKey     = "key"
	goingHeldBeside    = "beside"
	goingHeldBySubject = "subject"
)

var goingNodeRules = map[string]goingNodeRule{
	graphstore.KindArtifact:    {source: sourceDocument},
	graphstore.KindAsk:         {source: sourceAsk},
	graphstore.KindComment:     {source: sourceComment},
	graphstore.KindMessage:     {source: sourceMessage},
	graphstore.KindSession:     {source: sourceSession},
	graphstore.KindPerson:      {source: sourcePerson},
	graphstore.KindIssue:       {holder: goingHeldByKey},
	refs.BlockNodeKind:         {holder: goingHeldBeside},
	"ask_block":                {holder: goingHeldBeside},
	"comment_block":            {holder: goingHeldBeside},
	"message_block":            {holder: goingHeldBeside},
	graphstore.KindLensBlock:   {holder: goingHeldBeside},
	"component":                {holder: goingHeldBeside},
	graphstore.KindConstraint:  {holder: goingHeldBeside},
	graphstore.KindInteraction: {holder: goingHeldBeside},
	graphstore.KindLens:        {holder: goingHeldBeside},
	graphstore.KindLensKind:    {open: "every reader reads a lens kind (refs.ReadByEveryReader)"},
	graphstore.KindRisk:        {holder: goingHeldBeside},
	refs.ResultNodeKind:        {holder: goingHeldBeside},
	graphstore.KindPage:        {holder: goingHeldBySubject},
	graphstore.KindRole:        {unknown: "a role is read by its own rule (access.RoleClause), which no source of a run states"},
}

func (g goingSources) addNode(node map[string]any) {
	kind, _ := node["kind"].(string)
	id, _ := node["id"].(string)
	if id == "" {
		id, _ = node["address"].(string)
	}
	rule, stated := goingNodeRules[kind]
	session, ofSession := strings.CutPrefix(id, graphstore.SessionPageID(""))
	switch {
	case !stated || id == "" || rule.unknown != "":
		g.add(sourceUnknown, cmp.Or(kind, "node"))
	case rule.source != "":
		g.add(rule.source, id)
	case rule.open != "":
	case rule.holder == goingHeldByKey && text.IsIssueKey(id):
		g.addNamed(id)
	case rule.holder == goingHeldBySubject && ofSession:
		g.add(sourceSession, session)
	case rule.holder == goingHeldBeside && g.heldBeside(node, id):
	default:
		g.add(sourceUnknown, kind)
	}
}

func (g goingSources) heldBeside(node map[string]any, id string) bool {
	parent, _ := node["parent"].(map[string]any)
	parentKey, _ := node["parent"].(string)
	project, _ := node["project"].(string)
	issue, _ := node["issue_key"].(string)
	if parent["kind"] != nil || text.IsIssueKey(parentKey) || project != "" || text.IsIssueKey(issue) {
		return true
	}
	holder, _, _ := strings.Cut(id, "/")
	switch {
	case text.IsIssueKey(holder):
		g.addNamed(holder)
	case core.ProjectKeyPattern.MatchString(holder):
		g.add(sourceProject, holder)
	default:
		return false
	}
	return true
}

type goingMadeFrom struct {
	MadeFrom  goingSources `json:"made_from"`
	Mentioned string       `json:"mentioned,omitempty"`
}

type goingSourceList struct {
	mu             sync.Mutex
	saved, unsaved goingSources
	recorded       goingSources
	unmentioned    []string
	offered        map[string]string
}

func (l *goingSourceList) offer(answer []byte, seen func(project string) bool) error {
	var list struct{ Items []struct{ Key, Name string } }
	if err := json.Unmarshal(answer, &list); err != nil {
		return fmt.Errorf("read the projects of a list: %w", err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.offered == nil {
		l.offered = make(map[string]string)
	}
	for _, project := range list.Items {
		if seen(project.Key) {
			l.offered[project.Key] = project.Name
		}
	}
	return nil
}

func (l *goingSourceList) passOn(words string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	named := make(goingSources)
	for key, name := range l.offered {
		if text.NamesProject(words, key, name) {
			named.add(sourceProject, key)
		}
	}
	l.add(named)
}

func (l *goingSourceList) passOnKeys(keys []string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	named := make(goingSources)
	for _, key := range keys {
		if _, listed := l.offered[key]; listed {
			named.add(sourceProject, key)
		}
	}
	l.add(named)
}

func (l *goingSourceList) pending() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.unsaved) != 0 || len(l.unmentioned) != 0
}

func goingNamesList(names []string) string {
	slices.Sort(names)
	return strings.Join(slices.Compact(names), " ")
}

func (l *goingSourceList) passOnFrames(frames ...agentwire.Frame) error {
	for _, frame := range frames {
		words, err := GoingFrameWords(frame.Data)
		if err != nil {
			return err
		}
		l.passOn(words.Words)
	}
	return nil
}

func (l *goingSourceList) record(read goingSources, mentioned ...string) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.add(read)
	l.unmentioned = append(l.unmentioned, mentioned...)
}

func (l *goingSourceList) add(read goingSources) {
	if l.unsaved == nil {
		l.unsaved = make(goingSources)
	}
	maps.Copy(l.unsaved, read)
	maps.DeleteFunc(l.unsaved, func(source goingSource, _ bool) bool { return l.saved[source] })
}

func (l *goingSourceList) hold(recorded goingSources) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.recorded == nil {
		l.recorded = make(goingSources)
	}
	maps.Copy(l.recorded, recorded)
}

func (l *goingSourceList) wantsSaving() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.saved == nil || len(l.unsaved) != 0 || len(l.unmentioned) != 0
}

func (l *goingSourceList) all() goingSources {
	l.mu.Lock()
	defer l.mu.Unlock()
	all := make(goingSources, len(l.recorded)+len(l.saved)+len(l.unsaved)+len(l.offered))
	maps.Copy(all, l.recorded)
	maps.Copy(all, l.saved)
	maps.Copy(all, l.unsaved)
	for key := range l.offered {
		all.add(sourceProject, key)
	}
	return all
}

func (l *goingSourceList) projects() []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	keys := slices.Concat(l.recorded.projects(), l.saved.projects(), l.unsaved.projects())
	for key := range l.offered {
		if key != "" {
			keys = append(keys, key)
		}
	}
	slices.Sort(keys)
	return slices.Compact(keys)
}

func (l *goingSourceList) take() (json.RawMessage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unsaved == nil {
		l.unsaved = make(goingSources)
	}
	body, err := json.Marshal(goingMadeFrom{MadeFrom: l.unsaved, Mentioned: goingNamesList(l.unmentioned)})
	if l.saved == nil {
		l.saved = make(goingSources)
	}
	maps.Copy(l.saved, l.unsaved)
	l.unsaved, l.unmentioned = nil, nil
	return body, err
}

func (a *AgentListener) recordRead(ctx context.Context, sources *goingSourceList, reader model.Actor, before model.Viewer, path string, answer agentwire.CallAnswer) error {
	read, mentioned, err := a.readSources(ctx, reader, before, path, answer, sources.offer)
	if err != nil {
		return err
	}
	sources.record(read, mentioned...)
	return nil
}

func (a *AgentListener) readSources(ctx context.Context, reader model.Actor, before model.Viewer, path string, answer agentwire.CallAnswer,
	offer func([]byte, func(string) bool) error) (goingSources, []string, error) {
	read := make(goingSources)
	if answer.Status/100 != 2 {
		return read, nil, nil
	}
	pattern := a.readPattern(ctx, path)
	rows := a.S.GoingReadSources[pattern]
	decoded := &goingAnswerBody{raw: answer.Body}
	everyProject := read.readFrom(a.S.GoingReadSources, pattern, path, decoded)
	if rows.Own {
		read.add(sourceOwn, cmp.Or(before.Person, "nobody"))
	}
	asked, err := url.Parse(path)
	if err != nil {
		return read, nil, nil
	}
	names, mentioned, err := Of(a.S).readNames(ctx, reader, before, asked.Path, asked.Query(), decoded)
	if err != nil {
		return nil, nil, err
	}
	if !rows.Projects || offer == nil {
		read.addNames(names)
	}
	ofSessions := false
	for source := range read {
		ofSessions = ofSessions || source.kind == sourceSession
	}
	if !everyProject && !rows.Unheld && !ofSessions && (!rows.Projects || offer == nil) {
		return read, mentioned, nil
	}
	after, err := a.S.ViewerOf(ctx, reader)
	if err != nil {
		return nil, nil, err
	}
	sees := slices.Concat(before.Sees, after.Sees)
	seen := func(project string) bool { return access.SeesEveryRow(before) || slices.Contains(sees, project) }
	if rows.Projects && offer != nil {
		if err := offer(answer.Body, seen); err != nil {
			return nil, nil, err
		}
	}
	if everyProject {
		for _, project := range sees {
			read.add(sourceProject, project)
		}
	}
	if ofSessions {
		projects, err := Of(a.S).projectsOfSessions(ctx, read)
		if err != nil {
			return nil, nil, err
		}
		maps.Copy(read, projects)
	}
	if rows.Unheld {
		maps.DeleteFunc(read, func(source goingSource, _ bool) bool {
			project, _, _ := strings.Cut(source.id, "-")
			return (source.kind == sourceProject || source.kind == sourceIssue) && !seen(project)
		})
	}
	return read, mentioned, nil
}

func (s *Server) projectsOfSessions(ctx context.Context, read goingSources) (goingSources, error) {
	var sessions []string
	for source := range read {
		if source.kind == sourceSession {
			sessions = append(sessions, source.id)
		}
	}
	rows, err := s.Deps.Store.Pool.Query(ctx, `select distinct pairs.project_key from (`+access.SessionProjectsSQL("$1::text[]")+`) pairs`, sessions)
	if err != nil {
		return nil, fmt.Errorf("read the projects of the listed sessions: %w", err)
	}
	projects := make(goingSources)
	var project string
	if _, err := pgx.ForEachRow(rows, []any{&project}, func() error {
		projects.add(sourceProject, project)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the projects of the listed sessions: %w", err)
	}
	return projects, nil
}

func (a *AgentListener) keepWorkerRead(ctx context.Context, request agentwire.CallRequest, reader model.Actor, before model.Viewer, path string, answer agentwire.CallAnswer) *apirefusal.AgentRefusal {
	read, mentioned, err := a.readSources(ctx, reader, before, path, answer, nil)
	if err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	if refusal := unnamedRefusal(read, path); refusal != nil {
		return refusal
	}
	if err := goingrun.NoteSources(ctx, a.S.Deps.Store.Pool, request.Run, request.LeaseToken, reader, before,
		goingrun.Sources{Named: read.projects()}); err != nil {
		return Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, err)
	}
	return Of(a.S).GoingWorkerError(agentwire.CallCall, request.Run, a.keepReadRecord(ctx, request.Run, request.LeaseToken, read, mentioned))
}

func (a *AgentListener) keepReadRecord(ctx context.Context, run, token string, read goingSources, mentioned []string) error {
	return goingrun.KeepReadRecord(ctx, a.S.Deps.Store.Pool, run, token, agentwire.StepModel, "Noted what was read",
		func(stored []byte) ([]byte, error) {
			var kept goingMadeFrom
			if stored != nil {
				if err := json.Unmarshal(stored, &kept); err != nil {
					return nil, err
				}
			}
			if kept.MadeFrom == nil {
				kept.MadeFrom = make(goingSources)
			}
			maps.Copy(kept.MadeFrom, read)
			kept.Mentioned = goingNamesList(append(strings.Fields(kept.Mentioned), mentioned...))
			return json.Marshal(kept)
		})
}

type goingTurn struct {
	goingrun.EarlierTurn
	Withheld, Outside bool
}

var goingOutsideTools = []string{agentwire.KindGitHub, agentwire.KindWeb, agentwire.KindWebSearch}

func (a *AgentListener) earlierTurns(ctx context.Context, run string, reader model.Actor, sources *goingSourceList) ([]goingTurn, error) {
	found, err := goingrun.EarlierTurns(ctx, a.S.Deps.Store.Pool, run, reader, goingEarlierTurns)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	runs := make([]string, len(found))
	for i, turn := range found {
		runs[i] = turn.ID
	}
	sights, err := Of(a.S).GoingRunSights(ctx, reader, runs)
	if err != nil {
		return nil, err
	}
	rows, err := a.S.Deps.Store.Pool.Query(ctx, `select distinct run_id::text from going_run_steps
		where run_id = any($1::uuid[]) and kind = $2 and body->'call'->>'tool' = any($3::text[])`, runs, agentwire.StepTool, goingOutsideTools)
	if err != nil {
		return nil, fmt.Errorf("read which earlier turns read outside Dispatch: %w", err)
	}
	outside, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which earlier turns read outside Dispatch: %w", err)
	}
	turns := make([]goingTurn, len(found))
	for i, turn := range found {
		sight := sights[turn.ID]
		switch {
		case turn.Reply == "":
		case sight.Listed && !sight.Hidden:
			sources.record(sight.madeFrom)
		default:
			turn.Reply = ""
			turns[i].Withheld = true
		}
		turns[i].EarlierTurn = turn
		turns[i].Outside = slices.Contains(outside, turn.ID)
	}
	return turns, nil
}

type goingRunSight struct {
	madeFrom       goingSources
	Listed, Hidden bool `json:"-" dispatch:"private"`
}

func (s *Server) HidesRunWords(ctx context.Context, reader model.Actor, run string) (bool, error) {
	sights, err := s.GoingRunSights(ctx, reader, []string{run})
	return sights[run].Hidden, err
}

func (s *Server) GoingRunSights(ctx context.Context, reader model.Actor, runs []string) (map[string]goingRunSight, error) {
	sights, err := s.ListedRunSights(ctx, reader, runs)
	if err != nil {
		return nil, err
	}
	unlisted := slices.DeleteFunc(slices.Clone(runs), func(run string) bool { return sights[run].Listed })
	if len(unlisted) == 0 {
		return sights, nil
	}
	named, err := s.runsNamingHidden(ctx, s.Deps.Store.Pool, reader, unlisted)
	if err != nil {
		return nil, err
	}
	for _, run := range unlisted {
		sights[run] = goingRunSight{madeFrom: make(goingSources), Hidden: named[run]}
	}
	return sights, nil
}

func (s *Server) ListedRunSights(ctx context.Context, reader model.Actor, runs []string) (map[string]goingRunSight, error) {
	sights, err := runsMadeFrom(ctx, s.Deps.Store.Pool, runs)
	if err != nil {
		return nil, err
	}
	wanted := make(goingSources)
	for _, sight := range sights {
		maps.Copy(wanted, sight.madeFrom)
	}
	hidden, err := s.HiddenSources(ctx, reader, wanted)
	if err != nil {
		return nil, err
	}
	for run, sight := range sights {
		for source := range sight.madeFrom {
			sight.Hidden = sight.Hidden || hidden[source]
		}
		sights[run] = sight
	}
	return sights, nil
}

func (b *PlanBackend) hidesWordsOf(ctx context.Context, run string) (bool, error) {
	reader := b.Writer.Actor
	sights, err := runsMadeFrom(ctx, b.Q, []string{run})
	if err != nil {
		return false, err
	}
	if sight, listed := sights[run]; listed {
		hidden, err := hiddenRows(ctx, b.Q, reader, b.viewer, sight.madeFrom)
		return len(hidden) != 0, err
	}
	named, err := Of(b.server).runsNamingHidden(ctx, b.Q, reader, []string{run})
	return named[run], err
}

func runsMadeFrom(ctx context.Context, q core.Queryer, runs []string) (map[string]goingRunSight, error) {
	rows, err := q.Query(ctx, `select run_id::text, body from going_run_steps
		where run_id = any($1::uuid[]) and kind = $2 and body ? 'made_from'`, runs, agentwire.StepModel)
	if err != nil {
		return nil, fmt.Errorf("read what the runs were made from: %w", err)
	}
	sights := make(map[string]goingRunSight)
	var run string
	var body goingMadeFrom
	if _, err := pgx.ForEachRow(rows, []any{&run, &body}, func() error {
		sight := sights[run]
		if !sight.Listed {
			sight = goingRunSight{madeFrom: make(goingSources), Listed: true}
		}
		maps.Copy(sight.madeFrom, body.MadeFrom)
		sights[run] = sight
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read what the runs were made from: %w", err)
	}
	return sights, nil
}

func (s *Server) runsNamingHidden(ctx context.Context, q core.Queryer, reader model.Actor, runs []string) (map[string]bool, error) {
	rows, err := q.Query(ctx, `select r.id::text, coalesce(r.words, ''), r.context, e.data
		from going_runs r join going_run_events e on e.run_id = r.id where r.id = any($1::uuid[])`, runs)
	if err != nil {
		return nil, fmt.Errorf("read the words of the runs that recorded no source: %w", err)
	}
	typed, ticked, said := map[string]string{}, map[string][]string{}, map[string][]GoingSaid{}
	var run, words string
	var page, data []byte
	if _, err := pgx.ForEachRow(rows, []any{&run, &words, &page, &data}, func() error {
		frame, err := GoingFrameWords(data)
		if err != nil {
			return err
		}
		hints, err := goingrun.DecodeContext(page)
		if err != nil {
			return err
		}
		if hints != nil {
			ticked[run] = hints.Issues
		}
		typed[run], said[run] = words, append(said[run], frame)
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read the words of the runs that recorded no source: %w", err)
	}
	if len(said) == 0 {
		return nil, nil
	}
	viewer, err := access.Resolve(asof.WithoutCut(ctx), q, reader)
	if err != nil {
		return nil, err
	}
	names := &PlanBackend{server: s.Server, Q: q, viewer: viewer, visibility: access.VisibilityArgument(viewer)}
	hidden := make(map[string]bool)
	for run, frames := range said {
		names.ticked = ticked[run]
		hides, err := names.SaidHidden(ctx, typed[run], frames)
		if err != nil {
			return nil, err
		}
		hidden[run] = slices.Contains(hides, true)
	}
	return hidden, nil
}

func (s *Server) HiddenSources(ctx context.Context, reader model.Actor, wanted goingSources) (goingSources, error) {
	if len(wanted) == 0 {
		return make(goingSources), nil
	}
	viewer, err := s.ViewerOf(ctx, reader)
	if err != nil {
		return nil, err
	}
	hidden, err := hiddenRows(ctx, s.Deps.Store.Pool, reader, viewer, wanted)
	if err != nil {
		return nil, err
	}
	var sessions []string
	for source := range wanted {
		if source.kind == sourceSession {
			sessions = append(sessions, source.id)
		}
	}
	if len(sessions) == 0 {
		return hidden, nil
	}
	roster, err := s.AgentRosterVisibility(core.WithHeldViewer(ctx, viewer), nil, sessions, false)
	if err != nil {
		return nil, err
	}
	known, err := s.sessionsStillKnown(ctx, sessions)
	if err != nil {
		return nil, err
	}
	for _, session := range sessions {
		if !roster.Seen[session] && known[session] {
			hidden.add(sourceSession, session)
		}
	}
	return hidden, nil
}

func hiddenRows(ctx context.Context, q core.Queryer, reader model.Actor, viewer model.Viewer, wanted goingSources) (goingSources, error) {
	hidden := make(goingSources)
	asked := make(map[string][]string)
	for source := range wanted {
		switch source.kind {
		case sourceProject, sourceIssue, sourcePlace, sourceDocument, sourceComment, sourceAsk, sourceMessage, sourcePerson:
			asked[source.kind] = append(asked[source.kind], source.id)
		case sourceSession:
		case sourceOpen:
			if viewer.Restricted {
				hidden[source] = true
			}
		case sourceOwn:
			if viewer.Person == "" || viewer.Person != source.id {
				hidden[source] = true
			}
		default:
			hidden[source] = true
		}
	}
	rows, err := q.Query(ctx, hiddenSourcesSQL, access.VisibilityArgument(viewer), refs.VisibilityArg(reader), access.SeesEveryRow(viewer),
		asked[sourceProject], asked[sourceDocument], asked[sourceComment], asked[sourceAsk], asked[sourceMessage], asked[sourceIssue], asked[sourcePerson],
		asked[sourcePlace])
	if err != nil {
		return nil, fmt.Errorf("read which sources a reader may not see: %w", err)
	}
	var lost goingSource
	if _, err := pgx.ForEachRow(rows, []any{&lost.kind, &lost.id}, func() error {
		hidden[lost] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read which sources a reader may not see: %w", err)
	}
	return hidden, nil
}

func (s *Server) sessionsStillKnown(ctx context.Context, sessions []string) (map[string]bool, error) {
	known := make(map[string]bool, len(sessions))
	rows, err := s.Deps.Store.Pool.Query(ctx, `select distinct pairs.session_id from (`+access.SessionProjectsSQL("$1::text[]")+`) pairs`, sessions)
	if err != nil {
		return nil, fmt.Errorf("read which sessions Dispatch still holds: %w", err)
	}
	var session string
	if _, err := pgx.ForEachRow(rows, []any{&session}, func() error {
		known[session] = true
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read which sessions Dispatch still holds: %w", err)
	}
	return known, nil
}

var hiddenSourcesSQL = `
	select 'project', p.key from projects p where p.key = any($4::text[]) and not ($3 or ` + access.ProjectClause("p.key", "$1") + `)
	union all
	select 'artifact', wanted.id from unnest($5::text[]) wanted(id) where not exists (
		select from artifacts a where a.id = ` + store.CastableUUID("wanted.id") + `
			and ($3 or ` + access.DocumentClause("a", "$1") + `) and ` + refs.VisibleKind("artifact", "a.ref_key", "$2") + `
			and not exists (select from artifact_deletions d where d.artifact_id = a.id and d.deleted_at is not null))
	union all
	select 'comment', wanted.id from unnest($6::text[]) wanted(id) where not exists (
		select from comments c where c.id = ` + store.CastableUUID("wanted.id") + ` and c.deleted_at is null
			and ($3 or ` + access.ItemClause("c", "$1") + `) and ` + refs.VisibleKind("comment", "c.id::text", "$2") + `)
	union all
	select 'ask', wanted.id from unnest($7::text[]) wanted(id) where not exists (
		select from asks k where k.id = ` + store.CastableUUID("wanted.id") + `
			and ($3 or ` + access.ItemClause("k", "$1") + `) and ` + refs.VisibleKind("ask", "k.id::text", "$2") + `)
	union all
	select 'message', wanted.id from unnest($8::text[]) wanted(id) where not exists (
		select from messages m where m.id = ` + store.CastableUUID("wanted.id") + ` and m.deleted_at is null
			and ($3 or ` + access.MessageClause("m", "$1") + `) and ` + refs.VisibleKind("message", "m.id::text", "$2") + `)
	union all
	select 'issue', wanted.key from unnest($9::text[]) wanted(key) where not exists (
		select from issues i where i.key = wanted.key and ($3 or ` + access.ProjectClause("i.project_key", "$1") + `))
	union all
	select 'person', wanted.id from unnest($10::text[]) wanted(id) where not ($3 or ` + access.PersonClause("wanted.id", "$1") + `)
	union all
	select 'place_issue', wanted.key from unnest($11::text[]) wanted(key) where (not $3 and ` + access.IssueKeyHiddenClause("wanted.key", "$1") + `)
		or (not exists (select from issues i where i.key = wanted.key) and exists (select from projects p
			where p.key = substring(wanted.key from '^(.*)-[^-]*$') and substring(wanted.key from '-([0-9]+)$')::numeric < p.next_number))`
var (
	projectKeyInText       = regexp.MustCompile(keyshape.ProjectKeyShape)
	goingEveryProjectReads = []string{"/api/v2/agents", "/api/v2/priorities"}
)

func notedSources(request agentwire.CallRequest, asked string, answer agentwire.CallAnswer, refusal *apirefusal.AgentRefusal) goingrun.Sources {
	noted := sourcesShownIn(answer.Body)
	noted.Named = append(noted.Named, projectsNamedIn([]byte(asked))...)
	if refusal != nil {
		noted.Named = append(noted.Named, projectsNamedIn([]byte(refusal.Message))...)
	}
	read, _, _ := strings.Cut(asked, "?")
	change := request.Kind == agentwire.KindPlan || request.Row != nil
	noted.Every = noted.Every || !change && slices.Contains(goingEveryProjectReads, read) ||
		change && (refusal != nil || answer.Status >= http.StatusBadRequest)
	return noted
}

func sourcesShownIn(body []byte) goingrun.Sources {
	agents, err := contracts.FindDispatchAgents(body)
	return goingrun.Sources{Named: projectsNamedIn(body), Every: err != nil || len(agents.Placed()) != 0}
}

func projectsNamedIn(texts ...[]byte) []string {
	named := make(map[string]struct{})
	for _, text := range texts {
		for start := 0; start < len(text); {
			if !projectKeyByte(text[start]) {
				start++
				continue
			}
			end := start + 1
			for end < len(text) && projectKeyByte(text[end]) {
				end++
			}
			if end-start > 1 {
				for _, key := range projectKeyInText.FindAll(text[start:end], -1) {
					if _, seen := named[string(key)]; !seen {
						named[string(key)] = struct{}{}
					}
				}
			}
			start = end
		}
	}
	return slices.Collect(maps.Keys(named))
}

func projectKeyByte(b byte) bool {
	return 'A' <= b && b <= 'Z' || '0' <= b && b <= '9'
}

func (g goingSources) projects() []string {
	var keys []string
	for source := range g {
		switch source.kind {
		case sourceProject:
			keys = append(keys, source.id)
		case sourceIssue, sourcePlace:
			if at := strings.LastIndex(source.id, "-"); at > 0 {
				keys = append(keys, source.id[:at])
			}
		}
	}
	return keys
}
