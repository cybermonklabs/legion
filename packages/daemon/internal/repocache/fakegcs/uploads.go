package fakegcs

import (
	"bytes"
	"cmp"
	"crypto/md5"
	"crypto/rand"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"mime"
	"mime/multipart"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
)

const maxResourceBytes = 1 << 20

type uploadResource struct {
	Name        string            `json:"name"`
	ContentType string            `json:"contentType"`
	Metadata    map[string]string `json:"metadata"`
	CRC32C      string            `json:"crc32c"`
	MD5Hash     string            `json:"md5Hash"`
}

type uploadAttrs struct {
	bucket       string
	name         string
	contentType  string
	metadata     map[string]string
	statedCRC32C string
	statedMD5    string
	cond         precondition
}

type received struct {
	path   string
	size   int64
	md5    []byte
	crc32c uint32
}

type session struct {
	mu     sync.Mutex
	attrs  uploadAttrs
	path   string
	offset int64
	done   *object
	ended  bool
}

func readUploadAttrs(w http.ResponseWriter, bucket string, query url.Values, res uploadResource, mediaType string, cond precondition) (uploadAttrs, bool) {
	name := query.Get("name")
	if name == "" {
		name = res.Name
	} else if res.Name != "" && res.Name != name {
		writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("The name parameter %q and the resource's name %q differ", name, res.Name)))
		return uploadAttrs{}, false
	}
	if !validName(name) {
		writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("Invalid object name: %q", name)))
		return uploadAttrs{}, false
	}
	contentType := cmp.Or(res.ContentType, mediaType, defaultContentType)
	return uploadAttrs{
		bucket:       bucket,
		name:         name,
		contentType:  contentType,
		metadata:     res.Metadata,
		statedCRC32C: res.CRC32C,
		statedMD5:    res.MD5Hash,
		cond:         cond,
	}, true
}

func (s *Server) receive(src io.Reader) (received, error) {
	f, err := os.CreateTemp(filepath.Join(s.root, uploadsDir), "multipart-*")
	if err != nil {
		return received{}, fmt.Errorf("fakegcs: make an upload's temporary file: %w", err)
	}
	sumMD5 := md5.New()
	sumCRC := crc32.New(crc32cTable)
	size, err := io.Copy(io.MultiWriter(f, sumMD5, sumCRC), src)
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Remove(f.Name())
		return received{}, fmt.Errorf("fakegcs: receive an upload's bytes: %w", err)
	}
	return received{path: f.Name(), size: size, md5: sumMD5.Sum(nil), crc32c: sumCRC.Sum32()}, nil
}

func hashFile(path string) (received, error) {
	f, err := os.Open(path)
	if err != nil {
		return received{}, fmt.Errorf("fakegcs: open an upload's bytes: %w", err)
	}
	defer f.Close()
	sumMD5 := md5.New()
	sumCRC := crc32.New(crc32cTable)
	size, err := io.Copy(io.MultiWriter(sumMD5, sumCRC), f)
	if err != nil {
		return received{}, fmt.Errorf("fakegcs: read an upload's bytes: %w", err)
	}
	return received{path: path, size: size, md5: sumMD5.Sum(nil), crc32c: sumCRC.Sum32()}, nil
}

func (s *Server) multipartUpload(w http.ResponseWriter, r *http.Request, bucket string) {
	query := r.URL.Query()
	cond, ok := readPrecondition(w, query)
	if !ok {
		return
	}
	s.mu.Lock()
	status := nextFault(&s.completions, &s.uploadFaults)
	s.mu.Unlock()
	if status != 0 {
		writeStorageError(w, status, injected(status))
		return
	}
	mediaType, params, err := mime.ParseMediaType(r.Header.Get("Content-Type"))
	if err != nil || mediaType != "multipart/related" || params["boundary"] == "" {
		writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("A multipart upload's Content-Type must be multipart/related with a boundary, not %q", r.Header.Get("Content-Type"))))
		return
	}
	parts := multipart.NewReader(r.Body, params["boundary"])
	metadataPart, err := parts.NextRawPart()
	if err != nil {
		writeStorageError(w, http.StatusBadRequest, invalid("A multipart upload's first part, the object resource, is missing: "+err.Error()))
		return
	}
	var res uploadResource
	if err := json.NewDecoder(io.LimitReader(metadataPart, maxResourceBytes)).Decode(&res); err != nil {
		writeStorageError(w, http.StatusBadRequest, invalid("A multipart upload's object resource is not JSON: "+err.Error()))
		return
	}
	mediaPart, err := parts.NextRawPart()
	if err != nil {
		writeStorageError(w, http.StatusBadRequest, invalid("A multipart upload's second part, the object's bytes, is missing: "+err.Error()))
		return
	}
	attrs, ok := readUploadAttrs(w, bucket, query, res, mediaPart.Header.Get("Content-Type"), cond)
	if !ok {
		return
	}
	traceUpload(w, attrs)
	got, err := s.receive(mediaPart)
	if err != nil {
		writeStorageError(w, http.StatusBadRequest, invalid(err.Error()))
		return
	}
	if _, err := parts.NextRawPart(); !errors.Is(err, io.EOF) {
		_ = os.Remove(got.path)
		writeStorageError(w, http.StatusBadRequest, invalid("A multipart upload holds two parts, the object resource and the object's bytes, and nothing after them"))
		return
	}
	s.complete(w, r, attrs, got)
}

