package api

import (
	"cmp"
	"errors"
	"net/http"
	"net/url"
	"strconv"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
)

// Pointer fields preserve absence separately from an explicitly empty singleton query value.
// The decoder owns query-key validation, repeated scalar validation and numeric-boolean parsing.
type issueTreeV2Query struct {
	View           *string  `query:"view" enum:"conversation,graph,spec,verification,decisions"`
	Kind           []string `query:"kind"`
	V              *string  `query:"v"`
	Cursor         *string  `query:"cursor"`
	CommentsBefore *string  `query:"comments_before"`
	Frame          *bool    `query:"frame" bool:"numeric"`
}

func (s *server) getIssueTreeV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.actingReader(w, r)
	if !ok {
		return
	}
	query := v2Query[issueTreeV2Query](r)
	values := url.Values{}
	for key, value := range map[string]*string{"view": query.View, "v": query.V, "cursor": query.Cursor, "comments_before": query.CommentsBefore} {
		if value != nil {
			values.Set(key, *value)
		}
	}
	values["kind"] = query.Kind
	// A nil slice is absent, not an explicitly empty kind filter.
	if query.Kind == nil {
		delete(values, "kind")
	}
	if query.Frame != nil {
		values.Set("frame", strconv.FormatBool(*query.Frame))
	}
	asked, err := parseIssueTreeQuery(values, who)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	walk, err := s.readIssueTree(r.Context(), who, r.PathValue("key"), asked)
	if err != nil {
		if errors.Is(err, pgx.ErrNoRows) {
			err = errorf(apicode.IssueNotFound, "issue not found")
		}
		s.writeHandlerError(w, r, err)
		return
	}
	planner := newTreePagePlanner(s, r.Context(), wantsDisplayTrees(r), walk, asked, min(cmp.Or(s.deps.TreePageNodes, contracts.TreePageMaxNodes), contracts.TreePageMaxNodes))
	s.writeIssueTreePage(w, r, planner)
}
