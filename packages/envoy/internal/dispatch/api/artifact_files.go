package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/accesslog"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const browserFileStoreGuard = "DISPATCH_TEST_FILE_STORE_GUARD"

func (s *server) fileStoreTestGuard() string {
	if !s.deps.TestHooksEnabled {
		return ""
	}
	return os.Getenv(browserFileStoreGuard)
}

func (s *server) refuseMissingFileStoreFixture(w http.ResponseWriter, r *http.Request, guard string) bool {
	if guard == "" {
		return false
	}
	message := "This spec uses binary file storage. Import test from ./file-store-test."
	if _, err := os.Stat(guard); err == nil {
		if s.deps.Files != nil {
			return false
		}
		message = "The file-store fixture has no configured object store."
	}
	if err := os.WriteFile(guard+".denied", []byte(message+"\n"), 0o600); err != nil {
		slog.Error("dispatch: record a missing browser file-store fixture", "error", err)
	}
	writeError(w, r, apicode.FileStoreUnconfigured, message)
	return true
}

// made first, from the pool and locking nothing (refuseUploadBeforeItsObject, and refuseFileBase
// closed or missing is refused before the body is spooled or parsed, refuseUploadToAClosedIssue):
func (s *server) putUploadedFile(w http.ResponseWriter, r *http.Request, kind, sha string, input artifactUploadInput, target artifactTarget) bool {
	if kind == "doc" {
		return true
	}
	guard := s.fileStoreTestGuard()
	if s.deps.Files == nil && guard == "" {
		return true
	}
	artifactID, err := s.refuseUploadBeforeItsObject(r.Context(), target, input.name, kind, input.precondition != nil)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return false
	}
	if artifactID != "" && input.precondition != nil {
		standing, err := newestFileVersion(r.Context(), s.deps.Store.Pool, kind, artifactID)
		if err != nil {
			s.writeHandlerError(w, r, err)
			return false
		}
		if s.refuseFileBase(w, r, kind, input.name, input.precondition, standing) {
			return false
		}
	}
	if s.refuseMissingFileStoreFixture(w, r, guard) {
		return false
	}
	if err := s.deps.Files.Put(r.Context(), sha, input.contentType, input.content); err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: store an uploaded file", "sha256", sha, "size", len(input.content), "error", err)
		}
		writeError(w, r, apicode.FileStoreUnavailable, "the file store did not accept the upload")
		return false
	}
	return true
}

// refuseUploadBeforeItsObject answers, from the pool and locking nothing, the refusal
// new one, for the check of the token the upload names (refuseFileBase).
func (s *server) refuseUploadBeforeItsObject(ctx context.Context, target artifactTarget, name, kind string, namesToken bool) (string, error) {
	pool := s.deps.Store.Pool
	if target.IssueKey == nil && target.Session == "" {
		if _, err := s.loadProject(ctx, pool, target.Project); err != nil {
			return "", err
		}
	}
	artifact, err := lookupArtifactByNameOrSlug(ctx, pool, target, name)
	created := false
	switch {
	case err == nil:
		if refusal := artifactDeletedError(artifact); refusal != nil {
			return "", refusal
		}
		if refusal := fileUnderRoleNameRefusal(target, kind, name, &artifact, ""); refusal != nil {
			return "", refusal
		}
		if artifact.Retired {
			return "", readRetiredDocumentRefusal(ctx, pool, artifact, name)
		}
		if artifact.Kind != kind {
			return "", artifactKindMismatch(name, artifact, kind)
		}
	case !errors.Is(err, pgx.ErrNoRows):
		return "", err
	default:
		if refusal := newArtifactNameRefusal(name); refusal != nil {
			return "", refusal
		}
		if refusal := decisionsAreNodes(target, name); refusal != nil {
			return "", refusal
		}
		slug, err := s.nextArtifactSlug(ctx, pool, target, name)
		if err != nil {
			return "", err
		}
		if refusal := fileUnderRoleNameRefusal(target, kind, name, nil, slug); refusal != nil {
			return "", refusal
		}
		if refusal := newArtifactKeyRefusal(target, slug); refusal != nil {
			return "", refusal
		}
		created = true
	}
	if !created {
		return artifact.ID, nil
	}
	if namesToken {
		return "", uploadNoTokenRefusal(name)
	}
	return "", nil
}

