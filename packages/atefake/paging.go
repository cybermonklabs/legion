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

// The page token and page size rule are copied from the pinned fork's
// cmd/ateapi/internal/store/atepg/pagetoken.go and
// cmd/ateapi/internal/controlapi/pagination.go, which Go's internal rule keeps
// from being imported. TestPagingCopiesTheFork fails when they drift. page
// continues strictly after the last returned key, as the fork's keyset queries do.

package atefake

import (
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"sort"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var errInvalidPageToken = errors.New("invalid page token")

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
		return pageToken{}, fmt.Errorf("%w: %v", errInvalidPageToken, err)
	}
	var token pageToken
	if err := json.Unmarshal(b, &token); err != nil {
		return pageToken{}, fmt.Errorf("%w: %v", errInvalidPageToken, err)
	}
	if token.Version != pageTokenVersion {
		return pageToken{}, fmt.Errorf("%w: unsupported version %d", errInvalidPageToken, token.Version)
	}
	if token.Kind != wantKind {
		return pageToken{}, fmt.Errorf("%w: for %q, used with %q", errInvalidPageToken, token.Kind, wantKind)
	}
	if token.Scope != wantScope {
		return pageToken{}, fmt.Errorf("%w: for scope %q, used with scope %q", errInvalidPageToken, token.Scope, wantScope)
	}
	if len(token.Last) != wantKeyParts {
		return pageToken{}, fmt.Errorf("%w: got %d key parts, want %d", errInvalidPageToken, len(token.Last), wantKeyParts)
	}
	return token, nil
}

const maxPageSize = 1000

func effectivePageSize(requested int32) int32 {
	if requested == 0 || requested > maxPageSize {
		return maxPageSize
	}
	return requested
}

type listing struct {
	kind     resourceKind
	scope    string
	keyParts int
}

func page[T proto.Message](opt *ateapi.ListOptions, l listing, rows []T, key func(T) []string) ([]T, string, error) {
	if opt.GetPageSize() < 0 {
		return nil, "", status.Error(codes.InvalidArgument, "invalid page_size")
	}
	size := int(effectivePageSize(opt.GetPageSize()))
	token, err := decodePageToken(opt.GetPageToken(), l.kind, l.scope, l.keyParts)
	if err != nil {
		return nil, "", status.Error(codes.InvalidArgument, "invalid page_token")
	}
	slices.SortFunc(rows, func(a, b T) int { return slices.Compare(key(a), key(b)) })
	if token.Last != nil {
		rows = rows[sort.Search(len(rows), func(i int) bool { return slices.Compare(key(rows[i]), token.Last) > 0 }):]
	}
	next := ""
	if len(rows) > size {
		rows = rows[:size]
		next = encodePageToken(l.kind, l.scope, key(rows[size-1]))
	}
	result := make([]T, len(rows))
	for i, r := range rows {
		result[i] = proto.CloneOf(r)
	}
	return result, next, nil
}
