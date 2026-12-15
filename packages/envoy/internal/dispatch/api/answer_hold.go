package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"mime"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

// The answer hold keeps every JSON answer of the table to what its caller sees of the sessions,
// persons and projects the answer names, whichever layer wrote the bytes and whatever field
// carries the name: a handler's WriteJSON, a body it encodes itself, a kept list answer, a keyed
// replay, a write's audience, a refusal. It reads the bytes, not the Go value, so no field needs a
// mark to be read.
//
// A JSON answer is read as an order-preserving tree, and every string in it, value or object key,
// is a candidate: a session id (text.IsSessionID), the id of a "session:<id>" route target, and,
// for a viewer that is not open - a restricted reader, and a caller whose viewer cannot be
// resolved - a canonical login; and the "project" of an actor-shaped object (one with a "kind"
// and an "id"). A candidate is hidden
// only where the store knows it and the viewer does not see it: a session a session_projects,
// session_owners or listener record names that access.SessionClause hides, a person a people row
// holds that access.PersonClause hides, a project the viewer does not see. So a uuid of another
// row is never taken for a session.
//
// A hidden name answers "" where it is a scalar, is left out of an array, and takes its member
// with it where it is an object's key (a map keyed by session id). A session actor whose id is
// hidden answers {"kind":"session","id":""} and loses its origin, the session's title; a person
// actor whose login is hidden answers {"kind":"user","id":""}; an act made through a hidden session
// keeps its person and its act, the act's "session" answering "" and its "session_proven" left
// out; an actor's hidden project is left out. The record that carries the name stays.
//
// Role routes ("role:<name>") and role names name no session or person, and are no candidate of
// the hold: the rows that hold them are judged by their own reads.

// sessionTargetPrefix is how a route or a mention target names one session ("session:<id>").
const sessionTargetPrefix = "session:"

// holdAnswers wraps one route of the table in the answer hold, just inside the sight gate
// (holdToSight), which has carried the viewer it reads, and outside the keyed layer, so a keyed
// replay and every refusal of the layers inside pass through it as the handler's answer does. A
// route the gate carries no viewer for (sightOwn, sightDeployment) has its caller's viewer
// resolved here (requestViewer). A caller that sees every row, and a server with no store, which
// holds no row to see, are handed the writer as it is: their answers are today's bytes. A caller
// whose viewer cannot be resolved is held as a viewer that sees nothing, and a resolve that fails
// answers the server's error.
func (s *server) holdAnswers(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if s.deps.Store == nil || s.deps.Store.Pool == nil {
			next(w, r)
			return
		}
		resolvedRequest, viewer, resolved, err := s.requestViewer(r)
		if err != nil {
			s.writeHandlerError(w, resolvedRequest, err)
			return
		}
		if resolved && viewerSeesEveryRow(viewer) {
			next(w, r)
			return
		}
		if !resolved {
			viewer = model.Viewer{}
		}
		hold := &answerHoldWriter{ResponseWriter: w, server: s, request: r, viewer: viewer, persons: !viewer.Open && !viewer.All}
		next(hold, r)
		hold.finish()
	}
}

// answerHoldWriter is the writer the answer hold hands the layers inside it. It decides at the
// answer's first WriteHeader or Write, by its Content-Type: an application/json body is held, its
// status and every byte kept until the handler returns, then held and written once (finish); every
// other body, a 204, a 304, the answer to a HEAD and a file's bytes, which a Content-Disposition
// names, pass through as they are written. A file is the bytes a person stored, whatever its type,
// and holding one would change what they stored.
type answerHoldWriter struct {
	http.ResponseWriter
	server  *server
	request *http.Request
	viewer  model.Viewer
	// persons is whether the hold reads logins: for a viewer that is not open, the one viewer
	// access.PersonClause hides a person from; every open viewer sees every person.
	persons bool

	decided, holding bool
	status           int
	body             bytes.Buffer
}

// Unwrap is the writer the hold wraps, for http.ResponseController.
func (w *answerHoldWriter) Unwrap() http.ResponseWriter {
	return w.ResponseWriter
}

// WriteHeader decides the answer at its first final status. An informational status (100
// Continue, 103 Early Hints) is no answer and passes straight through.
func (w *answerHoldWriter) WriteHeader(status int) {
	switch {
	case status >= 100 && status < 200:
		w.ResponseWriter.WriteHeader(status)
	case !w.decided:
		w.decide(status)
	case !w.holding:
		w.ResponseWriter.WriteHeader(status)
	}
}

