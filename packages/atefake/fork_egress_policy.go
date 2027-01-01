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
	"fmt"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/apierror"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/store"
	"go.ate.dev/substrate/api/ateapi/v1"
)

func mapEgressPolicyWrite(policy *ateapi.EgressPolicy, err error) (*ateapi.EgressPolicy, error) {
	switch {
	case err == nil:
		return policy, nil
	case errors.Is(err, store.ErrNotFound):
		return nil, apierror.NotFound("EgressPolicy not found").WithCause(err)
	case errors.Is(err, store.ErrAlreadyExists):
		return nil, apierror.AlreadyExists("EgressPolicy already exists").WithCause(err)
	case errors.Is(err, store.ErrVersionConflict):
		return nil, apierror.Aborted("EgressPolicy version conflict").WithCause(err)
	case errors.Is(err, store.ErrUIDConflict):
		return nil, apierror.Aborted("EgressPolicy UID conflict").WithCause(err)
	case errors.Is(err, store.ErrPreconditionRequired):
		return nil, apierror.InvalidArgument("EgressPolicy UID and version are required").WithCause(err)
	case errors.Is(err, store.ErrFailedPrecondition):
		return nil, apierror.FailedPrecondition("parent Actor does not exist").WithCause(err)
	default:
		return nil, fmt.Errorf("while writing EgressPolicy: %w", err)
	}
}
