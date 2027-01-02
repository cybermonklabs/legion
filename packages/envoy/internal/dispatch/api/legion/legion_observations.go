package legion

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type legionObservationsQuery struct {
	From        time.Time  `query:"from" required:"true"`
	To          time.Time  `query:"to" required:"true"`
	CompareFrom *time.Time `query:"compare_from"`
	CompareTo   *time.Time `query:"compare_to"`
	Issue       *string    `query:"issue"`
	Field       *string    `query:"field"`
	Limit       int        `query:"limit" min:"1" max:"1000" default:"1000"`
	Offset      int        `query:"offset" min:"0" default:"0"`
}

type legionObservationItem struct {
	Issue      string          `json:"issue"`
	Field      string          `json:"field"`
	Value      json.RawMessage `json:"value"`
	ObservedAt time.Time       `json:"observed_at"`
}

const legionObservationsMaxLimit = 1000

const legionObservationsFrom = `
  from legion_observations
 where project = $1
   and ((observed_at >= $2 and observed_at < $3)
        or (observed_at >= $6 and observed_at < $7))
   and ($4::text is null or issue_key = $4)
   and ($5::text is null or field = $5)`

const legionObservationsWithoutSettings = legionObservationsFrom + `
   and field <> '` + legion.FieldSettings + `'`

const (
	legionObservationsCount = `select count(*)`
	legionObservationsPage  = `select issue_key, field, value, observed_at`
	legionObservationsOrder = `
 order by observed_at, id
 limit $8 offset $9`
)

const LegionObservationsCountQuery = legionObservationsCount + legionObservationsFrom

const LegionObservationsPageQuery = legionObservationsPage + legionObservationsFrom + legionObservationsOrder

const (
	legionSeenObservationsCount = legionObservationsCount + legionObservationsWithoutSettings + `
   and issue_key = any($8::text[]) and id <> all($9::bigint[])`
	legionSeenObservationsPage = legionObservationsPage + legionObservationsWithoutSettings + `
   and issue_key = any($10::text[]) and id <> all($11::bigint[])` + legionObservationsOrder
)

const legionObservationForm = `case
	when field in ('` + legion.FieldPhase + `', '` + legion.FieldStepRole + `') or starts_with(field, '` + legion.ClaimFieldPrefix + `') then 'string'
	when field in ('` + legion.FieldSlot + `', '` + legion.FieldGeneration + `') then 'number'
	when starts_with(field, '` + legion.InTurnFieldPrefix + `') then 'boolean'
end`

const legionObservationsBatch = 100

const legionObservationsBefore = `
declare repeated_observations no scroll cursor for
select held.id, held.issue_key, held.field, held.value, earlier.value
  from (select id, project, issue_key, field, value, observed_at` + legionObservationsWithoutSettings + `
           and issue_key = any($8::text[])
           and jsonb_typeof(value) is distinct from ` + legionObservationForm + `) held
 cross join lateral (
       select o.value
         from legion_observations o
        where o.project = held.project and o.issue_key = held.issue_key and o.field = held.field
          and o.observed_at < held.observed_at
        order by o.observed_at desc
        limit 1) earlier`

func (s *Server) listLegionObservations(w http.ResponseWriter, r *http.Request) {
	pool, err := s.ReadyPool()
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	query, err := readLegionObservationsQuery(r)
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	window := []any{project, query.From, query.To, query.Issue, query.Field, query.CompareFrom, query.CompareTo}
	reader, err := s.RequestViewer(r.Context())
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	var items []legionObservationItem
	var total int
	if access.SeesEveryRow(reader) {
		items, total, err = readLegionObservations(r.Context(), pool, LegionObservationsCountQuery, LegionObservationsPageQuery, query, window)
	} else {
		items, total, err = readSeenLegionObservations(r.Context(), pool, project, query, window)
	}
	if err != nil {
		s.WriteHandlerError(w, r, err)
		return
	}
	core.WriteJSON(w, http.StatusOK, core.NewPage(items, total, core.PageQuery{Limit: query.Limit, Offset: query.Offset}))
}

