package issues

import (
	"crypto/sha256"

	"fmt"
	"net/http"

	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const eventFeedV2Route = http.MethodGet + " /api/v2/issues/{key}/events"

type issueEventsV2Query struct {
	core.AsOfQuery          `dispatch:"private"`
	core.OwnerEventsV2Query `dispatch:"private"`
}

func (s *Server) eventFeedV2ETag(who model.Actor, basis EventFeedBasis, read core.OwnerEventsRead, sight string, trees bool) string {
	position := func(value *int64) string {
		if value == nil {
			return "none"
		}
		return strconv.FormatInt(*value, 10)
	}
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "version=v2\ncreated=%d\nlast_seq=%d\nafter=%s\nbefore=%s\ndescending=%t\nlimit=%d\noffset=%d\n",
		basis.createdAt.UnixMicro(), basis.lastSeq, position(read.After), position(read.Before), read.Sort.Descending, read.Page.Limit, read.Page.Offset)
	if sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", sight)
	}
	for _, id := range read.Ids {
		_, _ = fmt.Fprintf(hash, "id=%d\n", id)
	}
	for _, kind := range read.ExcludeTypes {
		_, _ = fmt.Fprintf(hash, "exclude_type=%s\n", kind)
	}
	writeReaderScopes(hash, who, basis.scopes)
	return s.ListETag(hash, trees)
}

func (s *Server) listIssueEventsV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	query := core.V2Query[issueEventsV2Query](r).OwnerEventsV2Query
	cut, atCut := asof.CutFrom(r.Context())
	selection, arguments := "", []any{key}
	if chosen, err := core.OwnerEventsReadOf(r, query, core.MaxIntegerColumn); err == nil && !atCut {
		if selection, _, arguments, _, err = core.OwnerEventsPage(r.Context(), core.IssueOwner(key), chosen); err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
	}
	generation := s.ListAnswerGeneration()
	basis, err := s.IssueEventBasis(r.Context(), selection, arguments)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if !basis.held {
		s.WriteHandlerError(w, r, core.Errorf(apicode.IssueNotFound, "no issue %s", key))
		return
	}
	read, err := core.OwnerEventsReadOf(r, query, int64(basis.lastSeq))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	trees := texttrees.Wanted(r)
	_, limited := core.RestrictedPersonViewer(r.Context())
	var kept core.ListAnswerKey
	if !limited && !atCut {
		kept = s.ListAnswerKeyFor(r, generation, eventFeedV2Route, key, "")
		kept.Etag = s.eventFeedV2ETag(who, basis, read, kept.Sight, trees)
		if core.AnswerNotModified(w, r, kept.Etag) {
			return
		}
		if s.ListAnswers.Answer(w, kept) {
			return
		}
	}
	events, err := s.ReadOwnerEventsV2(r.Context(), s.RequestReader(r), core.IssueOwner(key), read)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.EventPageAtTheCut(r.Context(), events.Items, "/items"); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), trees)
	core.AttachEventTrees(events.Items, reader)
	reader.Resolve()
	if limited {
		w.Header().Set("Cache-Control", "private, no-store")
		core.WriteJSON(w, http.StatusOK, core.ScopedEventPage(events))
		return
	}
	encoded, err := core.EncodeListAnswer(core.ScopedEventPage(events))
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if atCut {
		s.WritePastListAnswer(w, r, cut, encoded, trees)
		return
	}
	s.WriteListAnswer(w, kept, encoded, true)
}
