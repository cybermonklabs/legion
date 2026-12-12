package workflow

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/classify"
	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/intake"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

// closeProjection overrides only store reads. It never runs Apply, a mutating handler or a
// simulated transaction. The ordinary close-input reader, link holds, run-merge selection and
// child precedence therefore judge projected facts by the same rules as committed ones.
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
type closeAction struct {
	key    string
	leave  bool
	checks bool
}

func newCloseProjection(e *Engine) *closeProjection {
	p := &closeProjection{Store: e.store, issues: map[string]record.Issue{},
		prs: map[PullRequestKey]*record.PullRequest{}, links: map[PullRequestKey]*record.PullRequestLink{},
		reads: map[string]*record.CheckRead{}, checks: map[string][]record.ProductionCheck{},
		defects: map[string][]record.Defect{}, closed: map[string]preparedClose{},
		affected: map[string]closeScope{}, observed: map[string]intake.IssueStatus{}}
	p.engine = Engine{store: p, cfg: e.cfg, log: e.log}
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

func (p *closeProjection) judge(ctx context.Context, tx pgx.Tx, key string) error {
	issue, err := p.Issue(ctx, tx, key)
	if err != nil || issue == nil || issue.Phase != phase.Verifying {
		return err
	}
	// The real close also waits for this process's boot (judgeCloseNoting, awaitsBoot), but it
	// reads that under the fact lock when the fact applies, after this preparation, and the boot
	// only ever goes from waiting to applied. A fact prepared just before the boot's fact commits
	// and applied just after it would close a member nothing prepared, so selection ignores the
	// boot. In the boot's window that costs only the source read of a fact that then does not
	// close, and the boot's own sweep prepares the member again.
	view, err := p.engine.closeWait(ctx, tx, *issue)
	if err != nil || !view.wait.Done() {
		return err
	}
	return p.depart(ctx, tx, *issue, record.DoneStatus, true)
}

func (p *closeProjection) depart(ctx context.Context, tx pgx.Tx, issue record.Issue, status string, checks bool) error {
	if err := p.affect(ctx, tx, issue); err != nil {
		return err
	}
	if status == record.DoneStatus {
		if _, already := p.closed[issue.Key]; !already {
			links, err := p.PullRequestLinksOf(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			p.closed[issue.Key] = preparedClose{before: issue, links: links, checks: checks}
		}
	}
	issue.Phase, issue.Status = phase.Done, status
	if claim.IsTreeRoot(issue.Key, issue.Tree) && !issue.Lingers() {
		held, err := record.OperatorHoldsTree(ctx, p, tx, issue)
		if err != nil {
			return err
		}
		if !held {
			until := p.engine.now().Add(p.engine.cfg.Linger)
			issue.LingerUntil = &until
		}
	}
	p.issues[issue.Key] = issue
	p.actions = append(p.actions, closeAction{key: issue.Key, leave: true, checks: checks})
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

func (p *closeProjection) sourceLinks(ctx context.Context, tx pgx.Tx, prepared preparedClose) error {
	source := prepared.source
	if source == nil {
		return nil
	}
	issue, err := p.Issue(ctx, tx, prepared.before.Key)
	if err != nil || issue == nil {
		return err
	}
	// A consumption-scope probe starts from the committed close; selection starts from its
	// projected close. Both use the same proof (provenSource), consumption (consumedReading), source
	// actor and todo witness order as consumption, so a certified interval with no status change
	// collects the coverage of its reading's links as a consumed change does.
	reading, change := source.Reading, source.Change
	if issue.Phase != phase.Done || !record.ClosedMemberReading(*issue, reading.Status, reading.Seq) ||
		reading.Key != issue.Key || source.LinksAfter > issue.LastDispatchSeq || !provenSource(*source) {
		return nil
	}
	if reading.ResolvedRepo != "" && !p.engine.sameRepository(issue.Repo, reading.ResolvedRepo) {
		return nil
	}
	mirrors, err := p.closeMirrors(ctx, tx, []string{issue.Key})
	if err != nil {
		return err
	}
	if ownMirror(mirrors, issue.Key).Seq > reading.Seq {
		return nil
	}
	if !consumedReading(*issue, *source) {
		// A certified interval proves only a consumed reading.
		if change == nil {
			return nil
		}
		if reading.Status == "todo" {
			id, err := p.engine.markedTodoWitness(ctx, tx, *issue, *change)
			if err != nil || id == nil {
				return err
			}
		} else if !echoUnderClose(issue, intake.DispatchIssue{Status: reading.Status, DaemonActor: change.DaemonActor}) {
			return nil
		}
	}
	// Only a new close leaves and judges ancestors, including those under the observed parent.
	// An already-closed member only records its reading and queues ancestor reads.
	// takeLinks covers the taker and displaced holders when its link diff changes ownership.
	if prepared.before.Phase != phase.Done {
		if err := p.affect(ctx, tx, *issue); err != nil {
			return err
		}
	}
	if _, selected := p.closed[issue.Key]; !selected && prepared.before.Phase != phase.Done {
		p.actions = append(p.actions, closeAction{key: issue.Key, leave: true, checks: prepared.checks})
	}
	if reading.LinksKnown {
		if err := p.takeLinks(ctx, tx, *issue, reading.Links); err != nil {
			return err
		}
	}
	current, err := p.Issue(ctx, tx, issue.Key)
	if err != nil || current == nil {
		return err
	}
	observed, err := p.engine.observedIssue(ctx, tx, *current, reading)
	if err != nil {
		return err
	}
	p.issues[issue.Key] = observed
	if prepared.before.Phase != phase.Done {
		return p.affect(ctx, tx, observed)
	}
	return nil
}

func (p *closeProjection) project(ctx context.Context, tx pgx.Tx, fact intake.Fact) error {
	if refusal, err := p.engine.requestRefusal(ctx, tx, fact); err != nil || refusal != nil {
		return err
	}
	switch fact := fact.(type) {
	case intake.CloseChecksRead:
		return p.checkRead(ctx, tx, fact)
	case intake.DefectWithdrawal:
		return p.withdraw(ctx, tx, fact)
	case intake.CheckReport:
		if fact.Verdict != "pending" {
			return nil
		}
		check, err := p.engine.checkNamedOrNewest(ctx, tx, fact.Issue, fact.OpenedAt)
		if err != nil || check == nil || !check.Open() || check.Looks != fact.Look {
			return err
		}
		return p.endLook(ctx, tx, *check)
	case intake.CheckLookEnded:
		check, err := p.Store.ProductionCheckAt(ctx, tx, fact.Issue, fact.OpenedAt)
		if err != nil || check == nil || !check.Open() || !check.LookOpen || check.Looks != fact.Look {
			return err
		}
		return p.endLook(ctx, tx, *check)
	case intake.ClaimFailed:
		return p.failed(ctx, tx, fact)
	case intake.HandoffComplete:
		return p.handoff(ctx, tx, fact)
	case intake.DispatchIssue:
		p.observed[fact.Key] = intake.IssueStatus{Key: fact.Key, Status: fact.Status, Seq: fact.Seq}
		return p.dispatch(ctx, tx, fact)
	case intake.PullRequestOpened:
		return p.opened(ctx, tx, fact)
	case intake.PullRequestMerged:
		return p.merged(ctx, tx, fact)
	case intake.PullRequestClosed:
		return p.closedPR(ctx, tx, fact)
	case intake.PullRequestLinkReadDone:
		return p.linkRead(ctx, tx, fact)
	case intake.PullRequestBranchReadDone:
		for _, opened := range fact.Open {
			recorded, err := p.engine.pullRequestRow(ctx, tx, opened.Repo, opened.Number)
			if err != nil {
				return err
			}
			opened.Reopened = recorded != nil && recorded.State == record.PullRequestClosed
			if err := p.opened(ctx, tx, opened); err != nil {
				return err
			}
		}
		issue, err := p.Issue(ctx, tx, fact.Issue)
		if err != nil || issue == nil || issue.Generation != fact.Generation || !InWorkflow(*issue) {
			return err
		}
		closed, err := p.engine.pullRequestRow(ctx, tx, fact.Repo, fact.Number)
		if err != nil || closed == nil || closed.Issue != issue.Key || closed.State != record.PullRequestClosed {
			return err
		}
		_, held, err := p.engine.openOthers(ctx, tx, *issue, *closed)
		if err != nil || held {
			return err
		}
		return p.judgeMerge(ctx, tx, *issue, nil)
	case intake.ControllerTick:
		for _, observed := range fact.Observed {
			p.observed[observed.Key] = observed
			if observed.Source != nil {
				issue, err := p.Issue(ctx, tx, observed.Key)
				if err != nil {
					return err
				}
				if issue != nil {
					if err := p.sourceLinks(ctx, tx, preparedClose{before: *issue, source: observed.Source}); err != nil {
						return err
					}
				}
			}
		}
		return p.sweep(ctx, tx)
	case intake.DaemonBooted:
		p.boot = true
		if fact.Links != nil {
			for _, key := range slices.Sorted(maps.Keys(fact.Links.Issues)) {
				reading := fact.Links.Issues[key]
				issue, err := p.Issue(ctx, tx, key)
				if err != nil {
					return err
				}
				if issue != nil && InWorkflow(*issue) && (reading.Seq == 0 || reading.Seq >= issue.LastDispatchSeq) {
					if err := p.takeLinks(ctx, tx, *issue, reading.Links); err != nil {
						return err
					}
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
	return nil
}

func (p *closeProjection) sweep(ctx context.Context, tx pgx.Tx) error {
	issues, err := p.Store.LiveIssues(ctx, tx, p.engine.cfg.Project)
	if err != nil {
		return err
	}
	// current is a listed issue as the projection stands: the record projected for it, where one
	// is, and otherwise the row this transaction listed.
	current := func(listed record.Issue) record.Issue {
		if issue, ok := p.issues[listed.Key]; ok {
			return issue
		}
		return listed
	}
	if p.boot {
		for _, issue := range issues {
			if awaitsMerge(issue) {
				if err := p.judgeMerge(ctx, tx, issue, nil); err != nil {
					return err
				}
			}
		}
		for _, listed := range issues {
			issue := current(listed)
			if issue.Phase != phase.Verifying || issue.Merge.Complete() {
				continue
			}
			pr, err := p.MergePullRequestRow(ctx, tx, issue.Key)
			if err != nil {
				return err
			}
			if merge, eligible := p.engine.snapshotCompletion(issue, pr); eligible {
				issue.Merge = merge
				p.issues[issue.Key] = issue
			}
		}
	}
	// Existing close continuations run before the sweep. Each sweep judgement then completes
	// its own source consumption and ancestor ladder before the next member is judged.
	actions := make([]closeAction, 0, len(issues)+len(p.actions))
	for _, listed := range slices.Backward(issues) {
		if current(listed).Phase == phase.Verifying {
			actions = append(actions, closeAction{key: listed.Key})
		}
	}
	p.actions = append(actions, p.actions...)
	return nil
}

func (p *closeProjection) checkRead(ctx context.Context, tx pgx.Tx, fact intake.CloseChecksRead) error {
	issue, err := p.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || issue.Phase != phase.Verifying {
		return err
	}
	prior, err := p.NewestCheckRead(ctx, tx, issue.Key)
	if err != nil || prior != nil && prior.ReadAt.After(fact.ReadAt) {
		return err
	}
	read := record.CheckRead{Issue: fact.Issue, Generation: fact.Generation, ReadAt: fact.ReadAt.UTC(), Failure: fact.Failure}
	if fact.Answer != nil && fact.Failure == "" {
		read.Answer, err = json.Marshal(fact.Answer)
		if err != nil {
			return err
		}
	} else if read.Failure == "" {
		read.Failure = "the read carried no answer"
	}
	p.reads[issue.Key] = &read
	view, err := p.engine.closeWait(ctx, tx, *issue)
	if err != nil {
		return err
	}
	// A prospective pass cannot be read before the production checks this very read opens.
	// Reuse the same merge selection and checkStands rule as openChecksInVerifying.
	if p.engine.checkRole() != "" && !view.wait.Unread && !checkHeldBack(view.wait) &&
		len(changeReasons(*issue, view)) == 0 && !view.facts.OpenChange &&
		!slices.ContainsFunc(view.wait.Checks, func(check record.CheckWait) bool { return check.State == record.CheckStateFail }) {
		unopened, err := p.engine.unopenedVerifyingMerges(ctx, tx, *issue, view.facts.Production)
		if err != nil || len(unopened) > 0 {
			return err
		}
	}
	// A not-run check either still holds the production term or reopens here; neither can close.
	return p.judge(ctx, tx, issue.Key)
}

func (p *closeProjection) endLook(ctx context.Context, tx pgx.Tx, check record.ProductionCheck) error {
	checks, err := p.ProductionChecksOf(ctx, tx, check.Issue, check.Generation)
	if err != nil {
		return err
	}
	check.LookOpen = false
	if check.Last {
		now := p.engine.now()
		check.ClosedAt, check.Outcome = &now, record.CheckNotRun
	}
	for i := range checks {
		if checks[i].OpenedAt.Equal(check.OpenedAt) {
			checks[i] = check
		}
	}
	p.checks[check.Issue] = checks
	return p.judge(ctx, tx, check.Issue)
}

func (p *closeProjection) failed(ctx context.Context, tx pgx.Tx, fact intake.ClaimFailed) error {
	issue, err := p.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || fact.Role == claim.RoleArchitect || record.RunsAgain(*issue) {
		return err
	}
	check, err := p.engine.checkNamedOrNewest(ctx, tx, issue.Key, fact.OpenedAt)
	if err != nil || check == nil || !check.Open() || check.Role != fact.Role {
		return err
	}
	works, err := p.engine.claimWorks(ctx, tx, *issue, fact.Role, fact.Claim)
	if err != nil || !works {
		return err
	}
	if !check.LookOpen {
		check.FailedLooks++
		if check.WakeAt == nil || !p.engine.failedLookRetry(*check).After(*check.WakeAt) {
			return nil
		}
	}
	return p.endLook(ctx, tx, *check)
}

func (p *closeProjection) withdraw(ctx context.Context, tx pgx.Tx, fact intake.DefectWithdrawal) error {
	issue, err := p.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil {
		return err
	}
	owns, err := p.engine.ownsBySignOff(ctx, tx, fact.By, *issue)
	if err != nil || !owns {
		return err
	}
	defect, err := p.Store.Defect(ctx, tx, issue.Key, fact.Defect)
	if err != nil || defect == nil || defect.Kind == record.DefectKindCheck || defect.Kind == record.DefectKindProduction ||
		defect.MergedAt != nil || defect.WithdrawnAt != nil || defect.Kind == record.DefectKindRequest && defect.Role == record.RequesterPerson {
		return err
	}
	defects, err := p.OpenDefects(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	p.defects[issue.Key] = slices.DeleteFunc(defects, func(defect record.Defect) bool { return defect.ID == fact.Defect })
	return p.judge(ctx, tx, issue.Key)
}

func (p *closeProjection) takeLinks(ctx context.Context, tx pgx.Tx, issue record.Issue, links []intake.PullRequestLink) error {
	before, err := p.PullRequestLinksOf(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	given := p.engine.linksFor(issue, links)
	removed, added := diffLinks(before, given)
	if len(removed) == 0 && len(added) == 0 {
		return nil
	}
	if err := p.affect(ctx, tx, issue); err != nil {
		return err
	}
	var moved []record.PullRequestLink
	for _, link := range added {
		held, err := p.PullRequestLinkOf(ctx, tx, link.Repo, link.Number)
		if err != nil {
			return err
		}
		if held != nil {
			moved = append(moved, *held)
		}
		p.links[projectionPR(link.Repo, link.Number)] = &link
	}
	for _, link := range removed {
		p.links[projectionPR(link.Repo, link.Number)] = nil
	}
	for _, link := range append(removed, moved...) {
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
		pr, err := linkedRow(ctx, p, p.engine.cfg.RepositoryRenames, tx, link.Repo, link.Number)
		if err != nil {
			return err
		}
		if pr != nil && pr.Issue == holder.Key {
			plan, err := p.Store.Plan(ctx, tx, holder.Key, holder.Generation)
			if err != nil {
				return err
			}
			if !plan.HoldsBranch(*holder, pr.Repo, pr.Branch) {
				p.prs[projectionPR(pr.Repo, pr.Number)] = nil
			}
		}
	}
	// takeLinks judges displaced holders before adding the taker's links.
	for _, link := range moved {
		holder, err := p.Issue(ctx, tx, link.Issue)
		if err != nil {
			return err
		}
		if holder != nil {
			if err := p.judgeMerge(ctx, tx, *holder, nil); err != nil {
				return err
			}
		}
	}
	for _, link := range added {
		pr, err := linkedRow(ctx, p, p.engine.cfg.RepositoryRenames, tx, link.Repo, link.Number)
		if err != nil {
			return err
		}
		if pr != nil && pr.Issue != issue.Key {
			link.Refused = record.LinkRefusedOtherIssue
			p.links[projectionPR(link.Repo, link.Number)] = &link
		}
	}
	return p.judgeMerge(ctx, tx, issue, nil)
}

func (p *closeProjection) judgeMerge(ctx context.Context, tx pgx.Tx, issue record.Issue, applied *record.PullRequest) error {
	current, err := p.Issue(ctx, tx, issue.Key)
	if err != nil || current == nil {
		return err
	}
	issue = *current
	if issue.Phase != phase.Verifying && !awaitsMerge(issue) {
		return nil
	}
	if awaitsMerge(issue) {
		pr, err := p.MergePullRequestRow(ctx, tx, issue.Key)
		if err != nil || !record.IssueMerged(pr) {
			return err
		}
		if merge, eligible := p.engine.snapshotCompletion(issue, pr); eligible {
			issue.Merge = merge
			p.issues[issue.Key] = issue
		}
	}
	holds, err := setHolds(ctx, p, p.engine.cfg.RepositoryRenames, tx, issue.Key)
	if err != nil {
		return err
	}
	if len(holds) == 0 {
		newest, err := p.engine.newestMergeOfRun(ctx, tx, issue, applied)
		if err != nil {
			return err
		}
		if newest != nil {
			merge := p.engine.mergeOf(issue, *newest)
			if !issue.Merge.Merged() || !merge.MergedAt.IsZero() && (issue.Merge.MergedAt.IsZero() || merge.MergedAt.After(issue.Merge.MergedAt)) ||
				issue.Merge.Number != merge.Number || !p.engine.sameRepository(issue.Merge.Repo, merge.Repo) {
				changed := issue.Merge.Number != merge.Number || issue.Merge.SHA != merge.SHA || !p.engine.sameRepository(issue.Merge.Repo, merge.Repo)
				issue.Merge = merge
				p.issues[issue.Key] = issue
				if changed && issue.Phase == phase.Verifying {
					stored, err := storedWaitOf(issue)
					if err != nil {
						return err
					}
					stored.Entered = p.engine.now()
					if err := putStoredWait(&issue, stored); err != nil {
						return err
					}
					p.issues[issue.Key] = issue
					return nil // judgeVerifyingSet re-enters; it does not judge the new entry.
				}
			}
		}
	}
	if issue.Phase == phase.Verifying {
		return p.judge(ctx, tx, issue.Key)
	}
	if len(holds) != 0 {
		return nil
	}
	// As in judge, selection ignores the boot the real merge close waits for (closeMerged).
	pr, err := p.MergePullRequestRow(ctx, tx, issue.Key)
	if err != nil || !record.IssueMerged(pr) {
		return err
	}
	s, err := pullRequestScope(ctx, p, tx, issue, *pr)
	if err != nil {
		return err
	}
	view, err := p.engine.closeWaitFrom(ctx, tx, issue, p.engine.now())
	if err != nil {
		return err
	}
	row, ok := s.walk.row(phase.Merging, TriggerPullRequestMerged, record.TaskPlace{}, Snapshot{Phase: phase.Merging, CloseWaits: !view.wait.Done()})
	if ok && row.To == phase.Done {
		return p.depart(ctx, tx, issue, record.DoneStatus, false)
	}
	if ok && row.To == phase.Verifying {
		stored, err := storedWaitOf(issue)
		if err != nil {
			return err
		}
		stored.Entered = p.engine.now()
		if err := putStoredWait(&issue, stored); err != nil {
			return err
		}
		issue.Phase, issue.Status = phase.Verifying, PhaseStatus(phase.Verifying)
		p.issues[issue.Key] = issue
	}
	// A merge normally enters verifying. Its fresh-entry read guard is retained above even for
	// seeded future-dated reads, rather than assuming that a direct merge-close is impossible.
	return nil
}

func (p *closeProjection) dispatch(ctx context.Context, tx pgx.Tx, fact intake.DispatchIssue) error {
	issue, err := p.Issue(ctx, tx, fact.Key)
	if err != nil || issue == nil || issue.Outdates(record.EventSeq, fact.Seq) {
		return err
	}
	// A marked write is consumed before dispatchIssue's ordinary sequence and status fences.
	marked := false
	if fact.WriteID != "" {
		id, err := p.Store.StatusWriteByID(ctx, tx, fact.WriteID)
		if err != nil {
			return err
		}
		marked = id != nil && id.Issue == issue.Key && (id.MatchedSeq == 0 || id.MatchedSeq == fact.WriteSeq)
	}
	if !marked {
		stale, err := p.engine.staleHandoverOf(ctx, tx, *issue, fact)
		if err != nil || stale != nil {
			return err
		}
	}
	if fact.LinksKnown {
		if err := p.takeLinks(ctx, tx, *issue, fact.Links); err != nil {
			return err
		}
		current, err := p.Issue(ctx, tx, issue.Key)
		if err != nil || current == nil || current.Phase != issue.Phase {
			return err
		}
		issue = current
	}
	if marked || fact.Status == issue.Status || fact.Status == issue.DispatchStatus && !statusMoved(issue, fact) ||
		closeRootWriteAhead(issue, fact) || echoUnderClose(issue, fact) {
		return nil
	}
	if fact.ActorSession != "" {
		agent, err := p.Store.SessionClaimsTree(ctx, tx, issue.Tree, fact.ActorSession)
		if err != nil {
			return err
		}
		stands := false
		if agent {
			stands, err = p.engine.owningArchitectsMove(ctx, tx, *issue, fact)
			if err != nil {
				return err
			}
		}
		reassert := agent && !stands
		if !agent {
			running, err := record.TreeRunning(ctx, p, tx, *issue, p.engine.cfg.Steps)
			if err != nil {
				return err
			}
			reassert = running || claim.IsTreeRoot(issue.Key, issue.Tree) && issue.AwaitingPerson() && !issue.Lingers()
		}
		if reassert {
			if agent && fact.Status == record.DoneStatus {
				byChecks, err := p.engine.closesByChecks(ctx, tx, *issue)
				if err != nil {
					return err
				}
				if byChecks {
					// sessionStatusWrite first keeps the observation, so L may advance before
					// this close; the source's coverage still starts at the original L.
					issue.LastDispatchSeq = fact.Seq
					p.issues[issue.Key] = *issue
					return p.judge(ctx, tx, issue.Key)
				}
			}
			return nil
		}
	}
	if record.OutOfWorkflow(fact.Status) {
		return p.depart(ctx, tx, *issue, fact.Status, false)
	}
	if fact.Status == "todo" && !claim.IsTreeRoot(issue.Key, issue.Tree) {
		root, err := p.Issue(ctx, tx, issue.Tree)
		if err != nil || root == nil {
			return err
		}
		live, err := record.TreeLive(ctx, p, tx, *root, p.engine.cfg.Steps)
		if err != nil || !live {
			return err
		}
		issue.Phase, issue.Status, issue.Generation = phase.Admitted, fact.Status, issue.Generation+1
		issue.Parent, issue.LastDispatchSeq, issue.DispatchStatus = record.ParentOf(fact.Parent), fact.Seq, fact.Status
		issue.NextChange, issue.Merge = 0, record.Merge{}
		p.issues[issue.Key] = *issue
	}
	return nil
}

func (p *closeProjection) handoff(ctx context.Context, tx pgx.Tx, fact intake.HandoffComplete) error {
	issue, err := p.Issue(ctx, tx, fact.Issue)
	if err != nil || issue == nil || fact.Generation != issue.Generation || fact.Role != claim.RoleMerger ||
		issue.Phase != phase.Verifying || !issue.MergerCompletionOwed {
		return err
	}
	s, ok, err := p.engine.completionScope(ctx, tx, *issue, fact)
	if err != nil || !ok {
		return err
	}
	row, place, found, err := p.engine.stepRowOn(ctx, tx, s.issue, s.walk, fact.Role)
	if err != nil {
		return err
	}
	pr, err := p.engine.scopePullRequestRow(ctx, tx, s)
	if err != nil {
		return err
	}
	if row.StepTask != "" {
		worker, err := stepWorkerOf(s.issue, s.walk, fact.Role, row, place, found)
		if err != nil || intake.StepWorkerFence(issue.Key, fact.Role, fact.Claim, worker) != nil {
			return err
		}
	}
	if intake.EntryFence(s.issue, fact.Role, fact.Entry, row.Entry, row.EntryMovedBack, fact.Commit, pr, nil) != nil ||
		planRatingRefusal(fact, false, phase.Merging) != nil {
		return nil
	}
	now, late, err := p.engine.pastCompletion(ctx, tx, s, row, fact, phase.Merging)
	if err != nil || now != nil || late != nil {
		return err
	}
	if _, refusal := p.engine.returnToOf(s, fact, phase.Merging, false); refusal != nil {
		return nil
	}
	lingers, err := record.TreeLingers(ctx, p, tx, issue.Tree)
	if err != nil || lingers {
		return err
	}
	issue.MergerCompletionOwed = false
	p.issues[issue.Key] = *issue
	return p.judge(ctx, tx, issue.Key)
}

func (p *closeProjection) opened(ctx context.Context, tx pgx.Tx, fact intake.PullRequestOpened) error {
	issue, err := p.engine.issueForBranch(ctx, tx, fact.Repo, fact.Branch)
	if err != nil {
		return err
	}
	if issue == nil {
		issue, err = p.engine.linkingIssue(ctx, tx, fact.Repo, fact.Number)
		if err != nil || issue == nil {
			return err
		}
	}
	recorded, err := p.engine.replacedPullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || recorded != nil && recorded.Issue != issue.Key {
		return err
	}
	if recorded != nil {
		if classify.LateLifecycle(fact.UpdatedAt, recorded.HeadUpdatedAt) || !fact.Reopened || recorded.State == record.PullRequestMerged ||
			recorded.State == record.PullRequestOpen && !fact.UpdatedAt.After(recorded.HeadUpdatedAt) {
			return nil
		}
		reopened := *recorded
		reopened.State = record.PullRequestOpen
		reopened.HeadUpdatedAt = classify.LatestClock(recorded.HeadUpdatedAt, fact.UpdatedAt)
		reopened.HeadSHA, reopened.Branch = classify.Reopen(*recorded, fact.HeadSHA).HeadSHA, fact.Branch
		if fact.Base != "" {
			reopened.Base = fact.Base
		}
		p.prs[projectionPR(reopened.Repo, reopened.Number)] = &reopened
		return nil
	}
	cleared, err := ghrepo.Under(p.engine.cfg.RepositoryRenames, fact.Repo, func(name string) (time.Time, error) {
		return p.Store.ClearedPullRequestClock(ctx, tx, name, fact.Number)
	})
	if err != nil || !fact.UpdatedAt.IsZero() && !cleared.IsZero() && !fact.UpdatedAt.After(cleared) {
		return err
	}
	pr := record.PullRequest{Issue: issue.Key, Repo: fact.Repo, Number: fact.Number, Branch: fact.Branch, Base: fact.Base,
		HeadSHA: fact.HeadSHA, HeadUpdatedAt: fact.UpdatedAt, State: record.PullRequestOpen}
	p.prs[projectionPR(pr.Repo, pr.Number)] = &pr
	link, err := p.engine.linkOf(ctx, tx, pr.Repo, pr.Number)
	if err != nil || link == nil || link.Issue == pr.Issue || link.Refused != "" {
		return err
	}
	return p.refuse(ctx, tx, *link, record.LinkRefusedOtherIssue)
}

func (p *closeProjection) refuse(ctx context.Context, tx pgx.Tx, link record.PullRequestLink, refusal record.LinkRefusal) error {
	link.Refused = refusal
	p.links[projectionPR(link.Repo, link.Number)] = &link
	issue, err := p.Issue(ctx, tx, link.Issue)
	if err != nil || issue == nil {
		return err
	}
	return p.judgeMerge(ctx, tx, *issue, nil)
}

func (p *closeProjection) earlier(ctx context.Context, tx pgx.Tx, pr record.PullRequest, made time.Time) (bool, error) {
	if pr.State == record.PullRequestMerged || made.IsZero() {
		return false, nil
	}
	issue, err := p.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return false, err
	}
	run, err := p.Store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return false, err
	}
	own, err := p.engine.ownOfRow(ctx, tx, *issue, pr)
	if err != nil || changedInRun(made, own, *issue, run) {
		return false, err
	}
	p.prs[projectionPR(pr.Repo, pr.Number)] = nil
	if !pr.Linked {
		return true, nil
	}
	link, err := p.engine.linkOf(ctx, tx, pr.Repo, pr.Number)
	if err != nil || link == nil {
		return true, err
	}
	link.ClearedRead = true
	p.links[projectionPR(link.Repo, link.Number)] = link
	return true, p.judgeMerge(ctx, tx, *issue, nil)
}

func (p *closeProjection) merged(ctx context.Context, tx pgx.Tx, fact intake.PullRequestMerged) error {
	pr, err := p.engine.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.State == record.PullRequestMerged {
		return err
	}
	if earlier, err := p.earlier(ctx, tx, *pr, fact.MergedAt); err != nil || earlier {
		return err
	}
	issue, err := p.Issue(ctx, tx, pr.Issue)
	if err != nil || issue == nil {
		return err
	}
	pr.State, pr.MergeSHA, pr.MergedAt = record.PullRequestMerged, fact.MergeSHA, fact.MergedAt
	if fact.HeadSHA != "" {
		pr.HeadSHA = fact.HeadSHA
	}
	if fact.Base != "" {
		pr.Base = fact.Base
	}
	base, err := p.engine.OtherIssueBase(ctx, tx, issue.DefaultBranch, pr)
	if err != nil {
		return err
	}
	pr.MergedIntoIssueBase = base != nil
	p.prs[projectionPR(pr.Repo, pr.Number)] = pr
	s, err := pullRequestScope(ctx, p, tx, *issue, *pr)
	if err != nil {
		return err
	}
	own, err := p.engine.ownOfTask(ctx, tx, s.issue, s.pullRequestTask(), *pr)
	if err != nil {
		return err
	}
	if pr.MergedIntoIssueBase && (own || !pr.Linked) {
		return nil
	}
	if !own {
		if !pr.Linked && !s.plan.HoldsBranch(s.issue, pr.Repo, pr.Branch) {
			return nil
		}
		return p.judgeMerge(ctx, tx, *issue, pr)
	}
	if awaitsMerge(*issue) {
		return p.judgeMerge(ctx, tx, *issue, pr)
	}
	return nil
}

func (p *closeProjection) closedPR(ctx context.Context, tx pgx.Tx, fact intake.PullRequestClosed) error {
	pr, err := p.engine.pullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil || pr == nil || pr.State == record.PullRequestMerged || classify.LateLifecycle(fact.UpdatedAt, pr.HeadUpdatedAt) {
		return err
	}
	if pr.State == record.PullRequestOpen {
		if earlier, err := p.earlier(ctx, tx, *pr, fact.UpdatedAt); err != nil || earlier {
			return err
		}
	}
	repeated := classify.RepeatedClose(*pr, fact.UpdatedAt)
	pr.State = record.PullRequestClosed
	pr.HeadUpdatedAt = classify.LatestClock(pr.HeadUpdatedAt, fact.UpdatedAt)
	if fact.HeadSHA != "" {
		pr.HeadSHA = fact.HeadSHA
	}
	p.prs[projectionPR(pr.Repo, pr.Number)] = pr
	if repeated {
		return nil
	}
	s, ok, err := p.engine.issueOfPullRequest(ctx, tx, *pr)
	if err != nil || !ok {
		return err
	}
	_, held, err := p.engine.openOthers(ctx, tx, s.issue, *pr)
	if err != nil || held {
		return err
	}
	branches, err := p.engine.taskBranches(ctx, tx, s.issue)
	if err != nil || len(branches) != 0 {
		return err
	}
	return p.judgeMerge(ctx, tx, s.issue, nil)
}

func (p *closeProjection) linkRead(ctx context.Context, tx pgx.Tx, fact intake.PullRequestLinkReadDone) error {
	link, err := p.engine.linkOf(ctx, tx, fact.Repo, fact.Number)
	if err != nil || link == nil || link.Issue != fact.Issue || link.Refused.OutOfSet() {
		return err
	}
	issue, err := p.Issue(ctx, tx, link.Issue)
	if err != nil || issue == nil || fact.Unserved != "" || fact.NotFound {
		return err
	}
	if p.engine.forkHead(fact.HeadRepo, fact.BaseRepo) {
		return p.refuse(ctx, tx, *link, record.LinkRefusedFork)
	}
	recorded, err := p.engine.replacedPullRequest(ctx, tx, fact.Repo, fact.Number)
	if err != nil {
		return err
	}
	if recorded != nil && recorded.Issue != issue.Key {
		return p.refuse(ctx, tx, *link, record.LinkRefusedOtherIssue)
	}
	if recorded == nil {
		owner, err := p.engine.issueForBranch(ctx, tx, fact.BaseRepo, fact.Branch)
		if err != nil {
			return err
		}
		if owner != nil && owner.Key != issue.Key {
			return p.refuse(ctx, tx, *link, record.LinkRefusedOtherIssue)
		}
	}
	priorRefusal := link.Refused
	link.Refused = ""
	p.links[projectionPR(link.Repo, link.Number)] = link
	earlier, err := p.engine.earlierRunCause(ctx, tx, *issue, *link, fact, recorded)
	if err != nil {
		return err
	}
	if earlier != "" {
		if recorded != nil {
			p.prs[projectionPR(recorded.Repo, recorded.Number)] = nil
		}
		link.ClearedRead = true
		return p.judgeMerge(ctx, tx, *issue, nil)
	}
	if recorded != nil {
		if priorRefusal != "" && recorded.State != record.PullRequestOpen && fact.State == recorded.State {
			return p.judgeMerge(ctx, tx, *issue, nil)
		}
		switch {
		case fact.State == record.PullRequestMerged && recorded.State != record.PullRequestMerged:
			return p.merged(ctx, tx, intake.PullRequestMerged{Repo: recorded.Repo, Number: recorded.Number, Base: fact.Base,
				MergeSHA: fact.MergeSHA, HeadSHA: fact.HeadSHA, MergedAt: fact.MergedAt})
		case fact.State == record.PullRequestClosed && recorded.State == record.PullRequestOpen:
			return p.closedPR(ctx, tx, intake.PullRequestClosed{Repo: recorded.Repo, Number: recorded.Number, HeadSHA: fact.HeadSHA, UpdatedAt: fact.UpdatedAt})
		case fact.State == record.PullRequestOpen && recorded.State == record.PullRequestClosed:
			return p.opened(ctx, tx, intake.PullRequestOpened{Repo: recorded.Repo, Number: recorded.Number, Branch: fact.Branch, Base: fact.Base,
				HeadSHA: fact.HeadSHA, URL: fact.URL, UpdatedAt: fact.UpdatedAt, Reopened: true})
		}
		return nil
	}
	pr := record.PullRequest{Issue: issue.Key, Repo: fact.Repo, Number: fact.Number, Branch: fact.Branch, Base: fact.Base,
		HeadSHA: fact.HeadSHA, HeadUpdatedAt: fact.UpdatedAt, State: fact.State, Linked: true}
	if fact.State == record.PullRequestMerged {
		pr.State = record.PullRequestOpen
		p.prs[projectionPR(pr.Repo, pr.Number)] = &pr
		return p.merged(ctx, tx, intake.PullRequestMerged{Repo: pr.Repo, Number: pr.Number, Base: fact.Base,
			MergeSHA: fact.MergeSHA, HeadSHA: fact.HeadSHA, MergedAt: fact.MergedAt})
	}
	p.prs[projectionPR(pr.Repo, pr.Number)] = &pr
	return p.judgeMerge(ctx, tx, *issue, nil)
}

// observeSummary projects the metadata fence admission writes after a nested Engine.Apply.
// A previous summary in the same batch can already have consumed a later closer's mirror row.
func (p *closeProjection) observeSummary(ctx context.Context, tx pgx.Tx, summary intake.DispatchIssue) error {
	issue, err := p.Issue(ctx, tx, summary.Key)
	if err != nil || issue == nil || !issue.Behind(summary.Seq) {
		return err
	}
	observed, err := p.engine.observedIssue(ctx, tx, *issue, summary)
	if err != nil {
		return err
	}
	p.issues[issue.Key] = observed
	return nil
}

// closeMirrors projects only the incoming status and sequence, not a complete issue reading.
// The mirror's Seq is a maximum across independent value fences, so incoming status must use
// status_seq, not that maximum. This bounded query reads the same fence PutDispatchIssue uses;
// DispatchIssuesOf deliberately exposes only the combined row to ordinary decision readers.
func (p *closeProjection) closeMirrors(ctx context.Context, tx pgx.Tx, keys []string) ([]record.DispatchIssueRow, error) {
	mirrors, err := p.Store.DispatchIssuesOf(ctx, tx, keys)
	if err != nil || len(keys) == 0 || len(p.observed) == 0 {
		return mirrors, err
	}
	var incoming []string
	for _, key := range keys {
		if observed, ok := p.observed[key]; ok && observed.Seq > 0 {
			incoming = append(incoming, key)
		}
	}
	if len(incoming) == 0 {
		return mirrors, nil
	}
	rows, err := tx.Query(ctx, "select key, status_seq from dispatch_issues where key = any($1::text[])", incoming)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	statusSeq := make(map[string]int64, len(incoming))
	for rows.Next() {
		var key string
		var seq int64
		if err := rows.Scan(&key, &seq); err != nil {
			return nil, err
		}
		statusSeq[key] = seq
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	index := make(map[string]int, len(mirrors))
	for at, mirror := range mirrors {
		index[mirror.Key] = at
	}
	for _, key := range incoming {
		observed := p.observed[key]
		at, found := index[key]
		if !found {
			at = len(mirrors)
			mirrors = append(mirrors, record.DispatchIssueRow{Key: key})
		}
		if statusSeq[key] == 0 || statusSeq[key] < observed.Seq {
			mirrors[at].Status = observed.Status
		}
		mirrors[at].Seq = max(mirrors[at].Seq, observed.Seq)
	}
	return mirrors, nil
}

func (p *closeProjection) nextCloseAction(ctx context.Context, tx pgx.Tx) error {
	at := len(p.actions) - 1
	action := p.actions[at]
	p.actions = p.actions[:at]
	if !action.leave {
		return p.judge(ctx, tx, action.key)
	}
	issue, err := p.Issue(ctx, tx, action.key)
	if err != nil || issue == nil || claim.IsTreeRoot(issue.Key, issue.Tree) {
		return err
	}
	// A checks close in a lingering tree does not leave. Every departure still judges ancestors.
	if action.checks {
		lingers, err := record.TreeLingers(ctx, p, tx, issue.Tree)
		if err != nil || lingers {
			return err
		}
	}
	members, err := p.TreeIssues(ctx, tx, issue.Tree)
	if err != nil {
		return err
	}
	above := record.Above(*issue, members)
	for _, ancestor := range slices.Backward(above) {
		p.actions = append(p.actions, closeAction{key: ancestor.Key})
	}
	return nil
}
