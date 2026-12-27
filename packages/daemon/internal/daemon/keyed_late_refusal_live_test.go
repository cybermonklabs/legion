//go:build e2e

package daemon

import (
	"encoding/json"
	"reflect"
	"slices"
	"testing"
	"time"

	"github.com/sjawhar/legion/daemon/internal/record"
	"github.com/sjawhar/legion/daemon/internal/store"
	"github.com/sjawhar/legion/daemon/internal/supervise"
	"github.com/sjawhar/legion/daemon/internal/testwait"
)

//nolint:paralleltest // fixtureenv.Live changes the process environment.
func TestALateRefusalOfARetiredPhaseTaskReversesItsCompletionLive(t *testing.T) {
	p := newKeyedTaskPaneOf(t, true)
	p.lateRefusalPlainControl(1)

	nonce := "KEYED-PHASE-" + randomSuffix(t)
	p.coolRoute(2)
	var queued string
	kept := record.KeptDecisions{
		Decisions: []record.DecisionMark{{Issue: p.issueKey, Ref: "dispatch://" + p.issueKey + "/ask/" + nonce,
			Decision: record.DecisionAskAnswered, Actor: "user:author", At: time.Now().UTC().Truncate(time.Microsecond)}},
		KeptApproval: record.KeptApproval{Step: "spec", Approved: 2, Latest: 3},
	}
	r := p.takeHeld(nonce, func() {
		queued = queueMidTurnPhaseTaskWithKept(t, &p.liveAgentProof, p.issueKey, "Phase task "+nonce+": answer with one word.", &kept)
	})
	unretired := p.stored()
	d := unretired.Pending
	if r.delivery != queued || d == nil || !d.PhaseAssignment || d.PhaseAssignmentRevision == 0 {
		t.Fatalf("setup: the held copy is of %s, want phase assignment %s pending; pending %+v", r.delivery, queued, d)
	}
	control := p.phaseCompletion()
	before := p.touchedRows()
	for _, table := range []string{"parked_decisions", "readmitted_approvals"} {
		held, ok := before[table]["rows"].([]any)
		if !ok || len(held) != 1 {
			t.Fatalf("setup: the phase task has %v in %s, want one seeded held row", before[table], table)
		}
		item, ok := held[0].(map[string]any)
		if !ok || item["held_by_claim"] != string(p.token) || item["held_by_delivery"] != queued {
			t.Fatalf("setup: %s holds %v, want claim %s and delivery %s", table, held[0], p.token, queued)
		}
	}
	p.releasePublish(r.held)
	var completed supervise.PhaseCompletion
	if !testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool {
		completed = p.phaseCompletion()
		return p.stored().Pending == nil && completed.Revision == d.PhaseAssignmentRevision && completed.Entry == d.PhaseAssignmentEntry
	}) {
		t.Fatalf("setup: phase assignment %s did not retire with its completion after its publish answer: pending %s, completion %+v",
			r.delivery, keyedTaskPendingText(p.stored().Pending), completed)
	}
	p.note("phase assignment %s (entry %d, revision %d, op %s) retired with completion %+v; the unretired control held completion %+v",
		r.delivery, d.PhaseAssignmentEntry, d.PhaseAssignmentRevision, unretired.WorkRevisionOp, completed, control)

	r.report.release <- struct{}{}
	if !testwait.Holds(10*time.Second, 20*time.Millisecond, func() bool { status, _ := p.front.answer(r.report); return status != 0 }) {
		t.Fatalf("setup: the daemon did not answer the late refusal of %s", r.delivery)
	}
	status, _ := p.front.answer(r.report)
	var after supervise.Claim
	restored := testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
		after = p.stored()
		return after.Pending != nil && after.Pending.ID == r.delivery
	})
	stale := p.phaseCompletion()
	changed := keyedTaskChanged(before, p.touchedRows())
	p.note("after the late refusal (answered %d): pending %s, completion %+v, work revision op %s; columns that differ from the unretired control: %v",
		status, keyedTaskPendingText(after.Pending), stale, after.WorkRevisionOp, changed)
	switch {
	case !restored:
		t.Fatalf("FAIL late-refusal-lost: the refusal of phase assignment %s, released after it retired with completion %+v, left it retired",
			r.delivery, completed)
	case stale != control || !after.Pending.ConfirmedAt.IsZero():
		t.Fatalf("FAIL late-refusal-stale-completion: the refusal of %s restored it as pending %s while the stored completion is %+v, where the unretired control held %+v",
			r.delivery, keyedTaskPendingText(after.Pending), stale, control)
	}
	for _, column := range changed {
		switch column {
		case "claims.activity_at", "claims.activity_next_reminder_at", "claims.handshake_confirmed_at",
			"claims.last_turn_start", "claims.last_turn_end", "claims.updated_at",
			"claims.provider_error_run", "claims.turn_outcomes",
			"pending_task_deliveries.delivered_at", "pending_task_deliveries.prompted",
			"pending_task_deliveries.provider_error_note", "pending_task_deliveries.provider_error_retries",
			"pending_task_deliveries.publish_key", "pending_task_deliveries.published_generation",
			"pending_task_deliveries.published_hash":
		default:
			t.Errorf("the restored task differs from the unretired control at %s", column)
		}
	}
	if after.Pending.ProviderErrorRetries != d.ProviderErrorRetries+1 {
		t.Fatalf("the restored task has %d refusal retries, want %d after one report",
			after.Pending.ProviderErrorRetries, d.ProviderErrorRetries+1)
	}
	p.drain(r.delivery, nonce, 2)
	p.note("the restored phase assignment %s reached session %s again and retired with completion %+v", r.delivery, p.session, p.phaseCompletion())
}

