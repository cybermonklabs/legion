package api

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json/jsontext"
	"errors"
	"fmt"
	"log/slog"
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
	"github.com/sjawhar/envoy/internal/legionclaim"
)

func answersDeliveries(route core.ApiRoute) bool {
	shape := route.ShapeForAPI()
	reached := map[reflect.Type]bool{}
	for _, answer := range append([]core.RouteAnswer{{Body: shape.Response}}, shape.Also...) {
		if answer.Body != nil {
			openAPIReach(reflect.TypeOf(answer.Body), reached, nil)
		}
	}
	return reached[reflect.TypeFor[model.CommentDelivery]()] || reached[reflect.TypeFor[model.MessageDelivery]()] ||
		reached[reflect.TypeFor[core.AcceptedDelivery]()]
}

func (s *server) hideFailureReasons(_ core.ApiRoute, next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		if viewer, held := core.ViewerFrom(r.Context()); held && access.SeesEveryRow(viewer) {
			next(w, r)
			return
		}
		asked := r.WithContext(r.Context())
		asked.Header = r.Header.Clone()
		asked.Header.Del("Accept-Encoding")
		asked.Header.Del("If-None-Match")
		if tags := tagsWithoutReasons(r.Header.Values("If-None-Match")); len(tags) != 0 {
			asked.Header.Set("If-None-Match", strings.Join(tags, ", "))
		}
		answer := &reasonedAnswer{ResponseWriter: w}
		next(answer, asked)
		answer.finish(s, r)
	}
}

const noReasonTagEnd = `.no-reasons"`

func tagsWithoutReasons(values []string) []string {
	var tags []string
	for _, value := range values {
		for tag := range strings.SplitSeq(value, ",") {
			tag = strings.TrimSpace(tag)
			if inner, marked := strings.CutSuffix(tag, noReasonTagEnd); marked {
				tag = inner + `"`
			} else if tag != "*" {
				continue
			}
			tags = append(tags, tag)
		}
	}
	return tags
}

func markTagWithoutReasons(header http.Header) {
	if tag := header.Get("ETag"); tag != "" {
		header.Set("ETag", strings.TrimSuffix(tag, `"`)+noReasonTagEnd)
	}
}

type reasonedAnswer struct {
	http.ResponseWriter
	status  int
	holding bool
	held    bytes.Buffer
}

func (a *reasonedAnswer) Unwrap() http.ResponseWriter { return a.ResponseWriter }

func (a *reasonedAnswer) WriteHeader(status int) {
	if a.holding {
		return
	}
	if status >= http.StatusOK && a.status == 0 {
		a.status = status
		if a.holding = status < http.StatusMultipleChoices && answersJSON(a.Header()); a.holding {
			return
		}
		markTagWithoutReasons(a.Header())
	}
	a.ResponseWriter.WriteHeader(status)
}

func (a *reasonedAnswer) Write(body []byte) (int, error) {
	if a.status == 0 {
		a.WriteHeader(http.StatusOK)
	}
	if a.holding {
		return a.held.Write(body)
	}
	return a.ResponseWriter.Write(body)
}

func (a *reasonedAnswer) finish(s *server, r *http.Request) {
	if !a.holding {
		return
	}
	header := a.Header()
	body, judged, err := s.judgeFailureReasons(r, a.held.Bytes())
	if err != nil {
		header.Del("ETag")
		header.Del("Content-Length")
		s.WriteHandlerError(a.ResponseWriter, r, err)
		return
	}
	if !judged {
		markTagWithoutReasons(header)
	} else {
		header.Del("Content-Length")
		if header.Get("ETag") != "" {
			sum := sha256.Sum256(body)
			if core.AnswerNotModified(a.ResponseWriter, r, core.QuotedTag(sum[:])) {
				return
			}
		}
	}
	a.ResponseWriter.WriteHeader(a.status)
	if _, err := a.ResponseWriter.Write(body); err != nil {
		slog.Warn("dispatch: write json failed", "error", err)
	}
}

func (s *server) judgeFailureReasons(r *http.Request, answer []byte) (shown []byte, judged bool, err error) {
	reasons, err := failureReasonsOf(answer)
	if err != nil {
		return nil, false, fmt.Errorf("read the failed deliveries of an answer: %w", err)
	}
	if len(reasons) == 0 {
		return answer, false, nil
	}
	r, viewer, resolved, unread := s.RequestViewerOf(r)
	if unread == nil && (!resolved || access.SeesEveryRow(viewer)) {
		return answer, false, nil
	}
	ctx := asof.WithoutCut(r.Context())
	hides, unasked := s.hiddenReasons(ctx, viewer, reasons)
	if err := errors.Join(unread, unasked); err != nil {
		s.Log().WarnContext(ctx, "dispatch: an answer leaves without the reasons of failed deliveries, since it could not be read which agents its caller sees",
			append([]any{"operation", core.RouteName(ctx)}, apirefusal.LogFields(err)...)...)
	}
	kept := 0
	for _, reason := range reasons {
		if !hides(reason) {
			continue
		}
		for _, text := range reason.texts {
			shown = append(append(shown, answer[kept:text.start]...), hiddenReasonJSON...)
			kept = text.end
		}
	}
	return append(shown, answer[kept:]...), true, nil
}

func (s *server) hiddenReasons(ctx context.Context, viewer model.Viewer, reasons []failureReason) (func(failureReason) bool, error) {
	q := s.Database()
	untargeted := readMessageTargets(ctx, q, reasons)
	var sessions []string
	for _, reason := range reasons {
		if session, _ := reason.agent(); session != "" {
			sessions = append(sessions, session)
		}
	}
	seen, unasked := s.ProjectVisibleSessions(ctx, q, sessions, viewer)
	return func(reason failureReason) bool {
		session, role := reason.agent()
		if session != "" {
			return !seen[session]
		}
		return reason.target == "" || slices.ContainsFunc(legionclaim.RoleProjects(role), func(project string) bool { return !viewer.Reads(project) })
	}, errors.Join(untargeted, unasked)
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
