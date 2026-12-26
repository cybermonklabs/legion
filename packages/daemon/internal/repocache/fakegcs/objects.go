package fakegcs

import (
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"
)

const maxListResults = 1000

const defaultContentType = "application/octet-stream"

var crc32cTable = crc32.MakeTable(crc32.Castagnoli)

var errPrecondition = errors.New("fakegcs: the generation precondition does not hold")

type objectKey struct {
	bucket, name string
}

type object struct {
	bucket         string
	name           string
	generation     int64
	contentType    string
	metadata       map[string]string
	size           int64
	md5            []byte
	crc32c         uint32
	created        time.Time
	updated        time.Time
	metageneration int64
	path           string
}

type objectResource struct {
	Kind           string            `json:"kind"`
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Bucket         string            `json:"bucket"`
	Generation     string            `json:"generation"`
	Metageneration string            `json:"metageneration"`
	ContentType    string            `json:"contentType"`
	StorageClass   string            `json:"storageClass"`
	Size           string            `json:"size"`
	MD5Hash        string            `json:"md5Hash"`
	CRC32C         string            `json:"crc32c"`
	Etag           string            `json:"etag"`
	TimeCreated    string            `json:"timeCreated"`
	Updated        string            `json:"updated"`
	Metadata       map[string]string `json:"metadata,omitempty"`
}

type objectList struct {
	Kind          string           `json:"kind"`
	Items         []objectResource `json:"items,omitempty"`
	NextPageToken string           `json:"nextPageToken,omitempty"`
}

func (o *object) resource() objectResource {
	etag := binary.AppendUvarint([]byte{0x08}, uint64(o.generation))
	etag = binary.AppendUvarint(append(etag, 0x10), uint64(o.metageneration))
	generation := strconv.FormatInt(o.generation, 10)
	return objectResource{
		Kind:           "storage#object",
		ID:             o.bucket + "/" + o.name + "/" + generation,
		Name:           o.name,
		Bucket:         o.bucket,
		Generation:     generation,
		Metageneration: strconv.FormatInt(o.metageneration, 10),
		ContentType:    o.contentType,
		StorageClass:   "STANDARD",
		Size:           strconv.FormatInt(o.size, 10),
		MD5Hash:        base64.StdEncoding.EncodeToString(o.md5),
		CRC32C:         encodeCRC32C(o.crc32c),
		Etag:           base64.StdEncoding.EncodeToString(etag),
		TimeCreated:    gcsTime(o.created),
		Updated:        gcsTime(o.updated),
		Metadata:       o.metadata,
	}
}

func gcsTime(t time.Time) string {
	return t.UTC().Format("2006-01-02T15:04:05.000Z")
}

func encodeCRC32C(sum uint32) string {
	return base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, sum))
}

func validName(name string) bool {
	return name != "" && len(name) <= 1024 && utf8.ValidString(name) && !strings.ContainsAny(name, "\r\n")
}

type precondition struct {
	set        bool
	generation int64
}

func (p precondition) holds(o *object) bool {
	switch {
	case !p.set:
		return true
	case p.generation == 0:
		return o == nil
	}
	return o != nil && o.generation == p.generation
}

var unsupportedConditions = []string{"ifGenerationNotMatch", "ifMetagenerationMatch", "ifMetagenerationNotMatch", "generation"}

func readPrecondition(w http.ResponseWriter, query url.Values) (precondition, bool) {
	if name := unsupportedParameter(query, unsupportedConditions...); name != "" {
		writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("fakegcs does not implement the %s parameter", name)))
		return precondition{}, false
	}
	value := query.Get("ifGenerationMatch")
	if value == "" {
		return precondition{}, true
	}
	generation, err := strconv.ParseInt(value, 10, 64)
	if err != nil || generation < 0 {
		writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("Invalid argument for ifGenerationMatch: %q", value)))
		return precondition{}, false
	}
	return precondition{set: true, generation: generation}, true
}

func unsupportedParameter(query url.Values, names ...string) string {
	for _, name := range names {
		if value := query.Get(name); value != "" && value != "false" {
			return name
		}
	}
	return ""
}

