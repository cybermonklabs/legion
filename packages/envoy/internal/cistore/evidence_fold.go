package cistore

import (
	"slices"
	"sort"
	"strconv"
	"time"

	"github.com/sjawhar/envoy/cievidence"
	"github.com/sjawhar/envoy/internal/contracts"
)

func evidenceNumber(value string) int64 { n, _ := strconv.ParseInt(value, 10, 64); return n }

func evidenceRun(o contracts.CIObservation) cievidence.CheckRun {
	return cievidence.CheckRun{
		ID: int64(o.CheckRunID), AppID: evidenceNumber(o.AppID), AppSlug: o.AppSlug, Name: o.CheckName,
		Status: cievidence.RunStatus(o.Status), Conclusion: cievidence.Conclusion(o.Conclusion),
		StartedAt: parseEvidenceTime(o.StartedAt), CompletedAt: parseEvidenceTime(o.CompletedAt),
		URL: o.URL, CheckSuiteID: evidenceNumber(o.CheckSuiteID), WorkflowEvent: o.WorkflowEvent,
		Output: cievidence.Output{Title: o.OutputTitle, Summary: o.OutputSummary},
	}
}

// foldRuns is the fold of check-run observations, all of one head, into its evidence record
// (writeHead applies it after the bridge). A record it starts for a head the store held no record
// of asks a read unless each run is at its first state, queued.
func foldRuns(observations []contracts.CIObservation) func(*evidenceValue, uint64) bool {
	return func(value *evidenceValue, seq uint64) bool {
		fresh := value.Seq == 0
		changed := false
		for _, o := range observations {
			if value.takeRun(evidenceRun(o), seq) {
				changed = true
			}
			if fresh && o.Status != string(cievidence.RunQueued) {
				value.AskReason = "late observation of an unknown head"
			}
		}
		value.askForHeldRuns()
		return changed
	}
}

// takeRun follows CompareRun and the model's takeRun: an unresolved result keeps
// the first completion, and only its first unresolved transition takes a sequence.
// Equal observations cannot supply metadata. Equal read answers can supply it,
// without changing the source state, its sequence or its resolving read point.
func (value *evidenceValue) takeRun(incoming cievidence.CheckRun, seq uint64) bool {
	incoming.Output = cievidence.CutOutput(incoming.Output.Title, incoming.Output.Summary)
	incoming.Held = runNeedsRead(incoming)
	if suite, ok := value.Suites[strconv.FormatInt(incoming.CheckSuiteID, 10)]; ok && incoming.WorkflowEvent == "" {
		incoming.WorkflowEvent = suite.WorkflowEvent
	}
	i := sort.Search(len(value.Record.CheckRuns), func(i int) bool { return value.Record.CheckRuns[i].ID >= incoming.ID })
	if i == len(value.Record.CheckRuns) || value.Record.CheckRuns[i].ID != incoming.ID {
		stampEvidenceRun(&incoming, seq)
		value.Record.CheckRuns = append(value.Record.CheckRuns, cievidence.CheckRun{})
		copy(value.Record.CheckRuns[i+1:], value.Record.CheckRuns[i:])
		value.Record.CheckRuns[i] = incoming
		return true
	}
	current := value.Record.CheckRuns[i]
	comparison := current
	if read, ok := value.EqualReads[current.ID]; ok {
		comparison.Read = &read
	}
	switch cievidence.CompareRun(comparison, incoming) {
	case cievidence.Newer:
		delete(value.EqualReads, incoming.ID)
		stampEvidenceRun(&incoming, seq)
		value.Record.CheckRuns[i] = incoming
		return true
	case cievidence.Unresolved:
		if current.Unresolved {
			return false
		}
		current.Unresolved, current.Seq = true, seq
		value.Record.CheckRuns[i] = current
		return true
	case cievidence.Equal:
		if incoming.Read == nil || value.Read != nil && incoming.Read.ReadAt.Before(value.Read.ReadAt) {
			return false
		}
		if incoming.Status == cievidence.RunCompleted {
			if value.EqualReads == nil {
				value.EqualReads = make(map[int64]cievidence.ReadPoint)
			}
			value.EqualReads[incoming.ID] = *incoming.Read
		}
		// The read supplies fields, not a different source observation. Unknown
		// times of a held run are filled too (CompareRun's wildcard times).
		incoming.Status, incoming.Conclusion = current.Status, current.Conclusion
		if !current.StartedAt.IsZero() || !current.Held {
			incoming.StartedAt = current.StartedAt
		}
		if !current.CompletedAt.IsZero() || !current.Held {
			incoming.CompletedAt = current.CompletedAt
		}
		incoming.Unresolved, incoming.Seq, incoming.Read = current.Unresolved, current.Seq, current.Read
		value.Record.CheckRuns[i] = incoming
		return true
	default:
		return false
	}
}

