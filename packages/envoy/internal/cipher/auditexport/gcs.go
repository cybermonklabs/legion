package auditexport

import (
	"bytes"
	"context"
	"crypto/md5"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"hash/crc32"
	"io"
	"maps"
	"math"
	"net/http"
	"time"

	"google.golang.org/api/googleapi"
	"google.golang.org/api/option"
	storage "google.golang.org/api/storage/v1"
)

// MaxObjectSize is the byte limit for each physical archive object.
const MaxObjectSize = 8 << 20

// gcsRequestTimeout bounds one request, including an opened object's streamed body.
const gcsRequestTimeout = 60 * time.Second

var (
	// ErrCollision means a conditional create found an existing key. It does not
	// confirm the existing object's bytes, metadata or suitability for adoption.
	ErrCollision = errors.New("archive object already exists")
	// ErrTooLarge means a Create body exceeds MaxObjectSize. No request was sent.
	ErrTooLarge = errors.New("archive object exceeds size limit")
)

// ObjectInfo contains the metadata used to identify and verify one stored object.
// CRC32C and MD5 are base64-encoded checksums, as in the Cloud Storage JSON API.
// Metadata is a caller-owned copy of the object's custom metadata.
type ObjectInfo struct {
	Key         string
	ContentType string
	Size        int64
	Generation  int64
	CRC32C      string
	MD5         string
	Metadata    map[string]string
}

// Object is an open object and the metadata of that exact generation. The caller
// must close Body, including when it does not read the body to EOF. Reading is
// streaming; archive digest, framing and content verification belong to the caller.
type Object struct {
	ObjectInfo
	Body io.ReadCloser
}

// GCS creates and opens objects in one Cloud Storage bucket through the JSON API.
// It has no overwrite, list or delete operation. It gives each upload, metadata read
// and media request 60 seconds, or the caller's earlier deadline. A media request's
// deadline includes reading Body; the caller must close Body to release it.
type GCS struct {
	objects        *storage.ObjectsService
	bucket         string
	requestTimeout time.Duration
}

// NewGCS opens a client using Application Default Credentials and the standard
// endpoint, with the read-write storage scope. It makes no storage request. opts follow
// those defaults: tests and the broker's local stack point the SDK at gcstest, and the
// archive verify command narrows the scope to read-only.
func NewGCS(ctx context.Context, bucket string, opts ...option.ClientOption) (*GCS, error) {
	if bucket == "" {
		return nil, errors.New("open audit archive: bucket is empty")
	}
	service, err := storage.NewService(ctx, append([]option.ClientOption{
		option.WithScopes(storage.DevstorageReadWriteScope),
	}, opts...)...)
	if err != nil {
		return nil, fmt.Errorf("open audit archive GCS client: %w", err)
	}
	return &GCS{objects: service.Objects, bucket: bucket, requestTimeout: gcsRequestTimeout}, nil
}

