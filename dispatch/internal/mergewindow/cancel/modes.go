package cancel

import (
	"context"
	"errors"
	"fmt"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/cybermonklabs/legion/dispatch/internal/githubapp"
	"github.com/cybermonklabs/legion/packages/envoy/mergegroupcancel"
)

var namedRun = regexp.MustCompile(`^CI replacement: run ([0-9]+),`)

const (
	runsFromStore   = "store"
	runsFromListing = "listing"
)

func (p *pass) started(ctx context.Context) result {
	branch := strings.TrimPrefix(p.ev.HeadRef, "refs/heads/")
	start := p.clock.Now()
	bound := p.ev.ReceivedAt.Add(askingBound)
	if start.After(bound.Add(passGap)) {
		return result{disposition: dispositionDecide, outcome: OutcomeFailed, why: "the asking run's three-minute bound passed before this pass could read; CI's own act cancels the older groups, and a repeat of the delivery tries again"}
	}
	stored, err := readStoredRuns(ctx, p.w.DB, askingRows, p.ev.Repo, p.ev.Workflow, branch, p.ev.HeadSHA)
	if err != nil {
		return p.storeFailed(err, result{})
	}
	if len(stored) > 0 {
		if err := p.readToken(ctx); err != nil {
			return p.failed(err, result{})
		}
		read, err := p.readStored(ctx, storedIDs(stored))
		if err != nil {
			return p.failed(err, result{})
		}
		if asking, found := askingRun(read, branch, p.ev.HeadSHA); found {
			return p.startedFromStore(ctx, branch, asking)
		}
	}
	listAt := p.ev.ReceivedAt.Add(askingListAfter)
	firstListing := !start.Before(listAt) && p.ev.NextDueAt.Before(listAt.Add(askingEvery))
	next := start.Add(askingEvery)
	last := next.After(bound)
	if !firstListing && !last {
		return result{disposition: dispositionWait, next: next, why: "the asking run is not recorded yet"}
	}
	if err := p.readToken(ctx); err != nil {
		return p.failed(err, result{})
	}
	runs, err := p.listRuns(ctx, "asking_lookup", runQuery{event: "merge_group", branch: branch, headSHA: p.ev.HeadSHA})
	if err != nil {
		return p.failed(err, result{})
	}
	asking, found := askingRun(runs, branch, p.ev.HeadSHA)
	if !found && !last {
		return result{disposition: dispositionWait, next: next, why: "the asking run is neither recorded nor listed yet"}
	}
	if !found {
		p.log.Warn("dispatch: merge group cancel: no merge_group run of the group's branch and head was listed by the three-minute bound; the event is handed to CI's own act",
			"branch", branch, "bound", bound)
		return result{disposition: dispositionDecide, outcome: OutcomeHandedOff, why: "the asking run was not listed by the three-minute bound; CI's own act cancels the older groups"}
	}
	r := result{asking: &runSeen{ID: asking.ID, CreatedAt: asking.CreatedAt}, runsFrom: runsFromListing}
	listed, err := p.activeRuns(ctx)
	if err != nil {
		return p.failed(err, r)
	}
	if !slices.ContainsFunc(listed, func(run mergegroupcancel.Run) bool { return run.ID == asking.ID }) {
		listed = append(listed, asking)
	}
	if listed, err = p.resolveNamed(ctx, listed); err != nil {
		return p.failed(err, r)
	}
	return p.act(ctx, mergegroupcancel.DecideStarted(mergegroupcancel.Asking{ID: asking.ID, HeadBranch: branch}, listed), r)
}

