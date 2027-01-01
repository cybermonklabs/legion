package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"sync"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/conversations"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/legionclaim"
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
		reflect.TypeFor[conversations.AcceptedDelivery]())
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

func (s *server) withoutHiddenReasons(ctx context.Context, header http.Header, body []byte) ([]byte, error) {
	reasons, err := failureReasonsOf(body)
	if err != nil {
		return nil, fmt.Errorf("read the failed deliveries of an answer: %w", err)
	}
	if len(reasons) == 0 {
		return body, nil
	}
	readers, unread := s.hidingReaders(ctx)
	if len(readers) == 0 {
		return body, nil
	}
	ctx = asof.WithoutCut(ctx)
	hides, unasked := s.hiddenReasons(ctx, readers, reasons)
	if err := errors.Join(unread, unasked); err != nil {
		s.Log().WarnContext(ctx, "dispatch: an answer leaves without the reasons of failed deliveries, since it could not be read which agents its caller sees",
			append([]any{"operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
		header.Del("ETag")
	}
	header.Del("Content-Length")
	var shown []byte
	kept := 0
	for _, reason := range reasons {
		if !hides(reason) {
			continue
		}
		for _, text := range reason.texts {
			shown = append(append(shown, body[kept:text.start]...), hiddenReasonJSON...)
			kept = text.end
		}
	}
	return append(shown, body[kept:]...), nil
}

func (s *server) hiddenReasons(ctx context.Context, readers []model.Viewer, reasons []failureReason) (func(failureReason) bool, error) {
	q := s.Database()
	failed := []error{readMessageTargets(ctx, q, reasons)}
	var sessions []string
	for _, reason := range reasons {
		if session, _ := reason.agent(); session != "" {
			sessions = append(sessions, session)
		}
	}
	seen := make([]map[string]bool, len(readers))
	for index, reader := range readers {
		visible, unasked := s.ProjectVisibleSessions(ctx, q, sessions, reader)
		seen[index], failed = visible, append(failed, unasked)
	}
	return func(reason failureReason) bool {
		session, role := reason.agent()
		if session != "" {
			return slices.ContainsFunc(seen, func(visible map[string]bool) bool { return !visible[session] })
		}
		return reason.target == "" || slices.ContainsFunc(legionclaim.RoleProjects(role), func(project string) bool {
			return slices.ContainsFunc(readers, func(reader model.Viewer) bool { return !reader.Reads(project) })
		})
	}, errors.Join(failed...)
}

const hiddenReasonJSON = `"` + contracts.HiddenDeliveryCause + `"`

type failureReason struct {
	session, target, message string
	texts                    []jsonSpan
}

type jsonSpan struct{ start, end int }

func (reason failureReason) agent() (session, role string) {
	if reason.session != "" {
		return reason.session, ""
	}
	if session, direct := strings.CutPrefix(reason.target, "session:"); direct {
		return session, ""
	}
	if role, routed := strings.CutPrefix(reason.target, "role:"); routed {
		return "", role
	}
	return "", ""
}

func readMessageTargets(ctx context.Context, q core.Queryer, reasons []failureReason) error {
	var messages []string
	for _, reason := range reasons {
		if reason.session == "" && reason.target == "" {
			messages = append(messages, reason.message)
		}
	}
	if len(messages) == 0 {
		return nil
	}
	rows, err := q.Query(ctx, `select id::text, coalesce(target, '') from messages where id = any($1::text[]::uuid[])`, messages)
	if err != nil {
		return fmt.Errorf("read the targets of failed messages: %w", err)
	}
	defer rows.Close()
	targets := map[string]string{}
	for rows.Next() {
		var message, target string
		if err := rows.Scan(&message, &target); err != nil {
			return fmt.Errorf("scan the target of a failed message: %w", err)
		}
		targets[message] = target
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate the targets of failed messages: %w", err)
	}
	for index, reason := range reasons {
		if reason.target == "" {
			reasons[index].target = targets[reason.message]
		}
	}
	return nil
}

func failureReasonsOf(answer []byte) ([]failureReason, error) {
	if !bytes.Contains(answer, []byte(`error"`)) {
		return nil, nil
	}
	reader := failureReader{decoder: jsontext.NewDecoder(bytes.NewBuffer(answer),
		jsontext.AllowDuplicateNames(true), jsontext.AllowInvalidUTF8(true))}
	err := reader.value()
	return reader.reasons, err
}

type failureReader struct {
	decoder *jsontext.Decoder
	reasons []failureReason
}

func (r *failureReader) value() error {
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

func (r *failureReader) object() error {
	if _, err := r.decoder.ReadToken(); err != nil {
		return err
	}
	var own failureReason
	var id string
	attempt, envelope, inside := false, false, len(r.reasons)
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
		case "id":
			id, err = r.text()
		case "message_id":
			own.message, err = r.text()
		case "session_id":
			own.session, err = r.text()
		case "target":
			own.target, err = r.text()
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
	for index := inside; index < len(r.reasons); index++ {
		if reason := &r.reasons[index]; reason.target == "" && reason.message == id {
			reason.target = own.target
		}
	}
	if attempt && envelope && len(own.texts) != 0 {
		r.reasons = append(r.reasons, own)
	}
	return nil
}

func (r *failureReader) text() (string, error) {
	if r.decoder.PeekKind() != '"' {
		return "", r.value()
	}
	token, err := r.decoder.ReadToken()
	if err != nil {
		return "", err
	}
	return token.String(), nil
}

func (r *failureReader) reason(of *failureReason) error {
	if r.decoder.PeekKind() != '"' {
		return r.value()
	}
	text, err := r.decoder.ReadValue()
	if err != nil {
		return err
	}
	if len(text) > len(`""`) && string(text) != hiddenReasonJSON {
		end := int(r.decoder.InputOffset())
		of.texts = append(of.texts, jsonSpan{start: end - len(text), end: end})
	}
	return nil
}
