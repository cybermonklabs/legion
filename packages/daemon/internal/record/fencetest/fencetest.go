// Package fencetest holds what a test that reads queued outbox rows back needs of the fence every
// row carries (record.Fence): a case that compares what a row says of its issue's work compares it
// without the run and the phase entry the row was queued at, which a case of the fence itself reads
// instead (record.FenceOf).
package fencetest

import (
	"reflect"

	"github.com/sjawhar/legion/daemon/internal/record"
)

// Unfenced is payload without the parts of the fence a writer of this release stamps on it
// (record.Fenced): the phase entry and the pod where its kind carries them (record.FenceKeysOf),
// and the run on a kind whose run field is the fence's alone. A run a kind carried before the
// fence (runBeforeFence) is part of what the row says, and stays. A supervise start carries no
// fence, so it keeps its entry, which is its task's entry. An ordinary status row also loses the
// Dispatch status its record held when it was queued (record.StatusWrite.DispatchStatus), which
// record.NewFencedRow stamps beside the fence. Each part is the field of its name, as every fenced
// kind names it (record's TestEveryOutboxKindNamesItsRunOrSaysWhyNot).
func Unfenced(payload record.OutboxPayload) record.OutboxPayload {
	keys, fenced := record.FenceKeysOf(payload)
	if !fenced {
		return payload
	}
	value := reflect.New(reflect.TypeOf(payload)).Elem()
	value.Set(reflect.ValueOf(payload))
	for _, part := range []struct {
		field   string
		stamped bool
	}{
		{"Generation", !runBeforeFence[keys.Kind]},
		{"Entry", keys.Entry},
		{"PodUID", keys.PodUID},
		{"DispatchStatus", keys.Kind == record.OutboxKindDispatchStatus},
	} {
		if part.stamped {
			value.FieldByName(part.field).SetZero()
		}
	}
	return value.Interface().(record.OutboxPayload)
}

// runBeforeFence is each fenced kind whose payload carried its run before the fence did: a
// supervise request's, a gate seed's, a pod effect's and a branch's.
var runBeforeFence = map[record.OutboxKind]bool{
	record.OutboxKindSupervise:        true,
	record.OutboxKindGateSeed:         true,
	record.OutboxKindPendingBasisSeed: true,
	record.OutboxKindIssueSuspend:     true,
	record.OutboxKindIssueBundle:      true,
	record.OutboxKindIssueRelease:     true,
	record.OutboxKindIssueBranch:      true,
	record.OutboxKindTaskBranch:       true,
}
