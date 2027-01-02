package issues

import (
	"context"
	"crypto/sha256"

	"errors"
	"fmt"

	"net/http"

	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"

	"github.com/sjawhar/envoy/internal/dispatch/api/core"

	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"

	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/texttrees"
)

func (s *Server) listIssueEvents(w http.ResponseWriter, r *http.Request) {
	who, ok := s.ActingReader(w, r)
	if !ok {
		return
	}
	options, err := core.ParseEventListOptions(r)
	if err == nil {
		options.Criteria, err = core.CriteriaAskedV1(r)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	key := r.PathValue("key")
	trees := texttrees.Wanted(r)
	cut, atCut := asof.CutFrom(r.Context())
	_, limited := core.RestrictedPersonViewer(r.Context())
	var kept core.ListAnswerKey
	issueHeld := false
	if !atCut && !limited {
		page, arguments, err := core.EventPage(r.Context(), core.IssueOwner(key), options)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		basis, err := s.IssueEventBasis(r.Context(), page, arguments)
		if err != nil {
			s.WriteHandlerError(w, r, err)
			return
		}
		kept = core.ListAnswerKeyFor(r, eventFeedRoute, key, "", basis.begun)
		kept.Etag = s.eventFeedETag(who, basis, options, kept.Sight, trees)
		if core.AnswerNotModified(w, r, kept.Etag) {
			return
		}
		if s.ListAnswers.Answer(w, kept) {
			return
		}
		issueHeld = basis.held
	}
	events, err := s.ReadEvents(r.Context(), who, core.IssueOwner(key), options)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	if err := core.EventPageAtTheCut(r.Context(), events); err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	reader := s.ReadDisplayTrees(r.Context(), trees)
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	list := core.ScopedEvents(events)
	if limited {
		w.Header().Set("Cache-Control", "private, no-store")
		core.WriteTreesJSON(w, r, list)
		return
	}
	if atCut {
		s.WritePastListAnswer(w, r, cut, list, trees)
		return
	}
	s.WriteListAnswer(w, r, kept, list, issueHeld)
}

func (s *Server) eventFeedETag(who model.Actor, basis EventFeedBasis, options core.EventListOptions, sight string, trees bool) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "created=%d\nlast_seq=%d\nafter=%d\nbefore=%d\nhas_before=%t\ndescending=%t\nlimit=%d\n",
		basis.createdAt.UnixMicro(), basis.lastSeq, options.After, options.Before, options.HasBefore, options.Descending, options.Limit)
	if sight != "" {
		_, _ = fmt.Fprintf(hash, "sight=%s\n", sight)
	}
	for _, id := range options.Ids {
		_, _ = fmt.Fprintf(hash, "id=%d\n", id)
	}
	for _, kind := range options.ExcludeTypes {
		_, _ = fmt.Fprintf(hash, "exclude_type=%s\n", kind)
	}
	if options.Criteria {
		_, _ = fmt.Fprintf(hash, "include=%s\n", core.EventIncludeCriteria)
	}
	writeReaderScopes(hash, who, basis.scopes)
	return s.ListETag(hash, trees)
}

type EventFeedBasis struct {
	begun     core.ListReadBegun
	lastSeq   int
	createdAt time.Time
	scopes    string
	held      bool
}

func (s *Server) IssueEventBasis(ctx context.Context, page string, arguments []any) (EventFeedBasis, error) {
	query := issueEventBasisNoPage
	if page != "" {
		query = issueEventBasisHead + page + issueEventBasisTail
	}
	basis := EventFeedBasis{begun: s.Hooks.BeginListRead()}
	err := s.Deps.Store.Pool.QueryRow(ctx, query, arguments...).Scan(&basis.lastSeq, &basis.createdAt, &basis.scopes)
	if errors.Is(err, pgx.ErrNoRows) {
		return EventFeedBasis{}, nil
	}
	if err != nil {
		return EventFeedBasis{}, fmt.Errorf("read the issue's event sequence: %w", err)
	}
	basis.held = true
	return basis, nil
}

var (
	issueEventBasisHead = `select i.last_seq, i.created_at, coalesce((select md5(string_agg(` + eventScopeEvidence("p") + `, ',' order by p.seq))
			from (select e.seq, e.type, e.payload from events e`
	issueEventBasisTail   = `) p), '') from issues i where i.key = $1`
	issueEventBasisNoPage = `select i.last_seq, i.created_at, ''::text from issues i where i.key = $1`
)

var childEventFeedDescription = " A child event (" + strings.Join(contracts.DispatchChildEventTypes(), ", ") +
	") of a child whose project the caller cannot see is a row of type " + contracts.DispatchWithheldEvent + ": it keeps the event's id, seq and time, its payload is empty, " +
	"and its actor is the same on each such row. The limit counts it. An event that tells what became of a delivery (" +
	strings.Join(contracts.DispatchReceiptEventTypes(), ", ") + ") to a role of a project that the caller cannot see is such a row too, unless the delivery reached the caller. " +
	"The ETag for a present read also depends on the projects the caller sees."

func eventScopeEvidence(alias string) string {
	return `concat_ws('|', ` + refs.ScopeEvidenceByKind(core.EventSourceKind(alias), store.CastableUUID(alias+`.payload->>'id'`)) +
		`, case when ` + core.EventQuotesAsk(alias) + ` then ` + refs.ScopeEvidence("ask", store.CastableUUID(alias+`.payload->>'ask_id'`)) + ` end)`
}
