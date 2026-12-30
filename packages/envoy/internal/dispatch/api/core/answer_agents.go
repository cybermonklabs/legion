package core

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
)

const (
	memberTarget = iota
	memberSession
	memberEnvelope
	memberError
	memberResolveError
	memberAttempt
	memberDelivery
	memberMessage
	attemptMemberCount
)

var attemptMemberNames = [attemptMemberCount]string{
	`"target"`, `"session_id"`, `"envelope_id"`, `"error"`, `"resolve_error"`, `"attempt"`, `"delivery"`, `"message_id"`,
}

type attemptMembers [attemptMemberCount]textSpan

type textSpan struct{ start, end int }

func (span textSpan) held() bool { return span.end != 0 }

// attemptPlace is one delivery attempt or one mention of an encoded answer.
type attemptPlace struct {
	attemptNames
	members attemptMembers
	message string
}

// attemptReader finds each delivery attempt and each mention of a valid JSON text in one pass.
type attemptReader struct {
	encoded []byte
	at      int
	found   []attemptPlace
}

var (
	envelopeMember = []byte(attemptMemberNames[memberEnvelope])
	mentionsMember = []byte(`"mentions":[{`)
)

func attemptsIn(encoded []byte) []attemptPlace {
	if !bytes.Contains(encoded, envelopeMember) && !bytes.Contains(encoded, mentionsMember) || !json.Valid(encoded) {
		return nil
	}
	reader := attemptReader{encoded: encoded}
	reader.value(true)
	return reader.found
}

func (r *attemptReader) skipSpace() {
	for r.at < len(r.encoded) && strings.IndexByte(" \t\r\n", r.encoded[r.at]) >= 0 {
		r.at++
	}
}

// another moves to the next value of the list or object that end closes, or past end when none is left.
func (r *attemptReader) another(end byte) bool {
	r.skipSpace()
	switch r.encoded[r.at] {
	case end:
		r.at++
		return false
	case ',':
		r.at++
		r.skipSpace()
	}
	return true
}

func (r *attemptReader) value(kept bool) textSpan {
	r.skipSpace()
	start := r.at
	switch r.encoded[r.at] {
	case '{':
		r.object(kept)
	case '[':
		r.at++
		for r.another(']') {
			r.value(kept)
		}
	case '"':
		r.text()
	default:
		for r.at < len(r.encoded) && strings.IndexByte(",]} \t\r\n", r.encoded[r.at]) < 0 {
			r.at++
		}
	}
	return textSpan{start, r.at}
}

func (r *attemptReader) text() textSpan {
	start := r.at
	for r.at++; r.encoded[r.at] != '"'; r.at++ {
		if r.encoded[r.at] == '\\' {
			r.at++
		}
	}
	r.at++
	return textSpan{start, r.at}
}

func (r *attemptReader) object(kept bool) {
	var members attemptMembers
	r.at++
	for r.another('}') {
		name := r.text()
		r.skipSpace()
		r.at++
		value := r.value(kept && string(r.encoded[name.start:name.end]) != `"payload"`)
		for index, known := range attemptMemberNames {
			if string(r.encoded[name.start:name.end]) == known {
				members[index] = value
			}
		}
	}
	attempt := members[memberEnvelope].held() && members[memberAttempt].held()
	mention := members[memberTarget].held() && members[memberDelivery].held() && !members[memberAttempt].held()
	if !kept || !members[memberSession].held() || !attempt && !mention {
		return
	}
	r.found = append(r.found, attemptPlace{
		attemptNames: attemptNames{
			target:  Deref(r.string(members[memberTarget])),
			session: r.string(members[memberSession]), envelope: r.string(members[memberEnvelope]),
			failure: r.string(members[memberError]), resolution: r.string(members[memberResolveError]),
		},
		members: members,
		message: Deref(r.string(members[memberMessage])),
	})
}

func (r *attemptReader) string(span textSpan) *string {
	var text *string
	if span.held() {
		_ = json.Unmarshal(r.encoded[span.start:span.end], &text)
	}
	return text
}

func agentsOf(attempts []attemptPlace) []string {
	var agents []string
	for _, attempt := range attempts {
		for _, agent := range attempt.agents() {
			if !slices.Contains(agents, agent) {
				agents = append(agents, agent)
			}
		}
	}
	return agents
}

// readMessageTargets reads the target of each message that an attempt which names a hidden agent is
// of, since a message's attempt does not carry it.
func readMessageTargets(ctx context.Context, q Queryer, attempts []attemptPlace, sight AgentSight) error {
	var messages []string
	for _, attempt := range attempts {
		if attempt.message != "" && slices.ContainsFunc(attempt.agents(), sight.Hides) {
			messages = append(messages, attempt.message)
		}
	}
	if len(messages) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `select id::text, coalesce(target, '') from messages where id = any($1::uuid[])`, messages)
	if err != nil {
		return fmt.Errorf("read the targets of messages: %w", err)
	}
	targets := make(map[string]string, len(messages))
	var id, target string
	if _, err := pgx.ForEachRow(rows, []any{&id, &target}, func() error {
		targets[id] = target
		return nil
	}); err != nil {
		return fmt.Errorf("read the targets of messages: %w", err)
	}
	for index := range attempts {
		if target, read := targets[attempts[index].message]; read {
			attempts[index].target = target
		}
	}
	return nil
}

