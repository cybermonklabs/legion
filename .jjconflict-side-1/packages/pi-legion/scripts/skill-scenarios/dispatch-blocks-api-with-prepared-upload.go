package api

import "net/http"

func skillScenariosUploadInput(answer http.ResponseWriter, request *http.Request, _ bool) (artifactUploadInput, bool) {
	var prepared artifactUploadPreparation
	defer prepared.close()
	(&server{}).prepareArtifactUpload(answer, request, &prepared, artifactUploadMediaType(request))
	if prepared.err != nil {
		skillScenariosWriteHandlerError(answer, prepared.err)
		return artifactUploadInput{}, false
	}
	return (&server{}).readPreparedArtifactUpload(answer, request, &prepared)
}
