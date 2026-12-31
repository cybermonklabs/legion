// Copyright 2026 The Agent Substrate Authors
//
// Licensed under the Apache License, Version 2.0 (the "License");
// you may not use this file except in compliance with the License.
// You may obtain a copy of the License at
//
//     http://www.apache.org/licenses/LICENSE-2.0
//
// Unless required by applicable law or agreed to in writing, software
// distributed under the License is distributed on an "AS IS" BASIS,
// WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
// See the License for the specific language governing permissions and
// limitations under the License.

// Package store contains common types for the persistence layer.
package store

import (
	"errors"
	"fmt"
	"go.ate.dev/substrate/api/ateapi/v1"
)

var (
	// ErrNotFound indicates that the given object is not present in the DB.
	ErrNotFound = errors.New("persistence: not found")

	// ErrAlreadyExists indicates that the object already exists in the DB.
	ErrAlreadyExists = errors.New("persistence: already exists")

	// ErrVersionConflict indicates a write lost to a concurrent one: either the
	// write was guarded on a version the stored object is no longer at, or the
	// store's own retry budget was exhausted losing the same race.
	ErrVersionConflict = errors.New("persistence: version conflict")

	// ErrFailedPrecondition indicates the object is not in the required state for the operation.
	ErrFailedPrecondition = errors.New("persistence: failed precondition")

	// ErrInvalidPageToken indicates that a list page token is malformed or was
	// issued for a different list operation or scope.
	ErrInvalidPageToken = errors.New("persistence: invalid page token")

	// ErrUIDConflict indicates a write was guarded on a uid the stored object does
	// not carry, meaning the name now addresses a different incarnation. Retrying
	// can never resolve it.
	ErrUIDConflict = errors.New("persistence: uid conflict")

	// ErrPreconditionRequired indicates an update was called with a precondition
	// missing either guard (uid or version). Blind writes are not accepted.
	ErrPreconditionRequired = errors.New("persistence: precondition required")
)

// Precondition holds validation checks that allow callers to enforce that
// a mutated resource has a given UID and/or version. Useful for implementing
// optimistic locking.
type Precondition struct {
	// A precondition that validates the mutated resource still has this
	// UID. If not set, no validation is performed.
	UID string
	// A precondition that validates the mutated resource still is at this
	// version. If not set, no validation is performed.
	Version int64
}

// hasResourceMetadata is an object the store addresses by atespace and name,
// and whose identity a caller can guard with a Precondition.
type hasResourceMetadata interface {
	GetMetadata() *ateapi.ResourceMetadata
}

// PreconditionFrom builds the guards from the object the caller observed: its
// uid and version.
func PreconditionFrom(observed hasResourceMetadata) Precondition {
	md := observed.GetMetadata()
	return Precondition{UID: md.GetUid(), Version: md.GetVersion()}
}

// ValidateRequired reports whether the precondition carries both guards.
//
// Returns an error matching ErrPreconditionRequired.
func (p Precondition) ValidateRequired() error {
	if p.UID == "" {
		return fmt.Errorf("%w: uid", ErrPreconditionRequired)
	}
	if p.Version == 0 {
		return fmt.Errorf("%w: version", ErrPreconditionRequired)
	}
	return nil
}

// Checks whether a given resource passes a given set of preconditions.
// An unset guard is not checked.
// The uid check is reported first: a new incarnation makes the version
// meaningless.
//
// Returns ErrUIDConflict or ErrVersionConflict.
func (p Precondition) Check(md *ateapi.ResourceMetadata) error {
	if p.UID != "" && p.UID != md.GetUid() {
		return ErrUIDConflict
	}
	if p.Version != 0 && p.Version != md.GetVersion() {
		return ErrVersionConflict
	}
	return nil
}
