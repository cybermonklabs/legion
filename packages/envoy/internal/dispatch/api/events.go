package api

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/contracts"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/asof"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/refs"
	"github.com/sjawhar/envoy/internal/dispatch/retry"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

const (
	maxEventPage   = 200
	maxEventReplay = 1000
)

const eventSelect = `select e.id, e.issue_key, e.artifact_id::text, coalesce(e.project_key, i.project_key, ar.project_key, ''), e.seq, e.type, e.actor, e.notify, e.created_at, e.payload
	from events e
	left join issues i on i.key = e.issue_key
	left join artifacts ar on ar.id = e.artifact_id`

// listIssueEvents reads a page of an issue's activity feed. For current reads that see every
// project, the issue and page metadata name the selected ask IDs in the list cache. Both the
// conditional response and the byte lookup use a validator that checks those asks' current
// counts for this reader. The validator is shared only if all those counts match their public
// parts. A project-filtered read or one with unproven counts builds the page for the reader
// before checking a validator over its bytes, and keeps no response bytes.
// The metadata validator does not cover every field added elsewhere at read time.
//   - referenced_by_count follows the reading actor and its view of projects and files. A
//     write on another issue can change it without advancing this feed's event sequence.
func (s *server) listIssueEvents(w http.ResponseWriter, r *http.Request) {
	who, r, ok := s.countingReader(w, r)
	if !ok {
		return
	}
	options, err := parseEventListOptions(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	trees := wantsDisplayTrees(r)
	cut, atCut := asof.CutFrom(r.Context())
	var cached issueEventPage
	if !atCut && canKeepIssueEventPage(who) {
		lastSeq, createdAt, held, err := s.issueEventSequence(r.Context(), r.PathValue("key"))
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		if held {
			etag := s.eventFeedETag(lastSeq, createdAt, options, trees, countedProjects(who))
			cached = newIssueEventPage(r, eventFeedRoute, etag, lastSeq, createdAt)
			if s.answerKeptIssueEventPage(w, r, who, cached.key) {
				return
			}
			r = cached.collectCounts(r)
		}
	}
	events, err := s.readEvents(r.Context(), who, issueOwner(r.PathValue("key")), options)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := eventPageAtTheCut(r.Context(), events); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), trees)
	attachEventTrees(events, reader)
	reader.resolve()
	encoded, err := encodeListAnswer(events)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if atCut {
		s.writePastListAnswer(w, r, cut, encoded, trees)
		return
	}
	s.writeIssueEventPage(w, r, who, eventFeedRoute, encoded, trees, cached)
}

func canKeepIssueEventPage(who model.Actor) bool {
	return who.Viewer != nil && viewerSeesEveryRow(*who.Viewer)
}

type issueEventPage struct {
	key       listAnswerKey
	lastSeq   int
	createdAt time.Time
	counts    map[string]int
}

func newIssueEventPage(r *http.Request, route, etag string, lastSeq int, createdAt time.Time) issueEventPage {
	return issueEventPage{
		key: listAnswerKeyFor(r, route, r.PathValue("key"), etag), lastSeq: lastSeq, createdAt: createdAt,
	}
}

type eventPageCountsKey struct{}

func (p *issueEventPage) collectCounts(r *http.Request) *http.Request {
	return r.WithContext(context.WithValue(r.Context(), eventPageCountsKey{}, p))
}

func eventPageBasis(key listAnswerKey) listAnswerKey {
	key.eventBasis = true
	key.gzip = false
	return key
}

// The basis entry holds only the selected ask IDs, never a reader's counts. Recheck the counts
// before either shortcut; the response ETag also keys the bytes served to an unconditional GET.
func (s *server) answerKeptIssueEventPage(w http.ResponseWriter, r *http.Request, who model.Actor, key listAnswerKey) bool {
	if s.listAnswers == nil {
		return false
	}
	encoded, held := s.listAnswers.Get(eventPageBasis(key))
	if !held {
		return false
	}
	var ids []string
	if len(encoded) > 0 {
		ids = strings.Split(string(encoded), "\x00")
	}
	key.etag = s.issueEventCountETag(r.Context(), who, key.etag, ids, nil)
	if key.etag == "" {
		return false
	}
	if answerNotModified(w, r, key.etag) || s.listAnswers.answer(w, key) {
		return true
	}
	w.Header().Del("ETag")
	return false
}

