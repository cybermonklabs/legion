package core

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) putUploadedFile(w http.ResponseWriter, r *http.Request, kind, sha string, input artifactUploadInput, target ArtifactTarget) bool {
	if kind == "doc" || s.Deps.Files == nil {
		return true
	}
	if err := s.refuseUploadBeforeItsObject(r.Context(), s.Deps.Store.Pool, target, input, kind); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if err := s.Deps.Files.Put(r.Context(), sha, input.contentType, input.content); err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: store an uploaded file", append([]any{"sha256", sha, "size", len(input.content)}, apirefusal.LogFields(err)...)...)
		}
		WriteError(w, r, apicode.FileStoreUnavailable, "the file store did not accept the upload")
		return false
	}
	return true
}

func (s *Server) refuseUploadBeforeItsObject(ctx context.Context, q Queryer, target ArtifactTarget, input artifactUploadInput, kind string) error {
	name := input.name
	if target.IssueKey == nil && target.Session == "" {
		if _, err := s.LoadProject(ctx, q, target.Project); err != nil {
			return err
		}
	}
	artifact, err := LookupArtifactByNameOrSlug(ctx, q, target, name)
	switch {
	case err == nil:
		if refusal := ArtifactDeletedError(artifact); refusal != nil {
			return refusal
		}
		if refusal := fileUnderRoleNameRefusal(target, kind, name, &artifact, ""); refusal != nil {
			return refusal
		}
		if artifact.Retired {
			return readRetiredDocumentRefusal(ctx, q, artifact, name)
		}
		if artifact.Kind != kind {
			return artifactKindMismatch(name, artifact, kind)
		}
		if input.precondition == nil {
			return nil
		}
		standing, err := newestFileVersion(ctx, q, kind, artifact.ID)
		if err != nil {
			return err
		}
		return fileBaseRefusal(kind, name, input.precondition, standing)
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	if refusal := NewArtifactNameRefusal(name); refusal != nil {
		return refusal
	}
	if refusal := DecisionsAreNodes(target, name); refusal != nil {
		return refusal
	}
	slug, err := s.nextArtifactSlug(ctx, q, target, name)
	if err != nil {
		return err
	}
	if refusal := fileUnderRoleNameRefusal(target, kind, name, nil, slug); refusal != nil {
		return refusal
	}
	if refusal := newArtifactKeyRefusal(target, slug); refusal != nil {
		return refusal
	}
	if input.precondition != nil {
		return uploadNoTokenRefusal(name)
	}
	return nil
}

func fleetServesFilesFromRows(ctx context.Context, db store.Queryer) (bool, error) {
	bucketless, err := processes.Bucketless(ctx, db)
	if err != nil {
		return false, err
	}
	return len(bucketless) > 0, nil
}

const TaggedAnswerCacheControl = "private, no-cache"

func (s *Server) serveFileVersion(w http.ResponseWriter, r *http.Request, artifactID, filename string, number int, content []byte, contentType, sha *string, size *int64, fromByte int64) {
	answerType := versionAnswerType(Deref(contentType))
	etag, tagged := Deref(sha), sha != nil
	if RequestAPIVersion(r) == ApiV2 && (sha != nil || content != nil) {
		stored := etag
		if sha == nil {
			stored = files.SHA256(content)
		}
		if fromByte > 0 {
			stored += " from byte " + strconv.FormatInt(fromByte, 10)
		}
		etag, tagged = versionETag(stored, filename, answerType), true
		if versionNotModified(w, r, etag) {
			return
		}
	}
	headers := func(length int64) {
		w.Header().Set("Content-Type", answerType)
		if tagged {
			w.Header().Set("ETag", etag)
		}
		w.Header().Set("Content-Disposition", attachmentDisposition(filename))
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		w.WriteHeader(http.StatusOK)
	}
	if content != nil {
		content = content[min(fromByte, int64(len(content))):]
		headers(int64(len(content)))
		_, _ = w.Write(content)
		return
	}
	if s.Deps.Files == nil || sha == nil {
		refusal := s.BytelessVersionRefusal(artifactID, number, sha)
		WriteError(w, r, refusal.Code, refusal.Message)
		return
	}
	object, err := s.Deps.Files.Get(r.Context(), *sha)
	if err != nil {
		if errors.Is(err, files.ErrNotFound) {
			slog.Error("dispatch: a file version's object is missing from the file store", append([]any{"artifact", artifactID, "version", number, "sha256", *sha}, apirefusal.LogFields(err)...)...)
			WriteError(w, r, apicode.FileMissing, "this file's bytes cannot be found")
			return
		}
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: read a file version from the file store", append([]any{"artifact", artifactID, "version", number, "sha256", *sha}, apirefusal.LogFields(err)...)...)
		}
		WriteError(w, r, apicode.FileStoreUnavailable, "the file store did not return this file")
		return
	}
	defer object.Body.Close()
	if size != nil && object.Size != *size {
		slog.Error("dispatch: a file version's object is not the size the row records", "artifact", artifactID, "version", number, "sha256", *sha, "row_size", *size, "object_size", object.Size)
		WriteError(w, r, apicode.FileMissing, "this file's bytes cannot be found")
		return
	}
	skipped := min(fromByte, object.Size)
	if _, err := io.CopyN(io.Discard, object.Body, skipped); err != nil {
		if r.Context().Err() != nil {
			return
		}
		slog.Error("dispatch: skip the first bytes of a file version in the file store", "artifact", artifactID, "version", number, "sha256", *sha, "from_byte", fromByte, "error", err)
		WriteError(w, r, apicode.FileStoreUnavailable, "the file store did not return this file")
		return
	}
	headers(object.Size - skipped)
	if _, err := io.Copy(w, object.Body); err != nil {
		if r.Context().Err() != nil {
			return
		}
		slog.Error("dispatch: stream a file version from the file store", "artifact", artifactID, "version", number, "sha256", *sha, "error", err)
		panic(http.ErrAbortHandler)
	}
}

