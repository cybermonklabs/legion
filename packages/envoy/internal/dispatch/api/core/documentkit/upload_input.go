package documentkit

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"mime"
	"mime/multipart"
	"net/http"
	"path"
	"strings"

	"github.com/sjawhar/envoy/dispatchwire/documents"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/apiform"
	"github.com/sjawhar/envoy/internal/dispatch/text"
)

type ArtifactUploadInput struct {
	Name         string                  `json:"-" dispatch:"private"`
	Content      []byte                  `json:"-" dispatch:"private"`
	Precondition *model.EditPrecondition `json:"-" dispatch:"private"`
	DeleteCount  *int64                  `json:"-" dispatch:"private"`
	ContentType  string                  `json:"-" dispatch:"private"`
	Summary      string                  `json:"-" dispatch:"private"`
	Supplied     *model.Actor            `json:"-" dispatch:"private"`
	Blank        bool                    `json:"-" dispatch:"private"`
	File         bool                    `json:"-" dispatch:"private"`
	FilePicker   bool                    `json:"-" dispatch:"private"`
	NeedsToken   bool                    `json:"-" dispatch:"private"`
	FreeName     bool                    `json:"-" dispatch:"private"`
	Sender       model.Actor             `json:"-" dispatch:"private"`
}

type JsonArtifactUpload struct {
	documents.ArtifactUpload
	Primary      json.RawMessage         `json:"primary"`
	Summary      string                  `json:"summary"`
	Actor        *model.Actor            `json:"actor"`
	Precondition *model.EditPrecondition `json:"precondition"`
	DeleteCount  *int64                  `json:"delete_count" minimum:"0" description:"The document's count of deletes (the delete_count its text read answers) the content was made at; absent is 0. An upload over a document is refused 409 DOCUMENT_DELETED_SINCE_READ when made at a count below the document's, and 400 DELETE_COUNT_NOT_READ when it names a count above it, which no read printed. From a page of an earlier build, either is refused 409 EARLIER_PAGE_REFUSED. No refusal stores anything."`
}

var errMarkdownDocumentTooLarge = core.Errorf(apicode.CapExceededTooLarge, "%s", contracts.MarkdownDocumentTooLarge)

func DocumentTextRefusal[T string | []byte](content T, file bool) error {
	if len(content) > core.MaxDocumentMarkdownBytes {
		return errMarkdownDocumentTooLarge
	}
	if file {
		if refusal := unstorableDocumentText("file", content); refusal != nil {
			return refusal
		}
	}
	return nil
}

func unstorableDocumentText[T string | []byte](field string, content T) *apicode.Refused {
	if raw, isBytes := any(content).([]byte); isBytes && text.StorableBytes(raw) {
		return nil
	}
	return core.UnstorableText(field, field, string(content))
}

func (s *Server) jsonArtifactUpload(r *http.Request) (input ArtifactUploadInput, actorRead bool, err error) {
	body, read, err := ReadJSONArtifactUpload(r.Body)
	if err != nil {
		return ArtifactUploadInput{}, false, err
	}
	core.LogUndeclaredMembers(r, &body, read)
	apiform.WarnLoneCR(r.Context(), "name", body.Name)
	input, err = JsonUploadInput(body)
	input.Supplied = body.Actor
	return input, true, err
}

