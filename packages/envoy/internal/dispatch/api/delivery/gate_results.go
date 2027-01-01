package delivery

import (
	"context"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/google/uuid"
	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/envoy/commitid"
	"github.com/sjawhar/envoy/internal/dispatch/api/apicode"
	"github.com/sjawhar/envoy/internal/dispatch/api/core"
	apiMoveCore "github.com/sjawhar/envoy/internal/dispatch/api/core"
	"github.com/sjawhar/envoy/internal/dispatch/api/core/checkkit"
	"github.com/sjawhar/envoy/internal/dispatch/checkapply"
	"github.com/sjawhar/envoy/internal/dispatch/delivery"
	"github.com/sjawhar/envoy/internal/dispatch/displaymodel"
	"github.com/sjawhar/envoy/internal/dispatch/docs"
	"github.com/sjawhar/envoy/internal/dispatch/mergebot"
	"github.com/sjawhar/envoy/internal/dispatch/mergewindow/conflicts"
	"github.com/sjawhar/envoy/internal/dispatch/model"
	"github.com/sjawhar/envoy/internal/dispatch/store"
	"github.com/sjawhar/envoy/internal/dispatch/workflowstore"
)

// GateReader reads Dispatch's readiness facts for a pull request: task or
// positional acceptance and the applicable Verification checks. It also records
// a proven forward-merge carry for a standing task receipt.
type GateReader struct {
	S          *apiMoveCore.Server `json:"-" dispatch:"private"`
	worker     *conflicts.Client
	contentsMu sync.Mutex
	contents   map[string]gateContentsToken
	faults     map[string]error
}

type gateContentsToken struct {
	value   string
	expires time.Time
}

// NewGateReader reads through deps and the same conflict worker that the window uses.
func NewGateReader(deps core.Deps, worker *conflicts.Client) *GateReader {
	return &GateReader{S: (&Server{Server: &core.Server{Deps: deps}}).Server, worker: worker}
}

// ResultsAt reads the issue's acceptance and the checks that apply to pull request number in repo
// at head, a full lowercase commit SHA. It uses the stored pull request heads to place checks,
// with the open heads in repo taken from the issue's explicit claims (gateOpenHeads), and fails an
// applicable check if the requested head is not the stored open head. A missing stored pull
// request is an error. The check answer is the results route's readIssueChecks at that exact
// head: a retracted pass, another head's pass or a pass whose check's words moved does not stand.
// Before the CI serving switch and after rollback, a check CI proves is answered at head from the
// listener's CI record of each of the issue's pull requests there, through the reader the
// check-state settler reads (readCIRecordedHead), by the one selection the results routes and the
// settler apply (readCIRecordsAt): a run of another App than the one the CI checks map gives the
// name proves nothing, and a name the map renames is read through its entry. A record that is
// missing, not whole, or lacks a needed suite's facts reads no pass (record_undecided), and the
// results stay read: a record gap is never read_failed at the gate, while a failed read of the
// bucket stays read_failed. The read writes one line with the listings and gets that
// cistore.ReadCount counts (ciRecordReadsCounted), where a check CI proves selected a head.
// After the switch it takes CI only from Dispatch's record at the requested head. Evidence the
// record cannot decide for the current activation fails the check without making the results
// unread. A failed evidence read makes the results unread. Neither mode lists check runs at GitHub
// for the gate.
// A pull request needs its own acceptance at head or across only merges of the base.
// For a Legion pull request, every owner acceptance step the newest plan names must pass too.
// A passing task-form result can record proof that the exact head carried the
// producer's receipt. With DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on, after a merge of the base
// (R41), Dispatch counts no result at an earlier head by itself: a check that holds no result at
// head fails until its decider records a new result or a carry (result-carries). Where only such
// checks fail at a head the producer did not report, it records the carry of the receipt with no
// joined approval (awaitsManualResults), so the merger gets its task and can decide. With the
// setting off, the gate counts the pass of a check that CI does not run at the head the producer
// reported for a merge of the base (carryManualChecks). Before writing, Dispatch rechecks standing
// under the locks of the issue and of each owner of a deciding report, and decides again from a
// new snapshot when that owner set changed (restartOnNewOwners). A block schema installed before
// that write commits makes Dispatch decide again.
// An error leaves the bot without results.
func (g *GateReader) ResultsAt(ctx context.Context, issueKey, head, repo, base string, number int) (mergebot.IssueResults, error) {
	ctx = g.S.Deps.WorkflowContext(store.WithBackgroundPass(ctx))
	return restartOnNewOwners(func() (mergebot.IssueResults, error) {
		return docs.UnderTransactionSchema(ctx, func(ctx context.Context) (mergebot.IssueResults, error) {
			return g.resultsAtOnce(ctx, issueKey, head, repo, base, number)
		})
	})
}

