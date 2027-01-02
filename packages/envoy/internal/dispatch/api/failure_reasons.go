package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/frameprojects"
)

func answersAny(route core.ApiRoute, types ...reflect.Type) bool {
	shape := route.ShapeForAPI()
	for _, answer := range append([]routing.StatusBody{{Body: shape.Response}}, shape.Also...) {
		if answer.Body == nil {
			continue
		}
		reached := typesReachedFrom(reflect.TypeOf(answer.Body))
		if slices.ContainsFunc(types, func(wanted reflect.Type) bool { return reached[wanted] }) {
			return true
		}
	}
	return false
}

func answersDeliveries(route core.ApiRoute) bool {
	return answersAny(route, reflect.TypeFor[model.CommentDelivery](), reflect.TypeFor[core.AcceptedCommentDelivery](),
		reflect.TypeFor[model.MessageDelivery](), reflect.TypeFor[core.AcceptedDelivery](), reflect.TypeFor[model.Mention]())
}

func (s *server) hidesRows(ctx context.Context) bool {
	readers, err := s.hidingReaders(ctx)
	return err != nil || len(readers) > 0
}

func (s *server) askedByNoTag(r *http.Request) *http.Request {
	if len(r.Header.Values("If-None-Match")) == 0 || !s.hidesRows(r.Context()) {
		return r
	}
	asked := r.WithContext(r.Context())
	asked.Header = r.Header.Clone()
	asked.Header.Del("If-None-Match")
	return asked
}

func (s *server) answeredByTagOfCut(w http.ResponseWriter, r *http.Request, body []byte) bool {
	if w.Header().Get("ETag") == "" || !s.hidesRows(r.Context()) {
		return false
	}
	w.Header().Del("Content-Length")
	sum := sha256.Sum256(body)
	return core.AnswerTagNotModified(w, r, core.QuotedTag(sum[:]))
}

