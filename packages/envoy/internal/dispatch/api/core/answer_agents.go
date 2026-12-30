package core

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/json/jsontext"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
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
	memberTitle
	attemptMemberCount
)

var attemptMemberNames = [attemptMemberCount]string{
	"target", "session_id", "envelope_id", "error", "resolve_error", "attempt", "delivery", "message_id", "title",
}

type textSpan struct{ start, end int }

type attemptMember struct {
	textSpan
	text *string
}

func (member attemptMember) held() bool { return member.end != 0 }

type attemptPlace struct {
	attemptNames
	members [attemptMemberCount]attemptMember
	message string
}

type attemptReader struct {
	*jsontext.Decoder
	ofEvent bool
	found   []attemptPlace
}

var (
	envelopeMember = []byte(`"envelope_id"`)
	mentionsMember = []byte(`"mentions":[{`)
)

func attemptsIn(encoded []byte) ([]attemptPlace, error) {
	if !bytes.Contains(encoded, envelopeMember) && !bytes.Contains(encoded, mentionsMember) {
		return nil, nil
	}
	return readAttempts(encoded, false)
}

func readAttempts(encoded []byte, ofEvent bool) ([]attemptPlace, error) {
	reader := attemptReader{Decoder: jsontext.NewDecoder(bytes.NewReader(encoded), jsontext.AllowDuplicateNames(true)), ofEvent: ofEvent}
	if err := reader.value(); err != nil {
		return nil, fmt.Errorf("read delivery attempts: %w", err)
	}
	return reader.found, nil
}

func (r *attemptReader) value() error {
	kind := r.PeekKind()
	if kind != '{' && kind != '[' {
		return r.SkipValue()
	}
	if _, err := r.ReadToken(); err != nil {
		return err
	}
	if kind == '{' {
		if err := r.members(); err != nil {
			return err
		}
	} else {
		for r.PeekKind() != ']' {
			if err := r.value(); err != nil {
				return err
			}
		}
	}
	_, err := r.ReadToken()
	return err
}

func (r *attemptReader) members() error {
	var members [attemptMemberCount]attemptMember
	for r.PeekKind() != '}' {
		token, err := r.ReadToken()
		if err != nil {
			return err
		}
		name := token.String()
		index := slices.Index(attemptMemberNames[:], name)
		switch {
		case name == "payload":
			err = r.SkipValue()
		case index < 0:
			err = r.value()
		default:
			members[index], err = r.member()
		}
		if err != nil {
			return err
		}
	}
	attempt := members[memberAttempt].held() && (r.ofEvent || members[memberEnvelope].held())
	mention := members[memberTarget].held() && members[memberDelivery].held() && !members[memberAttempt].held()
	if !members[memberSession].held() || !attempt && !mention {
		return nil
	}
	r.found = append(r.found, attemptPlace{
		attemptNames: attemptNames{
			target:  Deref(members[memberTarget].text),
			session: members[memberSession].text, envelope: members[memberEnvelope].text,
			failure: members[memberError].text, resolution: members[memberResolveError].text,
		},
		members: members,
		message: Deref(members[memberMessage].text),
	})
	return nil
}

