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
// (writeHead applies it after the bridge): each by observeRun, so a completion of a guarded run
// leaves it unresolved.
func foldRuns(observations []contracts.CIObservation) func(*evidenceValue, uint64) bool {
	return func(value *evidenceValue, seq uint64) bool {
		changed := false
		for _, o := range observations {
			if value.observeRun(evidenceRun(o), seq) {
				changed = true
			}
		}
		value.askForHeldRuns()
		return changed
	}
}

// takeRun follows CompareRun and the model's takeRun: an unresolved result stores the run in a form
// of its observations alone (unresolve), and only its first unresolved transition takes a sequence.
// Equal observations cannot supply metadata. Equal read answers can supply it,
// without changing the source state, its sequence or its resolving read point.
// A run the series holds as a display's lower bound (LowerBounds) is confirmed or
// replaced as confirmsLowerBound says, at one version, even where its status is the
// one the bound holds. A run whose whole state a held one replaces keeps that whole
// state as its last full row, and a state given whole ends it (keepLastFull). A state given
// whole also ends the run's mark as one no read can make whole (Unmendable), a change even where
// the run's state stays as it was.
func (value *evidenceValue) takeRun(incoming cievidence.CheckRun, seq uint64) bool {
	mended := !runNeedsRead(incoming) && value.mended(incoming.ID)
	return value.takeRunState(incoming, seq) || mended
}

func (value *evidenceValue) takeRunState(incoming cievidence.CheckRun, seq uint64) bool {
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
	if bound, ok := value.LowerBounds[current.ID]; ok {
		if !confirmsLowerBound(incoming, bound) {
			return false
		}
		delete(value.LowerBounds, current.ID)
		delete(value.EqualReads, current.ID)
		stampEvidenceRun(&incoming, seq)
		value.keepLastFull(current, incoming)
		value.Record.CheckRuns[i] = incoming
		return true
	}
	comparison := current
	if read, ok := value.EqualReads[current.ID]; ok {
		comparison.Read = &read
	}
	switch cievidence.CompareRun(comparison, incoming) {
	case cievidence.Newer:
		delete(value.EqualReads, incoming.ID)
		stampEvidenceRun(&incoming, seq)
		value.keepLastFull(current, incoming)
		value.Record.CheckRuns[i] = incoming
		return true
	case cievidence.Unresolved:
		return value.unresolve(i, incoming, seq)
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
		value.keepLastFull(current, incoming)
		value.Record.CheckRuns[i] = incoming
		return true
	default:
		return false
	}
}

// unresolve makes value's run i unresolved at seq after incoming, a completed observation of it that
// differs from the one value holds (a held empty one where a carried conclusion made the
// difference), or takes incoming into a run it holds unresolved already, keeping that run's
// sequence. The run is stored in a form that depends only on the set of observations, never on
// their order, so two stores given them in opposite orders hold the same record and send the same
// revisions (R6): its id and status completed; each identity field (App id and slug, name, URL,
// check suite and workflow event) from whichever observation holds one; no conclusion, start,
// completion, output or resolving read, on which two completions can disagree; and held while every
// observation was a held one, a sparse fact of a record, so one whole observation, also a later
// one, makes it whole. A run that stays held keeps its last full row, the whole state from before
// its sparse facts, which no order of them changes, so a run a revision carried never leaves it; a
// whole one has none and is carried itself. A read answer still settles it by its boundary
// (CompareRun). It answers whether the stored run changed.
func (value *evidenceValue) unresolve(i int, incoming cievidence.CheckRun, seq uint64) bool {
	current := value.Record.CheckRuns[i]
	if current.Unresolved {
		seq = current.Seq
	}
	run := cievidence.CheckRun{
		ID: current.ID, AppID: max(current.AppID, incoming.AppID), AppSlug: max(current.AppSlug, incoming.AppSlug),
		Name: max(current.Name, incoming.Name), Status: cievidence.RunCompleted, URL: max(current.URL, incoming.URL),
		CheckSuiteID: max(current.CheckSuiteID, incoming.CheckSuiteID), WorkflowEvent: max(current.WorkflowEvent, incoming.WorkflowEvent),
		Unresolved: true, Seq: seq,
	}
	run.Held = current.Held && incoming.Held
	_, full := value.LastFull[run.ID]
	if run == current && (run.Held || !full) {
		return false
	}
	if !run.Held {
		delete(value.LastFull, run.ID)
	}
	value.Record.CheckRuns[i] = run
	return true
}