func (p *pass) startedFromStore(ctx context.Context, branch string, asking mergegroupcancel.Run) result {
	r := result{asking: &runSeen{ID: asking.ID, CreatedAt: asking.CreatedAt}, runsFrom: runsFromStore}
	listed := []mergegroupcancel.Run{asking}
	if segment, ok := groupSegment(branch); ok {
		stored, err := readStoredRuns(ctx, p.w.DB, groupRows, p.ev.Repo, p.ev.Workflow, segment)
		if err != nil {
			return p.storeFailed(err, r)
		}
		read, err := p.readStored(ctx, slices.DeleteFunc(storedIDs(stored), func(id int64) bool { return id == asking.ID }))
		if err != nil {
			return p.failed(err, r)
		}
		listed = append(listed, read...)
	}
	listed, err := p.resolveNamed(ctx, listed)
	if err != nil {
		return p.failed(err, r)
	}
	return p.act(ctx, mergegroupcancel.DecideStarted(mergegroupcancel.Asking{ID: asking.ID, HeadBranch: branch}, listed), r)
}

func (p *pass) readStored(ctx context.Context, ids []int64) ([]mergegroupcancel.Run, error) {
	var runs []mergegroupcancel.Run
	for _, id := range ids {
		item, found, err := p.readRun(ctx, "stored_run_read", id)
		if err != nil {
			return nil, fmt.Errorf("read recorded run %d: %w", id, err)
		}
		if found && p.ofWorkflow(item, "record") {
			runs = append(runs, item.run())
		}
	}
	return runs, nil
}

func (p *pass) ofWorkflow(item runItem, namedBy string) bool {
	if path.Base(item.Path) == p.ev.Workflow {
		return true
	}
	p.log.Warn("dispatch: merge group cancel: a run read by its ID is a run of another workflow; it is left out of the decision",
		"run_id", item.ID, "path", item.Path, "named_by", namedBy)
	return false
}

func askingRun(runs []mergegroupcancel.Run, branch, head string) (mergegroupcancel.Run, bool) {
	var asking mergegroupcancel.Run
	found := false
	for _, run := range runs {
		if run.HeadBranch != branch || run.HeadSha != head || (run.Event != "" && run.Event != "merge_group") {
			continue
		}
		if !found || run.CreatedAt.Before(asking.CreatedAt) || run.CreatedAt.Equal(asking.CreatedAt) && run.ID < asking.ID {
			asking, found = run, true
		}
	}
	return asking, found
}

func (p *pass) activeRuns(ctx context.Context) ([]mergegroupcancel.Run, error) {
	var runs []mergegroupcancel.Run
	seen := map[int64]bool{}
	for _, event := range []string{"merge_group", "workflow_dispatch"} {
		for _, status := range activeStatuses {
			listed, err := p.listRuns(ctx, "run_list", runQuery{event: event, status: status})
			if err != nil {
				return nil, err
			}
			for _, run := range listed {
				if seen[run.ID] || event == "workflow_dispatch" && !strings.HasPrefix(run.HeadBranch, queueBranch) {
					continue
				}
				seen[run.ID] = true
				runs = append(runs, run)
			}
		}
	}
	return runs, nil
}

func (p *pass) resolveNamed(ctx context.Context, runs []mergegroupcancel.Run) ([]mergegroupcancel.Run, error) {
	have := make(map[int64]bool, len(runs))
	for _, run := range runs {
		have[run.ID] = true
	}
	for _, run := range runs {
		if run.Event != "workflow_dispatch" {
			continue
		}
		named := namedRun.FindStringSubmatch(run.DisplayTitle)
		if named == nil {
			continue
		}
		id, err := strconv.ParseInt(named[1], 10, 64)
		if err != nil || have[id] {
			continue
		}
		have[id] = true
		resolved, found, err := p.readRun(ctx, "run_read", id)
		if err != nil {
			return nil, fmt.Errorf("read the run replacement %d names: %w", run.ID, err)
		}
		if found && p.ofWorkflow(resolved, "replacement") {
			runs = append(runs, resolved.run())
		}
	}
	return runs, nil
}