// A cold page may be published under the count proof only if it selected the same feed and
// rendered the proved counts. A commit between the page read and the proof cannot put different
// bytes under the proof's ETag.
func (s *server) writeIssueEventPage(w http.ResponseWriter, r *http.Request, who model.Actor, route string, encoded listAnswerBytes, trees bool, page issueEventPage) {
	if page.key.etag != "" {
		lastSeq, createdAt, held, err := s.issueEventSequence(r.Context(), page.key.owner)
		if err == nil && held && lastSeq == page.lastSeq && createdAt.Equal(page.createdAt) {
			ids := slices.Sorted(maps.Keys(page.counts))
			etag := s.issueEventCountETag(r.Context(), who, page.key.etag, ids, page.counts)
			if etag != "" {
				// IDs come from Postgres jsonb payloads, which cannot hold a NUL.
				s.listAnswers.keep(eventPageBasis(page.key), listAnswerBytes(strings.Join(ids, "\x00")))
				if !answerNotModified(w, r, etag) {
					page.key.etag = etag
					s.writeListAnswer(w, page.key, encoded, true)
				}
				return
			}
		}
	}
	s.writeFreshEventPage(w, r, who, route, encoded, trees)
}

// issueEventCountETag hashes the exact counts of the page's asks, and also the count's bound
// actor where any count differs from its public part. On a cold read, rendered holds the counts
// already in the response. An empty tag means the proof failed or did not cover the whole page.
func (s *server) issueEventCountETag(ctx context.Context, who model.Actor, basis string, ids []string, rendered map[string]int) string {
	if len(ids) == 0 {
		return basis
	}
	statement := refs.KeptAskCountProof(ctx)
	if statement == "" {
		return ""
	}
	actor := refs.VisibilityArg(who)
	rows, err := s.deps.Store.Pool.Query(ctx, statement, ids, actor)
	if err != nil {
		return ""
	}
	defer rows.Close()
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "issue event counts %s\n", basis)
	personalized, seen := false, 0
	for rows.Next() {
		var id string
		var count int
		var public int64
		if err := rows.Scan(&id, &count, &public); err != nil || rendered != nil && rendered[id] != count {
			return ""
		}
		_, _ = fmt.Fprintf(hash, "%q=%d\n", id, count)
		personalized = personalized || int64(count) != public
		seen++
	}
	if rows.Err() != nil || seen != len(ids) {
		return ""
	}
	if personalized {
		bound, ok := actor.([]byte)
		if !ok {
			return ""
		}
		_, _ = fmt.Fprintf(hash, "actor=%q\n", bound)
	}
	return fmt.Sprintf(`"%x"`, hash.Sum(nil))
}

// A page without a count proof is validated from its freshly rendered bytes and reader scope.
func (s *server) writeFreshEventPage(w http.ResponseWriter, r *http.Request, who model.Actor, route string, encoded listAnswerBytes, trees bool) {
	hash := sha256.New()
	bound, _ := refs.VisibilityArg(who).([]byte)
	_, _ = fmt.Fprintf(hash, "%s current body\ncounted=%s\nactor=%q\n", route, countedProjects(who), bound)
	_, _ = hash.Write(encoded)
	etag := s.listETag(hash, trees)
	if !answerNotModified(w, r, etag) {
		s.writeListAnswer(w, listAnswerKeyFor(r, route, r.PathValue("key"), etag), encoded, false)
	}
}

