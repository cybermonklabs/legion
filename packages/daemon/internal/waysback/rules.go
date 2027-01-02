package waysback

import (
	"cmp"
	"fmt"
	"maps"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// OutboxRule says what the runner does with the queued outbox rows of a kind the target does not
// decode.
type OutboxRule struct {
	// Procedure names the procedure of packages/daemon/internal/store that takes the kind's rows
	// back; the run deletes the rows it leaves. "" deletes the rows.
	Procedure string
}

// OutboxRules holds the rule of each outbox kind of record.OutboxKind, and of each retired kind
// that a procedure takes back. The runner refuses a queued row of a kind with no rule that the
// target does not decode.
var OutboxRules = map[string]OutboxRule{
	"agent_message":              {},
	"attestation_record":         {Procedure: "attestation_record_way_back.sql"},
	"cap_prompt":                 {},
	"check_bound":                {},
	"check_wake":                 {},
	"claim_release":              {},
	"controller_notice":          {},
	"core_outage":                {},
	"core_point":                 {},
	"design_changes":             {},
	"design_gates_publish":       {},
	"dispatch_message":           {},
	"dispatch_status":            {},
	"gate_seed":                  {},
	"gated_steps_publish":        {},
	"gateway_class":              {},
	"goal_check_due":             {},
	"hook_prompt":                {},
	"issue_suspend":              {},
	"linger_close":               {},
	"notice":                     {},
	"pending_basis_seed":         {},
	"phase_ended":                {},
	"plan_record":                {},
	"project_controller_publish": {},
	"reparent_seed":              {},
	"report_read":                {},
	"report_return":              {},
	"role_holders_publish":       {},
	"role_message":               {},
	"selected_claims_refresh":    {},
	"stacked_carry_read":         {Procedure: "stacked_carry_read_way_back.sql"},
	"state_admission":            {},
	"state_boot":                 {},
	"state_change":               {},
	"step_record":                {},
	"supervise":                  {},
	"task_launch_execution":      {},
	"update_ask":                 {},
	"wait_due":                   {},
	"worker_event":               {},
	"workspace_remove":           {},

	// Main's #19287 and #20580 added these two kinds. role_failure tells Dispatch and the parent
	// architect of an agent's failure; outstanding_delivery_check_read tells an architect which
	// checks a delivery still needs. A release before them tells neither, so a run deletes their
	// queued rows, as it does those of notice.
	"outstanding_delivery_check_read": {},
	"role_failure":                    {},
}

var (
	kindLiteral  = regexp.MustCompile(`'([^']+)'`)
	recordedTest = regexp.MustCompile(`(?s)where\s+exists\s*\(\s*select\s+1\s+from\s+schema_version\s+where\s+version\s*=\s*(\d+)\s*\)`)
)

// restoredKinds reads the kinds the way back of 20261207062440_drop_outbox_kinds puts back into
// outbox_kinds. A kind it puts back only where a migration is still recorded counts only where
// stillRecorded says so.
func restoredKinds(statements []string, stillRecorded func(int) bool) []string {
	var kinds []string
	for _, statement := range statements {
		lower := strings.ToLower(statement)
		if !strings.HasPrefix(lower, "insert into outbox_kinds") {
			continue
		}
		values := statement
		if m := recordedTest.FindStringSubmatchIndex(lower); m != nil {
			version, err := strconv.Atoi(lower[m[2]:m[3]])
			if err != nil || !stillRecorded(version) {
				continue
			}
			values = statement[:m[0]]
		}
		for _, match := range kindLiteral.FindAllStringSubmatch(values, -1) {
			kinds = append(kinds, match[1])
		}
	}
	return kinds
}

// kindAction says what the run does with the queued rows of a kind the target does not decode.
type kindAction int

const (
	// leaveToTheWaysBack: a selected way back puts the kind back, and the rows stay.
	leaveToTheWaysBack kindAction = iota + 1
	// takeBackByProcedure: the kind's procedure runs first, and the run deletes the rows it leaves.
	takeBackByProcedure
	// deleteRows: the run deletes the rows.
	deleteRows
	// refuseKind: no rule covers the kind, or its procedure does not apply, so the run refuses.
	refuseKind
)

func (a kindAction) String() string {
	switch a {
	case leaveToTheWaysBack:
		return "left to the ways back"
	case takeBackByProcedure:
		return "taken back by its procedure"
	case deleteRows:
		return "deleted"
	case refuseKind:
		return "refused"
	}
	return "unplanned"
}

// kindPlan is what the run does with the queued rows of one kind the target does not decode.
type kindPlan struct {
	Kind      string
	Rows      int64
	Action    kindAction
	Procedure string
}

// planKinds plans each kind of counts, the queued rows of each kind the target does not decode, in
// this order: a kind the selected way back of 20261207062440_drop_outbox_kinds puts back stays; a
// kind whose rule names a procedure needs that procedure to apply; a kind whose rule names none is
// deleted; a kind with no rule is refused.
func planKinds(counts map[string]int64, steps []step, recorded []recordedVersion, applying map[string]bool) ([]kindPlan, []string) {
	held := map[int]bool{}
	for _, r := range recorded {
		held[r.Version] = true
	}
	restored := map[string]bool{}
	for i, s := range steps {
		if s.Migration.Version != dropOutboxKinds || s.WayBack == nil {
			continue
		}
		// The ways back run in the order of steps, so a step before this one has already taken its
		// migration back when this way back runs.
		takenBack := map[int]bool{}
		for _, earlier := range steps[:i] {
			takenBack[earlier.Migration.Version] = true
		}
		for _, kind := range restoredKinds(s.WayBack, func(version int) bool { return held[version] && !takenBack[version] }) {
			restored[kind] = true
		}
	}
	var plans []kindPlan
	var refusals []string
	for _, kind := range slices.SortedFunc(maps.Keys(counts), cmp.Compare[string]) {
		p := kindPlan{Kind: kind, Rows: counts[kind]}
		rule, ruled := OutboxRules[kind]
		switch {
		case restored[kind]:
			p.Action = leaveToTheWaysBack
		case !ruled:
			p.Action = refuseKind
			refusals = append(refusals, fmt.Sprintf("the outbox queues %d rows of kind %s, which the target does not decode and waysback.OutboxRules has no rule for: a newer release than this one wrote them, so run the ways back with that release's image, or give the kind a rule", p.Rows, kind))
		case rule.Procedure != "" && applying[rule.Procedure]:
			p.Action, p.Procedure = takeBackByProcedure, rule.Procedure
		case rule.Procedure != "":
			p.Action = refuseKind
			refusals = append(refusals, fmt.Sprintf("the outbox queues %d rows of kind %s, which the target does not decode, and its rule takes them back with %s, which does not apply to this target: the target's manifest says it holds that procedure's feature", p.Rows, kind, rule.Procedure))
		default:
			p.Action = deleteRows
		}
		plans = append(plans, p)
	}
	return plans, refusals
}
