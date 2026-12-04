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
	return bucketClass(op, bucketInput{status: status})
}

// BucketPackManifest distinguishes an older cache without /packs (an
// unmarked 404) from a cache that refused the request (a marked 404).
func BucketPackManifest(status int, metadata bool) Class {
	return bucketClass(BucketPackRead, bucketInput{status, metadata})
}

type bucketInput struct {
	status   int
	metadata bool
}

func bucketClass(op Op, input bucketInput) Class {
	if r := matchRule(op, bucketRows[:], input); r != nil {
		return r.class
	}
	if bucketOK.matches(input) {
		return bucketOK.class
	}
	return bucketRefusal.class
}

var (
	bucketOK     = rule[bucketInput]{matches: func(a bucketInput) bool { return a.status == http.StatusOK }}
	bucketOutage = rule[bucketInput]{input: "outage", class: Transient, matches: func(a bucketInput) bool {
		return httpoutage.Is(a.status)
	}}
	bucketRefusal = rule[bucketInput]{input: "other non-200 answer", class: Permanent}
)

var bucketRows = [...]ruleRow[bucketInput]{
	{BucketPackRead, Log, []rule[bucketInput]{
		{input: "unmarked 404", class: Gone, matches: func(a bucketInput) bool {
			return a.status == http.StatusNotFound && !a.metadata
		}},
		bucketOK, bucketOutage, bucketRefusal,
	}},
	{BucketRead, Log, []rule[bucketInput]{bucketOK, bucketOutage, bucketRefusal}},
	{BucketCreate, Log, []rule[bucketInput]{
		// Another uploader satisfied the precondition first; read its object.
		{input: "412", class: CallerFault, matches: func(a bucketInput) bool {
			return a.status == http.StatusPreconditionFailed
		}},
		bucketOK, bucketRefusal,
	}},
	{BucketCacheIdentity, Log, []rule[bucketInput]{
		{input: "401", class: CallerFault, matches: func(a bucketInput) bool {
			return a.status == http.StatusUnauthorized
		}},
		{class: NoFault},
	}},
}

func bucketOperations() []Operation {
	return ruleOperations(BucketBoundary, bucketRows[:])
}
