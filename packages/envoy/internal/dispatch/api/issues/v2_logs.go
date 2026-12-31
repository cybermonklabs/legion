package issues

import (
	"context"
	"crypto/sha256"

	"fmt"
	"net/http"

	"strconv"

	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/model"

	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

const eventFeedV2Route = http.MethodGet + " /api/v2/issues/{key}/events"

func (s *Server) eventFeedV2ETag(who model.Actor, basis EventFeedBasis, read core.OwnerEventsRead, sight string, trees bool, schema pmdoc.Schema) string {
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
	return s.ListETagUnder(hash, trees, schema)
}

func (s *Server) listIssueEventsV2(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	answer, _, err := texttrees.PrepareDisplayResponse(r.Context(), func(ctx context.Context, schema pmdoc.Schema) (core.PreparedListAnswer, error) {
		return s.readIssueEventsV2Response(r.WithContext(ctx), who, schema)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WritePreparedListAnswer(w, answer)
}

func (s *Server) readIssueEventsV2Response(r *http.Request, who model.Actor, schema pmdoc.Schema) (core.PreparedListAnswer, error) {
	key := r.PathValue("key")
	query := core.V2Query[core.OwnerEventsV2Query](r)
	selection, arguments := "", []any{key}
	if chosen, err := core.OwnerEventsReadOf(r, query, core.MaxIntegerColumn); err == nil {
		if selection, _, arguments, _, err = core.OwnerEventsPage(r.Context(), core.IssueOwner(key), chosen); err != nil {
			return core.PreparedListAnswer{}, err
		}
	}
	basis, err := s.IssueEventBasis(r.Context(), selection, arguments)
	if err != nil {
		return core.PreparedListAnswer{}, err
	}
	if !basis.held {
		return core.PreparedListAnswer{}, core.Errorf(apicode.IssueNotFound, "no issue %s", key)
	}
	read, err := core.OwnerEventsReadOf(r, query, int64(basis.lastSeq))
	if err != nil {
		return core.PreparedListAnswer{}, err
	}
	trees := texttrees.Wanted(r)
	_, limited := core.RestrictedPersonViewer(r.Context())
	answer := core.PreparedListAnswer{Private: limited}
	if !limited {
		kept := core.ListAnswerKeyFor(r, eventFeedV2Route, key, "")
		kept.Etag = s.eventFeedV2ETag(who, basis, read, kept.Sight, trees, schema)
		var held bool
		answer, held = s.PrepareListAnswer(r, kept)
		if held {
			return answer, nil
		}
		answer.Keep = true
	}
	events, err := s.ReadOwnerEventsV2(r.Context(), s.RequestReader(r), core.IssueOwner(key), read)
	if err != nil {
		return core.PreparedListAnswer{}, err
	}
	reader := s.ReadDisplayTrees(r.Context(), trees)
	core.AttachEventTrees(events.Items, reader)
	reader.Resolve()
	if err := texttrees.DisplayError(r.Context()); err != nil {
		return core.PreparedListAnswer{}, err
	}
	answer.Body, err = core.EncodeListAnswer(core.ScopedEventPage(events))
	return answer, err
}
