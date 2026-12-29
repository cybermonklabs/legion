package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

type taskGateResult struct {
	accepted          bool
	missing           []workflowstore.MissingEvidence
	failing           []string
	evidenceHead      string
	sourceTask        string
	snapshot          *workflowstore.TaskWorkflow
	basis             workflowstore.MergeEvidenceBasis
	carried           []string
	verification      []string
	verificationBasis checkapply.VerificationBasis
	sourceReceipt     string
	forwardFrom       string
	joinedProof       *workflowstore.JoinedMergeProof
}

// taskMergeEvidence calls the one R24 decision, workflowstore's MergeEvidence, on the snapshot w and
// maps its answer (taskGateResultOf).
func (g *GateReader) taskMergeEvidence(ctx context.Context, w *workflowstore.TaskWorkflow, head, repo, base string, number int) (taskGateResult, error) {
	reads := taskMergeReads{g: g, issue: w.Issue, repo: repo, base: base, number: number}
	decided, err := w.MergeEvidence(ctx, reads, head, repo, base, number)
	return taskGateResultOf(w, decided), err
}

// taskGateResultOf maps the decision made on the snapshot w. It validates the decision's missing
// evidence first (ValidMissingEvidence): an item of a kind that is not declared, or one that lacks
// an ID its kind requires, reaches neither IssueResults nor Failing. Its invalid_evidence item
// stands in its place, so the gate fails. The failing words are the Failing view of that list.
func taskGateResultOf(w *workflowstore.TaskWorkflow, decided workflowstore.MergeEvidence) taskGateResult {
	missing := workflowstore.ValidMissingEvidence(decided.Missing)
	result := taskGateResult{missing: missing, failing: workflowstore.FailingNames(missing), evidenceHead: decided.Head}
	if decided.Producer == nil {
		return result
	}
	result.accepted, result.sourceTask, result.snapshot, result.basis = decided.Accepted, decided.Producer.Task, w, decided.Basis
	result.carried, result.sourceReceipt = decided.Carried, decided.Producer.Report.ID
	result.forwardFrom, result.joinedProof = decided.ForwardFrom, decided.JoinedProof
	return result
}

// taskMergeReads gives the merge evidence decision the GitHub and acceptance reads of one pull request.
type taskMergeReads struct {
	g                 *GateReader
	issue, repo, base string
	number            int
}

func (r taskMergeReads) Carries(ctx context.Context, from, head string) (bool, error) {
	return r.g.acceptanceCarries(ctx, r.issue, r.repo, r.base, []conflicts.ForwardMergePair{{From: from, To: head}})
}

func (r taskMergeReads) JoinedContains(ctx context.Context, base, joinedHead, commit string) (bool, error) {
	return r.g.joinedHeadContains(ctx, r.repo, base, joinedHead, commit)
}

func (r taskMergeReads) JoinedTree(ctx context.Context, head, joinedHead string, scopes []workflowstore.JoinedContentScope) (string, error) {
	return r.g.joinedMergeTree(ctx, r.repo, r.number, r.base, head, joinedHead, scopes)
}

func (g *GateReader) joinedHeadContains(ctx context.Context, repo, base, head, input string) (bool, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return false, fmt.Errorf("read the joined ancestry: %q is not a repository", repo)
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return false, err
	}
	return g.s.deps.GitHub.JoinedComponentPreserved(ctx, token, owner, name, base, input, head)
}

func (g *GateReader) joinedMergeTree(ctx context.Context, repo string, number int, base, head, joinedHead string, scopes []workflowstore.JoinedContentScope) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return "", fmt.Errorf("read the protected merge candidate: %q is not a repository", repo)
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return "", err
	}
	candidate, err := g.s.deps.GitHub.ProtectedMergeCandidate(ctx, token, owner, name, number, base, head)
	if err != nil {
		return "", err
	}
	if candidate != head {
		if joinedHead != head {
			scopes = []workflowstore.JoinedContentScope{{Base: base, Commit: head}}
		}
		for _, scope := range scopes {
			holds, err := g.s.deps.GitHub.JoinedComponentPreserved(ctx, token, owner, name, scope.Base, scope.Commit, candidate)
			if err != nil || !holds {
				return "", err
			}
		}
	}
	tree, err := g.s.deps.GitHub.CommitTree(ctx, token, owner, name, candidate)
	if err == nil && commitid.Zero(tree) {
		return "", fmt.Errorf("the protected merge candidate of %s#%d has a zero root tree", repo, number)
	}
	return tree, err
}

