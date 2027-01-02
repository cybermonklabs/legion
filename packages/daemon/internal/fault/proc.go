package fault

import (
	"os"

	"github.com/sjawhar/legion/daemon/internal/fault/faultcore"
)

// The process policy is package faultcore's, which the tool supervisor and the tool wrapper link
// on their own; these names keep it reachable beside the other boundaries' policies.
const ProcBoundary = faultcore.ProcBoundary

const (
	ProcRead   = faultcore.ProcRead
	ProcScan   = faultcore.ProcScan
	ProcAlive  = faultcore.ProcAlive
	ProcSignal = faultcore.ProcSignal
)

const ProcUnsupported = faultcore.ProcUnsupported

type (
	ProcStat      = faultcore.ProcStat
	ProcReadClock = faultcore.ProcReadClock
)

func ProcScanClass(err error) Class { return faultcore.ProcScanClass(err) }

func ProcError(op Op, err error) *Error { return faultcore.ProcError(op, err) }

func ProcWaitError(err error) *Error { return faultcore.ProcWaitError(err) }

func ProcEntries(entries []os.DirEntry) []os.DirEntry { return faultcore.ProcEntries(entries) }

func ProcNames(names []string) []string { return faultcore.ProcNames(names) }

func ProcDescendantWaitError(err error) *Error { return faultcore.ProcDescendantWaitError(err) }

func ProcNamespaceParentError(err error) *Error { return faultcore.ProcNamespaceParentError(err) }

func ProcNamespaceLinkError(err error) *Error { return faultcore.ProcNamespaceLinkError(err) }

func ProcKillError(err error) *Error { return faultcore.ProcKillError(err) }

func ProcHandleSignalError(err error) *Error { return faultcore.ProcHandleSignalError(err) }

func ProcProbeExists(err error) bool { return faultcore.ProcProbeExists(err) }

func ParseProcStat(raw []byte) (ProcStat, error) { return faultcore.ParseProcStat(raw) }

func ProcReadError(dir string, err error, clock ProcReadClock) *Error {
	return faultcore.ProcReadError(dir, err, clock)
}

func procOperations() []Operation { return faultcore.ProcOperations() }