// decide fixes whether the answer is held, by its status, its Content-Type, its
// Content-Disposition and the request's method, and writes the status of one that is not.
func (w *answerHoldWriter) decide(status int) {
	w.decided, w.status = true, status
	mediaType, _, _ := mime.ParseMediaType(w.Header().Get("Content-Type"))
	w.holding = mediaType == "application/json" && w.Header().Get("Content-Disposition") == "" &&
		status != http.StatusNoContent && status != http.StatusNotModified && w.request.Method != http.MethodHead
	if !w.holding {
		w.ResponseWriter.WriteHeader(status)
	}
}

func (w *answerHoldWriter) Write(p []byte) (int, error) {
	if !w.decided {
		w.decide(http.StatusOK)
	}
	if w.holding {
		return w.body.Write(p)
	}
	return w.ResponseWriter.Write(p)
}

// FlushError flushes an answer that passes through. A held answer is flushed by nothing until the
// handler returns, which is safe: a JSON answer of the table is one value its reader reads whole,
// and the streams that a reader takes in as they come - the command bar's run and every other
// text/event-stream - are no JSON answer and pass through, flushes and all.
func (w *answerHoldWriter) FlushError() error {
	if !w.decided {
		w.decide(http.StatusOK)
	}
	if w.holding {
		return nil
	}
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Flush is FlushError for a caller that asks for http.Flusher.
func (w *answerHoldWriter) Flush() {
	_ = w.FlushError()
}

// finish writes a held answer once its handler has returned: held to the caller's sight
// (holdAnswer), or, where the body is no JSON or what the caller sees could not be read, the
// server's error, and never the body unheld. The length the handler set is dropped, since a held
// body's can differ; where holding changed the body its ETag and its content coding are dropped too,
// since the bytes written are other bytes, which the ETag layer further out hashes and the
// compression layer further out compresses again.
func (w *answerHoldWriter) finish() {
	if !w.holding {
		return
	}
	header := w.Header()
	header.Del("Content-Length")
	held, changed, err := w.server.holdAnswer(w.request.Context(), w.viewer, w.persons, header.Get("Content-Encoding"), w.body.Bytes())
	if err != nil {
		header.Del("Content-Encoding")
		header.Del("ETag")
		w.server.writeHandlerError(w.ResponseWriter, w.request, err)
		return
	}
	if changed {
		header.Del("Content-Encoding")
		header.Del("ETag")
	}
	w.ResponseWriter.WriteHeader(w.status)
	_, _ = w.ResponseWriter.Write(held)
}

// holdAnswer is body, a JSON answer under the content coding encoding, held to what viewer sees,
// as the hold describes, and whether holding changed it: body itself where it did not, and
// otherwise the held values encoded compactly, each closed by the newline encoding/json writes, and
// uncoded. persons is whether logins are read. A kept list answer arrives gzip-coded
// (writeListAnswerBytes), and is read uncoded; any other coding, and a body that is no JSON, is an
// error.
func (s *server) holdAnswer(ctx context.Context, viewer model.Viewer, persons bool, encoding string, body []byte) ([]byte, bool, error) {
	plain := body
	switch encoding {
	case "", "identity":
	case compressedEncoding:
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, false, fmt.Errorf("read a compressed JSON answer to hold it: %w", err)
		}
		if plain, err = io.ReadAll(reader); err != nil {
			return nil, false, fmt.Errorf("read a compressed JSON answer to hold it: %w", err)
		}
	default:
		return nil, false, fmt.Errorf("hold a JSON answer under the content coding %q, which the answer hold does not read", encoding)
	}
	values, err := parseAnswerJSON(plain)
	if err != nil {
		return nil, false, fmt.Errorf("read a JSON answer to hold it: %w", err)
	}
	candidates := answerNames{sessions: map[string]bool{}, persons: map[string]bool{}, projects: map[string]bool{}}
	for index := range values {
		candidates.collect(&values[index], persons)
	}
	hidden, err := s.hiddenNamesOf(asof.WithoutCut(ctx), viewer, candidates)
	if err != nil {
		return nil, false, err
	}
	if len(hidden.sessions) == 0 && len(hidden.persons) == 0 && len(hidden.projects) == 0 {
		return body, false, nil
	}
	changed := false
	for index := range values {
		if hidden.mask(&values[index]) {
			changed = true
		}
	}
	if !changed {
		return body, false, nil
	}
	held := make([]byte, 0, len(plain))
	for index := range values {
		held = append(appendAnswerNode(held, &values[index]), '\n')
	}
	return held, true, nil
}

// answerNode is one JSON value as the hold reads it: an object ('{') its members in order, an
// array ('[') its items, a string ('"') or a number ('0') its text, true ('t'), false ('f') or null
// ('n').
type answerNode struct {
	kind    byte
	text    string
	members []answerField
	items   []answerNode
}

// answerField is one member of a JSON object.
type answerField struct {
	key   string
	value answerNode
}