func (g *GateReader) resultsAtOnce(ctx context.Context, issueKey, head, repo, base string, number int) (mergebot.IssueResults, error) {
	if !commitid.Valid(head) {
		return mergebot.IssueResults{}, core.Errorf(apicode.InvalidQuery, "the head must be a commit of "+commitid.Words)
	}
	if err := checkkit.Of(g.S).RequireIssueExists(ctx, issueKey); err != nil {
		return mergebot.IssueResults{}, err
	}
	plan, err := workflowstore.NewestPlan(ctx, g.S.Deps.Store.Pool, issueKey)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	var workflow *workflowstore.TaskWorkflow
	if plan.TaskForm() {
		snapshot, err := (&Server{Server: g.S}).ReadIssueWorkflow(ctx, issueKey)
		if err != nil {
			return mergebot.IssueResults{}, err
		}
		workflow = snapshot.TaskWorkflow
	}
	counted, reads := ciRecordReadsCounted(ctx)
	gate := newCIGate(repo, number)
	body, _, err := Of(g.S).ReadIssueChecks(counted, issueKey, head, false, gate, nil)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	if gate.ListenerHeads > 0 {
		listings, gets := reads()
		g.S.Log().Info("dispatch: merge gate: read the listener's CI record at a head", "issue", issueKey, "repo", repo,
			"number", number, "head", head, "ci_heads", gate.ListenerHeads, "listings", listings, "gets", gets)
	}
	results, err := g.resultsOfChecks(ctx, issueKey, head, repo, base, number, body, gate.Heads, gate.CiOKAbsent, workflow)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	results.RecordKeys = gate.Records
	return results, nil
}

