package main

import (
	"fmt"
	"slices"
)

func (result *runResult) completeCoverage(version int, audit []auditRow, candidates []finalIdentityCandidate, retried bool) {
	result.Retried = false
	fail := func(format string, args ...any) {
		result.Failures = append(result.Failures, result.Options.label()+": "+fmt.Sprintf(format, args...))
	}
	if len(result.Children) == 0 {
		fail("missing backend coverage: no completed child for version %d", version)
		return
	}
	completed := &result.Children[len(result.Children)-1]
	if completed.Exit != 0 {
		return
	}
	if completed.Interrupted != "" || completed.ObservationError != "" || completed.CompletionError != "" {
		fail("missing backend coverage: the completed child has interruption or observation faults")
		return
	}
	var committed []auditRow
	for _, row := range audit {
		if row.Version == int64(version) && row.LockType == "relation" && row.PID != 0 {
			committed = append(committed, row)
		}
	}
	if len(committed) == 0 {
		fail("missing backend coverage: the completed child left no version commit audit for %d", version)
		return
	}
	if err := matchingAuditCoverage(result.Reads, committed, completed.Label, completed.Application, candidates); err != nil {
		fail("missing backend coverage for version %d: %v", version, err)
		return
	}
	for _, row := range committed {
		if !slices.Contains(completed.Backends, row.PID) {
			completed.Backends = append(completed.Backends, row.PID)
		}
	}
	result.Retried = retried && len(result.Failures) == 0
}