// parseAnswerJSON is every top-level JSON value of body, in order: a JSON answer holds one, and a
// body that holds none, all white space, holds nothing to hold. Bytes that are no JSON are an
// error.
func parseAnswerJSON(body []byte) ([]answerNode, error) {
	decoder := json.NewDecoder(bytes.NewReader(body))
	decoder.UseNumber()
	var values []answerNode
	for decoder.More() {
		value, err := parseAnswerNode(decoder)
		if err != nil {
			return nil, err
		}
		values = append(values, value)
	}
	if _, err := decoder.Token(); !errors.Is(err, io.EOF) {
		return nil, fmt.Errorf("bytes past the answer's JSON values: %v", err)
	}
	return values, nil
}

// parseAnswerNode is the JSON value decoder reads next.
func parseAnswerNode(decoder *json.Decoder) (answerNode, error) {
	token, err := decoder.Token()
	if err != nil {
		return answerNode{}, err
	}
	switch token := token.(type) {
	case json.Delim:
		node := answerNode{kind: byte(token)}
		for decoder.More() {
			if token == '[' {
				item, err := parseAnswerNode(decoder)
				if err != nil {
					return answerNode{}, err
				}
				node.items = append(node.items, item)
				continue
			}
			key, err := decoder.Token()
			if err != nil {
				return answerNode{}, err
			}
			name, isKey := key.(string)
			if !isKey {
				return answerNode{}, fmt.Errorf("an object key that is %v", key)
			}
			value, err := parseAnswerNode(decoder)
			if err != nil {
				return answerNode{}, err
			}
			node.members = append(node.members, answerField{key: name, value: value})
		}
		if _, err := decoder.Token(); err != nil {
			return answerNode{}, err
		}
		return node, nil
	case string:
		return answerNode{kind: '"', text: token}, nil
	case json.Number:
		return answerNode{kind: '0', text: token.String()}, nil
	case bool:
		if token {
			return answerNode{kind: 't'}, nil
		}
		return answerNode{kind: 'f'}, nil
	case nil:
		return answerNode{kind: 'n'}, nil
	}
	return answerNode{}, fmt.Errorf("a JSON token %v", token)
}

// appendAnswerNode appends node encoded compactly, each string as encoding/json writes it
// (appendJSONString) and each number as its text.
func appendAnswerNode(out []byte, node *answerNode) []byte {
	switch node.kind {
	case '{':
		out = append(out, '{')
		for index := range node.members {
			if index > 0 {
				out = append(out, ',')
			}
			out = append(appendJSONString(out, node.members[index].key), ':')
			out = appendAnswerNode(out, &node.members[index].value)
		}
		return append(out, '}')
	case '[':
		out = append(out, '[')
		for index := range node.items {
			if index > 0 {
				out = append(out, ',')
			}
			out = appendAnswerNode(out, &node.items[index])
		}
		return append(out, ']')
	case '"':
		return appendJSONString(out, node.text)
	case '0':
		return append(out, node.text...)
	case 't':
		return append(out, "true"...)
	case 'f':
		return append(out, "false"...)
	}
	return append(out, "null"...)
}

// answerNames is a set of names an answer holds of each kind the hold reads: first every
// candidate (collect), then those the viewer does not see (hiddenNamesOf).
type answerNames struct {
	sessions, persons, projects map[string]bool
}

// collect puts into names every candidate node holds, as the hold describes; persons is whether
// logins are candidates.
func (names answerNames) collect(node *answerNode, persons bool) {
	switch node.kind {
	case '"':
		names.collectText(node.text, persons)
	case '[':
		for index := range node.items {
			names.collect(&node.items[index], persons)
		}
	case '{':
		for index := range node.members {
			names.collectText(node.members[index].key, persons)
			names.collect(&node.members[index].value, persons)
		}
		if project, named := actorProject(node); named {
			names.projects[project] = true
		}
	}
}

// collectText puts into names what the one string value can name.
func (names answerNames) collectText(value string, persons bool) {
	if id, routed := strings.CutPrefix(value, sessionTargetPrefix); routed && id != "" {
		names.sessions[id] = true
	}
	if text.IsSessionID(value) {
		names.sessions[value] = true
	}
	if persons && strings.Contains(value, "@") && model.CanonicalLogin(value) == value {
		names.persons[value] = true
	}
}

// actorProject is the project an actor-shaped object names, an object with a "kind" and an "id"
// member, and false for any other object or one that names no project.
func actorProject(node *answerNode) (string, bool) {
	if !isAnswerActor(node) {
		return "", false
	}
	project, named := memberText(node, "project")
	return project, named && project != ""
}

// isAnswerActor reports whether node is actor-shaped: an object with a "kind" and an "id" member.
func isAnswerActor(node *answerNode) bool {
	_, kind := memberText(node, "kind")
	_, id := memberText(node, "id")
	return kind && id
}

