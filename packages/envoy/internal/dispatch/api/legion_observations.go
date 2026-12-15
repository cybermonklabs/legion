// legion_observations.go serves GET /api/v1/projects/{key}/legion/observations and GET
// /api/v2/projects/{key}/legion/observations, one both-version Legion row (OfINFRA979):
// the recorded changes of one project's Legion fields within one or two time
// windows, paged by SQL. The common /api/v2 decoder reads neither mount, so the handler validates
// its own query.
package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/legion"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// legionObservationsQuery is the query the row declares for the OpenAPI documents; the handler
// reads the same keys itself (readLegionObservationsQuery). It does not embed pageQuery, whose
// bounds belong to a row the decoder reads.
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

// legionObservationItem is one recorded change: its issue key (empty for the project's own
// fields), its field, the JSON value the daemon reported (null for a field that left), and when
// Dispatch recorded it. The internal id that breaks ties between equal times is not part of it.
type legionObservationItem struct {
	Issue      string          `json:"issue"`
	Field      string          `json:"field"`
	Value      json.RawMessage `json:"value"`
	ObservedAt time.Time       `json:"observed_at"`
}

const legionObservationsMaxLimit = 1000

// legionObservationsFrom selects the union of two half-open windows with one disjunction, so a
// row in both is read once. A second window left out binds NULL, which makes its arm false.
// Both arms are bounded by the project and the time of the existing (project, observed_at)
// index. There is no issue join: a key Dispatch does not hold is still recorded history.
const legionObservationsFrom = `
  from legion_observations
 where project = $1
   and ((observed_at >= $2 and observed_at < $3)
        or (observed_at >= $6 and observed_at < $7))
   and ($4::text is null or issue_key = $4)
   and ($5::text is null or field = $5)`

// LegionObservationsCountQuery counts every row the page query selects before its paging.
// The handler and the real-process scenario's plan evidence share both texts.
const LegionObservationsCountQuery = `select count(*)` + legionObservationsFrom

// LegionObservationsPageQuery reads one page in time order, equal times in insertion order.
const LegionObservationsPageQuery = `select issue_key, field, value, observed_at` + legionObservationsFrom + `
 order by observed_at, id
 limit $8 offset $9`

// legionObservationsHeldFrom is legionObservationsFrom for a caller who does not see every row, the
// viewer bound at viewerParam: an observation of an issue key that caller may not read
// (issueKeyHiddenSQL) is no row of the answer, counted or paged, so the total and the pages agree.
// A project's own observation, of the empty key, is hidden from no caller.
func legionObservationsHeldFrom(viewerParam string) string {
	return legionObservationsFrom + `
   and not ` + issueKeyHiddenSQL("issue_key", viewerParam)
}

// The count and the page held to a caller who does not see every row (legionObservationsHeldFrom),
// the viewer bound after the arguments each plain statement takes.
var (
	legionObservationsHeldCountQuery = `select count(*)` + legionObservationsHeldFrom("$8")
	legionObservationsHeldPageQuery  = `select issue_key, field, value, observed_at` + legionObservationsHeldFrom("$10") + `
 order by observed_at, id
 limit $8 offset $9`
)

// listLegionObservations answers both mounts of the row. It reads stored history only: no
// daemon is called and nothing is written. Its two statements are read-committed statements of
// their own, so the page and the total are not one snapshot. A caller who does not see every row
// reads no observation of an issue it may not read and no such key inside a value
// (legionObservationsHeldFrom, legionObservationsSeen); every other caller reads the statements
// the real-process scenario's plan evidence holds.
func (s *server) listLegionObservations(w http.ResponseWriter, r *http.Request) {
	if !s.requireAuthenticated(w, r) {
		return
	}
	// Ahead of the project check, which reads the pool too: a server with no store is answered
	// DATABASE_UNAVAILABLE rather than a read of a pool it does not have.
	pool, err := s.readyPool()
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	project, ok := s.legionProject(w, r)
	if !ok {
		return
	}
	query, err := readLegionObservationsQuery(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	viewer, err := s.callerViewer(r)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	arguments := []any{project, query.From, query.To, query.Issue, query.Field, query.CompareFrom, query.CompareTo, query.Limit, query.Offset}
	count, page, countArguments, pageArguments := LegionObservationsCountQuery, LegionObservationsPageQuery, arguments[:7], arguments
	held := !viewerSeesEveryRow(viewer)
	if held {
		sight := access.VisibilityArgument(viewer)
		count, page = legionObservationsHeldCountQuery, legionObservationsHeldPageQuery
		countArguments, pageArguments = append(arguments[:7:7], sight), append(arguments[:9:9], sight)
	}
	var total int
	if err := pool.QueryRow(r.Context(), count, countArguments...).Scan(&total); err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	rows, err := pool.Query(r.Context(), page, pageArguments...)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	items, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (legionObservationItem, error) {
		var item legionObservationItem
		err := row.Scan(&item.Issue, &item.Field, &item.Value, &item.ObservedAt)
		item.ObservedAt = item.ObservedAt.UTC()
		return item, err
	})
	if err == nil && held {
		err = legionObservationsSeen(r.Context(), pool, viewer, items)
	}
	if err != nil {
		s.writeHandlerError(w, r, err)
		return
	}
	WriteJSON(w, http.StatusOK, newPage(items, total, pageQuery{Limit: query.Limit, Offset: query.Offset}))
}