// eventFeedETag hashes the metadata of one issue activity page: the issue, its newest sequence,
// the paging query and the scope of projects its asks are counted for (countedProjects).
// This is the response validator for a page without asks and the basis of the count proof for
// a page with asks. The validator is compared against the URL that gave it.
func (s *server) eventFeedETag(lastSeq int, createdAt time.Time, options eventListOptions, trees bool, counted string) string {
	hash := sha256.New()
	_, _ = fmt.Fprintf(hash, "created=%d\nlast_seq=%d\nafter=%d\nbefore=%d\nhas_before=%t\ndescending=%t\nlimit=%d\ncounted=%s\n",
		createdAt.UnixMicro(), lastSeq, options.after, options.before, options.hasBefore, options.descending, options.limit, counted)
	for _, id := range options.ids {
		_, _ = fmt.Fprintf(hash, "id=%d\n", id)
	}
	for _, kind := range options.excludeTypes {
		_, _ = fmt.Fprintf(hash, "exclude_type=%s\n", kind)
	}
	return s.listETag(hash, trees)
}

// countedProjects names the project scope of an event page's ask counts. The count's acting
// author or credential is separate (issueEventCountETag).
func countedProjects(who model.Actor) string {
	if who.Viewer == nil {
		return "none"
	}
	return refs.CountKey(*who.Viewer)
}

// issueEventSequence reads the issue's last event sequence and the creation time that separates
// issues that take the same key. An append advances the sequence in its own transaction.
func (s *server) issueEventSequence(ctx context.Context, key string) (int, time.Time, bool, error) {
	var lastSeq int
	var createdAt time.Time
	err := s.deps.Store.Pool.QueryRow(ctx,
		`select last_seq, created_at from issues where key = $1`, key).Scan(&lastSeq, &createdAt)
	if errors.Is(err, pgx.ErrNoRows) {
		return 0, time.Time{}, false, nil
	}
	if err != nil {
		return 0, time.Time{}, false, fmt.Errorf("read the issue's event sequence: %w", err)
	}
	return lastSeq, createdAt, true, nil
}

func (s *server) listEventLog(w http.ResponseWriter, r *http.Request) {
	who, r, ok := s.countingReader(w, r)
	if !ok {
		return
	}
	query := r.URL.Query()
	after, err := parseNonNegativeInt(query.Get("after"), "after")
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	limit, err := parseEventLimit(query.Get("limit"), maxEventReplay)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	through, err := s.sinceHorizon(asof.WithoutCut(r.Context()))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if _, atCut := asof.CutFrom(r.Context()); atCut {
		newest, err := s.newestEventIDAtTheCut(r.Context())
		if err != nil {
			s.writeHandlerError(w, r, err)
			return
		}
		through = min(through, newest)
	}
	events, err := s.readEventsAfterID(r.Context(), who, after, through, limit)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	if err := eventPageAtTheCut(r.Context(), events); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	reader := s.readDisplayTrees(r.Context(), wantsDisplayTrees(r))
	attachEventTrees(events, reader)
	reader.resolve()
	WriteJSON(w, http.StatusOK, events)
}

func parseEventListOptions(r *http.Request) (eventListOptions, error) {
	query := r.URL.Query()
	hasBefore := query.Has("before")
	if hasBefore && strings.TrimSpace(query.Get("before")) == "" {
		return eventListOptions{}, errorf(apicode.InvalidQuery, "before must be an integer from 0 to %d", maxIntegerColumn)
	}
	after, err := parseEventPosition(query.Get("after"), "after")
	if err != nil {
		return eventListOptions{}, err
	}
	before, err := parseEventPosition(query.Get("before"), "before")
	if err != nil {
		return eventListOptions{}, err
	}
	ids, err := parseEventIDs(query.Get("ids"))
	if err != nil {
		return eventListOptions{}, err
	}
	descending, err := parseEventOrder(query.Get("order"))
	if err != nil {
		return eventListOptions{}, err
	}
	limit, err := parseEventLimit(query.Get("limit"), maxEventPage)
	if err != nil {
		return eventListOptions{}, err
	}
	excludeTypes, err := parseEventExcludeTypes(query.Get("exclude_types"))
	if err != nil {
		return eventListOptions{}, err
	}
	if query.Has("after") && (hasBefore || descending) {
		return eventListOptions{}, errorf(apicode.InvalidQuery, "after cannot be combined with before or order=desc")
	}
	return eventListOptions{
		after:        after,
		before:       before,
		hasBefore:    hasBefore,
		descending:   descending || hasBefore,
		ids:          ids,
		limit:        limit,
		excludeTypes: excludeTypes,
	}, nil
}

