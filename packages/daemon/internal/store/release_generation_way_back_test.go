package store

import (
	"bytes"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func TestTheReleaseGenerationWayBackDropsOnlyScopedRestartRows(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	st := migratedStore(t)
	fixtures := []struct {
		issue      string
		generation uint64
		remove     bool
		row        record.OutboxRow
	}{
		{issue: "LEGION-1", generation: 8, remove: true},
		{issue: "LEGION-2"},
		{issue: "LEGIONX-1", generation: 8},
		{issue: "OTHER-1", generation: 8},
	}
	for i := range fixtures {
		f := &fixtures[i]
		payload := record.ReleaseStoppedStart(f.issue, claim.RoleArchitect, "", 1)
		payload.ReleaseGeneration = f.generation
		row, err := record.NewOutboxRow(f.issue, payload, time.Now())
		if err != nil {
			t.Fatal(err)
		}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error)
			values ($1, $2, $3, 0, $4, '') returning id, payload`, row.Kind, row.Issue, row.Payload, row.NextAt).Scan(&row.ID, &row.Payload); err != nil {
			t.Fatal(err)
		}
		f.row = row
		err = decodeWithout(row.Payload, record.SuperviseRequest{}, []string{"ReleaseGeneration"})
		if f.generation == 0 && err != nil {
			t.Fatalf("the old decoder could not read the unmarked start: %v", err)
		}
		if f.generation != 0 && (err == nil || !strings.Contains(err.Error(), `unknown field "releaseGeneration"`)) {
			t.Fatalf("the old decoder of the marked start returned %v, want the unknown field refusal", err)
		}
	}

	statement := procedureSQL(t, "release_generation_way_back.sql", "LEGION")
	for _, affected := range []int64{1, 0} {
		tag, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		if err != nil || tag.RowsAffected() != affected {
			t.Fatalf("rollback affected %d rows, want %d: %v", tag.RowsAffected(), affected, err)
		}
	}
	for _, f := range fixtures {
		var payload []byte
		err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, f.row.ID).Scan(&payload)
		if f.remove {
			if !errors.Is(err, pgx.ErrNoRows) {
				t.Errorf("the older daemon could still read the incompatible start for %s: %s, %v", f.issue, payload, err)
			}
		} else if err != nil || !bytes.Equal(f.row.Payload, payload) {
			t.Errorf("the rollback changed the retained start for %s: before %s, after %s, %v", f.issue, f.row.Payload, payload, err)
		}
	}
}
