//go:build testhooks

package testserver

import (
	"slices"
	"testing"

	"github.com/google/uuid"
	"github.com/jackc/pgerrcode"

	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/api/core"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store"
	"github.com/cybermonklabs/legion/packages/envoy/internal/dispatch/store/storetest"
)

func RefuseCommits(served *api.ServerForTest, target string, attempt int) func() []core.WriteAttemptTraceForTest {
	return MeetConflict(served, target, attempt, store.ConflictFault{
		SQLState: pgerrcode.SerializationFailure, Place: store.CommitConflict, Transaction: 1,
	})
}

func MeetConflict(served *api.ServerForTest, target string, attempt int, fault store.ConflictFault) func() []core.WriteAttemptTraceForTest {
	hook, id := (*api.ServerConflictHookForTest(served)), uuid.NewString()
	core.WriteConflictHookMuForTest(hook).Lock()
	defer core.WriteConflictHookMuForTest(hook).Unlock()
	earlier := slices.Clone(core.WriteConflictHookTracesForTest(hook))
	(*core.WriteConflictHookCasesForTest(hook)) = append((*core.WriteConflictHookCasesForTest(hook)), *core.NewWriteConflictCaseForTest(core.WriteConflictCaseFieldsForTest{
		Id: id, Route: target, Attempt: attempt, Fault: fault,
	}))
	return func() []core.WriteAttemptTraceForTest {
		core.WriteConflictHookMuForTest(hook).Lock()
		defer core.WriteConflictHookMuForTest(hook).Unlock()
		(*core.WriteConflictHookCasesForTest(hook)) = slices.DeleteFunc((*core.WriteConflictHookCasesForTest(hook)), func(armed core.WriteConflictCaseForTest) bool { return core.WriteConflictCaseIdForTest(&armed) == id })
		var ran []core.WriteAttemptTraceForTest
		for _, trace := range core.WriteConflictHookTracesForTest(hook) {
			if core.WriteAttemptTraceRouteForTest(trace) == target && !slices.Contains(earlier, trace) {
				ran = append(ran, *trace)
			}
		}
		return ran
	}
}

func NewHookedCommandWitness(t *testing.T) CommandWitness {
	t.Helper()
	return NewCookieCommandWitness(t, storetest.Open(t), true)
}
