package requests

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/pgtype"

	"github.com/sjawhar/envoy/internal/cipher/record"
	"github.com/sjawhar/envoy/internal/cipher/store"
	"github.com/sjawhar/envoy/internal/metrics"
)

// MaxPendingPage is the largest explicit visible page. The extra candidate is
// lookahead, not another response row: a full final page still has no cursor.
const MaxPendingPage = 100

// ErrPendingCursor means after is malformed or belongs to another list scope.
var ErrPendingCursor = errors.New("pending cursor does not match this approver and these states")

// ErrPendingPagingRequired means an unmarked list's one batch selected a page and
// its lookahead, hidden candidates included, so no answer of it is the complete
// list. The read refuses before it loads a payload or asks Dispatch about a row.
var ErrPendingPagingRequired = errors.New("more than 100 pending candidates match; read the list in explicit pages")

// PendingGenerationUnreadyMessage is the WARN line of each pending read refused
// because the membership generation this build reads is not committed ready.
// The line names the generation.
const PendingGenerationUnreadyMessage = "broker: pending membership generation is not ready; refusing the pending list"

// NewPendingGenerationUnready counts pending reads refused because the
// membership generation this build reads is not ready, labelled by generation.
func NewPendingGenerationUnready(r *metrics.Registry) *metrics.Counter {
	return r.NewCounter("broker_pending_generation_unready_total",
		"Pending reads refused because the membership generation this build reads is not ready, by generation.")
}

// PendingGenerationNotReady is the error of a pending read made while the
// membership generation this build reads has no committed ready marker. No list
// is read: the caller answers it as a refusal, never as a shorter list.
type PendingGenerationNotReady struct {
	Generation int64
}

func (e PendingGenerationNotReady) Error() string {
	return fmt.Sprintf("pending membership generation %d is not ready", e.Generation)
}

type pendingKey struct {
	CreatedAt time.Time `json:"at"`
	ID        string    `json:"id"`
	Expired   bool      `json:"expired"`
}

type pendingCursor struct {
	Version  int        `json:"v"`
	Approver string     `json:"approver"`
	Pending  bool       `json:"pending"`
	Expired  bool       `json:"expired"`
	Key      pendingKey `json:"key"`
}

// pendingScan holds the selection's read-only snapshot through loading. pendingRows
// commits it after closing the loaded rows and before any visibility read. A
// strict scan fails a visibility read rather than leave that row out.
type pendingScan struct {
	tx     pgx.Tx
	strict bool
}

func decodePendingCursor(after, login string, states PendingStates) (pendingKey, error) {
	if after == "" {
		return pendingKey{}, nil
	}
	raw, err := base64.RawURLEncoding.DecodeString(after)
	if err != nil {
		return pendingKey{}, ErrPendingCursor
	}
	var cursor pendingCursor
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(&cursor); err != nil {
		return pendingKey{}, ErrPendingCursor
	}
	if err := decoder.Decode(new(any)); err != io.EOF {
		return pendingKey{}, ErrPendingCursor
	}
	if cursor.Version != 1 || cursor.Approver != login || cursor.Pending != states.Pending || cursor.Expired != states.Expired ||
		!record.ValidID(cursor.Key.ID) || cursor.Key.CreatedAt.IsZero() {
		return pendingKey{}, ErrPendingCursor
	}
	return cursor.Key, nil
}

func encodePendingCursor(key pendingKey, login string, states PendingStates) string {
	encoded, _ := json.Marshal(pendingCursor{Version: 1, Approver: login, Pending: states.Pending, Expired: states.Expired, Key: key})
	return base64.RawURLEncoding.EncodeToString(encoded)
}

// pendingEntryArm selects one family's newest active entries per distinct approver.
// Separate cursor shapes keep the range predicate reachable in generic plans.
// A family's range holds now() when its bounds, the key columns its partial
// index ends with, compare so: the B-tree checks them before any heap visit.
func pendingEntryArm(column string, after bool) string {
	family, active := column, "x.pending is not null and x.pending_from <= now() and x.pending_until > now()"
	if column == "stored_pending" {
		family, active = "stored-pending", "x.stored_pending is not null and x.stored_pending_from <= now()"
	}
	rangeSQL := ""
	if after {
		rangeSQL = " and (x.created_at,x.record_id) < ($3::timestamptz,$4::text)"
	}
	return `select m.record_id,m.created_at,m.family from unnest($1::text[]) a(approver)
	cross join lateral (
		select x.record_id,x.created_at,'` + family + `'::text as family from pending_membership_entries x
		where x.approver=a.approver and ` + active + rangeSQL + `
		order by x.created_at desc,x.record_id desc limit $2
	) m order by m.created_at desc,m.record_id desc limit $2`
}

