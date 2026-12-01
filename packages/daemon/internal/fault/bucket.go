package fault

import (
	"errors"
	"net/http"

	"github.com/sjawhar/envoy/httpoutage"
	"google.golang.org/api/googleapi"
)

const BucketBoundary Boundary = "bucket"

const (
	BucketPackRead      Op = "read_cache_pack_manifest"
	BucketRead          Op = "read_bucket_answer"
	BucketCreate        Op = "create_bucket_object"
	BucketCacheIdentity Op = "authenticate_repository_cache"
)

// BucketUpload reads the Google Storage SDK's HTTP error for a conditional create.
func BucketUpload(err error) Class {
	if err == nil {
		return NoFault
	}
	var api *googleapi.Error
	if errors.As(err, &api) {
		return Bucket(BucketCreate, api.Code)
	}
	return Transient
}

func Bucket(op Op, status int) Class {
	switch op {
	case BucketPackRead:
		return BucketPackManifest(status, false)
	case BucketRead:
		if httpoutage.Is(status) {
			return Transient
		}
	case BucketCreate:
		// Another uploader satisfied the precondition first; read its object.
		if status == http.StatusPreconditionFailed {
			return CallerFault
		}
	case BucketCacheIdentity:
		if status == http.StatusUnauthorized {
			return CallerFault
		}
		return NoFault
	}
	if status == http.StatusOK {
		return NoFault
	}
	return Permanent
}

// BucketPackManifest distinguishes an older cache without /packs (an
// unmarked 404) from a cache that refused the request (a marked 404).
func BucketPackManifest(status int, metadata bool) Class {
	if status == http.StatusNotFound && !metadata {
		return Gone
	}
	if status == http.StatusOK {
		return NoFault
	}
	if httpoutage.Is(status) {
		return Transient
	}
	return Permanent
}

func bucketOperations() []Operation {
	return []Operation{
		{BucketBoundary, BucketPackRead, Log, []KnownError{{"unmarked 404", Gone}, {"outage", Transient}, {"marked 404 or another non-200 answer", Permanent}}},
		{BucketBoundary, BucketRead, Log, []KnownError{{"outage", Transient}, {"other non-200 answer", Permanent}}},
		{BucketBoundary, BucketCreate, Log, []KnownError{{"412", CallerFault}}},
		{BucketBoundary, BucketCacheIdentity, Log, []KnownError{{"401", CallerFault}}},
	}
}