func (p *pass) removed(ctx context.Context) result {
	if p.ev.Reason == "merged" {
		return result{disposition: dispositionDecide, outcome: OutcomeKept, why: "the destroyed group merged, so its runs tested the tree that landed and no run is read or cancelled"}
	}
	branch := strings.TrimPrefix(p.ev.HeadRef, "refs/heads/")
	base := strings.TrimPrefix(p.ev.BaseRef, "refs/heads/")
	if base == "" {
		return result{disposition: dispositionDecide, outcome: OutcomeHandedOff, why: "the event names no base ref, so no snapshot can establish a ref change"}
	}
	r := result{first: p.ev.First, second: p.ev.Second}
	if r.first == nil {
		if err := p.readToken(ctx); err != nil {
			return p.failed(err, r)
		}
		read, err := p.readBranch(ctx, branch)
		if err != nil {
			return p.failed(err, r)
		}
		if read.Branch == p.ev.HeadSHA {
			r.last = &read
			if read.At.Add(refEvery).After(p.ev.ReceivedAt.Add(refBound)) {
				r.disposition, r.outcome, r.why = dispositionDecide, OutcomeKept, "the branch still named the destroyed head when the 60 s bound came, so the queue may still hold the group"
				return r
			}
			r.disposition, r.next, r.why = dispositionWait, read.At.Add(refEvery), "the branch still names the destroyed head"
			return r
		}
		if read.Base, err = p.readBase(ctx, base); err != nil {
			return p.failed(err, r)
		}
		r.first = &read
		r.disposition, r.next, r.why = dispositionWait, read.At.Add(snapshotGap), "the first snapshot no longer names the destroyed head; the second follows ten seconds after it"
		return r
	}
	if r.second == nil {
		if due := r.first.At.Add(snapshotGap); p.clock.Now().Before(due) {
			r.disposition, r.next, r.why = dispositionWait, due, "the second snapshot is not due yet"
			return r
		}
	}
	if err := p.readToken(ctx); err != nil {
		return p.failed(err, r)
	}
	if r.second == nil {
		read, err := p.readRefs(ctx, branch, base)
		if err != nil {
			return p.failed(err, r)
		}
		r.second = &read
	}
	stored, err := readStoredRuns(ctx, p.w.DB, headRows, p.ev.Repo, p.ev.Workflow, branch, p.ev.HeadSHA)
	if err != nil {
		return p.storeFailed(err, r)
	}
	runs, err := p.removedRuns(ctx, branch, stored, &r)
	if err != nil {
		return p.failed(err, r)
	}
	if runs, err = p.resolveNamed(ctx, runs); err != nil {
		return p.failed(err, r)
	}
	reads := [2]mergegroupcancel.Read{
		{BranchTip: r.first.Branch, BaseTip: r.first.Base},
		{BranchTip: r.second.Branch, BaseTip: r.second.Base},
	}
	var merged []string
	if r.first.Base != "" && r.second.Base != "" {
		for _, head := range unfinishedHeads(runs, branch) {
			contained, err := p.merged(ctx, head, r.second.Base)
			if err != nil {
				return p.failed(err, r)
			}
			if contained {
				merged = append(merged, head)
			}
		}
	}
	decision := mergegroupcancel.DecideRemoval(mergegroupcancel.Removed{Ref: branch, HeadSha: p.ev.HeadSHA, Reason: p.ev.Reason}, runs, reads, merged)
	if decision.Unknown {
		// readBase reads a failed base read as no base, as it reads a 404, so the event is decided
		// failed: a repeat of the delivery, at its own issuance too, reads the snapshots again.
		p.logDecision(decision)
		p.log.Warn("dispatch: merge group cancel: a snapshot read no base, so no ref change is established and no run is cancelled; the event is left to CI's own act, and a repeat of the delivery tries again")
		r.disposition, r.outcome, r.why = dispositionDecide, OutcomeFailed, "a snapshot read no base, so the decision is unknown and no run is cancelled"
		return r
	}
	return p.act(ctx, decision, r)
}

func (p *pass) removedRuns(ctx context.Context, branch string, stored []storedRun, r *result) ([]mergegroupcancel.Run, error) {
	if len(stored) > 0 {
		r.runsFrom = runsFromStore
		return p.readStored(ctx, unfinished(stored))
	}
	r.runsFrom = runsFromListing
	var runs []mergegroupcancel.Run
	for _, event := range []string{"merge_group", "workflow_dispatch"} {
		listed, err := p.listRuns(ctx, "run_list", runQuery{event: event, branch: branch, headSHA: p.ev.HeadSHA})
		if err != nil {
			return nil, err
		}
		for _, run := range listed {
			if !slices.ContainsFunc(runs, func(have mergegroupcancel.Run) bool { return have.ID == run.ID }) {
				runs = append(runs, run)
			}
		}
	}
	return runs, nil
}

