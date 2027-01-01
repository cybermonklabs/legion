package issues

import (
	"crypto/sha256"
	"fmt"
	"net/http"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/api/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/documentkit"
	"github.com/sjawhar/envoy/internal/dispatch/api/issues/issuekit"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/platform/routing"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const eventListRoute = http.MethodGet + " /api/v2/issues/{key}/event-list"

// IssueEventsEntry is the case of GET /api/v2/events for the events of one issue.
func IssueEventsEntry(s *core.Server) core.RouteRow {
	return core.RouteRow{
		Method: http.MethodGet, Pattern: "/issues/{key}/event-list", Caller: routing.Caller{Kind: routing.CallerSignedIn}, Versions: routing.OnlyV2,
		Sight: routing.SightPath,
		Read: core.AnswersAtACut(s.DeclaredRead("GET /api/v1/issues/{key}/events"),
			"At a cut the route pages only the events written at or before the cut. For callers who are not limited members, the ETag covers the cut and the answer's own bytes. "+core.AsOfEventLogAtACut),
		AbsentFields: asof.EventLogFields("/items/*"),
		Description: core.OwnerEventListText + "For callers who are not limited members, the ETag covers the issue's event sequence, the query, the caller and what " +
			"decides the documents the page's texts resolve against. For a limited member the server recomputes the filtered page and tags the response " +
			"bytes. 404 ISSUE_NOT_FOUND for an issue that does not exist." + issuekit.LimitedEventAudience + childEventFeedDescription +
			" types and exclude_types take such a row under that type alone.",
		Handler:  (&Server{Server: s}).listIssueEventList,
		Resource: "events", Kind: routing.KindLog, Position: core.EventIDPosition,
		Query:  core.OwnerEventListQuery{},
		List:   routing.ListBounds{Default: core.MaxEventReplay, Max: core.MaxEventReplay},
		Orders: core.EventListOrders, OwnPage: core.EventListOwnPage,
		Shape:       core.RouteShape{Status: http.StatusOK, Response: core.EventList{}},
		Refusals:    core.OwnerEventListRefusals(documentkit.IssueMissingRefusal),
		RefusalForm: routing.RefusalProblem,
	}
}

func (s *Server) eventListETag(r *http.Request, who model.Actor, basis EventFeedBasis, sight string, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "list=events\naddress=%s?%s\ncreated=%d\nlast_seq=%d\n",
		r.URL.EscapedPath(), core.SentQuery(r).Encode(), basis.createdAt.UnixMicro(), basis.lastSeq)
	if sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", sight)
	}
	writeReaderScopes(hash, who, basis.scopes)
	return s.ListETag(hash, trees)
}

func (s *Server) listIssueEventList(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	cut, atCut := asof.CutFrom(r.Context())
	trees := texttrees.Wanted(r)
	begun := s.Hooks.BeginListRead()
	var rows core.EventRows
	var kept core.ListAnswerKey
	var writeKept func(http.ResponseWriter)
	var limited bool
	err := s.Deps.Store.Pool.InSnapshot(r.Context(), func(tx pgx.Tx) error {
		ctx, err := access.SeenIssueV2(r.Context(), tx, r)
		if err != nil {
			return err
		}
		r = r.WithContext(ctx)
		read, err := core.OwnerEventListReadOf(r)
		if err != nil {
			return err
		}
		if _, limited = core.RestrictedPersonViewer(ctx); !limited && !atCut {
			selection, arguments, err := read.Selection(ctx, core.IssueOwner(key))
			if err != nil {
				return err
			}
			basis, err := s.IssueEventBasis(ctx, tx, selection, arguments)
			if err != nil {
				return err
			}
			kept = core.ListAnswerKeyFor(r, eventListRoute, key, "", begun)
			kept.Etag = s.eventListETag(r, who, basis, kept.Sight, trees)
			if core.IfNoneMatchMatches(r.Header.Values("If-None-Match"), core.SightedTag(ctx, kept.Etag)) {
				return nil
			}
			if writeKept = s.ListAnswers.Kept(kept); writeKept != nil {
				return nil
			}
		}
		rows, err = s.ReadOwnerEventRows(r, tx, core.IssueOwner(key), read)
		return err
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !limited && !atCut && core.AnswerNotModified(w, r, kept.Etag) {
		return
	}
	if writeKept != nil {
		writeKept(w)
		return
	}
	page, err := s.EventListOf(r, rows, trees)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if limited {
		w.Header().Set("Cache-Control", "private, no-store")
		core.WriteTreesJSON(w, r, page)
		return
	}
	if atCut {
		s.WritePastListAnswer(w, r, cut, page, trees)
		return
	}
	s.WriteListAnswer(w, r, kept, page, true)
}
