package store

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"testing"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/record"
)

const designGateStatesWayBackSQL = "design_gate_states_way_back.sql"

// rollingBackProjectKey is the project the design gate states way back runs for: an operator's
// key in place of the procedure's rollingBackProject.
const rollingBackProjectKey = "LEGION"

// stateChangeBeforeTheDesignGates is record.StateChange as the release before this one declares
// it: every field of this release's shape but a change's Step. It is a copy because that
// release's type is not in the tree.
type stateChangeBeforeTheDesignGates struct {
	Project string `json:"project"`
	Run     string `json:"run"`
	Issue   string `json:"issue"`
	Changes []struct {
		Field record.StateField `json:"field"`
		Role  claim.Role        `json:"role,omitempty"`
		Old   json.RawMessage   `json:"old"`
		New   json.RawMessage   `json:"new"`
	} `json:"changes"`
}

// stateFieldsBeforeTheDesignGates is every field a state change may name in the release before
// (its stateevent.Fields): this release's fields but designGate.
var stateFieldsBeforeTheDesignGates = []record.StateField{record.StateFieldPhase, record.StateFieldTree, record.StateFieldSlot,
	record.StateFieldWaitingOn, record.StateFieldClaim, record.StateFieldStepRole}

// refusedBeforeTheDesignGates is the release before's refusal of a queued state change, nil where
// it takes it: it decodes the payload strictly (record.DecodeOutboxPayload, DisallowUnknownFields),
// and its check of a state change (stateevent.Change.Validate) refuses a field outside its Fields.
// A row it refuses fails at every attempt and holds back every later state row of its project.
func refusedBeforeTheDesignGates(payload []byte) error {
	var change stateChangeBeforeTheDesignGates
	if err := decodedStrictly(payload, &change); err != nil {
		return err
	}
	for _, moved := range change.Changes {
		if !slices.Contains(stateFieldsBeforeTheDesignGates, moved.Field) {
			return fmt.Errorf("a state change of %s names the field %q, which is none of %v", change.Issue, moved.Field,
				stateFieldsBeforeTheDesignGates)
		}
	}
	return nil
}

// The way back of the release that publishes each design gate's opening and closing deletes each
// queued state change of the project that rolls back that names designGate, which the release
// before refuses at every attempt, holding back every later state row of the project. The control
// comes first: the release before refuses that row, and takes the project's other state change, so
// this test sees the row the way back exists for. After the way back the row is gone, the other
// state change stands as it was and the release before takes it, and a designGate change of another
// project, whose daemon stays on this release, stands as it was. A second run deletes nothing.
func TestTheDesignGateStatesWayBackLeavesWhatTheReleaseBeforeReads(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	st := migratedStore(t)
	at := time.Date(2026, 12, 17, 6, 0, 0, 0, time.UTC)
	insert := func(project string, changes ...record.StateFieldChange) record.OutboxRow {
		t.Helper()
		payload := record.StateChange{Project: project, Run: "6a1f0d3e-2b4c-4e8f-9a7d-5c3b1e0f2a94", Issue: project + "-301", Changes: changes}
		row, err := record.NewOutboxRow(project, payload, at)
		if err != nil {
			t.Fatalf("build the state change of %s: %v", project, err)
		}
		if err := st.Pool().QueryRow(ctx, `insert into outbox (kind, issue, payload, attempts, next_at, last_error, lease_token)
			values ($1, $2, $3, 0, $4, '', '') returning id`, string(row.Kind), row.Issue, row.Payload, row.NextAt).Scan(&row.ID); err != nil {
			t.Fatalf("insert the state change of %s: %v", project, err)
		}
		return row
	}
	opened := record.StateFieldChange{Field: record.StateFieldDesignGate, Step: string(record.DesignStepSpec),
		Old: json.RawMessage(`"closed"`), New: json.RawMessage(`"open"`)}
	gate := insert(rollingBackProjectKey, opened)
	phase := insert(rollingBackProjectKey, record.StateFieldChange{Field: record.StateFieldPhase,
		Old: json.RawMessage(`"planning"`), New: json.RawMessage(`"implementing"`)})
	other := insert("OTHER", opened)

	read := func(row record.OutboxRow) ([]byte, bool) {
		t.Helper()
		var payload []byte
		err := st.Pool().QueryRow(ctx, `select payload from outbox where id = $1`, row.ID).Scan(&payload)
		if errors.Is(err, pgx.ErrNoRows) {
			return nil, false
		}
		if err != nil {
			t.Fatalf("read outbox row %d: %v", row.ID, err)
		}
		return payload, true
	}
	if payload, _ := read(gate); refusedBeforeTheDesignGates(payload) == nil {
		t.Fatalf("the release before takes the queued designGate change %s; the control wants it refused, or this test cannot see the row "+
			"the way back exists for", payload)
	}
	phaseBefore, _ := read(phase)
	if err := refusedBeforeTheDesignGates(phaseBefore); err != nil {
		t.Fatalf("the release before refuses the queued phase change %s: %v; the control wants it taken", phaseBefore, err)
	}
	otherBefore, _ := read(other)

	statement := procedureSQL(t, designGateStatesWayBackSQL, rollingBackProjectKey)
	for run, wantDeleted := range []int64{1, 0} {
		tag, err := st.Pool().Exec(ctx, statement, pgx.QueryExecModeSimpleProtocol)
		if err != nil {
			t.Fatalf("run %d of the design gate states way back: %v", run+1, err)
		}
		if tag.RowsAffected() != wantDeleted {
			t.Errorf("run %d deleted %d rows, want %d", run+1, tag.RowsAffected(), wantDeleted)
		}
		if payload, stands := read(gate); stands {
			t.Errorf("run %d left the designGate change %s of %s, which the release before refuses at every attempt", run+1, payload,
				rollingBackProjectKey)
		}
		if payload, stands := read(phase); !stands || !bytes.Equal(payload, phaseBefore) || refusedBeforeTheDesignGates(payload) != nil {
			t.Errorf("run %d: the phase change of %s reads %s (standing %t), want %s as it was queued, which the release before takes",
				run+1, rollingBackProjectKey, payload, stands, phaseBefore)
		}
		if payload, stands := read(other); !stands || !bytes.Equal(payload, otherBefore) {
			t.Errorf("run %d: the designGate change of OTHER reads %s (standing %t), want %s as its daemon on this release queued it",
				run+1, payload, stands, otherBefore)
		}
	}
}