// pendingEntrySplitExpiredArm merges active entries for stored expiries in creation
// order with due deadlines. The due arm's index condition excludes every future deadline.
func pendingEntrySplitExpiredArm(after, gated bool) string {
	rangeSQL, gateSQL := "", ""
	if after {
		rangeSQL = " and (x.created_at,x.record_id) < ($3::timestamptz,$4::text)"
	}
	if gated {
		gateSQL = " and (select count(*) from pending_selected) < $2"
	}
	return `select m.record_id,m.created_at,m.family from unnest($1::text[]) a(approver)
	cross join lateral (
		select s.record_id,s.created_at,s.family from (
			(select x.record_id,x.created_at,'expired'::text as family from pending_membership_entries x
			where x.approver=a.approver and x.expired is not null and lower_inf(x.expired)` + rangeSQL + gateSQL + `
			order by x.created_at desc,x.record_id desc limit $2)
			union all
			(select x.record_id,x.created_at,'expired'::text as family from pending_membership_entries x
			where x.approver=a.approver and x.expired is not null and not lower_inf(x.expired) and lower(x.expired) <= now()` + rangeSQL + gateSQL + `
			order by x.created_at desc,x.record_id desc limit $2)
		) s order by s.created_at desc,s.record_id desc limit $2
	) m order by m.created_at desc,m.record_id desc limit $2`
}

// pendingEntrySelectionSQL selects at most $2 active-entry candidates. Both-state lists take
// pending first and enter the expired arms only while that first family is short.
// The generation read belongs to this statement, even when no candidate exists;
// OFFSET 0 keeps its readiness guard inside the lateral, before any index read.
// The generation is the statement's last parameter: the one this build reads
// (store.PendingMembershipGeneration), never the newest the schema defines.
func pendingEntrySelectionSQL(states PendingStates, after, expired bool) string {
	var selection string
	switch {
	case states == (PendingStates{}):
		selection = pendingEntryArm("stored_pending", after)
	case !states.Pending || states.Expired && expired:
		selection = pendingEntrySplitExpiredArm(after, false)
	case !states.Expired:
		selection = pendingEntryArm("pending", after)
	default:
		selection = `with pending_selected as materialized (` + pendingEntryArm("pending", after) + `),
		expired_selected as materialized (
			select e.* from (` + pendingEntrySplitExpiredArm(false, true) + `) e
			where (select count(*) from pending_selected) < $2
			limit greatest(0,$2-(select count(*) from pending_selected))
		)
		select * from (select * from pending_selected union all select * from expired_selected) u
		order by u.family='expired',u.created_at desc,u.record_id desc limit $2`
	}
	generation := "$3"
	if after {
		generation = "$5"
	}
	return `with pending_generation as materialized (
		select v.generation,coalesce(g.ready,false) as ready
		from (select ` + generation + `::bigint as generation) v
		left join pending_membership_generations g on g.generation=v.generation
	)
	select g.generation,g.ready,c.record_id,c.created_at,c.family
	from pending_generation g left join lateral (
		select candidates.* from (` + selection + `) candidates where g.ready offset 0
	) c on true
	order by c.family='expired',c.created_at desc,c.record_id desc`
}

type pendingSelectionShape struct {
	states         PendingStates
	after, expired bool
}

// pendingSelections builds every selection shape once, not on each page read.
var pendingSelections = func() map[pendingSelectionShape]string {
	out := map[pendingSelectionShape]string{}
	for _, states := range []PendingStates{{}, {Pending: true}, {Expired: true}, {Pending: true, Expired: true}} {
		for _, after := range []bool{false, true} {
			for _, expired := range []bool{false, true} {
				out[pendingSelectionShape{states: states, after: after, expired: expired}] = pendingEntrySelectionSQL(states, after, expired)
			}
		}
	}
	return out
}()

// pendingLoadFrom reuses every authoritative payload column and join of the
// complete reader, replacing only its approver filter with the selected ids.
var pendingLoadFrom = func() string {
	from, predicate, ok := strings.Cut(pendingListFrom, "\n\twhere ")
	if !ok || predicate != "(cr.approver = $1 or cr.approver = $2 or cr.approver = any($3::text[])) and " {
		panic("requests: cannot isolate pendingListFrom's select list and joins for the page's loading statement")
	}
	return from
}()

var (
	pendingLoadQuery       = pendingLoadFrom + "\nwhere cr.id = any($1::text[]) order by cr.created_at desc, cr.id desc"
	pendingStatesLoadQuery = pendingLoadFrom + "\nwhere cr.id = any($1::text[]) order by s.state = 'expired', cr.created_at desc, cr.id desc"
)

func pendingIdentities(login string, groups []string) []string {
	identities := append([]string{login, record.AnyoneApprover}, groups...)
	slices.Sort(identities)
	return slices.Compact(identities)
}

type pendingCandidate struct {
	id        string
	createdAt time.Time
	family    string
}

func (c pendingCandidate) key() pendingKey {
	return pendingKey{CreatedAt: c.createdAt, ID: c.id, Expired: c.family == "expired"}
}