func (s *Server) startResumable(w http.ResponseWriter, r *http.Request, bucket string) {
	query := r.URL.Query()
	cond, ok := readPrecondition(w, query)
	if !ok {
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, maxResourceBytes))
	if err != nil {
		writeStorageError(w, http.StatusBadRequest, invalid("Read the object resource: "+err.Error()))
		return
	}
	var res uploadResource
	if len(bytes.TrimSpace(body)) > 0 {
		if err := json.Unmarshal(body, &res); err != nil {
			writeStorageError(w, http.StatusBadRequest, invalid("A resumable upload's object resource is not JSON: "+err.Error()))
			return
		}
	}
	attrs, ok := readUploadAttrs(w, bucket, query, res, r.Header.Get("X-Upload-Content-Type"), cond)
	if !ok {
		return
	}
	traceUpload(w, attrs)
	f, err := os.CreateTemp(filepath.Join(s.root, uploadsDir), "resumable-*")
	if err != nil {
		writeStorageError(w, http.StatusInternalServerError, storageErrorItem{Message: "fakegcs: make the upload's temporary file: " + err.Error(), Reason: "backendError"})
		return
	}
	_ = f.Close()
	id := rand.Text()
	s.mu.Lock()
	if !cond.holds(s.objects[objectKey{bucket, attrs.name}]) {
		s.mu.Unlock()
		_ = os.Remove(f.Name())
		writeStorageError(w, http.StatusPreconditionFailed, conditionNotMet)
		return
	}
	s.sessions[id] = &session{attrs: attrs, path: f.Name()}
	s.mu.Unlock()
	scheme := "http"
	if r.TLS != nil {
		scheme = "https"
	}
	location := url.URL{
		Scheme:   scheme,
		Host:     r.Host,
		Path:     "/upload/storage/v1/b/" + bucket + "/o",
		RawQuery: url.Values{"uploadType": {"resumable"}, "name": {attrs.name}, "upload_id": {id}}.Encode(),
	}
	w.Header().Set("Location", location.String())
	w.Header().Set("X-GUploader-UploadID", id)
	w.WriteHeader(http.StatusOK)
}

type contentRange struct {
	first, last, total int64
}

func parseContentRange(header string) (contentRange, error) {
	spec, ok := strings.CutPrefix(header, "bytes ")
	if !ok {
		return contentRange{}, fmt.Errorf("the Content-Range %q does not start with %q", header, "bytes ")
	}
	span, total, ok := strings.Cut(spec, "/")
	if !ok {
		return contentRange{}, fmt.Errorf("the Content-Range %q names no total", header)
	}
	cr := contentRange{first: -1, last: -1, total: -1}
	if total != "*" {
		n, err := strconv.ParseInt(total, 10, 64)
		if err != nil || n < 0 {
			return contentRange{}, fmt.Errorf("the Content-Range %q names no total size", header)
		}
		cr.total = n
	}
	if span == "*" {
		return cr, nil
	}
	first, last, ok := strings.Cut(span, "-")
	if !ok {
		return contentRange{}, fmt.Errorf("the Content-Range %q names no byte range", header)
	}
	var err1, err2 error
	cr.first, err1 = strconv.ParseInt(first, 10, 64)
	cr.last, err2 = strconv.ParseInt(last, 10, 64)
	if err1 != nil || err2 != nil || cr.first < 0 || cr.last < cr.first || cr.total >= 0 && cr.last >= cr.total {
		return contentRange{}, fmt.Errorf("the Content-Range %q names no byte range of the object", header)
	}
	return cr, nil
}