type textChange struct {
	textSpan
	text []byte
}

func withChanges(encoded []byte, changes []textChange) []byte {
	slices.SortFunc(changes, func(x, y textChange) int { return x.start - y.start })
	shown := make([]byte, 0, len(encoded))
	at := 0
	for _, change := range changes {
		shown = append(append(shown, encoded[at:change.start]...), change.text...)
		at = change.end
	}
	return append(shown, encoded[at:]...)
}

// attemptsShown writes attempts, which attemptsIn found in encoded, as sight lets them be read. Every
// other byte stays, and a text that names nothing withheld is returned as it came.
func (s *Server) attemptsShown(encoded []byte, attempts []attemptPlace, sight AgentSight) []byte {
	if sight.everyone {
		return encoded
	}
	var changes []textChange
	change := func(span textSpan, before, after *string, none string) {
		if before == after || !span.held() {
			return
		}
		text := []byte(none)
		if after != nil {
			text, _ = json.Marshal(*after)
		}
		changes = append(changes, textChange{span, text})
	}
	for _, attempt := range attempts {
		shown := attempt.shownTo(sight, s.Deps.RoleSender != nil)
		session, noSession := shown.session, "null"
		if attempt.message != "" {
			noSession = `""`
			if attempt.target == "session:"+Deref(attempt.session) {
				session = attempt.session
			}
		}
		change(attempt.members[memberSession], attempt.session, session, noSession)
		change(attempt.members[memberEnvelope], attempt.envelope, shown.envelope, "null")
		change(attempt.members[memberError], attempt.failure, shown.failure, "null")
		change(attempt.members[memberResolveError], attempt.resolution, shown.resolution, "null")
	}
	if len(changes) == 0 {
		return encoded
	}
	return withChanges(encoded, changes)
}

func (s *Server) requestAgentSight(r *http.Request, agents []string) AgentSight {
	_, viewer, _, err := s.RequestViewerOf(r)
	var sight AgentSight
	if err == nil {
		sight, err = ReadAgentSight(r.Context(), s.Deps.Store.Pool, viewer, agents)
	}
	if err != nil {
		slog.Warn("dispatch: an answer tells of no agent, since what its caller may be told was not read", "error", err)
	}
	return sight
}

// AnswerShown leaves out of a JSON answer what its caller may not be told of the agents that its
// delivery attempts, its mentions and the holder of a refused claim name.
func (s *Server) AnswerShown(r *http.Request, status int, encoded []byte) []byte {
	if viewer, read := ViewerFrom(r.Context()); read && access.SeesEveryRow(viewer) {
		return encoded
	}
	if status >= http.StatusBadRequest {
		return s.claimRefusalShown(r, encoded)
	}
	attempts := attemptsIn(encoded)
	if len(attempts) == 0 {
		return encoded
	}
	sight := s.requestAgentSight(r, agentsOf(attempts))
	if err := readMessageTargets(r.Context(), s.Deps.Store.Pool, attempts, sight); err != nil {
		slog.Warn("dispatch: a message's attempts read as attempts at a hidden agent", "error", err)
	}
	return s.attemptsShown(encoded, attempts, sight)
}

// ListAttemptsShown is AnswerShown for a list answer that is encoded before it is kept, with the
// sight that its basis read.
func (s *Server) ListAttemptsShown(encoded ListAnswerBytes, basis CommentListBasis) ListAnswerBytes {
	if basis.agents.everyone {
		return encoded
	}
	return s.attemptsShown(encoded, attemptsIn(encoded), basis.agents)
}

// ShowAgentsByCaller answers each JSON answer of next as AnswerShown leaves it.
func (s *Server) ShowAgentsByCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		next(agentsByCaller{ResponseWriter: w, server: s, request: r}, r)
	}
}

var _ routing.JSONWriter = agentsByCaller{}

type agentsByCaller struct {
	http.ResponseWriter
	server  *Server
	request *http.Request
}

func (w agentsByCaller) WriteJSON(status int, body any) {
	if viewer, read := ViewerFrom(w.request.Context()); read && access.SeesEveryRow(viewer) {
		WriteJSON(w.ResponseWriter, status, body)
		return
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		WriteJSON(w.ResponseWriter, status, body)
		return
	}
	WriteJSON(w.ResponseWriter, status, json.RawMessage(w.server.AnswerShown(w.request, status, encoded)))
}

// ReadFrom keeps the server's own copy for a body that holds no JSON answer, such as a file's.
func (w agentsByCaller) ReadFrom(body io.Reader) (int64, error) {
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(WriteOnly{w.ResponseWriter}, body)
}

// agentsShownBy finds the writer that ShowAgentsByCaller put around w.
func agentsShownBy(w http.ResponseWriter) (agentsByCaller, bool) {
	for {
		switch writer := w.(type) {
		case agentsByCaller:
			return writer, true
		case interface{ Unwrap() http.ResponseWriter }:
			w = writer.Unwrap()
		default:
			return agentsByCaller{}, false
		}
	}
}

// Unwrap is the writer it wraps, for http.ResponseController and the access log's recorder.
func (w agentsByCaller) Unwrap() http.ResponseWriter { return w.ResponseWriter }