func hasJoinedMerge(w *workflowstore.TaskWorkflow) bool {
	if !w.Open || !w.Plan.TaskForm() {
		return false
	}
	return slices.ContainsFunc(w.Plan.Tasks, func(task workflowstore.PlanTask) bool {
		source := w.TaskResultAttempt(w.Slot(task.TaskKey()))
		return source != nil && workflowstore.PlanTask(source.Definition).ProducesWork() && w.SeparatelyMerges(task) &&
			!source.Delivered && len(w.MergeContributors(source)) > 1
	})
}

// errEvidenceOwnersChanged reports that the issues whose owners a write that depends on a merge
// evidence decision locks changed between the decision and the locks. The write took no row, and
// the caller decides again (restartOnNewOwners).
var errEvidenceOwnersChanged = errors.New("the owners of the merge evidence changed after the decision")

// maxEvidenceLockRounds bounds the rounds of restartOnNewOwners.
const maxEvidenceLockRounds = 3

// restartOnNewOwners runs round until it ends without errEvidenceOwnersChanged. Each round
// discovers again: it reads the snapshot and makes every remote read of the decision before it
// takes the locks, so it takes the new owner set. After maxEvidenceLockRounds rounds it refuses
// with errReportStale.
func restartOnNewOwners[T any](round func() (T, error)) (T, error) {
	for range maxEvidenceLockRounds {
		answer, err := round()
		if !errors.Is(err, errEvidenceOwnersChanged) {
			return answer, err
		}
	}
	var none T
	return none, errReportStale
}

// lockMergeEvidence takes, in one sorted store.LockOwners call, the lock of the issue's owner and
// of each owner that basis names (MergeEvidenceBasis.Owners): each issue that a deciding report
// depends on, such as a child whose ready result a parent's task uses. It then reads the issue's
// workflow from stored rows only, the other issues' results among them: no GitHub or other remote
// read runs under the locks, since the decision made them all before. It answers
// errEvidenceOwnersChanged when the held workflow names other owners for the deciding reports, and
// errReportStale when the held workflow no longer holds the basis (MergeEvidenceStands).
func lockMergeEvidence(ctx context.Context, tx pgx.Tx, issue string, basis workflowstore.MergeEvidenceBasis) (*workflowstore.TaskWorkflow, error) {
	owners := evidenceOwners(issue, basis.Owners)
	if err := store.LockOwners(ctx, tx, issueOwners(owners)...); err != nil {
		return nil, err
	}
	held, err := workflowstore.ReadTaskWorkflow(ctx, tx, issue)
	if err != nil {
		return nil, err
	}
	if !slices.Equal(evidenceOwners(issue, held.MergeEvidenceOwners(basis)), owners) {
		return nil, errEvidenceOwnersChanged
	}
	if !held.MergeEvidenceStands(basis) {
		return nil, errReportStale
	}
	return held, nil
}

// evidenceOwners is issue and owners, sorted and without repeats.
func evidenceOwners(issue string, owners []string) []string {
	all := append([]string{issue}, owners...)
	slices.Sort(all)
	return slices.Compact(all)
}

func issueOwners(keys []string) []store.Owner {
	owners := make([]store.Owner, len(keys))
	for i, key := range keys {
		owners[i] = store.IssueOwner(key)
	}
	return owners
}

// settleJoinedTaskMerges settles the joined merges of issue, again from a new snapshot when the
// owners of a decision's evidence changed (restartOnNewOwners).
func (g *GateReader) settleJoinedTaskMerges(ctx context.Context, issue string) error {
	_, err := restartOnNewOwners(func() (struct{}, error) {
		return struct{}{}, g.settleJoinedTaskMergesOnce(ctx, issue)
	})
	return err
}

