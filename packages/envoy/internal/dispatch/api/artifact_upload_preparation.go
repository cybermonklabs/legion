package api

import (
	"fmt"
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

type artifactUploadPreparationKey struct{}

type artifactUploadPreparation struct {
	input   artifactUploadInput
	file    multipart.File
	form    *multipart.Form
	parsed  bool
	err     error
	raw     *keyedBody
	readErr error
	digest  string
}

func preparedArtifactUpload(r *http.Request) *artifactUploadPreparation {
	prepared, _ := r.Context().Value(artifactUploadPreparationKey{}).(*artifactUploadPreparation)
	return prepared
}

func (s *server) prepareArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *artifactUploadPreparation) {
	prepared.parsed = true
	r.Body = http.MaxBytesReader(w, r.Body, keyedBodyMax)
	requestType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		prepared.err = errorf(apicode.ArtifactInput, "invalid artifact input type")
		return
	}
	switch requestType {
	case "application/json":
		prepared.input, prepared.err = s.jsonArtifactUpload(r)
	case "multipart/form-data":
		prepared.input, prepared.file, prepared.err = s.multipartArtifactUpload(r)
		prepared.form = r.MultipartForm
	default:
		prepared.err = errorf(apicode.ArtifactInput, "artifact input must be JSON or multipart")
	}
}

func (s *server) readPreparedArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *artifactUploadPreparation) (artifactUploadInput, bool) {
	defer prepared.closeForm()
	if prepared.file != nil {
		content, err := io.ReadAll(io.LimitReader(prepared.file, maxArtifactBlobSize+1))
		_ = prepared.file.Close()
		prepared.file = nil
		if err != nil {
			s.writeHandlerError(w, r, err)
			return artifactUploadInput{}, false
		}
		prepared.input.content = content
	}
	return prepared.input, true
}

func (prepared *artifactUploadPreparation) restoreBody(r *http.Request) error {
	body, err := prepared.raw.reader()
	if err != nil {
		return fmt.Errorf("reread an upload's body: %w", err)
	}
	if prepared.readErr != nil {
		body = io.MultiReader(body, uploadReadError{prepared.readErr})
	}
	r.Body = io.NopCloser(body)
	return nil
}

func (prepared *artifactUploadPreparation) closeForm() {
	if prepared.file != nil {
		_ = prepared.file.Close()
		prepared.file = nil
	}
	if prepared.form != nil {
		if err := prepared.form.RemoveAll(); err != nil {
			slog.Error("dispatch: remove a multipart upload's spooled files", "error", err)
		}
		prepared.form = nil
	}
}

func (prepared *artifactUploadPreparation) close() {
	prepared.closeForm()
	prepared.raw.close()
}

type uploadReadError struct{ err error }

func (read uploadReadError) Read([]byte) (int, error) { return 0, read.err }
