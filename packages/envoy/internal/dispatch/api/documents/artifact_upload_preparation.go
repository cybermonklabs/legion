package documents

import (
	"net/http"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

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
	if err := core.ReadPastForm(r.Body); err != nil {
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
