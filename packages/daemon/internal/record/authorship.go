package record

import (
	"cmp"
	"crypto/sha256"
	"encoding/binary"
	"encoding/hex"
	"slices"

	"github.com/sjawhar/legion/daemon/internal/claim"
	"github.com/sjawhar/legion/daemon/internal/plan"
)

// AuthorshipVerdict is whether a claim authored work an attesting step judges, or whether that
// cannot yet be decided. ReadNeeded asks for comparisons, not for a fresh agent by itself.
type AuthorshipVerdict string

const (
	AuthorshipNotAuthor   AuthorshipVerdict = "not_author"
	AuthorshipAuthor      AuthorshipVerdict = "author"
	AuthorshipUndecidable AuthorshipVerdict = "undecidable"
	AuthorshipReadNeeded  AuthorshipVerdict = "read_needed"
)

// AuthorshipResult keeps a verdict and its short reason together for a log line and a record.
type AuthorshipResult struct {
	Verdict AuthorshipVerdict
	Reason  string
}

// AuthorshipDefaultBase marks the default-branch commit read for this decision. Every comparison
// with this marker must use that same commit id, not a branch name that can move between reads.
const AuthorshipDefaultBase = ""

// AuthorshipRead asks for the commits Head holds that Base lacks. A zero Run marks a judged head;
// otherwise it names an implementation run, and Own says that run stores the candidate claim.
// An empty Base is AuthorshipDefaultBase, including the range of a task's first implementation run.
type AuthorshipRead struct {
	Base string
	Head string
	Run  StepRef
	Own  bool
}

// AuthorshipAnswer is one comparison's commit ids and GitHub's ahead_by, or its failed read.
// Answers keep the order of the reads ScreenAuthorship returned.
type AuthorshipAnswer struct {
	Commits []string
	AheadBy int
	Err     error
}

// ScreenAuthorship applies the root's fresh-attester rule (R24): a claim authored a judged change
// when a commit in it lies in one of that claim's implementation runs. The judged change is each
// supplied head minus the default-branch commit read for the decision. A run's range is its end
// minus its start, or minus that same default-branch commit when the start is empty. The relevant
// tasks are AttestedInputs and every implementing task they build on through needs.
//
// Only a step run whose stored role matches the current plan's implementation step at its place
// counts; a retro, a merge and a place the plan lacks do not. An empty stored role at an
// implementation place is unknown. No such run of the claim means no authorship and no reads;
// an unknown role or a missing end of one of its runs means undecidable and no reads. Otherwise
// the reads are every judged head, followed by every ended implementation range of those tasks,
// of every claim, in input order. DecideAuthorship requires every read to succeed and be complete,
// and every judged commit to lie in a recorded range, before deciding whether any is the claim's.
// Neither function reads a store or GitHub, or chooses the heads a step judges.
func ScreenAuthorship(p *StoredPlan, task string, position int, candidate claim.Token, runs []Run, heads []string) (AuthorshipResult, []AuthorshipRead) {
	tasks := authorshipTasks(p, task, position)
	ranImplementation := false
	for i := range runs {
		run := &runs[i]
		if !tasks[run.Ref.Task().String()] || run.Claim != candidate {
			continue
		}
		implementation, unknownRole := authorshipImplementation(p, run)
		if unknownRole {
			return AuthorshipResult{AuthorshipUndecidable, "implementation place has no stored run role"}, nil
		}
		if !implementation {
			continue
		}
		ranImplementation = true
		if run.EndCommit == "" {
			return AuthorshipResult{AuthorshipUndecidable, "implementation run has no end commit"}, nil
		}
	}
	if !ranImplementation {
		return AuthorshipResult{AuthorshipNotAuthor, "claim ran no implementation of the attested tasks"}, nil
	}
	var reads []AuthorshipRead
	for _, head := range heads {
		reads = append(reads, AuthorshipRead{Base: AuthorshipDefaultBase, Head: head})
	}
	for i := range runs {
		run := &runs[i]
		if !tasks[run.Ref.Task().String()] || run.EndCommit == "" {
			continue
		}
		implementation, _ := authorshipImplementation(p, run)
		if implementation {
			reads = append(reads, AuthorshipRead{
				Base: run.StartCommit, Head: run.EndCommit, Run: run.Ref, Own: run.Claim == candidate,
			})
		}
	}
	return AuthorshipResult{AuthorshipReadNeeded, "implementation ranges need commit reads"}, reads
}

// authorshipImplementation classifies a run by its stored role and the current plan's step at
// its place. Its second answer marks an empty role at an implementation place, not a known run.
func authorshipImplementation(p *StoredPlan, run *Run) (bool, bool) {
	if p == nil {
		return false, false
	}
	step, ok := StepAt(p.Steps[run.Ref.Task().String()], TaskPlace{Kind: run.Ref.Kind(), Position: run.Ref.Position()})
	if !ok || step.Type != plan.TypeImplementation {
		return false, false
	}
	return run.Role == claim.Role(step.Role), run.Role == ""
}

