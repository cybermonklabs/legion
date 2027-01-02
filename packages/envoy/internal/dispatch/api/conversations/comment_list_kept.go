package conversations

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/dispatchops/comments"
	"github.com/sjawhar/envoy/dispatchwire"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/conversationkit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
)

// keptShare is the part of an owner's comments that a page has to hold, as one in keptShare, for the server to read them all and keep
// them. That reading costs about as much as all the pages read by their ids, so a small page of a long list does not start it.
const keptShare = 4

// keptPage is the page that holds ids, all comments of owner, as the JSON of a comments.CommentList out of the rows that the server
// keeps of owner. It is nil where the page has to be read by its ids. The caller has judged the sight of owner in snapshot.
func (s *Server) keptPage(ctx context.Context, snapshot pgx.Tx, owner core.Owner, ids []string, parts PostParts, total int, next *string) ([]byte, error) {
	if _, atCut := asof.CutFrom(ctx); atCut || len(ids) == 0 {
		return nil, nil
	}
	who, _, admitted := core.AdmittedCallerIn(ctx)
	if !admitted {
		return nil, core.ErrNoAdmittedCaller
	}
	kit := conversationkit.Of(s.Server)
	basis, err := kit.ReadCommentListBasisOn(ctx, snapshot, owner)
	if err != nil {
		return nil, err
	}
	kept, err := kit.CommentItems(ctx, snapshot, who, owner, "", parts.Trees, basis, len(ids)*keptShare >= total)
	if err != nil || kept == nil {
		return nil, err
	}
	rows := kept.Among(ids)
	if len(rows) != len(ids) {
		return nil, fmt.Errorf("the kept comments of %v hold %d of the %d of a page of one snapshot", owner, len(rows), len(ids))
	}
	list, err := json.Marshal(comments.CommentList{List: dispatchwire.List[displaymodel.CommentItem]{Items: []displaymodel.CommentItem{}, Total: total, Next: next}})
	if err != nil {
		return nil, err
	}
	before, after, found := bytes.Cut(list, []byte(`[]`))
	if !found {
		return nil, fmt.Errorf("a list of no comments holds no empty items: %s", list)
	}
	size := len(list) + len(rows) + 1
	for _, row := range rows {
		size += len(row.Encoded)
	}
	page := append(append(make([]byte, 0, size), before...), '[')
	for index, row := range rows {
		if index > 0 {
			page = append(page, ',')
		}
		page = row.AppendItem(page, parts.Deliveries)
	}
	return append(append(append(page, ']'), after...), '\n'), nil
}