func readLegionObservations(ctx context.Context, q store.Queryer, count, page string, query legionObservationsQuery, window []any, sight ...any) ([]legionObservationItem, int, error) {
	var total int
	if err := q.QueryRow(ctx, count, slices.Concat(window, sight)...).Scan(&total); err != nil {
		return nil, 0, err
	}
	rows, err := q.Query(ctx, page, slices.Concat(window, []any{query.Limit, query.Offset}, sight)...)
	if err != nil {
		return nil, 0, err
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (legionObservationItem, error) {
		var item legionObservationItem
		err := row.Scan(&item.Issue, &item.Field, &item.Value, &item.ObservedAt)
		item.ObservedAt = item.ObservedAt.UTC()
		return item, err
	})
	return items, total, err
}

func readSeenLegionObservations(ctx context.Context, pool *store.Pool, project string, query legionObservationsQuery, window []any) ([]legionObservationItem, int, error) {
	tx, err := pool.Snapshot(ctx)
	if err != nil {
		return nil, 0, err
	}
	defer tx.Rollback(ctx)
	ctx, reader, err := core.SnapshotViewerOf(ctx, tx)
	if err != nil {
		return nil, 0, err
	}
	if !reader.Reads(project) {
		return nil, 0, core.ErrProjectNotFound()
	}
	misses, err := core.MissesProject(ctx, tx, reader)
	if err != nil {
		return nil, 0, err
	}
	if !misses {
		return readLegionObservations(ctx, tx, LegionObservationsCountQuery, LegionObservationsPageQuery, query, window)
	}
	issues, err := seenObservedIssues(ctx, tx, window)
	if err != nil {
		return nil, 0, err
	}
	repeated, err := repeatedObservations(ctx, tx, reader, slices.Concat(window, []any{issues}))
	if err != nil {
		return nil, 0, err
	}
	items, total, err := readLegionObservations(ctx, tx, legionSeenObservationsCount, legionSeenObservationsPage, query, window, issues, repeated)
	if err != nil {
		return nil, 0, err
	}
	return items, total, holdObservationsToSight(ctx, tx, reader, items)
}

func seenObservedIssues(ctx context.Context, q store.Queryer, window []any) ([]string, error) {
	rows, err := q.Query(ctx, `select distinct issue_key`+legionObservationsFrom, window...)
	if err != nil {
		return nil, err
	}
	keys, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, err
	}
	seen, err := core.SeenIssueKeys(ctx, q, slices.DeleteFunc(keys, func(key string) bool { return key == legion.AdmissionKey }))
	return append(seen, legion.AdmissionKey), err
}

func repeatedObservations(ctx context.Context, tx pgx.Tx, reader model.Viewer, window []any) ([]int64, error) {
	defer core.AuthTimeOf(ctx).Span()()
	if _, err := tx.Exec(ctx, legionObservationsBefore, window...); err != nil {
		return nil, fmt.Errorf("walk the observations that a reader may find unchanged: %w", err)
	}
	repeated := []int64{}
	for {
		rows, err := tx.Query(ctx, fmt.Sprintf(`fetch %d from repeated_observations`, legionObservationsBatch), pgx.QueryExecModeExec)
		if err != nil {
			return nil, err
		}
		var pairs []legionObservationItem
		ids, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (int64, error) {
			var id int64
			var held, earlier legionObservationItem
			err := row.Scan(&id, &held.Issue, &held.Field, &held.Value, &earlier.Value)
			earlier.Issue, earlier.Field = held.Issue, held.Field
			pairs = append(pairs, held, earlier)
			return id, err
		})
		if err != nil {
			return nil, err
		}
		if err := holdObservationsToSight(ctx, tx, reader, pairs); err != nil {
			return nil, err
		}
		for index, id := range ids {
			if bytes.Equal(pairs[2*index].Value, pairs[2*index+1].Value) {
				repeated = append(repeated, id)
			}
		}
		if len(ids) < legionObservationsBatch {
			return repeated, nil
		}
	}
}

