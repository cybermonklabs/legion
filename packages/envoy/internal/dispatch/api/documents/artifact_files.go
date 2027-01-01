package documents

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
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/apirefusal"
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/httpanswer"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

func (s *Server) putUploadedFile(w http.ResponseWriter, r *http.Request, kind, sha string, input documentkit.ArtifactUploadInput, target core.ArtifactTarget) bool {
	if kind == "doc" || s.Deps.Files == nil {
		return true
	}
	if err := s.RefuseUploadBeforeItsObject(r.Context(), s.Deps.Store.Pool, target, input, kind); err != nil {
		s.WriteHandlerError(w, r, err)
		return false
	}
	if err := s.Deps.Files.Put(r.Context(), sha, input.ContentType, input.Content); err != nil {
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: store an uploaded file", append([]any{"sha256", sha, "size", len(input.Content)}, apirefusal.LogFields(err)...)...)
		}
		core.WriteError(w, r, apicode.FileStoreUnavailable, "the file store did not accept the upload")
		return false
	}
	return true
}

// JudgeUploadDestination is where an upload named name of kind lands on target, or the refusal it
// meets there, read as a check reads it: an issue that is not open refuses it first. planned holds
// the uploads that the same preflight plans before this one.
func (s *Server) JudgeUploadDestination(ctx context.Context, q core.Queryer, target core.ArtifactTarget, name, kind string, planned documentkit.PlannedArtifacts) (documentkit.UploadDestination, error) {
	if target.IssueKey != nil {
		if err := core.OpenOwnerRefusal(ctx, q, core.IssueOwner(*target.IssueKey), core.RefusedWhenClosed); err != nil {
			return documentkit.UploadDestination{}, err
		}
	}
	return documentkit.Of(s.Server).UploadDestinationOf(ctx, q, target, name, kind, planned)
}

// FileUploadDestination is where an upload of a file lands, or the refusal the upload meets before and
// after it writes the file's object. planned holds the uploads that the same preflight plans before
// this one. The check before the object reads the stored artifacts alone: a name that an earlier
// planned upload takes meets no refusal there that its first upload did not, and the destination
// reads planned.
func (s *Server) FileUploadDestination(ctx context.Context, q core.Queryer, target core.ArtifactTarget, input documentkit.ArtifactUploadInput, kind string, planned documentkit.PlannedArtifacts) (documentkit.UploadDestination, error) {
	if kind != "doc" && s.Deps.Files != nil {
		if err := s.RefuseUploadBeforeItsObject(ctx, q, target, input, kind); err != nil {
			return documentkit.UploadDestination{}, err
		}
	}
	return s.JudgeUploadDestination(ctx, q, target, input.Name, kind, planned)
}

