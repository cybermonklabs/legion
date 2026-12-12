package workflow

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// closeProjection overrides only store reads. It never runs Apply, a mutating handler or a
// simulated transaction. Each fact it projects decides through the read-only decision its own
// handler takes (closeProjectorOf), and the projection applies that decision to its maps, which
// the store reads it overrides return. The ordinary close-input reader, link holds, run-merge
// selection and child precedence therefore judge projected facts by the same rules as committed
// ones. Its engine logs nothing (newCloseProjection): a read-only selection commits, and the commit
// hooks a shared reader registers there would otherwise log decisions no fact applied.
type closeProjection struct {
	record.Store
	engine   Engine
	issues   map[string]record.Issue
	prs      map[PullRequestKey]*record.PullRequest
	links    map[PullRequestKey]*record.PullRequestLink
	reads    map[string]*record.CheckRead
	checks   map[string][]record.ProductionCheck
	defects  map[string][]record.Defect
	closed   map[string]preparedClose
	affected map[string]closeScope
	observed map[string]intake.IssueStatus
	actions  []closeAction
	boot     bool
}

// A close's observation is consumed before its leave judges the ancestors. The projection
// suspends that ladder while the outer Reader obtains the source, then resumes it nearest first.
// inPlace marks a close on checks or a merge, which a lingering tree writes with no leave
// (closeLeaves).
type closeAction struct {
	key     string
	leave   bool
	inPlace bool
}

func newCloseProjection(e *Engine) *closeProjection {
	p := &closeProjection{Store: e.store, issues: map[string]record.Issue{},
		prs: map[PullRequestKey]*record.PullRequest{}, links: map[PullRequestKey]*record.PullRequestLink{},
		reads: map[string]*record.CheckRead{}, checks: map[string][]record.ProductionCheck{},
		defects: map[string][]record.Defect{}, closed: map[string]preparedClose{},
		affected: map[string]closeScope{}, observed: map[string]intake.IssueStatus{}}
	p.engine = Engine{store: p, cfg: e.cfg, log: slog.New(slog.DiscardHandler)}
	return p
}

func projectionPR(repo string, number int) PullRequestKey {
	return PullRequestKey{Repo: strings.ToLower(repo), Number: number}
}

func (p *closeProjection) Issue(ctx context.Context, tx pgx.Tx, key string) (*record.Issue, error) {
	if issue, ok := p.issues[key]; ok {
		return &issue, nil
	}
	return p.Store.Issue(ctx, tx, key)
}

func (p *closeProjection) TreeIssues(ctx context.Context, tx pgx.Tx, tree string) ([]record.Issue, error) {
	members, err := p.Store.TreeIssues(ctx, tx, tree)
	for i := range members {
		if issue, ok := p.issues[members[i].Key]; ok {
			members[i] = issue
		}
	}
	return members, err
}

func (p *closeProjection) PullRequestRowByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	if pr, ok := p.prs[projectionPR(repo, number)]; ok {
		if pr == nil {
			return nil, nil
		}
		projected := *pr
		return &projected, nil
	}
	return p.Store.PullRequestRowByNumber(ctx, tx, repo, number)
}

func (p *closeProjection) PullRequestByNumber(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequest, error) {
	pr, err := p.PullRequestRowByNumber(ctx, tx, repo, number)
	if err != nil || pr == nil {
		return pr, err
	}
	link, err := p.engine.linkOf(ctx, tx, pr.Repo, pr.Number)
	if err != nil {
		return nil, err
	}
	pr.Linked = link != nil && link.Issue == pr.Issue && !link.Refused.OutOfSet()
	return pr, nil
}

func (p *closeProjection) PullRequestLinkOf(ctx context.Context, tx pgx.Tx, repo string, number int) (*record.PullRequestLink, error) {
	if link, ok := p.links[projectionPR(repo, number)]; ok {
		if link == nil {
			return nil, nil
		}
		projected := *link
		return &projected, nil
	}
	return p.Store.PullRequestLinkOf(ctx, tx, repo, number)
}

func (p *closeProjection) PullRequestLinksOf(ctx context.Context, tx pgx.Tx, issue string) ([]record.PullRequestLink, error) {
	links, err := p.Store.PullRequestLinksOf(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	links = slices.DeleteFunc(links, func(link record.PullRequestLink) bool {
		_, changed := p.links[projectionPR(link.Repo, link.Number)]
		return changed
	})
	for _, link := range p.links {
		if link != nil && link.Issue == issue {
			links = append(links, *link)
		}
	}
	slices.SortFunc(links, func(a, b record.PullRequestLink) int { return pullRequestOrder(a.Repo, a.Number, b.Repo, b.Number) })
	return links, nil
}

func (p *closeProjection) PullRequestSetsOf(ctx context.Context, tx pgx.Tx, keys []string) (map[string][]record.PullRequest, error) {
	sets, err := p.Store.PullRequestSetsOf(ctx, tx, keys)
	if err != nil {
		return nil, err
	}
	if sets == nil {
		sets = map[string][]record.PullRequest{}
	}
	for _, key := range keys {
		issue, err := p.Issue(ctx, tx, key)
		if err != nil || issue == nil {
			return nil, err
		}
		plan, err := p.Store.Plan(ctx, tx, key, issue.Generation)
		if err != nil {
			return nil, err
		}
		links, err := p.PullRequestLinksOf(ctx, tx, key)
		if err != nil {
			return nil, err
		}
		// linked says whether a link of the issue's set names the pull request at repo and number.
		linked := func(repo string, number int) bool {
			return slices.ContainsFunc(links, func(link record.PullRequestLink) bool {
				return link.Number == number && p.engine.sameRepository(link.Repo, repo) && !link.Refused.OutOfSet()
			})
		}
		rows := sets[key]
		for at := range rows {
			if changed, ok := p.prs[projectionPR(rows[at].Repo, rows[at].Number)]; ok && changed != nil {
				rows[at] = *changed
			}
			rows[at].Linked = linked(rows[at].Repo, rows[at].Number)
			if plan != nil {
				rows[at].Task, _ = plan.TaskOfBranch(*issue, rows[at].Repo, rows[at].Branch)
			}
		}
		rows = slices.DeleteFunc(rows, func(pr record.PullRequest) bool {
			changed, ok := p.prs[projectionPR(pr.Repo, pr.Number)]
			return ok && changed == nil || !plan.HoldsBranch(*issue, pr.Repo, pr.Branch) && !pr.Linked
		})
		for _, pr := range p.prs {
			if pr == nil || pr.Issue != key || slices.ContainsFunc(rows, func(row record.PullRequest) bool { return p.engine.samePullRequest(row, *pr) }) {
				continue
			}
			inSet := linked(pr.Repo, pr.Number)
			if plan.HoldsBranch(*issue, pr.Repo, pr.Branch) || inSet {
				row := *pr
				row.Linked = inSet
				if plan != nil {
					row.Task, _ = plan.TaskOfBranch(*issue, row.Repo, row.Branch)
				}
				rows = append(rows, row)
			}
		}
		slices.SortFunc(rows, func(a, b record.PullRequest) int { return pullRequestOrder(a.Repo, a.Number, b.Repo, b.Number) })
		sets[key] = rows
	}
	return sets, nil
}

// pullRequestOrder orders pull requests, and the links that name them, by repository whatever its
// case, then by number.
func pullRequestOrder(aRepo string, aNumber int, bRepo string, bNumber int) int {
	return cmp.Or(strings.Compare(strings.ToLower(aRepo), strings.ToLower(bRepo)), cmp.Compare(aNumber, bNumber))
}

func (p *closeProjection) MergePullRequestRow(ctx context.Context, tx pgx.Tx, issue string) (*record.PullRequest, error) {
	pr, err := p.Store.MergePullRequestRow(ctx, tx, issue)
	if err != nil || pr == nil {
		return pr, err
	}
	if changed, ok := p.prs[projectionPR(pr.Repo, pr.Number)]; ok {
		return changed, nil
	}
	return pr, nil
}

func (p *closeProjection) NewestCheckRead(ctx context.Context, tx pgx.Tx, issue string) (*record.CheckRead, error) {
	if read, ok := p.reads[issue]; ok {
		return read, nil
	}
	return p.Store.NewestCheckRead(ctx, tx, issue)
}

func (p *closeProjection) ProductionChecksOf(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]record.ProductionCheck, error) {
	if checks, ok := p.checks[issue]; ok {
		return slices.DeleteFunc(slices.Clone(checks), func(check record.ProductionCheck) bool { return check.Generation != generation }), nil
	}
	return p.Store.ProductionChecksOf(ctx, tx, issue, generation)
}