type eventListOptions struct {
	after        int64
	before       int64
	hasBefore    bool
	descending   bool
	ids          []int64
	limit        int
	excludeTypes []string
}

func (options eventListOptions) excludeTypesCondition(arguments ...any) (string, []any) {
	if len(options.excludeTypes) == 0 {
		return "", arguments
	}
	arguments = append(arguments, options.excludeTypes)
	return fmt.Sprintf(" and not (e.type = any($%d))", len(arguments)), arguments
}

var childEventIssueKeyPattern = "^(" + strings.TrimSuffix(strings.TrimPrefix(contracts.ProjectKeyPattern, "^"), "$") + ")-[0-9]+$"

var childEventFeedDescription = " The feed leaves out child events (" + strings.Join(contracts.DispatchChildEventTypes(), ", ") +
	") when the caller cannot see the child's project. The limit counts only visible events. The ETag for a present read also depends on the projects the caller sees."

func childEventVisibility(ctx context.Context, arguments []any) (string, []any) {
	viewer, held := viewerFrom(ctx)
	if !held || viewerSeesEveryRow(viewer) {
		return "", arguments
	}
	arguments = append(arguments, contracts.DispatchChildEventTypes(), childEventIssueKeyPattern, access.VisibilityArgument(viewer))
	childProject := `substring(e.payload->>'` + contracts.DispatchChildKeyField + `' from $` + strconv.Itoa(len(arguments)-1) + `::text)`
	return ` and (not (e.type = any($` + strconv.Itoa(len(arguments)-2) + `::text[])) or ` +
		access.ProjectClause(childProject, "$"+strconv.Itoa(len(arguments))) + `)`, arguments
}

func (s *server) readEvents(ctx context.Context, who model.Actor, owner owner, options eventListOptions) ([]model.Event, error) {
	var predicate, ownerValue string
	switch {
	case owner.IssueKey != nil:
		predicate, ownerValue = "e.issue_key = $1", *owner.IssueKey
	case owner.ArtifactID != nil:
		predicate, ownerValue = "e.artifact_id = $1", *owner.ArtifactID
	default:
		return nil, errorf(apicode.OwnerInvalid, "owner requires exactly one issue or artifact")
	}
	conditions := func(arguments ...any) (string, []any) {
		exclude, arguments := options.excludeTypesCondition(arguments...)
		if owner.IssueKey == nil {
			return exclude, arguments
		}
		visible, arguments := childEventVisibility(ctx, arguments)
		return exclude + visible, arguments
	}
	if len(options.ids) > 0 {
		exclude, arguments := conditions(ownerValue, options.ids)
		return s.readEventRows(ctx, who, eventSelect+`
			where `+predicate+` and e.id = any($2)`+exclude+`
			order by e.seq asc
		`, arguments...)
	}
	if options.descending {
		if options.hasBefore {
			exclude, arguments := conditions(ownerValue, options.before, options.limit)
			return s.readEventRows(ctx, who, eventSelect+`
				where `+predicate+` and e.seq < $2`+exclude+`
				order by e.seq desc limit $3
			`, arguments...)
		}
		exclude, arguments := conditions(ownerValue, options.limit)
		return s.readEventRows(ctx, who, eventSelect+`
			where `+predicate+exclude+`
			order by e.seq desc limit $2
		`, arguments...)
	}
	exclude, arguments := conditions(ownerValue, options.after, options.limit)
	return s.readEventRows(ctx, who, eventSelect+`
		where `+predicate+` and e.seq > $2`+exclude+`
		order by e.seq asc limit $3
	`, arguments...)
}

func (s *server) readEventsAfterID(ctx context.Context, who model.Actor, after, through int64, limit int) ([]model.Event, error) {
	return s.readEventRows(ctx, who, eventSelect+`
		where e.id > $1 and e.id <= $2
		order by e.id asc limit $3
	`, after, through, limit)
}

