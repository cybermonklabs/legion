// project_timeline_patch.go is the live hub's patched read of a project-timeline view of a preset
// window (dispatch://INFRA-2918, cut B): a burst of changes of deploy runs' jobs, which move which
// pull requests each deploy ships and so what the project counts, is answered by reading the jobs
// of the runs the changes name again, over the population the view's last read holds, where the
// full read reads every run and job of the window, 84 days of them. The changes beside them that
// mark no such view (deliveryView.touchedBy, as the hub marks views) are passed over. It runs only
// where every fallback case below is false, and every other read is the full read the route makes;
// the body it computes is computed by the function the route answers with
// (projectTimelineCompute), from a population built by the function the full read builds its own
// with (foldSourceRows).
package api

import (
	"context"
	"strconv"
	"time"
	"unsafe"

	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/evals"
	"github.com/sjawhar/envoy/internal/dispatch/store"
)

// The two reads a project-timeline view's recompute makes, which the hub's note and the
// recompute's log line name (deliveryViewRead.readKind): the patched read, and the full read, the
// route's read of the window.
const (
	readKindPatched = "patched"
	readKindFull    = "full"
)

// The fallback cases: why a view that held a read took the full read, which the hub's note and the
// recompute's log line name (deliveryViewRead.fallback) beside readKindFull. The patched read runs
// when none holds, and each case is decided at the line patchProjectTimeline names.
//
// A view that is not a project-timeline view of a preset window (F1) holds no read and never takes
// the patched read, as the route never does; a view that holds none yet takes the full read and
// names no case, as a view the cap dropped names fallbackCap.
const (
	// fallbackEpoch (F2): the hub's epoch moved since the held read, a reset of the change log, so
	// its position names nothing in the log now.
	fallbackEpoch = "F2"
	// fallbackChange (F3): a change after the held position that marks the view (touchedBy, the
	// function the hub marks views with) is of another kind than a job of a deploy run: a settings
	// change, a pull request, a deploy run, a session group, the eval_days changes of the settings
	// rewrite and of the defaults' publishing. A change that marks no project-timeline view (an
	// eval's readings, versions or day rows of a page or a rebuild, issue facts, a filing, a
	// production event, a pull-request checks run or one of its jobs) is passed over, as the hub
	// passes over it (projectTimelineChangedRuns).
	fallbackChange = "F3"
	// fallbackRunUnheld (F4): a changed job's run is not among the apply runs the held read lists
	// (a run created before the window, one of a repository no source reads, one the read did not
	// reach), or was created at or after the held window's end, whose jobs decide which runs the
	// read lists at all.
	fallbackRunUnheld = "F4"
	// fallbackRuns (F5): the changes name more runs than projectTimelinePatchRuns, or are more than
	// projectTimelinePatchChanges, so the reads of their jobs cost close to a full read.
	fallbackRuns = "F5"
	// fallbackShipped (F6): a deploy's new shipped set needs an attribution the held one does not
	// hold (evals.Attribution.Covers): a pull request it was not read for, or an owner key whose
	// readers it did not read, a deploy that ships nothing after a flip counting for the reader of
	// its repository's source key among them.
	fallbackShipped = "F6"
	// fallbackEnters (F7): the held read's enters moment has passed: a row the read left out has
	// joined the window.
	fallbackEnters = "F7"
	// fallbackRunGone (F8): a re-read finds that a changed run has no row any more.
	fallbackRunGone = "F8"
	// fallbackOutside (F9): a mark of the view since its last read did not come from the change
	// log: an event the feed carried (deliveryView.movedBy), a mark of the hub's own rules, or the
	// retry after a failed read. The held attribution and issue facts can be stale then, which
	// the change log's kinds do not say.
	fallbackOutside = "F9"
	// fallbackEarlier (F10): a re-read moves what the held read took from beside the jobs: the
	// moment the earlier rows of the window's deploys are read from (delivery.Deploys.Rejudged), or
	// the members of a repository's waiting line.
	fallbackEarlier = "F10"
	// fallbackCap: the view's hold was dropped for the cap (projectTimelineHeldCap) when its last
	// read ended, so it holds no read.
	fallbackCap = "cap"
)