var javaScriptTypes = []string{
	"application/ecmascript", "application/javascript", "application/x-ecmascript", "application/x-javascript",
	"text/ecmascript", "text/javascript", "text/javascript1.0", "text/javascript1.1", "text/javascript1.2",
	"text/javascript1.3", "text/javascript1.4", "text/javascript1.5", "text/jscript", "text/livescript",
	"text/x-ecmascript", "text/x-javascript",
}

func versionAnswerType(stored string) string {
	for part := range strings.SplitSeq(stored, ",") {
		essence, _, _ := strings.Cut(part, ";")
		if slices.Contains(javaScriptTypes, strings.ToLower(strings.TrimSpace(essence))) {
			return "text/plain; charset=utf-8"
		}
	}
	return cmp.Or(stored, "application/octet-stream")
}

func (s *Server) BytelessVersionRefusal(artifactID string, number int, sha *string) *apicode.Refused {
	if s.Deps.Files == nil {
		slog.Error("dispatch: a file version holds no bytes and no file store is configured", "artifact", artifactID, "version", number, "sha256", Deref(sha))
		return Errorf(apicode.FileStoreUnconfigured, "this file's bytes are in a store this server is not configured to read")
	}
	slog.Error("dispatch: a file version holds no bytes and records no hash to read them by", "artifact", artifactID, "version", number)
	return Errorf(apicode.FileMissing, "this file's bytes cannot be found")
}

func versionETag(stored, filename, contentType string) string {
	hash := sha256.New()
	_, _ = io.WriteString(hash, stored)
	_, _ = io.WriteString(hash, "\n")
	_, _ = io.WriteString(hash, filename)
	_, _ = io.WriteString(hash, "\n")
	_, _ = io.WriteString(hash, contentType)
	var sum [sha256.Size]byte
	return QuotedTag(hash.Sum(sum[:0]))
}

func versionNotModified(w http.ResponseWriter, r *http.Request, tag string) bool {
	if !IfNoneMatchMatches(r.Header.Values("If-None-Match"), tag) {
		return false
	}
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", TaggedAnswerCacheControl)
	w.WriteHeader(http.StatusNotModified)
	return true
}

func versionFilename(name string, markdown bool, number int, newer bool) string {
	hasExtension := func(extension string) bool {
		return len(name) >= len(extension) && strings.EqualFold(name[len(name)-len(extension):], extension)
	}
	if markdown && !hasExtension(".md") && !hasExtension(".markdown") {
		name += ".md"
	}
	if !newer {
		return name
	}
	suffix := "-v" + strconv.Itoa(number)
	if dot := strings.LastIndexByte(name, '.'); dot > 0 {
		return name[:dot] + suffix + name[dot:]
	}
	return name + suffix
}

func attachmentDisposition(filename string) string {
	safe := safeFilename(filename)
	return `attachment; filename="` + plainFilename(safe) + `"; filename*=UTF-8''` + percentEncodeFilename(safe)
}

func safeFilename(name string) string {
	return strings.Map(func(char rune) rune {
		if char == '/' || char == '\\' || unicode.Is(unicode.Cc, char) || unicode.Is(unicode.Bidi_Control, char) {
			return '_'
		}
		return char
	}, name)
}

func plainFilename(name string) string {
	return strings.Map(func(char rune) rune {
		if char < 0x20 || char > 0x7e || char == '"' || char == '\\' {
			return '_'
		}
		return char
	}, name)
}

func percentEncodeFilename(name string) string {
	const hexDigits = "0123456789ABCDEF"
	var encoded strings.Builder
	encoded.Grow(len(name))
	for _, char := range []byte(name) {
		switch {
		case char >= 'a' && char <= 'z', char >= 'A' && char <= 'Z', char >= '0' && char <= '9',
			strings.IndexByte("!#$&+-.^_`|~", char) >= 0:
			encoded.WriteByte(char)
		default:
			encoded.WriteByte('%')
			encoded.WriteByte(hexDigits[char>>4])
			encoded.WriteByte(hexDigits[char&0xf])
		}
	}
	return encoded.String()
}