func (p *closeProjection) OpenDefects(ctx context.Context, tx pgx.Tx, issue string) ([]record.Defect, error) {
	if defects, ok := p.defects[issue]; ok {
		return defects, nil
	}
	return p.Store.OpenDefects(ctx, tx, issue)
}

// putPR projects the write of pr's row.
func (p *closeProjection) putPR(pr record.PullRequest) {
	p.prs[projectionPR(pr.Repo, pr.Number)] = &pr
}

// putMerge projects a write of key's merge snapshot onto its record.
func (p *closeProjection) putMerge(ctx context.Context, tx pgx.Tx, key string, merge record.Merge) error {
	issue, err := p.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	issue.Merge = merge
	p.issues[key] = *issue
	return nil
}

// projected is listed, an issue a store read listed, as the projection stands: the record
// projected for it, where one is, and otherwise the row the read listed.
func (p *closeProjection) projected(listed record.Issue) record.Issue {
	if issue, ok := p.issues[listed.Key]; ok {
		return issue
	}
	return listed
}

func (p *closeProjection) affect(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	p.affected[issue.Key] = closeScopeOf(issue)
	members, err := p.TreeIssues(ctx, tx, issue.Tree)
	if err != nil {
		return err
	}
	for _, ancestor := range record.Above(issue, members) {
		p.affected[ancestor.Key] = closeScopeOf(ancestor)
	}
	return nil
}

// judge projects judgeClose: an issue in verifying whose close waits for nothing (verifyingClose)
// closes on its checks.
func (p *closeProjection) judge(ctx context.Context, tx pgx.Tx, key string) error {
	issue, err := p.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	// The real close also waits for this process's boot (judgeCloseNoting, awaitsBoot), but it
	// reads that under the fact lock when the fact applies, after this preparation, and the boot
	// only ever goes from waiting to applied. A fact prepared just before the boot's fact commits
	// and applied just after it would close a member nothing prepared, so selection ignores the
	// boot. In the boot's window that costs only the source read of a fact that then does not
	// close, and the boot's own sweep prepares the member again.
	view, judged, err := p.engine.verifyingClose(ctx, tx, *issue)
	if err != nil || !judged || !view.wait.Done() {
		return err
	}
	return p.depart(ctx, tx, *issue, record.DoneStatus, true)
}

