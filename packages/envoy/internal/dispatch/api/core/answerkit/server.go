package answerkit

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"regexp"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/wirekit"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/itemblocks"
	"github.com/sjawhar/envoy/internal/dispatch/platform/refusalform"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
	"github.com/sjawhar/envoy/internal/dispatch/versions"
)

var ProjectKeyPattern = regexp.MustCompile(contracts.ProjectKeyPattern)

// projectKeyProblem is every route's refusal of a value that is not a project key: the field it
// came in and the rule, worded once in contracts (PROJECT_KEY_RULE) so the dispatch command and
// the server say the same thing.
func ProjectKeyProblem(field, value string) string {
	return fmt.Sprintf("%s %q is not a project key: %s", field, value, contracts.ProjectKeyRule)
}

func InputErrorf(input string, code apicode.Code, format string, args ...any) *apicode.Refused {
	return apicode.RefuseInput(input, code, format, args...)
}

// blockBoundError is what a route answers an itemblocks.Check with: nil where the body broke no
// rule, else the refusal the typed error words, under the code that rule is refused by. A bound
// broken (itemblocks.CapExceeded names the block, itemblocks.CountExceeded the count) carries
// CAP_EXCEEDED, the code every cap refusal carries; a body holding an ask block
// (itemblocks.DecisionBlock) carries DECISION_BLOCK_IN_BODY, since what it is refused for is
// what it holds rather than how long it is. Every route that checks a body calls this one
// helper, so a route added later cannot word the same refusal differently.
func BlockBoundError(err error) *apicode.Refused {
	if err == nil {
		return nil
	}
	var decision *itemblocks.DecisionBlock
	if errors.As(err, &decision) {
		return wirekit.Errorf(apicode.DecisionBlockInBody, "%s", err)
	}
	return wirekit.Errorf(apicode.CapExceeded, "%s", err)
}

type MaxBytesDiscarder struct{}

func (MaxBytesDiscarder) Header() http.Header { return nil }

func (MaxBytesDiscarder) Write(value []byte) (int, error) { return len(value), nil }

func (MaxBytesDiscarder) WriteHeader(int) {}

func DecodeJSONValue(body io.Reader, value any, tooLarge *apicode.Refused) ([]byte, error) {
	read, decoder, err := ReadWholeJSON(body)
	if _, tooLong := errors.AsType[*http.MaxBytesError](err); tooLong {
		return nil, tooLarge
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
		return nil, wirekit.Errorf(apicode.InvalidJSON, "request body must contain one JSON value")
	}
	return read, nil
}

// ReadWholeJSON reads body to its end before any of it is decoded, since a request waits for room
// for a large body at the body's end (LargeBodies). A body past its limit, or one the server refused,
// is not decoded. The decoder of a body that another error cut meets that error where the bytes end.
func ReadWholeJSON(body io.Reader) (read []byte, decoder *json.Decoder, err error) {
	read, err = io.ReadAll(body)
	if _, tooLong := errors.AsType[*http.MaxBytesError](err); tooLong || wirekit.BodyRefused(err) {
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
	if wirekit.BodyRefused(err) {
		return err
	}
	return nil
}

func InvalidJSONBody(err error) error {
	return wirekit.Errorf(apicode.InvalidJSON, "invalid JSON body: %s", wirekit.JSONFaultText(err))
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
	err := wirekit.EncodeJSONLine(w, body)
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

func EncodeJSON(value any) ([]byte, error) {
	data, err := json.Marshal(value)
	if err != nil {
		return nil, fmt.Errorf("encode JSON: %w", err)
	}
	return data, nil
}

// transactionVersionMarkdown is the markdown of version number of artifactID as tx sees it once its
// queue has run: the ledger's, when it is the version this transaction queued
// (docs.Ledger.PendingVersionMarkdown), else the stored row's text (versions.Text), the empty text
// for a stored file version, which holds no markdown. False when neither holds it.
func TransactionVersionMarkdown(ctx context.Context, tx pgx.Tx, ledger *docs.Ledger, artifactID string, number int) (string, bool, error) {
	if markdown, pending := ledger.PendingVersionMarkdown(artifactID, number); pending {
		return markdown, true, nil
	}
	stored, err := versions.Text(ctx, tx, artifactID, number)
	if errors.Is(err, pgx.ErrNoRows) {
		return "", false, nil
	}
	return stored.Text, err == nil, err
}