func (r *attemptReader) member() (attemptMember, error) {
	if kind := r.PeekKind(); kind == '{' || kind == '[' {
		return attemptMember{}, r.value()
	}
	value, err := r.ReadValue()
	if err != nil {
		return attemptMember{}, err
	}
	end := int(r.InputOffset())
	member := attemptMember{textSpan: textSpan{end - len(value), end}}
	if value.Kind() == '"' {
		member.text = new(string)
		err = json.Unmarshal(value, member.text)
	}
	return member, err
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

func readMessageTargets(ctx context.Context, q Queryer, attempts []attemptPlace, sight AgentSight) error {
	var messages []string
	for _, attempt := range attempts {
		if attempt.message != "" && (attempt.failure != nil || slices.ContainsFunc(attempt.agents(), sight.Hides)) {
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

func attemptsShown(encoded []byte, attempts []attemptPlace, sight AgentSight, viaService bool) []byte {
	if sight.everyone {
		return encoded
	}
	var changes []textChange
	change := func(member attemptMember, after *string, none string) {
		if member.text == after {
			return
		}
		text := []byte(none)
		if after != nil {
			text, _ = json.Marshal(*after)
		}
		changes = append(changes, textChange{member.textSpan, text})
	}
	for _, attempt := range attempts {
		shown := attempt.shownTo(sight, viaService)
		session, noSession := shown.session, "null"
		if attempt.message != "" {
			noSession = `""`
			if attempt.target == "session:"+Deref(attempt.session) {
				session = attempt.session
			}
		}
		change(attempt.members[memberSession], session, noSession)
		change(attempt.members[memberEnvelope], shown.envelope, "null")
		change(attempt.members[memberError], shown.failure, "null")
		change(attempt.members[memberResolveError], shown.resolution, "null")
		if title := attempt.members[memberTitle]; Deref(title.text) != "" && sight.HidesConversation(Deref(attempt.session)) {
			change(title, new(""), "")
		}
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
		encoded = s.claimRefusalShown(r, encoded)
	}
	attempts, err := attemptsIn(encoded)
	if err != nil {
		return unreadAnswer(err)
	}
	if len(attempts) == 0 {
		return encoded
	}
	sight := s.requestAgentSight(r, agentsOf(attempts))
	if err := readMessageTargets(r.Context(), s.Deps.Store.Pool, attempts, sight); err != nil {
		slog.Warn("dispatch: an answer names no role that its messages went to, since it was not read", "error", err)
	}
	return attemptsShown(encoded, attempts, sight, s.Deps.RoleSender != nil)
}

// ListAttemptsShown is AnswerShown for a list answer that is encoded before it is kept, with the
// sight that its basis read.
func (s *Server) ListAttemptsShown(encoded ListAnswerBytes, basis CommentListBasis) ListAnswerBytes {
	if basis.agents.everyone {
		return encoded
	}
	attempts, err := attemptsIn(encoded)
	if err != nil {
		return unreadAnswer(err)
	}
	return attemptsShown(encoded, attempts, basis.agents, s.Deps.RoleSender != nil)
}

func unreadAnswer(err error) []byte {
	slog.Error("dispatch: an answer is left out, since what it tells of agents was not read", "error", err)
	return []byte("null")
}

// ShowAgentsByCaller answers each JSON answer of next as AnswerShown leaves it. It holds a JSON
// refusal back until next returns, in whichever way next writes it, so it judges the refusal whole
// and once.
func (s *Server) ShowAgentsByCaller(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		answer := &agentsByCaller{ResponseWriter: w, server: s, request: r}
		next(answer, r)
		answer.sendRefusal()
	}
}

var _ routing.JSONWriter = (*agentsByCaller)(nil)

type agentsByCaller struct {
	http.ResponseWriter
	server  *Server
	request *http.Request
	begun   bool
	status  int
	refusal *bytes.Buffer
}

func (w *agentsByCaller) seesEveryRow() bool {
	viewer, read := ViewerFrom(w.request.Context())
	return read && access.SeesEveryRow(viewer)
}

func (w *agentsByCaller) WriteHeader(status int) {
	switch {
	case w.refusal != nil:
	case !w.begun && status >= http.StatusBadRequest && refusalMediaType(w.Header()) != "" && !w.seesEveryRow():
		w.status, w.refusal = status, new(bytes.Buffer)
	default:
		w.begun = w.begun || status >= http.StatusOK
		w.ResponseWriter.WriteHeader(status)
	}
}

func refusalMediaType(header http.Header) string {
	mediaType, _, _ := strings.Cut(header.Get("Content-Type"), ";")
	if mediaType == "application/json" || mediaType == apirefusal.ProblemContentType {
		return mediaType
	}
	return ""
}

func (w *agentsByCaller) Write(body []byte) (int, error) {
	if w.refusal != nil {
		return w.refusal.Write(body)
	}
	w.begun = true
	return w.ResponseWriter.Write(body)
}

func (w *agentsByCaller) sendRefusal() {
	if w.refusal == nil {
		return
	}
	shown := w.server.AnswerShown(w.request, w.status, w.refusal.Bytes())
	if refusalMediaType(w.Header()) == apirefusal.ProblemContentType {
		var err error
		if shown, err = apirefusal.RestatedProblem(shown); err != nil {
			shown = unreadAnswer(err)
		}
	}
	if len(shown) != w.refusal.Len() && w.Header().Get("Content-Length") != "" {
		w.Header().Set("Content-Length", strconv.Itoa(len(shown)))
	}
	w.ResponseWriter.WriteHeader(w.status)
	if _, err := w.ResponseWriter.Write(shown); err != nil {
		slog.Warn("dispatch: write json failed", apirefusal.LogFields(err)...)
	}
}

func (w *agentsByCaller) WriteJSON(status int, body any) {
	if status >= http.StatusBadRequest {
		WriteJSON(struct{ http.ResponseWriter }{w}, status, body)
		return
	}
	w.begun = true
	WriteJSON(w.ResponseWriter, status, w.answerShown(status, body))
}

func (w *agentsByCaller) answerShown(status int, body any) any {
	if status >= http.StatusBadRequest || w.seesEveryRow() {
		return body
	}
	encoded, err := json.Marshal(body)
	if err != nil {
		return body
	}
	return json.RawMessage(w.server.AnswerShown(w.request, status, encoded))
}

func (w *agentsByCaller) ReadFrom(body io.Reader) (int64, error) {
	if w.refusal != nil {
		return w.refusal.ReadFrom(body)
	}
	w.begun = true
	if from, ok := w.ResponseWriter.(io.ReaderFrom); ok {
		return from.ReadFrom(body)
	}
	return io.Copy(WriteOnly{w.ResponseWriter}, body)
}

// FlushError sends what the answer has so far and returns the inner writer's error. A refusal
// stays held back.
func (w *agentsByCaller) FlushError() error {
	if w.refusal != nil {
		return nil
	}
	w.begun = true
	return http.NewResponseController(w.ResponseWriter).Flush()
}

// Flush is FlushError for a handler that asks its writer for http.Flusher.
func (w *agentsByCaller) Flush() {
	_ = w.FlushError()
}

func agentsShownBy(w http.ResponseWriter) *agentsByCaller {
	for {
		switch writer := w.(type) {
		case *agentsByCaller:
			return writer
		case interface{ Unwrap() http.ResponseWriter }:
			w = writer.Unwrap()
		default:
			return nil
		}
	}
}

// Unwrap is the writer it wraps, for http.ResponseController and the access log's recorder.
func (w *agentsByCaller) Unwrap() http.ResponseWriter { return w.ResponseWriter }
