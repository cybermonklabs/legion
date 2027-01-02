package wirekit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"reflect"
	"runtime"
	"strconv"
	"strings"

	"github.com/jackc/pgerrcode"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type editPreconditionCurrent struct {
	Blocks   []model.EditBlockPrecondition `json:"blocks"`
	Document string                        `json:"document"`
	Version  *int                          `json:"version,omitempty"`
}

type EditPreconditionError struct {
	Code            string                           `json:"code"`
	Current         editPreconditionCurrent          `json:"current"`
	Error           string                           `json:"error"`
	Mismatches      []model.EditPreconditionMismatch `json:"mismatches"`
	UnguardedBlocks []model.EditBlockPrecondition    `json:"unguarded_blocks,omitempty"`
}

func EditPreconditionBody(failed *docs.ErrPreconditionFailed) EditPreconditionError {
	body := PreconditionBody(failed.CurrentDocument, failed.Mismatches, failed.Error())
	body.UnguardedBlocks = failed.Unguarded
	return body
}

func PreconditionBody(currentDocument string, mismatches []model.EditPreconditionMismatch, message string) EditPreconditionError {
	currentBlocks := make([]model.EditBlockPrecondition, 0)
	for _, mismatch := range mismatches {
		if mismatch.Scope == "block" && mismatch.Current != nil {
			currentBlocks = append(currentBlocks, model.EditBlockPrecondition{
				ID: mismatch.BlockID, Token: *mismatch.Current,
			})
		}
	}
	return EditPreconditionError{
		Current:    editPreconditionCurrent{Blocks: currentBlocks, Document: currentDocument},
		Error:      message,
		Mismatches: mismatches,
	}
}

type EditLostError struct {
	Code         string        `json:"code"`
	Error        string        `json:"error"`
	LostOps      *[]int        `json:"lost_ops,omitempty"`
	Participants []model.Actor `json:"participants"`
	Suggestion   *string       `json:"suggestion,omitempty"`
}

func DeletedPostError(kind refs.ItemKind) *apicode.Refused {
	return Errorf(apicode.PostDeleted, "this %s is deleted", kind)
}

func TooLongToIndex(err error) bool {
	state := store.ReadSQLState(err)
	return state.Is(pgerrcode.ProgramLimitExceeded) && strings.HasPrefix(state.PgError().Message, "index row ")
}

type LongValue struct {
	Name string       `json:"-" dispatch:"private"`
	Code apicode.Code `json:"-" dispatch:"private"`
}

func BodyField[T any](body any, name string) (value T) {
	if held := reflect.Indirect(reflect.ValueOf(body)); held.Kind() == reflect.Struct {
		if field := held.FieldByName(name); field.IsValid() {
			value, _ = field.Interface().(T)
		}
	}
	return value
}

// DependencyRefusal returns refusal, the answer to a request that err kept a dependency from serving, once warn has logged
// the failure. warn is nil at a site that logs none. Where err is the request's own client leaving (store.EndedByClient),
// nothing is logged and refusal carries err as its Cause: the client is sent the same answer, and the request's line says
// 499 (accesslog.ClosedByClient).
func DependencyRefusal(ctx context.Context, err error, refusal *apicode.Refused, warn func()) *apicode.Refused {
	if store.EndedByClient(ctx, err) {
		refusal.Cause = err
		return refusal
	}
	if warn != nil {
		warn()
	}
	return refusal
}

func HandlerSite(frame runtime.Frame) string {
	return frame.Function[strings.LastIndexByte(frame.Function, '/')+1:] + ":" + strconv.Itoa(frame.Line)
}

func RefusalWords[T error](err, sentinel error) (string, bool) {
	if !errors.Is(err, sentinel) {
		return "", false
	}
	var refusal T
	if errors.As(err, &refusal) {
		return refusal.Error(), true
	}
	return sentinel.Error(), true
}

type ErrorAnswer struct {
	Outer        http.ResponseWriter `json:"-" dispatch:"private"`
	HeaderForAPI http.Header         `json:"-" dispatch:"private"`
	Status       int                 `json:"-" dispatch:"private"`
	Body         bytes.Buffer        `json:"-" dispatch:"private"`
	Code         apicode.Code        `json:"-" dispatch:"private"`
	CallStatus   int                 `json:"-" dispatch:"private"`
	CallerLogs   bool                `json:"-" dispatch:"private"`
}

func CallerLogsFailure(w http.ResponseWriter) bool {
	answer, ok := w.(*ErrorAnswer)
	return ok && answer.CallerLogs
}

func (a *ErrorAnswer) Header() http.Header { return a.HeaderForAPI }

func (a *ErrorAnswer) Write(p []byte) (int, error) { return a.Body.Write(p) }

func (a *ErrorAnswer) WriteHeader(status int) { a.Status = status }

func (a *ErrorAnswer) RecordRefusalCode(code apicode.Code, callStatus int) {
	a.Code, a.CallStatus = code, callStatus
}

func (a *ErrorAnswer) Unwrap() http.ResponseWriter { return a.Outer }

type AmbiguousTargetError struct {
	Candidates []pmdoc.Candidate `json:"candidates"`
	Code       string            `json:"code"`
	Error      string            `json:"error"`
}

type AmbiguousIDError struct {
	Candidates []refs.Candidate `json:"candidates"`
	Code       string           `json:"code"`
	Error      string           `json:"error"`
}

func MissingPreconditionText(missing *docs.ErrPreconditionMissing) string {
	text := missing.Error() + " Read the document with dispatch doc-read or GET /api/v2/artifacts/{id}?include=text, check what the " +
		"operation removes, and send the edit again with the document token of that read in precondition.document."
	switch {
	case !missing.Tokenless:
		return text + " Or send in precondition.blocks the token of each block that the edit names, removes, rewrites or quotes text in, " +
			"once you have looked at that block's present text. GET /api/v2/artifacts/{id}?include=text,blocks gives the text and " +
			"these tokens in one read. dispatch doc-read --blocks gives the tokens with only the opening words of each block, so run " +
			"it first and dispatch doc-read, which gives the text, after it."
	case missing.Item != "":
		return text + " A list item has no token of its own."
	}
	return text + fmt.Sprintf(" Block %q has no token of its own.", missing.Block)
}

func UnreadableDocumentWords(err error) string {
	var newer *docs.NewerContentError
	var outside *docs.OutsideSchemaError
	if changing, ok := errors.AsType[*docs.ErrBlockChanging](err); ok {
		return changing.Error()
	}
	switch code, _ := docs.RefusalCode(err); {
	case code == apicode.DocNewerContent && errors.As(err, &newer):
		return newer.Error()
	case code == apicode.DocSchema && errors.As(err, &outside):
		return outside.Error()
	}
	for _, own := range []error{
		docs.ErrServiceUnavailable, docs.ErrDocumentUnloadable, docs.ErrDocNewerContent, docs.ErrDocSchema,
	} {
		if errors.Is(err, own) {
			return own.Error()
		}
	}
	return ""
}
