package workflow

import (
	"context"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/ghrepo"
	"github.com/sjawhar/legion/daemon/internal/phase"
	"github.com/sjawhar/legion/daemon/internal/record"
)

func (e *Engine) deliveryOfRun(ctx context.Context, tx pgx.Tx, issue record.Issue, snapshot record.Merge, takenLinked *record.PullRequest) error {
	run, err := e.store.OpenFlowRunOf(ctx, tx, issue)
	if err != nil || run == nil {
		return err
	}
	judge := func(verdict, reason string) {
		e.logOnCommit(ctx, "flow: delivery judged", "issue", issue.Key, "run", run.ID,
			"pull_request", prName(snapshot.Repo, snapshot.Number), "verdict", verdict, "reason", reason)
	}
	if run.DeliveredAt != nil {
		judge("not-delivered", "run-already-delivered")
		return nil
	}
	selected, err := e.store.MergeRunPullRequestRows(ctx, tx, issue.Key)
	if err != nil {
		return err
	}
	var pr *record.PullRequest
	for i := range selected {
		if selected[i].Number == snapshot.Number && e.sameRepository(selected[i].Repo, snapshot.Repo) {
			pr = &selected[i]
			break
		}
	}
	linked := len(selected) == 0 && takenLinked != nil
	if linked {
		pr = takenLinked
	}
	if !record.IssueMerged(pr) || pr.Number != snapshot.Number || !e.sameRepository(pr.Repo, snapshot.Repo) {
		judge("not-delivered", "not-the-merging-tasks-own-merge")
		return nil
	}
	retro, err := e.store.RunRetro(ctx, tx, issue.Key, issue.Generation)
	if err != nil {
		return err
	}
	var ofRun bool
	if linked {
		ofRun = madeInRun(pr, false, issue, retro)
	} else {
		ofRun = ownMergeOfRun(pr, issue, retro)
	}
	if !ofRun {
		judge("not-delivered", "workflow-does-not-attribute-merge-to-run")
		return nil
	}
	otherRepo := ""
	if partner, renamed := e.cfg.RepositoryRenames.Partner(pr.Repo); renamed {
		otherRepo = partner.String()
	}
	legacyPull := *pr
	legacyPull.MergeSHA = ""
	legacy, observedInRun, err := e.store.FlowMergeObservation(ctx, tx, issue.Project, legacyPull, run.BeganAt, otherRepo)
	if err != nil {
		return err
	}
	if legacy {
		judge("not-delivered", "merge-before-record")
		return nil
	}
	if pr.MergedAt.IsZero() && !observedInRun {
		judge("not-delivered", "undated-merge-not-first-observed-in-run")
		return nil
	}
	delivered, err := e.store.DeliverFlowRun(ctx, tx, run.ID, issue, legacyPull, e.now(), nil, otherRepo)
	if err != nil {
		return err
	}
	if delivered {
		if linked {
			judge("delivered", "workflow-took-linked-merge")
		} else {
			judge("delivered", "workflow-recorded-own-merge")
		}
	} else {
		judge("not-delivered", "pull-request-already-delivered")
	}
	return nil
}

