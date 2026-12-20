package api

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/sjawhar/envoy/internal/dispatch/access"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/model"
)

// designGateRecord is an issue's design-gate record as its readers read it: its gates without the
// retired `decisions` step, in model.GatedStepsKnown's order (issueDesignGatesStatement), and its
// publication's open and open_present, an issue with no publication reading as open null and
// open_present false, as the merge bot reads it (mergebotstore.DesignGate). A publication's time
// and writer are no part of it.
type designGateRecord struct {
	gates       []issueDesignGate
	open        *bool
	openPresent bool
}

// readDesignGateRecord reads issue's stored record in one round trip, with plain selects, so a
// write that reads it first takes no transaction id for it.
func readDesignGateRecord(ctx context.Context, tx pgx.Tx, issue string) (designGateRecord, error) {
	var record designGateRecord
	batch := &pgx.Batch{}
	batch.Queue(issueDesignGatesStatement, issue, model.GatedStepsKnown).Query(func(rows pgx.Rows) error {
		gates, err := scanIssueDesignGates(rows)
		record.gates = gates
		return err
	})
	batch.Queue(`select open, open_present from design_gate_publications where issue = $1`, issue).QueryRow(func(row pgx.Row) error {
		if err := row.Scan(&record.open, &record.openPresent); !errors.Is(err, pgx.ErrNoRows) {
			return err
		}
		return nil
	})
	return record, tx.SendBatch(ctx, batch).Close()
}

// equal reports whether a reader reads record and other alike. Both sets are in
// model.GatedStepsKnown's order, so they are compared entry by entry.
func (record designGateRecord) equal(other designGateRecord) bool {
	return sameOptionalBool(record.open, other.open) && record.openPresent == other.openPresent &&
		slices.EqualFunc(record.gates, other.gates, func(a, b issueDesignGate) bool {
			return a.Step == b.Step && a.ArtifactID == b.ArtifactID && sameOptionalBool(a.Holds, b.Holds)
		})
}

// sameOptionalBool reports whether a and b are both null or both the same value.
func sameOptionalBool(a, b *bool) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

// designGateChangesQuery is the query of GET /api/v2/design-gate-changes.
type designGateChangesQuery struct {
	// Day is the UTC day, YYYY-MM-DD: the changes whose changed_at falls in it.
	Day string `query:"day" required:"true"`
}

// designGateChangesV2 is GET /api/v2/design-gate-changes's answer: the day's changes, oldest first.
type designGateChangesV2 struct {
	Changes []designGateChangeV2 `json:"changes" nullable:"false"`
}

// designGateChangeV2 is one design_gate_changes row: a change of an issue's design-gate record.
type designGateChangeV2 struct {
	ID        int64     `json:"id"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

// designGateChangesStatement reads the changes in [$1, $2) of the issues whose project the viewer
// bound at $3 sees, oldest first.
var designGateChangesStatement = `
	select c.id, c.issue, c.changed_at
	from design_gate_changes c
	join issues i on i.key = c.issue
	where c.changed_at >= $1 and c.changed_at < $2
	  and ` + access.ProjectClause("i.project_key", "$3") + `
	order by c.changed_at, c.id`

// getDesignGateChanges answers GET /api/v2/design-gate-changes: the changes of issues'
// design-gate records in a UTC day that the caller may see, oldest first. A caller with no
// identity is refused before the query is read, and a missing day or one that is no date is 400
// INVALID_QUERY. It writes nothing.
func (s *server) getDesignGateChanges(w http.ResponseWriter, r *http.Request) {
	changes, ok := readVisibleDay[designGateChangeV2](s, w, r, func() string { return v2Query[designGateChangesQuery](r).Day }, designGateChangesStatement)
	if !ok {
		return
	}
	for i := range changes {
		changes[i].ChangedAt = changes[i].ChangedAt.UTC()
	}
	WriteJSON(w, http.StatusOK, designGateChangesV2{Changes: changes})
}

// readVisibleDay answers statement's rows of the UTC day dayOf reads from the query, each a T in
// column order, oldest first as statement orders them: statement reads [$1, $2) of the issues whose
// project the viewer bound at $3 sees. A caller with no identity is refused before the query is
// read, a missing day or one that is no date is 400 INVALID_QUERY, and a failed read answers its
// error; each is written to w, and ok is false.
func readVisibleDay[T any](s *server, w http.ResponseWriter, r *http.Request, dayOf func() string, statement string) (rows []T, ok bool) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return nil, false
	}
	dayText := dayOf()
	day, err := time.Parse(time.DateOnly, dayText)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("day must be a UTC date, YYYY-MM-DD (got %q)", dayText))
		return nil, false
	}
	viewer, err := s.viewerOf(r.Context(), caller)
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	read, err := s.deps.Store.Pool.Query(r.Context(), statement, day, day.AddDate(0, 0, 1), access.VisibilityArgument(viewer))
	if err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	if rows, err = pgx.CollectRows(read, pgx.RowToStructByPos[T]); err != nil {
		s.writeHandlerError(w, r, err)
		return nil, false
	}
	return rows, true
}