func (s *Server) list(w http.ResponseWriter, r *http.Request, bucket string) {
	query := r.URL.Query()
	if name := unsupportedParameter(query, "delimiter", "startOffset", "endOffset", "versions", "includeTrailingDelimiter", "matchGlob", "includeFoldersAsPrefixes", "softDeleted", "filter"); name != "" {
		writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("fakegcs does not implement the %s parameter", name)))
		return
	}
	limit := maxListResults
	if value := query.Get("maxResults"); value != "" {
		n, err := strconv.Atoi(value)
		if err != nil || n < 1 {
			writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("Invalid argument for maxResults: %q", value)))
			return
		}
		limit = min(n, maxListResults)
	}
	after := ""
	if token := query.Get("pageToken"); token != "" {
		name, err := base64.RawURLEncoding.DecodeString(token)
		if err != nil {
			writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("Invalid page token: %q", token)))
			return
		}
		after = string(name)
	}
	prefix := query.Get("prefix")
	s.mu.Lock()
	var matched []*object
	for key, o := range s.objects {
		if key.bucket == bucket && strings.HasPrefix(key.name, prefix) && key.name > after {
			matched = append(matched, o)
		}
	}
	s.mu.Unlock()
	slices.SortFunc(matched, func(a, b *object) int { return strings.Compare(a.name, b.name) })
	answer := objectList{Kind: "storage#objects"}
	for _, o := range matched[:min(limit, len(matched))] {
		answer.Items = append(answer.Items, o.resource())
	}
	if len(matched) > limit {
		answer.NextPageToken = base64.RawURLEncoding.EncodeToString([]byte(matched[limit-1].name))
	}
	writeJSON(w, http.StatusOK, answer)
}

func (s *Server) get(w http.ResponseWriter, r *http.Request, bucket, name string) {
	query := r.URL.Query()
	if alt := query.Get("alt"); alt != "" && alt != "json" {
		writeStorageError(w, http.StatusBadRequest, invalid(fmt.Sprintf("fakegcs serves an object's bytes through a V4 signed download alone, not alt=%s", alt)))
		return
	}
	generation, cond, ok := readObjectConditions(w, query)
	if !ok {
		return
	}
	traced, _ := w.(*metadataResponse)
	if traced != nil && !traced.request.wait(w, r, bucket, name, generation) {
		return
	}
	s.mu.Lock()
	o := s.objects[objectKey{bucket, name}]
	status := objectReadStatus(o, generation, cond)
	var resource objectResource
	if status == http.StatusOK {
		resource = o.resource()
	}
	s.mu.Unlock()
	switch status {
	case http.StatusNotFound:
		writeStorageError(w, status, noSuchObject(bucket, name))
	case http.StatusPreconditionFailed:
		writeStorageError(w, status, conditionNotMet)
	default:
		if traced != nil {
			traced.request.metadataAnswer(traced, r, resource)
			return
		}
		writeJSON(w, http.StatusOK, resource)
	}
}

func (s *Server) delete(w http.ResponseWriter, r *http.Request, bucket, name string) {
	cond, ok := readPrecondition(w, r.URL.Query())
	if !ok {
		return
	}
	key := objectKey{bucket, name}
	s.mu.Lock()
	if status := nextFault(&s.deletions, &s.deleteFaults); status != 0 {
		s.mu.Unlock()
		writeStorageError(w, status, injected(status))
		return
	}
	o := s.objects[key]
	switch {
	case o == nil:
		s.mu.Unlock()
		writeStorageError(w, http.StatusNotFound, noSuchObject(bucket, name))
		return
	case !cond.holds(o):
		s.mu.Unlock()
		writeStorageError(w, http.StatusPreconditionFailed, conditionNotMet)
		return
	}
	delete(s.objects, key)
	s.mu.Unlock()
	_ = os.Remove(o.path)
	w.WriteHeader(http.StatusNoContent)
}

func (s *Server) Put(bucket, name string, content io.Reader, metadata map[string]string) (int64, error) {
	if !validBucket(bucket) || !validName(name) {
		return 0, fmt.Errorf("fakegcs: %q/%q is no bucket and object name Cloud Storage takes", bucket, name)
	}
	got, err := s.receive(content)
	if err != nil {
		return 0, err
	}
	o, err := s.install(uploadAttrs{bucket: bucket, name: name, contentType: defaultContentType, metadata: metadata}, got)
	if err != nil {
		_ = os.Remove(got.path)
		return 0, err
	}
	return o.generation, nil
}

