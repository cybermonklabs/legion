package record

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// AttestingStep is plan.StepAttests at the step's stored type: sign-off must not depend on itself.
func AttestingStep(step PlanStep) bool {
	return plan.StepAttests(plan.Step{Role: step.Role, Key: step.AgentKey}, step.Type)
}

// ImplementationInputs resolves needs through tasks that do not implement. Each implementation
// task occurs once, in plan order. An implementing task's own review reads its own diff, not its
// upstream tasks' diffs.
func (p *StoredPlan) ImplementationInputs(task string) []string {
	if p == nil {
		return nil
	}
	seen := map[string]bool{}
	inputs := map[string]bool{}
	var visit func(string)
	visit = func(id string) {
		if seen[id] {
			return
		}
		seen[id] = true
		if p.Implements(id) {
			inputs[id] = true
			return
		}
		if row, ok := p.TaskOf(id); ok {
			for _, need := range row.Needs {
				visit(need)
			}
		}
	}
	if row, ok := p.TaskOf(task); ok {
		for _, need := range row.Needs {
			visit(need)
		}
	}
	var result []string
	for _, row := range p.Tasks {
		if inputs[row.Task] {
			result = append(result, row.Task)
		}
	}
	return result
}

// AttestedInputs is the work this step reads: its own implementation, once the task's last step
// of the type implementation (StepOfPlace of the retro) is behind it, or the resolved needs of a
// task with no implementation. A testing or review step before that step, such as a deployment's
// critic before the implementer, reads no implementation of its task yet, whose passed head the
// last implementation step records, so it attests nothing. The immutable run flag is the only
// mode selector.
func (p *StoredPlan) AttestedInputs(task string, position int) []string {
	if p == nil || !p.TaskAttestations {
		return nil
	}
	step, ok := StepAt(p.Steps[task], TaskPlace{Kind: PlaceStep, Position: position})
	if !ok || !AttestingStep(step) {
		return nil
	}
	if p.Implements(task) {
		if last, _ := StepOfPlace(p.Steps[task], TaskPlace{Kind: PlaceRetro}); position < last.Position {
			return nil
		}
		return []string{task}
	}
	return p.ImplementationInputs(task)
}

// PlanAttesters is, for each task of p, the steps whose attested inputs hold it (AttestedInputs,
// the engine's own rule, asked of each step of each task), each its task and place, in the plan's
// order of tasks and steps: what Dispatch's check of a pull request requires attested of the task
// (PlanRecordTask.Attesters). Every task of p is a key, so a task no step attests has [] (none
// required), which is every task of a run whose task attestations are off. A nil plan answers nil.
func (p *StoredPlan) PlanAttesters() map[string][]PlanAttester {
	if p == nil {
		return nil
	}
	attesters := make(map[string][]PlanAttester, len(p.Tasks))
	for _, task := range p.Tasks {
		attesters[task.Task] = []PlanAttester{}
	}
	for _, task := range p.Tasks {
		for _, step := range p.Steps[task.Task] {
			for _, id := range p.AttestedInputs(task.Task, step.Position) {
				attesters[id] = append(attesters[id], PlanAttester{Task: task.Task, Place: step.Position})
			}
		}
	}
	return attesters
}

// JoinInputs snapshots both the direct needs and the implementation inputs carried through
// non-implementing needs. Empty heads are not usable join inputs.
func (p *StoredPlan) JoinInputs(task string) (map[string]string, bool) {
	row, ok := p.TaskOf(task)
	if !ok {
		return nil, false
	}
	inputs := make(map[string]string, len(row.Needs))
	for _, id := range slices.Concat(row.Needs, p.ImplementationInputs(task)) {
		need, ok := p.TaskOf(id)
		if !ok || !need.State.StepsPassed() || need.PassedHead == "" {
			return nil, false
		}
		inputs[id] = need.PassedHead
		if slices.Contains(row.Needs, id) && need.JoinedHead != "" && need.JoinedHead != need.PassedHead {
			inputs["work:"+id] = need.JoinedHead
		}
	}
	return inputs, true
}

