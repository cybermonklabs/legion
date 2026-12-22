package record

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/jackc/pgx/v5"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// AttestingStep excludes the owner's acceptance: sign-off must not depend on itself.
func AttestingStep(step PlanStep) bool {
	return step.Role != "acceptance" && !step.PlanAgent().Owner() && (step.Type == plan.TypeTesting || step.Type == plan.TypeReview)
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

// ReadInputsDigest names a read's compared inputs, the expected inputs of its task at its head, so
// the engine that keeps the read's answer and the outbox that makes the read agree on whether a
// standing read answers for the inputs the task needs now.
func ReadInputsDigest(inputs map[string]string) string {
	// A map of strings always encodes, with its keys sorted, so equal inputs give one digest.
	encoded, _ := json.Marshal(inputs)
	return fmt.Sprintf("%x", sha256.Sum256(encoded))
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
	// ReturnedFor is the receipt of what the return of this fail did, under the identity of the fail
	// it answers: the row's entry and join attempt as they stood then, the gap of the input the fail
	// names as it stood when the receipt was written (PlanTask.PassGap), and whether a return was
	// made (Receipt, "<entry>:<attempt>:returned:<gap>" or "<entry>:<attempt>:none:<gap>"). A reader
	// takes a receipt whose identity is not the row's and the input's gap now as no record, the
	// reading of a row that keeps none (ReturnedKnown false, a row a release before 20261222010428
	// wrote), which is the rule of that release (core/workflow's returnedFailure). Two writers leave
	// a receipt answering another fail: a daemon of the release before writes another entry, attempt
	// and report over a row and keeps the receipt as it stands; and its rejection returns the input
	// through that same row, which it never rewrites, raising the input's Pass alone (8ce98428
	// workflow/attestation.go:325, counted at 8ce98428 workflow/review.go:2229), which moves its
	// gap. A return this release makes, of any attester or of a restart, moves no gap. A row this
	// release writes with no receipt of its own keeps none.
	ReturnedFor   string
	ReturnedKnown bool
}

// Receipt is what an attestation's row keeps of the return of its fail: the entry and join attempt
// the fail was of, whether that fail returned the work it names, and the gap of that work as it
// stood then (PlanTask.PassGap), which only a write of Pass by a release before 20261222010428
// moves.
func Receipt(entry int64, attempt int, returned bool, gap int) string {
	answer := "none"
	if returned {
		answer = "returned"
	}
	return fmt.Sprintf("%d:%d:%s:%d", entry, attempt, answer, gap)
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

// SetPassedHeadOnBase discards an ancestry answer if the task passed at another head meanwhile.
func (s *Postgres) SetPassedHeadOnBase(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task, head string) (bool, error) {
	if head == "" {
		return false, fmt.Errorf("record base ancestry of task %s of %s: no passed head", task, issue)
	}
	tag, err := tx.Exec(ctx, `update plan_tasks set passed_head_on_base = $4
		where issue = $1 and generation = $2 and task = $3 and passed_head = $4 and passed_head_on_base <> $4`,
		issue, int64(generation), task, head)
	if err != nil {
		return false, fmt.Errorf("record base ancestry of task %s of %s: %w", task, issue, err)
	}
	noteRowsWritten(ctx, tag)
	return tag.RowsAffected() != 0, nil
}

// IssuesWithUnreadBaseHeads is each issue of project in repos with a passed head its base is not
// known to hold, where branch may be that base (StoredPlan.BaseOf): the issue's default branch, the
// branch of a need of that task, or the task's own join branch. It is a superset of the issues whose
// base is branch, so a push reads the plan only of an issue its branch may be the base of.
func (s *Postgres) IssuesWithUnreadBaseHeads(ctx context.Context, tx pgx.Tx, project string, repos []string, branch string) ([]string, error) {
	rows, err := tx.Query(ctx, `select distinct i.key from issues i
		join plan_tasks t on t.issue = i.key and t.generation = i.generation
		where i.project = $1 and lower(i.repo) = any($2)
		and t.passed_head <> '' and t.passed_head_on_base <> t.passed_head
		and (i.default_branch = $3
			or coalesce(nullif(t.branch, ''), $4::text || i.key) || $5::text = $3
			or exists (select 1 from plan_tasks n where n.issue = i.key and n.generation = i.generation and n.task = any(t.needs)
				and coalesce(nullif(n.branch, ''), $4::text || i.key) = $3))
		order by i.key`, project, repos, branch, claim.IssueBranch(""), claim.JoinBranchSuffix)
	if err != nil {
		return nil, fmt.Errorf("read issues with unread base ancestry on %s: %w", branch, err)
	}
	return pgx.CollectRows(rows, pgx.RowTo[string])
}

func (s *Postgres) ClearTaskBaseAncestry(ctx context.Context, tx pgx.Tx, issue string, generation uint64, task string) error {
	tag, err := tx.Exec(ctx, `update plan_tasks set passed_head_on_base = ''
		where issue = $1 and generation = $2 and task = $3 and passed_head_on_base <> ''`, issue, int64(generation), task)
	if err != nil {
		return fmt.Errorf("clear base ancestry of task %s of %s: %w", task, issue, err)
	}
	noteRowsWritten(ctx, tag)
	if tag.RowsAffected() > 0 {
		noteIssueWrite(ctx, issue)
	}
	return nil
}

func (s *Postgres) ClearIssueBaseAncestry(ctx context.Context, tx pgx.Tx, issue string) error {
	tag, err := tx.Exec(ctx, `update plan_tasks set passed_head_on_base = '' where issue = $1 and passed_head_on_base <> ''`, issue)
	if err != nil {
		return fmt.Errorf("clear base ancestry of %s: %w", issue, err)
	}
	noteRowsWritten(ctx, tag)
	if tag.RowsAffected() > 0 {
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

func (s *Postgres) PutAttestation(ctx context.Context, tx pgx.Tx, a Attestation) error {
	if a.SourceHead == "" || a.ReadHead == "" || a.Position < 1 || (a.Verdict != "pass" && a.Verdict != "fail" && a.Verdict != "read") {
		return fmt.Errorf("record attestation of task %s by %s: missing head, step or verdict", a.Task, a.Attester)
	}
	// The receipt is the writer's own: whoever decides what a fail's return did says so (Receipt,
	// Attestation.ReturnedFor), since only that writer knows the count of returns of the work the
	// fail names. A row written with no receipt keeps none (null, ReturnedKnown false), and a reader
	// takes it as the release before 20261222010428 did, where the fail evidence alone counts.
	_, err := tx.Exec(ctx, `insert into task_attestations (issue, generation, task, attester, position, entry, attempt, source_head, read_head, verdict, report, returned_for)
		values ($1,$2,$3,$4,$5,$6,$7,$8,$9,$10,$11,nullif($12, ''))
		on conflict (issue, generation, task, attester, position) do update set entry = excluded.entry,
		attempt = excluded.attempt, source_head = excluded.source_head, read_head = excluded.read_head,
		verdict = excluded.verdict, report = excluded.report, returned_for = excluded.returned_for
		where (excluded.attempt, excluded.entry) >= (task_attestations.attempt, task_attestations.entry)`,
		a.Issue, int64(a.Generation), a.Task, a.Attester, a.Position, a.Entry, a.Attempt, a.SourceHead, a.ReadHead, a.Verdict, a.Report, a.ReturnedFor)
	if err != nil {
		return fmt.Errorf("record attestation of task %s by %s step %d: %w", a.Task, a.Attester, a.Position, err)
	}
	noteRecordWrite(ctx)
	return nil
}

func (s *Postgres) Attestations(ctx context.Context, tx pgx.Tx, issue string, generation uint64) ([]Attestation, error) {
	rows, err := tx.Query(ctx, `select task, attester, position, entry, attempt, source_head, read_head, verdict, report,
		returned_for is not null, coalesce(returned_for, '')
		from task_attestations where issue = $1 and generation = $2 order by task, attester, position`, issue, int64(generation))
	if err != nil {
		return nil, fmt.Errorf("read attestations of %s run %d: %w", issue, generation, err)
	}
	return pgx.CollectRows(rows, func(row pgx.CollectableRow) (Attestation, error) {
		a := Attestation{Issue: issue, Generation: generation}
		err := row.Scan(&a.Task, &a.Attester, &a.Position, &a.Entry, &a.Attempt, &a.SourceHead, &a.ReadHead, &a.Verdict, &a.Report,
			&a.ReturnedKnown, &a.ReturnedFor)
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