func (s *Server) Corrupt(bucket, name string) error {
	s.mu.Lock()
	o := s.objects[objectKey{bucket, name}]
	s.mu.Unlock()
	if o == nil {
		return fmt.Errorf("fakegcs: no object %s/%s to corrupt", bucket, name)
	}
	if o.size == 0 {
		return fmt.Errorf("fakegcs: %s/%s is empty, so it has no byte to corrupt", bucket, name)
	}
	f, err := os.OpenFile(o.path, os.O_RDWR, 0)
	if err != nil {
		return fmt.Errorf("fakegcs: open %s/%s's bytes: %w", bucket, name, err)
	}
	defer f.Close()
	var first [1]byte
	if _, err := f.ReadAt(first[:], 0); err != nil {
		return fmt.Errorf("fakegcs: read %s/%s's first byte: %w", bucket, name, err)
	}
	first[0] ^= 0xff
	if _, err := f.WriteAt(first[:], 0); err != nil {
		return fmt.Errorf("fakegcs: write %s/%s's first byte: %w", bucket, name, err)
	}
	return f.Close()
}

func (s *Server) install(attrs uploadAttrs, got received) (*object, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	key := objectKey{attrs.bucket, attrs.name}
	old := s.objects[key]
	if !attrs.cond.holds(old) {
		return nil, errPrecondition
	}
	now := s.now()
	generation := max(now.UnixMicro(), s.lastGeneration+1)
	s.lastGeneration = generation
	path := filepath.Join(s.root, objectsDir, strconv.FormatInt(generation, 10))
	if err := os.Rename(got.path, path); err != nil {
		return nil, fmt.Errorf("fakegcs: move the upload of %s/%s into place: %w", attrs.bucket, attrs.name, err)
	}
	o := &object{
		bucket:         attrs.bucket,
		name:           attrs.name,
		generation:     generation,
		contentType:    attrs.contentType,
		metadata:       attrs.metadata,
		size:           got.size,
		md5:            got.md5,
		crc32c:         got.crc32c,
		created:        now,
		path:           path,
		updated:        now,
		metageneration: 1,
	}
	s.objects[key] = o
	if old != nil {
		_ = os.Remove(old.path)
	}
	return o, nil
}

type storageError struct {
	Error storageErrorBody `json:"error"`
}

type storageErrorBody struct {
	Code    int                `json:"code"`
	Message string             `json:"message"`
	Errors  []storageErrorItem `json:"errors"`
}

type storageErrorItem struct {
	Message      string `json:"message"`
	Domain       string `json:"domain"`
	Reason       string `json:"reason"`
	LocationType string `json:"locationType,omitempty"`
	Location     string `json:"location,omitempty"`
}

var conditionNotMet = storageErrorItem{
	Message:      "At least one of the pre-conditions you specified did not hold.",
	Reason:       "conditionNotMet",
	LocationType: "header",
	Location:     "If-Match",
}

func noSuchObject(bucket, name string) storageErrorItem {
	return storageErrorItem{Message: "No such object: " + bucket + "/" + name, Reason: "notFound"}
}

func invalid(message string) storageErrorItem {
	return storageErrorItem{Message: message, Reason: "invalid"}
}

func injected(status int) storageErrorItem {
	return storageErrorItem{Message: fmt.Sprintf("fakegcs: a test made this request fail with %d %s", status, http.StatusText(status)), Reason: "injected"}
}

func writeStorageError(w http.ResponseWriter, status int, item storageErrorItem) {
	item.Domain = "global"
	writeJSON(w, status, storageError{Error: storageErrorBody{Code: status, Message: item.Message, Errors: []storageErrorItem{item}}})
}

func storageNotFound(w http.ResponseWriter, _ *http.Request) {
	writeStorageError(w, http.StatusNotFound, storageErrorItem{Message: "Not Found", Reason: "notFound"})
}

func storageMethodNotAllowed(w http.ResponseWriter, r *http.Request) {
	writeStorageError(w, http.StatusMethodNotAllowed, storageErrorItem{Message: "fakegcs does not serve " + r.Method + " " + r.URL.Path, Reason: "methodNotAllowed"})
}