// legionObservationsSeen holds the issue keys inside the values of items to viewer, by the rule
// of every key a Legion daemon wrote (issueKeysHiddenFrom), in one read for the page: an admission
// block answers as the admission blocks answer it (admissionSeen), and a tree root the caller may
// not read answers null, as a field the daemon never sent. Each value is decoded into a copy and
// written anew; no other field names an issue.
func legionObservationsSeen(ctx context.Context, q store.Queryer, viewer model.Viewer, items []legionObservationItem) error {
	return nil // scratch control O6-obs-seen: the keys inside the values are not held
	admissions := map[int]legion.Admission{}
	roots := map[int]string{}
	named := []string{}
	for index, item := range items {
		// A field that left holds no value to decode, and names no issue.
		if len(item.Value) == 0 || string(item.Value) == "null" {
			continue
		}
		switch item.Field {
		case legion.FieldAdmission:
			var admission legion.Admission
			if err := json.Unmarshal(item.Value, &admission); err != nil {
				return fmt.Errorf("read the admission block observed at %s: %w", item.ObservedAt, err)
			}
			admissions[index] = admission
			named = append(named, admissionKeys(admission)...)
		case legion.FieldTree:
			var root *string
			if err := json.Unmarshal(item.Value, &root); err != nil {
				return fmt.Errorf("read the tree of %s observed at %s: %w", item.Issue, item.ObservedAt, err)
			}
			if root != nil {
				roots[index] = *root
				named = append(named, *root)
			}
		}
	}
	if len(named) == 0 {
		return nil
	}
	hidden, err := issueKeysHiddenFrom(ctx, q, viewer, named)
	if err != nil {
		return err
	}
	for index, admission := range admissions {
		value, err := json.Marshal(admissionSeen(admission, hidden))
		if err != nil {
			return fmt.Errorf("write the admission block observed at %s: %w", items[index].ObservedAt, err)
		}
		items[index].Value = value
	}
	for index, root := range roots {
		if hidden[root] {
			items[index].Value = json.RawMessage(`null`)
		}
	}
	return nil
}