func ReadJSONArtifactUpload(source io.Reader) (body JsonArtifactUpload, raw []byte, err error) {
	read, decoder, err := core.ReadWholeJSON(source)
	if _, tooLong := errors.AsType[*http.MaxBytesError](err); tooLong {
		return body, nil, core.ErrUploadTooLarge
	}
	if err != nil {
		return body, nil, core.Errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	if err := decoder.Decode(&body); err != nil {
		return body, nil, core.Errorf(apicode.InvalidJSON, "invalid JSON body")
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return body, nil, core.Errorf(apicode.InvalidJSON, "request body must contain one JSON value")
	}
	if refusal := core.UnstorableJSON("", read); refusal != nil {
		return body, nil, refusal
	}
	return body, read, nil
}

func JsonUploadInput(body JsonArtifactUpload) (ArtifactUploadInput, error) {
	if body.Primary != nil {
		return ArtifactUploadInput{}, core.Errorf(apicode.ArtifactInput, "primary is fixed at issue creation")
	}
	blank := body.Content == nil || strings.TrimSpace(*body.Content) == ""
	var content []byte
	if body.Content != nil {
		content = []byte(*body.Content)
	}
	return ArtifactUploadInput{
		Name:         strings.TrimSpace(body.Name),
		Content:      content,
		Precondition: body.Precondition,
		DeleteCount:  body.DeleteCount,
		ContentType:  "text/markdown; charset=utf-8",
		Summary:      strings.TrimSpace(body.Summary),
		Supplied:     body.Actor,
		Blank:        blank,
	}, nil
}

func MultipartJSONField[T any](r *http.Request, field string) (*T, error) {
	raw := r.FormValue(field)
	if raw == "" {
		return nil, nil
	}
	decoder := json.NewDecoder(strings.NewReader(raw))
	var read T
	if err := decoder.Decode(&read); err != nil {
		return nil, core.Errorf(apicode.InvalidJSON, "invalid multipart %s", field)
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		return nil, core.Errorf(apicode.InvalidJSON, "multipart %s must contain one JSON value", field)
	}
	if refusal := core.UnstorableJSON(field, []byte(raw)); refusal != nil {
		return nil, refusal
	}
	core.LogUndeclaredMembers(r, &read, []byte(raw))
	return &read, nil
}

func (s *Server) MultipartArtifactUpload(r *http.Request) (input ArtifactUploadInput, file multipart.File, actorRead bool, err error) {
	var queryErr error
	if r.Form == nil {
		queryErr = r.ParseForm()
	}
	if err := r.ParseMultipartForm(1 << 20); err != nil {
		return ArtifactUploadInput{}, nil, false, MultipartArtifactUploadError(err)
	}
	if err := core.ReadPastForm(r.Body); err != nil {
		return ArtifactUploadInput{}, nil, false, MultipartArtifactUploadError(err)
	}
	input, header, actorRead, err := multipartArtifactUploadInput(r, queryErr)
	if err != nil {
		return input, nil, actorRead, err
	}
	file, err = header.Open()
	if err != nil {
		return input, nil, actorRead, core.Errorf(apicode.InvalidArtifact, "artifact file is required")
	}
	return input, file, actorRead, nil
}

func MultipartArtifactUploadError(err error) error {
	var tooLarge *http.MaxBytesError
	var spool *fs.PathError
	switch {
	case errors.As(err, &tooLarge):
		return core.ErrUploadTooLarge
	case errors.Is(err, multipart.ErrMessageTooLarge):
		return core.Errorf(apicode.CapExceededTooLarge, "the upload's form fields are too large to read")
	case errors.As(err, &spool):
		return fmt.Errorf("spool multipart upload: %w", err)
	default:
		return core.Errorf(apicode.ArtifactInput, "invalid multipart body: %s", err.Error())
	}
}

func multipartArtifactUploadInput(r *http.Request, queryErr error) (input ArtifactUploadInput, header *multipart.FileHeader, actorRead bool, err error) {
	unstorable := UnstorableForm(r.MultipartForm.Value)
	if unstorable == nil {
		input.Supplied, err = MultipartJSONField[model.Actor](r, "actor")
		actorRead = err == nil
	}
	switch {
	case queryErr != nil:
		return input, nil, actorRead, MultipartArtifactUploadError(queryErr)
	case unstorable != nil:
		return input, nil, false, unstorable
	case err != nil:
		return input, nil, false, err
	}
	if _, exists := r.MultipartForm.Value["primary"]; exists {
		return input, nil, true, core.Errorf(apicode.ArtifactInput, "primary is fixed at issue creation")
	}
	precondition, err := MultipartJSONField[model.EditPrecondition](r, "precondition")
	if err != nil {
		return input, nil, true, err
	}
	deleteCount, err := MultipartJSONField[int64](r, "delete_count")
	if err != nil {
		return input, nil, true, err
	}
	sentName := r.FormValue("name")
	apiform.WarnLoneCR(r.Context(), "name", sentName)
	name := strings.TrimSpace(sentName)
	files := r.MultipartForm.File["file"]
	if len(r.MultipartForm.Value["content"]) > 0 {
		return input, nil, true, core.Errorf(apicode.ArtifactInput, "provide either a file or inline JSON content")
	}
	if len(files) == 0 {
		return input, nil, true, core.Errorf(apicode.InvalidArtifact, "artifact file is required")
	}
	header = files[0]
	contentType := UploadContentType(header.Header.Get("Content-Type"), name)
	return ArtifactUploadInput{
		Name:         name,
		Precondition: precondition,
		DeleteCount:  deleteCount,
		ContentType:  contentType,
		Summary:      strings.TrimSpace(r.FormValue("summary")),
		Supplied:     input.Supplied,
		File:         true,
		FilePicker:   core.MarksFilePicker(r.MultipartForm),
	}, header, true, nil
}

func UploadContentType(declared, name string) string {
	if declared == "" {
		declared = mime.TypeByExtension(path.Ext(name))
	}
	return cmp.Or(declared, "application/octet-stream")
}
