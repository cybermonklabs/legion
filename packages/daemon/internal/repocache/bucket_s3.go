package repocache

import (
	"context"
	"encoding/base64"
	"encoding/binary"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	awsconfig "github.com/aws/aws-sdk-go-v2/config"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"

	"github.com/sjawhar/envoy/awsbody"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/workspace"
)

const (
	s3SingleUploadLimit = 128 << 20
	s3PartSize          = 64 << 20
	s3MaxParts          = 10_000
	s3MaxPartSize       = 5 << 30
	s3AbortTimeout      = 10 * time.Second
)

type s3Bucket struct {
	bucketScope
	client  *s3.Client
	presign *s3.PresignClient
}

func openS3Bucket(ctx context.Context, name string, repo ghrepo.Repository) (*s3Bucket, error) {
	if !workspace.ValidS3BucketName(name) {
		return nil, fmt.Errorf("%q is no general-purpose Amazon S3 bucket's name", name)
	}
	if repo.IsZero() {
		return nil, errors.New("a bucket's repository is required")
	}
	config, err := awsconfig.LoadDefaultConfig(ctx)
	if err != nil {
		return nil, fmt.Errorf("load AWS configuration: %w", err)
	}
	if config.Region == "" {
		return nil, errors.New("the S3 cache needs its bucket's AWS region in AWS_REGION or the shared AWS configuration")
	}
	client := s3.NewFromConfig(config, func(options *s3.Options) {
		options.UsePathStyle = true
		options.HTTPClient = awsbody.Client(options.HTTPClient)
		// The reader does a bare GET. Do not sign an x-amz-checksum-mode header.
		options.ResponseChecksumValidation = aws.ResponseChecksumValidationWhenRequired
	})
	return &s3Bucket{
		bucketScope: bucketScope{name: name, prefix: workspace.PackPrefix(repo)},
		client:      client,
		presign:     s3.NewPresignClient(client),
	}, nil
}

func (b *s3Bucket) list(ctx context.Context) (map[string]storedObject, []string, error) {
	pages := s3.NewListObjectsV2Paginator(b.client, &s3.ListObjectsV2Input{Bucket: aws.String(b.name), Prefix: aws.String(b.prefix)})
	objects := map[string]storedObject{}
	var ignored []string
	for pages.HasMorePages() {
		page, err := pages.NextPage(ctx)
		if err != nil {
			return nil, nil, fmt.Errorf("list %s in bucket %s: %w", b.prefix, b.name, err)
		}
		for _, found := range page.Contents {
			name := aws.ToString(found.Key)
			if _, err := b.clonePath(name); err != nil {
				ignored = append(ignored, name)
				continue
			}
			objects[name] = storedObject{
				Name: name, objectVersion: objectVersion{etag: aws.ToString(found.ETag), modified: aws.ToTime(found.LastModified)},
			}
		}
	}
	return objects, ignored, nil
}

func (b *s3Bucket) put(ctx context.Context, name string, local localObject) (bool, error) {
	if _, err := b.clonePath(name); err != nil {
		return false, err
	}
	if err := local.check(); err != nil {
		return false, fmt.Errorf("upload %s: %w", name, err)
	}
	checksum := base64.StdEncoding.EncodeToString(binary.BigEndian.AppendUint32(nil, local.CRC32C))
	lookup := &s3.HeadObjectInput{
		Bucket: aws.String(b.name), Key: aws.String(name), ChecksumMode: types.ChecksumModeEnabled,
	}
	object, err := b.client.HeadObject(ctx, lookup)
	switch {
	case err == nil:
		return false, b.checkStored(name, object, local, checksum)
	case s3Status(err) != http.StatusNotFound:
		return false, fmt.Errorf("read %s in bucket %s: %w", name, b.name, err)
	}

	putErr := b.upload(ctx, name, local, checksum)
	if putErr != nil && s3Status(putErr) != http.StatusPreconditionFailed {
		return false, fmt.Errorf("upload %s to bucket %s: %w", name, b.name, putErr)
	}
	object, err = b.client.HeadObject(ctx, lookup)
	if err != nil {
		return false, fmt.Errorf("confirm %s in bucket %s after its upload: %w", name, b.name, err)
	}
	if err := b.checkStored(name, object, local, checksum); err != nil {
		return false, err
	}
	return putErr == nil, nil
}

func (b *s3Bucket) checkStored(name string, object *s3.HeadObjectOutput, local localObject, checksum string) error {
	var field string
	switch {
	case object.ContentLength == nil || *object.ContentLength != local.Size:
		field = "size"
	case aws.ToString(object.ChecksumCRC32C) != checksum:
		field = "CRC32C"
	case object.Metadata[sha256Metadata] != local.SHA256:
		field = "SHA-256 metadata"
	default:
		return nil
	}
	return fmt.Errorf("bucket %s holds %s with a missing or different %s, so the cache cannot use it", b.name, name, field)
}

func (b *s3Bucket) upload(ctx context.Context, name string, local localObject, checksum string) error {
	file, err := os.Open(local.Path)
	if err != nil {
		return err
	}
	defer file.Close()
	info, err := file.Stat()
	if err != nil {
		return err
	}
	if info.Size() != local.Size {
		return fmt.Errorf("%s is no longer the %d bytes it was read as", local.Path, local.Size)
	}
	if local.Size > s3SingleUploadLimit {
		return b.uploadMultipart(ctx, name, file, local, checksum)
	}
	_, err = b.client.PutObject(ctx, &s3.PutObjectInput{
		Bucket: aws.String(b.name), Key: aws.String(name), Body: io.NewSectionReader(file, 0, local.Size),
		ContentLength: aws.Int64(local.Size), ContentType: aws.String(packContentType),
		IfNoneMatch: aws.String("*"), Metadata: map[string]string{sha256Metadata: local.SHA256},
		ChecksumAlgorithm: types.ChecksumAlgorithmCrc32c, ChecksumCRC32C: aws.String(checksum),
	})
	return err
}