func (s *server) readEventsAfterIDOnLog(ctx context.Context, who model.Actor, after int64, afterAt time.Time, through int64, limit int) ([]model.Event, error) {
	return s.readEventRows(ctx, who, eventSelect+`
		where e.id > $1 and e.id <= $2
		  and ($1 = 0 or exists (select 1 from events c where c.id = $1 and c.created_at = $4))
		order by e.id asc limit $3
	`, after, through, limit, afterAt)
}

func (s *server) eventLogUnbrokenThrough(ctx context.Context) (int64, error) {
	var through int64
	err := s.deps.Store.Pool.QueryRow(ctx, `
		select coalesce(
			(select min(n) - 1 from (select id, row_number() over (order by id) as n from events) numbered where id <> n),
			(select max(id) from events),
			0)
	`).Scan(&through)
	return through, err
}

const (
	eventFeedHeadWait        = 2 * time.Second
	eventFeedHeadFirstWait   = 10 * time.Millisecond
	eventFeedHeadLongestWait = 250 * time.Millisecond
)

var eventFeedHeadBackoff = retry.Backoff{Base: eventFeedHeadFirstWait, Cap: eventFeedHeadLongestWait}

var ErrEventHeadUnproven = errors.New("no event id is proven final yet: an event insert has been open since before every mark")

func (s *server) eventFeedHead(ctx context.Context) (int64, error) {
	floor, ok, _, err := s.writerFloor(ctx)
	if err != nil || ok || floor > 0 {
		return floor, err
	}
	polls := s.pollClock()
	deadline := polls.Now().Add(eventFeedHeadWait)
	for wait := eventFeedHeadBackoff.Next(0); polls.Now().Before(deadline); wait = eventFeedHeadBackoff.Next(wait) {
		if err := polls.Sleep(ctx, wait); err != nil {
			return 0, err
		}
		if floor, ok, _, err = s.writerFloor(ctx); err != nil || ok || floor > 0 {
			return floor, err
		}
	}
	slog.Warn("dispatch: whoami has no event_head to answer: no horizon is proven yet and an event insert of this database has been open since before every mark", "wait", eventFeedHeadWait)
	return 0, ErrEventHeadUnproven
}

