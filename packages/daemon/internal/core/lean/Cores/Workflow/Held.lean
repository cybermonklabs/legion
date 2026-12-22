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

def pullRequestAtAnotherHeadWords (issue commit : String) (pr : PullRequest) (implementer : String) : String :=
  let branch := String.join (pr.branch.toList.map revsetChar)
  let revset := s!"exactly(remote_bookmarks(exact:\"{branch}\", exact:\"origin\"), 1)"
  let revision := "'" ++ String.join (revset.toList.map shellChar) ++ "'"
  s!"{issue}'s implementer completed at {commit}, and its pull request #{pr.number} on {pr.repo} {pr.branch} is open at {pr.head} as the daemon records it, so {issue} stays in implementing: the daemon moves it on only on a pull request at the commit the completion reports. " ++
  s!"Tell its implementer (envoy_publish to `{roleTopicPrefix}{implementer}`): if {pr.head} holds {commit}, to stand on it (`jj -R {pr.workingCopy} git fetch`, then, if it succeeds, `jj -R {pr.workingCopy} new {revision}`), and complete again with a report whose `head` is {pr.head}; " ++
  s!"if {commit} is newer, GitHub did not move the pull request onto the push, so to carry it with an empty commit of its own (`jj -R {pr.workingCopy} new --no-edit --insert-after @- -m '{issue}: carry the pull request to the pushed commit'`), push it, and complete there with a report whose `head` is that new `@-`. " ++
  s!"The daemon moves {issue} to the next step of its task once the pull request's head is the commit its completion reports. " ++
  s!"When the work should not go on, decide {issue}'s phase as for a pull request closed without merging."

def tellPullRequestAtAnotherHead (st : Stepping) (t : Task) (commit : String) (pr : PullRequest) : Stepping :=
  (emit st { (default : Effect) with
    kind := EffectNotice
    notice := { (default : Notice) with
      to := st.s.owner, kind := NoticePullRequestMissing, task := t.id, place := t.«at»,
      why := pullRequestAtAnotherHeadWords st.s.issue commit pr st.s.implementer } }).2

/-- The words for the actual held implementation step (`workflow/held.go`). -/
def implementationAnotherHeadWords (s : State) (t : Task) (stands : Phase) (row : Row)
    (pr : PullRequest) : String :=
  if stands == Implementing then
    pullRequestAtAnotherHeadWords s.issue row.commit pr s.implementer
  else
    s!"Task {t.id} stays at its {row.role} step: {row.claim} completed at {row.commit}, but the daemon records its pull request #{pr.number} on {pr.repo} open at {pr.head}. " ++
      s!"The task moves on when that pull request reaches {row.commit}."

def tellImplementationAtAnotherHead (st : Stepping) (t : Task) (stands : Phase) (row : Row)
    (pr : PullRequest) : Stepping :=
  if stands == Implementing then
    tellPullRequestAtAnotherHead st t row.commit pr
  else
    let why := implementationAnotherHeadWords st.s t stands row pr
    let notice := { (default : Notice) with to := st.s.owner, kind := NoticePullRequestMissing, task := t.id, place := t.«at», why }
    (emit st { (default : Effect) with kind := EffectNotice, notice }).2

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
