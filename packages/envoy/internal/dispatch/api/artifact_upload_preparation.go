package api

import (
	"io"
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

type artifactUploadPreparationKey struct{}

type artifactUploadPreparation struct {
	input     artifactUploadInput
	file      multipart.File
	form      *multipart.Form
	parsed    bool
	actorRead bool
	err       error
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
		prepared.input, prepared.actorRead, prepared.err = s.jsonArtifactUpload(r)
	case "multipart/form-data":
		prepared.input, prepared.file, prepared.actorRead, prepared.err = s.multipartArtifactUpload(r)
		prepared.form = r.MultipartForm
	default:
		prepared.err = errorf(apicode.ArtifactInput, "artifact input must be JSON or multipart")
	}
	if prepared.err != nil {
		prepared.close()
	}
}

func (s *server) readPreparedArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *artifactUploadPreparation) (artifactUploadInput, bool) {
	defer prepared.close()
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

func (s *server) inspectArtifactUpload(r *http.Request) (supplied *model.Actor, actorRead bool, err error) {
	r.Body = http.MaxBytesReader(maxBytesDiscarder{}, r.Body, keyedBodyMax)
	requestType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return nil, false, errorf(apicode.ArtifactInput, "invalid artifact input type")
	}
	var input artifactUploadInput
	switch requestType {
	case "application/json":
		input, actorRead, err = s.jsonArtifactUpload(r)
	case "multipart/form-data":
		var queryErr error
		if r.Form == nil {
			queryErr = r.ParseForm()
		}
		if err := discardMultipartFiles(r); err != nil {
			return nil, false, multipartArtifactUploadError(err)
		}
		input, _, actorRead, err = multipartArtifactUploadInput(r, queryErr)
	default:
		err = errorf(apicode.ArtifactInput, "artifact input must be JSON or multipart")
	}
	return input.supplied, actorRead, err
}

func (prepared *artifactUploadPreparation) close() {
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