func (g *GateReader) resultsOfChecks(ctx context.Context, issueKey, head, repo, base string, number int, body checkkit.IssueCheckResults, claims *checkkit.GateOpenHeads, ciOKAbsent map[string]bool, workflow *workflowstore.TaskWorkflow) (mergebot.IssueResults, error) {
	row, err := g.storedGateHead(ctx, issueKey, repo, number, claims)
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	atHead := body.Checks
	var applicable []string
	var stale *mergebot.StaleHead
	known := false
	if slices.ContainsFunc(atHead, func(check displaymodel.CheckBlock) bool { return check.When == docs.CheckWhenBeforeMerge }) {
		known = row.Open && strings.EqualFold(row.HeadSHA, head)
		if !known {
			stale = &mergebot.StaleHead{Stored: row.HeadSHA, Asked: head}
		}
		applicable = checkapply.ChecksForPR(checkapply.DocOf(checkkit.CheckapplyChecks(atHead)), row.Repo, row.ApplicabilityBranch())
	}
	var taskResult taskGateResult
	if workflow != nil {
		taskResult, err = g.taskMergeEvidence(ctx, workflow, head, repo, base, number)
	} else {
		taskResult.accepted, err = g.acceptanceAt(ctx, issueKey, head, repo, base, number, row.HeadRef)
	}
	if err != nil {
		return mergebot.IssueResults{}, err
	}
	manualResults := g.S.Deps.ForwardMergeManualResults
	if !manualResults && known && taskResult.accepted && len(taskResult.failing) == 0 && taskResult.forwardFrom != "" {
		if err := g.carryManualChecks(ctx, issueKey, repo, base, head, taskResult.forwardFrom, atHead, applicable); err != nil {
			return mergebot.IssueResults{}, err
		}
	}
	results, unread := gateResultsOf(atHead, applicable, known, ciOKAbsent, repo)
	if manualResults {
		results.NoBranchNoResult = withoutManualChecks(atHead, results.NoBranchNoResult)
	}
	if len(results.NoBranchNoResult) > 0 {
		pullHeads, err := g.pullHeadsOf(ctx, row)
		if err != nil {
			return mergebot.IssueResults{}, err
		}
		results.NoBranchNoResult = withoutNewestFailures(atHead, results.NoBranchNoResult, pullHeads)
	}
	results.Failing = append(results.Failing, taskResult.failing...)
	results.MissingEvidence, results.EvidenceHead = taskResult.missing, taskResult.evidenceHead
	if failed := mergebot.WindowCheckFailuresAt(ctx, repo, head); len(failed) > 0 {
		for _, check := range atHead {
			if check.CI != nil && strings.EqualFold(check.CI.Repo, repo) && check.CI.Commit == head && slices.Contains(failed, check.CI.Run) {
				results.NotCompleted = slices.DeleteFunc(results.NotCompleted, func(id string) bool { return id == check.BlockID })
			}
		}
		results.NotCompletedRuns = slices.DeleteFunc(results.NotCompletedRuns, func(run string) bool { return slices.Contains(failed, run) })
	}
	for _, u := range unread {
		g.S.Log().Info("dispatch: merge gate: a read that failed decides a check, so the issue's results are not read",
			"issue", issueKey, "repo", repo, "number", number, "head", head, "check", u.Check, "read", gateReadAtHead, "cause", u.Cause())
	}
	if len(results.Failing) > 0 {
		results.StaleHead = stale
	}
	results.AcceptanceRequired, results.AcceptancePassed = true, taskResult.accepted
	if row.Open && row.HeadSHA == head && results.Read {
		admit := len(taskResult.carried) > 0 && results.AcceptancePassed && len(results.Failing) == 0
		priorApproval := taskResult.snapshot != nil && taskResult.sourceReceipt != "" &&
			taskResult.snapshot.HasJoinedApproval(taskResult.snapshot.Pull(repo, number), taskResult.sourceReceipt)
		if !admit && manualResults && awaitsManualResults(taskResult, head, atHead, applicable, results.Failing) {
			admit, taskResult.awaiting, taskResult.joinedProof = true, true, nil
		}
		if !admit && !priorApproval {
			return results, nil
		}
		if admit && taskResult.joinedProof != nil {
			taskResult.verificationBasis = checkapply.VerificationBasis{
				Artifact: body.VerificationArtifactID, Branch: row.ApplicabilityBranch(),
				Checks: checkapply.RequiredWordsFor(checkkit.CheckapplyChecks(atHead), applicable),
			}
			for _, check := range atHead {
				if check.When == docs.CheckWhenBeforeMerge && slices.Contains(applicable, check.BlockID) &&
					check.PassStands.Answer == model.PassStandsYes {
					for _, id := range check.PassStands.Results {
						if uuid.Validate(id) == nil {
							taskResult.verification = append(taskResult.verification, id)
						}
					}
				}
			}
		}
		if err := g.recordTaskCarry(ctx, issueKey, repo, number, base, head, taskResult, admit); err != nil {
			return mergebot.IssueResults{}, err
		}
	}
	return results, nil
}

func (g *GateReader) pullHeadsOf(ctx context.Context, row delivery.AttributedHead) (map[string]bool, error) {
	if err := g.faults["former heads"]; err != nil {
		return nil, err
	}
	rows, err := g.S.Deps.Store.Pool.Query(ctx, `select head_sha from pull_request_former_heads
		where lower(repo) = any(check_states_repo_spellings($1)) and number = $2`, row.RowRepo(), row.Number)
	if err != nil {
		return nil, fmt.Errorf("read the former heads of %s#%d: %w", row.RowRepo(), row.Number, err)
	}
	former, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return nil, fmt.Errorf("read the former heads of %s#%d: %w", row.RowRepo(), row.Number, err)
	}
	heads := map[string]bool{strings.ToLower(row.HeadSHA): true}
	for _, sha := range former {
		heads[strings.ToLower(sha)] = true
	}
	return heads, nil
}