func fleetServesFilesFromRows(ctx context.Context, db store.Queryer) (bool, error) {
	bucketless, err := processes.Bucketless(ctx, db)
	if err != nil {
		return false, err
	}
	return len(bucketless) > 0, nil
}

const (
	versionCacheControl  = "private, max-age=31536000, immutable"
	downloadCacheControl = "private, no-cache"
)

func (s *server) serveFileVersion(w http.ResponseWriter, r *http.Request, artifactID, filename string, number int, download bool, content []byte, contentType, sha *string, size *int64) {
	cacheControl := versionCacheControl
	if download {
		cacheControl = downloadCacheControl
	}
	answerType := versionAnswerType(deref(contentType))
	etag, tagged := deref(sha), sha != nil
	if requestAPIVersion(r) == apiV2 && (sha != nil || content != nil) {
		stored := etag
		if sha == nil {
			stored = files.SHA256(content)
		}
		etag, tagged = versionETag(stored, filename, answerType), true
		if versionNotModified(w, r, etag, cacheControl) {
			return
		}
	}
	headers := func(length int64) {
		w.Header().Set("Content-Type", answerType)
		if tagged {
			w.Header().Set("ETag", etag)
		}
		w.Header().Set("Cache-Control", cacheControl)
		w.Header().Set("Content-Disposition", attachmentDisposition(filename))
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		w.WriteHeader(http.StatusOK)
	}
	if content != nil {
		headers(int64(len(content)))
		_, _ = w.Write(content)
		return
	}
	if sha != nil && s.refuseMissingFileStoreFixture(w, r, s.fileStoreTestGuard()) {
		return
	}
	if s.deps.Files == nil || sha == nil {
		refusal := s.bytelessVersionRefusal(artifactID, number, sha)
		writeError(w, r, refusal.code, refusal.message)
		return
	}
	object, err := s.deps.Files.Get(r.Context(), *sha)
	if err != nil {
		if errors.Is(err, files.ErrNotFound) {
			slog.Error("dispatch: a file version's object is missing from the file store", "artifact", artifactID, "version", number, "sha256", *sha, "error", err)
			writeError(w, r, apicode.FileMissing, "this file's bytes cannot be found")
			return
		}
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: read a file version from the file store", "artifact", artifactID, "version", number, "sha256", *sha, "error", err)
		}
		writeError(w, r, apicode.FileStoreUnavailable, "the file store did not return this file")
		return
	}
	defer object.Body.Close()
	if size != nil && object.Size != *size {
		slog.Error("dispatch: a file version's object is not the size the row records", "artifact", artifactID, "version", number, "sha256", *sha, "row_size", *size, "object_size", object.Size)
		writeError(w, r, apicode.FileMissing, "this file's bytes cannot be found")
		return
	}
	headers(object.Size)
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

func (s *server) bytelessVersionRefusal(artifactID string, number int, sha *string) *apiError {
	if s.deps.Files == nil {
		slog.Error("dispatch: a file version holds no bytes and no file store is configured", "artifact", artifactID, "version", number, "sha256", deref(sha))
		return errorf(apicode.FileStoreUnconfigured, "this file's bytes are in a store this server is not configured to read")
	}
	slog.Error("dispatch: a file version holds no bytes and records no hash to read them by", "artifact", artifactID, "version", number)
	return errorf(apicode.FileMissing, "this file's bytes cannot be found")
}

func versionETag(stored, filename, contentType string) string {
	hash := sha256.New()
	_, _ = io.WriteString(hash, stored)
	_, _ = io.WriteString(hash, "\n")
	_, _ = io.WriteString(hash, filename)
	_, _ = io.WriteString(hash, "\n")
	_, _ = io.WriteString(hash, contentType)
	var sum [sha256.Size]byte
	return quotedTag(hash.Sum(sum[:0]))
}

func versionNotModified(w http.ResponseWriter, r *http.Request, tag, cacheControl string) bool {
	if !ifNoneMatchMatches(r.Header.Values("If-None-Match"), tag) {
		return false
	}
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", cacheControl)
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