func (p *keyedTaskPane) lateRefusalPlainControl(seq int) {
	p.t.Helper()
	nonce := "KEYED-PLAIN-" + randomSuffix(p.t)
	p.coolRoute(seq)
	r := p.takeHeld(nonce, func() { p.deliver(nonce) })
	p.releasePublish(r.held)
	if !testwait.Holds(15*time.Second, 50*time.Millisecond, func() bool {
		d := p.stored().Pending
		return d == nil || d.ID != r.delivery
	}) {
		p.t.Fatalf("setup: same-lifetime control: plain task %s did not retire after its publish answer: pending %s", r.delivery, keyedTaskPendingText(p.stored().Pending))
	}
	r.report.release <- struct{}{}
	if !testwait.Holds(10*time.Second, 50*time.Millisecond, func() bool {
		d := p.stored().Pending
		return d != nil && d.ID == r.delivery && d.ConfirmedAt.IsZero() && !d.Ran
	}) {
		p.t.Fatalf("setup: same-lifetime control: the refusal of plain task %s, released after it retired, did not restore it: pending %s",
			r.delivery, keyedTaskPendingText(p.stored().Pending))
	}
	p.note("same-lifetime control: the refusal of plain task %s, released after it retired, restored it: %s", r.delivery, keyedTaskPendingText(p.stored().Pending))
	p.drain(r.delivery, nonce, 2)
}

func (p *keyedTaskPane) phaseCompletion() supervise.PhaseCompletion {
	p.t.Helper()
	_, completion, err := store.ReadPhaseCompletion(p.t.Context(), p.st.Pool(), p.token)
	if err != nil {
		p.t.Fatal(err)
	}
	return completion
}

func (p *keyedTaskPane) touchedRows() map[string]map[string]any {
	p.t.Helper()
	rows := map[string]map[string]any{}
	for table, query := range map[string]string{
		"claims":                  `select coalesce((select to_jsonb(c)::text from claims c where c.token = $1), 'null')`,
		"pending_task_deliveries": `select coalesce((select to_jsonb(d)::text from pending_task_deliveries d where d.claim_token = $1), 'null')`,
		"parked_decisions": `select jsonb_build_object('rows', coalesce(jsonb_agg(to_jsonb(d) order by d.issue, d.ref), '[]'))::text
			from parked_decisions d join issues i on i.key = d.issue join claims c on c.tree = i.tree where c.token = $1`,
		"readmitted_approvals": `select jsonb_build_object('rows', coalesce(jsonb_agg(to_jsonb(a) order by a.issue), '[]'))::text
			from readmitted_approvals a join claims c on c.tree = a.issue where c.token = $1`,
	} {
		var text string
		if err := p.st.Pool().QueryRow(p.t.Context(), query, string(p.token)).Scan(&text); err != nil {
			p.t.Fatalf("read the %s row of %s: %v", table, p.token, err)
		}
		var row map[string]any
		if err := json.Unmarshal([]byte(text), &row); err != nil {
			p.t.Fatalf("decode the %s row of %s: %v", table, p.token, err)
		}
		rows[table] = row
	}
	return rows
}

func keyedTaskChanged(before, after map[string]map[string]any) []string {
	var changed []string
	for table, row := range after {
		was := before[table]
		if (row == nil) != (was == nil) {
			changed = append(changed, table)
			continue
		}
		for column, value := range row {
			if !reflect.DeepEqual(value, was[column]) {
				changed = append(changed, table+"."+column)
			}
		}
	}
	slices.Sort(changed)
	return changed
}
