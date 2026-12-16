package api

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// The answer hold keeps every JSON answer of the table to what its caller sees of the sessions,
// persons and projects the answer names, whichever layer wrote the bytes and whatever field
// carries the name: a handler's WriteJSON, a body it encodes itself, a kept list answer, a keyed
// replay, a write's audience, a refusal. It reads the bytes, not the Go value, so no field needs a
// mark to be read.
//
// A caller the sight gate has already resolved and who sees every row (viewerSeesEveryRow) is
// handed the writer the hold wraps (holdAnswers): no answer names anything hidden from it, so its
// bytes go out as the handler writes them, flushes and all, with nothing buffered, scanned or
// read. Every other answer is held. Almost no answer names anything a caller could be refused,
// and such an answer is never decoded and costs its caller no read: one pass over its bytes says
// so before anything of the caller is read (scanAnswerCandidates, answer_scan.go), and the bytes
// go out as they came in. A session is a candidate only where the store knows it - a
// session_projects pair, a session_owners pair, a session_reached_projects pair or a record of the
// stored roster names it - which one set per process holds (AnswerNames), so an answer's uuids,
// keys and enums name none. Only an answer that names a candidate reads its caller's viewer
// (answerHoldWriter.heldBody). A caller that sees every row is then answered the bytes as they
// came in; for any other the answer is decoded into an order-preserving tree, each name decided
// (once per sight, and kept until a write of that name notifies), and the tree masked and written
// out again.
//
// The candidates of an answer are: a session id, whether it stands alone, as the id of a
// "session:<id>" route target or as one segment of a composite a reader follows (a link
// "/agents/<id>/live", a ref_key "agent/<id>/<slug>", a page id "session/<id>"); a canonical
// login, which is decided for a viewer that is not open alone - a restricted reader, and a caller
// whose viewer cannot be resolved; and a project a "project" member names, which is decided where
// the viewer does not see it. A candidate is hidden only where the viewer does not see it: a
// session access.SessionClause hides, a person a people row holds that access.PersonClause
// hides, a project the viewer does not see. So a uuid of another row is never taken for a session.
//
// A hidden name answers "" where it is a scalar, and so does a string that holds a hidden session
// as one of its segments; it is left out of an array, and takes its member with it where it is an
// object's key (a map keyed by session id, or by its "session:<id>"). A session actor whose id is
// hidden answers {"kind":"session","id":""} and nothing else: its origin, its title, its state and
// every other member beside the id go, since each describes the session the id names and a blanked
// id holds none of them back. A person actor whose login is hidden answers {"kind":"user","id":""};
// an act made through a hidden session keeps its person and its act, the act's "session" answering
// "" and its "session_proven" left out; an actor's hidden project is left out. The record that
// carries the name stays.
//
// Role routes ("role:<name>") and role names name no session or person, and are no candidate of
// the hold: the rows that hold them are judged by their own reads.