// DecideAuthorship joins the complete comparison answers to ScreenAuthorship's reads. A failed,
// missing or truncated read, or an unrecorded judged commit, leaves authorship undecidable even
// when another judged commit is known to be the claim's.
func DecideAuthorship(reads []AuthorshipRead, answers []AuthorshipAnswer) AuthorshipResult {
	if len(answers) != len(reads) {
		return AuthorshipResult{AuthorshipUndecidable, "comparison answers do not cover every read"}
	}
	for i := range answers {
		answer := &answers[i]
		if answer.Err != nil {
			return AuthorshipResult{AuthorshipUndecidable, "commit read failed"}
		}
		if len(answer.Commits) < answer.AheadBy {
			return AuthorshipResult{AuthorshipUndecidable, "commit list is shorter than ahead_by"}
		}
	}
	covered := map[string]bool{}
	for i := range reads {
		if reads[i].Run.zero() {
			continue
		}
		for _, commit := range answers[i].Commits {
			covered[commit] = covered[commit] || reads[i].Own
		}
	}
	author := false
	for i := range reads {
		if !reads[i].Run.zero() {
			continue
		}
		for _, commit := range answers[i].Commits {
			own, recorded := covered[commit]
			if !recorded {
				return AuthorshipResult{AuthorshipUndecidable, "judged commit is outside every recorded implementation run"}
			}
			author = author || own
		}
	}
	if author {
		return AuthorshipResult{AuthorshipAuthor, "judged commit is in the claim's implementation run"}
	}
	return AuthorshipResult{AuthorshipNotAuthor, "no judged commit is in the claim's implementation runs"}
}

// authorshipTasks is the set of tasks relevant to an attesting step under the root's
// fresh-attester rule (R24): each attested input of the step and every implementing task it builds
// on through needs. Both ScreenAuthorship and AuthorshipFence read this one set so a fence always
// covers the exact tasks the screen inspects.
func authorshipTasks(p *StoredPlan, task string, position int) map[string]bool {
	tasks := map[string]bool{}
	for _, input := range p.AttestedInputs(task, position) {
		tasks[input] = true
		for needed := range p.buildsOnImplementations(input) {
			tasks[needed] = true
		}
	}
	return tasks
}

// AuthorshipFence is a stable hex SHA-256 digest of the store facts an authorship decision under
// the root's fresh-attester rule (R24) rests on: the step's task, position, start count, join
// attempt and candidate claim, the sorted judged heads, and every recorded run of a task in the
// screen's task set (authorshipTasks), sorted deterministically across every hashed run field.
// The digest does not depend on the order of runs or heads, and ignores runs of tasks outside
// that set. A later fact applies a decision only while a fresh digest equals the one the outbox
// row carried, so a stale read cannot start the author.
func AuthorshipFence(p *StoredPlan, task string, position int, starts int64, attempt int, candidate claim.Token, runs []Run, heads []string) string {
	tasks := authorshipTasks(p, task, position)
	sortedHeads := slices.Clone(heads)
	slices.Sort(sortedHeads)

	type fencedRun struct {
		generation  uint64
		task        string
		kind        string
		place       int
		starts      int64
		mark        StepRun
		role        claim.Role
		claim       claim.Token
		startCommit string
		endCommit   string
	}
	var relevant []fencedRun
	for i := range runs {
		run := &runs[i]
		taskID := run.Ref.Task().String()
		if !tasks[taskID] {
			continue
		}
		relevant = append(relevant, fencedRun{
			generation:  run.Ref.Generation(),
			task:        taskID,
			kind:        run.Ref.Kind(),
			place:       run.Ref.Position(),
			starts:      run.Ref.Starts(),
			mark:        run.Mark,
			role:        run.Role,
			claim:       run.Claim,
			startCommit: run.StartCommit,
			endCommit:   run.EndCommit,
		})
	}
	slices.SortFunc(relevant, func(a, b fencedRun) int {
		return cmp.Or(
			cmp.Compare(a.generation, b.generation),
			cmp.Compare(a.task, b.task),
			cmp.Compare(a.kind, b.kind),
			cmp.Compare(a.place, b.place),
			cmp.Compare(a.starts, b.starts),
			cmp.Compare(a.mark, b.mark),
			cmp.Compare(a.role, b.role),
			cmp.Compare(a.claim, b.claim),
			cmp.Compare(a.startCommit, b.startCommit),
			cmp.Compare(a.endCommit, b.endCommit),
		)
	})

	h := sha256.New()
	var num [8]byte
	writeUint64 := func(v uint64) {
		binary.BigEndian.PutUint64(num[:], v)
		_, _ = h.Write(num[:])
	}
	writeInt64 := func(v int64) {
		writeUint64(uint64(v))
	}
	writeString := func(s string) {
		writeUint64(uint64(len(s)))
		_, _ = h.Write([]byte(s))
	}

	writeString("authorship-fence-v1")
	writeString(task)
	writeInt64(int64(position))
	writeInt64(starts)
	writeInt64(int64(attempt))
	writeString(string(candidate))
	writeUint64(uint64(len(sortedHeads)))
	for _, head := range sortedHeads {
		writeString(head)
	}
	writeUint64(uint64(len(relevant)))
	for _, run := range relevant {
		writeUint64(run.generation)
		writeString(run.task)
		writeString(run.kind)
		writeInt64(int64(run.place))
		writeInt64(run.starts)
		writeString(string(run.mark))
		writeString(string(run.role))
		writeString(string(run.claim))
		writeString(run.startCommit)
		writeString(run.endCommit)
	}
	return hex.EncodeToString(h.Sum(nil))
}
