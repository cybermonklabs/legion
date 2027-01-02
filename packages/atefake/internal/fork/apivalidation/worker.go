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

package apivalidation

import (
	"context"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/preview"
	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/resources"
	"go.ate.dev/substrate/api/ateapi/v1"
	"k8s.io/apimachinery/pkg/api/operation"
	"k8s.io/apimachinery/pkg/util/validation/field"
)

func ValidateListWorkerActorAssignmentsRequest(ctx context.Context, gates *preview.Gates, req *ateapi.ListWorkerActorAssignmentsRequest) field.ErrorList {
	op := MakeCreateOp(ctx, gates)
	return Validate_ListWorkerActorAssignmentsRequest(ctx, op, nil, req, nil)
}

func ValidateListWorkersRequest(ctx context.Context, gates *preview.Gates, req *ateapi.ListWorkersRequest) field.ErrorList {
	// Call the generated validation.
	op := MakeCreateOp(ctx, gates)
	return Validate_ListWorkersRequest(ctx, op, nil, req, nil)
}

func ValidateDeleteWorkerRequest(ctx context.Context, gates *preview.Gates, req *ateapi.DeleteWorkerRequest) field.ErrorList {
	// Call the generated validation. The preconditions in options are each
	// optional: a zero value waives that guard, so only non-zero values are
	// checked for shape.
	op := MakeCreateOp(ctx, gates)
	return Validate_DeleteWorkerRequest(ctx, op, nil, req, nil)
}

func ValidateDrainWorkerRequest(ctx context.Context, gates *preview.Gates, req *ateapi.DrainWorkerRequest) field.ErrorList {
	// Call the generated validation.
	op := MakeCreateOp(ctx, gates)
	return Validate_DrainWorkerRequest(ctx, op, nil, req, nil)
}

func ValidateCustom_ActorSandboxRuntime_SandboxClass(_ context.Context, _ operation.Operation, fldPath *field.Path, value, _ *string) field.ErrorList {
	return resources.ValidateSandboxClass(fldPath, *value)
}