func (b *s3Bucket) uploadMultipart(ctx context.Context, name string, file *os.File, local localObject, checksum string) (err error) {
	partSize := max(s3PartSize, (local.Size-1)/s3MaxParts+1)
	if partSize > s3MaxPartSize {
		return fmt.Errorf("the %d-byte file is larger than S3's maximum multipart upload", local.Size)
	}
	bucket, key := aws.String(b.name), aws.String(name)
	opened, err := b.client.CreateMultipartUpload(ctx, &s3.CreateMultipartUploadInput{
		Bucket: bucket, Key: key, ContentType: aws.String(packContentType),
		Metadata:          map[string]string{sha256Metadata: local.SHA256},
		ChecksumAlgorithm: types.ChecksumAlgorithmCrc32c, ChecksumType: types.ChecksumTypeFullObject,
	})
	if err != nil {
		return err
	}
	if aws.ToString(opened.UploadId) == "" {
		return errors.New("S3 returned no multipart upload ID")
	}
	defer func() {
		if err == nil {
			return
		}
		aborting, cancel := context.WithTimeout(context.WithoutCancel(ctx), s3AbortTimeout)
		defer cancel()
		_, abortErr := b.client.AbortMultipartUpload(aborting, &s3.AbortMultipartUploadInput{Bucket: bucket, Key: key, UploadId: opened.UploadId})
		if abortErr != nil && s3Status(abortErr) != http.StatusNotFound {
			err = fmt.Errorf("abort the multipart upload after %v: %w", err, abortErr)
		}
	}()

	parts := make([]types.CompletedPart, 0, (local.Size-1)/partSize+1)
	for offset := int64(0); offset < local.Size; offset += partSize {
		number := aws.Int32(int32(len(parts) + 1))
		length := min(partSize, local.Size-offset)
		part, err := b.client.UploadPart(ctx, &s3.UploadPartInput{
			Bucket: bucket, Key: key, UploadId: opened.UploadId, PartNumber: number,
			Body: io.NewSectionReader(file, offset, length), ContentLength: aws.Int64(length), ChecksumAlgorithm: types.ChecksumAlgorithmCrc32c,
		})
		if err != nil {
			return fmt.Errorf("upload part %d: %w", *number, err)
		}
		parts = append(parts, types.CompletedPart{PartNumber: number, ETag: part.ETag, ChecksumCRC32C: part.ChecksumCRC32C})
	}
	_, err = b.client.CompleteMultipartUpload(ctx, &s3.CompleteMultipartUploadInput{
		Bucket: bucket, Key: key, UploadId: opened.UploadId, MultipartUpload: &types.CompletedMultipartUpload{Parts: parts},
		IfNoneMatch: aws.String("*"), MpuObjectSize: aws.Int64(local.Size), ChecksumType: types.ChecksumTypeFullObject, ChecksumCRC32C: aws.String(checksum),
	})
	return err
}

func (b *s3Bucket) deleteObject(ctx context.Context, object storedObject) error {
	if _, err := b.clonePath(object.Name); err != nil {
		return err
	}
	if object.etag == "" || object.modified.IsZero() {
		return fmt.Errorf("retire %s: S3 listed no ETag or modification time", object.Name)
	}
	bucket, key := aws.String(b.name), aws.String(object.Name)
	current, err := b.client.HeadObject(ctx, &s3.HeadObjectInput{Bucket: bucket, Key: key})
	if s3Status(err) == http.StatusNotFound {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read %s in bucket %s before retirement: %w", object.Name, b.name, err)
	}
	if aws.ToString(current.ETag) != object.etag || !aws.ToTime(current.LastModified).Equal(object.modified) {
		return fmt.Errorf("retire %s: the S3 object changed since it was listed", object.Name)
	}
	version := aws.ToString(current.VersionId)
	if version == "" || version == "null" {
		return fmt.Errorf("retire %s: S3 object has no immutable version ID", object.Name)
	}
	// An identical reupload may reuse the ETag. Delete the exact version read above.
	_, err = b.client.DeleteObject(ctx, &s3.DeleteObjectInput{
		Bucket: bucket, Key: key, VersionId: aws.String(version),
	})
	if err != nil && s3Status(err) != http.StatusNotFound {
		return fmt.Errorf("delete %s from bucket %s: %w", object.Name, b.name, err)
	}
	return nil
}

func (b *s3Bucket) sign(ctx context.Context, name string) (string, error) {
	if _, err := b.clonePath(name); err != nil {
		return "", err
	}
	request, err := b.presign.PresignGetObject(ctx, &s3.GetObjectInput{Bucket: aws.String(b.name), Key: aws.String(name)}, s3.WithPresignExpires(signedLife))
	if err != nil {
		return "", fmt.Errorf("sign a download of %s: %w", name, err)
	}
	return request.URL, nil
}

func (*s3Bucket) close() error {
	return nil
}

func s3Status(err error) int {
	var response interface{ HTTPStatusCode() int }
	if errors.As(err, &response) {
		return response.HTTPStatusCode()
	}
	return 0
}