// awaitsManualResults reports whether the decision carries the producer's receipt to head, a head
// the producer did not report, and every check that fails there is a before_merge check that CI
// does not prove and that holds no result at head. After a merge of the base, such a check needs a
// new result or a carry that its decider records (R41: the merger when it made the merge, else the
// tester, else the reviewer); Dispatch counts no earlier head's pass by itself. The carry of the
// receipt rests on its own proof (MergeEvidence: the acceptance carry and the conflict worker's
// read), and the merger's readiness needs it (pullHoldsReport), so the gate records it while the
// check waits, and the merger gets its task. That carry holds no joined approval, so the gate reads
// no tree for a joined delivery's inputs there: after a merge it proves the source's report only,
// and the inputs wait for the read of the merge commit (workflowstore.TaskWorkflow.UnheldJoinedInputs),
// which follows the input commits and so finds none in a squash merge.
// A joined approval recorded there before, when the check passed, is withdrawn and the carry kept
// (withdrawJoinedApprovalKeepingCarry). A failure, a check CI proves, or a missing task step is no
// such wait.
func awaitsManualResults(evidence taskGateResult, head string, checks []displaymodel.CheckBlock, applicable, failing []string) bool {
	if len(evidence.carried) == 0 || !evidence.accepted || len(failing) == 0 ||
		evidence.basis.Producer.Commit == "" || evidence.basis.Producer.Commit == head {
		return false
	}
	waiting := make(map[string]bool)
	for _, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge || !slices.Contains(applicable, check.BlockID) ||
			check.PassStands.Answer == model.PassStandsYes {
			continue
		}
		if check.CICheck != "" || check.PassStands.Answer != model.PassStandsNo ||
			check.PassStands.Reason != model.PassStandsReasonNoResult {
			return false
		}
		waiting[check.BlockID] = true
	}
	for _, name := range failing {
		if !waiting[name] {
			return false
		}
	}
	return true
}

func (g *GateReader) carryManualChecks(ctx context.Context, issue, repo, base, head, from string, checks []displaymodel.CheckBlock, applicable []string) error {
	missing := make(map[string]int)
	observed := make(map[string]bool)
	for i, check := range checks {
		if check.When != docs.CheckWhenBeforeMerge || check.CICheck != "" ||
			check.PassStands.Answer != model.PassStandsNo || check.PassStands.Reason != model.PassSubjectReasonNoResult ||
			!slices.Contains(applicable, check.BlockID) {
			continue
		}
		missing[check.BlockID] = i
		for _, result := range check.Results {
			if result.CommitSHA != head && commitid.Valid(result.CommitSHA) && result.Retracted == nil &&
				manualResultInRepository(check, result, repo) {
				observed[result.CommitSHA] = true
			}
		}
	}
	for prior := head; prior != from && len(missing) > 0 && len(observed) > 0; {
		if len(observed) == 1 && observed[from] {
			prior = from
		} else {
			var err error
			prior, err = g.forwardTaskParent(ctx, repo, base, prior)
			if err != nil {
				return err
			}
		}
		if !observed[prior] {
			continue
		}
		delete(observed, prior)
		previous, _, err := Of(g.S).ReadIssueChecks(ctx, issue, prior, false, &checkkit.CiGate{}, nil)
		if err != nil {
			return err
		}
		for _, old := range previous.Checks {
			i, needsCarry := missing[old.BlockID]
			if !needsCarry {
				continue
			}
			check := &checks[i]
			if old.ArtifactID != check.ArtifactID || old.Version != check.Version || old.SHA256 != check.SHA256 ||
				!slices.ContainsFunc(old.Results, func(result displaymodel.CheckResult) bool {
					return manualResultInRepository(old, result, repo) && slices.Contains(old.PassStands.Results, result.ID)
				}) {
				continue
			}
			check.PassStands = old.PassStands
			delete(missing, old.BlockID)
		}
	}
	return nil
}

func manualResultInRepository(check displaymodel.CheckBlock, result displaymodel.CheckResult, repo string) bool {
	resultRepo := check.Repo
	if result.CommitRepo != nil {
		resultRepo = *result.CommitRepo
	}
	return !result.CIAbsent && strings.EqualFold(resultRepo, repo)
}