// CompletionInputs keeps an implementing task's own work independent of later upstream
// repairs. Its active steps read its joined inputs: the snapshot that started that work, until
// an ancestry read of its passed head replaces them with the inputs that head was found to
// contain. A task that only attests must instead read the latest passed implementation inputs.
func (p *StoredPlan) CompletionInputs(task string, position int) (map[string]string, bool) {
	row, ok := p.TaskOf(task)
	if !ok {
		return nil, false
	}
	var inputs map[string]string
	if p.Implements(task) {
		inputs = maps.Clone(row.JoinedInputs)
		if inputs == nil {
			inputs = map[string]string{}
		}
		for key := range inputs {
			if strings.HasPrefix(key, "attestation:") || strings.HasPrefix(key, headReadPrefix) || strings.HasPrefix(key, readInputsPrefix) {
				delete(inputs, key)
			}
		}
	} else {
		var ready bool
		inputs, ready = p.JoinInputs(task)
		if !ready {
			return nil, false
		}
	}
	for _, id := range p.AttestedInputs(task, position) {
		input, _ := p.TaskOf(id)
		if input.PassedHead == "" || id != task && !input.State.StepsPassed() {
			return nil, false
		}
		inputs[id] = input.PassedHead
	}
	return inputs, true
}

const (
	headReadPrefix   = "head:"
	readInputsPrefix = "read:"
)

// HeadReadKey is the key of a task's joined inputs whose value is the head an ancestry read of the
// task's own head covered. Only that read writes it, so where it names the joined head, the joined
// inputs are that read's answer.
func HeadReadKey(task string) string { return headReadPrefix + task }

// ReadInputsKey is the key of a task's joined inputs whose value names, as ReadInputsDigest, the
// inputs that read compared. A read answers for those inputs alone: an input it never compared,
// one a later pass or attestation added, is unanswered rather than missing.
func ReadInputsKey(task string) string { return readInputsPrefix + task }

// ReadComparedKey is the key of a task's joined inputs whose value is the inputs the read named by
// ReadInputsKey compared, as ReadComparedValue encodes them, so the loader can name them whatever
// the inputs are when it loads (ReadCompared). It holds the read's prefix and a dot, which no task's
// slug holds, so it is the read key of no task, and every reader of joined inputs that leaves out
// the read's keys by that prefix (CompletionInputs, and a daemon that reads only the digest) leaves
// it out too.
func ReadComparedKey(task string) string { return readInputsPrefix + task + ".compared" }

// ReadInputsDigest names a read's compared inputs, the expected inputs of its task at its head, so
// the engine that keeps the read's answer and the outbox that makes the read agree on whether a
// standing read answers for the inputs the task needs now.
func ReadInputsDigest(inputs map[string]string) string {
	return fmt.Sprintf("%x", sha256.Sum256([]byte(ReadComparedValue(inputs))))
}

// ReadComparedValue is a read's compared inputs as ReadComparedKey holds them: their JSON, whose
// sha256 is their digest (ReadInputsDigest).
func ReadComparedValue(inputs map[string]string) string {
	// A map of strings always encodes, with its keys sorted, so equal inputs give one value.
	encoded, _ := json.Marshal(inputs)
	return string(encoded)
}