const (
	// projectTimelinePatchRuns is the most runs the changes of one patched read may name (F5): the
	// reads of their jobs are one read of delivery_run_jobs for each repository whose runs they
	// name, and past this the statements cost close to the window's own two.
	projectTimelinePatchRuns = 64
	// projectTimelinePatchChanges is the most changes one patched read reads (F5): a catch-up
	// page, which a burst bigger than the hub reads in one pass is.
	projectTimelinePatchChanges = deliveryLivePage

	// projectTimelineHeldCap is the most bytes the project-timeline views of one generation may
	// hold between them (projectTimelineHold.bytes, by the estimate heldBytes makes): a view whose
	// read would take the total past it holds nothing, and its next read is the full read
	// (fallbackCap). The cap is 192 MiB, 4.7 percent of the 4 GiB the envoy-dispatch container is
	// given by default (appMemory, packages/envoy/infra/README.md), on the measurement of
	// TestAProjectTimelineViewAtTenTimesTheRateHoldsLessThanTheCap: one 84-day view at ten times
	// the bench's rate (200 deploy runs a day, 16,800 in the window with 34,439 of their jobs read,
	// and the stated rate's 1,596 pull requests) holds 19,670,392 bytes of heap (18.8 MiB), which
	// the hub counts at 23,990,437 (22.9 MiB, 1.22 of the measurement, so the count errs high);
	// the population the view keeps beside the hold, which the hub held before the hold, is 4.7
	// MiB more (24,651,056 bytes with both). The cap holds eight such views by the count. A handful
	// of project-timeline views stand at once (a project's page at one window, a few pages), so it
	// bounds the worst memory the holds add without taking one from a page that stands alone.
	projectTimelineHeldCap = 192 << 20
)

// projectTimelineHold is what a project-timeline view of a preset window keeps of its last read,
// full or patched, to answer a burst of changes of deploy jobs without reading the window again:
// the position and epoch of the change log it stands at, the delivery rules, the window it read
// and the population before the project filter (pop, whose run lists are empty: sources hold the
// runs, and the population is built from them again, foldSourceRows), each source repository's
// rows (deliverySourceRows: its apply runs with their jobs, its deploys with the earlier rows
// their shipped sets read, its waiting line), the attribution the filter counts rows by, and what
// the answer names and when a row the read left out joins its window. A patched read changes the
// held rows in place (the jobs of the runs it names, the judgement of the deploys they decide, the
// waiting line) and leaves a copy of the hold at its own position. One that falls back or fails
// after changing them starts no later patched read from them: the full read that follows replaces
// the hold, and a failed read marks the view outside the change log, so the next read is a full
// read (fallbackOutside).
type projectTimelineHold struct {
	epoch, seq  int64
	rules       *delivery.SourceRules
	from, to    time.Time
	pop         deliveryPopulation
	sources     []deliverySourceRows
	attribution evals.Attribution
	// enters is deliveryPopulation.enters of the read, which the filtered population carries and
	// this one is built before it is read.
	enters time.Time
	// issues, ancestors, sessions and components are what the answer names (deliveryViewRead): the
	// pull requests the population keeps are the same whatever a deploy's jobs say.
	issues, ancestors map[string]struct{}
	sessions          map[string]string
	components        bool
	// bytes is about how much memory the hold keeps, as of the full read it was made by
	// (heldBytes); a patched read moves a few runs' jobs and leaves it.
	bytes int64
}

// withoutRuns is pop with the lists a source repository's rows build (foldSourceRows) empty: the
// pull requests, labels and counts of the read, with none of the runs, jobs, deploys and waiting
// entries that projectTimelineHold's sources hold.
func (p deliveryPopulation) withoutRuns() deliveryPopulation {
	p.applyRuns, p.jobsByRun, p.windowRuns, p.windowJobs, p.windowShipped, p.waiting = nil, nil, nil, nil, nil, nil
	return p
}

// projectTimelineRunKey is a run as the change log names it: its repository and its id.
type projectTimelineRunKey struct {
	repo  string
	runID int64
}