// depart projects issue's move out of the workflow at status: a close on its checks or its merge
// (inPlace), which a lingering tree writes where the member stands, or a departure Dispatch shows.
// A done prepares the member's close source. A root's leave begins its tree's linger where its
// handler begins one (leaveBeginsLinger, lingerAt).
func (p *closeProjection) depart(ctx context.Context, tx pgx.Tx, issue record.Issue, status string, inPlace bool) error {
	if err := p.affect(ctx, tx, issue); err != nil {
		return err
	}
	if status == record.DoneStatus {
		if _, already := p.closed[issue.Key]; !already {
			links, err := p.PullRequestLinksOf(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			p.closed[issue.Key] = preparedClose{before: issue, links: links, inPlace: inPlace}
		}
	}
	issue.Phase, issue.Status = phase.Done, status
	if claim.IsTreeRoot(issue.Key, issue.Tree) {
		begins, err := p.engine.leaveBeginsLinger(ctx, tx, issue)
		if err != nil {
			return err
		}
		if begins {
			until := p.engine.lingerAt()
			issue.LingerUntil = &until
		}
	}
	p.issues[issue.Key] = issue
	p.actions = append(p.actions, closeAction{key: issue.Key, leave: true, inPlace: inPlace})
	return nil
}

func (p *closeProjection) collect(ctx context.Context, tx pgx.Tx, preparation *closePreparation) error {
	maps.Copy(preparation.scopes, p.affected)
	keys := slices.Sorted(maps.Keys(p.closed))
	mirrors, err := p.closeMirrors(ctx, tx, keys)
	if err != nil {
		return err
	}
	byKey := make(map[string]record.DispatchIssueRow, len(mirrors))
	for _, mirror := range mirrors {
		byKey[mirror.Key] = mirror
	}
	for _, key := range keys {
		prepared := p.closed[key]
		closed := prepared.before
		closed.Phase, closed.Status = phase.Done, record.DoneStatus
		mirror := byKey[key]
		if !record.ClosedMemberReading(closed, mirror.Status, mirror.Seq) {
			continue
		}
		if _, selected := preparation.issues[key]; selected {
			continue
		}
		preparation.issues[key] = prepared
	}
	return nil
}

// sourceLinks projects the ownership effects of prepared's source where the source keeps the
// projected close of its member, as the one judge of a close's source judges it (judgeSource) on
// the projected issue and the projection's mirror (closeMirrors), and answers whether it collected
// them: a source that keeps no close collects nothing. A consumption-scope probe starts from the
// committed close (closeSourceScope); selection starts from its projected close.
func (p *closeProjection) sourceLinks(ctx context.Context, tx pgx.Tx, prepared preparedClose) (bool, error) {
	source := prepared.source
	if source == nil {
		return false, nil
	}
	issue, err := p.Issue(ctx, tx, prepared.before.Key)
	if err != nil || issue == nil {
		return false, err
	}
	reading := source.Reading
	if issue.Phase != phase.Done || !record.ClosedMemberReading(*issue, reading.Status, reading.Seq) {
		return false, nil
	}
	judged, err := p.engine.judgeSource(ctx, tx, *issue, *source, p.closeMirrors, proofFirst)
	if err != nil || judged.proof != sourceProven || !judged.keep.keeps() {
		return false, err
	}
	// Only a new close leaves and judges ancestors, including those under the observed parent.
	// An already-closed member only records its reading and queues ancestor reads.
	// takeLinks covers the taker only while it can still move, and each displaced holder of a
	// moved link, when its link diff changes ownership.
	if prepared.before.Phase != phase.Done {
		if err := p.affect(ctx, tx, *issue); err != nil {
			return false, err
		}
	}
	if _, selected := p.closed[issue.Key]; !selected && prepared.before.Phase != phase.Done {
		p.actions = append(p.actions, closeAction{key: issue.Key, leave: true, inPlace: prepared.inPlace})
	}
	if reading.LinksKnown {
		if err := p.takeLinks(ctx, tx, *issue, reading.Links); err != nil {
			return false, err
		}
	}
	current, err := p.Issue(ctx, tx, issue.Key)
	if err != nil || current == nil {
		return false, err
	}
	observed, err := p.engine.observedIssue(ctx, tx, *current, reading)
	if err != nil {
		return false, err
	}
	p.issues[issue.Key] = observed
	if prepared.before.Phase != phase.Done {
		return true, p.affect(ctx, tx, observed)
	}
	return true, nil
}

// project projects fact onto the projection's maps by its kind's projection (closeProjectorOf),
// after the request refusal the engine answers before any handler (requestRefusal).
func (p *closeProjection) project(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
	projector := closeProjectorOf(fact)
	if projector == nil {
		return nil
	}
	if refusal, err := p.engine.requestRefusal(ctx, tx, fact); err != nil || refusal != nil {
		return err
	}
	return projector(p, ctx, tx, fact)
}

// closeProjector projects one fact onto p's maps (project).
type closeProjector func(p *closeProjection, ctx context.Context, tx pgx.Tx, fact intake.Fact) error

// closeProjectorOf is the projection of fact's kind (project), nil for a kind that cannot reach a
// member's close: a check's wake or bound and a defect's report among them, which cannot clear the
// last hold. It is the one inventory of the facts a close's preparation reads for
// (prepareCloses).
func closeProjectorOf(fact intake.Fact) closeProjector {
	switch fact.(type) {
	case intake.CloseChecksRead:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.checkRead(ctx, tx, f.(intake.CloseChecksRead))
		}
	case intake.DefectWithdrawal:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.withdraw(ctx, tx, f.(intake.DefectWithdrawal))
		}
	case intake.CheckReport:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.checkReport(ctx, tx, f.(intake.CheckReport))
		}
	case intake.CheckLookEnded:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			fact := f.(intake.CheckLookEnded)
			check, err := p.engine.endedLookOf(ctx, tx, fact)
			if err != nil || check == nil {
				return err
			}
			p.engine.endedLook(check, p.engine.lookRetry())
			return p.endLook(ctx, tx, *check)
		}
	case intake.ClaimFailed:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.failed(ctx, tx, f.(intake.ClaimFailed))
		}
	case intake.HandoffComplete:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.handoff(ctx, tx, f.(intake.HandoffComplete))
		}
	case intake.DispatchIssue:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			fact := f.(intake.DispatchIssue)
			p.observed[fact.Key] = intake.IssueStatus{Key: fact.Key, Status: fact.Status, Seq: fact.Seq}
			return p.dispatch(ctx, tx, fact)
		}
	case intake.PullRequestOpened:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.opened(ctx, tx, f.(intake.PullRequestOpened))
		}
	case intake.PullRequestMerged:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.merged(ctx, tx, f.(intake.PullRequestMerged))
		}
	case intake.PullRequestClosed:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.closedPR(ctx, tx, f.(intake.PullRequestClosed))
		}
	case intake.PullRequestLinkReadDone:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.linkRead(ctx, tx, f.(intake.PullRequestLinkReadDone))
		}
	case intake.PullRequestBranchReadDone:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.branchRead(ctx, tx, f.(intake.PullRequestBranchReadDone))
		}
	case intake.ControllerTick:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.tick(ctx, tx, f.(intake.ControllerTick))
		}
	case intake.DaemonBooted:
		return func(p *closeProjection, ctx context.Context, tx pgx.Tx, f intake.Fact) error {
			return p.booted(ctx, tx, f.(intake.DaemonBooted))
		}
	}
	return nil
}

// checkReport projects a report of a production check's look (checkReported): only a pending one
// can end the check's last look, so only it is projected, through the report's own guards
// (reportedLook) and its end of the look (reportLook).
func (p *closeProjection) checkReport(ctx context.Context, tx pgx.Tx, fact intake.CheckReport) error {
	if fact.Verdict != "pending" {
		return nil
	}
	check, outcome, _, err := p.engine.reportedLook(ctx, tx, fact)
	if err != nil || check == nil {
		return err
	}
	p.engine.reportLook(check, outcome, fact.WakeAt)
	return p.endLook(ctx, tx, *check)
}

// branchRead projects the end of a read of an issue's task branches (pullRequestBranchRead): each
// pull request it found open is opened (branchReadOpened), and, past its gates (branchReadClose)
// and the open pull requests that hold the close (openOthers), the wait of the issue's merge is
// judged again (lastClosed).
func (p *closeProjection) branchRead(ctx context.Context, tx pgx.Tx, fact intake.PullRequestBranchReadDone) error {
	for _, read := range fact.Open {
		opened, err := p.engine.branchReadOpened(ctx, tx, read)
		if err != nil {
			return err
		}
		if err := p.opened(ctx, tx, opened); err != nil {
			return err
		}
	}
	issue, closed, why, err := p.engine.branchReadClose(ctx, tx, fact)
	if err != nil || issue == nil || why != "" {
		return err
	}
	_, held, err := p.engine.openOthers(ctx, tx, *issue, *closed)
	if err != nil || held {
		return err
	}
	return p.judgeMerge(ctx, tx, *issue, nil)
}

