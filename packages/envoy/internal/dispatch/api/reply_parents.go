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

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	jsonSpace      = " \t\r\n"
	quotedUUIDSize = len(`"00000000-0000-0000-0000-000000000000"`)
)

// postMembers each name one post by its id: the message that an answer answers, the answer that a
// delivery got, and the broadcast that sent a message.
var postMembers = [...][]byte{[]byte(`"in_reply_to"`), []byte(`"reply_id"`), []byte(`"broadcast_id"`)}

type namedPost struct {
	id         string
	start, end int
}

// namedPosts finds each post that a member of postMembers names in encoded, at any depth, and where
// its value stands, in the order of encoded.
func namedPosts(encoded []byte) []namedPost {
	var named []namedPost
	for _, name := range postMembers {
		for at := 0; ; {
			found := bytes.Index(encoded[at:], name)
			if found < 0 {
				break
			}
			start := at + found
			at = start + len(name)
			// Inside a text the member's own quotes are escaped.
			if start > 0 && encoded[start-1] == '\\' {
				continue
			}
			value, member := bytes.CutPrefix(bytes.TrimLeft(encoded[at:], jsonSpace), []byte(":"))
			value = bytes.TrimLeft(value, jsonSpace)
			if !member || len(value) < quotedUUIDSize || value[0] != '"' || value[quotedUUIDSize-1] != '"' {
				continue
			}
			id, err := uuid.ParseBytes(value[1 : quotedUUIDSize-1])
			if err != nil {
				continue
			}
			at = len(encoded) - len(value) + quotedUUIDSize
			named = append(named, namedPost{id: id.String(), start: at - quotedUUIDSize, end: at})
		}
	}
	slices.SortFunc(named, func(a, b namedPost) int { return cmp.Compare(a.start, b.start) })
	return named
}

// blankPosts replaces with null each of named that readable does not hold.
func blankPosts(encoded []byte, named []namedPost, readable map[string]bool) ([]byte, bool) {
	var shown []byte
	at := 0
	for _, post := range named {
		if readable[post.id] {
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

// hideNamedPosts blanks the posts that encoded names and ctx's viewer may not read. An answer that
// quotes nothing follows its own writer, so a reader can see it without the message it answers, and
// that message without the answer. A broadcast is hidden whole while one of its recipients is, so a
// message to another of them stays without it.
func (s *server) hideNamedPosts(ctx context.Context, encoded []byte) ([]byte, bool, error) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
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

// askedPosts keeps what a request has read about posts for one viewer. The events of a page are projected before
// the page is written, and its answer names the same posts again.
type askedPosts struct {
	mu       sync.Mutex
	sees     []string
	open     bool
	readable map[string]bool
}

// A comment's delivery names its answer, a comment, in the member that a message's delivery uses.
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
