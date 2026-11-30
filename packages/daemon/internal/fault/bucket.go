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
		return 0
	}
	var api *googleapi.Error
	if errors.As(err, &api) {
		return Bucket(BucketCreate, api.Code, false)
	}
	return Transient
}

func Bucket(op Op, status int, metadata bool) Class {
	switch op {
	case BucketPackRead:
		// An unmarked 404 is an older cache deployment without /packs. A
		// marked 404 is that cache's own refusal and counts as unavailable.
		if status == http.StatusNotFound && !metadata {
			return Gone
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
		return 0
	}
	if status == http.StatusOK {
		return 0
	}
	if op == BucketPackRead && httpoutage.Is(status) {
		return Transient
	}
	return Permanent
}

func bucketOperations() []Operation {
	return []Operation{
		{BucketBoundary, BucketPackRead, Log, []KnownError{{"unmarked 404", Gone}, {"outage", Transient}, {"marked 404 or another non-200 answer", Permanent}}},
		{BucketBoundary, BucketRead, Log, []KnownError{{"non-200 answer", Permanent}}},
		{BucketBoundary, BucketCreate, Log, []KnownError{{"412", CallerFault}}},
		{BucketBoundary, BucketCacheIdentity, Log, []KnownError{{"401", CallerFault}}},
	}
}