// tick projects a controller turn: the mirror takes each reading it observed, each closed
// member's reading with a source projects that source's effects (sourceLinks, as
// keepClosedReadings records it), and the turn's sweep judges each issue in verifying.
func (p *closeProjection) tick(ctx context.Context, tx pgx.Tx, fact intake.ControllerTick) error {
	for _, observed := range fact.Observed {
		p.observed[observed.Key] = observed
		if observed.Source == nil {
			continue
		}
		issue, err := p.Issue(ctx, tx, observed.Key)
		if err != nil {
			return err
		}
		if issue != nil {
			if _, err := p.sourceLinks(ctx, tx, preparedClose{before: *issue, source: observed.Source}); err != nil {
				return err
			}
		}
	}
	return p.sweep(ctx, tx)
}

// booted projects the boot's fact: the links of each running issue the boot takes
// (bootLinksTaken, takeBootLinks) and each linked pull request it read, then the boot's sweep.
func (p *closeProjection) booted(ctx context.Context, tx pgx.Tx, fact intake.DaemonBooted) error {
	p.boot = true
	if fact.Links != nil {
		for _, key := range slices.Sorted(maps.Keys(fact.Links.Issues)) {
			reading := fact.Links.Issues[key]
			issue, err := p.Issue(ctx, tx, key)
			if err != nil {
				return err
			}
			if !bootLinksTaken(issue, reading) {
				continue
			}
			if err := p.takeLinks(ctx, tx, *issue, reading.Links); err != nil {
				return err
			}
		}
		for _, read := range fact.Links.Reads {
			if err := p.linkRead(ctx, tx, read); err != nil {
				return err
			}
		}
	}
	return p.sweep(ctx, tx)
}

// sweep projects the sweep that judges each issue in verifying (judgeEachVerifying): the
// controller turn's over the project's live records (statusRepairTick), and the boot's
// (sweepMerged), which first takes each merge in hand of every record (sweptMerge) and completes
// each incomplete merge snapshot (snapshotToComplete) from the records it reads again.
func (p *closeProjection) sweep(ctx context.Context, tx pgx.Tx) error {
	var issues []record.Issue
	var err error
	if !p.boot {
		if issues, err = p.Store.LiveIssues(ctx, tx, p.engine.cfg.Project); err != nil {
			return err
		}
	} else {
		if issues, err = p.Store.Issues(ctx, tx); err != nil {
			return err
		}
		for _, listed := range issues {
			issue, pr, err := p.engine.sweptMerge(ctx, tx, p.projected(listed))
			if err != nil {
				return err
			}
			if issue == nil {
				continue
			}
			s, err := pullRequestScope(ctx, p, tx, *issue, *pr)
			if err != nil {
				return err
			}
			if err := p.closeMerged(ctx, tx, s, pr, nil); err != nil {
				return err
			}
		}
		if issues, err = p.Store.Issues(ctx, tx); err != nil {
			return err
		}
		for _, listed := range issues {
			issue := p.projected(listed)
			pr, completes, err := p.engine.snapshotToComplete(ctx, tx, issue)
			if err != nil {
				return err
			}
			if !completes {
				continue
			}
			if merge, eligible := p.engine.snapshotCompletion(issue, pr); eligible {
				if err := p.putMerge(ctx, tx, issue.Key, merge); err != nil {
					return err
				}
			}
		}
	}
	// Existing close continuations run before the sweep. Each sweep judgement then completes
	// its own source consumption and ancestor ladder before the next member is judged.
	actions := make([]closeAction, 0, len(issues)+len(p.actions))
	for _, listed := range slices.Backward(issues) {
		if p.projected(listed).Phase == phase.Verifying {
			actions = append(actions, closeAction{key: listed.Key})
		}
	}
	p.actions = append(actions, p.actions...)
	return nil
}

// checkRead projects a read of an issue's checks in verifying (closeChecksRead): the read as the
// handler stores it (checkReadOf), where the store's fence keeps it (record.CheckReadReplaces); a
// prospective pass cannot be read before the production checks this very read opens
// (checksOpenAtRead), and a not-run check either still holds the production term or reopens here,
// so neither can close.
func (p *closeProjection) checkRead(ctx context.Context, tx pgx.Tx, fact intake.CloseChecksRead) error {
	issue, err := p.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Phase != phase.Verifying {
		return err
	}
	read, _, err := p.engine.checkReadOf(fact)
	if err != nil {
		return err
	}
	prior, err := p.NewestCheckRead(ctx, tx, issue.Key)
	if err != nil || !record.CheckReadReplaces(prior, read) {
		return err
	}
	p.reads[issue.Key] = &read
	unopened, err := p.engine.checksOpenAtRead(ctx, tx, *issue)
	if err != nil || len(unopened) > 0 {
		return err
	}
	return p.judge(ctx, tx, issue.Key)
}

// endLook projects the end of check's look, which the caller has ended as its handler ends it
// (endedLook, reportLook): the check closes where the end of a look with no verdict closes it
// (pendingLookOutcome, closedCheck), as endLookPending does.
func (p *closeProjection) endLook(ctx context.Context, tx pgx.Tx, check record.ProductionCheck) error {
	if outcome := pendingLookOutcome(check); outcome != "" {
		p.engine.closedCheck(&check, outcome)
	}
	return p.putCheck(ctx, tx, check)
}

// putCheck projects the write of check over its generation's checks and judges its issue's close
// again (judgeCheckIssue).
func (p *closeProjection) putCheck(ctx context.Context, tx pgx.Tx, check record.ProductionCheck) error {
	checks, err := p.ProductionChecksOf(ctx, tx, check.Issue, check.Generation)
	if err != nil {
		return err
	}
	for i := range checks {
		if checks[i].OpenedAt.Equal(check.OpenedAt) {
			checks[i] = check
		}
	}
	p.checks[check.Issue] = checks
	return p.judge(ctx, tx, check.Issue)
}

// failed projects a failure of a claim (claimFailed) on the production check it ends a look of or
// moves the next look of (failedCheckOf): an open look ends a backoff out (lookFailure), and a
// failure between looks moves the wake standing (failBetweenLooks), which judges the close again
// only where the wake moved.
func (p *closeProjection) failed(ctx context.Context, tx pgx.Tx, fact intake.ClaimFailed) error {
	issue, err := p.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return err
	}
	check, err := p.engine.failedCheckOf(ctx, tx, *issue, fact)
	if err != nil || check == nil {
		return err
	}
	if check.LookOpen {
		p.engine.endedLook(check, p.engine.lookFailure(check))
		return p.endLook(ctx, tx, *check)
	}
	if !p.engine.failBetweenLooks(check) {
		return nil
	}
	return p.putCheck(ctx, tx, *check)
}

// withdraw projects a withdrawal of a defect (defectWithdrawal) that ends one (withdrawnDefect).
func (p *closeProjection) withdraw(ctx context.Context, tx pgx.Tx, fact intake.DefectWithdrawal) error {
	issue, defect, _, err := p.engine.withdrawnDefect(ctx, tx, fact)
	if err != nil || defect == nil {
		return err
	}
	defects, err := p.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	p.defects[issue.Key] = slices.DeleteFunc(slices.Clone(defects), func(open record.Defect) bool { return open.ID == defect.ID })
	return p.judge(ctx, tx, issue.Key)
}