func stampEvidenceRun(run *cievidence.CheckRun, seq uint64) {
	run.Unresolved = false
	if run.Status == cievidence.RunCompleted {
		run.Seq = seq
		return
	}
	// The model projects no resolving read or completion sequence before a run
	// completes. Status still orders every read answer against an observation.
	run.Seq, run.Read = 0, nil
}

// Missing fields must not become a revision's evidence just because AppID is
// known. Zero times and empty output/event are legitimate GitHub values; the
// bridge explicitly marks older-build runs Held until a read supplies those.
func runNeedsRead(run cievidence.CheckRun) bool {
	switch run.Status {
	case cievidence.RunQueued, cievidence.RunInProgress, cievidence.RunCompleted, cievidence.RunWaiting, cievidence.RunRequested, cievidence.RunPending:
	default:
		return true
	}
	return run.Held || run.ID <= 0 || run.AppID <= 0 || run.AppSlug == "" || run.Name == "" || run.URL == "" || run.CheckSuiteID <= 0 ||
		run.Status == cievidence.RunCompleted && run.Conclusion.Class() == cievidence.ClassNotCompleted
}

func (value *evidenceValue) hasHeldRun() bool {
	for _, run := range value.Record.CheckRuns {
		if run.Held {
			return true
		}
	}
	return false
}

// holdsForRead reports whether the record knows a run or a status only from a pull request's
// record the build before wrote, whose other fields only a read answer gives: the record is not
// complete while it does.
func (value *evidenceValue) holdsForRead() bool {
	return value.hasHeldRun() || len(value.HeldStatuses) > 0
}

func (value *evidenceValue) askForHeldRuns() {
	for _, run := range value.Record.CheckRuns {
		if run.Held {
			value.AskReason = "check run held for a whole read"
			return
		}
		if run.Unresolved {
			value.AskReason = "differing completed observations"
			return
		}
	}
	if len(value.HeldStatuses) > 0 {
		value.AskReason = "commit status held for a whole read"
	}
}

func evidenceStatus(o contracts.StatusObservation) cievidence.Status {
	return cievidence.Status{ID: evidenceNumber(o.ID), Context: o.Context, State: cievidence.StatusState(o.State), CreatedAt: parseEvidenceTime(o.CreatedAt), TargetURL: o.URL, Description: o.Description, CreatorLogin: o.CreatorLogin, CreatorID: evidenceNumber(o.CreatorID)}
}

func takeEvidenceStatus(statuses *[]cievidence.Status, incoming cievidence.Status) bool {
	i := sort.Search(len(*statuses), func(i int) bool { return (*statuses)[i].Context >= incoming.Context })
	if i < len(*statuses) && (*statuses)[i].Context == incoming.Context {
		if cievidence.CompareStatus((*statuses)[i], incoming) != cievidence.Newer {
			return false
		}
		(*statuses)[i] = incoming
		return true
	}
	*statuses = append(*statuses, cievidence.Status{})
	copy((*statuses)[i+1:], (*statuses)[i:])
	(*statuses)[i] = incoming
	return true
}

// takeStatus folds an observed status, or a read answer's, into the record: the context's newest
// status in any state and its newest terminal one. A status GitHub gave whole replaces one the
// bridge held from a pull request's record (bridgeStatus), and so ends that hold. A newest status
// that lacks a field R2 requires of a status (its id, its created_at or its creator) is held as the
// bridge's is: no revision carries it, the record is not complete, and a read is asked, whose answer
// gives it whole.
func (value *evidenceValue) takeStatus(status cievidence.Status) bool {
	changed := takeEvidenceStatus(&value.Record.Statuses, status)
	if changed {
		value.HeldStatuses = slices.DeleteFunc(value.HeldStatuses, func(context string) bool { return context == status.Context })
		if statusNeedsRead(status) {
			value.HeldStatuses = append(value.HeldStatuses, status.Context)
			slices.Sort(value.HeldStatuses)
		}
		if len(value.HeldStatuses) == 0 {
			value.HeldStatuses = nil
		}
	}
	if contracts.TerminalStatusState(string(status.State)) && takeEvidenceStatus(&value.TerminalStatuses, status) {
		changed = true
	}
	return changed
}

// statusNeedsRead reports whether status lacks a field a revision's status must carry
// (cievidence.Status): its GitHub id, its created_at or its creator.
func statusNeedsRead(status cievidence.Status) bool {
	return status.ID <= 0 || status.CreatedAt.IsZero() || status.CreatorLogin == "" || status.CreatorID <= 0
}

// foldStatus is the fold of one commit status observation into its head's evidence record. A
// status carries its whole state, so a first one shows no missed history and asks nothing, unless
// it lacks a field a revision's status carries (takeStatus): then it asks a read.
func foldStatus(o contracts.StatusObservation) func(*evidenceValue, uint64) bool {
	return func(value *evidenceValue, _ uint64) bool {
		status := evidenceStatus(o)
		changed := value.takeStatus(status)
		if changed && slices.Contains(value.HeldStatuses, status.Context) {
			value.askForHeldRuns()
		}
		return changed
	}
}

