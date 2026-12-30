package waysback

import (
	"regexp"
	"strings"
)

// OutboxRule says what the runner does with the queued outbox rows of a kind the target does not
// decode.
type OutboxRule struct {
	// Procedure names the procedure of packages/daemon/internal/store that takes the kind back; ""
	// deletes the rows.
	Procedure string
}

// OutboxRules holds the rule of each outbox kind.
var OutboxRules = map[string]OutboxRule{}

var kindLiteral = regexp.MustCompile(`'([^']+)'`)

// restoredKinds reads the kinds the way back of 20261207062440_drop_outbox_kinds puts back.
func restoredKinds(statements []string, stillRecorded func(int) bool) []string {
	var kinds []string
	for _, statement := range statements {
		if !strings.HasPrefix(strings.ToLower(statement), "insert into outbox_kinds") {
			continue
		}
		for _, match := range kindLiteral.FindAllStringSubmatch(statement, -1) {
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

// kindPlan is what the run does with the queued rows of one kind the target does not decode.
type kindPlan struct {
	Kind      string
	Rows      int64
	Action    kindAction
	Procedure string
}

// planKinds plans each kind of counts, the queued rows of each kind the target does not decode.
func planKinds(counts map[string]int64, steps []step, recorded []recordedVersion, applying map[string]bool) ([]kindPlan, []string) {
	var plans []kindPlan
	for kind, rows := range counts {
		plans = append(plans, kindPlan{Kind: kind, Rows: rows, Action: deleteRows})
	}
	return plans, nil
}
