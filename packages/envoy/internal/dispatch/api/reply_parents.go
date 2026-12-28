package api

import (
	"bytes"
	"cmp"
	"context"
	"fmt"
	"maps"
	"slices"
	"sync"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	jsonSpace      = " \t\r\n"
	quotedUUIDSize = len(`"00000000-0000-0000-0000-000000000000"`)
)

// postMembers are the members that name a post. Where there is no post, an optional member is left out (model.AskRewriteEdit)
// and any other is null. A hidden post is written in the same way, so that nothing tells of it.
var postMembers = [...]struct {
	name     []byte
	optional bool
}{
	{name: []byte(`"in_reply_to"`)},
	{name: []byte(`"reply_id"`)},
	{name: []byte(`"broadcast_id"`)},
	{name: []byte(`"question_message"`), optional: true},
}

type namedPost struct {
	id         string
	start, end int
	member     int
	optional   bool
}

func namedPosts(encoded []byte) []namedPost {
	var named []namedPost
	for _, member := range postMembers {
		for at := 0; ; {
			found := bytes.Index(encoded[at:], member.name)
			if found < 0 {
				break
			}
			start := at + found
			at = start + len(member.name)
			if start > 0 && encoded[start-1] == '\\' {
				continue
			}
			value, isMember := bytes.CutPrefix(bytes.TrimLeft(encoded[at:], jsonSpace), []byte(":"))
			value = bytes.TrimLeft(value, jsonSpace)
			if !isMember || len(value) < quotedUUIDSize || value[0] != '"' || value[quotedUUIDSize-1] != '"' {
				continue
			}
			id, err := uuid.ParseBytes(value[1 : quotedUUIDSize-1])
			if err != nil {
				continue
			}
			at = len(encoded) - len(value) + quotedUUIDSize
			named = append(named, namedPost{id: id.String(), start: at - quotedUUIDSize, end: at, member: start, optional: member.optional})
		}
	}
	slices.SortFunc(named, func(a, b namedPost) int { return cmp.Compare(a.start, b.start) })
	return named
}

func blankPosts(encoded []byte, named []namedPost, readable map[string]bool) ([]byte, bool) {
	var shown []byte
	at := 0
	for _, post := range named {
		if readable[post.id] {
			continue
		}
		if post.optional {
			start, end := withItsComma(encoded, post.member, post.end)
			shown, at = append(shown, encoded[at:start]...), end
			continue
		}
		shown = append(append(shown, encoded[at:post.start]...), "null"...)
		at = post.end
	}
	if at == 0 {
		return encoded, false
	}
	return append(shown, encoded[at:]...), true
}

// withItsComma widens the member at start to end by the comma that parts it from the member before it, or from the one
// after it where it is the first.
func withItsComma(encoded []byte, start, end int) (int, int) {
	if before := bytes.TrimRight(encoded[:start], jsonSpace); bytes.HasSuffix(before, []byte(",")) {
		return len(before) - 1, end
	}
	if after, parted := bytes.CutPrefix(bytes.TrimLeft(encoded[end:], jsonSpace), []byte(",")); parted {
		return start, len(encoded) - len(bytes.TrimLeft(after, jsonSpace))
	}
	return start, end
}

func (s *server) hideNamedPosts(ctx context.Context, encoded []byte) ([]byte, bool, error) {
	viewer := viewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return encoded, false, nil
	}
	named := namedPosts(encoded)
	if len(named) == 0 {
		return encoded, false, nil
	}
	ids := make([]string, len(named))
	for index, post := range named {
		ids[index] = post.id
	}
	readable, err := s.readablePosts(ctx, viewer, ids)
	if err != nil {
		return nil, false, err
	}
	shown, blanked := blankPosts(encoded, named, readable)
	return shown, blanked, nil
}

type askedPostsKey struct{}

type askedPosts struct {
	mu       sync.Mutex
	sees     []string
	open     bool
	readable map[string]bool
}

const readablePostsStatement = `
	select id::text from messages where id = any($1::uuid[])
	union all
	select id::text from comments where id = any($1::uuid[])
	union all
	select id::text from broadcasts where id = any($1::uuid[])`

func (s *server) readablePosts(ctx context.Context, viewer model.Viewer, ids []string) (map[string]bool, error) {
	asked, _ := ctx.Value(askedPostsKey{}).(*askedPosts)
	if asked == nil {
		asked = &askedPosts{}
	}
	asked.mu.Lock()
	defer asked.mu.Unlock()
	if asked.open != viewer.Open || !slices.Equal(asked.sees, viewer.Sees) {
		asked.sees, asked.open, asked.readable = viewer.Sees, viewer.Open, nil
	}
	slices.Sort(ids)
	ids = slices.DeleteFunc(slices.Compact(ids), func(id string) bool {
		_, known := asked.readable[id]
		return known
	})
	if len(ids) == 0 {
		return asked.readable, nil
	}
	ctx = store.WithViewer(asof.WithoutCut(ctx), store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
	rows, err := s.deps.Store.Pool.Query(ctx, readablePostsStatement, ids)
	if err != nil {
		return nil, fmt.Errorf("read which named posts the caller sees: %w", err)
	}
	read, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read which named posts the caller sees: %w", err)
	}
	readable := make(map[string]bool, len(asked.readable)+len(ids))
	maps.Copy(readable, asked.readable)
	for _, id := range ids {
		readable[id] = false
	}
	for _, id := range read {
		readable[id] = true
	}
	asked.readable = readable
	return readable, nil
}