// foldSuite is the fold of one check-suite observation, or of a workflow run's event of a suite,
// into its head's evidence record.
func foldSuite(o contracts.CIObservation) func(*evidenceValue, uint64) bool {
	return func(value *evidenceValue, _ uint64) bool {
		current, exists := value.Suites[o.SuiteID]
		next := current
		if o.Status != "" {
			incoming := cievidence.CheckRun{ID: evidenceNumber(o.SuiteID), Status: cievidence.RunStatus(o.Status), Conclusion: cievidence.Conclusion(o.Conclusion), CompletedAt: parseEvidenceTime(o.ObservedAt)}
			held := cievidence.CheckRun{ID: incoming.ID, Status: cievidence.RunStatus(reportedStatus(current.Suite)), Conclusion: cievidence.Conclusion(current.Conclusion), CompletedAt: parseEvidenceTime(current.ObservedAt)}
			if !exists || cievidence.CompareRun(held, incoming) == cievidence.Newer {
				next.Suite = Suite{ID: o.SuiteID, AppID: o.AppID, Status: o.Status, Conclusion: o.Conclusion, ObservedAt: o.ObservedAt, NoPullRequest: o.SuiteListsNoPullRequest}
				if awaitsApproval(next.Suite) {
					next.Status = approvalWaitStatus
				}
			}
		}
		if o.WorkflowEvent != "" {
			next.WorkflowEvent = o.WorkflowEvent
		}
		if exists && current == next {
			return false
		}
		if value.Suites == nil {
			value.Suites = map[string]evidenceSuite{}
		}
		value.Suites[o.SuiteID] = next
		for i := range value.Record.CheckRuns {
			if value.Record.CheckRuns[i].CheckSuiteID == evidenceNumber(o.SuiteID) {
				value.Record.CheckRuns[i].WorkflowEvent = next.WorkflowEvent
			}
		}
		// Like a run's first queued observation, a suite before its start (or a workflow event
		// alone, which carries no suite state) is how a new head begins and asks nothing.
		if value.Seq == 0 && suitePastStart(o.Status) {
			value.AskReason = "late observation of an unknown head"
		}
		return true
	}
}

// suitePastStart reports whether a check suite's status is past every status a new head's suite
// holds before it completes: completed, which every status GitHub documents for a suite before it
// (requested, queued, pending, waiting, in_progress) is not, so a head first seen through it missed
// earlier observations. An empty status is a workflow event alone.
func suitePastStart(status string) bool {
	return status == string(cievidence.RunCompleted)
}

// evidenceCheck is the settlement projection of one run. An unresolved check is
// running at the completion it first held, never a pass selected by arrival.
func evidenceCheck(run cievidence.CheckRun) Check {
	status, conclusion := string(run.Status), string(run.Conclusion)
	at := run.StartedAt
	if !run.CompletedAt.IsZero() {
		at = run.CompletedAt
	}
	if run.Unresolved {
		status, conclusion = "in_progress", ""
	}
	observed := ""
	if !at.IsZero() {
		observed = at.Format(time.RFC3339Nano)
	}
	app := ""
	if run.AppID > 0 {
		app = strconv.FormatInt(run.AppID, 10)
	}
	return Check{Name: run.Name, CheckRunID: checkRunID(run.ID), AppID: app, URL: run.URL, Status: status, Conclusion: conclusion, ObservedAt: observed}
}

func (value evidenceValue) settled() bool {
	if len(value.Record.CheckRuns) == 0 {
		return false
	}
	type checkIdentity struct {
		app  int64
		name string
	}
	newest := make(map[checkIdentity]cievidence.CheckRun)
	for _, run := range value.Record.CheckRuns {
		key := checkIdentity{run.AppID, run.Name}
		if held, ok := newest[key]; ok {
			candidates := [2]cievidence.CheckRun{held, run}
			run, _ = cievidence.NewestRunOfName(candidates[:], run.Name)
		}
		newest[key] = run
	}
	for _, run := range newest {
		check := evidenceCheck(run)
		if run.Held || classify(check) == catRunning || classify(check) == catQueued {
			return false
		}
	}
	for _, suite := range value.Suites {
		if suite.Status != "" && suiteHolds(suite.Suite) {
			return false
		}
	}
	return true
}

// revisionRecord leaves out held runs and held statuses, but never changes the source value.
func (value evidenceValue) revisionRecord() cievidence.Record {
	record := value.Record
	if value.hasHeldRun() {
		record.CheckRuns = make([]cievidence.CheckRun, 0, len(value.Record.CheckRuns))
		for _, run := range value.Record.CheckRuns {
			if !run.Held {
				record.CheckRuns = append(record.CheckRuns, run)
			}
		}
	}
	if len(value.HeldStatuses) > 0 {
		record.Statuses = make([]cievidence.Status, 0, len(value.Record.Statuses))
		for _, status := range value.Record.Statuses {
			if !slices.Contains(value.HeldStatuses, status.Context) {
				record.Statuses = append(record.Statuses, status)
			}
		}
	}
	return record
}