func (g *GateReader) forwardTaskParent(ctx context.Context, repo, base, head string) (string, error) {
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return "", fmt.Errorf("read the forward parent: %q is not a repository", repo)
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return "", err
	}
	github := g.S.Deps.GitHub
	commit, err := github.GitCommit(ctx, token, owner, name, head)
	if err != nil {
		return "", err
	}
	if len(commit.Parents) != 2 {
		return "", fmt.Errorf("the forward merge %s in %s does not have two parents", head, repo)
	}
	if commit.Parents[0] == base {
		return commit.Parents[1], nil
	}
	if commit.Parents[1] == base {
		return commit.Parents[0], nil
	}
	var topic string
	for _, parent := range commit.Parents {
		common, err := github.MergeBase(ctx, token, owner, name, base, parent)
		if err != nil {
			return "", err
		}
		if common != parent {
			if topic != "" {
				return "", fmt.Errorf("neither parent of %s in %s is on the protected base", head, repo)
			}
			topic = parent
		}
	}
	if topic == "" {
		return "", fmt.Errorf("both parents of %s in %s are on the protected base", head, repo)
	}
	return topic, nil
}

func (g *GateReader) storedGateHead(ctx context.Context, issueKey, repo string, number int, claims *checkkit.GateOpenHeads) (delivery.AttributedHead, error) {
	heads, err := g.S.Deps.Attributor.HeadsAttributedTo(ctx, g.S.Deps.Store.Pool, issueKey, delivery.HeadAnswers{}, nil, nil)
	if err == nil {
		heads, err = claims.Heads(ctx, g.S, issueKey, heads)
	}
	if err == nil {
		err = g.faults["stored heads"]
	}
	if err != nil {
		return delivery.AttributedHead{}, err
	}
	for i := range heads {
		row := &heads[i]
		if row.Number == number && strings.EqualFold(row.RowRepo(), repo) {
			return *row, nil
		}
	}
	return delivery.AttributedHead{}, fmt.Errorf("read the stored head of %s#%d: %s holds no open or merged head of it", repo, number, issueKey)
}

func (g *GateReader) acceptanceAt(ctx context.Context, issueKey, head, repo, base string, number int, headBranch string) (bool, error) {
	q := g.S.Deps.Store.Pool
	step, found, err := workflowstore.AcceptanceForPR(ctx, q, issueKey, repo, number, headBranch)
	if err != nil || !found {
		return false, err
	}
	commit, accepted := workflowstore.AcceptedCommit(step)
	if !accepted {
		return false, nil
	}
	var pairs []conflicts.ForwardMergePair
	if commit != head {
		pairs = append(pairs, conflicts.ForwardMergePair{From: commit, To: head})
	}
	if !step.MadeByDaemon() {
		return g.acceptanceCarries(ctx, issueKey, repo, base, pairs)
	}
	steps, err := workflowstore.AcceptanceSteps(ctx, q, issueKey)
	if err != nil {
		return false, err
	}
	return g.daemonAcceptanceAt(ctx, issueKey, head, repo, base, steps, pairs)
}

func (g *GateReader) daemonAcceptanceAt(ctx context.Context, issueKey, head, repo, base string, steps []workflowstore.StepRead, pairs []conflicts.ForwardMergePair) (bool, error) {
	for _, planned := range steps {
		commit, accepted := workflowstore.AcceptedCommit(planned.Step)
		if !accepted {
			return false, nil
		}
		if pair := (conflicts.ForwardMergePair{From: commit, To: head}); commit != head && !slices.Contains(pairs, pair) {
			pairs = append(pairs, pair)
		}
	}
	return g.acceptanceCarries(ctx, issueKey, repo, base, pairs)
}