// patchProjectTimeline is the patched read of a project-timeline view of a preset window at now,
// whose window is [from, to): it answers the body, true, where no fallback case holds, with read
// left what a full read leaves (the rules, the population, the names, the expiry, and the hold the
// next read starts from), and otherwise the fallback case that sends the view to the full read, or
// "" for a view that holds no read. Each case is decided where it is written below, in the order
// of its cost: those of the hold alone first, then the changes after the hold's position, each
// judged by whether it marks the view (projectTimelineChangedRuns, by the view's own touchedBy,
// which read carries, at now), then the reads of the runs' jobs. A failed read is an error, which
// the recompute answers as a full read's (deliveryView.retryLocked records it as an outside mark,
// so the retry is a full read).
//
// It reads the changes in (the hold's position, the position this read took], passing over those
// that mark the view not (the decision on F3, projectTimelineChangedRuns), the jobs of the runs
// they name (delivery.ReadRunJobs), each source repository's earlier rows' moment
// (delivery.Deploys.Rejudged) and, where a source holds a waiting line, that line; then it puts the
// jobs over the held rows, builds the population again (foldSourceRows), keeps it to the project
// by the held attribution (projectTimelineKept), narrows it to the window now as an expiry does
// (deliveryPopulation.narrowedTo) and computes the body the route computes
// (projectTimelineCompute).
func (h *deliveryHub) patchProjectTimeline(ctx context.Context, spec deliveryLiveSpec, now, from, to time.Time, read *deliveryViewRead) (projectTimelineResponse, string, bool, error) {
	held := read.held
	switch {
	case held == nil:
		return projectTimelineResponse{}, read.dropped, false, nil
	case held.epoch != read.epoch:
		return projectTimelineResponse{}, fallbackEpoch, false, nil
	case read.outsideMarked:
		return projectTimelineResponse{}, fallbackOutside, false, nil
	case !held.enters.IsZero() && !now.Before(held.enters):
		return projectTimelineResponse{}, fallbackEnters, false, nil
	}
	pool := h.server.deps.Store.Pool
	changed, fallback, err := projectTimelineChangedRuns(ctx, pool, read.touchedBy, held, read.seq, now)
	if err != nil || fallback != "" {
		return projectTimelineResponse{}, fallback, false, err
	}
	rules := held.rules.All()
	named := make([][]delivery.DeliveryRun, len(held.sources))
	found := 0
	for i, rows := range held.sources {
		for _, run := range rows.applies.Runs {
			if _, changes := changed[projectTimelineRunKey{run.Repo, run.RunID}]; !changes {
				continue
			}
			if !run.Created().Before(held.to) {
				return projectTimelineResponse{}, fallbackRunUnheld, false, nil
			}
			named[i] = append(named[i], run)
			found++
		}
	}
	if found < len(changed) {
		return projectTimelineResponse{}, fallbackRunUnheld, false, nil
	}
	if _, err := h.server.loadProject(ctx, pool, spec.project); err != nil {
		return projectTimelineResponse{}, "", false, err
	}

	for i, runs := range named {
		if len(runs) == 0 {
			continue
		}
		rule, rows := rules[i], &held.sources[i]
		reread, err := delivery.ReadRunJobs(ctx, pool, rule, runs)
		if err != nil {
			return projectTimelineResponse{}, "", false, err
		}
		if len(reread.Missing) > 0 {
			return projectTimelineResponse{}, fallbackRunGone, false, nil
		}
		startedRuns := make(map[int64]bool, len(runs))
		for _, run := range rows.deploys.Started.Runs {
			startedRuns[run.RunID] = true
		}
		for _, run := range runs {
			putRunJobs(rows.applies.Jobs, run.RunID, reread.Apply[run.RunID])
			if startedRuns[run.RunID] {
				putRunJobs(rows.deploys.Started.Jobs, run.RunID, reread.Production[run.RunID])
			}
		}
		deploys, stands, err := rows.deploys.Rejudged(ctx, pool, rule, held.from, rows.deploys.Started)
		if err != nil {
			return projectTimelineResponse{}, "", false, err
		}
		if !stands {
			return projectTimelineResponse{}, fallbackEarlier, false, nil
		}
		rows.deploys = deploys
		if len(rows.waiting) == 0 {
			continue
		}
		waiting, err := delivery.ListPullRequestsWaitingAt(ctx, pool, rule.DeployRepo, rule.Production(), held.from)
		if err != nil {
			return projectTimelineResponse{}, "", false, err
		}
		if !sameWaitingLine(rows.waiting, waiting) {
			return projectTimelineResponse{}, fallbackEarlier, false, nil
		}
		rows.waiting = waiting
	}

	pop := held.pop
	h.server.foldSourceRows(ctx, held.rules, &pop, held.sources, deliveryRowReads{waiting: true, deploys: true})
	if !held.attribution.Covers(projectTimelineDeploys(pop, held.from, held.to)) {
		return projectTimelineResponse{}, fallbackShipped, false, nil
	}
	kept := projectTimelineKept(pop, held.attribution, spec.project, held.from, held.to)
	kept.enters = held.enters
	narrowed := kept.narrowedTo(held.rules, from)
	body := projectTimelineCompute(held.rules, narrowed, from, to, spec.projectTimelineLimit(), 0)

	read.rules, read.pop = held.rules, kept
	read.issues, read.ancestors, read.sessions, read.components = held.issues, held.ancestors, held.sessions, held.components
	read.expiry = nextExpiry(narrowed, spec.days(), now)
	read.from = from
	read.prs, read.runs = len(kept.prs), len(kept.applyRuns)+len(kept.windowRuns)
	read.unfetchable = kept.unfetchable
	next := *held
	next.seq = read.seq
	read.hold = &next
	return body, "", true, nil
}