func (g *GateReader) settleJoinedTaskMergesOnce(ctx context.Context, issue string) error {
	type candidate struct {
		repo, head, base string
		number           int
	}
	rows, err := g.s.deps.Store.Pool.Query(ctx, `
		select h.repo, h.head_sha, b.base_sha as base, h.number
		from pull_request_heads h
		join merge_window_repositories b on b.repo = lower(h.repo) and b.default_branch = h.base_ref
		where h.issue_key = $1 and h.state in ('open', 'merged') and h.attribution_complete
		  and exists (select from workflow_task_attempt_inputs i where i.issue_key = $1 and not i.attests)
		order by h.repo, h.number`, issue)
	if err != nil {
		return err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.repo, &c.head, &c.base, &c.number)
		return c, err
	})
	if err != nil || len(candidates) == 0 {
		return err
	}
	snapshot, err := g.s.readIssueWorkflow(ctx, issue)
	if err != nil {
		return err
	}
	w := snapshot.TaskWorkflow
	if !w.Open || !w.Plan.TaskForm() {
		return nil
	}
	openJoined := hasJoinedMerge(w)
	for _, c := range candidates {
		pull := w.Pull(c.repo, c.number)
		if pull == nil || pull.Head != c.head {
			continue
		}
		if pull.Protected {
			var source *workflowstore.TaskAttempt
			for i := range w.Attempts {
				attempt := &w.Attempts[i]
				if !workflowstore.PlanTask(attempt.Definition).ProducesWork() || !w.JoinedDeliveryOwed(pull, attempt.Report) {
					continue
				}
				if source != nil {
					source = nil
					break
				}
				source = attempt
			}
			if source != nil {
				if err := g.settleLandedJoinedTask(ctx, w, pull, source); err != nil {
					return err
				}
			} else if err := g.settleMergedJoinedInputs(ctx, w, pull); err != nil {
				return err
			}
			continue
		}
		if !openJoined || pull.State != "open" {
			continue
		}
		source := w.MergeProducer(c.repo, c.number)
		if source == nil || !source.PassStands ||
			!(w.NeedsJoinedCarry(source, pull) || w.HasJoinedApproval(pull, source.Report.ID)) {
			continue
		}
		if _, err := g.ResultsAt(ctx, issue, c.head, c.repo, c.base, c.number); err != nil {
			return err
		}
	}
	return nil
}

