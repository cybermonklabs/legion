package core

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// decodeOptionalJSON decodes the request body into dst when the request carries one, so a route
// whose body is optional (a cookie caller sends none; a bearer names its session in `actor`)
// accepts both. It writes the decode error and returns false on a malformed body.
func (s *Server) DecodeOptionalJSON(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.ContentLength == 0 {
		return true
	}
	if err := DecodeJSON(r, dst); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	return true
}

type MaxBytesDiscarder struct{}

func (MaxBytesDiscarder) Header() http.Header { return nil }

func (MaxBytesDiscarder) Write(value []byte) (int, error) { return len(value), nil }

func (MaxBytesDiscarder) WriteHeader(int) {}

// actorInput is the body of every route whose only input is who acts.
type ActorInput struct {
	Actor *model.Actor `json:"actor"`
}

func DecodeJSON(r *http.Request, value any) error {
	return DecodeJSONWithin(r, value, MaxJSONRequestBytes, ErrJSONTooLarge)
}

// DecodeJSONWithin is DecodeJSON for a route whose body has a limit of its own (routeRow.BodyLimit): a body
// past limit bytes is tooLarge, the 413 that route answers one with.
func DecodeJSONWithin(r *http.Request, value any, limit int64, tooLarge *apicode.Refused) error {
	body, err := ReadJSONBody(r, value, limit, tooLarge)
	if err != nil {
		return err
	}
	LogUndeclaredMembers(r, value, body)
	return nil
}

// DecodeJSONBody is DecodeJSON for a route that reads its body's bytes again for what the decoded
// value cannot say, such as whether a member was there at all (ReplaceFieldsRefusal); it answers
// them. packages/pi-legion/scripts/skill-scenarios finds it by this name.
func DecodeJSONBody(r *http.Request, value any) ([]byte, error) {
	body, err := ReadJSONBody(r, value, MaxJSONRequestBytes, ErrJSONTooLarge)
	if err != nil {
		return nil, err
	}
	LogUndeclaredMembers(r, value, body)
	return body, nil
}

// readJSONBody decodes r's body, at most limit bytes of it, into value and returns the bytes it
// read, for the caller to judge the members value does not declare by. A body past limit is
// tooLarge, the 413 the route answers one with. Once readJSONBodyAllowingNUL has decoded and
// checked the body, an issue write's dependency list included, unstorableJSON refuses a U+0000
// in any string.
func ReadJSONBody(r *http.Request, value any, limit int64, tooLarge *apicode.Refused) ([]byte, error) {
	body, err := ReadJSONBodyAllowingNUL(r, value, limit, tooLarge)
	if err != nil {
		return nil, err
	}
	if refusal := UnstorableJSON("", body); refusal != nil {
		return nil, refusal
	}
	return body, nil
}

// readJSONBodyAllowingNUL is readJSONBody without its refusal of U+0000, for the routes that
// check what their body carries as another route checks it, under that route's name for it: the
// markdown round trips of both versions (decodeRoundTrip at /api/v1, and at /api/v2 the decoder,
// since both rows' bodies say TextChecked), the inline one refusing its text's U+0000 as the
// upload refuses its content's (postMarkdownRoundTrip) and the file one its bytes' as the upload
// refuses its file part's (DocumentTextRefusal). Each of the four ignores a U+0000 in a member its
// body does not declare. A body that checks its own members (routing.JSONBodyValidator: an issue write's
// dependency list) checks them once its first JSON value decodes and before bytes after that value
// are refused, as the decode's own type faults are.
func ReadJSONBodyAllowingNUL(r *http.Request, value any, limit int64, tooLarge *apicode.Refused) ([]byte, error) {
	if refusal := JsonContentTypeRefusal(r); refusal != nil {
		return nil, refusal
	}
	r.Body = http.MaxBytesReader(MaxBytesDiscarder{}, r.Body, limit)
	body, err := DecodeJSONValue(r.Body, value, tooLarge)
	if _, unread := errors.AsType[BodyReadFailure](err); unread {
		return nil, UnreadableBody(r, err)
	}
	if err != nil {
		return nil, err
	}
	if err := CheckCommentAfterBody(r); err != nil {
		return nil, err
	}
	return body, nil
}

func DecodeJSONValue(body io.Reader, value any, tooLarge *apicode.Refused) ([]byte, error) {
	read, decoder, err := ReadWholeJSON(body)
	if _, tooLong := errors.AsType[*http.MaxBytesError](err); tooLong {
		return nil, tooLarge
	}
	if _, unread := errors.AsType[BodyReadFailure](err); unread {
		return nil, err
	}
	if err != nil {
		return nil, InvalidJSONBody(err)
	}
	if err := decoder.Decode(value); err != nil {
		if naming, ok := value.(routing.JSONFaultNamer); ok {
			err = naming.FirstJSONFault(read, err)
		}
		return nil, InvalidJSONBody(err)
	}
	if checked, ok := value.(routing.JSONBodyValidator); ok {
		if err := checked.ValidateJSONBody(read); err != nil {
			return nil, err
		}
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, Errorf(apicode.InvalidJSON, "request body must contain one JSON value")
	}
	return read, nil
}