// ReadCompared is the inputs the read of task's own head that joined holds compared, known only
// where their digest is the read's (ReadInputsKey). A read with compared inputs beside its digest
// names them (ReadComparedKey). A digest-only read, whose answer holds the inputs the read found
// beside its own head and the digest, names the joined inputs without the keys of the own-head and
// read prefixes, where their digest is the read's: for a read that found every input it compared,
// those are exactly the inputs compared, and a set whose digest differs names none.
func ReadCompared(joined map[string]string, task string) (map[string]string, bool) {
	digest, ok := joined[ReadInputsKey(task)]
	if !ok {
		return nil, false
	}
	if value, ok := joined[ReadComparedKey(task)]; ok {
		var inputs map[string]string
		if err := json.Unmarshal([]byte(value), &inputs); err == nil && ReadInputsDigest(inputs) == digest {
			return inputs, true
		}
	}
	found := make(map[string]string, len(joined))
	for key, head := range joined {
		if !strings.HasPrefix(key, headReadPrefix) && !strings.HasPrefix(key, readInputsPrefix) {
			found[key] = head
		}
	}
	if ReadInputsDigest(found) == digest {
		return found, true
	}
	return nil, false
}

// ReadAnswered is the joined inputs the engine writes for the answer of task's own-head read: the
// answer's inputs, with beside them the digest of the inputs the read compared (ReadInputsKey) and
// those inputs themselves (ReadComparedKey). The Lean copy's answeredTask (Fact.lean) writes the same
// keys, which leancopy's TestReadAnswerAgreesWithTheCopy checks.
func ReadAnswered(answer map[string]string, task string, compared map[string]string) map[string]string {
	joined := make(map[string]string, len(answer)+2)
	maps.Copy(joined, answer)
	joined[ReadInputsKey(task)] = ReadInputsDigest(compared)
	joined[ReadComparedKey(task)] = ReadComparedValue(compared)
	return joined
}

// ReadInputs is what an ancestry read of task's own head compares with it: the inputs its join
// takes now and the heads at which its inputs were attested (NeededAttestationHeads). It is not
// ready while an input is running.
func (p *StoredPlan) ReadInputs(task string, evidence []Attestation) (map[string]string, bool) {
	inputs, ready := p.JoinInputs(task)
	if !ready {
		return nil, false
	}
	maps.Copy(inputs, p.NeededAttestationHeads(task, evidence))
	return inputs, true
}

// ReadStands is whether an ancestry read of task's own current head stands for the inputs task
// needs now: the read covered the joined head (HeadReadKey), and compared ReadInputs as they are
// (ReadInputsKey). Only that read says which inputs the head contains: a pass carries its join's
// inputs to its new head unread, and a merge at that head proves where the branch stood, not what
// it holds. An input added after the read, by a later pass of an input or a later attestation, is
// one it never compared.
func (p *StoredPlan) ReadStands(task PlanTask, evidence []Attestation) bool {
	inputs, ready := p.ReadInputs(task.Task, evidence)
	return ready && task.JoinedHead != "" && task.JoinedInputs[HeadReadKey(task.Task)] == task.JoinedHead &&
		task.JoinedInputs[ReadInputsKey(task.Task)] == ReadInputsDigest(inputs)
}

// Attestation is the independent evidence of one step about one implementation input. "read"
// is a reviewer's completed read, not an approval. Only the round's approval changes it to pass.
// A new entry or join attempt supersedes that step's earlier report, not another input's report.
type Attestation struct {
	Issue      string
	Generation uint64
	Task       string
	Attester   string
	Position   int
	Entry      int64
	Attempt    int
	SourceHead string
	ReadHead   string
	Verdict    string
	Report     string
}

// NeededAttestationHeads is the second ancestry fence: the needing task's own head must hold
// the heads at which its inputs were attested, not merely their implementation SHAs. Only an
// attester that does not read task counts: task's own step, and a task that needs task directly or
// through another task, read task's head itself, so task's head can never hold theirs.
func (p *StoredPlan) NeededAttestationHeads(task string, evidence []Attestation) map[string]string {
	heads := map[string]string{}
	inputs := p.ImplementationInputs(task)
	for _, a := range evidence {
		if !slices.Contains(inputs, a.Task) || a.Verdict != "pass" || p.reads(a.Attester, task) {
			continue
		}
		input, ok := p.TaskOf(a.Task)
		if !ok || input.PassedHead != a.SourceHead {
			continue
		}
		heads[fmt.Sprintf("attestation:%s:%s:%d", a.Task, a.Attester, a.Position)] = a.ReadHead
	}
	return heads
}

