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
	"strings"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/reflect/protoreflect"
)

var controlUpdateMethodPrefix = "/" + ateapi.Control_ServiceDesc.ServiceName + "/Update"

func skipUnknownStatusField(fullMethod string, fd protoreflect.FieldDescriptor) bool {
	if !strings.HasPrefix(fullMethod, controlUpdateMethodPrefix) {
		return false
	}
	if !proto.HasExtension(fd.ContainingMessage().Options(), ateapi.E_Resource) {
		return false
	}
	return fd.Name() == "status"
}