func unfinishedHeads(runs []mergegroupcancel.Run, branch string) []string {
	var heads []string
	for _, run := range runs {
		if run.HeadBranch == branch && run.Status != "completed" && run.HeadSha != "" && !slices.Contains(heads, run.HeadSha) {
			heads = append(heads, run.HeadSha)
		}
	}
	return heads
}

func (p *pass) act(ctx context.Context, decision mergegroupcancel.Decision, r result) result {
	p.logDecision(decision)
	if len(decision.Cancels) == 0 {
		r.disposition, r.outcome, r.why = dispositionDecide, OutcomeKept, "the decision cancels no run"
		return r
	}
	ids := make([]int64, len(decision.Cancels))
	for i, verdict := range decision.Cancels {
		ids[i] = verdict.Run.ID
	}
	calls, err := ReadCalls(ctx, p.w.DB, p.ev.Repo, ids)
	if err != nil {
		return p.storeFailed(err, r)
	}
	read := make(map[int64]Call, len(calls))
	for _, call := range calls {
		read[call.RunID] = call
	}
	var todo []int64
	for _, id := range ids {
		ask, err := p.reconcile(ctx, id, read[id], &r)
		if err != nil {
			return p.failed(err, r)
		}
		if ask {
			todo = append(todo, id)
		}
	}
	if len(todo) == 0 {
		r.disposition, r.outcome, r.why = dispositionDecide, OutcomeCancelled, "every run the decision cancels has its force-cancel accepted or has completed"
		return r
	}
	if err := p.writeToken(ctx); err != nil {
		var grant *githubapp.ActionsGrantError
		if errors.As(err, &grant) {
			p.log.Warn("dispatch: merge group cancel: the cancel App's installation lacks actions: write, so no run is force-cancelled; the event is handed to CI's own act",
				"installation", grant.InstallationID, "runs", todo)
			r.disposition, r.outcome, r.why = dispositionDecide, OutcomeHandedOff, "the cancel App's installation lacks actions: write"
			return r
		}
		return p.failed(err, r)
	}
	failed := false
runs:
	for _, id := range todo {
		for observed, tries := read[id], 1; ; tries++ {
			now := p.clock.Now()
			if !now.Before(p.deadline) {
				return p.failed(errDeadline, r)
			}
			call, attempting, err := RecordAttempt(ctx, p.w.DB, p.ev.ID, p.token, id, observed, now)
			if errors.Is(err, ErrNotOwner) {
				r.disposition = dispositionLost
				return r
			}
			if err != nil {
				p.log.Error("dispatch: merge group cancel: record the attempt of a force-cancel; its row may stand attempting until a pass taking the event over marks it unknown",
					"run_id", id, "error", err)
				return p.lapse(r, fmt.Sprintf("the record of the attempt to force-cancel run %d failed and may have committed", id))
			}
			if attempting {
				break
			}
			if call.State == CallAttempting {
				p.log.Info("dispatch: merge group cancel: another delivery's pass is force-cancelling the run; this event looks again",
					"run_id", id, "by_delivery_guid", call.GUID)
				r.disposition, r.next, r.why = dispositionWait, now.Add(storeRetry), fmt.Sprintf("another delivery's pass is force-cancelling run %d", id)
				return r
			}
			if tries == attemptTries {
				p.log.Info("dispatch: merge group cancel: the run's force-cancel record changed again before this pass could record its attempt; this event looks again",
					"run_id", id, "state", call.State, "attempt_owner", call.Owner, "attempted_at", call.AttemptedAt)
				r.disposition, r.next, r.why = dispositionWait, now.Add(storeRetry), fmt.Sprintf("run %d's force-cancel record kept changing as this pass recorded its attempt", id)
				return r
			}
			ask, err := p.reconcile(ctx, id, call, &r)
			if err != nil {
				return p.failed(err, r)
			}
			if !ask {
				continue runs
			}
			observed = call
		}
		status, err := p.forceCancel(ctx, id)
		if errors.Is(err, errStopped) || errors.Is(err, errShutdown) {
			if !p.recordAnswer(ctx, id, 0) {
				return p.lapse(r, fmt.Sprintf("the force-cancel of run %d got no answer, and its row could not be recorded unknown", id))
			}
			return p.failed(err, r)
		}
		recorded := p.recordAnswer(ctx, id, status)
		accepted := err == nil && acceptedStatus(status)
		p.log.Info("dispatch: merge group cancel force-cancel", "run_id", id, "status", known(status, status != 0), "accepted", accepted, "error", errText(err))
		r.answers = append(r.answers, fmt.Sprintf("%d=%v", id, known(status, status != 0)))
		if !recorded {
			return p.lapse(r, fmt.Sprintf("the answer to the force-cancel of run %d could not be recorded", id))
		}
		if _, limited := githubapp.AsRateLimit(err); limited {
			return p.failed(err, r)
		}
		failed = failed || !accepted
	}
	if failed {
		r.disposition, r.outcome, r.why = dispositionDecide, OutcomeFailed, "a force-cancel had an answer other than 202 or 409, or none; a repeated delivery tries it again"
		return r
	}
	r.disposition, r.outcome, r.why = dispositionDecide, OutcomeCancelled, "every force-cancel the decision gives was accepted"
	return r
}