// projectTimelineChangedRuns is the runs the changes in (held.seq, through] name, each change
// judged by whether it marks the view at now: touchedBy is the view's own deliveryView.touchedBy,
// the function the hub marks its views with in markChangesLocked, bound to the view
// (deliveryViewRead.touchedBy), so F3 asks that function and keeps no copy of its cases. A change
// that marks the view not is passed over, and every change that marks it must be a change of a
// deploy run's jobs. It answers the keys of those runs, or the fallback case where a change that
// marks the view is of another kind or names its run by no id (F3), or where the changes are more
// than the patched read takes (F5): that count is of every change of the range, marking or not,
// since the read of the log stops one past the most it takes. patchProjectTimeline then holds the
// runs to those the hold's sources list (F4). A change past through is another read's. Each
// change names its run by the repository and the run id (a run_job change's Repo and Ref,
// migration 0100).
//
// F3 passes over what touchedBy leaves (the architect's decision on F3, dispatch://INFRA-2918):
// touchedBy already decides whether the view is read again at all, so a change it leaves out
// leaves the view stale until something else marks it, whatever read follows, and F3 asks no more
// of it than the hub asks. What changes is that a full read made for another reason no longer
// picks such a change up by chance; the table test of every change kind
// (TestTheProjectTimelineViewIsMarkedByEveryChangeKindItsReadReads) holds touchedBy to the kinds
// the read reads. The gain is the refresher's: it logs eval_days changes of the days each burst of
// flips moves, which land in the range before the next burst's read and mark no project-timeline
// view, and under a strict F3 they sent nearly every read to the full read. A mark that did not
// come from the change log is F9's (fallbackOutside), so the held attribution stays protected.
func projectTimelineChangedRuns(ctx context.Context, pool *store.Pool, touchedBy func(delivery.Change, time.Time) bool, held *projectTimelineHold, through int64, now time.Time) (map[projectTimelineRunKey]struct{}, string, error) {
	changes, err := delivery.ChangesSince(ctx, pool, held.seq, projectTimelinePatchChanges+1)
	if err != nil {
		return nil, "", err
	}
	changed := map[projectTimelineRunKey]struct{}{}
	inRange := 0
	for _, change := range changes {
		if change.Seq > through {
			break
		}
		inRange++
		if !touchedBy(change, now) {
			continue
		}
		if change.Kind != delivery.ChangeKindRunJob || change.RunKind != string(delivery.DeliveryRunKindDeploy) {
			return nil, fallbackChange, nil
		}
		runID, err := strconv.ParseInt(change.Ref, 10, 64)
		if err != nil {
			return nil, fallbackChange, nil
		}
		changed[projectTimelineRunKey{change.Repo, runID}] = struct{}{}
	}
	if inRange > projectTimelinePatchChanges || len(changed) > projectTimelinePatchRuns {
		return nil, fallbackRuns, nil
	}
	return changed, "", nil
}

