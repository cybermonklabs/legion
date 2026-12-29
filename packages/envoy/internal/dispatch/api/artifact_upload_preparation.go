package api

import (
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/errorlines"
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

type artifactUploadMedia struct {
	requestType string
	parameters  map[string]string
	refusal     *apiError
}

func artifactUploadMediaType(r *http.Request) artifactUploadMedia {
	requestType, parameters, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return artifactUploadMedia{refusal: errorf(apicode.ArtifactInput, "invalid artifact input type")}
	}
	if requestType != "application/json" && requestType != "multipart/form-data" {
		return artifactUploadMedia{refusal: errorf(apicode.ArtifactInput, "artifact input must be JSON or multipart")}
	}
	return artifactUploadMedia{requestType: requestType, parameters: parameters}
}

func (s *server) prepareArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *artifactUploadPreparation, media artifactUploadMedia) {
	r.Body = http.MaxBytesReader(w, r.Body, keyedBodyMax)
	if media.refusal != nil {
		prepared.err = media.refusal
		return
	}
	switch media.requestType {
	case "application/json":
		prepared.input, prepared.actorRead, prepared.err = s.jsonArtifactUpload(r)
	case "multipart/form-data":
		prepared.input, prepared.file, prepared.actorRead, prepared.err = s.multipartArtifactUpload(r)
		prepared.form = r.MultipartForm
	}
	if prepared.err != nil {
		prepared.close(r.Context())
	}
}

func (s *server) readPreparedArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *artifactUploadPreparation) (artifactUploadInput, bool) {
	defer prepared.close(r.Context())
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

func repeatedUploadActor(r *http.Request, media artifactUploadMedia) (*model.Actor, error) {
	if media.refusal != nil {
		return nil, media.refusal
	}
	if media.requestType == "application/json" {
		body, _, err := readJSONArtifactUpload(r.Body)
		return body.Actor, err
	}
	queryErr := r.ParseForm()
	unstorable, err := readMultipartActor(r, media.parameters)
	if err != nil {
		return nil, multipartArtifactUploadError(err)
	}
	if unstorable != nil {
		if queryErr != nil {
			return nil, multipartArtifactUploadError(queryErr)
		}
		return nil, unstorable
	}
	actor, err := multipartJSONField[model.Actor](r, "actor")
	if err != nil && queryErr != nil {
		return nil, multipartArtifactUploadError(queryErr)
	}
	return actor, err
}

func (prepared *artifactUploadPreparation) close(ctx context.Context) {
	if prepared.file != nil {
		_ = prepared.file.Close()
		prepared.file = nil
	}
	if prepared.form != nil {
		if err := prepared.form.RemoveAll(); err != nil {
			errorlines.Logger(ctx, nil).Error("dispatch: remove a multipart upload's spooled files", "error", err)
		}
		prepared.form = nil
	}
}