// settleMergedJoinedInputs proves, after the protected merge, the joined inputs that the merged
// pull request does not hold yet (workflowstore.TaskWorkflow.UnheldJoinedInputs). It reads each
// input's passed commit against the protected merge commit, the tree that landed, from the review
// base of that input's launch, with the joined read the gate uses (joinedHeadContains), so it needs
// no forward-merge read. The pull request's head is not enough: the landed tree can drop a file the
// head still holds. Only when the merge commit preserves every one of them does it record their
// carry at that merge commit, under the locks of the decision's owners, and the delivery stands. An
// input the merge commit lacks, or a merge commit that changed after the read, leaves the delivery
// held and records nothing.
// settleMergedJoinedInputs proves, after the protected merge, the joined inputs that the merged
// pull request does not hold yet (workflowstore.TaskWorkflow.UnheldJoinedInputs). It reads each
// input's passed commit against the protected merge commit, the tree that landed, from the review
// base of that input's launch, with the joined read the gate uses (joinedHeadContains), so it needs
// no forward-merge read. The pull request's head is not enough: the landed tree can drop a file the
// head still holds. Only when the merge commit preserves every one of them does it record their
// carry at that merge commit, under the locks of the decision's owners, and the delivery stands. An
// input the merge commit lacks, or a merge commit that changed after the read, leaves the delivery
// held and records nothing.
func (g *GateReader) settleMergedJoinedInputs(ctx context.Context, prior *workflowstore.TaskWorkflow, pull *workflowstore.TaskPull) error {
	source := prior.MergeProducer(pull.Repository, pull.Number)
	proofs := prior.UnheldJoinedInputs(source, pull)
	if len(proofs) == 0 {
		return nil
	}
	landed := pull.Merge
	receipts := make([]string, len(proofs))
	for i, proof := range proofs {
		holds, err := g.joinedHeadContains(ctx, pull.Repository, proof.Base, landed, proof.Commit)
		if err != nil || !holds {
			return err
		}
		receipts[i] = proof.Receipt
	}
	tx, err := g.s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	if err := store.LockDeliveryEvidence(ctx, tx); err != nil {
		return err
	}
	held, err := lockMergeEvidence(ctx, tx, prior.Issue, prior.EvidenceBasis(pull.Repository, pull.Number, receipts))
	if err != nil {
		return err
	}
	current := held.Pull(pull.Repository, pull.Number)
	if current == nil || current.Head != pull.Head || current.Merge != landed {
		return errReportStale
	}
	if again := held.UnheldJoinedInputs(held.MergeProducer(pull.Repository, pull.Number), current); !slices.Equal(again, proofs) {
		return errReportStale
	}
	var eligible, recorded int
	err = tx.QueryRow(ctx, `
		with eligible as (
			select distinct r.issue_key, r.id as receipt_id, lower(p.repo) as repository, p.number as pull_request,
			       p.base_ref, p.head_sha, p.merge_commit_sha
			from workflow_run_reports r
			join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
			join workflow_task_slots s on s.issue_key = a.issue_key and s.task_key = a.task_key
			  and coalesce(s.attempt, s.result_attempt) = a.id
			join pull_request_heads p on p.issue_key = r.issue_key and lower(p.repo) = lower($3) and p.number = $4
			where r.issue_key = $1 and r.id = any($2::text[]::uuid[]) and r.state in ('accepted', 'applied')
			  and r.task_decision = 'pass' and not s.cancelled and p.attribution_complete and p.state = 'merged'
			  and p.base_ref = $5 and p.head_sha = $6 and p.merge_commit_sha = $7
		), recorded as (
			insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha)
			select e.issue_key, e.receipt_id, e.repository, e.pull_request, e.base_ref, e.merge_commit_sha, e.head_sha
			from eligible e
			where (select count(*) from eligible) = cardinality($2::text[])
			order by e.issue_key, e.repository, e.pull_request, e.base_ref, e.head_sha, e.receipt_id, e.merge_commit_sha
			on conflict (issue_key, repository, pull_request, base_ref, head_sha, receipt_id, base_sha) do nothing
			returning receipt_id
		)
		select (select count(*) from eligible), (select count(*) from recorded)`,
		held.Issue, receipts, current.Repository, current.Number, current.Base, current.Head, landed).Scan(&eligible, &recorded)
	if err != nil {
		return err
	}
	if eligible != len(receipts) {
		return errReportStale
	}
	if recorded == 0 {
		return tx.Commit(ctx)
	}
	return g.publishTaskCarry(ctx, tx, held, source.Task)
}

