package workflow

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

// byCompletion is the summary of a review-stuck notice the reviewer's completion writes.
const byCompletion = "the reviewer's completion"

// roleTopicPrefix begins the Envoy topic of a claim's role.
const roleTopicPrefix = "notifications.role."

// stalledWorkWords ends a pr-blocked notice: the skill the owner follows when work stops converging.
const stalledWorkWords = "The work is not converging: load skill://legion-stalled-work and diagnose why before you act."

func clarifyKey(issue string, generation int64, task string, entry, attempt int64, head string) string {
	return fmt.Sprintf("%s:%d:%s:%d:%d:%s", issue, generation, task, entry, attempt, head)
}

func clarifyWords(task, head string, inputs []string) string {
	return fmt.Sprintf("Your review of task %s at head %s requested changes. It reads implementation tasks %v. "+
		"Complete the review with failed_tasks listing every failed input. Reuse the handoff record if its report is unchanged. "+
		"No input returned because the failure identifies no tasks.", task, head, inputs)
}

func prName(repo string, number int64) string {
	return fmt.Sprintf("%s#%d", repo, number)
}

// stuckMergeStateWords names the head, its merge state, what holds it as outcome names it (a run of
// null `mergeable` reads, its time read as Unix milliseconds, or the review requests open), and the
// check runs GitHub reported on it.
func stuckMergeStateWords(pr PullRequest, outcome mergeOutcome) string {
	held := ""
	switch outcome {
	case mergeWaitsToldNullMergeable:
		held = fmt.Sprintf(" GitHub has answered `mergeable` null for it on %d read(s) in a row since %s, and has not computed whether it merges cleanly into its base; the daemon reads it again.",
			pr.NullMergeableReads, time.UnixMilli(int64(pr.NullMergeableSince)).UTC().Format(time.RFC3339))
	case mergeWaitsToldReviewRequested:
		held = fmt.Sprintf(" GitHub holds %d review request(s) open on the pull request: a review it asked a person, a team or a code owner for and that is not given yet.", pr.ReviewRequests)
	}
	return fmt.Sprintf("the reviewer approved head %s on pull request %s, and GitHub reports that head %s rather than one it would merge.%s %s. The issue waits in reviewing until GitHub reports that head clean, unstable or has_hooks, or blocked with the head MERGEABLE, no check or status of it running, every check run it reported there concluded and no review request open",
		pr.Head, prName(pr.Repo, pr.Number), pr.MergeState, held, pr.Checks)
}

func personApprovalUnreadWords(completedAt, approved string, pr PullRequest) string {
	if completedAt == "" {
		completedAt = "no head"
	}
	return fmt.Sprintf("a person approved head %s on pull request %s, and the reviewer completed its round at %s, so it has not read the approved code: only the reviewer's own APPROVE of %s or a REQUEST_CHANGES ends the round",
		approved, prName(pr.Repo, pr.Number), completedAt, pr.Head)
}

func undecidedWords(d ReviewDecision, pr PullRequest) string {
	words := fmt.Sprintf("the reviewer completed its round on pull request %s with no review that decides it: only an APPROVE of head %s or a REQUEST_CHANGES ends the round, from an account with write access to the repository or from the reviewer's own submit_review, which the daemon posts as the review App at the head its record holds (a review-App review the daemon did not submit for the reviewer's claim, or one it posted at a head the pull request has left, decides nothing), and a COMMENT decides nothing",
		prName(pr.Repo, pr.Number), pr.Head)
	if d.Refused != "" {
		words += "; a review that would otherwise have decided this round was set aside - " + d.Refused
	}
	return words
}

func setAsideWords(approved string, pr PullRequest) string {
	return fmt.Sprintf("the reviewer approved %s on pull request %s, which does not approve head %s: a push since may have changed code, so only an APPROVE of %s or a REQUEST_CHANGES ends the round",
		approved, prName(pr.Repo, pr.Number), pr.Head, pr.Head)
}

func stuckRoleMessageWords(reason string) string {
	return "The round you approved is stuck: " + reason + "."
}

func capReachedWords(value, counted, conflicts int64) string {
	return fmt.Sprintf("Issue reached review_round_cap=%d: %d rounds counted, %d conflict rounds not counted.", value, counted, conflicts)
}

// taskLabel names t before a notice's reason where the run has plan rows, which can hold more than
// one task.
func taskLabel(t Task) string {
	if t.ID == "" {
		return ""
	}
	return "task " + t.ID + ": "
}