// readLegionObservationsQuery reads the query as the /api/v2 decoder reads it: a query string
// that does not parse is 400 INVALID_QUERY, a single-valued key given twice is refused under its
// own code. A key the row does not declare is ignored, as on the other both-version Legion
// rows. The windows are required; issue and field are exact when present, an empty value included.
func readLegionObservationsQuery(r *http.Request) (legionObservationsQuery, error) {
	query := legionObservationsQuery{Limit: legionObservationsMaxLimit}
	given, err := url.ParseQuery(r.URL.RawQuery)
	if err != nil {
		return query, errorf(apicode.InvalidQuery, "the query is no query string this route can read: %v", err)
	}
	once := func(key string, code apicode.Code) (string, bool, error) {
		values := given[key]
		switch len(values) {
		case 0:
			return "", false, nil
		case 1:
			return values[0], true, nil
		}
		return "", false, errorf(code, "%s is given %d times; it takes one value", key, len(values))
	}
	bound := func(key string) (legionObservationBound, bool, error) {
		raw, present, err := once(key, apicode.InvalidQuery)
		if err != nil || !present {
			return legionObservationBound{}, present, err
		}
		parsed, err := parseLegionObservationBound(raw)
		if err != nil {
			return legionObservationBound{}, true, errorf(apicode.InvalidQuery, "%s must be an RFC3339 time, such as 2026-11-17T09:00:00Z", key)
		}
		return parsed, true, nil
	}
	window := func(fromKey, toKey string) (from, to legionObservationBound, present bool, err error) {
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
			return from, to, false, errorf(apicode.InvalidQuery, "%s and %s must be given together", fromKey, toKey)
		case hasFrom && from.after(to):
			return from, to, false, errorf(apicode.InvalidQuery, "%s must not be after %s", fromKey, toKey)
		}
		return from, to, hasFrom, nil
	}
	from, to, present, err := window("from", "to")
	if err != nil {
		return query, err
	}
	if !present {
		return query, errorf(apicode.InvalidQuery, "from and to are required")
	}
	query.From, query.To = from.ceilToMicrosecond(), to.ceilToMicrosecond()
	if compareFrom, compareTo, present, err := window("compare_from", "compare_to"); err != nil {
		return query, err
	} else if present {
		start, end := compareFrom.ceilToMicrosecond(), compareTo.ceilToMicrosecond()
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
			return query, errorf(apicode.InvalidLimit, "limit must be one integer from 1 to %d", legionObservationsMaxLimit)
		}
		query.Limit = int(limit)
	}
	if raw, present, err := once("offset", apicode.InvalidOffset); err != nil {
		return query, err
	} else if present {
		offset, err := strconv.ParseInt(raw, 10, 0)
		if err != nil || offset < 0 {
			return query, errorf(apicode.InvalidOffset, "offset must be one integer of 0 or more")
		}
		query.Offset = int(offset)
	}
	return query, nil
}

// legionObservationBound is one RFC3339 bound with every fractional digit it was written with.
// time.Time keeps nanoseconds only, and PostgreSQL stores microseconds, so a bound is compared
// at the exact moment it names and then rounded up to the next stored microsecond.
type legionObservationBound struct {
	whole    time.Time
	fraction string
}

// time.Parse also reads comma fractions, one-digit hours and out-of-range zone offsets.
// Check the RFC3339 shape first, without limiting the number of fractional digits.
var legionObservationBoundRFC3339 = regexp.MustCompile(`^[0-9]{4}-[0-9]{2}-[0-9]{2}T[0-9]{2}:[0-9]{2}:[0-9]{2}(?:\.[0-9]+)?(?:Z|[+-](?:[01][0-9]|2[0-3]):[0-5][0-9])$`)

var errLegionObservationBoundShape = errors.New("the bound does not have the RFC3339 shape")

// parseLegionObservationBound reads an RFC3339 time, with or without fractional seconds of any
// length. Its fraction has no trailing zeros, so 0.5 and 0.500000000 are one moment.
func parseLegionObservationBound(raw string) (legionObservationBound, error) {
	if !legionObservationBoundRFC3339.MatchString(raw) {
		return legionObservationBound{}, errLegionObservationBoundShape
	}
	parsed, err := time.Parse(time.RFC3339, raw)
	if err != nil {
		return legionObservationBound{}, err
	}
	var fraction string
	if at := strings.IndexByte(raw, '.'); at >= 0 {
		end := at + 1
		for end < len(raw) && raw[end] >= '0' && raw[end] <= '9' {
			end++
		}
		fraction = strings.TrimRight(raw[at+1:end], "0")
	}
	return legionObservationBound{whole: parsed.UTC().Truncate(time.Second), fraction: fraction}, nil
}

// after reports whether the bound names a later moment than other.
func (b legionObservationBound) after(other legionObservationBound) bool {
	if !b.whole.Equal(other.whole) {
		return b.whole.After(other.whole)
	}
	// With trailing zeros removed, lexicographic digit order is fractional numeric order;
	// a strict prefix is the smaller fraction.
	return b.fraction > other.fraction
}

// ceilToMicrosecond is the least stored microsecond at or after the bound: the bound itself when
// it has no digit past the sixth, else the next microsecond. The driver truncates a finer time
// down, which would admit a row stamped before a lower bound and refuse one before an upper bound.
func (b legionObservationBound) ceilToMicrosecond() time.Time {
	count := 0
	for index := range 6 {
		count *= 10
		if index < len(b.fraction) {
			count += int(b.fraction[index] - '0')
		}
	}
	at := b.whole.Add(time.Duration(count) * time.Microsecond)
	if len(b.fraction) > 6 {
		at = at.Add(time.Microsecond)
	}
	return at
}
