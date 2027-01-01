package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"io"
)

// RepeatedUploadActor reads the actor that an upload's body names, and keeps none of its file. It leaves in r a parsed
// form that holds the actor alone, so a caller whose r is read again as the upload passes a copy of it.
func RepeatedUploadActor(r *http.Request, media documentkit.ArtifactUploadMedia) (*model.Actor, error) {
	if media.Refusal != nil {
		return nil, media.Refusal
	}
	if media.RequestType == "application/json" {
		body, _, err := documentkit.ReadJSONArtifactUpload(r.Body)
		return body.Actor, err
	}
	queryErr := r.ParseForm()
	unstorable, err := readMultipartActor(r)
	if err != nil {
		return nil, documentkit.MultipartArtifactUploadError(err)
	}
	if unstorable != nil {
		if queryErr != nil {
			return nil, documentkit.MultipartArtifactUploadError(queryErr)
		}
		return nil, unstorable
	}
	actor, err := documentkit.MultipartJSONField[model.Actor](r, "actor")
	if err != nil && queryErr != nil {
		return nil, documentkit.MultipartArtifactUploadError(queryErr)
	}
	return actor, err
}

func preparedArtifactUpload(r *http.Request) *documentkit.ArtifactUploadPreparation {
	prepared, _ := r.Context().Value(documentkit.ArtifactUploadPreparationKey{}).(*documentkit.ArtifactUploadPreparation)
	return prepared
}

func (s *Server) readPreparedArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *documentkit.ArtifactUploadPreparation) (documentkit.ArtifactUploadInput, bool) {
	defer prepared.Close()
	if prepared.File != nil {
		content, err := io.ReadAll(io.LimitReader(prepared.File, core.MaxArtifactBlobSize+1))
		_ = prepared.File.Close()
		prepared.File = nil
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return documentkit.ArtifactUploadInput{}, false
		}
		prepared.Input.Content = content
	}
	return prepared.Input, true
}