func (s *Server) RefuseUploadBeforeItsObject(ctx context.Context, q core.Queryer, target core.ArtifactTarget, input documentkit.ArtifactUploadInput, kind string) error {
	name := input.Name
	if target.IssueKey == nil && target.Session == "" {
		if _, err := s.LoadProject(ctx, q, target.Project); err != nil {
			return err
		}
	}
	artifact, err := documentkit.LookupArtifactByNameOrSlug(ctx, q, target, name)
	switch {
	case err == nil:
		if refusal := core.ArtifactDeletedError(artifact); refusal != nil {
			return refusal
		}
		if refusal := documentkit.FileUnderRoleNameRefusal(target, kind, name, &artifact, ""); refusal != nil {
			return refusal
		}
		if artifact.Retired {
			return documentkit.ReadRetiredDocumentRefusal(ctx, q, artifact, name)
		}
		if artifact.Kind != kind {
			return documentkit.ArtifactKindMismatch(name, artifact, kind)
		}
		if input.Precondition == nil {
			return nil
		}
		standing, err := newestFileVersion(ctx, q, kind, artifact.ID)
		if err != nil {
			return err
		}
		return FileBaseRefusal(kind, name, input.Precondition, standing)
	case !errors.Is(err, pgx.ErrNoRows):
		return err
	}
	if refusal := documentkit.NewArtifactNameRefusal(name); refusal != nil {
		return refusal
	}
	if refusal := core.DecisionsAreNodes(target, name); refusal != nil {
		return refusal
	}
	slug, err := documentkit.Of(s.Server).NextArtifactSlug(ctx, q, target, name)
	if err != nil {
		return err
	}
	if refusal := documentkit.FileUnderRoleNameRefusal(target, kind, name, nil, slug); refusal != nil {
		return refusal
	}
	if refusal := documentkit.NewArtifactKeyRefusal(target, slug); refusal != nil {
		return refusal
	}
	if input.Precondition != nil {
		return documentkit.UploadNoTokenRefusal(name)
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

func (s *Server) serveFileVersion(w http.ResponseWriter, r *http.Request, artifactID, filename string, number int, content []byte, contentType, sha *string, size *int64) {
	answerType := versionAnswerType(core.Deref(contentType))
	etag, tagged := core.Deref(sha), sha != nil
	if core.RequestAPIVersion(r) == core.ApiV2 && (sha != nil || content != nil) {
		stored := etag
		if sha == nil {
			stored = files.SHA256(content)
		}
		etag, tagged = versionETag(stored, filename, answerType), true
		if versionNotModified(w, r, etag) {
			return
		}
	}
	headers := func(length int64) {
		httpanswer.Declare(w, httpanswer.Download)
		w.Header().Set("Content-Type", answerType)
		if tagged {
			w.Header().Set("ETag", etag)
		}
		w.Header().Set("Content-Disposition", attachmentDisposition(filename))
		w.Header().Set("Content-Length", strconv.FormatInt(length, 10))
		w.WriteHeader(http.StatusOK)
	}
	if content != nil {
		headers(int64(len(content)))
		_, _ = w.Write(content)
		return
	}
	if s.Deps.Files == nil || sha == nil {
		refusal := documentkit.Of(s.Server).BytelessVersionRefusal(artifactID, number, sha)
		core.WriteError(w, r, refusal.Code, refusal.Message)
		return
	}
	object, err := s.Deps.Files.Get(r.Context(), *sha)
	if err != nil {
		if errors.Is(err, files.ErrNotFound) {
			slog.Error("dispatch: a file version's object is missing from the file store", append([]any{"artifact", artifactID, "version", number, "sha256", *sha}, apirefusal.LogFields(err)...)...)
			core.WriteError(w, r, apicode.FileMissing, "this file's bytes cannot be found")
			return
		}
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: read a file version from the file store", append([]any{"artifact", artifactID, "version", number, "sha256", *sha}, apirefusal.LogFields(err)...)...)
		}
		core.WriteError(w, r, apicode.FileStoreUnavailable, "the file store did not return this file")
		return
	}
	defer object.Body.Close()
	if size != nil && object.Size != *size {
		slog.Error("dispatch: a file version's object is not the size the row records", "artifact", artifactID, "version", number, "sha256", *sha, "row_size", *size, "object_size", object.Size)
		core.WriteError(w, r, apicode.FileMissing, "this file's bytes cannot be found")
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

func versionETag(stored, filename, contentType string) string {
	hash := sha256.New()
	_, _ = io.WriteString(hash, stored)
	_, _ = io.WriteString(hash, "\n")
	_, _ = io.WriteString(hash, filename)
	_, _ = io.WriteString(hash, "\n")
	_, _ = io.WriteString(hash, contentType)
	var sum [sha256.Size]byte
	return core.QuotedTag(hash.Sum(sum[:0]))
}

func versionNotModified(w http.ResponseWriter, r *http.Request, tag string) bool {
	if !core.IfNoneMatchMatches(r.Header.Values("If-None-Match"), tag) {
		return false
	}
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", documentkit.TaggedAnswerCacheControl)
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