func (g *GateReader) acceptanceCarries(ctx context.Context, issueKey, repo, base string, pairs []conflicts.ForwardMergePair) (bool, error) {
	if len(pairs) == 0 {
		return true, nil
	}
	if g.worker == nil || !commitid.Valid(base) {
		return false, fmt.Errorf("read acceptance carry of %s: worker or base head is not known", issueKey)
	}
	owner, name, ok := strings.Cut(repo, "/")
	if !ok {
		return false, fmt.Errorf("read acceptance carry of %s: repository is not known", issueKey)
	}
	token, err := g.contentsToken(ctx, owner, name, repo)
	if err != nil {
		return false, err
	}
	response, err := g.worker.ForwardMerges(ctx, conflicts.ForwardMergeRequest{Repo: repo, FetchToken: token, Base: base, Pairs: pairs})
	if err != nil {
		return false, err
	}
	for i, answer := range response.Answers {
		if answer.Pair != pairs[i] || answer.Error != "" || answer.ConflictMerges == nil {
			return false, fmt.Errorf("read acceptance carry of %s: the worker left a pair unread", issueKey)
		}
		if !answer.BaseMergesOnly && !answer.ForwardMergeOnly {
			return false, nil
		}
	}
	return true, nil
}

func (g *GateReader) contentsToken(ctx context.Context, owner, name, repo string) (string, error) {
	g.contentsMu.Lock()
	cached := g.contents[repo]
	g.contentsMu.Unlock()
	if time.Now().Before(cached.expires.Add(-time.Minute)) {
		return cached.value, nil
	}
	value, expires, err := g.S.Deps.GitHub.RepositoryContentsToken(ctx, owner, name)
	if err != nil {
		return "", err
	}
	g.contentsMu.Lock()
	if g.contents == nil {
		g.contents = make(map[string]gateContentsToken)
	}
	g.contents[repo] = gateContentsToken{value: value, expires: expires}
	g.contentsMu.Unlock()
	return value, nil
}

func gateResultsOf(atHead []displaymodel.CheckBlock, applicable []string, known bool, ciOKAbsent map[string]bool, repo string) (mergebot.IssueResults, []GateUnread) {
	results := mergebot.IssueResults{Read: true}
	interim := !slices.ContainsFunc(atHead, namesBranches)
	var unread []GateUnread
	for _, check := range atHead {
		if check.When != docs.CheckWhenBeforeMerge || !slices.Contains(applicable, check.BlockID) {
			continue
		}
		results.DependsOnCI = results.DependsOnCI || restsOnCI(check)
		if !known {
			results.Failing = append(results.Failing, check.BlockID)
			continue
		}
		_, readable := checkapply.RepoScope(check.CIRepo)
		if Target, test, ok := docs.StagingTargetSelector(check.CICheck); ok {
			if readable {
				results.GroupTargets = append(results.GroupTargets, mergebot.GroupTargetCheck{
					ID: check.BlockID, Target: Target, Test: test,
				})
			} else {
				results.UnreadableCIRepo = append(results.UnreadableCIRepo, mergebot.UnreadableCIRepo{Check: check.BlockID, Value: check.CIRepo})
			}
			results.Failing = append(results.Failing, check.BlockID)
			continue
		}
		answer, reason := check.PassStands.Answer, check.PassStands.Reason
		if answer == model.PassStandsUnknown && reason == model.PassStandsReasonReadFailed {
			results.Read = false
			unread = append(unread, GateUnread{Check: check.BlockID, Block: check})
		}
		if answer == model.PassStandsUnknown && reason == checkkit.PassStandsReasonRecordUndecided {
			results.RecordUndecided = append(results.RecordUndecided, check.BlockID)
		}
		if answer != model.PassStandsYes {
			results.Failing = append(results.Failing, check.BlockID)
			if answer == model.PassStandsNo && reason == model.PassStandsReasonNoResult && check.CI != nil && check.CI.Case == delivery.CICaseNotCompleted {
				results.NotCompleted = append(results.NotCompleted, check.BlockID)
				if run := check.CI.Run; run != "" && strings.EqualFold(check.CI.Repo, repo) && !slices.Contains(results.NotCompletedRuns, run) {
					results.NotCompletedRuns = append(results.NotCompletedRuns, run)
				}
			}
			if !readable {
				results.UnreadableCIRepo = append(results.UnreadableCIRepo, mergebot.UnreadableCIRepo{Check: check.BlockID, Value: check.CIRepo})
			}
			if interim && readable && answer == model.PassStandsNo && reason == model.PassStandsReasonNoResult &&
				(check.CI == nil || check.CI.Case == checkkit.CiCaseAbsent && ciOKAbsent[check.BlockID]) {
				results.NoBranchNoResult = append(results.NoBranchNoResult, check.BlockID)
			}
		}
	}
	return results, unread
}

