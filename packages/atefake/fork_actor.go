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

package atefake

import (
	"errors"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/apierror"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/resources"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/store"
)

func actorWriteError(actorRef resources.ActorRef, expectedUID string, err error) error {
	switch {
	case errors.Is(err, store.ErrUIDConflict):
		return actorUIDConflictError(actorRef, expectedUID, err)
	case errors.Is(err, store.ErrVersionConflict):
		return apierror.Aborted("concurrent update conflict, please retry").WithCause(err)
	case errors.Is(err, store.ErrNotFound):
		return apierror.NotFound("actor %s not found", actorRef).WithCause(err)
	case errors.Is(err, store.ErrPreconditionRequired):
		return apierror.InvalidArgument("while updating actor %s: %w", actorRef, err)
	}
	return err
}