// putRunJobs sets a run's jobs in jobs as a read of its window holds them: none is no entry.
func putRunJobs(jobs map[int64][]delivery.DeliveryRunJob, runID int64, run []delivery.DeliveryRunJob) {
	if len(run) == 0 {
		delete(jobs, runID)
		return
	}
	jobs[runID] = run
}

// sameWaitingLine is whether a waiting line read again names the pull requests the held one does,
// in the same order: the one thing a job flip can move in it is the run that ships each, which
// the new line carries, so a line whose members moved was moved by more than the jobs.
func sameWaitingLine(held, read []delivery.WaitingPullRequest) bool {
	if len(held) != len(read) {
		return false
	}
	for i := range held {
		if held[i].Repo != read[i].Repo || held[i].Number != read[i].Number {
			return false
		}
	}
	return true
}

// The sizes heldBytes counts a row at: the value's own size, the bytes its strings and the values
// its pointers name hold, and, for a map entry, mapEntryBytes of the map's own overhead.
const (
	mapEntryBytes = 48
	stringHeader  = 16
	timeBytes     = int64(unsafe.Sizeof(time.Time{}))
)

func stringPointerBytes(s *string) int64 {
	if s == nil {
		return 0
	}
	return stringHeader + int64(len(*s))
}

func timePointerBytes(t *time.Time) int64 {
	if t == nil {
		return 0
	}
	return timeBytes
}

func runBytes(run *delivery.DeliveryRun) int64 {
	n := int64(unsafe.Sizeof(*run)) + int64(len(run.Repo)+len(run.Kind)+len(run.HeadSHA)+len(run.URL))
	n += timePointerBytes(run.CreatedAt) + timePointerBytes(run.CompletedAt) + stringPointerBytes(run.HeadBranch) + stringPointerBytes(run.Event)
	if run.RunAttempt != nil {
		n += 8
	}
	if run.PRNumber != nil {
		n += 8
	}
	if run.Conclusion != nil {
		n += stringHeader + int64(len(*run.Conclusion))
	}
	return n
}

func runsBytes(runs []delivery.DeliveryRun) int64 {
	var n int64
	for i := range runs {
		n += runBytes(&runs[i])
	}
	return n
}

func jobsBytes(byRun map[int64][]delivery.DeliveryRunJob) int64 {
	var n int64
	for _, jobs := range byRun {
		n += mapEntryBytes + 8 + stringHeader + 8
		for i := range jobs {
			job := &jobs[i]
			n += int64(unsafe.Sizeof(*job)) + int64(len(job.Repo)+len(job.Name))
			n += timePointerBytes(job.StartedAt) + timePointerBytes(job.CompletedAt) + stringPointerBytes(job.ApplyStep)
			if job.Conclusion != nil {
				n += stringHeader + int64(len(*job.Conclusion))
			}
			if job.ApplyStepConclusion != nil {
				n += stringHeader + int64(len(*job.ApplyStepConclusion))
			}
		}
	}
	return n
}

