package delivery

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/dispatchwire/report"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/legionkit"

	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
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
	awaiting          bool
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
	return g.S.Deps.GitHub.JoinedComponentPreserved(ctx, token, owner, name, base, input, head)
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
	candidate, err := g.S.Deps.GitHub.ProtectedMergeCandidate(ctx, token, owner, name, number, base, head)
	if err != nil {
		return "", err
	}
	if candidate != head {
		if joinedHead != head {
			scopes = []workflowstore.JoinedContentScope{{Base: base, Commit: head}}
		}
		for _, scope := range scopes {
			holds, err := g.S.Deps.GitHub.JoinedComponentPreserved(ctx, token, owner, name, scope.Base, scope.Commit, candidate)
			if err != nil || !holds {
				return "", err
			}
		}
	}
	tree, err := g.S.Deps.GitHub.CommitTree(ctx, token, owner, name, candidate)
	if err == nil && commitid.Zero(tree) {
		return "", fmt.Errorf("the protected merge candidate of %s#%d has a zero root tree", repo, number)
	}
	return tree, err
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
		if !errors.Is(err, errEvidenceOwnersChanged) && !docs.IsTransactionSchemaChanged(err) {
			return answer, err
		}
	}
	var none T
	return none, core.ErrReportStale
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
		return nil, core.ErrReportStale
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
	ctx = g.S.Deps.WorkflowContext(store.WithBackgroundPass(ctx))
	_, err := restartOnNewOwners(func() (struct{}, error) {
		return struct{}{}, g.settleJoinedTaskMergesOnce(ctx, issue)
	})
	return err
}

// settleJoinedTaskMergesOnce settles each stored pull request of issue on its repository's default
// branch. The base of a gate read is the merge window's base_sha of the repository, and, for a
// repository that the window does not read, the head of its default branch that GitHub answers
// now, which readJoinedBaseTip records first as the newest commit of that branch that Dispatch
// knows: recordTaskCarry, confirmJoinedApproval and the workflow's open-pull carry read
// (store.RecordedDefaultBranchTip) compare a carry with it, as they compare one with base_sha
// inside the window. No push of that branch reaches Dispatch, so a carry there stands at the head
// that a settle read last until a later settle reads another.
func (g *GateReader) settleJoinedTaskMergesOnce(ctx context.Context, issue string) error {
	type candidate struct {
		repo, head, base, branch string
		number                   int
		outside                  bool
		readAt                   time.Time
	}
	rows, err := g.S.Deps.Store.Pool.Query(ctx, `
		select h.repo, h.head_sha, coalesce(r.base_sha, ''), h.base_ref, h.number, r.repo is null, clock_timestamp()
		from pull_request_heads h
		left join merge_window_repositories r on r.repo = lower(h.repo)
		left join repository_default_branches b on b.repo = lower(h.repo)
		where h.issue_key = $1 and h.state in ('open', 'merged') and h.attribution_complete
		  and (r.repo is not null and r.default_branch = h.base_ref or r.repo is null and b.default_branch = h.base_ref)
		  and exists (select from workflow_task_attempt_inputs i where i.issue_key = $1)
		order by h.repo, h.number`, issue)
	if err != nil {
		return err
	}
	candidates, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (candidate, error) {
		var c candidate
		err := row.Scan(&c.repo, &c.head, &c.base, &c.branch, &c.number, &c.outside, &c.readAt)
		return c, err
	})
	if err != nil || len(candidates) == 0 {
		return err
	}
	snapshot, err := (&Server{Server: g.S}).ReadIssueWorkflow(ctx, issue)
	if err != nil {
		return err
	}
	w := snapshot.TaskWorkflow
	if !w.Open || !w.Plan.TaskForm() {
		return nil
	}
	openJoined := legionkit.HasJoinedMerge(w)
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
			!(w.NeedsJoinedCarry(source, pull) || w.HasJoinedApproval(pull, source.Report.ID) || w.AwaitsJoinedApproval(source, pull)) {
			continue
		}
		base := c.base
		if c.outside {
			if base, err = g.readJoinedBaseTip(ctx, c.repo, c.branch, c.readAt); err != nil {
				return err
			}
		}
		if _, err := g.ResultsAt(ctx, issue, c.head, c.repo, base, c.number); err != nil {
			return err
		}
	}
	return nil
}

// readJoinedBaseTip reads the head of branch, the default branch of repo, a repository that the
// merge window does not read, from GitHub, and records it as the newest commit of that branch that
// Dispatch knows (workflow_task_readiness_base_tips), unless a read that started after readAt, the
// start of this one, recorded another. It answers the head it read.
func (g *GateReader) readJoinedBaseTip(ctx context.Context, repo, branch string, readAt time.Time) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return "", fmt.Errorf("read the default branch's head: %q is not a repository", repo)
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return "", err
	}
	tip, err := g.S.Deps.GitHub.Branch(ctx, token, owner, name, branch)
	if err != nil {
		return "", err
	}
	if !commitid.Valid(tip) {
		return "", fmt.Errorf("GitHub answered %q as the head of %s's %s, which is not a commit", tip, repo, branch)
	}
	_, err = g.S.Deps.Store.Pool.Exec(ctx, `
		insert into workflow_task_readiness_base_tips as held (repo, base_ref, sha, observed_at)
		values (lower($1), $2, $3, $4)
		on conflict (repo, base_ref) do update set sha = excluded.sha, observed_at = excluded.observed_at
		where held.observed_at < excluded.observed_at`, repo, branch, tip, readAt)
	return tip, err
}

