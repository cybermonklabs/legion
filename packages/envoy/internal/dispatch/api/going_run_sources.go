package api

import (
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"maps"
	"net/url"
	"slices"
	"strings"
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/going/agentwire"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/goingrun"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

const (
	goingEarlierTurns = 8
	goingWordsHidden  = "You can no longer see something this answer was made from."

	sourceProject  = "project"
	sourceDocument = "artifact"
	sourceComment  = "comment"
	sourceAsk      = "ask"
	sourceMessage  = "message"
	sourceSession  = "session"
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

type goingReadRows struct {
	kind, id, replies       string
	nothing, events, unheld bool
}

var goingReadSources = map[string]goingReadRows{
	"/api/v1/whoami":                           {nothing: true},
	"/api/v2/me":                               {nothing: true},
	"/api/v1/limits":                           {nothing: true},
	"/api/v1/people":                           {nothing: true},
	"/api/v1/agents":                           {kind: sourceSession, id: "session_id", unheld: true},
	"/api/v2/projects":                         {nothing: true},
	"/api/v2/projects/{key}/labels":            {},
	"/api/v2/projects/{key}/architecture":      {},
	"/api/v2/projects/{key}/issues":            {},
	"/api/v2/projects/{key}/artifacts":         {kind: sourceDocument, id: "id"},
	"/api/v2/priorities":                       {unheld: true},
	"/api/v2/issues":                           {},
	"/api/v2/issues/{key}":                     {},
	"/api/v2/issues/{key}/artifacts":           {kind: sourceDocument, id: "id"},
	"/api/v2/issues/{key}/asks":                {kind: sourceAsk, id: "id", replies: sourceComment},
	"/api/v2/issues/{key}/comments":            {kind: sourceComment, id: "id"},
	"/api/v2/issues/{key}/events":              {events: true},
	"/api/v2/issues/{key}/handoffs":            {},
	"/api/v2/issues/{key}/messages":            {kind: sourceMessage, id: "id"},
	"/api/v2/asks":                             {kind: sourceAsk, id: "id", replies: sourceComment, unheld: true},
	"/api/v2/artifacts/{id}":                   {kind: sourceDocument, id: "id"},
	"/api/v2/artifacts/{id}/versions/{number}": {kind: sourceDocument, id: "artifact_id"},
	"/api/v2/search-results":                   {id: "id"},
	"/api/v2/references":                       {unheld: true},
}

var goingFreeText = map[string]bool{"title": true, "name": true, "body": true, "question": true, "snippet": true,
	"markdown": true, "text": true, "label": true, "labels": true}

func (g goingSources) add(kind, id string) {
	if id != "" {
		g[goingSource{kind, id}] = true
	}
}

func (g goingSources) readFrom(pattern, path string, body []byte) (everyProject bool, dropped goingSources) {
	rows, listed := goingReadSources[pattern]
	asked, err := url.Parse(path)
	if !listed || err != nil {
		g.add(sourceUnknown, pattern)
		return false, nil
	}
	if rows.nothing {
		return false, nil
	}
	named := strings.Split(asked.Path, "/")
	addressed := false
	for at, segment := range strings.Split(pattern, "/") {
		switch segment {
		case "{key}":
			project, _, _ := strings.Cut(named[at], "-")
			g.add(sourceProject, project)
			addressed = true
		case "{id}":
			g.add(rows.kind, named[at])
			addressed = true
		}
	}
	var answer any
	if json.Unmarshal(body, &answer) != nil {
		if !addressed {
			g.add(sourceUnknown, pattern)
		}
		return false, nil
	}
	g.addNamed(answer)
	items := []any{answer}
	page, _ := answer.(map[string]any)
	if list, isList := answer.([]any); isList {
		items = list
	} else if page["items"] != nil {
		items, _ = page["items"].([]any)
	}
	if rows.events {
		dropped = g.addEvents(items)
	} else {
		g.addRows(rows, items)
	}
	total, _ := page["total"].(float64)
	if addressed || int(total) <= len(items) {
		return false, dropped
	}
	projects := asked.Query()["project"]
	for _, each := range projects {
		for project := range strings.SplitSeq(each, ",") {
			g.add(sourceProject, project)
		}
	}
	return len(projects) == 0, dropped
}

func (g goingSources) addRows(rows goingReadRows, items []any) {
	for _, item := range items {
		row, _ := item.(map[string]any)
		kind := rows.kind
		if kind == "" {
			kind, _ = row["kind"].(string)
		}
		id, _ := row[rows.id].(string)
		if !rowDeleted(row) {
			switch kind {
			case "document":
				g.add(sourceDocument, id)
			case sourceProject, sourceDocument, sourceComment, sourceAsk, sourceMessage, sourceSession:
				g.add(kind, id)
			}
		}
		if replies, _ := row["replies"].([]any); len(replies) != 0 {
			g.addRows(goingReadRows{kind: cmp.Or(rows.replies, kind), id: rows.id}, replies)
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

func (g goingSources) addEvents(items []any) goingSources {
	written, deleted := make(goingSources), make(goingSources)
	for _, item := range items {
		event, _ := item.(map[string]any)
		payload, _ := event["payload"].(map[string]any)
		name, _ := event["type"].(string)
		id, _ := payload["id"].(string)
		switch kind, what, _ := strings.Cut(name, "."); {
		case kind != sourceComment && kind != sourceMessage:
		case what == "deleted":
			deleted.add(kind, id)
		default:
			written.add(kind, id)
		}
	}
	for source := range written {
		if !deleted[source] {
			g[source] = true
		}
	}
	return deleted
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
			case goingFreeText[field]:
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
	goingBlockKinds     = map[string]bool{refs.BlockNodeKind: true, "ask_block": true, "comment_block": true, "message_block": true, "lens_block": true}
)

func (g goingSources) addNode(node map[string]any) {
	kind, _ := node["kind"].(string)
	id, _ := node["id"].(string)
	if id == "" {
		id, _ = node["address"].(string)
	}
	holder, _, _ := strings.Cut(id, "/")
	switch {
	case id == "":
		g.add(sourceUnknown, cmp.Or(kind, "node"))
	case kind == sourceDocument || kind == "document":
		g.add(sourceDocument, id)
	case kind == sourceComment || kind == sourceAsk || kind == sourceMessage || kind == sourceSession || kind == sourceProject:
		g.add(kind, id)
	case kind == "issue" && text.IsIssueKey(id):
		g.addNamed(id)
	case goingBlockKinds[kind] && node["parent"] != nil:
	case goingBlockKinds[kind] && text.IsIssueKey(holder):
		g.addNamed(holder)
	default:
		g.add(sourceUnknown, cmp.Or(kind, "node"))
	}
}

type goingMadeFrom struct {
	MadeFrom goingSources `json:"made_from"`
	Dropped  goingSources `json:"dropped,omitempty"`
}

type goingSourceList struct {
	mu                      sync.Mutex
	saved, unsaved          goingSources
	dropped, unsavedDropped goingSources
}

func (l *goingSourceList) record(read, dropped goingSources) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unsaved == nil {
		l.unsaved = make(goingSources)
	}
	if l.dropped == nil {
		l.dropped, l.unsavedDropped = make(goingSources), make(goingSources)
	}
	for source := range dropped {
		if !l.dropped[source] {
			l.dropped[source], l.unsavedDropped[source] = true, true
		}
	}
	maps.Copy(l.unsaved, read)
	maps.DeleteFunc(l.unsaved, func(source goingSource, _ bool) bool { return l.saved[source] || l.dropped[source] })
}

func (l *goingSourceList) wantsSaving() bool {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.saved == nil || len(l.unsaved) != 0 || len(l.unsavedDropped) != 0
}

func (l *goingSourceList) all() goingSources {
	l.mu.Lock()
	defer l.mu.Unlock()
	all := make(goingSources, len(l.saved)+len(l.unsaved))
	maps.Copy(all, l.saved)
	maps.Copy(all, l.unsaved)
	maps.DeleteFunc(all, func(source goingSource, _ bool) bool { return l.dropped[source] })
	return all
}

func (l *goingSourceList) take() (json.RawMessage, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.unsaved == nil {
		l.unsaved = make(goingSources)
	}
	body, err := json.Marshal(goingMadeFrom{MadeFrom: l.unsaved, Dropped: l.unsavedDropped})
	if l.saved == nil {
		l.saved = make(goingSources)
	}
	maps.Copy(l.saved, l.unsaved)
	l.unsaved, l.unsavedDropped = nil, make(goingSources)
	return body, err
}

func (w *changeWork) recordRead(ctx context.Context, reader model.Actor, path string, answer agentwire.CallAnswer) error {
	if answer.Status/100 != 2 {
		return nil
	}
	read, pattern := make(goingSources), w.a.readPattern(ctx, path)
	everyProject, dropped := read.readFrom(pattern, path, answer.Body)
	if everyProject {
		viewer, err := w.a.s.viewerOf(ctx, reader)
		if err != nil {
			return err
		}
		for _, project := range viewer.Sees {
			read.add(sourceProject, project)
		}
	}
	if goingReadSources[pattern].kind == sourceSession {
		projects, err := w.a.s.projectsOfSessions(ctx, read)
		if err != nil {
			return err
		}
		maps.Copy(read, projects)
	}
	if goingReadSources[pattern].unheld {
		hidden, err := w.a.s.hiddenSources(ctx, reader, read)
		if err != nil {
			return err
		}
		maps.DeleteFunc(read, func(source goingSource, _ bool) bool { return source.kind == sourceProject && hidden[source] })
	}
	w.sources.record(read, dropped)
	return nil
}

func (s *server) projectsOfSessions(ctx context.Context, read goingSources) (goingSources, error) {
	var sessions []string
	for source := range read {
		if source.kind == sourceSession {
			sessions = append(sessions, source.id)
		}
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `select project_key from session_projects where session_id = any($1::text[])
		union select project_key from session_reached_projects where session_id = any($1::text[])
		union select listed.key from route_roster_session_projects listener
			cross join jsonb_each(listener.projects) named cross join jsonb_array_elements_text(named.value) listed(key)
			where listener.id = true and named.key = any($1::text[])`, sessions)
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

func (w *changeWork) saveSources(ctx context.Context) error {
	if !w.sources.wantsSaving() {
		return nil
	}
	return w.modelStep(ctx, "Noted what was read")
}

func (w *changeWork) modelStep(ctx context.Context, note string, frames ...agentwire.Frame) error {
	body, err := w.sources.take()
	if err != nil {
		return err
	}
	w.step++
	if _, refusal := w.a.step(ctx, agentwire.StepRequest{Run: w.run.ID, LeaseToken: w.run.LeaseToken, Step: w.step,
		Kind: agentwire.StepModel, Body: body, Note: note, Frames: frames}); refusal != nil {
		return refusal
	}
	return nil
}

type goingTurn struct {
	goingrun.EarlierTurn
	Withheld bool
}

func (w *changeWork) earlierTurns(ctx context.Context, login string) ([]goingTurn, error) {
	found, err := goingrun.EarlierTurns(ctx, w.a.s.deps.Store.Pool, w.run.ID, login, goingEarlierTurns)
	if err != nil || len(found) == 0 {
		return nil, err
	}
	caller, refusal := w.a.authorizeCall(ctx, w.request(agentwire.KindRoute))
	if refusal != nil {
		return nil, refusal
	}
	runs := make([]string, len(found))
	for i, turn := range found {
		runs[i] = turn.ID
	}
	sights, err := w.a.s.goingRunSights(ctx, goingVisibilityActor(caller.actor), runs)
	if err != nil {
		return nil, err
	}
	turns := make([]goingTurn, len(found))
	for i, turn := range found {
		sight := sights[turn.ID]
		switch {
		case turn.Reply == "":
		case sight.listed && !sight.hidden:
			w.sources.record(sight.madeFrom, nil)
		default:
			turn.Reply = ""
			turns[i].Withheld = true
		}
		turns[i].EarlierTurn = turn
	}
	return turns, nil
}

type goingRunSight struct {
	madeFrom, dropped goingSources
	listed, hidden    bool
}

func (s *server) hidesRunWords(ctx context.Context, reader model.Actor, run string) (bool, error) {
	sights, err := s.goingRunSights(ctx, reader, []string{run})
	return sights[run].hidden, err
}

func (s *server) goingRunSights(ctx context.Context, reader model.Actor, runs []string) (map[string]goingRunSight, error) {
	sights, err := s.listedRunSights(ctx, reader, runs)
	if err != nil {
		return nil, err
	}
	unlisted := slices.DeleteFunc(slices.Clone(runs), func(run string) bool { return sights[run].listed })
	if len(unlisted) == 0 {
		return sights, nil
	}
	named, err := s.runsNamingHidden(ctx, reader, unlisted)
	if err != nil {
		return nil, err
	}
	for _, run := range unlisted {
		sights[run] = goingRunSight{madeFrom: make(goingSources), hidden: named[run]}
	}
	return sights, nil
}

func (s *server) listedRunSights(ctx context.Context, reader model.Actor, runs []string) (map[string]goingRunSight, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `select run_id::text, body from going_run_steps
		where run_id = any($1::uuid[]) and kind = $2 and (body ? 'made_from' or body ? 'dropped')`, runs, agentwire.StepModel)
	if err != nil {
		return nil, fmt.Errorf("read what the runs were made from: %w", err)
	}
	sights, wanted := make(map[string]goingRunSight), make(goingSources)
	var run string
	var body goingMadeFrom
	if _, err := pgx.ForEachRow(rows, []any{&run, &body}, func() error {
		sight := sights[run]
		if !sight.listed {
			sight = goingRunSight{madeFrom: make(goingSources), dropped: make(goingSources), listed: true}
		}
		maps.Copy(sight.madeFrom, body.MadeFrom)
		maps.Copy(sight.dropped, body.Dropped)
		sights[run] = sight
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read what the runs were made from: %w", err)
	}
	for run, sight := range sights {
		maps.DeleteFunc(sight.madeFrom, func(source goingSource, _ bool) bool { return sight.dropped[source] })
		maps.Copy(wanted, sight.madeFrom)
		sights[run] = sight
	}
	hidden, err := s.hiddenSources(ctx, reader, wanted)
	if err != nil {
		return nil, err
	}
	for run, sight := range sights {
		for source := range sight.madeFrom {
			sight.hidden = sight.hidden || hidden[source]
		}
		sights[run] = sight
	}
	return sights, nil
}

func (s *server) runsNamingHidden(ctx context.Context, reader model.Actor, runs []string) (map[string]bool, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, `select r.id::text, coalesce(r.words, ''), e.data
		from going_runs r join going_run_events e on e.run_id = r.id where r.id = any($1::uuid[])`, runs)
	if err != nil {
		return nil, fmt.Errorf("read the words of the runs that recorded no source: %w", err)
	}
	typed, said := map[string]string{}, map[string][]string{}
	var run, words string
	var data []byte
	if _, err := pgx.ForEachRow(rows, []any{&run, &words, &data}, func() error {
		frame, err := goingFrameWords(data)
		typed[run], said[run] = words, append(said[run], frame)
		return err
	}); err != nil {
		return nil, fmt.Errorf("read the words of the runs that recorded no source: %w", err)
	}
	if len(said) == 0 {
		return nil, nil
	}
	viewer, err := s.viewerOf(ctx, reader)
	if err != nil {
		return nil, err
	}
	names := &planBackend{server: s, q: s.deps.Store.Pool, viewer: viewer, visibility: access.VisibilityArgument(viewer)}
	hidden := make(map[string]bool)
	for run, frames := range said {
		hides, err := names.namesHidden(ctx, typed[run], frames)
		if err != nil {
			return nil, err
		}
		hidden[run] = slices.Contains(hides, true)
	}
	return hidden, nil
}

func (s *server) hiddenSources(ctx context.Context, reader model.Actor, wanted goingSources) (goingSources, error) {
	hidden := make(goingSources)
	asked := make(map[string][]string)
	for source := range wanted {
		asked[source.kind] = append(asked[source.kind], source.id)
		if source.kind == sourceUnknown {
			hidden[source] = true
		}
	}
	if len(wanted) == 0 {
		return hidden, nil
	}
	viewer, err := s.viewerOf(ctx, reader)
	if err != nil {
		return nil, err
	}
	ctx = withHeldViewer(ctx, viewer)
	rows, err := s.deps.Store.Pool.Query(ctx, hiddenSourcesSQL, access.VisibilityArgument(viewer), refs.VisibilityArg(reader),
		access.SeesEveryRow(viewer), asked[sourceProject], asked[sourceDocument], asked[sourceComment], asked[sourceAsk], asked[sourceMessage])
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
	if sessions := asked[sourceSession]; len(sessions) != 0 {
		roster, err := s.agentRosterVisibility(ctx, sessions, false)
		if err != nil {
			return nil, err
		}
		known, err := s.sessionsStillKnown(ctx, sessions)
		if err != nil {
			return nil, err
		}
		for _, session := range sessions {
			if !roster.seen[session] && known[session] {
				hidden.add(sourceSession, session)
			}
		}
	}
	return hidden, nil
}

func (s *server) sessionsStillKnown(ctx context.Context, sessions []string) (map[string]bool, error) {
	known := make(map[string]bool, len(sessions))
	rows, err := s.deps.Store.Pool.Query(ctx, `select wanted.id from unnest($1::text[]) wanted(id)
		where exists (select from session_projects pair where pair.session_id = wanted.id)
			or exists (select from route_roster_session_projects listener
				where listener.id = true and listener.projects ? wanted.id)`, sessions)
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
			and ($3 or ` + access.MessageClause("m", "$1") + `) and ` + refs.VisibleKind("message", "m.id::text", "$2") + `)`
