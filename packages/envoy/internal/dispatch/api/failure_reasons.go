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
	"sync"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/frameprojects"
	"github.com/sjawhar/envoy/listenerwire"
)

var typesReached sync.Map

func typesReachedFrom(body reflect.Type) map[reflect.Type]bool {
	if known, held := typesReached.Load(body); held {
		return known.(map[reflect.Type]bool)
	}
	reached := map[reflect.Type]bool{}
	openAPIReach(body, reached, nil)
	typesReached.Store(body, reached)
	return reached
}

func answersAny(route core.ApiRoute, types ...reflect.Type) bool {
	shape := route.ShapeForAPI()
	for _, answer := range append([]core.RouteAnswer{{Body: shape.Response}}, shape.Also...) {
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
	return answersAny(route, reflect.TypeFor[model.CommentDelivery](), reflect.TypeFor[model.MessageDelivery](),
		reflect.TypeFor[conversations.AcceptedDelivery](), reflect.TypeFor[model.Mention]())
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
	untold := func(attempt answeredAttempt) bool {
		return attempt.untargeted() || slices.ContainsFunc(readers, func(reader model.Viewer) bool {
			return !access.ReadsDelivery(reader, attempt.target, attempt.session)
		})
	}
	var failed []core.RoleAttempt
	for _, attempt := range attempts {
		if untold(attempt) && attempt.refused() {
			failed = append(failed, attempt.roleAttempt())
		}
	}
	refused, unchecked := core.StoredRefusals(ctx, s.Database(), readers, failed)
	waits := func(attempt answeredAttempt) bool {
		return untold(attempt) && !(attempt.refused() && refused(attempt.roleAttempt()))
	}
	hidesReasons, unasked := s.hiddenReasons(ctx, readers, slices.DeleteFunc(slices.Clone(attempts), waits))
	if err := errors.Join(unread, untargeted, unchecked, unasked); err != nil {
		s.Log().WarnContext(ctx, "dispatch: an answer leaves without what became of its deliveries, since it could not be read which agents or which roles its caller sees",
			append([]any{"operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
		header.Del("ETag")
	}
	header.Del("Content-Length")
	var shown []byte
	kept := 0
	for _, attempt := range attempts {
		switch {
		case waits(attempt):
			waiting, err := keptForRole(body[attempt.span.start:attempt.span.end])
			if err != nil {
				return nil, err
			}
			shown = append(append(shown, body[kept:attempt.span.start]...), waiting...)
			kept = attempt.span.end
		case hidesReasons(attempt):
			for _, reason := range attempt.reasons {
				shown = append(append(shown, body[kept:reason.start]...), hiddenReasonJSON...)
				kept = reason.end
			}
		}
	}
	return append(shown, body[kept:]...), nil
}

func keptForRole(attempt []byte) ([]byte, error) {
	var members map[string]json.RawMessage
	if err := json.Unmarshal(attempt, &members); err != nil {
		return nil, fmt.Errorf("decode a delivery of an answer: %w", err)
	}
	none := `null`
	if _, ofMessage := members["message_id"]; ofMessage {
		none = `""`
	}
	frameprojects.KeptForRole(members, none)
	waiting, err := contracts.EncodeInStoredOrder(attempt, members)
	if err != nil {
		return nil, fmt.Errorf("encode a delivery of an answer: %w", err)
	}
	return waiting, nil
}

func (s *server) hiddenReasons(ctx context.Context, readers []model.Viewer, attempts []answeredAttempt) (func(answeredAttempt) bool, error) {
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
			return slices.ContainsFunc(seen, func(visible map[string]bool) bool { return !visible[session] })
		}
		return attempt.target == ""
	}, errors.Join(failed...)
}

const hiddenReasonJSON = `"` + contracts.HiddenDeliveryCause + `"`

// answeredAttempt is one delivery that an answer holds, or one mention of a role that names the session which held it. message is the id
// of its message as long as its target is not read.
type answeredAttempt struct {
	session, target, message string
	post, state, failure     string
	number                   int
	span                     jsonSpan
	reasons                  []jsonSpan
}

type jsonSpan struct{ start, end int }

func (attempt answeredAttempt) untargeted() bool {
	return attempt.target == "" && attempt.message != ""
}

func (attempt answeredAttempt) refused() bool {
	role, routed := strings.CutPrefix(attempt.target, "role:")
	return routed && attempt.post != "" && attempt.session == "" && attempt.state == model.DeliveryStateFailed &&
		attempt.failure == listenerwire.NoRoleHolderError(role)
}

func (attempt answeredAttempt) roleAttempt() core.RoleAttempt {
	return core.RoleAttempt{Post: attempt.post, Target: attempt.target, Attempt: attempt.number}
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
	rows, err := q.Query(ctx, `select id::text, coalesce(target, '') from messages where id = any($1::text[]::uuid[])`, messages)
	if err != nil {
		return fmt.Errorf("read the targets of messages: %w", err)
	}
	targets := map[string]string{}
	var message, target string
	if _, err := pgx.ForEachRow(rows, []any{&message, &target}, func() error {
		targets[message] = target
		return nil
	}); err != nil {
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
			attempt = true
			own.number, err = r.number()
		case "envelope_id":
			envelope, err = true, r.decoder.SkipValue()
		case "delivery":
			mode, err = true, r.decoder.SkipValue()
		case "id":
			id, err = r.text()
		case "comment_id":
			own.post, err = r.text()
		case "message_id":
			own.message, err = r.text()
			own.post = own.message
		case "session_id":
			own.session, err = r.text()
		case "state":
			own.state, err = r.text()
		case "target":
			own.target, err = r.text()
		case "error":
			own.failure, err = r.reason(&own)
		case "resolve_error":
			_, err = r.reason(&own)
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
	mention := mode && !attempt && own.session != "" && strings.HasPrefix(own.target, "role:")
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

func (r *attemptReader) number() (int, error) {
	if r.decoder.PeekKind() != '0' {
		return 0, r.decoder.SkipValue()
	}
	token, err := r.decoder.ReadToken()
	if err != nil {
		return 0, err
	}
	number, err := token.Int()
	return int(number), err
}

func (r *attemptReader) reason(of *answeredAttempt) (string, error) {
	if r.decoder.PeekKind() != '"' {
		return "", r.value()
	}
	text, err := r.decoder.ReadValue()
	if err != nil {
		return "", err
	}
	if len(text) > len(`""`) && string(text) != hiddenReasonJSON {
		end := int(r.decoder.InputOffset())
		of.reasons = append(of.reasons, jsonSpan{start: end - len(text), end: end})
	}
	var said string
	if json.Unmarshal(text, &said) != nil {
		return "", nil
	}
	return said, nil
}
