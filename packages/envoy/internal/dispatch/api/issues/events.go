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
	"github.com/sjawhar/envoy/internal/dispatch/pmdoc"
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
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	answer, _, err := texttrees.PrepareDisplayResponse(r.Context(), func(ctx context.Context, schema pmdoc.Schema) (core.PreparedListAnswer, error) {
		return s.readIssueEventsResponse(r.WithContext(ctx), who, r.PathValue("key"), options, schema)
	})
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	s.WritePreparedListAnswer(w, answer)
}

func (s *Server) readIssueEventsResponse(r *http.Request, who model.Actor, key string, options core.EventListOptions, schema pmdoc.Schema) (core.PreparedListAnswer, error) {
	ctx := r.Context()
	trees := texttrees.Wanted(r)
	cut, atCut := asof.CutFrom(ctx)
	_, limited := core.RestrictedPersonViewer(ctx)
	answer := core.PreparedListAnswer{Private: limited}
	if !atCut && !limited {
		page, arguments, err := core.EventPage(ctx, core.IssueOwner(key), options)
		if err != nil {
			return core.PreparedListAnswer{}, err
		}
		basis, err := s.IssueEventBasis(ctx, page, arguments)
		if err != nil {
			return core.PreparedListAnswer{}, err
		}
		kept := core.ListAnswerKeyFor(r, eventFeedRoute, key, "")
		kept.Etag = s.eventFeedETag(who, basis, options, kept.Sight, trees, schema)
		var held bool
		answer, held = s.PrepareListAnswer(r, kept)
		if held {
			return answer, nil
		}
		answer.Keep = basis.held
	}
	events, err := s.ReadEvents(ctx, who, core.IssueOwner(key), options)
	if err != nil {
		return core.PreparedListAnswer{}, err
	}
	if err := core.EventPageAtTheCut(ctx, events); err != nil {
		return core.PreparedListAnswer{}, err
	}
	reader := s.ReadDisplayTrees(ctx, trees)
	core.AttachEventTrees(events, reader)
	reader.Resolve()
	if err := texttrees.DisplayError(ctx); err != nil {
		return core.PreparedListAnswer{}, err
	}
	answer.Body, err = core.EncodeListAnswer(core.ScopedEvents(events))
	if err == nil && atCut && !limited {
		answer.Etag = core.SightedTag(ctx, s.PastListETag(cut, answer.Body, trees, schema))
		answer.NotModified = core.RequestETagMatches(r, answer.Etag)
	}
	return answer, err
}

func (s *Server) eventFeedETag(who model.Actor, basis EventFeedBasis, options core.EventListOptions, sight string, trees bool, schema pmdoc.Schema) string {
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
	writeReaderScopes(hash, who, basis.scopes)
	return s.ListETagUnder(hash, trees, schema)
}

type EventFeedBasis struct {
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
	var basis EventFeedBasis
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

var childEventFeedDescription = " The feed leaves out child events (" + strings.Join(contracts.DispatchChildEventTypes(), ", ") +

	") when the caller cannot see the child's project. The limit counts only visible events. The ETag for a present read also depends on the projects the caller sees."

func eventScopeEvidence(alias string) string {
	return `concat_ws('|', ` + refs.ScopeEvidenceByKind(core.EventSourceKind(alias), store.CastableUUID(alias+`.payload->>'id'`)) +
		`, case when ` + core.EventQuotesAsk(alias) + ` then ` + refs.ScopeEvidence("ask", store.CastableUUID(alias+`.payload->>'ask_id'`)) + ` end)`
}