func (p *pass) reconcile(ctx context.Context, id int64, call Call, r *result) (bool, error) {
	switch {
	case call.Accepted():
		p.log.Info("dispatch: merge group cancel: the run's force-cancel is recorded as accepted already; no call is made",
			"run_id", id, "status", call.Status, "by_delivery_guid", call.GUID)
		r.answers = append(r.answers, fmt.Sprintf("%d=%d recorded", id, call.Status))
		return false, nil
	case call.State == CallUnknown:
		run, found, err := p.readRun(ctx, "run_read", id)
		if err != nil {
			return false, err
		}
		if !found || run.Status == "completed" {
			p.log.Info("dispatch: merge group cancel: the earlier force-cancel's result is unknown and the run has completed; no call is made",
				"run_id", id, "run_found", found, "run_status", run.Status, "attempted_at", call.AttemptedAt)
			r.answers = append(r.answers, fmt.Sprintf("%d=unknown, completed", id))
			return false, nil
		}
		p.log.Info("dispatch: merge group cancel: the earlier force-cancel's result is unknown and the run is unfinished; it is force-cancelled again",
			"run_id", id, "run_status", run.Status, "attempted_at", call.AttemptedAt)
	}
	return true, nil
}

func (p *pass) forceCancel(ctx context.Context, id int64) (int, error) {
	attemptCtx, cancel, err := p.request(ctx, "force_cancel")
	if err != nil {
		return 0, err
	}
	defer cancel()
	status, err := p.w.GitHub.ForceCancel(attemptCtx, p.owner, p.name, id)
	if err != nil && status == 0 {
		if ended := p.ended(); ended != nil {
			return 0, ended
		}
	}
	return status, err
}

func (p *pass) recordAnswer(ctx context.Context, id int64, status int) bool {
	recording, cancel := context.WithTimeout(context.WithoutCancel(ctx), recordTimeout)
	defer cancel()
	written, err := RecordAnswer(recording, p.w.DB, p.ev.Repo, id, p.token, status, p.clock.Now())
	switch {
	case err != nil:
		p.log.Error("dispatch: merge group cancel: record the answer to a force-cancel; its row stays attempting until a pass taking the event over marks it unknown",
			"run_id", id, "status", status, "error", err)
		return false
	case !written:
		p.log.Warn("dispatch: merge group cancel: another pass attempted the run since; its row stands", "run_id", id, "status", status)
	}
	return true
}

func (p *pass) readToken(ctx context.Context) error {
	return p.takeToken(ctx, "actions: read, contents: read", p.w.GitHub.ReadToken)
}