// pendingCandidates reads the readiness of the generation this build reads and
// at most size candidates in one statement. A missing marker is unready, not an
// empty terminal page.
func pendingCandidates(ctx context.Context, tx pgx.Tx, identities []string, states PendingStates, key pendingKey, size int) ([]pendingCandidate, bool, error) {
	args := make([]any, 0, 5)
	args = append(args, identities, size)
	if key.ID != "" {
		args = append(args, key.CreatedAt, key.ID)
	}
	args = append(args, store.PendingMembershipGeneration)
	query := pendingSelections[pendingSelectionShape{states: states, after: key.ID != "", expired: key.Expired}]
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	var generation int64
	var ready bool
	candidates := make([]pendingCandidate, 0, size)
	for rows.Next() {
		var id, family pgtype.Text
		var at pgtype.Timestamptz
		if err := rows.Scan(&generation, &ready, &id, &at, &family); err != nil {
			return nil, false, err
		}
		if id.Valid {
			candidates = append(candidates, pendingCandidate{id: id.String, createdAt: at.Time, family: family.String})
		}
	}
	return candidates, ready, rows.Err()
}

// PendingPageForApprover reads one batch of at most limit+1 candidates and loads
// their full payloads in one read-only snapshot, closed before visibility calls.
// Hidden or unverifiable candidates can produce short or empty nonterminal pages.
// The continuation is nonempty while candidates remain and empty at the end. A
// failed visibility read fails the page. Before the generation this build reads
// is ready, the read is refused PendingGenerationNotReady and reads no list.
func (m *Machine) PendingPageForApprover(ctx context.Context, approver string, states PendingStates, limit int, after string) ([]PendingSummary, string, error) {
	return m.pendingPage(ctx, approver, states, limit, after, true)
}

// PendingProbeForApprover reads an unmarked list's one batch of at most 101
// candidates. When it selects fewer than 101, it loads them and answers the
// complete list, keeping PendingForApprover's visibility rules: a row Dispatch
// cannot answer for is left out, and the rest are listed. When it selects 101,
// it is refused ErrPendingPagingRequired, whatever their visibility, before any
// payload is loaded or any visibility question asked. Before the generation this
// build reads is ready, it is refused as PendingPageForApprover is, first.
func (m *Machine) PendingProbeForApprover(ctx context.Context, approver string, states PendingStates) ([]PendingSummary, error) {
	rows, _, err := m.pendingPage(ctx, approver, states, MaxPendingPage, "", false)
	return rows, err
}

// pendingPage is both route paths' one selection batch and at most one load. An
// explicit page fails a visibility read instead of leaving its row out, and its
// continuation resumes past the batch; an unmarked read refuses a batch of more
// than limit candidates before loading it, so it never answers a continuation.
func (m *Machine) pendingPage(ctx context.Context, approver string, states PendingStates, limit int, after string, explicit bool) ([]PendingSummary, string, error) {
	login := record.CanonicalLogin(approver)
	key, err := decodePendingCursor(after, login, states)
	if err != nil {
		return nil, "", err
	}
	if limit < 1 || limit > MaxPendingPage {
		limit = MaxPendingPage
	}
	identities := pendingIdentities(login, m.groupApprovers(login, true))
	tx, err := m.Store.Pool.BeginTx(ctx, pgx.TxOptions{IsoLevel: pgx.RepeatableRead, AccessMode: pgx.ReadOnly})
	if err != nil {
		return nil, "", err
	}
	defer tx.Rollback(ctx)
	candidates, ready, err := pendingCandidates(ctx, tx, identities, states, key, limit+1)
	if err != nil {
		return nil, "", err
	}
	if !ready {
		if err := tx.Commit(ctx); err != nil {
			return nil, "", err
		}
		generation := store.PendingMembershipGeneration
		m.logger().Warn(PendingGenerationUnreadyMessage, "generation", generation)
		m.PendingGenerationUnready.Inc([2]string{"generation", strconv.FormatInt(generation, 10)})
		return nil, "", PendingGenerationNotReady{Generation: generation}
	}
	if len(candidates) == 0 {
		if err := tx.Commit(ctx); err != nil {
			return nil, "", err
		}
		return []PendingSummary{}, "", nil
	}
	if !explicit && len(candidates) > limit {
		if err := tx.Commit(ctx); err != nil {
			return nil, "", err
		}
		return nil, "", ErrPendingPagingRequired
	}
	ids := make([]string, len(candidates))
	for i, c := range candidates {
		ids[i] = c.id
	}
	load := pendingLoadQuery
	if states != (PendingStates{}) {
		load = pendingStatesLoadQuery
	}
	visible, err := m.pendingRows(ctx, login, states, load, []any{ids}, &pendingScan{tx: tx, strict: explicit})
	if err != nil {
		return nil, "", err
	}
	if len(visible) > limit {
		last := visible[limit-1].RecordID
		at := slices.IndexFunc(candidates, func(c pendingCandidate) bool { return c.id == last })
		return visible[:limit], encodePendingCursor(candidates[at].key(), login, states), nil
	}
	if len(candidates) <= limit {
		return visible, "", nil
	}
	return visible, encodePendingCursor(candidates[len(candidates)-1].key(), login, states), nil
}
