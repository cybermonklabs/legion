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

package preview

import (
	"context"
)

type restrictedKey struct{}

// IsOptedOut reports whether the context has opted-out of using preview
// features.  By default, contexts are allowed to use preview, but some
// call-paths (e.g. public API) may restrict that, so we provide this mechanism
// to explicitly opt out.
func IsOptedOut(ctx context.Context) bool {
	restricted, _ := ctx.Value(restrictedKey{}).(bool)
	return restricted
}