func restsOnCI(check displaymodel.CheckBlock) bool {
	return checkkit.ValidCICheck(check, slices.ContainsFunc(check.Results, func(result displaymodel.CheckResult) bool {
		return !result.CIAbsent && !strings.HasPrefix(result.ID, core.CiResultIDPrefix)
	}))
}

const gateReadAtHead = "at head"

func namesBranches(check displaymodel.CheckBlock) bool {
	return len(check.Branches) > 0
}

// withoutManualChecks drops from the interim waiver (NoBranchNoResult) each check that CI does
// not run. With DISPATCH_FORWARD_MERGE_MANUAL_RESULTS on, a merge of the base leaves such a check
// with no result at the merge commit until its decider records a result or a carry there (R41),
// so the waiver would let that head merge undecided: the setting ends the waiver for these checks.
// A CI check whose ci-ok run proves no check keeps its waiver; the setting does not change how CI
// results count.
func withoutManualChecks(checks []displaymodel.CheckBlock, waived []string) []string {
	return slices.DeleteFunc(slices.Clone(waived), func(id string) bool {
		at := slices.IndexFunc(checks, func(check displaymodel.CheckBlock) bool { return check.BlockID == id })
		return at >= 0 && checks[at].CI == nil
	})
}

func withoutNewestFailures(checks []displaymodel.CheckBlock, waived []string, pullHeads map[string]bool) []string {
	return slices.DeleteFunc(slices.Clone(waived), func(id string) bool {
		at := slices.IndexFunc(checks, func(check displaymodel.CheckBlock) bool { return check.BlockID == id })
		return at >= 0 && newestResultFailed(checks[at], pullHeads)
	})
}

func newestResultFailed(check displaymodel.CheckBlock, pullHeads map[string]bool) bool {
	var newest *displaymodel.CheckResult
	for i := range check.Results {
		result := &check.Results[i]
		if result.Retracted != nil || result.NotCounted != "" || !pullHeads[strings.ToLower(result.CommitSHA)] {
			continue
		}
		if newest == nil || result.OrderTime().After(newest.OrderTime()) ||
			result.OrderTime().Equal(newest.OrderTime()) && result.ID > newest.ID {
			newest = result
		}
	}
	return newest != nil && newest.Verdict == "fail"
}

type GateUnread struct {
	Check string                  `json:"-" dispatch:"private"`
	Block displaymodel.CheckBlock `json:"-" dispatch:"private"`
}

func (u GateUnread) Cause() string {
	var causes []string
	subjects := u.Block.PassStands.Subjects
	for _, subject := range subjects {
		if subject.Reason != model.PassSubjectReasonReadFailed {
			continue
		}
		pull := "no pull request"
		if subject.Basis.PullRequest != nil {
			pull = fmt.Sprintf("#%d", *subject.Basis.PullRequest)
		}
		cause := fmt.Sprintf("subject %s %s at %s", subject.Basis.Kind, pull, subject.Basis.Commit)
		if subject.CI != nil {
			cause += fmt.Sprintf(": ci %s %s", subject.CI.Case, subject.CI.Detail)
		}
		causes = append(causes, cause)
	}
	if ci := u.Block.CI; ci != nil && ci.Case == string(checkkit.CiCaseReadFailed) {
		causes = append(causes, fmt.Sprintf("ci %s at %s: %s", ci.Case, ci.Commit, ci.Detail))
	}
	for _, result := range u.Block.Results {
		if stands := result.CommitStands; stands != nil && stands.Reason == model.ReasonReadFailed {
			causes = append(causes, fmt.Sprintf("result %s: its commit's place %s", result.ID, stands.Reason))
		}
	}
	if len(causes) == 0 {
		return "no failed read named"
	}
	return strings.Join(causes, "; ")
}
