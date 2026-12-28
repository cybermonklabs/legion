package api

import (
	"errors"
	"mime"
	"net/http"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/files"
)

const pagePolicy = "sandbox allow-scripts; frame-ancestors 'self'"

func (s *server) getArtifactPageV2(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	ctx, pool := r.Context(), s.deps.Store.Pool
	artifact, err := loadLiveArtifactRowByID(ctx, pool, r.PathValue("id"))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	missing := errorf(apicode.VersionNotFound, "%s has no version %s", artifact.Name, r.PathValue("number"))
	number, valid := parseVersionNumber(r.PathValue("number"))
	if !valid {
		s.writeHandlerError(w, r, missing)
		return
	}
	refuse := func(err error) {
		if errors.Is(err, pgx.ErrNoRows) {
			err = missing
		}
		s.writeHandlerError(w, r, err)
	}
	if artifact.Kind == "doc" {
		_, stored, err := s.loadVersion(ctx, pool, artifact.ID, number)
		if err != nil {
			refuse(err)
			return
		}
		if stored != nil {
			writeError(w, r, apicode.NotAPage, "this document version is not a file page")
			return
		}
	}
	content, storedType, sha, size, newer, err := s.fileVersionRow(ctx, artifact.ID, number)
	if err != nil {
		refuse(err)
		return
	}
	filename := versionFilename(artifact.Name, false, number, newer)
	disposition := attachmentDisposition(filename)
	answerType := "application/octet-stream"
	if r.Header.Get("Sec-Fetch-Dest") == "iframe" {
		disposition = "inline"
		answerType = "text/html"
		if _, params, err := mime.ParseMediaType(deref(storedType)); err == nil && params["charset"] != "" {
			answerType = mime.FormatMediaType(answerType, map[string]string{"charset": params["charset"]})
		}
	}
	w.Header().Set("Content-Security-Policy", pagePolicy)
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Add("Vary", "Sec-Fetch-Dest")
	if sha != nil || content != nil {
		stored := deref(sha)
		if sha == nil {
			stored = files.SHA256(content)
		}
		tag := versionETag(stored, filename, answerType+"\n"+disposition)
		if versionNotModified(w, r, tag, downloadCacheControl) {
			return
		}
		w.Header().Set("ETag", tag)
	}
	s.writeFileBody(w, r, artifact.ID, number, content, sha, size, func(length int64) {
		w.Header().Set("Content-Type", answerType)
		w.Header().Set("Content-Disposition", disposition)
		w.Header().Set("Cache-Control", downloadCacheControl)
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		applyArtifactFrameControl(w, r, artifact.ID, artifact.Name, number)
		w.WriteHeader(http.StatusOK)
	})
}