// takeLinks projects takeLinks: the change of issue's links (linkChangeOf), the rows the removed
// and moved links leave the set with (removedLinkRow), each displaced holder's merge judged again,
// each added link whose pull request another issue holds refused (addedLinkOwner), and then the
// taker's merge judged again. A taker at phase done moves on no change of its links: the handler
// only deletes a row, refuses a link or queues a read for it (linkRemoved, linkAdded), and
// judgeMergeWait judges no wait of a done issue, so only a taker that can still move is covered.
func (p *closeProjection) takeLinks(ctx context.Context, tx pgx.Tx, issue record.Issue, links []intake.PullRequestLink) error {
	change, err := p.engine.linkChangeOf(ctx, tx, issue, links)
	if err != nil || !change.changes() {
		return err
	}
	if issue.Phase != phase.Done {
		if err := p.affect(ctx, tx, issue); err != nil {
			return err
		}
	}
	for _, link := range change.added {
		p.links[projectionPR(link.Repo, link.Number)] = &link
	}
	for _, link := range change.removed {
		p.links[projectionPR(link.Repo, link.Number)] = nil
	}
	for _, link := range change.removed {
		if err := p.linkRemoved(ctx, tx, issue, link); err != nil {
			return err
		}
	}
	for _, link := range change.moved {
		holder, err := p.Issue(ctx, tx, link.Issue)
		if err != nil {
			return err
		}
		if holder == nil {
			continue
		}
		if err := p.affect(ctx, tx, *holder); err != nil {
			return err
		}
		if err := p.linkRemoved(ctx, tx, *holder, link); err != nil {
			return err
		}
		if err := p.judgeMerge(ctx, tx, *holder, nil); err != nil {
			return err
		}
	}
	for _, link := range change.added {
		pr, err := linkedRow(ctx, p, p.engine.cfg.RepositoryRenames, tx, link.Repo, link.Number)
		if err != nil {
			return err
		}
		if _, refused := addedLinkOwner(issue.Key, pr); refused {
			if err := p.refuse(ctx, tx, link, record.LinkRefusedOtherIssue, false); err != nil {
				return err
			}
		}
	}
	return p.judgeMerge(ctx, tx, issue, nil)
}

// linkRemoved projects linkRemoved: the row of a removed link's pull request leaves the set with
// it, unless a task's branch keeps it there (removedLinkRow).
func (p *closeProjection) linkRemoved(ctx context.Context, tx pgx.Tx, issue record.Issue, link record.PullRequestLink) error {
	pr, kept, err := p.engine.removedLinkRow(ctx, tx, issue, link)
	if err != nil || pr == nil || kept {
		return err
	}
	p.prs[projectionPR(pr.Repo, pr.Number)] = nil
	return nil
}

// judgeMerge projects judgeMergeWait: by how issue waits on its set (mergeWaitOf), the set of an
// issue in verifying is judged again (verifyingSet), and a merge in hand of an issue that awaits it
// is taken (mergeInHand, closeMerged).
func (p *closeProjection) judgeMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, applied *record.PullRequest) error {
	current, err := p.Issue(ctx, tx, issue.Key)
	if err != nil || current == nil {
		return err
	}
	switch mergeWaitOf(*current) {
	case mergeWaitVerifying:
		return p.verifyingSet(ctx, tx, *current, applied)
	case mergeWaitMerging:
		pr, err := p.engine.mergeInHand(ctx, tx, *current)
		if err != nil || pr == nil {
			return err
		}
		s, err := pullRequestScope(ctx, p, tx, *current, *pr)
		if err != nil {
			return err
		}
		return p.closeMerged(ctx, tx, s, pr, applied)
	}
	return nil
}

// verifyingSet projects judgeVerifyingSet: where nothing of the set holds the close, the newest
// merge of the run (verifyingSetMerge) is kept as the snapshot (keepMerge), and a changed snapshot
// enters the issue into verifying again; otherwise the close is judged.
func (p *closeProjection) verifyingSet(ctx context.Context, tx pgx.Tx, issue record.Issue, applied *record.PullRequest) error {
	holds, err := setHolds(ctx, p, p.engine.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return err
	}
	merge, err := p.engine.verifyingSetMerge(ctx, tx, issue, applied, holds)
	if err != nil {
		return err
	}
	if merge != nil {
		changed, err := p.keepMerge(ctx, tx, &issue, *merge)
		if err != nil {
			return err
		}
		if changed {
			// judgeVerifyingSet re-enters; it does not judge the new entry.
			return p.reenterVerifying(ctx, tx, issue)
		}
	}
	return p.judge(ctx, tx, issue.Key)
}

// keepMerge projects keepMergeOfRun on issue, a copy of the record: merge's snapshot where
// PutMergeSnapshot's fence writes it (record.MergeSnapshotReplaces), onto the record too, and
// whether the snapshot changed (mergeChanged).
func (p *closeProjection) keepMerge(ctx context.Context, tx pgx.Tx, issue *record.Issue, merge record.PullRequest) (bool, error) {
	before := issue.Merge
	snapshot := p.engine.mergeOf(*issue, merge)
	if record.MergeSnapshotReplaces(before, snapshot, merge.State == record.PullRequestMerged && merge.Issue == issue.Key) {
		issue.Merge = snapshot
		if err := p.putMerge(ctx, tx, issue.Key, snapshot); err != nil {
			return false, err
		}
	}
	return p.engine.mergeChanged(before, issue.Merge), nil
}

// reenterVerifying projects the new entry's wait (enterWait), so no earlier read counts. Checks
// closed by closeEarlierCheck belong to earlier generations, which closeWaitFrom does not read.
func (p *closeProjection) reenterVerifying(ctx context.Context, tx pgx.Tx, issue record.Issue) error {
	now := p.engine.now()
	view, err := p.engine.closeWaitFrom(ctx, tx, issue, now)
	if err != nil {
		return err
	}
	if err := p.engine.enterWait(&issue, view, nil, now); err != nil {
		return err
	}
	p.issues[issue.Key] = issue
	return nil
}