// DeliverRunAtMerge credits the durable run that contained a protected merge.
// An undated snapshot can only offer its first observation to the open run.
// A run with more than one eligible pull in the snapshot gets no credit.
// A provider identity has one eligibility time even when the snapshot lists several spellings.
// An observation without IDs can corroborate a claim by spelling or protected merge commit.
// It cannot supply the provider identity or a competing credit in the same snapshot.
// Multiple unidentified observations of one protected merge remain ambiguous.
func (e *Engine) DeliverRunAtMerge(ctx context.Context, tx pgx.Tx, key string, pulls []record.PullRequest) error {
	issue, err := e.store.Issue(ctx, tx, key)
	if err != nil || issue == nil {
		return err
	}
	seenAt := e.now()
	observationsByNumber := make(map[int][]record.PullRequest)
	for _, pr := range pulls {
		pr.Issue = key
		observationsByNumber[pr.Number] = append(observationsByNumber[pr.Number], pr)
		if err := e.store.ObserveFlowMerge(ctx, tx, issue.Project, pr, seenAt); err != nil {
			return err
		}
	}
	open, err := e.store.OpenFlowRunOf(ctx, tx, *issue)
	if err != nil {
		return err
	}
	type legacyMerge struct {
		number int
		commit string
	}
	type delivery struct {
		pull        record.PullRequest
		mergeAt     *time.Time
		otherRepos  []string
		legacyMerge legacyMerge
	}
	byRun := make(map[int64][]delivery)
	legacyObservations := make(map[legacyMerge]int)
	if open != nil && open.DeliveredAt == nil {
		byRun[open.ID] = nil
	}
	for _, group := range flowPullGroups(pulls) {
		pr, consistent := pullWithProviderMergeTime(group)
		if !consistent {
			continue
		}
		observations := observationsByNumber[pr.Number]
		otherRepos := flowCreditSpellings(pr, observations)
		if !pr.HasProviderIdentity() && len(otherRepos) != 0 {
			continue
		}
		aliases, err := e.flowDatedAliases(ctx, tx, issue.Project, pr, observations)
		if err != nil {
			return err
		}
		if len(aliases) > 0 {
			timed, consistent := pullWithProviderMergeTime(append([]record.PullRequest{pr}, aliases...))
			if !consistent {
				continue
			}
			pr.MergedAt = timed.MergedAt
			group = append(slices.Clone(group), aliases...)
		}
		pr.Issue = key
		run := open
		var mergeAt *time.Time
		if !pr.MergedAt.IsZero() {
			mergeAt = &pr.MergedAt
			run, err = e.store.FlowRunAt(ctx, tx, *issue, *mergeAt)
			if err != nil {
				return err
			}
		}
		if run == nil || run.DeliveredAt != nil {
			continue
		}
		stands := true
		for _, spelling := range group {
			spelling.Issue, spelling.MergedAt = key, pr.MergedAt
			eligible, err := e.mergeOfRun(ctx, tx, *issue, *run, spelling)
			if err != nil {
				return err
			}
			if !eligible {
				stands = false
				break
			}
		}
		if stands {
			otherRepos = append(otherRepos, e.renamePartner(pr.Repo))
			credited, err := e.store.FlowPullCredited(ctx, tx, *issue, pr, otherRepos...)
			if err != nil {
				return err
			}
			if credited {
				continue
			}
			d := delivery{pull: pr, mergeAt: mergeAt, otherRepos: otherRepos}
			if !pr.HasProviderIdentity() && pr.MergeSHA != "" {
				d.legacyMerge = legacyMerge{number: pr.Number, commit: strings.ToLower(pr.MergeSHA)}
				legacyObservations[d.legacyMerge]++
			}
			byRun[run.ID] = append(byRun[run.ID], d)
		}
	}
	for _, id := range slices.Sorted(maps.Keys(byRun)) {
		choices := byRun[id]
		if len(choices) != 1 {
			e.logOnCommit(ctx, "flow: delivery judged", "issue", key, "run", id, "pull_requests_of_run", len(choices),
				"verdict", "not-delivered", "reason", "dispatch-snapshot-no-single-merge-of-run")
			continue
		}
		d := choices[0]
		if legacyObservations[d.legacyMerge] > 1 {
			e.logOnCommit(ctx, "flow: delivery judged", "issue", key, "run", id,
				"pull_request", prName(d.pull.Repo, d.pull.Number), "verdict", "not-delivered", "reason", "dispatch-snapshot-ambiguous-merge")
			continue
		}
		delivered, err := e.store.DeliverFlowRun(ctx, tx, id, *issue, d.pull, seenAt, d.mergeAt, d.otherRepos...)
		if err != nil {
			return err
		}
		if delivered {
			e.logOnCommit(ctx, "flow: delivery judged", "issue", key, "run", id,
				"pull_request", prName(d.pull.Repo, d.pull.Number), "verdict", "delivered", "reason", "dispatch-snapshot-protected-merge")
		}
	}
	return nil
}

func flowCreditSpellings(pull record.PullRequest, observations []record.PullRequest) []string {
	var spellings []string
	for _, observation := range observations {
		if pull.HasProviderIdentity() == observation.HasProviderIdentity() {
			continue
		}
		if pull.MergeSHA != "" && observation.MergeSHA != "" {
			if !strings.EqualFold(pull.MergeSHA, observation.MergeSHA) {
				continue
			}
		} else if !strings.EqualFold(pull.Repo, observation.Repo) {
			continue
		}
		spellings = append(spellings, observation.Repo)
	}
	return spellings
}