// reads is whether task from reads the head of task to: from is to, or from needs to directly or
// through another task.
func (p *StoredPlan) reads(from, to string) bool {
	seen := map[string]bool{}
	var visit func(string) bool
	visit = func(id string) bool {
		if id == to {
			return true
		}
		if seen[id] {
			return false
		}
		seen[id] = true
		row, ok := p.TaskOf(id)
		return ok && slices.ContainsFunc(row.Needs, visit)
	}
	return visit(from)
}

// SetPassedHead records the implementation pass before a phase-row clear can erase its SHA.
func (s *Postgres) SetPassedHead(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string) error {
	if head == "" {
		return fmt.Errorf("record the passed head of task %s of %s: no commit", task, issue)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set passed_head = $4 where issue = $1 and generation = $2 and task = $3`, issue, int64(generation), task, head)
	if err != nil {
		return fmt.Errorf("record the passed head of task %s of %s: %w", task, issue, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record the passed head of task %s of %s: the plan holds no such task", task, issue)
	}
	noteRecordWrite(ctx)
	return nil
}

// TaskBase is the base of task id's pull request, the branch a read of its base ancestry reads:
// the base its own pull request records (own, Store.PullRequestRowOfTask, the pull request the
// workflow core's loader gives the task), where the record holds that pull request with a base, since
// a pull request can target another base than the plan gives it and GitHub moves it with no new
// head; else the base the plan gives it (BaseOf).
func (p StoredPlan) TaskBase(issue Issue, id string, own *PullRequest) (string, error) {
	if own != nil && own.Base != "" {
		return own.Base, nil
	}
	return p.BaseOf(issue, id)
}

// ReadTaskBase is TaskBase of task with its own pull request read from store.
func ReadTaskBase(ctx context.Context, tx pgx.Tx, store Store, issue Issue, plan *StoredPlan, task PlanTask) (string, error) {
	own, err := store.PullRequestRowOfTask(ctx, tx, task.ID)
	if err != nil {
		return "", err
	}
	return plan.TaskBase(issue, task.Task, own)
}

// HeldOnBase says whether t's base ancestry answer counts: a read found that base, the branch of
// repo t's pull request targets now (TaskBase), holds t's passed head. An answer of another branch
// or repository, or of an earlier passed head, counts for nothing.
func (t PlanTask) HeldOnBase(repo, base string) bool {
	return t.PassedHead != "" && t.PassedHeadOnBase == t.PassedHead &&
		strings.EqualFold(t.PassedHeadOnBaseRepo, repo) && t.PassedHeadOnBaseBranch == base
}

// PassedHeadHeldOnBase is HeldOnBase of task at the base the record gives it now (ReadTaskBase): R7's
// second way to main, as the workflow core's loader, the engine and a push of a base each read it.
// A task with no answer for its passed head reads no pull request.
func PassedHeadHeldOnBase(ctx context.Context, tx pgx.Tx, store Store, issue Issue, plan *StoredPlan, task PlanTask) (bool, error) {
	if task.PassedHead == "" || task.PassedHeadOnBase != task.PassedHead {
		return false, nil
	}
	base, err := ReadTaskBase(ctx, tx, store, issue, plan, task)
	if err != nil {
		return false, err
	}
	return task.HeldOnBase(issue.Repo, base), nil
}

// IsSHA1CommitID says whether id is a full SHA-1 commit id, 40 lower-case hex digits: the form a
// defect's head takes (store migration 20261201223437_done_by_checks), which a failure of work on
// main records from the passed head the base holds. Only such a passed head is read on its base:
// GitHub's compare reads an abbreviated id or a branch's name as the commit it names, and an answer
// of that commit is no answer of the name.
func IsSHA1CommitID(id string) bool {
	return len(id) == 40 && strings.Trim(id, "0123456789abcdef") == ""
}

// BaseAncestry is one answer of a read of a task's base: whether Branch of Repo, at the commit Tip,
// holds Head, the task's passed head, as read at the task's epoch Epoch (PlanTask.BaseAncestryEpoch).
type BaseAncestry struct {
	Head, Repo, Branch, Tip string
	Epoch                   int64
	Held                    bool
}

// RecordBaseAncestry records answer, of task's base. A held answer becomes the task's answer, bound
// to its repository, branch and commit; an answer that the base does not hold the head clears the
// answer the task holds. Neither is recorded where the task passed at another head meanwhile, or
// where an event since the read began moved the task's epoch on (SupersedeBaseAncestry,
// ClearTaskBaseAncestry, ClearIssueBaseAncestry, and the issue's return to the workflow,
// readBasesAgain): the answer may be of a commit its branch no longer stands at. It answers whether
// it wrote. A cleared answer names the issue among the writes (IssuesWritten), as a clear does.
func (s *Postgres) RecordBaseAncestry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string, answer BaseAncestry) (bool, error) {
	describe := fmt.Sprintf("record base ancestry of task %s of %s", task, issue)
	if answer.Head == "" {
		return false, fmt.Errorf("%s: no passed head", describe)
	}
	statement := `update plan_tasks set passed_head_on_base = '', passed_head_on_base_repo = '', passed_head_on_base_branch = '',
		passed_head_on_base_tip = ''
		where issue = $1 and generation = $2 and task = $3 and passed_head = $4 and base_ancestry_epoch = $5 and passed_head_on_base <> ''`
	args := []any{issue, int64(generation), task, answer.Head, answer.Epoch}
	if answer.Held {
		if answer.Repo == "" || answer.Branch == "" || answer.Tip == "" {
			return false, fmt.Errorf("%s: the answer that the base holds %s names no repository, branch or commit it was read of", describe, answer.Head)
		}
		statement = `update plan_tasks set passed_head_on_base = $4, passed_head_on_base_repo = $6, passed_head_on_base_branch = $7,
			passed_head_on_base_tip = $8
			where issue = $1 and generation = $2 and task = $3 and passed_head = $4 and base_ancestry_epoch = $5
			and (passed_head_on_base, passed_head_on_base_repo, passed_head_on_base_branch, passed_head_on_base_tip) is distinct from ($4, $6, $7, $8)`
		args = append(args, answer.Repo, answer.Branch, answer.Tip)
	}
	tag, err := tx.Exec(ctx, statement, args...)
	if err != nil {
		return false, fmt.Errorf("%s: %w", describe, err)
	}
	noteRowsWritten(ctx, tag)
	if !answer.Held && tag.RowsAffected() > 0 {
		noteIssueWrite(ctx, issue)
	}
	return tag.RowsAffected() != 0, nil
}

// IssuesWithBaseHeadsOn is each issue of project in repos with a passed head whose base may be
// branch, or whose base ancestry answer is of branch: the issue's default branch, the branch of a
// need of that task, the task's own join branch, the base a pull request of the issue records
// (TaskBase), or the branch the answer is bound to. It is a superset of the issues whose answers a
// push of branch can change, so a push reads the plan only of an issue its branch may be a base of.
func (s *Postgres) IssuesWithBaseHeadsOn(ctx context.Context, tx pgx.Tx, project string, repos []string, branch string) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct i.key from issues i
		join plan_tasks t on t.issue = i.key and t.generation = i.generation
		where i.project = $1 and lower(i.repo) = any($2) and t.passed_head <> ''
		and (i.default_branch = $3
			or t.passed_head_on_base_branch = $3
			or coalesce(nullif(t.branch, ''), $4::text || i.key) || $5::text = $3
			or exists (select 1 from plan_tasks n where n.issue = i.key and n.generation = i.generation and n.task = any(t.needs)
				and coalesce(nullif(n.branch, ''), $4::text || i.key) = $3)
			or exists (select 1 from pull_requests p where p.issue = i.key and p.base = $3))
		order by i.key`, project, repos, branch, claim.IssueBranch(""), claim.JoinBranchSuffix)
	if err != nil {
		return nil, fmt.Errorf("read issues with passed heads read on %s: %w", branch, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

// SupersedeBaseAncestry moves task's base ancestry epoch on and keeps its answer: a push moved the
// branch the answer is read on, so a read begun before it may answer for a commit the branch no
// longer stands at, and records nothing (RecordBaseAncestry). A fast-forward keeps every commit the
// branch held, so the answer stands until the read the push asks for finds the head gone.
func (s *Postgres) SupersedeBaseAncestry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) error {
	tag, err := tx.Exec(ctx, `update plan_tasks set base_ancestry_epoch = base_ancestry_epoch + 1
		where issue = $1 and generation = $2 and task = $3`, issue, int64(generation), task)
	if err != nil {
		return fmt.Errorf("supersede the base ancestry reads of task %s of %s: %w", task, issue, err)
	}
	noteRowsWritten(ctx, tag)
	return nil
}

// ClearTaskBaseAncestry clears task's base ancestry answer and moves its epoch on: the branch the
// answer is of is the task's base no longer, or GitHub deleted it.
func (s *Postgres) ClearTaskBaseAncestry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) error {
	return clearBaseAncestry(ctx, tx, issue, fmt.Sprintf("clear base ancestry of task %s of %s", task, issue),
		`t.issue = $1 and t.generation = $2 and t.task = $3`, issue, int64(generation), task)
}

// ClearIssueBaseAncestry is ClearTaskBaseAncestry of every task of issue: its repository changed.
func (s *Postgres) ClearIssueBaseAncestry(ctx context.Context, tx pgx.Tx, issue string) error {
	return clearBaseAncestry(ctx, tx, issue, fmt.Sprintf("clear base ancestry of %s", issue), `t.issue = $1`, issue)
}

// clearBaseAncestry clears the base ancestry answer of each plan_tasks row t that matches, a
// condition over args, and moves each row's epoch on, so a read begun before it records nothing
// (RecordBaseAncestry). A clear that removed an answer names issue among the writes
// (IssuesWritten), since the workflow core reads it; one that only moved an epoch names nothing.
func clearBaseAncestry(ctx context.Context, tx pgx.Tx, issue, describe, matches string, args ...any) error {
	rows, err := tx.Query(ctx, `update plan_tasks t set passed_head_on_base = '', passed_head_on_base_repo = '',
		passed_head_on_base_branch = '', passed_head_on_base_tip = '', base_ancestry_epoch = t.base_ancestry_epoch + 1
		from plan_tasks o where o.issue = t.issue and o.generation = t.generation and o.task = t.task and `+matches+`
		returning o.passed_head_on_base <> ''`, args...)
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	cleared, err := pgx.CollectRows(rows, pgx.RowTo[bool])
	if err != nil {
		return fmt.Errorf("%s: %w", describe, err)
	}
	if len(cleared) > 0 {
		noteRecordWrite(ctx)
	}
	if slices.Contains(cleared, true) {
		noteIssueWrite(ctx, issue)
	}
	return nil
}

// SetJoinedHeads records a trusted join or coverage at the frozen last-own-pass head, never request metadata.
func (s *Postgres) SetJoinedHeads(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string, inputs map[string]string) error {
	if inputs == nil {
		inputs = map[string]string{}
	}
	encoded, err := json.Marshal(inputs)
	if err != nil {
		return err
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set joined_head = $4, joined_inputs = $5 where issue = $1 and generation = $2 and task = $3`, issue, int64(generation), task, head, encoded)
	if err != nil {
		return fmt.Errorf("record the joined heads of task %s of %s: %w", task, issue, err)
	}
	if tag.RowsAffected() != 1 {
		return fmt.Errorf("record the joined heads of task %s of %s: the plan holds no such task", task, issue)
	}
	noteRecordWrite(ctx)
	return nil
}

// PutAttestation writes one attestation into task_attestations, replacing the row of its key only
// with an attempt and entry not below the row's, and queues its write onto Dispatch
// (AttestationRecord) in tx where the row changed, so Dispatch holds what the daemon holds.
func (s *Postgres) PutAttestation(ctx context.Context, tx pgx.Tx, a Attestation) error {
	if a.SourceHead == "" || a.ReadHead == "" || a.Position < 1 || (a.Verdict != "pass" && a.Verdict != "fail" && a.Verdict != "read") {
		return fmt.Errorf("record attestation of task %s by %s: missing head, step or verdict", a.Task, a.Attester)
	}
	tag, err := tx.Exec(ctx, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11)
		on conflict (issue, generation, task, attester, position) do update set entry = excluded.entry,
		attempt = excluded.attempt, source_head = excluded.source_head, read_head = excluded.read_head,
		verdict = excluded.verdict, report = excluded.report
		where (excluded.attempt, excluded.entry) >= (task_attestations.attempt, task_attestations.entry)`,
		a.Issue, int64(a.Generation), a.Task, a.Attester, a.Position, a.Entry, a.Attempt, a.SourceHead, a.ReadHead, a.Verdict, a.Report)
	if err != nil {
		return fmt.Errorf("record attestation of task %s by %s step %d: %w", a.Task, a.Attester, a.Position, err)
	}
	noteRecordWrite(ctx)
	if tag.RowsAffected() == 0 {
		return nil
	}
	return s.queueAttestationRecord(ctx, tx, a)
}

// queueAttestationRecord queues the write of attestation a onto Dispatch in tx (AttestationRecord),
// due at tx's own time, naming the attesting run's step record: the run of a's attester at its
// place whose start raised a's entry, the record its start kept (step_starts.record), of a's
// generation or the latest earlier one that holds such a run. A carried attestation (CarryPlan) is
// of a generation its run was not started in, so the earlier generations are read too, the latest
// first; entry numbers count per issue and role, so the run of another role at the same place in
// another generation could hold the same entry, and the latest generation's run wins over it. A
// row for which no such run is found names no step ("") and is queued all the same: its
// publication ends it with the line that says Dispatch does not hold that attestation
// (internal/daemon's publishAttestationRecord), rather than the attester's completion failing on
// a record of history.
func (s *Postgres) queueAttestationRecord(ctx context.Context, tx pgx.Tx, a Attestation) error {
	var due time.Time
	var step string
	err := tx.QueryRow(ctx, `select now(), coalesce((select record->>'id' from step_starts
		where issue = $1 and task = $2 and kind = $3 and place = $4 and entry = $5 and generation <= $6
		order by generation desc, starts desc limit 1), '')`, a.Issue, a.Attester, PlaceStep, a.Position, a.Entry, int64(a.Generation)).Scan(&due, &step)
	if err != nil {
		return fmt.Errorf("read the run of the attestation of task %s by %s step %d of %s: %w", a.Task, a.Attester, a.Position, a.Issue, err)
	}
	payload := AttestationRecord{
		Generation: a.Generation, Task: a.Task, Attester: a.Attester, Place: a.Position, Step: step, Entry: a.Entry,
		Attempt: a.Attempt, SourceHead: a.SourceHead, ReadHead: a.ReadHead, Verdict: a.Verdict, Report: a.Report,
	}
	row, err := NewOutboxRow(a.Issue, payload, due.UTC())
	if err != nil {
		return fmt.Errorf("queue the attestation of task %s by %s step %d of %s: %w", a.Task, a.Attester, a.Position, a.Issue, err)
	}
	return s.Enqueue(ctx, tx, row)
}

// QueueOpenAttestations queues the write onto Dispatch (queueAttestationRecord) of each attestation
// an open issue of project holds at its current generation, an issue whose phase is not done, that
// no queued attestation_record row of the same key already writes, and answers how many it queued.
// The boot runs it (workflowRuntime.openUncountedRuns): an earlier release wrote task_attestations
// and queued no record, and this release queues one only on a change of a row (PutAttestation) or
// a carry (CarryPlan), so without it such an attestation would reach Dispatch only when its step
// ran again. A key whose row is still queued gets nothing more: that row goes out before any later
// one of the key (outboxInOrder). A key whose rows have gone is queued again at each boot, which
// Dispatch takes as the fact it holds and appends nothing for.
func (s *Postgres) QueueOpenAttestations(ctx context.Context, tx pgx.Tx, project string) (int, error) {
	rows, err := tx.Query(ctx, `select a.issue, a.generation, a.task, a.attester, a.position, a.entry, a.attempt,
			a.source_head, a.read_head, a.verdict, a.report
		from task_attestations a join issues i on i.key = a.issue and i.generation = a.generation
		where i.project = $1 and i.phase <> 'done'
			and not exists (select 1 from outbox o where o.kind = $2 and o.issue = a.issue
				and (o.payload->>'generation')::bigint = a.generation and o.payload->>'task' = a.task
				and o.payload->>'attester' = a.attester and (o.payload->>'place')::int = a.position)
		order by a.issue, a.generation, a.task, a.attester, a.position`, project, string(OutboxKindAttestationRecord))
	if err != nil {
		return 0, fmt.Errorf("read the attestations of %s's open runs: %w", project, err)
	}
	open, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (Attestation, error) {
		var a Attestation
		var generation int64
		err := row.Scan(&a.Issue, &generation, &a.Task, &a.Attester, &a.Position, &a.Entry, &a.Attempt, &a.SourceHead, &a.ReadHead, &a.Verdict, &a.Report)
		a.Generation = uint64(generation)
		return a, err
	})
	if err != nil {
		return 0, fmt.Errorf("read the attestations of %s's open runs: %w", project, err)
	}
	for _, a := range open {
		if err := s.queueAttestationRecord(ctx, tx, a); err != nil {
			return 0, err
		}
	}
	return len(open), nil
}

