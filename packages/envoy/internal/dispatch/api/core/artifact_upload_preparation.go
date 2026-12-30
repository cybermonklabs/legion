package core

import (
	"context"
	"io"
	"mime"
	"mime/multipart"
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/platform/errorlines"
)

type ArtifactUploadPreparationKey struct{}

type ArtifactUploadPreparation struct {
	Input     artifactUploadInput `json:"-" dispatch:"private"`
	file      multipart.File
	form      *multipart.Form
	ActorRead bool  `json:"-" dispatch:"private"`
	Err       error `json:"-" dispatch:"private"`
}

func preparedArtifactUpload(r *http.Request) *ArtifactUploadPreparation {
	prepared, _ := r.Context().Value(ArtifactUploadPreparationKey{}).(*ArtifactUploadPreparation)
	return prepared
}

type ArtifactUploadMedia struct {
	RequestType string            `json:"-" dispatch:"private"`
	Parameters  map[string]string `json:"-" dispatch:"private"`
	Refusal     *ApiError         `json:"-" dispatch:"private"`
}

func ArtifactUploadMediaType(r *http.Request) ArtifactUploadMedia {
	requestType, parameters, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return ArtifactUploadMedia{Refusal: Errorf(apicode.ArtifactInput, "invalid artifact input type")}
	}
	if requestType != "application/json" && requestType != "multipart/form-data" {
		return ArtifactUploadMedia{Refusal: Errorf(apicode.ArtifactInput, "artifact input must be JSON or multipart")}
	}
	return ArtifactUploadMedia{RequestType: requestType, Parameters: parameters}
}

func (s *Server) PrepareArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *ArtifactUploadPreparation, media ArtifactUploadMedia) {
	r.Body = http.MaxBytesReader(w, r.Body, keyedBodyMax)
	if media.Refusal != nil {
		prepared.Err = media.Refusal
		return
	}
	switch media.RequestType {
	case "application/json":
		prepared.Input, prepared.ActorRead, prepared.Err = s.jsonArtifactUpload(r)
	case "multipart/form-data":
		prepared.Input, prepared.file, prepared.ActorRead, prepared.Err = s.MultipartArtifactUpload(r)
		prepared.form = r.MultipartForm
	}
	if prepared.Err != nil {
		prepared.Close(r.Context())
	}
}

func (s *Server) readPreparedArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *ArtifactUploadPreparation) (artifactUploadInput, bool) {
	defer prepared.Close(r.Context())
	if prepared.file != nil {
		content, err := io.ReadAll(io.LimitReader(prepared.file, maxArtifactBlobSize+1))
		_ = prepared.file.Close()
		prepared.file = nil
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return artifactUploadInput{}, false
		}
		prepared.Input.content = content
	}
	return prepared.Input, true
}

func (prepared *ArtifactUploadPreparation) Close(ctx context.Context) {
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