// closeMerged projects closeMerged on s, the scope of the task that merges, at the merge of pr
// (applied, the merge in hand): the snapshot completed from pr (snapshotCompletion), nothing moved
// while the set holds the close (setHolds), the merge of the run kept as the snapshot
// (mergeOfRunOr, keepMerge), and the row the merge moves the task by: the table's in a tree that
// runs (transitionRow), whose entry into verifying the merge's entry precedes (mergeEntry), and, in
// a lingering tree, the row the move a lingering tree allows reads after that entry
// (lingeringMergeRow).
func (p *closeProjection) closeMerged(ctx context.Context, tx pgx.Tx, s TaskScope, pr, applied *record.PullRequest) error {
	if !awaitsMerge(s.issue) {
		return nil
	}
	s.issue.Phase, s.issue.Hold = phase.Merging, nil
	if merge, eligible := p.engine.snapshotCompletion(s.issue, pr); eligible {
		s.issue.Merge = merge
		if err := p.putMerge(ctx, tx, s.issue.Key, merge); err != nil {
			return err
		}
	}
	leaves, err := p.engine.closeLeaves(ctx, tx, s.issue)
	if err != nil {
		return err
	}
	holds, err := setHolds(ctx, p, p.engine.cfg.RepositoryRenames, tx, s.issue.Key)
	if err != nil || len(holds) > 0 {
		return err
	}
	// As in judge, selection ignores the boot the real merge close waits for.
	merge, _, err := p.engine.mergeOfRunOr(ctx, tx, s.issue, pr, applied)
	if err != nil {
		return err
	}
	if _, err := p.keepMerge(ctx, tx, &s.issue, *merge); err != nil {
		return err
	}
	now := p.engine.now()
	var ended *record.WaitChangeEnd
	var view *closeView
	var row Row
	var ok bool
	if leaves {
		if row, ok, _, err = p.engine.transitionRow(ctx, tx, s.issue, s.walk, TriggerPullRequestMerged, record.TaskPlace{}, pr); err != nil || !ok {
			return err
		}
		if row.To == phase.Verifying {
			if ended, err = p.mergeEntry(ctx, tx, &s, pr, now); err != nil {
				return err
			}
		}
	} else {
		if ended, err = p.mergeEntry(ctx, tx, &s, pr, now); err != nil {
			return err
		}
		var lingering closeView
		if row, ok, lingering, err = p.engine.lingeringMergeRow(ctx, tx, s, now); err != nil || !ok {
			return err
		}
		view = &lingering
	}
	return p.mergeMove(ctx, tx, s, row, view, ended, now)
}

// mergeEntry projects the change the merge ends (mergeEndOf) and the merger's owed completion
// (mergerOwed). The handler's closeEarlierCheck closes only earlier generations' checks, which
// the close predicate does not read.
func (p *closeProjection) mergeEntry(ctx context.Context, tx pgx.Tx, s *TaskScope, pr *record.PullRequest, now time.Time) (*record.WaitChangeEnd, error) {
	issue := s.issue
	carried, ended := mergeEndOf(issue, pr, mergeEntryAt(issue, now))
	defects, err := p.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return nil, err
	}
	p.defects[issue.Key] = slices.DeleteFunc(slices.Clone(defects), func(defect record.Defect) bool { return defect.CarriedBy == carried })
	if ended != nil {
		issue.NextChange = 0
	}
	owed, err := p.engine.mergerOwed(ctx, tx, issue, s.walk)
	if err != nil {
		return nil, err
	}
	issue.MergerCompletionOwed = owed
	s.issue = issue
	return ended, nil
}

// mergeMove projects the move row makes of s's task at its merge onto s's copy, as the handler
// writes that copy: into done, a close the tree's linger keeps in place (depart), or into verifying
// at now, where no read made before counts (enterWait), with the change the merge ended. A lingering
// merge reuses view from lingeringMergeRow; a running tree reads its entry's view here.
func (p *closeProjection) mergeMove(ctx context.Context, tx pgx.Tx, s TaskScope, row Row, view *closeView, ended *record.WaitChangeEnd, now time.Time) error {
	switch row.To {
	case phase.Done:
		return p.depart(ctx, tx, s.issue, record.DoneStatus, true)
	case phase.Verifying:
		if view == nil {
			entering := s.issue
			entering.Phase, entering.Hold = phase.Verifying, nil
			read, err := p.engine.closeWaitFrom(ctx, tx, entering, now)
			if err != nil {
				return err
			}
			view = &read
		}
		if err := p.engine.enterWait(&s.issue, *view, ended, now); err != nil {
			return err
		}
		s.issue.Phase, s.issue.Hold, s.issue.Status = phase.Verifying, nil, PhaseStatus(phase.Verifying)
		p.issues[s.issue.Key] = s.issue
	}
	return nil
}

// dispatch projects dispatchIssue: a next change's own todo write (ownWriteOf) is recorded with
// the record's status kept where its row records it; a stale hand-over (staleHandoverOf) and an
// event the record applied take nothing; the links an event names are taken; then the event's
// status reaction (statusReactionOf), a session's write (sessionWriteOf), a departure, and a
// child's re-entry (reentryRoot, reenteredChild).
func (p *closeProjection) dispatch(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) error {
	issue, err := p.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil {
		return err
	}
	write, err := p.engine.ownWriteOf(ctx, tx, *issue, fact)
	if err != nil {
		return err
	}
	if write.consumed() {
		if !write.records() {
			return nil
		}
		return p.ownWrite(ctx, tx, *issue, fact)
	}
	stale, err := p.engine.staleHandoverOf(ctx, tx, *issue, fact)
	if err != nil || stale != nil || issue.Outdates(record.EventSeq, fact.Seq) {
		return err
	}
	if fact.LinksKnown {
		if err := p.takeLinks(ctx, tx, *issue, fact.Links); err != nil {
			return err
		}
		current, err := p.Issue(ctx, tx, issue.Key)
		// A take that moved the issue's merge on leaves the event's status nothing more to move.
		if err != nil || current == nil || current.Phase != issue.Phase {
			return err
		}
		issue = current
	}
	switch statusReactionOf(issue, fact) {
	case statusUnchanged:
		return nil
	case statusKept:
		return p.observe(ctx, tx, *issue, fact)
	}
	session, err := p.engine.sessionWriteOf(ctx, tx, *issue, fact)
	if err != nil {
		return err
	}
	if session.reasserts {
		if err := p.observe(ctx, tx, *issue, fact); err != nil {
			return err
		}
		if !session.asksChecks(fact) {
			return nil
		}
		byChecks, err := p.engine.closesByChecks(ctx, tx, *issue)
		if err != nil || !byChecks {
			return err
		}
		return p.judge(ctx, tx, issue.Key)
	}
	if record.OutOfWorkflow(fact.Status) {
		return p.depart(ctx, tx, *issue, fact.Status, false)
	}
	if fact.Status == "todo" && !claim.IsTreeRoot(issue.Key, issue.Tree) {
		// The re-entered child stands admitted, which holds the close of every issue above it
		// (record.OpenBeneath) whatever the rows its generation's clear deletes.
		root, err := p.engine.reentryRoot(ctx, tx, *issue)
		if err != nil || root == nil {
			return err
		}
		p.issues[issue.Key] = reenteredChild(*root, *issue, fact)
	}
	return nil
}