// An unidentified date can place a known pull only when the recorded
// observations for its verified merge contain no different provider pair.
func (e *Engine) flowDatedAliases(ctx context.Context, tx pgx.Tx, project string, pull record.PullRequest, observations []record.PullRequest) ([]record.PullRequest, error) {
	if !pull.HasProviderIdentity() || pull.MergeSHA == "" {
		return nil, nil
	}
	var aliases []record.PullRequest
	for _, observation := range observations {
		if !observation.HasProviderIdentity() && !observation.MergedAt.IsZero() && strings.EqualFold(pull.MergeSHA, observation.MergeSHA) {
			aliases = append(aliases, observation)
		}
	}
	if len(aliases) == 0 {
		return nil, nil
	}
	other, err := e.store.FlowMergeHasOtherProvider(ctx, tx, project, pull)
	if other || err != nil {
		return nil, err
	}
	return aliases, nil
}

func flowPullGroups(pulls []record.PullRequest) [][]record.PullRequest {
	byIdentity := make(map[[2]int64]int)
	var groups [][]record.PullRequest
	for _, pull := range pulls {
		if pull.HasProviderIdentity() {
			identity := [2]int64{pull.RepositoryID, pull.PullID}
			if i, found := byIdentity[identity]; found {
				groups[i] = append(groups[i], pull)
				continue
			}
			byIdentity[identity] = len(groups)
		}
		groups = append(groups, []record.PullRequest{pull})
	}
	return groups
}

func pullWithProviderMergeTime(group []record.PullRequest) (record.PullRequest, bool) {
	pull := group[0]
	mergeSHA := pull.MergeSHA
	for _, alias := range group[1:] {
		if mergeSHA == "" {
			mergeSHA = alias.MergeSHA
		} else if alias.MergeSHA != "" && !strings.EqualFold(mergeSHA, alias.MergeSHA) {
			return record.PullRequest{}, false
		}
		if alias.MergedAt.IsZero() {
			continue
		}
		if pull.MergedAt.IsZero() {
			pull = alias
		} else if !pull.MergedAt.Equal(alias.MergedAt) {
			return record.PullRequest{}, false
		}
	}
	pull.MergeSHA = mergeSHA
	return pull, true
}

// mergeOfRun reports whether pr, which Dispatch's snapshot of issue shows merged, can be the delivery of
// run. A dated merge must belong to the run's lifetime. An undated merge must first
// have been seen in that run. Both exclude legacy merges that predate the flow
// record. The daemon must hold pr as issue's: its link names no other issue and was not
// refused as a fork's or another issue's, and no GitHub-era row of it names another issue.
func (e *Engine) mergeOfRun(ctx context.Context, tx pgx.Tx, issue record.Issue, run record.FlowRun, pr record.PullRequest) (bool, error) {
	legacy, observedInRun, err := e.store.FlowMergeObservation(ctx, tx, issue.Project, pr, run.BeganAt, e.renamePartner(pr.Repo))
	if err != nil || legacy || pr.MergedAt.IsZero() && !observedInRun {
		return false, err
	}
	link, err := ghrepo.Under(e.cfg.RepositoryRenames, pr.Repo, func(name string) (*record.PullRequestLink, error) {
		return e.store.PullRequestLinkOf(ctx, tx, name, pr.Number)
	})
	if err != nil || link != nil && (link.Issue != issue.Key || link.Refused.OutOfSet()) {
		return false, err
	}
	row, err := linkedRow(ctx, e.store, e.cfg.RepositoryRenames, tx, pr.Repo, pr.Number)
	return err == nil && (row == nil || row.Issue == issue.Key), err
}

// renamePartner is the other name of repo where the configuration renames it, else "".
func (e *Engine) renamePartner(repo string) string {
	if partner, renamed := e.cfg.RepositoryRenames.Partner(repo); renamed {
		return partner.String()
	}
	return ""
}

// CloseDelivered queues the close of an issue that Dispatch shows delivered with its checks passed, unless a status write of it still waits.
func (e *Engine) CloseDelivered(ctx context.Context, tx pgx.Tx, key, status string) error {
	if _, waiting, err := e.store.OutboxWaiting(ctx, tx, key, record.OutboxKindDispatchStatus); err != nil || waiting {
		return err
	}
	issue := record.Issue{Key: key, Generation: 1}
	stored, err := e.store.Issue(ctx, tx, key)
	if err != nil {
		return err
	}
	if stored != nil {
		issue = *stored
	}
	// status is Dispatch's own status in the snapshot. The close request names it as the status it
	// closes over, where e.status reads Dispatch's status, not the workflow's.
	issue.DispatchStatus = status
	return e.status(ctx, tx, issue, phase.Done, "")
}