func holdObservationsToSight(ctx context.Context, q store.Queryer, reader model.Viewer, items []legionObservationItem) error {
	admissions, waits := make([]*legion.Admission, len(items)), make([]*legion.WaitDetail, len(items))
	var keys []string
	var named []*legion.WaitDetail
	for index, item := range items {
		if observedNothing(item.Value) {
			continue
		}
		switch item.Field {
		case legion.FieldAdmission:
			admissions[index] = legion.AdmissionOf(item.Value)
			keys = append(keys, core.LegionAdmissionIssueKeys(admissions[index])...)
		case legion.FieldTree:
			keys = append(keys, legion.JSONString(item.Value))
		case legion.FieldWaitingOn:
			if waits[index] = core.DaemonWaitOf(item.Issue, item.Value); waits[index] != nil {
				named = append(named, waits[index])
			}
		}
	}
	seenKeys, err := core.SeenIssues(ctx, q, keys)
	if err != nil {
		return err
	}
	waitSeen, err := core.LegionWaitsSeen(ctx, q, reader, named)
	if err != nil {
		return err
	}
	var holds []*legion.HeldIssue
	for _, admission := range admissions {
		if admission == nil {
			continue
		}
		for index := range admission.Held {
			if hold := &admission.Held[index]; seenKeys[hold.Issue] {
				holds = append(holds, hold)
			}
		}
	}
	if err := core.WithholdLegionHolds(ctx, q, holds); err != nil {
		return err
	}
	for index := range items {
		item := &items[index]
		if observedNothing(item.Value) {
			continue
		}
		shown := false
		switch field := item.Field; {
		case field == legion.FieldAdmission:
			core.FilterLegionAdmission(admissions[index], seenKeys, nil)
			item.Value, shown = legion.AdmissionValue(admissions[index]), true
		case field == legion.FieldWaitingOn:
			if wait := waits[index]; wait != nil && waitSeen(wait) {
				if item.Value, err = json.Marshal(wait); err != nil {
					return err
				}
				shown = true
			}
		case field == legion.FieldTree:
			shown = decodesAs[string](item.Value) && seenKeys[legion.JSONString(item.Value)]
		case field == legion.FieldPhase, field == legion.FieldStepRole, strings.HasPrefix(field, legion.ClaimFieldPrefix):
			shown = decodesAs[string](item.Value)
		case field == legion.FieldSlot, field == legion.FieldGeneration:
			shown = decodesAs[int64](item.Value)
		case strings.HasPrefix(field, legion.InTurnFieldPrefix):
			shown = decodesAs[bool](item.Value)
		}
		if !shown {
			item.Value = json.RawMessage("null")
		}
	}
	return nil
}

func observedNothing(value json.RawMessage) bool { return string(value) == "null" }

func decodesAs[T any](value json.RawMessage) bool {
	var decoded T
	return json.Unmarshal(value, &decoded) == nil
}