// ownWrite projects recordOwnWrite: the links the observation names are taken, and the observation
// is recorded with the record's status kept.
func (p *closeProjection) ownWrite(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	if fact.LinksKnown {
		if err := p.takeLinks(ctx, tx, issue, fact.Links); err != nil {
			return err
		}
		taken, err := p.Issue(ctx, tx, issue.Key)
		if err != nil || taken == nil {
			return err
		}
		issue = *taken
	}
	return p.observe(ctx, tx, issue, fact)
}

// observe projects keepStatus: the observation fact records on issue with its status kept
// (observedIssue).
func (p *closeProjection) observe(ctx context.Context, tx pgx.Tx, issue record.Issue, fact intake.DispatchIssue) error {
	observed, err := p.engine.observedIssue(ctx, tx, issue, fact)
	if err != nil {
		return err
	}
	p.issues[issue.Key] = observed
	return nil
}

// handoff projects the one completion that can close a member: the merger's completion of the
// merged generation in verifying (admitHandoff, mergerCompletes), which the record owes no more
// (mergerCompleted), so its close is judged again.
func (p *closeProjection) handoff(ctx context.Context, tx pgx.Tx, fact intake.HandoffComplete) error {
	taken, _, ok, err := p.engine.admitHandoff(ctx, tx, fact)
	if err != nil || !ok || taken.late != nil || !mergerCompletes(fact, taken) {
		return err
	}
	issue, err := p.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || !issue.MergerCompletionOwed {
		return err
	}
	issue.MergerCompletionOwed = false
	p.issues[issue.Key] = *issue
	return p.judge(ctx, tx, issue.Key)
}

// opened projects pullRequestOpened: the row its open records (openOf), and, for a pull request
// the record held no row of, the refusal of another issue's link to it (linkOfAnotherIssue).
func (p *closeProjection) opened(ctx context.Context, tx pgx.Tx, fact intake.PullRequestOpened) error {
	open, err := p.engine.openOf(ctx, tx, fact)
	if err != nil || open.why != openRecords {
		return err
	}
	p.putPR(open.pr)
	if open.recorded != nil {
		return nil
	}
	link, _, err := p.engine.linkOfAnotherIssue(ctx, tx, open.pr)
	if err != nil || link == nil {
		return err
	}
	return p.refuse(ctx, tx, *link, record.LinkRefusedOtherIssue, true)
}

// refuse projects refuseLink: link held refused for refusal. judges says the refusal judges the
// wait of the link's issue's merge again, as a fork's and another issue's do where their handler
// refuses them alone (refuseLinkAsOf); an unserved or unreadable link holds the close and judges
// nothing, and a take of links judges its issue once at its end.
func (p *closeProjection) refuse(ctx context.Context, tx pgx.Tx, link record.PullRequestLink, refusal record.LinkRefusal, judges bool) error {
	link.Refused = refusal
	p.links[projectionPR(link.Repo, link.Number)] = &link
	if !judges {
		return nil
	}
	issue, err := p.Issue(ctx, tx, link.Issue)
	if err != nil || issue == nil {
		return err
	}
	return p.judgeMerge(ctx, tx, *issue, nil)
}

// earlier projects earlierRunChange: where GitHub made the change before the issue's run
// (earlierRunOf), the row goes, a linked one's link is marked read with nothing recorded, and the
// wait of the issue's merge is judged again.
func (p *closeProjection) earlier(ctx context.Context, tx pgx.Tx, pr record.PullRequest, made time.Time) (bool, error) {
	earlier, err := p.engine.earlierRunOf(ctx, tx, pr, made)
	if err != nil || earlier.issue == nil {
		return false, err
	}
	p.prs[projectionPR(pr.Repo, pr.Number)] = nil
	if !pr.Linked {
		return true, nil
	}
	link, err := p.engine.linkOf(ctx, tx, pr.Repo, pr.Number)
	if err != nil {
		return true, err
	}
	if link != nil {
		link.ClearedRead = true
		p.links[projectionPR(link.Repo, link.Number)] = link
	}
	return true, p.judgeMerge(ctx, tx, *earlier.issue, nil)
}

// merged projects merged: the row the merge leaves (mergedRow), the merge's route to the issue's
// merge (mergeRouteOf), the snapshot the task that merges writes (mergeSnapshotOf) where
// PutMergeSnapshot's fence takes it, and the merge in hand taken where the issue awaits it.
func (p *closeProjection) merged(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMerged) error {
	pr, err := p.engine.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.State == record.PullRequestMerged {
		return err
	}
	if earlier, err := p.earlier(ctx, tx, *pr, fact.MergedAt); err != nil || earlier {
		return err
	}
	row := mergedRow(*pr, fact)
	issue, err := p.Issue(ctx, tx, row.Issue)
	if err != nil || issue == nil {
		return err
	}
	base, err := p.engine.OtherIssueBase(ctx, tx, issue.DefaultBranch, &row)
	if err != nil {
		return err
	}
	row.MergedIntoIssueBase = base != nil
	p.putPR(row)
	s, err := pullRequestScope(ctx, p, tx, *issue, row)
	if err != nil {
		return err
	}
	own, err := p.engine.ownOfTask(ctx, tx, s.issue, s.pullRequestTask(), row)
	if err != nil {
		return err
	}
	if own {
		row.Linked = false
	}
	if own && !row.MergedIntoIssueBase {
		row.MergedAsOwn = true
		p.putPR(row)
	}
	switch mergeRouteOf(s, row, own) {
	case mergeIntoBase:
		if !row.Linked {
			return nil
		}
		return p.judgeMerge(ctx, tx, s.issue, &row)
	case mergeOfSet:
		return p.judgeMerge(ctx, tx, s.issue, &row)
	case mergeOutsideSet:
		return nil
	}
	if s.walk.Merges {
		snapshot := mergeSnapshotOf(row, fact)
		current, err := p.Issue(ctx, tx, row.Issue)
		if err != nil || current == nil {
			return err
		}
		written := record.MergeSnapshotReplaces(current.Merge, snapshot, true)
		if written {
			current.Merge = snapshot
			p.issues[current.Key] = *current
		}
		if s, err = pullRequestScopeIn(*current, s.plan, row); err != nil {
			return err
		}
		// The handler fails a merge whose snapshot names another merge, so it closes nothing.
		if !written && (s.issue.Merge.Number != row.Number || s.issue.Merge.SHA != fact.MergeSHA) {
			return nil
		}
	}
	return p.closeMerged(ctx, tx, s, &row, &row)
}