// taskSentence ends a message on the issue naming t where the run has plan rows; the message keeps
// its fixed start, which a reader of a fleet counts the cap by.
func taskSentence(t Task) string {
	if t.ID == "" {
		return ""
	}
	return fmt.Sprintf(" Task: %s.", t.ID)
}

// agentOf is the agent a claim names, everything after the issue's part
// `legion-<project>-<issue project>-<number>-`, and role for a claim that names none.
func agentOf(role, claim string) string {
	parts := strings.SplitN(claim, "-", 5)
	if len(parts) == 5 && parts[0] == "legion" && parts[4] != "" {
		return parts[4]
	}
	return role
}

// listed joins words as a sentence lists them, with conjunction before the last.
func listed(words []string, conjunction string) string {
	if len(words) < 2 {
		return strings.Join(words, "")
	}
	last := len(words) - 1
	return strings.Join(words[:last], ", ") + " " + conjunction + " " + words[last]
}

// capNamed names each of agents that works a step of one of types, by its claim's agent, in the
// order of agents.
func capNamed(agents []capAgent, types ...string) []string {
	var named []string
	for _, a := range agents {
		if slices.ContainsFunc(a.types, func(typ string) bool { return slices.Contains(types, typ) }) {
			named = append(named, "the "+agentOf(a.role, a.claim))
		}
	}
	return named
}

// capRemedy is whom the owner gives its choice of remedy to (the agents of the planning and testing
// steps, a planning step no agent was prompted for named by its type) and who revise the plan with
// it: the same, or, on a task with no planning step, whose plan the owner writes, the owner and the
// agents of its testing steps.
func capRemedy(t Task, agents []capAgent) (given, revisers []string, planned bool) {
	for place := int64(1); place <= int64(len(t.Line)); place++ {
		if isStepPlace(t, place) && t.Line[place-1].Type == TypePlanning {
			planned = true
		}
	}
	given = capNamed(agents, TypePlanning, TypeTesting)
	if planned && len(capNamed(agents, TypePlanning)) == 0 {
		given = append([]string{"the agent of the task's planning step"}, given...)
	}
	if !planned {
		return given, append([]string{"the architect"}, given...), false
	}
	return given, given, true
}

// capPromptWords is the prompt the round cap sends each agent of t: the task, the cap and the
// counted rounds, each agent and its role topic, and the work that takes the place of another round.
func capPromptWords(issue string, t Task, value, counted int64, agents []capAgent) string {
	topics := make([]string, len(agents))
	for i, a := range agents {
		topics[i] = fmt.Sprintf("the %s at `%s%s`", agentOf(a.role, a.claim), roleTopicPrefix, a.claim)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Task %s of %s reached review_round_cap=%d with %d counted review rounds. "+
		"Legion prompts each agent of the task's planning, implementation, testing and review steps: %s.",
		t.ID, issue, value, counted, listed(topics, "and"))
	given, revisers, planned := capRemedy(t, agents)
	if !planned {
		b.WriteString(" The task has no planner step, so the architect, who writes its plan, takes the planner's part.")
	}
	switch {
	case len(given) == 0:
		b.WriteString(" The architect writes a revised plan that applies its choice of remedy and answers every finding.")
	case len(revisers) == 1:
		fmt.Fprintf(&b, " The architect gives its choice of remedy to %s. With it, %s writes a revised plan that answers every finding.",
			revisers[0], revisers[0])
	default:
		fmt.Fprintf(&b, " The architect gives its choice of remedy to %s. With it, %s agree on Envoy a revised plan that answers every finding.",
			listed(given, "and"), listed(revisers, "and"))
	}
	switch finishers := capNamed(agents, TypeImplementation, TypeTesting, TypeReview); len(finishers) {
	case 0:
		b.WriteString(" Then the agents of the task's implementation, testing and review steps finish it together on Envoy, in place of another review round.")
	case 1:
		fmt.Fprintf(&b, " Then %s finishes it on Envoy, in place of another review round.", finishers[0])
	default:
		fmt.Fprintf(&b, " Then %s finish it together on Envoy, in place of another review round.", listed(finishers, "and"))
	}
	b.WriteString(" This prompt moves no phase and holds no step.")
	return b.String()
}

// capPromptedWords is the sentence the cap's message adds for the agents it prompted, "" for none.
func capPromptedWords(t Task, agents []capAgent) string {
	if len(agents) == 0 {
		return ""
	}
	of := ""
	if t.ID != "" {
		of = " of task " + t.ID
	}
	return fmt.Sprintf(" Legion prompted %s%s to revise the plan and finish it together on Envoy, in place of another review round.",
		listed(capNamed(agents, capPromptTypes...), "and"), of)
}