// holdAnswers wraps one route of the table in the answer hold, just inside the sight gate
// (holdToSight), which may have carried the viewer the hold reads, and outside the keyed layer, so
// a keyed replay and every refusal of the layers inside pass through it as the handler's answer
// does. A server with no store, which holds no row to see, is handed the writer as it is, and so is
// a caller whose resolved viewer the gate carried and who sees every row: its answer is written as
// the handler writes it, and nothing of the answer is buffered, scanned or read. A promise of the
// viewer (viewerCell), which the gate of a row viewerOnFirstRead names carries, is not resolved
// for this test: that answer is held, and the promise read only where the scan finds a name.
//
// For every other request, whose answer it is is read only once the handler has returned and the
// scan of its JSON body has found a name the hold could hide (answerHoldWriter.heldBody), so a
// 204, a 304, a HEAD, a file and every JSON answer that names no such name resolve no viewer and
// read no row: a route the gate carries no viewer for (sightOwn, sightDeployment) would otherwise
// resolve one for every answer.
//
// Those two classes are held like every other, since each answers a name the hold decides: GET
// /api/v1|v2/settings/new-issue answers the session id the deployment routes a new issue to
// (newIssueSettings), and GET /api/v1|v2/machine-logins and GET /api/v1|v2/credential-grants
// answer the login of the person who approved a service's login and of the person an enrollment
// acts for (cipher/wire's LauncherCredentialResp.ApprovedBy, ApproverGrantResp.Approver and
// RecordEnrollmentResp.Operator), which a restricted member may not see. A full viewer there pays
// the scan - the gate carried no viewer to read instead - and is answered its own bytes, the hold
// failing none of them (heldBody).
func (s *server) holdAnswers(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		viewer, carried := r.Context().Value(viewerKey{}).(model.Viewer)
		if s.deps.Store == nil || s.deps.Store.Pool == nil || carried && viewerSeesEveryRow(viewer) {
			next(w, r)
			return
		}
		hold := &answerHoldWriter{ResponseWriter: w, server: s, request: r}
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

// decide fixes whether the answer is buffered, by its status, its Content-Type, its
// Content-Disposition and the request's method: a JSON body is read before it is written, every
// other answer passes straight through. Nothing of the caller is read here - its viewer is read
// at finish, and only for an answer whose bytes name something the hold could hide - so an answer
// naming nothing, which is almost every answer, costs its caller no read of what it sees.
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
// (heldBody), or, where the body is no JSON or what the caller sees could not be read, the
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
	held, changed, err := w.heldBody(header.Get("Content-Encoding"))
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

// heldBody is the answer's bytes held to what its caller sees, and whether holding changed them.
// The caller's viewer is read here, after the bytes are scanned for a name the hold could hide
// (answerCandidates): an answer that names none is its own bytes, whoever reads it, and no row of
// what its caller sees is read for it. A caller that sees every row is answered its own bytes; a
// caller with no viewer is held as one that sees nothing; and a resolve that fails refuses the
// answer, which has not been written yet.
//
// A scan that fails - a body that is no JSON, a content coding the hold does not read, a load of
// the known set that fails - refuses the answer too, but only once the viewer says the answer
// could hold something back: for a caller that sees every row the hold would have written these
// bytes unread (holdAnswers, where the gate carried that viewer), so the failure to read them
// changes nothing it would have answered, and it is answered the handler's bytes. Nothing the
// hold cannot read ever reaches a caller it could hide a name from.
func (w *answerHoldWriter) heldBody(encoding string) ([]byte, bool, error) {
	body := w.body.Bytes()
	plain, candidates, scanErr := w.server.answerCandidates(w.request.Context(), encoding, body)
	if scanErr == nil && candidates == nil {
		return body, false, nil
	}
	request, viewer, held, err := w.server.requestViewer(w.request)
	w.request = request
	switch {
	case held && viewerSeesEveryRow(viewer):
		return body, false, nil
	case scanErr != nil:
		return nil, false, scanErr
	case err != nil:
		return nil, false, err
	case !held:
		viewer = model.Viewer{}
	}
	// Logins are read for a viewer that is not open alone, the one viewer access.PersonClause
	// hides a person from; every open viewer sees every person.
	return w.server.heldAnswerBytes(w.request.Context(), viewer, !viewer.Open && !viewer.All, plain, body, *candidates)
}

// answerCandidates is the plain bytes of body, a JSON answer under the content coding encoding,
// and every name in it the hold could hide, read before anything of its caller is
// (scanAnswerCandidates): nil candidates for an answer that names none, which is written as it
// stands, whoever reads it. A kept list answer arrives gzip-coded (writeListAnswerBytes), and is
// read uncoded; any other coding, and a body that is meant to be a JSON value and is not, is an
// error. A body of no bytes, or of white space alone, holds no value and so names nothing: a
// route that answers its status with an empty body under this content type (the snooze write) is
// written as it stands.
func (s *server) answerCandidates(ctx context.Context, encoding string, body []byte) ([]byte, *answerNames, error) {
	plain := body
	switch encoding {
	case "", "identity":
	case compressedEncoding:
		reader, err := gzip.NewReader(bytes.NewReader(body))
		if err != nil {
			return nil, nil, fmt.Errorf("read a compressed JSON answer to hold it: %w", err)
		}
		if plain, err = io.ReadAll(reader); err != nil {
			return nil, nil, fmt.Errorf("read a compressed JSON answer to hold it: %w", err)
		}
	default:
		return nil, nil, fmt.Errorf("hold a JSON answer under the content coding %q, which the answer hold does not read", encoding)
	}
	if len(bytes.TrimSpace(plain)) == 0 {
		return plain, nil, nil
	}
	known, _, err := s.deps.AnswerNames.knownSessions(asof.WithoutCut(ctx), s.deps.Store.Pool)
	if err != nil {
		return nil, nil, err
	}
	candidates, err := scanAnswerCandidates(plain, known)
	if err != nil {
		return nil, nil, fmt.Errorf("read a JSON answer to hold it: %w", err)
	}
	if len(candidates.sessions) == 0 && len(candidates.persons) == 0 && len(candidates.projects) == 0 {
		return plain, nil, nil
	}
	return plain, &candidates, nil
}

// holdAnswer is body, a JSON answer under the content coding encoding, held to what viewer sees:
// the scan and the hold the answer hold runs (answerHoldWriter.heldBody), for a caller that holds
// its viewer already and writes its frames itself, such as a live feed. persons is whether logins
// are read.
func (s *server) holdAnswer(ctx context.Context, viewer model.Viewer, persons bool, encoding string, body []byte) ([]byte, bool, error) {
	plain, candidates, err := s.answerCandidates(ctx, encoding, body)
	if err != nil {
		return nil, false, err
	}
	if candidates == nil {
		return body, false, nil
	}
	return s.heldAnswerBytes(ctx, viewer, persons, plain, body, *candidates)
}

// heldAnswerBytes is body held to what viewer sees, and whether holding changed it: body itself
// where it did not, and otherwise the held values encoded compactly, each closed by the newline
// encoding/json writes, and uncoded. persons is whether logins are read; plain is body under no
// content coding, and candidates the names it holds (answerCandidates), narrowed here to the ones
// this viewer could be answered less of. It reads nothing for an answer whose every candidate
// this process has decided already (AnswerNames).
func (s *server) heldAnswerBytes(ctx context.Context, viewer model.Viewer, persons bool, plain, body []byte, candidates answerNames) ([]byte, bool, error) {
	asked := answerNames{sessions: candidates.sessions, persons: map[string]bool{}, projects: map[string]bool{}}
	if persons {
		asked.persons = candidates.persons
	}
	for project := range candidates.projects {
		if !viewerSeesProject(viewer, project) {
			asked.projects[project] = true
		}
	}
	if len(asked.sessions) == 0 && len(asked.persons) == 0 && len(asked.projects) == 0 {
		return body, false, nil
	}
	hidden, err := s.hiddenNamesOf(asof.WithoutCut(ctx), viewer, persons, asked)
	if err != nil {
		return nil, false, err
	}
	if len(hidden.sessions) == 0 && len(hidden.persons) == 0 && len(hidden.projects) == 0 {
		return body, false, nil
	}
	values, err := parseAnswerJSON(plain)
	if err != nil {
		return nil, false, fmt.Errorf("read a JSON answer to hold it: %w", err)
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
// candidate (scanAnswerCandidates), then those the viewer does not see (hiddenNamesOf).
type answerNames struct {
	sessions, persons, projects map[string]bool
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
// session_projects pair, a session_owners pair, a session_reached_projects pair or a listener
// record names them - and the viewer $2 does not see (access.SessionClause), in one statement. A
// session the listener no longer lists keeps every pair it reached in a private project, which
// nothing removes (migration 20261121150500_route_roster_reached_projects), and SessionClause
// hides a session with neither a session_projects pair nor a listener record from every viewer
// but its own while a project is private: so a reached pair makes a session known, and the clause
// decides it. The listener's records are read once, from the stored roster's one row, and probed
// as a set.
var hiddenSessionsStatement = `
	with asked (id) as (select distinct unnest($1::text[])),
	listed (id) as (
		select record->>'session_id' from route_roster roster cross join lateral jsonb_array_elements(roster.sessions) record
	)
	select asked.id from asked
	where (exists (select 1 from session_projects acted where acted.session_id = asked.id)
	    or exists (select 1 from session_owners owned where owned.session_id = asked.id)
	    or exists (select 1 from session_reached_projects reached where reached.session_id = asked.id)
	    or asked.id in (select id from listed))
	  and not (` + access.SessionClause("asked.id", "$2") + `)`

// hiddenPersonsStatement reads, of the candidate logins $1, those a people row holds and the
// viewer $2 does not see (access.PersonClause), in one statement.
var hiddenPersonsStatement = `
	select asked.login from (select distinct unnest($1::text[])) as asked (login)
	where exists (select 1 from people where people.email = asked.login)
	  and not (` + access.PersonClause("asked.login", "$2") + `)`

// hiddenNamesOf is, of candidates, the names viewer does not see: each one this process has
// decided already read off its memory of that sight (AnswerNames.decided), the rest in one
// statement each for the sessions and the persons, and the projects the scan decided as it read
// them. What the statements decide is kept for the next answer, where nothing has moved since
// (AnswerNames.keep).
func (s *server) hiddenNamesOf(ctx context.Context, viewer model.Viewer, persons bool, candidates answerNames) (answerNames, error) {
	names := s.deps.AnswerNames
	hidden, ask, at := names.decided(viewer, persons, candidates)
	if len(ask.sessions) == 0 && len(ask.persons) == 0 {
		return hidden, nil
	}
	argument := access.VisibilityArgument(viewer)
	for _, read := range []struct {
		what      string
		statement string
		asked     []string
		into      map[string]bool
	}{
		{"sessions", hiddenSessionsStatement, ask.sessions, hidden.sessions},
		{"persons", hiddenPersonsStatement, ask.persons, hidden.persons},
	} {
		if len(read.asked) == 0 {
			continue
		}
		rows, err := s.deps.Store.Pool.Query(ctx, read.statement, read.asked, argument)
		if err != nil {
			return answerNames{}, fmt.Errorf("read which %s an answer names that its caller does not see: %w", read.what, err)
		}
		found, err := pgx.CollectRows(rows, pgx.RowTo[string])
		if err != nil {
			return answerNames{}, fmt.Errorf("read which %s an answer names that its caller does not see: %w", read.what, err)
		}
		for _, name := range found {
			read.into[name] = true
		}
	}
	names.keep(viewer, persons, at, ask, hidden)
	return hidden, nil
}

// hides reports whether the string value names something hidden holds: a hidden person's login,
// or a hidden session, whether the value is that session's id, its "session:<id>" route target or
// a composite a reader follows that holds it as a segment - a link "/agents/<id>/live", a
// conversation's ref_key, a page's id. The whole string is hidden then: an id cannot be taken out
// of a path and leave the rest meaning anything.
func (hidden answerNames) hides(value string) bool {
	if hidden.persons[value] {
		return true
	}
	for _, segment := range answerSegments(value) {
		if hidden.sessions[segment] {
			return true
		}
	}
	return false
}

// mask answers node with every name hidden holds hidden, as the hold describes, and whether it
// changed anything. An actor of a hidden session keeps its kind and its blanked id and loses
// every other member: a title, a state, a role, a time, whatever the read put beside the id, each
// of which describes the session the id named and would otherwise stand on in a row the hold
// cannot drop (a decision's decided_by).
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
			case hidden.hides(member.key),
				hiddenSession && member.key != "kind" && member.key != "id",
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
