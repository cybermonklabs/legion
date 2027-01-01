package documentkit

import (
	"log/slog"
	"mime"
	"mime/multipart"
	"net/http"
	"strings"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/apicode"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
)

type ArtifactUploadPreparationKey struct{}

type ArtifactUploadPreparation struct {
	Input     ArtifactUploadInput `json:"-" dispatch:"private"`
	File      multipart.File      `json:"-" dispatch:"private"`
	form      *multipart.Form
	ActorRead bool  `json:"-" dispatch:"private"`
	Err       error `json:"-" dispatch:"private"`
}

type ArtifactUploadMedia struct {
	RequestType string           `json:"-" dispatch:"private"`
	Refusal     *apicode.Refused `json:"-" dispatch:"private"`
}

func ArtifactUploadMediaType(r *http.Request) ArtifactUploadMedia {
	requestType, _, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil {
		return ArtifactUploadMedia{Refusal: core.Errorf(apicode.ArtifactInput, "invalid artifact input type")}
	}
	if requestType != "application/json" && requestType != "multipart/form-data" {
		return ArtifactUploadMedia{Refusal: core.Errorf(apicode.ArtifactInput, "artifact input must be JSON or multipart")}
	}
	return ArtifactUploadMedia{RequestType: requestType}
}

// MultipartBoundary is the boundary that net/http reads a multipart form with.
// mime.ParseMediaType decodes boundary*= and boundary*0= into boundary, and net/http passes over both,
// so each * is escaped, which makes them parameters of another name.
func MultipartBoundary(contentType string) (string, error) {
	_, parameters, err := mime.ParseMediaType(strings.NewReplacer("%", "%25", "*", "%2A").Replace(contentType))
	if err != nil {
		return "", err
	}
	boundary, set := parameters["boundary"]
	if !set {
		return "", http.ErrMissingBoundary
	}
	return strings.NewReplacer("%25", "%", "%2A", "*").Replace(boundary), nil
}

func (s *Server) PrepareArtifactUpload(w http.ResponseWriter, r *http.Request, prepared *ArtifactUploadPreparation, media ArtifactUploadMedia) {
	r.Body = http.MaxBytesReader(w, r.Body, core.KeyedBodyMax)
	if media.Refusal != nil {
		prepared.Err = media.Refusal
		return
	}
	switch media.RequestType {
	case "application/json":
		prepared.Input, prepared.ActorRead, prepared.Err = s.jsonArtifactUpload(r)
	case "multipart/form-data":
		prepared.Input, prepared.File, prepared.ActorRead, prepared.Err = s.MultipartArtifactUpload(r)
		prepared.form = r.MultipartForm
	}
	if prepared.Err != nil {
		prepared.Close()
		r.Form, r.PostForm, r.MultipartForm = nil, nil, nil
	}
}

func (prepared *ArtifactUploadPreparation) Close() {
	if prepared.File != nil {
		_ = prepared.File.Close()
		prepared.File = nil
	}
	if prepared.form != nil {
		if err := prepared.form.RemoveAll(); err != nil {
			slog.Error("dispatch: remove a multipart upload's spooled files", "error", err)
		}
		prepared.form = nil
	}
}
