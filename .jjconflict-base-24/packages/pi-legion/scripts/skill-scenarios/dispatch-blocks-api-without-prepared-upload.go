package api

import "net/http"

func skillScenariosUploadInput(answer http.ResponseWriter, request *http.Request, multipart bool) (artifactUploadInput, bool) {
	request.Body = http.MaxBytesReader(answer, request.Body, maxArtifactBlobSize+(1<<20))
	if multipart {
		return (&server{}).multipartArtifactUpload(answer, request)
	}
	return (&server{}).jsonArtifactUpload(answer, request)
}
