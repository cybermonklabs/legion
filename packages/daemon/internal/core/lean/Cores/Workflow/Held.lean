import Cores.Workflow.Stepping

/-!
# `Workflow` held implementation: `internal/core/workflow/held.go` and `words_held.go`

`pullRequestEvent` moves a task, so its copy is in `Step.lean`.
-/

namespace Workflow

def roleTopicPrefix : String := "notifications.role."

-- Use structural recursion over characters so `decide +kernel` can evaluate the notice.
private def revsetChar (c : Char) : String :=
  if c == '"' || c == '\\' then "\\" ++ c.toString else c.toString

private def shellChar (c : Char) : String :=
  if c == '\'' then "'\\''" else c.toString

def pullRequestAtAnotherHeadWords (issue task : String) (row : Row) (pr : PullRequest)
    (worker : String) (builtIn unread : Bool) : String :=
  let branch := String.join (pr.branch.toList.map revsetChar)
  let revset := s!"exactly(remote_bookmarks(exact:\"{branch}\", exact:\"origin\"), 1)"
  let revision := "'" ++ String.join (revset.toList.map shellChar) ++ "'"
  let which := if task == "" then issue else s!"{issue} task {task}"
  let words :=
    s!"{which}'s {row.role} completed at {row.commit}, and its pull request #{pr.number} on {pr.repo} {pr.branch} is open at {pr.head} as the daemon records it. " ++
    s!"Check the live pull request head on GitHub. If the live head is {row.commit}, do not push again. Wait for the daemon to record it. " ++
    "If the task remains held, ask the operator to restart the daemon so it reads the open pull request again. " ++
    s!"If the live head is newer and contains {row.commit}, tell the step's worker (envoy_publish to `{roleTopicPrefix}{worker}`) to fetch (`jj -R {pr.workingCopy} git fetch`), " ++
    s!"stand on that head (`jj -R {pr.workingCopy} new {revision}`) and complete again at the live head."
  let words := words ++ (if unread then
    s!" If the live head is older and does not contain {row.commit}, tell the same worker to stand on the pushed work " ++
    s!"and carry it with an empty commit (`jj -R {pr.workingCopy} new --no-edit --insert-after @- -m '{issue}: carry the pull request to the pushed commit'`). " ++
    "Push that commit and complete again at it."
    else "")
  let words := words ++ (if builtIn then
    " On a new completion, set `head` in the implementation report to the new commit."
    else "")
  words ++ " When the work should not go on, decide the issue's phase as for a pull request closed without merging."

def heldHeadWords (s : State) (t : Task) (row : Row) (pr : PullRequest) (unread : Bool := false) : String :=
  let builtIn := standing t == Implementing
  let claim := (stepAt t t.«at»).1.claim
  let worker := if builtIn && s.implementer != "" then s.implementer else if claim != "" then claim else row.claim
  pullRequestAtAnotherHeadWords s.issue t.id row pr worker builtIn unread

def tellPullRequestAtAnotherHead (st : Stepping) (t : Task) (row : Row) (pr : PullRequest)
    (unread : Bool := false) : Stepping :=
  (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := ownerOfTask st.s t, kind := NoticePullRequestMissing, task := t.id, place := t.«at»,
      why := heldHeadWords st.s t row pr unread } }).2

def letsImplementationMove (pr : PullRequest) : Bool :=
  (pr.state == PullRequestOpen || pr.state == PullRequestMerged) && !pr.mergedIntoIssueBase

/-- `State.OwnsPullRequest` (`held.go`): `pr`, the pull request of a pull request event, is the task's own pull request,
the one the loader read into `State.PullRequest` (the pull request of the task's applicable run, else the task's own
row, as the engine's `scopePullRequestRow` reads it): the state holds one (its State is not empty), and `pr` has its
Repo and its Number. The comparison is identity: the event carries the row the record holds (workflowcore's
`Events.PullRequest`) and the loader reads the same row, so both name the repository as the record does, and no other
field (head, base, branch, state) takes part. -/
def State.ownsPullRequest (s : State) (pr : PullRequest) : Bool :=
  s.pullRequest.state != "" && pr.repo == s.pullRequest.repo && pr.number == s.pullRequest.number

/-- A completion at the head `pr` stands at applies: `pr` lets an implementation move, or it is merged, into any branch
(LEGION's ruling of 2026-12-18 15:40Z: a pull request that can change no more holds no completion; one at its merged
head applies, one at another head is refused, `implementsOnSettledPullRequest`). -/
def appliesImplementation (pr : PullRequest) : Bool :=
  letsImplementationMove pr || pr.state == PullRequestMerged

end Workflow