func pullRequestsBytes(prs []delivery.DeliveryPullRequest) int64 {
	var n int64
	for i := range prs {
		pr := &prs[i]
		n += int64(unsafe.Sizeof(*pr)) + int64(len(pr.Repo)+len(pr.Title)+len(pr.URL)+len(pr.Author))
		n += timePointerBytes(pr.CreatedAt) + timePointerBytes(pr.MergedAt) + timePointerBytes(pr.FirstCommitAt) + timePointerBytes(pr.UnfetchableAt)
		n += stringPointerBytes(pr.MergeCommitSHA) + stringPointerBytes(pr.IssueKey) + stringPointerBytes(pr.UnfetchableReason)
		if pr.Additions != nil {
			n += 8
		}
		if pr.Deletions != nil {
			n += 8
		}
		for _, session := range pr.Sessions {
			n += stringHeader + int64(len(session))
		}
		if inputs := pr.Attribution; inputs != nil {
			n += int64(unsafe.Sizeof(*inputs))
			for _, keys := range [][]string{inputs.TitleKeys, inputs.CitedIssues, inputs.BranchKeys, inputs.CommitKeys, inputs.BodyTrailerKeys, inputs.CommitTrailerKeys} {
				for _, key := range keys {
					n += stringHeader + int64(len(key))
				}
			}
		}
	}
	return n
}

func waitingBytes(waiting []delivery.WaitingPullRequest) int64 {
	var n int64
	for i := range waiting {
		n += int64(unsafe.Sizeof(waiting[i])) - int64(unsafe.Sizeof(waiting[i].DeliveryPullRequest)) + timePointerBytes(waiting[i].DeployedAt)
		if waiting[i].DeployRun != nil {
			n += 8
		}
		n += pullRequestsBytes([]delivery.DeliveryPullRequest{waiting[i].DeliveryPullRequest})
	}
	return n
}

func namesBytes(issues, ancestors map[string]struct{}, sessions map[string]string) int64 {
	var n int64
	for _, set := range []map[string]struct{}{issues, ancestors} {
		for key := range set {
			n += mapEntryBytes + stringHeader + int64(len(key))
		}
	}
	for session, title := range sessions {
		n += mapEntryBytes + 2*stringHeader + int64(len(session)+len(title))
	}
	return n
}

// heldBytes is about how many bytes the hold keeps in memory: each of its sources' runs, jobs,
// deploys, earlier rows and waiting line, the pull requests, labels and groups of its population,
// the attribution and the names. It counts what the rows hold at their sizes and their strings'
// lengths, which the measurement test (TestAProjectTimelineViewAtTenTimesTheRateHoldsLessThanTheCap)
// holds to the heap it is measured against.
func (hold *projectTimelineHold) heldBytes() int64 {
	var n int64
	for i := range hold.sources {
		rows := &hold.sources[i]
		n += runsBytes(rows.applies.Runs) + jobsBytes(rows.applies.Jobs)
		n += runsBytes(rows.deploys.Started.Runs) + jobsBytes(rows.deploys.Started.Jobs)
		n += int64(len(rows.deploys.Applies)) * int64(unsafe.Sizeof(delivery.Apply{}))
		earlier := rows.deploys.Earlier
		n += pullRequestsBytes(earlier.PullRequests) + runsBytes(earlier.ApplyRuns) + jobsBytes(earlier.ApplyJobs)
		n += waitingBytes(rows.waiting)
	}
	pop := &hold.pop
	n += pullRequestsBytes(pop.prs)
	for session, title := range pop.titles {
		n += mapEntryBytes + 2*stringHeader + int64(len(session)+len(title))
	}
	for key, issue := range pop.issues {
		n += mapEntryBytes + stringHeader + int64(len(key)) + int64(unsafe.Sizeof(issue)) + int64(len(issue.project)+len(issue.title)) + stringPointerBytes(issue.priorityFrom)
		for _, component := range issue.components {
			n += stringHeader + int64(len(component))
		}
	}
	for key, component := range pop.components {
		n += mapEntryBytes + stringHeader + int64(len(key)) + int64(unsafe.Sizeof(component)) + int64(len(component.Title)) + stringPointerBytes(component.Parent)
	}
	for i := range pop.groups {
		group := &pop.groups[i]
		n += int64(unsafe.Sizeof(*group)) + int64(len(group.ID)+len(group.Name))
		for _, session := range group.Sessions {
			n += stringHeader + int64(len(session))
		}
	}
	return n + hold.attribution.HeldBytes() + namesBytes(hold.issues, hold.ancestors, hold.sessions)
}