func readLegionObservationsQuery(r *http.Request) (legionObservationsQuery, error) {
	query := legionObservationsQuery{Limit: legionObservationsMaxLimit}
	given, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return query, core.Errorf(apicode.InvalidQuery, "the query is no query string this route can read: %v", err)
	}
	once := func(key string, code apicode.Code) (string, bool, error) {
		values := given[key]
		switch len(values) {
		case 0:
			return "", false, nil
		case 1:
			return values[0], true, nil
		}
		return "", false, core.Errorf(code, "%s is given %d times; it takes one value", key, len(values))
	}
	bound := func(key string) (LegionObservationBound, bool, error) {
		raw, present, err := once(key, apicode.InvalidQuery)
		if err != nil || !present {
			return LegionObservationBound{}, present, err
		}
		parsed, err := parseLegionObservationBound(raw)
		if err != nil {
			return LegionObservationBound{}, true, core.Errorf(apicode.InvalidQuery, "%s must be an RFC3339 time, such as 2026-11-17T09:00:00Z", key)
		}
		return parsed, true, nil
	}
	window := func(fromKey, toKey string) (from, to LegionObservationBound, present bool, err error) {
		from, hasFrom, err := bound(fromKey)
		if err != nil {
			return from, to, false, err
		}
		to, hasTo, err := bound(toKey)
		if err != nil {
			return from, to, false, err
		}
		switch {
		case hasFrom != hasTo:
			return from, to, false, core.Errorf(apicode.InvalidQuery, "%s and %s must be given together", fromKey, toKey)
		case hasFrom && from.After(to):
			return from, to, false, core.Errorf(apicode.InvalidQuery, "%s must not be after %s", fromKey, toKey)
		}
		return from, to, hasFrom, nil
	}
	from, to, present, err := window("from", "to")
	if err != nil {
		return query, err
	}
	if !present {
		return query, core.Errorf(apicode.InvalidQuery, "from and to are required")
	}
	query.From, query.To = from.CeilToMicrosecond(), to.CeilToMicrosecond()
	if compareFrom, compareTo, present, err := window("compare_from", "compare_to"); err != nil {
		return query, err
	} else if present {
		start, end := compareFrom.CeilToMicrosecond(), compareTo.CeilToMicrosecond()
		query.CompareFrom, query.CompareTo = &start, &end
	}
	for _, filter := range []struct {
		key  string
		into **string
	}{{"issue", &query.Issue}, {"field", &query.Field}} {
		value, present, err := once(filter.key, apicode.InvalidQuery)
		if err != nil {
			return query, err
		}
		if present {
			*filter.into = &value
		}
	}
	if raw, present, err := once("limit", apicode.InvalidLimit); err != nil {
		return query, err
	} else if present {
		limit, err := strconv.ParseInt(raw, 10, 0)
		if err != nil || limit < 1 || limit > legionObservationsMaxLimit {
			return query, core.Errorf(apicode.InvalidLimit, "limit must be one integer from 1 to %d", legionObservationsMaxLimit)
		}
		query.Limit = int(limit)
	}
	if raw, present, err := once("offset", apicode.InvalidOffset); err != nil {
		return query, err
	} else if present {
		offset, err := strconv.ParseInt(raw, 10, 0)
		if err != nil || offset < 0 {
			return query, core.Errorf(apicode.InvalidOffset, "offset must be one integer of 0 or more")
		}
		query.Offset = int(offset)
	}
	return query, nil
}

var legionObservationBoundRFC3339 = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?(?:Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])$`)

var errLegionObservationBoundShape = errors.New("the bound does not have the RFC3339 shape")

func parseLegionObservationBound(raw string) (LegionObservationBound, error) {
	if !legionObservationBoundRFC3339.MatchString(raw) {
		return LegionObservationBound{}, errLegionObservationBoundShape
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return LegionObservationBound{}, err
	}
	var fraction string
	if at := strings.IndexByte(raw, '.'); at >= 0 {
		end := at + 1
		for end < len(raw) && raw[end] >= '0' && raw[end] <= '9' {
			end++
		}
		fraction = strings.TrimRight(raw[at+1:end], "0")
	}
	return LegionObservationBound{Whole: parsed.UTC().Truncate(time.Second), Fraction: fraction}, nil
}

type LegionObservationBound struct {
	Whole    time.Time `json:"-" dispatch:"private"`
	Fraction string    `json:"-" dispatch:"private"`
}

func (b LegionObservationBound) After(other LegionObservationBound) bool {
	if !b.Whole.Equal(other.Whole) {
		return b.Whole.After(other.Whole)
	}
	return b.Fraction > other.Fraction
}

func (b LegionObservationBound) CeilToMicrosecond() time.Time {
	count := 0
	for index := range 6 {
		count *= 10
		if index < len(b.Fraction) {
			count += int(b.Fraction[index] - '0')
		}
	}
	at := b.Whole.Add(time.Duration(count) * time.Microsecond)
	if len(b.Fraction) > 6 {
		at = at.Add(time.Microsecond)
	}
	return at
}
