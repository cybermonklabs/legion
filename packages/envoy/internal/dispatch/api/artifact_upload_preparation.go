package api

import (
	"encoding/json"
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
	actorRead bool
	err       error
}

func preparedArtifactUpload(r *http.Request) *artifactUploadPreparation {
	prepared, _ := r.Context().Value(artifactUploadPreparationKey{}).(*artifactUploadPreparation)
	return prepared
}

func (s *server) prepareArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *artifactUploadPreparation) {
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

func repeatedUploadActor(r *http.Request) (*model.Actor, error) {
	if mediaType, _, _ := mime.ParseMediaType(r.Header.Get("Content-Type")); mediaType == "application/json" {
		var body struct {
			Actor *model.Actor `json:"actor"`
		}
		decoder := json.NewDecoder(r.Body)
		if err := decoder.Decode(&body); err != nil {
			return nil, errorf(apicode.InvalidJSON, "invalid JSON body")
		}
		if err := decoder.Decode(&struct{}{}); err != io.EOF {
			return nil, errorf(apicode.InvalidJSON, "request body must contain one JSON value")
		}
		return body.Actor, nil
	}
	_ = r.ParseForm()
	if err := readMultipartActor(r); err != nil {
		return nil, multipartArtifactUploadError(err)
	}
	return multipartJSONField[model.Actor](r, "actor")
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