// memberText is the string the member key of the object node holds, and false where node holds
// no such member or it is no string.
func memberText(node *answerNode, key string) (string, bool) {
	for index := range node.members {
		if node.members[index].key == key {
			value := node.members[index].value
			return value.text, value.kind == '"'
		}
	}
	return "", false
}

// hiddenSessionsStatement reads, of the candidate session ids $1, those the store knows - a
// session_projects pair, a session_owners pair or a listener record names them - and the viewer $2
// does not see (access.SessionClause), in one statement. The listener's records are read once,
// from the stored roster's one row, and probed as a set.
var hiddenSessionsStatement = `
	with asked (id) as (select distinct unnest($1::text[])),
	listed (id) as (
		select record->>'session_id' from route_roster roster cross join lateral jsonb_array_elements(roster.sessions) record
	)
	select asked.id from asked
	where (exists (select 1 from session_projects acted where acted.session_id = asked.id)
	    or exists (select 1 from session_owners owned where owned.session_id = asked.id)
	    or asked.id in (select id from listed))
	  and not (` + access.SessionClause("asked.id", "$2") + `)`

// hiddenPersonsStatement reads, of the candidate logins $1, those a people row holds and the
// viewer $2 does not see (access.PersonClause), in one statement.
var hiddenPersonsStatement = `
	select asked.login from (select distinct unnest($1::text[])) as asked (login)
	where exists (select 1 from people where people.email = asked.login)
	  and not (` + access.PersonClause("asked.login", "$2") + `)`

// hiddenNamesOf is, of candidates, the names viewer does not see: the sessions and the persons
// each in one statement, and the projects by viewerSeesProject.
func (s *server) hiddenNamesOf(ctx context.Context, viewer model.Viewer, candidates answerNames) (answerNames, error) {
	hidden := answerNames{sessions: map[string]bool{}, persons: map[string]bool{}, projects: map[string]bool{}}
	argument := access.VisibilityArgument(viewer)
	for _, read := range []struct {
		what      string
		statement string
		asked     map[string]bool
		into      map[string]bool
	}{
		{"sessions", hiddenSessionsStatement, candidates.sessions, hidden.sessions},
		{"persons", hiddenPersonsStatement, candidates.persons, hidden.persons},
	} {
		if len(read.asked) == 0 {
			continue
		}
		rows, err := s.deps.Store.Pool.Query(ctx, read.statement, slices.Collect(maps.Keys(read.asked)), argument)
		if err != nil {
			return answerNames{}, fmt.Errorf("read which %s an answer names that its caller does not see: %w", read.what, err)
		}
		names, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return answerNames{}, fmt.Errorf("read which %s an answer names that its caller does not see: %w", read.what, err)
		}
		for _, name := range names {
			read.into[name] = true
		}
	}
	for project := range candidates.projects {
		if !viewerSeesProject(viewer, project) {
			hidden.projects[project] = true
		}
	}
	return hidden, nil
}

// hides reports whether the string value is a name hidden holds: a hidden session's id, its
// "session:<id>" target, or a hidden person's login.
func (hidden answerNames) hides(value string) bool {
	if hidden.sessions[value] || hidden.persons[value] {
		return true
	}
	id, routed := strings.CutPrefix(value, sessionTargetPrefix)
	return routed && hidden.sessions[id]
}

// mask answers node with every name hidden holds hidden, as the hold describes, and whether it
// changed anything.
func (hidden answerNames) mask(node *answerNode) bool {
	switch node.kind {
	case '"':
		if hidden.hides(node.text) {
			node.text = ""
			return true
		}
	case '[':
		changed := false
		kept := node.items[:0]
		for _, item := range node.items {
			if item.kind == '"' && hidden.hides(item.text) {
				changed = true
				continue
			}
			if hidden.mask(&item) {
				changed = true
			}
			kept = append(kept, item)
		}
		node.items = kept
		return changed
	case '{':
		actor := isAnswerActor(node)
		kind, _ := memberText(node, "kind")
		id, _ := memberText(node, "id")
		project, _ := memberText(node, "project")
		hiddenSession := actor && kind == "session" && hidden.hides(id)
		hiddenProject := actor && hidden.projects[project]
		changed, sessionHidden := false, false
		kept := node.members[:0]
		for _, member := range node.members {
			switch {
			case hidden.sessions[member.key] || hidden.persons[member.key],
				hiddenSession && member.key == "origin",
				hiddenProject && member.key == "project":
				changed = true
				continue
			case member.key == "session" && member.value.kind == '"' && hidden.hides(member.value.text):
				sessionHidden = true
			}
			if hidden.mask(&member.value) {
				changed = true
			}
			kept = append(kept, member)
		}
		if sessionHidden {
			kept = slices.DeleteFunc(kept, func(member answerField) bool { return member.key == "session_proven" })
		}
		node.members = kept
		return changed
	}
	return false
}
