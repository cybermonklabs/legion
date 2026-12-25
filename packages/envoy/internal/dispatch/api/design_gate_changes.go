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
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

type designGateRecord struct {
	gates       []issueDesignGate
	open        *bool
	openPresent bool
}

func readDesignGateRecord(ctx context.Context, tx pgx.Tx, issue string) (designGateRecord, error) {
	var record designGateRecord
	batch := &store.Batch{}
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
	return record, batch.Send(ctx, tx).Close()
}

func (record designGateRecord) equal(other designGateRecord) bool {
	return sameOptionalBool(record.open, other.open) && record.openPresent == other.openPresent &&
		slices.EqualFunc(record.gates, other.gates, func(a, b issueDesignGate) bool {
			return a.Step == b.Step && a.ArtifactID == b.ArtifactID && sameOptionalBool(a.Holds, b.Holds)
		})
}

func sameOptionalBool(a, b *bool) bool {
	return (a == nil) == (b == nil) && (a == nil || *a == *b)
}

type designGateChangesQuery struct {
	Day string `query:"day" required:"true"`
}

type designGateChangesV2 struct {
	Changes []designGateChangeV2 `json:"changes" nullable:"false"`
}

type designGateChangeV2 struct {
	ID        int64     `json:"id"`
	Issue     string    `json:"issue"`
	ChangedAt time.Time `json:"changed_at"`
}

var designGateChangesStatement = `
	select c.id, c.issue, c.changed_at
	from design_gate_changes c
	join issues i on i.key = c.issue
	where c.changed_at >= $1 and c.changed_at < $2
	  and ` + access.ProjectClause("i.project_key", "$3") + `
	order by c.changed_at, c.id`

func (s *server) getDesignGateChanges(w http.ResponseWriter, r *http.Request) {
	changes, ok := readVisibleDay[designGateChangeV2](s, w, r, v2Query[designGateChangesQuery](r).Day, designGateChangesStatement)
	if !ok {
		return
	}
	for i := range changes {
		changes[i].ChangedAt = changes[i].ChangedAt.UTC()
	}
	WriteJSON(w, http.StatusOK, designGateChangesV2{Changes: changes})
}

func readVisibleDay[T any](s *server, w http.ResponseWriter, r *http.Request, dayText, statement string) (rows []T, ok bool) {
	caller, _, err := s.optionalActor(r)
	if err != nil {
		s.writeAuthenticationError(w, r, err)
		return nil, false
	}
	day, err := time.Parse(time.DateOnly, dayText)
	if err != nil {
		writeError(w, r, apicode.InvalidQuery, fmt.Sprintf("day must be a UTC date, YYYY-MM-DD (got %q)", dayText))
		return nil, false
	}
	viewer, err := s.viewerAt(r.Context(), caller)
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
