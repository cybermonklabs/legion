package api

import (
	"bytes"
	"cmp"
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
	unsorted := readAttemptsAtMessages(ctx, s.Database(), owns, attempts)
	waits := func(attempt answeredAttempt) bool {
		if attempt.untargeted() {
			return true
		}
		for index, reader := range readers {
			if attempt.ofMessage && !attempt.asCommitted() && !access.ReadsMessageDelivery(reader, attempt.target, attempt.session, attempt.state, agents[index]) ||
				!access.ReadsDelivery(reader, attempt.target, attempt.session) {
				return true
			}
		}
		return false
	}
	failedForAnother := func(attempt answeredAttempt) bool {
		agent, direct := strings.CutPrefix(attempt.target, "session:")
		return attempt.state == model.DeliveryStateFailed && direct && !owns(agent)
	}
	unseen, unasked := s.unseenAgents(ctx, readers, owns, slices.DeleteFunc(slices.Clone(attempts), waits))
	hidesReasons := func(attempt answeredAttempt) bool {
		if session := attempt.agent(); session != "" {
			return unseen(session)
		}
		return attempt.target == ""
	}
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
		case attempt.refusedRole() && unseen(attempt.refuser):
			if err := replace(attempt, func(members map[string]json.RawMessage) {
				frameprojects.RefusedByNobody(members, attempt.target, noSession(members), s.Deps.RolesAtService)
			}); err != nil {
				return nil, err
			}
		case failedForAnother(attempt):
			if err := replace(attempt, func(members map[string]json.RawMessage) { frameprojects.FailedToNobody(members) }); err != nil {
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

func keptForRole(members map[string]json.RawMessage) {
	frameprojects.KeptForRole(members, noSession(members))
}

func noSession(members map[string]json.RawMessage) string {
	if _, ofMessage := members["message_id"]; ofMessage {
		return `""`
	}
	return `null`
}

func (s *server) addressedAgents(ctx context.Context, readers []model.Viewer, attempts []answeredAttempt) ([]access.AddressedAgents, error) {
	var named []string
	for _, attempt := range attempts {
		for _, session := range [...]string{attempt.session, attempt.refuser} {
			if session != "" {
				named = append(named, session)
			}
		}
		if agent, direct := strings.CutPrefix(attempt.target, "session:"); direct {
			named = append(named, agent)
		}
	}
	agents, failed := make([]access.AddressedAgents, len(readers)), make([]error, len(readers))
	for index, reader := range readers {
		agents[index], failed[index] = access.ReadAddressedAgents(ctx, s.Database(), named, reader)
	}
	return agents, errors.Join(failed...)
}

func (s *server) unseenAgents(
	ctx context.Context, readers []model.Viewer, owns func(agent string) bool, attempts []answeredAttempt,
) (func(session string) bool, error) {
	var sessions []string
	for _, attempt := range attempts {
		for _, session := range [...]string{attempt.agent(), attempt.refuser} {
			if session != "" && len(attempt.reasons) != 0 {
				sessions = append(sessions, session)
			}
		}
	}
	seen, failed := make([]map[string]bool, len(readers)), make([]error, len(readers))
	for index, reader := range readers {
		seen[index], failed[index] = s.ProjectVisibleSessions(ctx, s.Database(), sessions, reader)
	}
	return func(session string) bool {
		return !owns(session) || slices.ContainsFunc(seen, func(visible map[string]bool) bool { return !visible[session] })
	}, errors.Join(failed...)
}

const hiddenReasonJSON = `"` + contracts.HiddenDeliveryCause + `"`

// answeredAttempt is one delivery that an answer holds, or one mention of a role that names the session which held it. message is the id
// of its message as long as its target is not read, comment the id of its comment, and refuser the session that its reason names as the
// role's holder (contracts.RefusingHolder).
type answeredAttempt struct {
	session, target, message, comment, state, refuser string
	ofMessage                                         bool
	span                                              jsonSpan
	reasons                                           []jsonSpan
}

type jsonSpan struct{ start, end int }

func (attempt answeredAttempt) untargeted() bool {
	return attempt.target == "" && attempt.message != ""
}

func (attempt answeredAttempt) refusedRole() bool {
	return attempt.refuser != "" && strings.HasPrefix(attempt.target, "role:")
}

func (attempt answeredAttempt) asCommitted() bool {
	return attempt.state == model.DeliveryStatePending && attempt.session == "" && strings.HasPrefix(attempt.target, "session:")
}

func (attempt answeredAttempt) agent() string {
	if attempt.session != "" {
		return attempt.session
	}
	if session, direct := strings.CutPrefix(attempt.target, "session:"); direct {
		return session
	}
	return ""
}

func readMessageTargets(ctx context.Context, q core.Queryer, readers []model.Viewer, attempts []answeredAttempt) error {
	var messages []string
	for index := range attempts {
		switch attempt := &attempts[index]; {
		case !attempt.untargeted():
		case attempt.session != "" && !slices.ContainsFunc(readers, func(reader model.Viewer) bool { return reader.Session != attempt.session }):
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
			attempt.target, attempt.message = target, ""
		}
	}
	return nil
}

func readAttemptsAtMessages(ctx context.Context, q core.Queryer, owns func(agent string) bool, attempts []answeredAttempt) error {
	unsorted := func(attempt answeredAttempt) bool {
		agent, direct := strings.CutPrefix(attempt.target, "session:")
		return !attempt.ofMessage && attempt.comment != "" && direct && !owns(agent)
	}
	var comments []string
	for _, attempt := range attempts {
		if unsorted(attempt) {
			comments = append(comments, attempt.comment)
		}
	}
	messages, err := access.ReadSentAsMessage(ctx, q, comments)
	for index := range attempts {
		if attempt := &attempts[index]; unsorted(*attempt) {
			attempt.ofMessage = err != nil || messages[access.PostRecipient{Post: attempt.comment, Target: attempt.target}]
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
			own.ofMessage = true
		case "comment_id":
			own.comment, err = r.text()
		case "session_id":
			own.session, err = r.text()
		case "target":
			own.target, err = r.text()
		case "state":
			own.state, err = r.text()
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
			held.target, held.message = own.target, ""
		}
	}
	mention := mode && !attempt && (own.session != "" || own.refuser != "") && strings.HasPrefix(own.target, "role:")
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
		var reason string
		if err := json.Unmarshal(text, &reason); err != nil {
			return err
		}
		of.refuser = cmp.Or(of.refuser, contracts.RefusingHolder(reason))
	}
	return nil
}