// settleMergedJoinedInputs proves, after the protected merge, the joined inputs that the merged
// pull request does not hold yet (workflowstore.TaskWorkflow.UnheldJoinedInputs): those of a join
// the gate never approved, and those the gate carried only while a check waited for its decider
// (awaitsManualResults), which proves no joined input. It reads each input's passed commit against
// the protected merge commit, the tree that landed, from the review base of that input's launch,
// with the joined read the gate uses (joinedHeadContains), so it needs no forward-merge read. The
// pull request's head is not enough: the landed tree can drop a file the head still holds. Only
// when the merge commit preserves every one of them does it record their carry at that merge
// commit, under the locks of the decision's owners, and the delivery stands. An input the merge
// commit lacks, or a merge commit that changed after the read, leaves the delivery held and records
// nothing. The read needs the input's commit inside the merge commit's history, so a squash merge,
// which holds none of the input commits, leaves the delivery held too.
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
	tx, err := g.S.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	held, err := lockMergeEvidence(ctx, tx, prior.Issue, prior.EvidenceBasis(pull.Repository, pull.Number, receipts))
	if err != nil {
		return err
	}
	current := held.Pull(pull.Repository, pull.Number)
	if current == nil || current.Head != pull.Head || current.Merge != landed {
		return core.ErrReportStale
	}
	if again := held.UnheldJoinedInputs(held.MergeProducer(pull.Repository, pull.Number), current); !slices.Equal(again, proofs) {
		return core.ErrReportStale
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
			on conflict (issue_key, repository, pull_request, base_ref, head_sha, receipt_id, base_sha) do nothing
			returning receipt_id
		)
		select (select count(*) from eligible), (select count(*) from recorded)`,
		held.Issue, receipts, current.Repository, current.Number, current.Base, current.Head, landed).Scan(&eligible, &recorded)
	if err != nil {
		return err
	}
	if eligible != len(receipts) {
		return core.ErrReportStale
	}
	if recorded == 0 {
		return tx.Commit(ctx)
	}
	return g.publishTaskCarry(ctx, tx, held, source.Task)
}

func (g *GateReader) recordTaskCarry(ctx context.Context, issue, repo string, number int, base, head string, evidence taskGateResult, admit bool) error {
	s := g.S
	tx, err := s.Begin(ctx)
	if err != nil {
		return err
	}
	defer tx.Rollback(ctx)
	decided := evidence.basis
	if evidence.snapshot == nil || decided.Pull.State != "open" || decided.Pull.Head != head || decided.Pull.Number != number ||
		!strings.EqualFold(decided.Pull.Repository, repo) || !strings.EqualFold(decided.Pull.HeadRepository, repo) {
		return core.ErrReportStale
	}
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
	// On the default branch the recorded base must still be the base the decision read: the merge
	// window's base_sha, or, for a repository the window does not read, the head of the default
	// branch that the joined settle read from GitHub and recorded (readJoinedBaseTip). Dispatch
	// records no tip of another base: the decision read it from its caller (the bot's judged head of
	// that branch), so only the stored head, base branch and state are compared there.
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
			left join merge_window_repositories b on b.repo = lower(p.repo)
			left join repository_default_branches d on d.repo = lower(p.repo)
			left join workflow_task_readiness_base_tips tip on tip.repo = lower(p.repo) and tip.base_ref = p.base_ref
			where r.issue_key = $1 and r.id = any($2::text[]::uuid[]) and r.state in ('accepted', 'applied') and r.task_decision = 'pass'
			  and not s.cancelled and p.attribution_complete and p.head_sha = $6
			  and (s.closed_at is null or not exists (
			      select from workflow_task_failure_rounds round
			      where round.issue_key = s.issue_key and round.merged_into is null and a.id = any(round.failed)
			  ))
			  and p.state = 'open' and p.base_ref = $7
			  and (b.repo is not null and (b.default_branch <> p.base_ref or b.base_sha = $5)
			    or b.repo is null and (d.default_branch <> p.base_ref or tip.sha = $5))
		), recorded as (
			insert into workflow_task_carried_heads (issue_key, receipt_id, repository, pull_request, base_ref, base_sha, head_sha, joined_scopes)
			select e.issue_key, e.receipt_id, e.repository, e.pull_request, e.base_ref, $5, e.head_sha,
			       case when e.receipt_id::text = $8 then $9::jsonb end from eligible e
			where (select count(*) from eligible) = cardinality($2::text[])
			on conflict (issue_key, repository, pull_request, base_ref, head_sha, receipt_id, base_sha)
			do update set joined_withdrawn = false, carry_kept = false,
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
		return core.ErrReportStale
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
	kept := false
	if evidence.awaiting {
		if kept, err = withdrawJoinedApprovalKeepingCarry(ctx, tx, issue, repo, number, decided.Pull.Base, base, head, evidence.sourceReceipt); err != nil {
			return err
		}
	}
	if recorded == 0 && !kept {
		return tx.Commit(ctx)
	}
	return g.publishTaskCarry(ctx, tx, held, evidence.sourceTask)
}

func (g *GateReader) publishTaskCarry(ctx context.Context, tx pgx.Tx, held *workflowstore.TaskWorkflow, task string) error {
	s := g.S
	if err := workflowstore.TaskReadinessChanged(ctx, tx, held.Plan, []string{task}); err != nil {
		return err
	}
	actor := model.Actor{Kind: "system", ID: "dispatch"}
	event, err := s.AppendEvent(ctx, tx, model.WorkflowTaskChanged.New(
		core.IssueOwner(held.Issue).Event(actor), actor, report.TaskChanged{Task: task}))
	if err != nil {
		return err
	}
	if err := tx.Commit(ctx); err != nil {
		return err
	}
	s.Publish(ctx, event)
	return nil
}