// closedPR projects closed: a close that applies (closeApplies) and is of the run leaves the row
// closed (closedRow); a repeated close tells nothing; past the open pull requests that hold the
// close (openOthers), an issue with no task branch to read decides at once (lastClosed), and one
// with branches waits for their read.
func (p *closeProjection) closedPR(ctx context.Context, tx pgx.Tx, fact intake.PullRequestClosed) error {
	pr, err := p.engine.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil {
		return err
	}
	applies, asksEarlier := closeApplies(*pr, fact)
	if !applies {
		return nil
	}
	if asksEarlier {
		if earlier, err := p.earlier(ctx, tx, *pr, fact.UpdatedAt); err != nil || earlier {
			return err
		}
	}
	row, repeated := closedRow(*pr, fact)
	p.putPR(row)
	if repeated {
		return nil
	}
	s, ok, err := p.engine.issueOfPullRequest(ctx, tx, row)
	if err != nil || !ok {
		return err
	}
	_, held, err := p.engine.openOthers(ctx, tx, s.issue, row)
	if err != nil || held {
		return err
	}
	branches, err := p.engine.taskBranches(ctx, tx, s.issue)
	if err != nil || len(branches) != 0 {
		return err
	}
	return p.judgeMerge(ctx, tx, s.issue, nil)
}

// synchronized projects pullRequestSynchronized's write of the row (readHeadMoved,
// synchronizedRow). A synchronize moves no issue toward its close: a moved head re-asks a review
// round or meets an implementer's held completion.
func (p *closeProjection) synchronized(ctx context.Context, tx pgx.Tx, fact intake.PullRequestSynchronized) error {
	pr, err := p.engine.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.State == record.PullRequestMerged || readHeadMoved(*pr, fact) {
		return err
	}
	if row, writes, _, _ := synchronizedRow(*pr, fact); writes {
		p.putPR(row)
	}
	return nil
}

// linkRead projects pullRequestLinkRead: the read's decision (judgeLinkRead), a refusal taken back
// by a read that found the pull request, the earlier run's rule (earlierRunCause), and the fact the
// read amounts to for a row the record holds (linkReadChange) or the row it records
// (linkReadRow).
func (p *closeProjection) linkRead(ctx context.Context, tx pgx.Tx, fact intake.PullRequestLinkReadDone) error {
	read, err := p.engine.judgeLinkRead(ctx, tx, fact)
	if err != nil || !read.linked || read.issue == nil {
		return err
	}
	issue, held := *read.issue, *read.link
	switch read.refusal {
	case record.LinkRefusedUnserved, record.LinkRefusedUnreadable:
		return p.refuse(ctx, tx, held, read.refusal, false)
	case record.LinkRefusedFork, record.LinkRefusedOtherIssue:
		return p.refuse(ctx, tx, held, read.refusal, true)
	}
	link := held
	if link.Refused != "" {
		link.Refused, link.ToldAt = "", nil
		p.links[projectionPR(link.Repo, link.Number)] = &link
	}
	earlier, err := p.engine.earlierRunCause(ctx, tx, issue, held, fact, read.recorded)
	if err != nil {
		return err
	}
	if earlier != "" {
		if read.recorded != nil {
			p.prs[projectionPR(read.recorded.Repo, read.recorded.Number)] = nil
		}
		link.ClearedRead = true
		p.links[projectionPR(link.Repo, link.Number)] = &link
		return p.judgeMerge(ctx, tx, issue, nil)
	}
	if read.recorded != nil {
		if refusalOnlyRead(held, *read.recorded, fact) {
			return p.judgeMerge(ctx, tx, issue, nil)
		}
		return p.linkReadOf(ctx, tx, fact, *read.recorded)
	}
	pr := linkReadRow(issue, fact)
	p.putPR(pr)
	if fact.State == record.PullRequestMerged {
		return p.linkReadOf(ctx, tx, fact, pr)
	}
	return p.judgeMerge(ctx, tx, issue, nil)
}

// linkReadOf projects linkReadOf: the one webhook fact the read amounts to (linkReadChange), by
// that fact's own projection.
func (p *closeProjection) linkReadOf(ctx context.Context, tx pgx.Tx, fact intake.PullRequestLinkReadDone, recorded record.PullRequest) error {
	switch change := linkReadChange(fact, recorded).(type) {
	case intake.PullRequestMerged:
		return p.merged(ctx, tx, change)
	case intake.PullRequestClosed:
		return p.closedPR(ctx, tx, change)
	case intake.PullRequestOpened:
		return p.opened(ctx, tx, change)
	case intake.PullRequestSynchronized:
		return p.synchronized(ctx, tx, change)
	}
	return nil
}

// observeSummary projects the metadata fence admission writes after a nested Engine.Apply.
// A previous summary in the same batch can already have consumed a later closer's mirror row.
func (p *closeProjection) observeSummary(ctx context.Context, tx pgx.Tx, summary intake.DispatchIssue) error {
	issue, err := p.Issue(ctx, tx, summary.Key)
	if err != nil || issue == nil || !issue.Behind(summary.Seq) {
		return err
	}
	return p.observe(ctx, tx, *issue, summary)
}

// closeMirrors is the mirror of keys as the projection stands: the status and sequence of each
// observation a projected fact carries of a key, taken over its row as the mirror's write would
// take them (record.Store.DispatchIssuesTaking). It projects no other value of an observation.
func (p *closeProjection) closeMirrors(ctx context.Context, tx pgx.Tx, keys []string) ([]record.DispatchIssueRow, error) {
	var readings []record.StatusReading
	for _, key := range keys {
		if observed, ok := p.observed[key]; ok {
			readings = append(readings, record.StatusReading{Key: key, Status: observed.Status, Seq: observed.Seq})
		}
	}
	return p.Store.DispatchIssuesTaking(ctx, tx, keys, readings)
}

// nextCloseAction runs the newest suspended step of the leave ladder: a judge of a member's close,
// or a departure's judges of the issues above it (leaveJudges), nearest first. A close on checks
// or a merge in a lingering tree leaves nothing (closeLeaves); a departure Dispatch shows leaves
// whatever the tree does.
func (p *closeProjection) nextCloseAction(ctx context.Context, tx pgx.Tx) error {
	at := len(p.actions) - 1
	action := p.actions[at]
	p.actions = p.actions[:at]
	if !action.leave {
		return p.judge(ctx, tx, action.key)
	}
	issue, err := p.Issue(ctx, tx, action.key)
	if err != nil || issue == nil {
		return err
	}
	if action.inPlace {
		leaves, err := p.engine.closeLeaves(ctx, tx, *issue)
		if err != nil || !leaves {
			return err
		}
	}
	members, err := p.engine.treeMembers(ctx, tx, *issue)
	if err != nil {
		return err
	}
	for _, ancestor := range slices.Backward(leaveJudges(*issue, members)) {
		p.actions = append(p.actions, closeAction{key: ancestor.Key})
	}
	return nil
}
