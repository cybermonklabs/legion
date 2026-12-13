package api

import (
	"cmp"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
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
	"github.com/sjawhar/envoy/internal/dispatch/files"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/processes"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The file store's touchpoints on the artifact routes: an upload's object write before the
// transaction (putUploadedFile), the answer of an upload whose object the store did not take
// (writeUploadStoreFailure), whether its row keeps the bytes too (fleetServesFilesFromRows),
// a version's download (serveFileVersion), and the refusal of a version whose row holds no bytes
// that no store read can serve (bytelessVersionRefusal). Their callers own the rows they read and
// write. The upload's transaction itself makes at most one store write, files.KeepForUpload's
// (queueFileVersion, artifacts.go), only where a removal of the hash stands.

// putUploadedFile writes an upload's bytes to the file store under sha before storeArtifact opens
// its transaction, and answers the request itself when the upload is refused or the store refuses
// it. With no store, or for a document, it writes nothing. It reports whether the upload may go on.
//
// The object goes first: the bytes (up to maxArtifactBlobSize) cross the network to a store whose
// wait nothing here bounds, and the transaction takes a pooled connection and the owner's lock,
// which every other writer of that issue queues behind. So the refusals that transaction makes are
// made first, from the pool and locking nothing (refuseUploadBeforeItsObject, the writer's check of
// who writes an issue's Verification document among them, and refuseFileBase for a token the upload
// names, against the version newestFileVersion reads; an issue that is closed or missing is refused
// before the body is spooled or parsed, refuseUploadToAClosedIssue): an object a refused upload
// left would be named by no row, and by no owed removal either, so no removal pass would delete it
// (files.RemovalPass deletes the object of a hash a file's delete owes, and no other). Deleting
// it on refusal instead is not safe, since the store is keyed by the bytes' hash and another
// version, or another upload in flight, can name the same object. The transaction's own checks
// still decide: an upload this check passes that a concurrent write then makes refusable (another
// upload taking its name with another kind, the issue closing, a role-holder publication), or whose
// insert fails, leaves an object no row names, which a later upload of the same bytes reuses. The
// row records the hash the object is keyed by, and the bytes too only while a live server process
// has no bucket (fleetServesFilesFromRows).
//
// The transaction makes at most one store write, files.KeepForUpload's (queueFileVersion), only
// where a removal of the hash stands; its comment gives the order of an upload and a removal pass
// on one hash.
func (s *server) putUploadedFile(w http.ResponseWriter, r *http.Request, writer specWriter, kind, sha string, input artifactUploadInput, target artifactTarget) bool {
	if kind == "doc" || s.deps.Files == nil {
		return true
	}
	artifactID, err := s.refuseUploadBeforeItsObject(r.Context(), target, writer, input.name, kind, input.precondition != nil)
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
	if err := s.deps.Files.Put(r.Context(), sha, input.contentType, input.content); err != nil {
		s.writeUploadStoreFailure(w, r, sha, len(input.content), err)
		return false
	}
	// The test seam between the upload's two steps (server afterUploadPut): the object is in the
	// store and the transaction has not opened. Nothing but a test sets it.
	if s.afterUploadPut != nil {
		s.afterUploadPut(r.Context(), sha)
	}
	return true
}

// writeUploadStoreFailure answers an upload of size bytes whose object, stored under sha, the
// file store did not take, with the store's error err: 502 FILE_STORE_UNAVAILABLE, and one error
// line naming the hash, the size and the error. It is the answer of both of an upload's Puts: the
// one before its transaction (putUploadedFile) and the one its transaction makes again over a
// removal of the hash (queueFileVersion, whose error files.ErrStoreFailed matches). A request its
// client closed while the store wrote is no fault of the store's: its line says 499 and logs no
// ERROR line (accesslog.ClosedByClient), and it is answered as any other.
func (s *server) writeUploadStoreFailure(w http.ResponseWriter, r *http.Request, sha string, size int, err error) {
	if !accesslog.ClosedByClient(w, err) {
		slog.Error("dispatch: store an uploaded file", "sha256", sha, "size", size, "error", err)
	}
	writeError(w, r, apicode.FileStoreUnavailable, "the file store did not accept the upload")
}

// refuseUploadBeforeItsObject answers, from the pool and locking nothing, the refusal
// storeArtifact's transaction would make of a file or image upload by writer to target under
// name, in that transaction's order: a project that does not exist; for an artifact the name or
// slug finds, a deleted document (artifactDeletedError), an issue's role document's name or slug,
// behind the check of who writes an issue's spec or Verification document
// (refuseFileUnderRoleName), then a retired one (readRetiredDocumentRefusal), then one whose kind
// is not kind; for a new artifact, a name past its bound, a name on an issue that is a decisions
// document's (decisionsAreNodes), a role document's slug (refuseFileUnderRoleName), or a reference
// key past its bound; then the check of who writes an issue's spec or Verification document
// (refuseSpecWriterOfDocument), which passes a row of no issue without a read; and last a first
// upload naming a token (namesToken), which storeArtifact's one statement of that rule refuses
// (uploadNoTokenRefusal). The writer check judges the row the upload would store or replace as the
// transaction does: the row the name or slug finds, or a new row with the slug nextArtifactSlug
// gives it and no role, since only a document takes a role (documentRole) and a document writes no
// object (putUploadedFile). A file is the issue's Verification document only by its slug
// (specWriterDocumentName), so a file named verification.md, whose slug reads as that document's,
// is refused here before its object is written: by the writer check where its writer may not
// write that document, and else as a file under a role document's name. It reads as that
// transaction reads, so the two refuse alike whenever nothing writes the owner's artifacts, or
// the issue's chain and its role holders, between them; the transaction's checks still decide,
// under the owner's lock. With no refusal it answers the id of the artifact the upload writes a
// version of, "" for a new one, for the check of the token the upload names (refuseFileBase).
func (s *server) refuseUploadBeforeItsObject(ctx context.Context, target artifactTarget, writer specWriter, name, kind string, namesToken bool) (string, error) {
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
		// A deleted document is refused; a deleted file is not: artifactDeletedError refuses a
		// row of kind doc alone, and an upload under a deleted file's name is its next version,
		// which makes the file live again (deleteFileAs).
		if refusal := artifactDeletedError(artifact); refusal != nil {
			return "", refusal
		}
		if err := refuseFileUnderRoleName(ctx, pool, writer, target, kind, name, &artifact, ""); err != nil {
			return "", err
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
		if err := refuseFileUnderRoleName(ctx, pool, writer, target, kind, name, nil, slug); err != nil {
			return "", err
		}
		if refusal := newArtifactKeyRefusal(target, slug); refusal != nil {
			return "", refusal
		}
		artifact = model.Artifact{IssueKey: target.IssueKey, Slug: slug, Name: name, Kind: kind}
		created = true
	}
	if err := refuseSpecWriterOfDocument(ctx, pool, writer, artifact); err != nil {
		return "", err
	}
	if !created {
		return artifact.ID, nil
	}
	if namesToken {
		return "", uploadNoTokenRefusal(name)
	}
	return "", nil
}

// fleetServesFilesFromRows reports whether any live server process (processes.Bucketless, read in
// the upload's transaction) has no bucket: one started without DISPATCH_FILE_STORE_BUCKET, or one
// of a build that predates the fleet columns (PredatesFleetColumns), which registers no file_store
// and so reads as having none. Such a process serves a file only from its row, and answers 503 for
// a row that holds no bytes (FILE_STORE_UNAVAILABLE on /api/v1, FILE_STORE_UNCONFIGURED on
// /api/v2: apicode.FileStoreUnconfigured), so while one is live an upload keeps its bytes in its
// row as well as in the bucket. backfill-files moves them out once every process has a bucket.
func fleetServesFilesFromRows(ctx context.Context, db store.Queryer) (bool, error) {
	bucketless, err := processes.Bucketless(ctx, db)
	if err != nil {
		return false, err
	}
	return len(bucketless) > 0, nil
}

const (
	// versionCacheControl lets a browser keep a version's bytes, which never change, for a year.
	versionCacheControl = "private, max-age=31536000, immutable"
	// downloadCacheControl makes a browser ask again, so the saved name is the current one.
	downloadCacheControl = "private, no-cache"
)

// serveFileVersion answers a file version's download from what its row holds: a row holding
// bytes is served from the row, whatever store is configured; a row the backfill cleared, or that
// an upload wrote with a store, names its object by hash and is streamed from the store.
//
// The headers wait for the object to open, so a store that fails answers 502 and never a 200 cut
// short; a body that fails after that, or does not hash to the row's hash, aborts the response
// mid-stream rather than ending it as if whole.
//
// A store that holds no object under the row's hash answers 500 FILE_MISSING with an error line,
// bytes the store lost, unless refuseVersionDeletedSince finds a delete raced the read
// (serveArtifactVersion).
//
// The answer is named filename (versionFilename, attachmentDisposition), so a saved file keeps
// the artifact's name rather than the version number the address ends in. A version's bytes
// never change, so at the version address a browser keeps them for a year without asking again:
// the pictures a conversation shows inline are fetched once. The download address (download,
// from `?download=true`) answers `no-cache` instead, so a browser asks again before each use of a
// copy it holds and saves under the name of the moment: an older version's name gains its
// `-v<number>` once a newer version arrives, which the year-long cache would hide. `private`
// either way, since the route is authenticated and no shared cache may hold them. A version that
// stores Markdown is not served here (serveArtifactVersion).
//
// The answer's type is the version's stored type (versionAnswerType), but a JavaScript type, which
// is answered as text/plain; charset=utf-8 with the same bytes: a browser runs an answer as a
// script, a module or a worker only under a JavaScript type, and under the nosniff every answer
// carries it refuses a script of any other type, so no answer of this server lets a person's
// upload on Dispatch's origin pass the page policy's script-src 'self' (routes.pageReportPolicy).
// The stored type is kept. A copy of a version address's answer that a browser stored under a
// JavaScript type, from a build that sent one, is out of this server's reach: versionCacheControl
// lets the browser use it for a year without asking. At the download address no-cache has the
// browser ask again, and it is answered the text type.
//
// On /api/v1 the answer's ETag is the stored hash, bare, and the route reads no If-None-Match so
// /api/v1's answers do not change. On /api/v2 it is the entity-tag of the stored hash, filename and
// the answer's type (versionETag), or of the hash of the row's own bytes where the row records
// none, and a reader whose If-None-Match names it is answered 304 before the store is asked for
// the object (versionNotModified).
func (s *server) serveFileVersion(w http.ResponseWriter, r *http.Request, artifact model.Artifact, filename string, number int, download bool, content []byte, contentType, sha *string, size *int64) {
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
	if s.deps.Files == nil || sha == nil {
		refusal := s.bytelessVersionRefusal(artifact.ID, number, sha)
		writeError(w, r, refusal.code, refusal.message)
		return
	}
	object, err := s.deps.Files.Get(r.Context(), *sha)
	if err != nil {
		if errors.Is(err, files.ErrNotFound) {
			if refusal := s.refuseVersionDeletedSince(r.Context(), artifact, number); refusal != nil {
				s.writeHandlerError(w, r, refusal)
				return
			}
			// The row names an object the bucket does not hold: not an outage a retry mends, a
			// restore from the bucket's versioning.
			slog.Error("dispatch: a file version's object is missing from the file store", "artifact", artifact.ID, "version", number, "sha256", *sha, "error", err)
			writeError(w, r, apicode.FileMissing, "this file's bytes cannot be found")
			return
		}
		// A request its client closed while the store opened the object, as putUploadedFile's.
		if !accesslog.ClosedByClient(w, err) {
			slog.Error("dispatch: read a file version from the file store", "artifact", artifact.ID, "version", number, "sha256", *sha, "error", err)
		}
		writeError(w, r, apicode.FileStoreUnavailable, "the file store did not return this file")
		return
	}
	defer object.Body.Close()
	// The row's recorded size is the file's length; an object of another length is not the file,
	// however it got there, and is refused before a header is written. The body's reader checks
	// the hash as the bytes go and holds the last of them back until it has, so a wrong body
	// leaves the client short of Content-Length rather than whole.
	if size != nil && object.Size != *size {
		slog.Error("dispatch: a file version's object is not the size the row records", "artifact", artifact.ID, "version", number, "sha256", *sha, "row_size", *size, "object_size", object.Size)
		writeError(w, r, apicode.FileMissing, "this file's bytes cannot be found")
		return
	}
	headers(object.Size)
	if _, err := io.Copy(w, object.Body); err != nil {
		if r.Context().Err() != nil {
			return // The client went away; nothing to tell it.
		}
		slog.Error("dispatch: stream a file version from the file store", "artifact", artifact.ID, "version", number, "sha256", *sha, "error", err)
		panic(http.ErrAbortHandler)
	}
}

// refuseVersionDeletedSince reads the marks of artifact and of its version number again, in a
// statement of its own, and answers deletedVersionRefusal where a delete took either since an
// earlier read found it live, nil where both are still live, or the read's own failure.
func (s *server) refuseVersionDeletedSince(ctx context.Context, artifact model.Artifact, number int) error {
	var marks versionMarks
	if err := s.deps.Store.Pool.QueryRow(ctx, `select `+versionMarksRead, artifact.ID, number).Scan(marks.after()...); err != nil {
		return fmt.Errorf("read the mark of version %d of %s again: %w", number, artifact.ID, err)
	}
	return deletedVersionRefusal(artifact, number, marks)
}

// javaScriptTypes are the essences of the JavaScript MIME types, the types a browser runs as a
// script (https://mimesniff.spec.whatwg.org/#javascript-mime-type).
var javaScriptTypes = []string{
	"application/ecmascript", "application/javascript", "application/x-ecmascript", "application/x-javascript",
	"text/ecmascript", "text/javascript", "text/javascript1.0", "text/javascript1.1", "text/javascript1.2",
	"text/javascript1.3", "text/javascript1.4", "text/javascript1.5", "text/jscript", "text/livescript",
	"text/x-ecmascript", "text/x-javascript",
}

// versionAnswerType is the Content-Type a file version stored under stored is answered with:
// stored, or application/octet-stream for none, but text/plain; charset=utf-8 where any
// comma-separated part of it has a JavaScript essence (javaScriptTypes), its type and subtype
// lowercased with any parameter dropped. A part is read so, and not by mime.ParseMediaType alone,
// because a browser takes the last valid type of a list and reads a malformed parameter leniently,
// and a type stored before the upload's check could still be one.
func versionAnswerType(stored string) string {
	for part := range strings.SplitSeq(stored, ",") {
		essence, _, _ := strings.Cut(part, ";")
		if slices.Contains(javaScriptTypes, strings.ToLower(strings.TrimSpace(essence))) {
			return "text/plain; charset=utf-8"
		}
	}
	return cmp.Or(stored, "application/octet-stream")
}

// bytelessVersionRefusal is the refusal of a version whose row holds no bytes, where the row alone
// says no read of a file store can serve it: no file store is configured (FileStoreUnconfigured,
// 503 FILE_STORE_UNAVAILABLE on /api/v1 and FILE_STORE_UNCONFIGURED on /api/v2), or one is and the
// row records no hash to read the object by (500 FILE_MISSING). It logs the row it refuses.
func (s *server) bytelessVersionRefusal(artifactID string, number int, sha *string) *apiError {
	if s.deps.Files == nil {
		slog.Error("dispatch: a file version holds no bytes and no file store is configured", "artifact", artifactID, "version", number, "sha256", deref(sha))
		return errorf(apicode.FileStoreUnconfigured, "this file's bytes are in a store this server is not configured to read")
	}
	slog.Error("dispatch: a file version holds no bytes and records no hash to read them by", "artifact", artifactID, "version", number)
	return errorf(apicode.FileMissing, "this file's bytes cannot be found")
}

// versionETag is the entity-tag of the bytes GET /api/v2/artifacts/{id}/versions/{number} sends
// for a file, an image or a document's Markdown download: the hex SHA-256 of stored, a newline,
// filename, a newline and contentType, in double quotes. stored is a file version's SHA-256 in
// hex, or the Markdown itself; contentType is the Content-Type the answer's 200 sends. The file
// name is in the tag because the answer carries it: Content-Disposition names filename
// (attachmentDisposition), and a rename, or a newer version that gives an older one its
// -v<number> (versionFilename), changes it, so a reader who holds the bytes under the old name is
// sent them again under the new one, not a 304. The type is in the tag because the answer carries
// it too: an answer whose type changes, such as a JavaScript type this server answers as text
// (versionAnswerType), is a new answer, and a reader who holds the old tag is sent it, not a 304.
// The quotes make it an entity-tag (RFC 9110 §8.8.3), which is what If-None-Match names
// (§13.1.2): a bare hash matches nothing there (ifNoneMatchMatches).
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

// versionNotModified answers a /api/v2 version read whose If-None-Match names tag 304 with no
// body, under that ETag and cacheControl, the Cache-Control its 200 carries (RFC 9110 §15.4.5), and
// reports whether it did. It sets no header where the field does not match, so an answer that
// fails after it, such as a file store that does not answer, carries no validator of bytes it did
// not send.
func versionNotModified(w http.ResponseWriter, r *http.Request, tag, cacheControl string) bool {
	if !ifNoneMatchMatches(r.Header.Values("If-None-Match"), tag) {
		return false
	}
	w.Header().Set("ETag", tag)
	w.Header().Set("Cache-Control", cacheControl)
	w.WriteHeader(http.StatusNotModified)
	return true
}

// versionFilename is the name a version saves under, before safeFilename makes it safe for the
// header: the artifact's stored name, with `.md` added where the version is Markdown (markdown) -
// a document's version, which downloads as its Markdown - and the name ends in no Markdown
// extension, and with `-v<number>` before the extension of a version older than latest, so it does
// not take the latest version's name in a folder. A version that stores a file's bytes keeps the
// name as it is, the version a document holds from before an upload made it one included
// (serveArtifactVersion). The extension starts at the last `.` after the first byte, so `.env` and
// `Makefile` take the suffix at their end.
func versionFilename(name string, markdown bool, number, latest int) string {
	hasExtension := func(extension string) bool {
		return len(name) >= len(extension) && strings.EqualFold(name[len(name)-len(extension):], extension)
	}
	if markdown && !hasExtension(".md") && !hasExtension(".markdown") {
		name += ".md"
	}
	if number >= latest {
		return name
	}
	suffix := "-v" + strconv.Itoa(number)
	if dot := strings.LastIndexByte(name, '.'); dot > 0 {
		return name[:dot] + suffix + name[dot:]
	}
	return name + suffix
}

// attachmentDisposition is the Content-Disposition of an answer saved as filename. The name goes
// in twice, as RFC 6266 says: `filename*`, RFC 8187's encoding of the whole UTF-8 name, which a
// browser prefers, and `filename`, an ASCII form for a client that reads only that parameter.
// curl -OJ is one: given `filename*` alone it saves under the address's last segment, which is
// the version number. Written by hand because mime.FormatMediaType writes `filename*` alone for
// a name that needs encoding.
func attachmentDisposition(filename string) string {
	safe := safeFilename(filename)
	return `attachment; filename="` + plainFilename(safe) + `"; filename*=UTF-8''` + percentEncodeFilename(safe)
}

// safeFilename is name with each path separator (`/`, `\`), control character (Cc) and
// bidirectional control (Bidi_Control) written as `_`: a separator would name a folder, and a
// bidirectional control can draw the name's extension in a false order, so `photo` U+202E
// `gpj.exe` shows as `photoexe.jpg`, a program that reads as a picture. Every other code point
// stays, the zero-width joiner inside an emoji included.
func safeFilename(name string) string {
	return strings.Map(func(char rune) rune {
		if char == '/' || char == '\\' || unicode.Is(unicode.Cc, char) || unicode.Is(unicode.Bidi_Control, char) {
			return '_'
		}
		return char
	}, name)
}

// plainFilename is name as the text inside the quotes of a `filename` parameter: each code point
// outside printable ASCII, each `"` and each `\` written as one `_`. A browser reads `filename*`
// and never sees this form. The quote and the backslash are not escaped with a backslash, as
// RFC 9110's quoted-string allows, because curl -OJ saves an answer whose `filename` holds `\"`
// under the address's last segment rather than under the name.
func plainFilename(name string) string {
	return strings.Map(func(char rune) rune {
		if char < 0x20 || char > 0x7e || char == '"' || char == '\\' {
			return '_'
		}
		return char
	}, name)
}

// percentEncodeFilename is name as a `filename*` parameter's value, the text after its charset
// and language: every byte outside RFC 8187's attr-char set percent-encoded. Hand-rolled because
// the standard library's escapes are for URLs, not for this: url.PathEscape leaves a colon, an
// equals sign and an at sign through, which that set does not hold and RFC 8187 allows only
// percent-encoded, and url.QueryEscape writes a space as a plus sign, which a client reads as a
// plus sign.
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