func (p *pass) writeToken(ctx context.Context) error {
	return p.takeToken(ctx, "actions: write", p.w.GitHub.WriteToken)
}

func (p *pass) takeToken(ctx context.Context, permissions string, take func(context.Context, string, string) (time.Time, error)) error {
	attemptCtx, cancel, err := p.request(ctx, "token")
	if err != nil {
		return err
	}
	expires, err := take(attemptCtx, p.owner, p.name)
	cancel()
	if err != nil {
		if ended := p.ended(); ended != nil {
			return ended
		}
		return fmt.Errorf("take the %s token of %s: %w", permissions, p.ev.Repo, err)
	}
	p.w.logScope(p.log, p.ev.Repo, permissions, expires)
	return nil
}

// failed ends a pass that an error stopped before it decided the event or before it made every
// force-cancel its decision gives. A rate limit that ends before the event's deadline leaves the
// event waiting. Any other error, the process stopping and the claim lost aside, decides the
// event failed and not handed off, so a repeat of its delivery, at its own issuance too, reopens
// it and tries again (RecordEvent).
func (p *pass) failed(err error, r result) result {
	limited, isLimit := githubapp.AsRateLimit(err)
	switch {
	case p.stopping():
		return p.shutdown(err, r)
	case errors.Is(err, errStopped):
		r.disposition = dispositionLost
	case isLimit:
		until := p.clock.Now().Add(limited.Wait)
		if until.After(p.deadline) {
			p.log.Warn("dispatch: merge group cancel: a GitHub rate limit holds the cancel's requests past the event's deadline; the event is left to CI's own act, and a repeat of the delivery tries again",
				"scope", limited.Scope, "wait", limited.Wait, "deadline", p.deadline, "error", err)
			r.disposition, r.outcome, r.why = dispositionDecide, OutcomeFailed, "a GitHub rate limit holds the cancel's requests past the event's deadline"
			return r
		}
		r.disposition, r.next, r.why = dispositionWait, until, "a GitHub rate limit holds the cancel's requests"
	default:
		p.log.Warn("dispatch: merge group cancel: the event could not be decided on complete reads, or its force-cancels could not all be made; the event is left to CI's own act, and a repeat of the delivery tries again", "error", err)
		r.disposition, r.outcome, r.why = dispositionDecide, OutcomeFailed, err.Error()
	}
	return r
}

func (p *pass) storeFailed(err error, r result) result {
	if p.stopping() {
		return p.shutdown(err, r)
	}
	p.log.Error("dispatch: merge group cancel: a store statement failed; the event is looked at again", "error", err)
	r.disposition, r.next, r.why = dispositionWait, p.clock.Now().Add(storeRetry), "a store statement failed"
	return r
}

func (p *pass) shutdown(err error, r result) result {
	p.log.Info("dispatch: merge group cancel: the process is stopping; the event is released, due at once, for another process to resume", "error", err)
	r.disposition, r.next, r.why = dispositionRelease, p.clock.Now(), "the process is stopping; another process resumes the event"
	return r
}

func (p *pass) lapse(r result, why string) result {
	r.disposition, r.why = dispositionLapse, why
	return r
}

func (p *pass) logDecision(decision mergegroupcancel.Decision) {
	for _, judged := range []struct {
		verdict  string
		verdicts []mergegroupcancel.Verdict
	}{{"cancel", decision.Cancels}, {"keep", decision.Kept}} {
		verdict := judged.verdict
		for _, v := range judged.verdicts {
			event := v.Run.Event
			if event == "" {
				event = "merge_group"
			}
			p.log.Info("dispatch: merge group cancel decision", "run_id", v.Run.ID, "run_event", event,
				"run_head_branch", v.Run.HeadBranch, "run_head_sha", v.Run.HeadSha, "run_status", v.Run.Status,
				"run_created_at", v.Run.CreatedAt, "verdict", verdict, "why", v.Reason, "unknown", decision.Unknown)
		}
	}
}

func errText(err error) string {
	if err == nil {
		return ""
	}
	return err.Error()
}