func (s *server) withoutHiddenDeliveries(ctx context.Context, header http.Header, body []byte) ([]byte, error) {
	attempts, err := attemptsOf(body)
	if err != nil {
		return nil, fmt.Errorf("read the deliveries of an answer: %w", err)
	}
	if len(attempts) == 0 {
		return body, nil
	}
	readers, unread := s.hidingReaders(ctx)
	if len(readers) == 0 {
		return body, nil
	}
	ctx = asof.WithoutCut(ctx)
	untargeted := readMessageTargets(ctx, s.Database(), readers, attempts)
	agents, unaddressed := s.addressedAgents(ctx, readers, attempts)
	owns := func(agent string) bool {
		return !slices.ContainsFunc(agents, func(of access.AddressedAgents) bool { return !of.Own(agent) })
	}
	unsorted := readHowSent(ctx, s.Database(), owns, attempts)
	waits := func(attempt answeredAttempt) bool {
		if attempt.untargeted() {
			return true
		}
		told := attempt.Attempt
		told.AsMessage = told.AsMessage && !attempt.asCommitted()
		for index, reader := range readers {
			if !told.ReadBy(reader, agents[index]) {
				return true
			}
		}
		return false
	}
	failedForAnother := func(attempt answeredAttempt) bool {
		agent, direct := strings.CutPrefix(attempt.Target, "session:")
		return attempt.State == model.DeliveryStateFailed && direct && !owns(agent)
	}
	hidesReasons, unasked := s.hiddenReasons(ctx, readers, owns, slices.DeleteFunc(slices.Clone(attempts), waits))
	if err := errors.Join(unread, untargeted, unaddressed, unsorted, unasked); err != nil {
		s.Log().WarnContext(ctx, "dispatch: an answer leaves without what became of its deliveries, since it could not be read which agents or which roles its caller sees",
			append([]any{"operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
		header.Del("ETag")
	}
	header.Del("Content-Length")
	var shown []byte
	kept := 0
	replace := func(attempt answeredAttempt, form func(members map[string]json.RawMessage)) error {
		formed, err := reformed(body[attempt.span.start:attempt.span.end], form)
		shown = append(append(shown, body[kept:attempt.span.start]...), formed...)
		kept = attempt.span.end
		return err
	}
	for _, attempt := range attempts {
		switch {
		case waits(attempt):
			if err := replace(attempt, keptForRole); err != nil {
				return nil, err
			}
		case failedForAnother(attempt):
			if err := replace(attempt, failedToNobody); err != nil {
				return nil, err
			}
		case hidesReasons(attempt):
			for _, reason := range attempt.reasons {
				shown = append(append(shown, body[kept:reason.start]...), hiddenReasonJSON...)
				kept = reason.end
			}
		}
	}
	return append(shown, body[kept:]...), nil
}

func reformed(attempt []byte, form func(members map[string]json.RawMessage)) ([]byte, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(attempt, &members); err != nil {
		return nil, fmt.Errorf("decode a delivery of an answer: %w", err)
	}
	form(members)
	encoded, err := contracts.EncodeInStoredOrder(attempt, members)
	if err != nil {
		return nil, fmt.Errorf("encode a delivery of an answer: %w", err)
	}
	return encoded, nil
}

func sessionOfNone(members map[string]json.RawMessage) string {
	if _, ofMessage := members["message_id"]; ofMessage {
		return `""`
	}
	return `null`
}

func keptForRole(members map[string]json.RawMessage) {
	recipients, answersWrite := members["write_recipients"]
	frameprojects.KeptForRole(members, sessionOfNone(members))
	if answersWrite {
		members["write_recipients"] = recipients
	}
}

func failedToNobody(members map[string]json.RawMessage) {
	frameprojects.FailedToNobody(members)
	members["session_id"] = json.RawMessage(sessionOfNone(members))
}

func (s *server) addressedAgents(ctx context.Context, readers []model.Viewer, attempts []answeredAttempt) ([]access.AddressedAgents, error) {
	var named []string
	for _, attempt := range attempts {
		if attempt.Session != "" {
			named = append(named, attempt.Session)
		}
		if agent, direct := strings.CutPrefix(attempt.Target, "session:"); direct {
			named = append(named, agent)
		}
	}
	agents, failed := make([]access.AddressedAgents, len(readers)), make([]error, len(readers))
	for index, reader := range readers {
		agents[index], failed[index] = access.ReadAddressedAgents(ctx, s.Database(), named, reader)
	}
	return agents, errors.Join(failed...)
}

func (s *server) hiddenReasons(
	ctx context.Context, readers []model.Viewer, owns func(agent string) bool, attempts []answeredAttempt,
) (func(answeredAttempt) bool, error) {
	var sessions []string
	for _, attempt := range attempts {
		if session := attempt.agent(); session != "" && len(attempt.reasons) != 0 {
			sessions = append(sessions, session)
		}
	}
	seen, failed := make([]map[string]bool, len(readers)), make([]error, len(readers))
	for index, reader := range readers {
		seen[index], failed[index] = s.ProjectVisibleSessions(ctx, s.Database(), sessions, reader)
	}
	return func(attempt answeredAttempt) bool {
		if session := attempt.agent(); session != "" {
			return !owns(session) || slices.ContainsFunc(seen, func(visible map[string]bool) bool { return !visible[session] })
		}
		return attempt.Target == ""
	}, errors.Join(failed...)
}

const hiddenReasonJSON = `"` + contracts.HiddenDeliveryCause + `"`

// answeredAttempt is one delivery that an answer holds, or one mention of a role that names the session which held it. post is the id of
// its post, and message the same id as long as the target of a message is not read.
type answeredAttempt struct {
	access.Attempt
	post, message string
	span          jsonSpan
	reasons       []jsonSpan
}

type jsonSpan struct{ start, end int }

func (attempt answeredAttempt) untargeted() bool {
	return attempt.Target == "" && attempt.message != ""
}

func (attempt answeredAttempt) asCommitted() bool {
	return attempt.State == model.DeliveryStatePending && attempt.Session == "" && strings.HasPrefix(attempt.Target, "session:")
}

func (attempt answeredAttempt) agent() string {
	if attempt.Session != "" {
		return attempt.Session
	}
	if session, direct := strings.CutPrefix(attempt.Target, "session:"); direct {
		return session
	}
	return ""
}

func readMessageTargets(ctx context.Context, q core.Queryer, readers []model.Viewer, attempts []answeredAttempt) error {
	var messages []string
	for index := range attempts {
		switch attempt := &attempts[index]; {
		case !attempt.untargeted():
		case attempt.Session != "" && !slices.ContainsFunc(readers, func(reader model.Viewer) bool { return reader.Session != attempt.Session }):
			attempt.message = ""
		default:
			messages = append(messages, attempt.message)
		}
	}
	if len(messages) == 0 {
		return nil
	}
	targets, err := core.MessageMentions(ctx, q, messages)
	if err != nil {
		return fmt.Errorf("read the targets of messages: %w", err)
	}
	for index := range attempts {
		attempt := &attempts[index]
		if target, read := targets[attempt.message]; read && attempt.untargeted() {
			attempt.Target, attempt.message = target, ""
		}
	}
	return nil
}

func readHowSent(ctx context.Context, q core.Queryer, owns func(agent string) bool, attempts []answeredAttempt) error {
	toAnother := func(attempt answeredAttempt) bool {
		agent, direct := strings.CutPrefix(attempt.Target, "session:")
		return attempt.post != "" && direct && !owns(agent)
	}
	var posts []string
	for _, attempt := range attempts {
		if toAnother(attempt) {
			posts = append(posts, attempt.post)
		}
	}
	sent, err := access.ReadSentPosts(ctx, q, posts)
	for index := range attempts {
		if attempt := &attempts[index]; toAnother(*attempt) {
			attempt.AsMessage = sent.AsMessage(attempt.post, attempt.Target)
		}
	}
	return err
}

func attemptsOf(answer []byte) ([]answeredAttempt, error) {
	if !bytes.Contains(answer, []byte(`"envelope_id"`)) && !bytes.Contains(answer, []byte(`"role:`)) {
		return nil, nil
	}
	reader := attemptReader{decoder: jsontext.NewDecoder(bytes.NewBuffer(answer),
		jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))}
	err := reader.value()
	return reader.attempts, err
}

type attemptReader struct {
	decoder  *jsontext.Decoder
	attempts []answeredAttempt
}

func (r *attemptReader) value() error {
	switch r.decoder.PeekKind() {
	case '{':
		return r.object()
	case '[':
		if _, err := r.decoder.ReadToken(); err != nil {
			return err
		}
		for r.decoder.PeekKind() != ']' {
			if err := r.value(); err != nil {
				return err
			}
		}
		_, err := r.decoder.ReadToken()
		return err
	}
	return r.decoder.SkipValue()
}

func (r *attemptReader) object() error {
	if _, err := r.decoder.ReadToken(); err != nil {
		return err
	}
	own := answeredAttempt{span: jsonSpan{start: int(r.decoder.InputOffset()) - 1}}
	var id string
	attempt, envelope, mode, inside := false, false, false, len(r.attempts)
	for r.decoder.PeekKind() == '"' {
		name, err := r.decoder.ReadToken()
		if err != nil {
			return err
		}
		switch name.String() {
		case "attempt":
			attempt, err = true, r.decoder.SkipValue()
		case "envelope_id":
			envelope, err = true, r.decoder.SkipValue()
		case "delivery":
			mode, err = true, r.decoder.SkipValue()
		case "id":
			id, err = r.text()
		case "message_id":
			own.message, err = r.text()
			own.post, own.AsMessage = own.message, true
		case "comment_id":
			own.post, err = r.text()
		case "session_id":
			own.Session, err = r.text()
		case "target":
			own.Target, err = r.text()
		case "state":
			own.State, err = r.text()
		case "error", "resolve_error":
			err = r.reason(&own)
		default:
			err = r.value()
		}
		if err != nil {
			return err
		}
	}
	if _, err := r.decoder.ReadToken(); err != nil {
		return err
	}
	for index := inside; index < len(r.attempts); index++ {
		if held := &r.attempts[index]; held.untargeted() && held.message == id {
			held.Target, held.message = own.Target, ""
		}
	}
	mention := mode && !attempt && own.Session != "" && strings.HasPrefix(own.Target, "role:")
	if attempt && envelope || mention {
		own.span.end = int(r.decoder.InputOffset())
		r.attempts = append(r.attempts, own)
	}
	return nil
}

func (r *attemptReader) text() (string, error) {
	if r.decoder.PeekKind() != '"' {
		return "", r.value()
	}
	token, err := r.decoder.ReadToken()
	if err != nil {
		return "", err
	}
	return token.String(), nil
}

func (r *attemptReader) reason(of *answeredAttempt) error {
	if r.decoder.PeekKind() != '"' {
		return r.value()
	}
	text, err := r.decoder.ReadValue()
	if err != nil {
		return err
	}
	if len(text) > len(`""`) && string(text) != hiddenReasonJSON {
		end := int(r.decoder.InputOffset())
		of.reasons = append(of.reasons, jsonSpan{start: end - len(text), end: end})
	}
	return nil
}