// ReadWholeJSON reads body to its end before any of it is decoded, since a request waits for room
// for a large body at the body's end (LargeBodies). A body past its limit, one the server refused, or
// one whose read failed on a route in the problem form (BodyReadFailure) is not decoded. The decoder
// of a body that another error cut meets that error where the bytes end.
func ReadWholeJSON(body io.Reader) (read []byte, decoder *json.Decoder, err error) {
	read, err = io.ReadAll(body)
	_, tooLong := errors.AsType[*http.MaxBytesError](err)
	_, unread := errors.AsType[BodyReadFailure](err)
	if tooLong || unread || BodyRefused(err) {
		return nil, nil, err
	}
	return read, json.NewDecoder(io.MultiReader(bytes.NewReader(read), endsWith{err})), nil
}

type endsWith struct{ err error }

func (e endsWith) Read([]byte) (int, error) { return 0, cmp.Or(e.err, io.EOF) }

// ReadPastForm reads what follows a form's last boundary, as ReadWholeJSON reads a body to its end.
// A connection that breaks there doesn't fail it, since the form is whole. A body past its limit
// does, and so does a refused one.
func ReadPastForm(body io.Reader) error {
	_, err := io.Copy(io.Discard, body)
	if tooLong, ok := errors.AsType[*http.MaxBytesError](err); ok {
		return tooLong
	}
	if BodyRefused(err) {
		return err
	}
	return nil
}

func InvalidJSONBody(err error) error {
	return Errorf(apicode.InvalidJSON, "invalid JSON body: %s", JSONFaultText(err))
}

// WriteTreesJSON answers r with body, a list whose texts carry display trees where r asked for them.
// With trees the body goes out as it is encoded, since one text can repeat its tree in every row and
// the whole answer is then many times the size of what the server read. It goes out under a 200 that
// is already sent, so a body that fails on the way ends the connection instead of passing for whole.
func WriteTreesJSON(w http.ResponseWriter, r *http.Request, body any) {
	if !texttrees.Wanted(r) {
		routing.WriteJSON(w, http.StatusOK, body)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusOK)
	err := encodeJSONLine(w, body)
	if err == nil {
		return
	}
	if r.Context().Err() == nil || !accesslog.MarkClosedByClient(w) {
		accesslog.NoteStreamEnd(r.Context(), accesslog.StreamEndWrite)
		slog.Warn("dispatch: an answer with trees ended before its last byte", "error", err)
	}
	panic(http.ErrAbortHandler)
}

type ErrorBody = refusalform.ErrorBody

// writeError is the error writer of both API versions: it answers code in the refusal form of the
// request's route (RequestRefusalForm), with its v1 name and status on a /api/v1 route and its v2
// ones on a /api/v2 route, as {code, error} or as a problem. A code the
// version does not answer - the zero Code, a code of the other version alone, or a code whose
// status is the call's (writeErrorAt) - is the server's own mistake, answered 500 INTERNAL
// with the site that wrote it logged (apirefusal.RenderCode). So a v2-only code written on a
// /api/v1 route answers 500: a handler or helper both versions share must never return or write a
// v2-only code (one /api/v1 alone answers likewise on /api/v2); a refusal only /api/v2 gives is
// decided on a path only /api/v2 takes. Where the Legion fence refused a transaction of the
// request's write (FenceRefusal), it answers that refusal in place of any other code.
func WriteError(w http.ResponseWriter, r *http.Request, code apicode.Code, message string) {
	if writeFenceRefusal(w, r, code) {
		return
	}
	apirefusal.Write(w, r, RequestRefusalForm(r), code, message)
}

// writeErrorAt is writeError for a code whose status is the call's (apicode.AnswerNotKept takes
// the status of the first answer a keyed write could not keep): it answers that code at status,
// and any other code as writeError answers a code the version does not answer.
func writeErrorAt(w http.ResponseWriter, r *http.Request, code apicode.Code, status int, message string) {
	if writeFenceRefusal(w, r, code) {
		return
	}
	apirefusal.WriteAt(w, r, RequestRefusalForm(r), code, status, message)
}

func WriteBody(w http.ResponseWriter, r *http.Request, code apicode.Code, callStatus int, build func(name string) any) {
	if writeFenceRefusal(w, r, code) {
		return
	}
	apirefusal.WriteBody(w, r, RequestRefusalForm(r), code, callStatus, build)
}

func EncodeJSON(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode JSON: %w", err)
	}
	return data, nil
}
