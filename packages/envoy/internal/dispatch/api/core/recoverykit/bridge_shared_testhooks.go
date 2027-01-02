//go:build testhooks

package recoverykit

import (
	"sync"
	"time"

	"github.com/sjawhar/envoy/clock"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// What the tests of several subjects borrow of this package's private parts. Each goes when the code it
// names has a package of its own.

var DetachedFromForTest = DetachedFrom

var LockPersonMarksForTest = LockPersonMarks

const MarksAloneForTest = MarksAlone

func NewWriteConflictCaseForTest(f WriteConflictCaseFieldsForTest) *WriteConflictCase {
	return &WriteConflictCase{Attempt: f.Attempt, Fault: f.Fault, Id: f.Id, Route: f.Route}
}

const PersonMarksLockNamespaceForTest = personMarksLockNamespace

type WriteAttemptTraceForTest = WriteAttemptTrace

func WriteAttemptTraceRouteForTest(v *WriteAttemptTrace) string { return v.Route }

type WriteConflictCaseFieldsForTest struct {
	Attempt int
	Fault   store.ConflictFault
	Id      string
	Route   string
}

type WriteConflictCaseForTest = WriteConflictCase

func WriteConflictCaseIdForTest(v *WriteConflictCase) string { return v.Id }

func WriteConflictHookCasesForTest(v *WriteConflictHook) *[]WriteConflictCase { return &v.Cases }

func WriteConflictHookMuForTest(v *WriteConflictHook) *sync.Mutex { return &v.Mu }

func WriteConflictHookTracesForTest(v *WriteConflictHook) []*WriteAttemptTrace { return v.Traces }

func NewSweepCutoffForTest(f SweepCutoffFieldsForTest) *SweepCutoff {
	return &SweepCutoff{At: f.At, Clock: f.Clock}
}

type SweepCutoffFieldsForTest struct {
	At    time.Time
	Clock clock.Clock
}
