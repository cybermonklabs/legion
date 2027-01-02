package conversations

import (
	"context"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

// PostParts is what ReadPosts reads beside the members that every post has. At is the place of each post in the answer, as a JSON
// pointer: a read at a past time names by it the members that no record gives.
type PostParts struct {
	Trees, Deliveries, Replies bool
	At                         func(index int) string
}

// PostRead is a post with the parts that were asked for. Replies are those below it, oldest first, and nil where nobody asked.
type PostRead struct {
	displaymodel.CommentItem
	Replies []displaymodel.CommentItem
}

// ReadPosts reads the posts of ids on q alone, in the order of ids and each one once. An id that is no uuid, that no post has or
// that the admitted caller of ctx may not read is left out. The words of a post and their revision are of one moment; a caller that
// needs the other parts to be of it too gives a snapshot.
func (s *Server) ReadPosts(ctx context.Context, q core.Queryer, ids []string, parts PostParts) ([]PostRead, error) {
	reader, _, ok := core.AdmittedCallerIn(ctx)
	if !ok {
		return nil, core.ErrNoAdmittedCaller
	}
	asked := make([]string, 0, len(ids))
	listed := make(map[string]bool, len(ids))
	for _, id := range ids {
		whole, valid := access.CanonicalID(id)
		if !valid || listed[whole] {
			continue
		}
		listed[whole] = true
		asked = append(asked, whole)
	}
	if len(asked) == 0 {
		return []PostRead{}, nil
	}
	found, err := s.readCommentPosts(ctx, q, reader, asked, parts)
	if err != nil {
		return nil, err
	}
	posts := make([]PostRead, 0, len(found))
	for _, id := range asked {
		if post, held := found[id]; held {
			posts = append(posts, post)
		}
	}
	return posts, nil
}

func resolveTreesOn(q core.Queryer, reader *texttrees.Reader) {
	if tx, held := q.(pgx.Tx); held {
		reader.ResolveInSnapshot(tx)
		return
	}
	reader.ReadingOn(q).Resolve()
}
