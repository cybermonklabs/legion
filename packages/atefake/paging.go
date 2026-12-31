package atefake

import (
	"errors"
	"slices"
	"sort"

	ateapi "go.ate.dev/substrate/api/ateapi/v1"
	"google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"
	"google.golang.org/protobuf/proto"
)

var errInvalidPageToken = errors.New("invalid page token")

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