// confirmsLowerBound reports whether incoming, a source observation or a read answer of a run held
// as a display's lower bound that the version bound bridged (LowerBounds), takes the bound's place: a
// read answer whose boundary is at or above bound, at any status, since it read the run after the
// display was bridged; otherwise a state of queued, the bound's own status, or of a later one, whose
// times the bound, which holds none, cannot contradict. A status before queued (waiting, requested
// or pending) of an observation or of a read begun before bound changes nothing.
func confirmsLowerBound(incoming cievidence.CheckRun, bound uint64) bool {
	if incoming.Read != nil && incoming.Read.Boundary >= bound {
		return true
	}
	switch incoming.Status {
	case cievidence.RunQueued, cievidence.RunInProgress, cievidence.RunCompleted:
		return true
	}
	return false
}

// keepLastFull keeps current, a run's state the series held, as the run's last full row
// (LastFull) where next, the state taking its place, is held and current was whole; and ends the
// run's last full row where next is whole. A held state replacing a held one leaves it as it is.
func (value *evidenceValue) keepLastFull(current, next cievidence.CheckRun) {
	switch {
	case !next.Held:
		delete(value.LastFull, next.ID)
	case !current.Held:
		if value.LastFull == nil {
			value.LastFull = map[int64]cievidence.CheckRun{}
		}
		value.LastFull[current.ID] = current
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

// askForHeldRuns sets the read the head owes for what its record holds that only a read answer
// settles (heldRead), and ends a deferral of the read (ReadDeferred): a write that keeps the read
// deferred defers it again after its fold (settleDeferredRead). It never clears AskReason.
func (value *evidenceValue) askForHeldRuns() {
	if reason := value.heldRead(); reason != "" {
		value.AskReason, value.ReadDeferred = reason, false
	}
}

// heldRead is the read the head owes for what its record holds that only a read answer settles: a
// held run, an unresolved run, a live guard or a standing whole-read hold while the head is not
// LegacyGuardUnreadable, or a held commit status; "" where it holds none of them. A held run a read
// answer marked as one no read can make whole (Unmendable) asks no read of its fields; its
// unresolved state, its guard and the whole-read hold still ask theirs.
func (value *evidenceValue) heldRead() string {
	for _, run := range value.Record.CheckRuns {
		if run.Held && !value.unmendable(run.ID) {
			return "check run held for a whole read"
		}
		if run.Unresolved {
			return "differing completed observations"
		}
	}
	if !value.LegacyGuardUnreadable && value.hasLiveGuard() {
		return askGuarded
	}
	if !value.LegacyGuardUnreadable && value.holdStands() {
		return askWholeRead
	}
	if len(value.HeldStatuses) > 0 {
		return "commit status held for a whole read"
	}
	return ""
}

func evidenceStatus(o contracts.StatusObservation) cievidence.Status {
	return cievidence.Status{ID: evidenceNumber(o.ID), Context: o.Context, State: cievidence.StatusState(o.State), CreatedAt: parseEvidenceTime(o.CreatedAt), TargetURL: o.URL, Description: o.Description, CreatorLogin: o.CreatorLogin, CreatorID: evidenceNumber(o.CreatorID)}
}

// takeEvidenceStatus folds incoming into statuses, one status of each context in context order, and
// reports whether it changed them: incoming replaces the status of its context where it is newer
// (cievidence.CompareStatus), and, where read, where it is the same status with a whole creator
// other than the one held. A creator orders nothing: a `status` webhook names its delivery's
// sender as the creator, which GitHub does not promise is the creator its statuses list names
// (contracts.GithubStatusEventObservation), so GitHub's read of the same status corrects that
// attribution, and the same status from a webhook leaves the creator held, a read's included.
func takeEvidenceStatus(statuses *[]cievidence.Status, incoming cievidence.Status, read bool) bool {
	i := sort.Search(len(*statuses), func(i int) bool { return (*statuses)[i].Context >= incoming.Context })
	if i < len(*statuses) && (*statuses)[i].Context == incoming.Context {
		switch held := (*statuses)[i]; cievidence.CompareStatus(held, incoming) {
		case cievidence.Newer:
		case cievidence.Equal:
			if !read || incoming.CreatorLogin == "" || incoming.CreatorID <= 0 ||
				(incoming.CreatorLogin == held.CreatorLogin && incoming.CreatorID == held.CreatorID) {
				return false
			}
		default:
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
// status in any state and its newest terminal one. read says GitHub's read of the head gave it,
// whose creator corrects the one a `status` webhook named of the same status (takeEvidenceStatus).
// A status GitHub gave whole replaces one the bridge held from a pull request's record
// (bridgeStatus), and so ends that hold. A newest status that lacks a field R2 requires of a status
// (its id, its created_at or its creator) is held as the bridge's is: no revision carries it, the
// record is not complete, and a read is asked, whose answer gives it whole.
func (value *evidenceValue) takeStatus(status cievidence.Status, read bool) bool {
	changed := takeEvidenceStatus(&value.Record.Statuses, status, read)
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
	if contracts.TerminalStatusState(string(status.State)) && takeEvidenceStatus(&value.TerminalStatuses, status, read) {
		changed = true
	}
	return changed
}

// statusNeedsRead reports whether status lacks a field a revision's status must carry
// (cievidence.Status): its GitHub id, its created_at or its creator.
func statusNeedsRead(status cievidence.Status) bool {
	return status.ID <= 0 || status.CreatedAt.IsZero() || status.CreatorLogin == "" || status.CreatorID <= 0
}

// foldStatus is the fold of one commit status observation into its head's evidence record: a
// `status` webhook's (Webhook, Store.RecordStatus), whose creator a read corrects (takeStatus), or
// else Dispatch's read of GitHub (Writer.RecordStatus). A status that lacks a field a revision's
// status carries is held (takeStatus), and the record asks a read for it.
func foldStatus(o contracts.StatusObservation) func(*evidenceValue, uint64) bool {
	return func(value *evidenceValue, _ uint64) bool {
		status := evidenceStatus(o)
		changed := value.takeStatus(status, !o.Webhook)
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
		return true
	}
}

// evidenceCheck is the settlement projection of one run. An unresolved check is running with no
// conclusion and no observed time: no one completion of it stands (unresolve), so none dates it.
func evidenceCheck(run cievidence.CheckRun) Check {
	status, conclusion := string(run.Status), string(run.Conclusion)
	at := run.StartedAt
	if !run.CompletedAt.IsZero() {
		at = run.CompletedAt
	}
	if run.Unresolved {
		status, conclusion, at = "in_progress", "", time.Time{}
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
		if run.Held || value.guarded(run.ID) || classify(check) == catRunning || classify(check) == catQueued {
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

// revisionRecord leaves out held runs and held statuses, but never changes the source value. A held
// run with a last full row (LastFull) is carried as that row, whole, so a run a revision carried
// stays in the revisions of its series while a source fact without R2's fields holds it; a held
// run with none, such as a display's lower bound, stays out.
func (value evidenceValue) revisionRecord() cievidence.Record {
	record := value.Record
	if value.hasHeldRun() {
		record.CheckRuns = make([]cievidence.CheckRun, 0, len(value.Record.CheckRuns))
		for _, run := range value.Record.CheckRuns {
			if !run.Held {
				record.CheckRuns = append(record.CheckRuns, run)
			} else if full, ok := value.LastFull[run.ID]; ok {
				record.CheckRuns = append(record.CheckRuns, full)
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