func (s *Server) uploadChunk(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	sess := s.sessions[r.URL.Query().Get("upload_id")]
	s.mu.Unlock()
	if sess == nil {
		writeStorageError(w, http.StatusNotFound, storageErrorItem{Message: "No such upload session", Reason: "notFound"})
		return
	}
	traceUpload(w, sess.attrs)
	sess.mu.Lock()
	defer sess.mu.Unlock()
	switch {
	case sess.done != nil:
		writeJSON(w, http.StatusOK, sess.done.resource())
		return
	case sess.ended:
		writeStorageError(w, http.StatusGone, storageErrorItem{Message: "The upload session ended without an object", Reason: "gone"})
		return
	}
	cr, err := parseContentRange(r.Header.Get("Content-Range"))
	if err != nil {
		writeStorageError(w, http.StatusBadRequest, invalid(err.Error()))
		return
	}
	if cr.total >= 0 {
		s.mu.Lock()
		status := nextFault(&s.completions, &s.uploadFaults)
		s.mu.Unlock()
		if status != 0 {
			writeStorageError(w, status, injected(status))
			return
		}
	}
	if cr.first >= 0 {
		if err := sess.write(r, cr); err != nil {
			writeStorageError(w, http.StatusBadRequest, invalid(err.Error()))
			return
		}
	}
	switch {
	case cr.total >= 0 && sess.offset > cr.total:
		writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("the upload holds %d bytes, more than the total %d its request names", sess.offset, cr.total)))
		return
	case cr.total >= 0 && sess.offset == cr.total:
		got, err := hashFile(sess.path)
		if err != nil {
			writeStorageError(w, http.StatusInternalServerError, storageErrorItem{Message: err.Error(), Reason: "backendError"})
			return
		}
		attrs := sess.attrs
		if crc, md5Sum := statedHashes(r.Header.Values("X-Goog-Hash")); crc != "" || md5Sum != "" {
			if !hashesMatch(w, sess.attrs, got) {
				sess.end()
				return
			}
			attrs.statedCRC32C, attrs.statedMD5 = crc, md5Sum
		}
		if sess.done = s.complete(w, r, attrs, got); sess.done == nil {
			sess.end()
		}
		return
	}
	if sess.offset > 0 {
		w.Header().Set("Range", fmt.Sprintf("bytes=0-%d", sess.offset-1))
	}
	if r.Header.Get("X-GUploader-No-308") == "yes" {
		w.Header().Set("X-Http-Status-Code-Override", "308")
		w.WriteHeader(http.StatusOK)
		return
	}
	w.WriteHeader(http.StatusPermanentRedirect)
}

func (sess *session) write(r *http.Request, cr contentRange) error {
	if cr.first > sess.offset {
		return fmt.Errorf("the chunk starts at byte %d, past the %d bytes the upload holds", cr.first, sess.offset)
	}
	length := cr.last - cr.first + 1
	if r.ContentLength >= 0 && r.ContentLength != length {
		return fmt.Errorf("the chunk's Content-Length %d is not the %d bytes its Content-Range names", r.ContentLength, length)
	}
	f, err := os.OpenFile(sess.path, os.O_WRONLY, 0)
	if err != nil {
		return fmt.Errorf("fakegcs: open the upload's bytes: %w", err)
	}
	held := min(sess.offset-cr.first, length)
	_, err = io.CopyN(io.Discard, r.Body, held)
	if err == nil {
		_, err = f.Seek(sess.offset, io.SeekStart)
	}
	if err == nil {
		_, err = io.CopyN(f, r.Body, length-held)
	}
	if err == nil {
		var past [1]byte
		if n, _ := io.ReadFull(r.Body, past[:]); n > 0 {
			err = errors.New("the chunk's body is longer than its Content-Range")
		}
	}
	if closeErr := f.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		_ = os.Truncate(sess.path, sess.offset)
		return fmt.Errorf("the chunk was not received whole: %w", err)
	}
	sess.offset = max(sess.offset, cr.last+1)
	return nil
}

func (sess *session) end() {
	sess.ended = true
	_ = os.Remove(sess.path)
}

func statedHashes(headers []string) (crc, md5Sum string) {
	for _, header := range headers {
		for _, item := range strings.Split(header, ",") {
			name, value, _ := strings.Cut(strings.TrimSpace(item), "=")
			switch name {
			case "crc32c":
				crc = value
			case "md5":
				md5Sum = value
			}
		}
	}
	return crc, md5Sum
}

func hashesMatch(w http.ResponseWriter, attrs uploadAttrs, got received) bool {
	if attrs.statedCRC32C != "" {
		if computed := encodeCRC32C(got.crc32c); attrs.statedCRC32C != computed {
			writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("Provided CRC32C %q doesn't match calculated CRC32C %q.", attrs.statedCRC32C, computed)))
			return false
		}
	}
	if attrs.statedMD5 != "" {
		if computed := base64.StdEncoding.EncodeToString(got.md5); attrs.statedMD5 != computed {
			writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("Provided MD5 hash %q doesn't match calculated MD5 hash %q.", attrs.statedMD5, computed)))
			return false
		}
	}
	return true
}

func (s *Server) complete(w http.ResponseWriter, r *http.Request, attrs uploadAttrs, got received) *object {
	if !hashesMatch(w, attrs, got) {
		_ = os.Remove(got.path)
		return nil
	}
	if !s.waitAtHold(r.Context(), attrs.bucket, attrs.name) {
		_ = os.Remove(got.path)
		return nil
	}
	o, err := s.install(attrs, got)
	switch {
	case errors.Is(err, errPrecondition):
		_ = os.Remove(got.path)
		writeStorageError(w, http.StatusPreconditionFailed, conditionNotMet)
		return nil
	case err != nil:
		_ = os.Remove(got.path)
		writeStorageError(w, http.StatusInternalServerError, storageErrorItem{Message: err.Error(), Reason: "backendError"})
		return nil
	}
	resource := o.resource()
	traceResource(w, resource)
	writeJSON(w, http.StatusOK, resource)
	return o
}
