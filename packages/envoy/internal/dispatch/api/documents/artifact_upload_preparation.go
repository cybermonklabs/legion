package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// RepeatedUploadActor reads the actor that an upload's body names, and keeps none of its file. It leaves in r a parsed
// form that holds the actor alone, so a caller whose r is read again as the upload passes a copy of it.
func RepeatedUploadActor(r *http.Request, media core.ArtifactUploadMedia) (*model.Actor, error) {
	if media.Refusal != nil {
		return nil, media.Refusal
	}
	if media.RequestType == "application/json" {
		body, _, err := core.ReadJSONArtifactUpload(r.Body)
		return body.Actor, err
	}
	queryErr := r.ParseForm()
	unstorable, err := readMultipartActor(r)
	if err != nil {
		return nil, core.MultipartArtifactUploadError(err)
	}
	if unstorable != nil {
		if queryErr != nil {
			return nil, core.MultipartArtifactUploadError(queryErr)
		}
		return nil, unstorable
	}
	actor, err := core.MultipartJSONField[model.Actor](r, "actor")
	if err != nil && queryErr != nil {
		return nil, core.MultipartArtifactUploadError(queryErr)
	}
	return actor, err
}