func (s *Postgres) Attestations(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]Attestation, error) {
	rows, err := tx.Query(ctx, `select task, attester, position, entry, attempt, source_head, read_head, verdict, report
		from task_attestations where issue = $1 and generation = $2 order by task, attester, position`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("read attestations of %s run %d: %w", issue, generation, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Attestation, error) {
		a := Attestation{Issue: issue, Generation: generation}
		err := row.Scan(&a.Task, &a.Attester, &a.Position, &a.Entry, &a.Attempt, &a.SourceHead, &a.ReadHead, &a.Verdict, &a.Report)
		return a, err
	})
}

func (s *Postgres) TaskAttestationReadQueued(ctx context.Context, tx pgx.Tx, issue string, read TaskBranch) (bool, error) {
	var queued bool
	err := tx.QueryRow(ctx, `select exists (select 1 from outbox where issue = $1 and kind = 'task_branch'
		and payload->>'readAttestations' = 'true' and (payload->>'generation')::bigint = $2
		and payload->>'task' = $3 and (payload->>'attempt')::int = $4
		and (payload->>'attestationPosition')::int = $5 and coalesce((payload->>'attestationEntry')::bigint, 0) = $6)`,
		issue, int64(read.Generation), read.Task, read.Attempt, read.AttestationPosition, read.AttestationEntry).Scan(&queued)
	if err != nil {
		return false, fmt.Errorf("read whether the attestation read of task %s of %s is queued: %w", read.Task, issue, err)
	}
	return queued, nil
}