// Create writes one already-bounded body only if key does not exist. The SDK sends
// a single multipart request with ifGenerationMatch=0, CRC32C and MD5; it does not
// retry an uncertain write. The caller must not modify body during this call.
//
// Only a successful response matching the upload confirms creation. A 412 returns
// ErrCollision, even if the existing object's metadata happens to match. Any other
// error can leave an object behind, so recovery must read and verify it too.
func (s *GCS) Create(ctx context.Context, key, contentType string, metadata map[string]string, body []byte) (ObjectInfo, error) {
	if len(body) > MaxObjectSize {
		return ObjectInfo{}, fmt.Errorf("create archive object %q: %d bytes, limit %d: %w", key, len(body), MaxObjectSize, ErrTooLarge)
	}
	if key == "" {
		return ObjectInfo{}, errors.New("create archive object: key is empty")
	}
	var crc [4]byte
	binary.BigEndian.PutUint32(crc[:], crc32.Checksum(body, crc32.MakeTable(crc32.Castagnoli)))
	sum := md5.Sum(body)
	request := &storage.Object{
		Name:        key,
		ContentType: contentType,
		Metadata:    maps.Clone(metadata),
		Crc32c:      base64.StdEncoding.EncodeToString(crc[:]),
		Md5Hash:     base64.StdEncoding.EncodeToString(sum[:]),
	}
	requestCtx, cancel := context.WithTimeout(ctx, s.requestTimeout)
	defer cancel()
	created, err := s.objects.Insert(s.bucket, request).
		Media(bytes.NewReader(body), googleapi.ChunkSize(0)).
		IfGenerationMatch(0).
		Context(requestCtx).
		Do()
	if err != nil {
		if gcsStatus(err) == http.StatusPreconditionFailed {
			return ObjectInfo{}, fmt.Errorf("create archive object %q: %w: %w", key, ErrCollision, err)
		}
		return ObjectInfo{}, fmt.Errorf("create archive object %q: %w", key, err)
	}
	if created.Name != key || created.Size != uint64(len(body)) || created.Generation <= 0 ||
		created.Crc32c != request.Crc32c || created.Md5Hash != request.Md5Hash ||
		created.ContentType != contentType || !maps.Equal(created.Metadata, request.Metadata) {
		return ObjectInfo{}, fmt.Errorf("create archive object %q: response did not confirm the uploaded bytes and metadata", key)
	}
	return objectInfo(created), nil
}

// Open fetches metadata and opens the media stream pinned to that generation, so
// the returned metadata and bytes cannot refer to different versions. It buffers
// no object body. Errors retain googleapi.Error and its Code, including 404 and 403;
// a missing bucket and a missing object both return 404, with no message parsing.
func (s *GCS) Open(ctx context.Context, key string) (*Object, error) {
	metadataCtx, cancelMetadata := context.WithTimeout(ctx, s.requestTimeout)
	resource, err := s.objects.Get(s.bucket, key).Context(metadataCtx).Do()
	cancelMetadata()
	if err != nil {
		return nil, fmt.Errorf("read archive object %q metadata: %w", key, err)
	}
	if resource.Name != key || resource.Generation <= 0 || resource.Size > math.MaxInt64 {
		return nil, fmt.Errorf("read archive object %q: invalid identity, generation or size", key)
	}
	mediaCtx, cancelMedia := context.WithTimeout(ctx, s.requestTimeout)
	response, err := s.objects.Get(s.bucket, key).Generation(resource.Generation).Context(mediaCtx).Download()
	if err != nil {
		cancelMedia()
		return nil, fmt.Errorf("open archive object %q generation %d: %w", key, resource.Generation, err)
	}
	if response.ContentLength >= 0 && response.ContentLength != int64(resource.Size) {
		cancelMedia()
		_ = response.Body.Close()
		return nil, fmt.Errorf("open archive object %q: media length %d differs from metadata size %d", key, response.ContentLength, resource.Size)
	}
	return &Object{
		ObjectInfo: objectInfo(resource),
		Body:       &gcsBody{ReadCloser: response.Body, ctx: mediaCtx, cancel: cancelMedia},
	}, nil
}

// gcsBody keeps the media request's deadline through streaming and releases it on Close.
// A body already buffered or read to EOF must not hide a deadline that has passed.
type gcsBody struct {
	io.ReadCloser
	ctx    context.Context
	cancel context.CancelFunc
}

func (b *gcsBody) Read(p []byte) (int, error) {
	if err := b.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := b.ReadCloser.Read(p)
	if ended := b.ctx.Err(); ended != nil {
		return n, ended
	}
	return n, err
}

func (b *gcsBody) Close() error {
	b.cancel()
	return b.ReadCloser.Close()
}

func objectInfo(object *storage.Object) ObjectInfo {
	return ObjectInfo{
		Key:         object.Name,
		ContentType: object.ContentType,
		Size:        int64(object.Size),
		Generation:  object.Generation,
		CRC32C:      object.Crc32c,
		MD5:         object.Md5Hash,
		Metadata:    maps.Clone(object.Metadata),
	}
}

func gcsStatus(err error) int {
	var apiErr *googleapi.Error
	if errors.As(err, &apiErr) {
		return apiErr.Code
	}
	return 0
}
