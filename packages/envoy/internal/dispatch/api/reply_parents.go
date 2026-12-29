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

	"github.com/sjawhar/envoy/internal/contracts"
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
// and any other is null. A hidden post is written in the same way, so that nothing tells of it. A reply_id stands in the
// delivery to an agent, so it also says that the agent wrote the post.
var postMembers = [...]struct {
	name              []byte
	optional, isReply bool
}{
	{name: []byte(`"in_reply_to"`)},
	{name: []byte(`"reply_id"`), isReply: true},
	{name: []byte(`"broadcast_id"`)},
	{name: []byte(`"question_message"`), optional: true},
}

type namedPost struct {
	id                string
	start, end        int
	member            int
	optional, isReply bool
}

// postSight is whether a caller reads a post, and who wrote it where they do.
type postSight struct {
	reads  bool
	writer contracts.DispatchWorkflowActor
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
			named = append(named, namedPost{id: id.String(), start: at - quotedUUIDSize, end: at, member: start, optional: member.optional, isReply: member.isReply})
		}
	}
	slices.SortFunc(named, func(a, b namedPost) int { return cmp.Compare(a.start, b.start) })
	return named
}

// replyWriters are the writers that blankPosts judges.
func replyWriters(named []namedPost, posts map[string]postSight) []contracts.DispatchWorkflowActor {
	var writers []contracts.DispatchWorkflowActor
	for _, post := range named {
		if sight := posts[post.id]; post.isReply && sight.reads {
			writers = append(writers, sight.writer)
		}
	}
	return writers
}

// blankPosts gives null for a post that the caller does not read, and for the reply to a delivery whose writer hides from
// them: null is what a delivery without a reply holds.
func blankPosts(encoded []byte, named []namedPost, posts map[string]postSight, hides func(contracts.DispatchWorkflowActor) bool) ([]byte, bool) {
	var shown []byte
	at := 0
	for _, post := range named {
		if sight := posts[post.id]; sight.reads && !(post.isReply && hides(sight.writer)) {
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

// hideNamedPosts puts texts through blankPosts for ctx's reader, and says whether it changed one.
func hideNamedPosts(ctx context.Context, q store.Queryer, texts [][]byte) (bool, error) {
	viewer := viewerFrom(ctx)
	if access.SeesEveryRow(viewer) {
		return false, nil
	}
	named := make([][]namedPost, len(texts))
	for index, text := range texts {
		named[index] = namedPosts(text)
	}
	every := slices.Concat(named...)
	if len(every) == 0 {
		return false, nil
	}
	posts, err := readablePosts(ctx, q, viewer, every)
	if err != nil {
		return false, err
	}
	hides, err := hiddenAgents(ctx, q, viewer, replyWriters(every, posts))
	if err != nil {
		return false, err
	}
	changed := false
	for index := range texts {
		var blanked bool
		texts[index], blanked = blankPosts(texts[index], named[index], posts, hides)
		changed = changed || blanked
	}
	return changed, nil
}

type askedPostsKey struct{}

type askedPosts struct {
	mu    sync.Mutex
	sees  []string
	open  bool
	posts map[string]postSight
}

const readablePostsStatement = `
	select id::text, author from messages where id = any($1::uuid[])
	union all
	select id::text, author from comments where id = any($1::uuid[])
	union all
	select id::text, author from broadcasts where id = any($1::uuid[])`

func readablePosts(ctx context.Context, q store.Queryer, viewer model.Viewer, named []namedPost) (map[string]postSight, error) {
	asked, _ := ctx.Value(askedPostsKey{}).(*askedPosts)
	if asked == nil {
		asked = &askedPosts{}
	}
	asked.mu.Lock()
	defer asked.mu.Unlock()
	if asked.open != viewer.Open || !slices.Equal(asked.sees, viewer.Sees) {
		asked.sees, asked.open, asked.posts = viewer.Sees, viewer.Open, nil
	}
	var ids []string
	for _, post := range named {
		if _, known := asked.posts[post.id]; !known {
			ids = append(ids, post.id)
		}
	}
	slices.Sort(ids)
	ids = slices.Compact(ids)
	if len(ids) == 0 {
		return asked.posts, nil
	}
	ctx = store.WithViewer(asof.WithoutCut(ctx), store.Viewer{
		Sees: viewer.Sees, Person: viewer.Person, Session: viewer.Session, HeldTo: viewer.HeldTo, Open: viewer.Open,
	})
	rows, err := q.Query(ctx, readablePostsStatement, ids)
	if err != nil {
		return nil, fmt.Errorf("read which named posts the caller sees: %w", err)
	}
	posts := make(map[string]postSight, len(asked.posts)+len(ids))
	maps.Copy(posts, asked.posts)
	for _, id := range ids {
		posts[id] = postSight{}
	}
	var id string
	var writer model.Actor
	if _, err := pgx.ForEachRow(rows, []any{&id, &writer}, func() error {
		posts[id] = postSight{reads: true, writer: workflowActor(writer)}
		writer = model.Actor{}
		return nil
	}); err != nil {
		return nil, fmt.Errorf("read which named posts the caller sees: %w", err)
	}
	asked.posts = posts
	return posts, nil
}
