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

package resources

import (
	"github.com/sjawhar/legion/atefake/internal/fork/apierror"
	"github.com/sjawhar/legion/atefake/internal/fork/protoredact"
	"go.ate.dev/substrate/pkg/sandboxclass"
	"google.golang.org/protobuf/proto"
	"k8s.io/apimachinery/pkg/util/sets"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"reflect"
	"slices"
	"strings"
)

// ToAPIError turns validation errors into the InvalidArgument error an RPC
// handler responds with, or nil if errs is empty.
func ToAPIError(errs field.ErrorList) error {
	if len(errs) == 0 {
		return nil
	}
	return apierror.InvalidArgument("%s", validationMessage(errs))
}

// validationMessage renders errs as error text, with the debug_redact fields of
// proto bad values masked and nil entries dropped. It returns the same text as
// the aggregate's Error method, but joins the messages once, because that
// method appends each one to a growing string.
func validationMessage(errs field.ErrorList) string {
	agg := redactBadValues(errs).ToAggregate()
	if agg == nil {
		return "validation failed"
	}
	list := agg.Errors()
	if len(list) == 1 {
		return list[0].Error()
	}
	seen := sets.New[string]()
	msgs := make([]string, 0, len(list))
	for _, err := range list {
		if msg := err.Error(); !seen.Has(msg) {
			seen.Insert(msg)
			msgs = append(msgs, msg)
		}
	}
	if len(msgs) == 1 {
		return msgs[0]
	}
	return "[" + strings.Join(msgs, ", ") + "]"
}

// redactBadValues masks the debug_redact fields of any proto message an error
// carries as its bad value. A duplicate entry error carries the whole entry
// (an EnvVar with its value), and the error text renders it as JSON; the RPC
// interceptors log that text as a string, which the logging handler's proto
// redaction cannot see into. Nil entries are dropped, as rendering one panics.
// errs is left unmodified.
func redactBadValues(errs field.ErrorList) field.ErrorList {
	var out field.ErrorList
	copied := false
	for i, e := range errs {
		r := e
		if e != nil {
			if m, ok := e.BadValue.(proto.Message); ok {
				if masked, changed := protoredact.Redacted(m); changed {
					c := *e
					c.BadValue = masked
					r = &c
				}
			}
		}
		if !copied && (e == nil || r != e) {
			out = slices.Clone(errs[:i])
			copied = true
		}
		if copied && r != nil {
			out = append(out, r)
		}
	}
	if !copied {
		return errs
	}
	return out
}

// DeepEqual compares two values of any type, using proto.Equal if both are
// proto messages, and reflect.DeepEqual otherwise. Declarative validation's
// generated code reaches it through each generating package's ateDeepEqual.
func DeepEqual[T any](a, b T) bool {
	asProto := func(x any) proto.Message {
		pm, ok := x.(proto.Message)
		if !ok {
			return nil
		}
		return pm
	}

	if pa, pb := asProto(a), asProto(b); pa != nil && pb != nil {
		return proto.Equal(pa, pb)
	}
	return reflect.DeepEqual(a, b)
}

// ValidateSandboxClass requires one of the sandboxclass values. An empty value
// is left to the required tag.
func ValidateSandboxClass(fldPath *field.Path, value string) field.ErrorList {
	if value == "" || sandboxclass.Valid(value) {
		return nil
	}
	return field.ErrorList{field.NotSupported(fldPath, value, sandboxclass.All())}
}