func (g *GateReader) recordTaskCarry(ctx context.Context, issue, repo string, number int, base, head string, evidence taskGateResult, admit bool) error {
	s := g.s
	tx, err := s.begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	decided := evidence.basis
	if evidence.snapshot == nil || decided.Pull.State != "open" || decided.Pull.Head != head || decided.Pull.Number != number ||
		!strings.EqualFold(decided.Pull.Repository, repo) || !strings.EqualFold(decided.Pull.HeadRepository, repo) {
		return errReportStale
	}
	if err := store.LockDeliveryEvidence(ctx, tx); err != nil {
		return err
	}
	// The decision read its snapshot and GitHub outside this transaction. Under the locks of the
	// issue and of each owner of a deciding report, lockMergeEvidence confirms that the stored rows
	// still hold all the decision was made from.
	// The decision read its snapshot and GitHub outside this transaction. Under the locks of the
	// issue and of each owner of a deciding report, lockMergeEvidence confirms that the stored rows
	// still hold all the decision was made from.
	held, err := lockMergeEvidence(ctx, tx, issue, decided)
	if err != nil {
		return err
	}
	pull := held.Pull(repo, number)
	source := held.Attempt(decided.Producer.Attempt)
	if !admit {
		return g.withdrawJoinedCarry(ctx, tx, held, pull, base, source)
	}
	var joined []byte
	if evidence.joinedProof != nil {
		joined, err = json.Marshal(evidence.joinedProof)
		if err != nil {
			return err
		}
	}
	var eligible, recorded int
	err = tx.QueryRow(ctx, `
		with eligible as (
			select a.issue_key, r.id as receipt_id, lower(p.repo) as repository, p.number as pull_request,
			       p.base_ref, p.head_sha
			from workflow_run_reports r
			join workflow_task_attempts a on a.issue_key = r.issue_key and a.id = r.run_id
			join workflow_task_slots s on s.issue_key = a.issue_key and s.task_key = a.task_key
			  and coalesce(s.attempt, s.result_attempt) = a.id
			join pull_request_heads p on p.issue_key = a.issue_key and lower(p.repo) = lower($3) and p.number = $4
			join merge_window_repositories b on b.repo = lower(p.repo) and b.default_branch = p.base_ref
			where r.issue_key = $1 and r.id = any($2::text[]::uuid[]) and r.state in ('accepted', 'applied') and r.task_decision = 'pass'
			  and not s.cancelled and p.attribution_complete and p.head_sha = $6
			  and (s.closed_at is null or not exists (
			      select from workflow_task_failure_rounds round
			      where round.issue_key = s.issue_key and round.merged_into is null and a.id = any(round.failed)
			  ))
			  and p.state = 'open' and b.base_sha = $5 and p.base_ref = $7
		), recorded as (
			insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha, joined_scopes)
			select e.issue_key, e.receipt_id, e.repository, e.pull_request, e.base_ref, $5, e.head_sha,
			       case when e.receipt_id::text = $8 then $9::jsonb end from eligible e
			where (select count(*) from eligible) = cardinality($2::text[])
			order by e.issue_key, e.repository, e.pull_request, e.base_ref, e.head_sha, e.receipt_id
			on conflict (issue_key, repository, pull_request, base_ref, head_sha, receipt_id, base_sha)
			do update set joined_withdrawn = false,
			              joined_scopes = coalesce(excluded.joined_scopes, workflow_task_carried_heads.joined_scopes)
			where (workflow_task_carried_heads.joined_scopes is null or excluded.joined_scopes is not null)
			  and (workflow_task_carried_heads.joined_withdrawn or
			       excluded.joined_scopes is distinct from workflow_task_carried_heads.joined_scopes)
			returning receipt_id
		)
		select (select count(*) from eligible), (select count(*) from recorded)`,
		issue, evidence.carried, repo, number, base, head, decided.Pull.Base, evidence.sourceReceipt, joined).Scan(&eligible, &recorded)
	if err != nil {
		return err
	}
	if eligible != len(evidence.carried) {
		return errReportStale
	}
	if evidence.joinedProof != nil {
		if err := recordJoinedApproval(ctx, tx, issue, repo, number, decided.Pull.Base, base, head, evidence); err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		return g.confirmJoinedApproval(ctx, issue, repo, number, decided.Pull.Base, base, head, evidence, recorded != 0)
	}
	if recorded == 0 {
		return tx.Commit(ctx)
	}
	return g.publishTaskCarry(ctx, tx, held, evidence.sourceTask)
}

func (g *GateReader) publishTaskCarry(ctx context.Context, tx pgx.Tx, held *workflowstore.TaskWorkflow, task string) error {
	s := g.s
	if err := workflowstore.TaskReadinessChanged(ctx, tx, held.Plan, []string{task}); err != nil {
		return err
	}
	event, err := s.appendEvent(ctx, tx, issueOwner(held.Issue).event(
		report.TaskChangedEvent, model.Actor{Kind: "system", ID: "dispatch"}, report.TaskChanged{Task: task}))
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.publish(ctx, event)
	return nil
}