func (s *server) readEventRows(ctx context.Context, who model.Actor, query string, arguments ...any) ([]model.Event, error) {
	rows, err := s.deps.Store.Pool.Query(ctx, query, arguments...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	events := []model.Event{}
	actors := [][]byte{}
	for rows.Next() {
		var event model.Event
		var actor, payload []byte
		if err := rows.Scan(
			&event.ID,
			&event.IssueKey,
			&event.ArtifactID,
			&event.Project,
			&event.Seq,
			&event.Type,
			&actor,
			&event.Notify,
			&event.CreatedAt,
			&payload,
		); err != nil {
			return nil, err
		}
		event.Payload = json.RawMessage(payload)
		events = append(events, event)
		actors = append(actors, actor)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for index, actor := range actors {
		if err := json.Unmarshal(actor, &events[index].Actor); err != nil {
			return nil, fmt.Errorf("decode event actor: %w", err)
		}
	}
	if err := s.attachAskEventFields(ctx, who, events); err != nil {
		return nil, err
	}
	if err := s.attachPostMarks(ctx, events); err != nil {
		return nil, err
	}
	return events, nil
}

var askEventKinds = func() map[string]bool {
	kinds := map[string]bool{}
	for _, kind := range asof.AskStateTypes() {
		kinds[kind] = true
	}
	return kinds
}()

func (s *server) attachPostMarks(ctx context.Context, events []model.Event) error {
	ids := map[refs.ItemKind][]string{}
	keys := make([]refs.EventPost, len(events))
	raws := make([]json.RawMessage, len(events))
	asked := map[refs.EventPost]bool{}
	for index := range events {
		if _, carriesBody := refs.EventPostKinds[events[index].Type]; !carriesBody {
			continue
		}
		raw, ok := events[index].Payload.(json.RawMessage)
		if !ok {
			return fmt.Errorf("decode %s payload: expected raw JSON", events[index].Type)
		}
		key, named := refs.EventPostOf(events[index].Type, raw)
		if !named {
			continue
		}
		keys[index], raws[index] = key, raw
		if asked[key] {
			continue
		}
		asked[key] = true
		ids[key.Kind] = append(ids[key.Kind], key.ID)
	}
	marks, err := refs.ReadEventPostMarks(ctx, s.deps.Store.Pool, ids)
	if err != nil {
		return err
	}
	if len(marks) == 0 {
		return nil
	}
	for index := range events {
		if raws[index] == nil {
			continue
		}
		post, found := marks[keys[index]]
		if !found {
			continue
		}
		encoded, err := refs.MarkEventPayload(events[index].Type, raws[index], post)
		if err != nil {
			return err
		}
		events[index].Payload = json.RawMessage(encoded)
	}
	return nil
}

type decodedAskEventPayload struct {
	event   *model.Event
	payload map[string]any
}

// is the ask's fact now, not the write's; the count is who's, and a payload many readers share
// (withSharedAskPayloads) carries none (queueAskCountsAndParts). Ask payloads are decoded because
// those fields are added, and an ask.answered payload's selected lists are read as model.AskAnswer
// reads them (normalizeAnsweredSelected); every other payload passes through as the database
// returned it.
func (s *server) attachAskEventFields(ctx context.Context, who model.Actor, events []model.Event) error {
	asks := []model.Ask{}
	payloads := []decodedAskEventPayload{}
	for index := range events {
		if !askEventKinds[events[index].Type] {
			continue
		}
		raw, ok := events[index].Payload.(json.RawMessage)
		if !ok {
			return fmt.Errorf("decode %s payload: expected raw JSON", events[index].Type)
		}
		payload := map[string]any{}
		if err := json.Unmarshal(raw, &payload); err != nil {
			return fmt.Errorf("decode %s payload: %w", events[index].Type, err)
		}
		if events[index].Type == "ask.answered" {
			if err := normalizeAnsweredSelected(raw, payload); err != nil {
				return err
			}
		}
		askID, ok := payload["id"].(string)
		if !ok || askID == "" {
			return fmt.Errorf("decode %s payload: ask id missing", events[index].Type)
		}
		shell, err := askEventShell(askID, raw)
		if err != nil {
			return err
		}
		asks = append(asks, shell)
		payloads = append(payloads, decodedAskEventPayload{event: &events[index], payload: payload})
	}
	askPointers := make([]*model.Ask, len(asks))
	for index := range asks {
		askPointers[index] = &asks[index]
	}
	if err := loadAskDetails(ctx, s.deps.Store.Pool, who, askPointers); err != nil {
		return err
	}
	page, _ := ctx.Value(eventPageCountsKey{}).(*issueEventPage)
	for index := range payloads {
		payloads[index].payload["opened_event_id"] = *asks[index].OpenedEventID
		// A payload many readers share (withSharedAskPayloads), and a read at a cut, reads no
		// count (queueAskCountsAndParts, queueAskDetails): the payload then carries none.
		if count := asks[index].ReferencedByCount; count != nil {
			payloads[index].payload[model.ReferencedByCountKey] = *count
			if page != nil {
				if page.counts == nil {
					page.counts = make(map[string]int)
				}
				page.counts[asks[index].ID] = *count
			}
		}
		attachAskEventPartIDs(payloads[index].payload, asks[index])
	}
	if err := s.attachAskDocumentArtifacts(ctx, payloads); err != nil {
		return err
	}
	for _, payload := range payloads {
		encoded, err := json.Marshal(payload.payload)
		if err != nil {
			return fmt.Errorf("encode %s payload: %w", payload.event.Type, err)
		}
		payload.event.Payload = json.RawMessage(encoded)
	}
	return nil
}

// sharedAskPayloadsKey marks a context whose event reads build payloads that every subscriber
// shares (withSharedAskPayloads).
type sharedAskPayloadsKey struct{}

// withSharedAskPayloads is ctx for an event read whose payloads go to every subscriber alike -
// the live stream's replay and the relay - so its asks carry no backlink count, which is one
// reader's (queueAskCountsAndParts, the one builder of an ask's details). It is the one way a read
// asks for that: a read that names no reader without it is refused (countReads), so a feed that
// forgets its reader fails rather than drop counts.
func withSharedAskPayloads(ctx context.Context) context.Context {
	return context.WithValue(ctx, sharedAskPayloadsKey{}, true)
}

// sharedAskPayloads is whether ctx reads payloads every subscriber shares (withSharedAskPayloads).
func sharedAskPayloads(ctx context.Context) bool {
	shared, _ := ctx.Value(sharedAskPayloadsKey{}).(bool)
	return shared
}

func askEventShell(askID string, raw json.RawMessage) (model.Ask, error) {
	var shell struct {
		Options []model.AskOption `json:"options"`
		Answer  *model.AskAnswer  `json:"answer"`
	}
	if err := json.Unmarshal(raw, &shell); err != nil {
		return model.Ask{}, fmt.Errorf("decode the options and answer of ask %s: %w", askID, err)
	}
	return model.Ask{ID: askID, Options: shell.Options, Answer: shell.Answer}, nil
}

func attachAskEventPartIDs(payload map[string]any, ask model.Ask) {
	if ask.Revision > 0 {
		payload["revision"] = ask.Revision
	}
	options, _ := payload["options"].([]any)
	for index, option := range options {
		entry, decoded := option.(map[string]any)
		if !decoded || ask.Options[index].ID == "" {
			continue
		}
		entry["id"] = ask.Options[index].ID
	}
	if ask.Answer == nil || ask.Answer.ID == "" {
		return
	}
	if answer, carried := payload["answer"].(map[string]any); carried {
		answer["id"] = ask.Answer.ID
	}
}

func normalizeAnsweredSelected(raw json.RawMessage, payload map[string]any) error {
	var answers struct {
		Answer         *model.AskAnswer `json:"answer"`
		PreviousAnswer *model.AskAnswer `json:"previous_answer"`
	}
	if err := json.Unmarshal(raw, &answers); err != nil {
		return fmt.Errorf("decode ask.answered answers: %w", err)
	}
	setSelected := func(key string, answer *model.AskAnswer) {
		if fields, ok := payload[key].(map[string]any); ok && answer != nil {
			fields["selected"] = answer.Selected
		}
	}
	setSelected("answer", answers.Answer)
	setSelected("previous_answer", answers.PreviousAnswer)
	return nil
}

func (s *server) attachAskDocumentArtifacts(ctx context.Context, eventPayloads []decodedAskEventPayload) error {
	payloads := map[string][]decodedAskEventPayload{}
	for _, eventPayload := range eventPayloads {
		payload := eventPayload.payload
		_, hasAnchor := payload["anchor"].(map[string]any)
		_, hasApproval := payload["approval"].(map[string]any)
		if !hasAnchor && !hasApproval {
			if payload["anchor"] != nil {
				return fmt.Errorf("decode %s payload: anchor must be an object", eventPayload.event.Type)
			}
			continue
		}
		askID, ok := payload["id"].(string)
		if !ok || askID == "" {
			return fmt.Errorf("decode %s payload: ask id missing", eventPayload.event.Type)
		}
		payloads[askID] = append(payloads[askID], eventPayload)
	}
	if len(payloads) == 0 {
		return nil
	}
	askIDs := make([]string, 0, len(payloads))
	for askID := range payloads {
		askIDs = append(askIDs, askID)
	}
	rows, err := s.deps.Store.Pool.Query(ctx, `
		select a.id::text, aa.project_key, aa.slug, aa.name, aa.is_primary,
			pa.project_key, pa.slug, pa.name, pa.is_primary
		from asks a
		left join artifacts aa on aa.id = `+store.CastableUUID(`a.anchor->>'artifact_id'`)+`
		left join artifacts pa on pa.id = (a.approval->>'artifact_id')::uuid
		where a.id::text = any($1)
	`, askIDs)
	if err != nil {
		return err
	}
	defer rows.Close()
	anchorArtifacts := make(map[string]model.AskAnchorArtifact, len(payloads))
	approvalArtifacts := make(map[string]model.AskAnchorArtifact, len(payloads))
	for rows.Next() {
		var askID string
		var anchor, approval nullableAskArtifactRef
		if err := rows.Scan(
			&askID,
			&anchor.project, &anchor.slug, &anchor.name, &anchor.primary,
			&approval.project, &approval.slug, &approval.name, &approval.primary,
		); err != nil {
			return err
		}
		if artifact := anchor.artifact(); artifact != nil {
			anchorArtifacts[askID] = *artifact
		}
		if artifact := approval.artifact(); artifact != nil {
			approvalArtifacts[askID] = *artifact
		}
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for askID, asks := range payloads {
		anchorArtifact, anchorFound := anchorArtifacts[askID]
		approvalArtifact, approvalFound := approvalArtifacts[askID]
		for _, ask := range asks {
			delete(ask.payload, "anchor_artifact")
			delete(ask.payload, "approval_artifact")
			if anchorFound {
				ask.payload["anchor_artifact"] = anchorArtifact
			}
			if approvalFound {
				ask.payload["approval_artifact"] = approvalArtifact
			}
		}
	}
	return nil
}

func parseNonNegativeInt(raw, field string) (int64, error) {
	if strings.TrimSpace(raw) == "" {
		return 0, nil
	}
	value, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || value < 0 {
		return 0, errorf(apicode.InvalidQuery, "%s must be a non-negative integer", field)
	}
	return value, nil
}

func parseEventPosition(raw, field string) (int64, error) {
	value, err := parseNonNegativeInt(raw, field)
	if err != nil || !fitsIntegerColumn(value) {
		return 0, errorf(apicode.InvalidQuery, "%s must be an integer from 0 to %d", field, maxIntegerColumn)
	}
	return value, nil
}

func parseEventLimit(raw string, most int) (int, error) {
	if strings.TrimSpace(raw) == "" {
		return most, nil
	}
	limit, err := strconv.Atoi(raw)
	if err != nil || limit < 1 || limit > most {
		return 0, errorf(apicode.InvalidQuery, "limit must be between 1 and %d", most)
	}
	return limit, nil
}

func parseEventOrder(raw string) (bool, error) {
	switch strings.TrimSpace(raw) {
	case "", "asc":
		return false, nil
	case "desc":
		return true, nil
	default:
		return false, errorf(apicode.InvalidQuery, "order must be asc or desc")
	}
}

func parseEventIDs(raw string) ([]int64, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 50 {
		return nil, errorf(apicode.InvalidQuery, "ids must include at most 50 values")
	}
	ids := make([]int64, len(parts))
	for index, part := range parts {
		id, err := strconv.ParseInt(strings.TrimSpace(part), 10, 64)
		if err != nil || id < 1 {
			return nil, errorf(apicode.InvalidQuery, "ids must be positive integers")
		}
		ids[index] = id
	}
	return ids, nil
}

func parseEventExcludeTypes(raw string) ([]string, error) {
	if strings.TrimSpace(raw) == "" {
		return nil, nil
	}
	parts := strings.Split(raw, ",")
	if len(parts) > 50 {
		return nil, errorf(apicode.InvalidQuery, "exclude_types must include at most 50 values")
	}
	kinds := make([]string, len(parts))
	for index, part := range parts {
		kind := strings.TrimSpace(part)
		if kind == "" {
			return nil, errorf(apicode.InvalidQuery, "exclude_types must not hold an empty value")
		}
		if _, known := slices.BinarySearch(contracts.DispatchEventTypes, kind); !known {
			return nil, errorf(apicode.InvalidQuery, "exclude_types must be event types Dispatch writes: %q is not one", kind)
		}
		kinds[index] = kind
	}
	slices.Sort(kinds)
	return slices.Compact(kinds), nil
}
