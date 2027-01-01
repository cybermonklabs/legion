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
	"encoding/base64"
	"encoding/json"
	"fmt"

	"github.com/cybermonklabs/legion/packages/atefake/internal/fork/store"
)

const pageTokenVersion = 1

type resourceKind string

const (
	kindActor        resourceKind = "actor"
	kindWorker       resourceKind = "worker"
	kindWorkerAssign resourceKind = "worker-assignment"
)

type pageToken struct {
	Version int          `json:"v"`
	Kind    resourceKind `json:"kind"`
	Scope   string       `json:"scope"`
	Last    []string     `json:"last"`
}

func encodePageToken(kind resourceKind, scope string, last []string) string {
	b, _ := json.Marshal(pageToken{Version: pageTokenVersion, Kind: kind, Scope: scope, Last: last})
	return base64.StdEncoding.EncodeToString(b)
}

func decodePageToken(tokenStr string, wantKind resourceKind, wantScope string, wantKeyParts int) (pageToken, error) {
	if tokenStr == "" {
		return pageToken{Version: pageTokenVersion, Kind: wantKind, Scope: wantScope}, nil
	}
	b, err := base64.StdEncoding.DecodeString(tokenStr)
	if err != nil {
		return pageToken{}, fmt.Errorf("%w: %v", store.ErrInvalidPageToken, err)
	}
	var token pageToken
	if err := json.Unmarshal(b, &token); err != nil {
		return pageToken{}, fmt.Errorf("%w: %v", store.ErrInvalidPageToken, err)
	}
	if token.Version != pageTokenVersion {
		return pageToken{}, fmt.Errorf("%w: unsupported version %d", store.ErrInvalidPageToken, token.Version)
	}
	if token.Kind != wantKind {
		return pageToken{}, fmt.Errorf("%w: for %q, used with %q", store.ErrInvalidPageToken, token.Kind, wantKind)
	}
	if token.Scope != wantScope {
		return pageToken{}, fmt.Errorf("%w: for scope %q, used with scope %q", store.ErrInvalidPageToken, token.Scope, wantScope)
	}
	if len(token.Last) != wantKeyParts {
		return pageToken{}, fmt.Errorf("%w: got %d key parts, want %d", store.ErrInvalidPageToken, len(token.Last), wantKeyParts)
	}
	return token, nil
}
