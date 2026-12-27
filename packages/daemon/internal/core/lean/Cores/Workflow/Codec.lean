import Cores.Codec
import Cores.Workflow.Types

/-!
# `Workflow` codec: the encoding and marks of the workflow types

Each structure is its fields in the order `types.go` declares them, as Go's
`internal/core/workflow/leancopy` writes and reads them. Each instance's law is a theorem by name,
which the Go test of the same name checks for its axioms. A reader builds its record with `⟨…⟩`,
since Lean parses a field-name record `{ a, b }` broken over lines as a set.
-/

namespace Workflow

open Codec

instance : Wire MergerReceipt where
  put x rest := Wire.put x.claim <| Wire.put x.commit <| Wire.put x.generation <| Wire.put x.entry rest
  get bs := do
    let (claim, bs) ← Wire.get (α := String) bs
    let (commit, bs) ← Wire.get (α := String) bs
    let (generation, bs) ← Wire.get (α := Int64) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    pure (⟨claim, commit, generation, entry⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Attestation where
  put x rest := Wire.put x.task <| Wire.put x.attester <| Wire.put x.position <| Wire.put x.entry <|
    Wire.put x.stepID <| Wire.put x.attempt <| Wire.put x.sourceHead <| Wire.put x.readHead <|
    Wire.put x.verdict <| Wire.put x.report rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (attester, bs) ← Wire.get (α := String) bs
    let (position, bs) ← Wire.get (α := Int64) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (stepID, bs) ← Wire.get (α := String) bs
    let (attempt, bs) ← Wire.get (α := Int64) bs
    let (sourceHead, bs) ← Wire.get (α := String) bs
    let (readHead, bs) ← Wire.get (α := String) bs
    let (verdict, bs) ← Wire.get (α := String) bs
    let (report, bs) ← Wire.get (α := String) bs
    pure (⟨task, attester, position, entry, stepID, attempt, sourceHead, readHead, verdict, report⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Told where
  put x rest := Wire.put x.kind <| Wire.put x.key rest
  get bs := do
    let (kind, bs) ← Wire.get (α := String) bs
    let (key, bs) ← Wire.get (α := String) bs
    pure (⟨kind, key⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire LandedMergeForward where
  put x rest := Wire.put x.head <| Wire.put x.landed rest
  get bs := do
    let (head, bs) ← Wire.get (α := String) bs
    let (landed, bs) ← Wire.get (α := String) bs
    pure (⟨head, landed⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire MergeForward where
  put x rest := Wire.put x.head <| Wire.put x.base <| Wire.put x.role <| Wire.put x.phase <|
    Wire.put x.own <| Wire.put x.landed <| Wire.put x.earlier <| Wire.put x.withdrawn rest
  get bs := do
    let (head, bs) ← Wire.get (α := String) bs
    let (base, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (phase, bs) ← Wire.get (α := Phase) bs
    let (own, bs) ← Wire.get (α := Bool) bs
    let (landed, bs) ← Wire.get (α := String) bs
    let (earlier, bs) ← Wire.get (α := List LandedMergeForward) bs
    let (withdrawn, bs) ← Wire.get (α := Bool) bs
    pure (⟨head, base, role, phase, own, landed, earlier, withdrawn⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Push where
  put x rest := Wire.put x.before <| Wire.put x.sha rest
  get bs := do
    let (before, bs) ← Wire.get (α := String) bs
    let (sha, bs) ← Wire.get (α := String) bs
    pure (⟨before, sha⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire DeferredStuck where
  put x rest := Wire.put x.repo <| Wire.put x.number <| Wire.put x.head <| Wire.put x.record <|
    Wire.put x.version rest
  get bs := do
    let (repo, bs) ← Wire.get (α := String) bs
    let (number, bs) ← Wire.get (α := Int64) bs
    let (head, bs) ← Wire.get (α := String) bs
    let (record, bs) ← Wire.get (α := String) bs
    let (version, bs) ← Wire.get (α := Int64) bs
    pure (⟨repo, number, head, record, version⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire StuckTold where
  put x rest := Wire.put x.state <| Wire.put x.hold rest
  get bs := do
    let (state, bs) ← Wire.get (α := String) bs
    let (hold, bs) ← Wire.get (α := String) bs
    pure (⟨state, hold⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire ReviewDecision where
  put x rest := Wire.put x.state <| Wire.put x.head <| Wire.put x.body <| Wire.put x.person <|
    Wire.put x.refused <| Wire.put x.deferred <| Wire.put x.toldHead <| Wire.put x.toldState <|
    Wire.put x.told <| Wire.put x.review <| Wire.put x.entry <| Wire.put x.base <| Wire.put x.stuck rest
  get bs := do
    let (state, bs) ← Wire.get (α := String) bs
    let (head, bs) ← Wire.get (α := String) bs
    let (body, bs) ← Wire.get (α := String) bs
    let (person, bs) ← Wire.get (α := Bool) bs
    let (refused, bs) ← Wire.get (α := String) bs
    let (deferred, bs) ← Wire.get (α := DeferredStuck) bs
    let (toldHead, bs) ← Wire.get (α := String) bs
    let (toldState, bs) ← Wire.get (α := String) bs
    let (told, bs) ← Wire.get (α := List StuckTold) bs
    let (review, bs) ← Wire.get (α := Int64) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (base, bs) ← Wire.get (α := String) bs
    let (stuck, bs) ← Wire.get (α := List String) bs
    pure (⟨state, head, body, person, refused, deferred, toldHead, toldState, told, review, entry, base, stuck⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Approval where
  put x rest := Wire.put x.yes <| Wire.put x.head rest
  get bs := do
    let (yes, bs) ← Wire.get (α := Bool) bs
    let (head, bs) ← Wire.get (α := String) bs
    pure (⟨yes, head⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire PullRequest where
  put x rest := Wire.put x.state <| Wire.put x.head <| Wire.put x.draft <| Wire.put x.repo <| Wire.put x.number <|
    Wire.put x.task <| Wire.put x.branch <| Wire.put x.mergedIntoIssueBase <| Wire.put x.workingCopy <|
    Wire.put x.mergeForward <| Wire.put x.pushes <| Wire.put x.mergeState <| Wire.put x.mergeability <|
    Wire.put x.headChecks <| Wire.put x.checks <| Wire.put x.reviewRequests <|
    Wire.put x.reviewRequestsRead <| Wire.put x.nullMergeableReads <| Wire.put x.nullMergeableSince <|
    Wire.put x.stateReadAt <| Wire.put x.evidenceReadAt <| Wire.put x.conflictRead <|
    Wire.put x.conflictingHead <| Wire.put x.decision <| Wire.put x.base <| Wire.put x.seenAt <|
    Wire.put x.seenId <| Wire.put x.approval <| Wire.put x.resetWhy <| Wire.put x.mergerTold <|
    Wire.put x.commentReviews rest
  get bs := do
    let (state, bs) ← Wire.get (α := String) bs
    let (head, bs) ← Wire.get (α := String) bs
    let (draft, bs) ← Wire.get (α := Bool) bs
    let (repo, bs) ← Wire.get (α := String) bs
    let (number, bs) ← Wire.get (α := Int64) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (branch, bs) ← Wire.get (α := String) bs
    let (mergedIntoIssueBase, bs) ← Wire.get (α := Bool) bs
    let (workingCopy, bs) ← Wire.get (α := String) bs
    let (mergeForward, bs) ← Wire.get (α := MergeForward) bs
    let (pushes, bs) ← Wire.get (α := List Push) bs
    let (mergeState, bs) ← Wire.get (α := String) bs
    let (mergeability, bs) ← Wire.get (α := String) bs
    let (headChecks, bs) ← Wire.get (α := String) bs
    let (checks, bs) ← Wire.get (α := String) bs
    let (reviewRequests, bs) ← Wire.get (α := Int64) bs
    let (reviewRequestsRead, bs) ← Wire.get (α := Bool) bs
    let (nullMergeableReads, bs) ← Wire.get (α := Int64) bs
    let (nullMergeableSince, bs) ← Wire.get (α := Core.Time) bs
    let (stateReadAt, bs) ← Wire.get (α := Core.Time) bs
    let (evidenceReadAt, bs) ← Wire.get (α := Core.Time) bs
    let (conflictRead, bs) ← Wire.get (α := String) bs
    let (conflictingHead, bs) ← Wire.get (α := String) bs
    let (decision, bs) ← Wire.get (α := ReviewDecision) bs
    let (base, bs) ← Wire.get (α := String) bs
    let (seenAt, bs) ← Wire.get (α := Core.Time) bs
    let (seenId, bs) ← Wire.get (α := Int64) bs
    let (approval, bs) ← Wire.get (α := Approval) bs
    let (resetWhy, bs) ← Wire.get (α := String) bs
    let (mergerTold, bs) ← Wire.get (α := String) bs
    let (commentReviews, bs) ← Wire.get (α := Bool) bs
    pure (⟨state, head, draft, repo, number, task, branch, mergedIntoIssueBase, workingCopy, mergeForward,
      pushes, mergeState, mergeability, headChecks, checks, reviewRequests, reviewRequestsRead,
      nullMergeableReads, nullMergeableSince, stateReadAt, evidenceReadAt, conflictRead,
      conflictingHead, decision, base, seenAt, seenId, approval, resetWhy, mergerTold, commentReviews⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire ChildrenWait where
  put x rest := Wire.put x.owner <| Wire.put x.start <| Wire.put x.reason <| Wire.put x.since <|
    Wire.put x.children rest
  get bs := do
    let (owner, bs) ← Wire.get (α := String) bs
    let (start, bs) ← Wire.get (α := Phase) bs
    let (reason, bs) ← Wire.get (α := String) bs
    let (since, bs) ← Wire.get (α := Core.Time) bs
    let (children, bs) ← Wire.get (α := List String) bs
    pure (⟨owner, start, reason, since, children⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire OpenChild where
  put x rest := Wire.put x.key <| Wire.put x.status <| Wire.put x.cycle rest
  get bs := do
    let (key, bs) ← Wire.get (α := String) bs
    let (status, bs) ← Wire.get (α := String) bs
    let (cycle, bs) ← Wire.get (α := String) bs
    pure (⟨key, status, cycle⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire RestingRoot where
  put x rest := Wire.put x.key <| Wire.put x.steps <| Wire.put x.phase rest
  get bs := do
    let (key, bs) ← Wire.get (α := String) bs
    let (steps, bs) ← Wire.get (α := List String) bs
    let (phase, bs) ← Wire.get (α := Phase) bs
    pure (⟨key, steps, phase⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Input where
  put x rest := Wire.put x.key <| Wire.put x.head rest
  get bs := do
    let (key, bs) ← Wire.get (α := String) bs
    let (head, bs) ← Wire.get (α := String) bs
    pure (⟨key, head⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire LineStep where
  put x rest := Wire.put x.phase <| Wire.put x.role <| Wire.put x.claim <| Wire.put x.implements <|
    Wire.put x.attests <| Wire.put x.type <| Wire.put x.owner <| Wire.put x.agent <| Wire.put x.claimAgent <|
    Wire.put x.key rest
  get bs := do
    let (phase, bs) ← Wire.get (α := Phase) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (implements, bs) ← Wire.get (α := Bool) bs
    let (attests, bs) ← Wire.get (α := Bool) bs
    let (type, bs) ← Wire.get (α := String) bs
    let (owner, bs) ← Wire.get (α := Bool) bs
    let (agent, bs) ← Wire.get (α := String) bs
    let (claimAgent, bs) ← Wire.get (α := String) bs
    let (key, bs) ← Wire.get (α := String) bs
    pure (⟨phase, role, claim, implements, attests, type, owner, agent, claimAgent, key⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Forward where
  put x rest := Wire.put x.from <| Wire.put x.to <| Wire.put x.carries rest
  get bs := do
    let (from_, bs) ← Wire.get (α := String) bs
    let (to, bs) ← Wire.get (α := String) bs
    let (carries, bs) ← Wire.get (α := Bool) bs
    pure (⟨from_, to, carries⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Task where
  put x rest := Wire.put x.id <| Wire.put x.line <| Wire.put x.at <| Wire.put x.state <|
    Wire.put x.pass <| Wire.put x.ownersRetro <| Wire.put x.retroHeldTold <|
    Wire.put x.needs <| Wire.put x.passedHead <| Wire.put x.joinedHead <| Wire.put x.joinedInputs <|
    Wire.put x.joinAttempt <| Wire.put x.wait <| Wire.put x.joinBlocked <| Wire.put x.joinUnqueued <|
    Wire.put x.pullState <| Wire.put x.pullHead <| Wire.put x.pullMergeForward <| Wire.put x.pullMergedIntoIssueBase <|
    Wire.put x.agentHeldByChildren <| Wire.put x.retroHeldMovedBack <| Wire.put x.passedHeadOnMain <|
<<<<<<< HEAD
    Wire.put x.reruns <| Wire.put x.rerunWhy <| Wire.put x.mergePull <| Wire.put x.mergePullHead <| Wire.put x.round <|
    Wire.put x.readCompared <| Wire.put x.readComparedKnown <| Wire.put x.pullRepo <| Wire.put x.pullNumber <|
    Wire.put x.forward rest
||||||| merged common ancestors
    Wire.put x.readCompared <| Wire.put x.readComparedKnown <| Wire.put x.pullRepo <| Wire.put x.pullNumber rest
||||||||| a159b46f0b1d2
    Wire.put x.agentHeldByChildren <| Wire.put x.passedHeadOnMain <| Wire.put x.readCompared <|
    Wire.put x.readComparedKnown <| Wire.put x.pullRepo <| Wire.put x.pullNumber rest
=========
    Wire.put x.agentHeldByChildren <| Wire.put x.passedHeadOnMain <| Wire.put x.readCompared <|
    Wire.put x.readComparedKnown <| Wire.put x.pullRepo <| Wire.put x.pullNumber <| Wire.put x.forward rest
>>>>>>>>> Temporary merge branch 2
=======
    Wire.put x.readCompared <| Wire.put x.readComparedKnown <| Wire.put x.pullRepo <| Wire.put x.pullNumber <|
    Wire.put x.forward <| Wire.put x.pullRequestWork rest
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  get bs := do
    let (id, bs) ← Wire.get (α := String) bs
    let (line, bs) ← Wire.get (α := List LineStep) bs
    let (at_, bs) ← Wire.get (α := Int64) bs
    let (state, bs) ← Wire.get (α := TaskState) bs
    let (pass, bs) ← Wire.get (α := Int64) bs
    let (ownersRetro, bs) ← Wire.get (α := Bool) bs
    let (retroHeldTold, bs) ← Wire.get (α := List String) bs
    let (needs, bs) ← Wire.get (α := List String) bs
    let (passedHead, bs) ← Wire.get (α := String) bs
    let (joinedHead, bs) ← Wire.get (α := String) bs
    let (joinedInputs, bs) ← Wire.get (α := List Input) bs
    let (joinAttempt, bs) ← Wire.get (α := Int64) bs
    let (wait, bs) ← Wire.get (α := String) bs
    let (joinBlocked, bs) ← Wire.get (α := Bool) bs
    let (joinUnqueued, bs) ← Wire.get (α := Bool) bs
    let (pullState, bs) ← Wire.get (α := String) bs
    let (pullHead, bs) ← Wire.get (α := String) bs
    let (pullMergeForward, bs) ← Wire.get (α := MergeForward) bs
    let (pullMergedIntoIssueBase, bs) ← Wire.get (α := Bool) bs
    let (agentHeldByChildren, bs) ← Wire.get (α := Bool) bs
    let (retroHeldMovedBack, bs) ← Wire.get (α := Bool) bs
    let (passedHeadOnMain, bs) ← Wire.get (α := Bool) bs
    let (reruns, bs) ← Wire.get (α := List Int64) bs
    let (rerunWhy, bs) ← Wire.get (α := String) bs
    let (mergePull, bs) ← Wire.get (α := Int64) bs
    let (mergePullHead, bs) ← Wire.get (α := String) bs
    let (round, bs) ← Wire.get (α := Int64) bs
    let (readCompared, bs) ← Wire.get (α := List Input) bs
    let (readComparedKnown, bs) ← Wire.get (α := Bool) bs
    let (pullRepo, bs) ← Wire.get (α := String) bs
    let (pullNumber, bs) ← Wire.get (α := Int64) bs
    let (forward, bs) ← Wire.get (α := Forward) bs
    let (pullRequestWork, bs) ← Wire.get (α := Bool) bs
    pure (⟨id, line, at_, state, pass, ownersRetro, retroHeldTold, needs, passedHead,
      joinedHead, joinedInputs, joinAttempt, wait, joinBlocked, joinUnqueued, pullState, pullHead, pullMergeForward,
<<<<<<< HEAD
      pullMergedIntoIssueBase, agentHeldByChildren, retroHeldMovedBack, passedHeadOnMain, reruns, rerunWhy,
      mergePull, mergePullHead, round, readCompared, readComparedKnown, pullRepo, pullNumber, forward⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire PullRead where
  put x rest := Wire.put x.repo <| Wire.put x.number <| Wire.put x.head rest
  get bs := do
    let (repo, bs) ← Wire.get (α := String) bs
    let (number, bs) ← Wire.get (α := Int64) bs
    let (head, bs) ← Wire.get (α := String) bs
    pure (⟨repo, number, head⟩, bs)
||||||| merged common ancestors
<<<<<<<<< Temporary merge branch 1
      pullMergedIntoIssueBase, agentHeldByChildren, retroHeldMovedBack, passedHeadOnMain, readCompared,
      readComparedKnown, pullRepo, pullNumber⟩, bs)
||||||||| a159b46f0b1d2
      pullMergedIntoIssueBase, agentHeldByChildren, passedHeadOnMain, readCompared, readComparedKnown, pullRepo,
      pullNumber⟩, bs)
=========
      pullMergedIntoIssueBase, agentHeldByChildren, passedHeadOnMain, readCompared, readComparedKnown, pullRepo,
      pullNumber, forward⟩, bs)
>>>>>>>>> Temporary merge branch 2
=======
      pullMergedIntoIssueBase, agentHeldByChildren, retroHeldMovedBack, passedHeadOnMain, readCompared,
      readComparedKnown, pullRepo, pullNumber, forward, pullRequestWork⟩, bs)
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Run where
  put x rest := Wire.put x.task <| Wire.put x.place <| Wire.put x.role <| Wire.put x.claim <|
    Wire.put x.entry <| Wire.put x.stepID <| Wire.put x.movedBack <| Wire.put x.given <|
    Wire.put x.reviewed <| Wire.put x.phase <| Wire.put x.reviewType <| Wire.put x.beforeWait <|
    Wire.put x.raisedAt <| Wire.put x.pullRequest <| Wire.put x.linkedPulls rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (stepID, bs) ← Wire.get (α := String) bs
    let (movedBack, bs) ← Wire.get (α := Bool) bs
    let (given, bs) ← Wire.get (α := Bool) bs
    let (reviewed, bs) ← Wire.get (α := String) bs
    let (phase, bs) ← Wire.get (α := Phase) bs
    let (reviewType, bs) ← Wire.get (α := Bool) bs
    let (beforeWait, bs) ← Wire.get (α := Bool) bs
    let (raisedAt, bs) ← Wire.get (α := Core.Time) bs
    let (pullRequest, bs) ← Wire.get (α := Int64) bs
    let (linkedPulls, bs) ← Wire.get (α := List PullRead) bs
    pure (⟨task, place, role, claim, entry, stepID, movedBack, given, reviewed, phase, reviewType, beforeWait,
      raisedAt, pullRequest, linkedPulls⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire ReviewRead where
  put x rest := Wire.put x.claim <| Wire.put x.head <| Wire.put x.entry rest
  get bs := do
    let (claim, bs) ← Wire.get (α := String) bs
    let (head, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    pure (⟨claim, head, entry⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Row where
  put x rest := Wire.put x.task <| Wire.put x.place <| Wire.put x.role <| Wire.put x.claim <|
    Wire.put x.commit <| Wire.put x.verdict <| Wire.put x.summary <| Wire.put x.record <|
    Wire.put x.version <| Wire.put x.report <| Wire.put x.session <| Wire.put x.completed <|
    Wire.put x.failedTasks <| Wire.put x.decision <| Wire.put x.rating <| Wire.put x.reason <|
    Wire.put x.reviewedHead <| Wire.put x.reviews rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (commit, bs) ← Wire.get (α := String) bs
    let (verdict, bs) ← Wire.get (α := String) bs
    let (summary, bs) ← Wire.get (α := String) bs
    let (record, bs) ← Wire.get (α := String) bs
    let (version, bs) ← Wire.get (α := Int64) bs
    let (report, bs) ← Wire.get (α := String) bs
    let (session, bs) ← Wire.get (α := String) bs
    let (completed, bs) ← Wire.get (α := Core.Time) bs
    let (failedTasks, bs) ← Wire.get (α := List String) bs
    let (decision, bs) ← Wire.get (α := ReviewDecision) bs
    let (rating, bs) ← Wire.get (α := Int64) bs
    let (reason, bs) ← Wire.get (α := String) bs
    let (reviewedHead, bs) ← Wire.get (α := String) bs
    let (reviews, bs) ← Wire.get (α := List ReviewRead) bs
    pure (⟨task, place, role, claim, commit, verdict, summary, record, version, report, session,
      completed, failedTasks, decision, rating, reason, reviewedHead, reviews⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Applied where
  put x rest := Wire.put x.key <| Wire.put x.report rest
  get bs := do
    let (key, bs) ← Wire.get (α := String) bs
    let (report, bs) ← Wire.get (α := String) bs
    pure (⟨key, report⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Owed where
  put x rest := Wire.put x.effect <| Wire.put x.claim <| Wire.put x.task <| Wire.put x.place <|
    Wire.put x.role <| Wire.put x.entry rest
  get bs := do
    let (effect, bs) ← Wire.get (α := Core.EffectID) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    pure (⟨effect, claim, task, place, role, entry⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire RoleEntry where
  put x rest := Wire.put x.role <| Wire.put x.entry rest
  get bs := do
    let (role, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    pure (⟨role, entry⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Handoff where
  put x rest := Wire.put x.word <| Wire.put x.version <| Wire.put x.role <| Wire.put x.session <|
    Wire.put x.head <| Wire.put x.verdict <| Wire.put x.summary <| Wire.put x.body <| Wire.put x.record rest
  get bs := do
    let (word, bs) ← Wire.get (α := String) bs
    let (version, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (session, bs) ← Wire.get (α := String) bs
    let (head, bs) ← Wire.get (α := String) bs
    let (verdict, bs) ← Wire.get (α := String) bs
    let (summary, bs) ← Wire.get (α := String) bs
    let (body, bs) ← Wire.get (α := String) bs
    let (record, bs) ← Wire.get (α := String) bs
    pure (⟨word, version, role, session, head, verdict, summary, body, record⟩, bs)
  get_put x rest := by simp [bind, Option.bind]
instance : Wire FailedInput where
  put x rest := Wire.put x.task <| Wire.put x.place <| Wire.put x.input <| Wire.put x.head <|
    Wire.put x.reviewHead <| Wire.put x.reviewBody <| Wire.put x.lacking <| Wire.put x.unread <| Wire.put x.moved rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (input, bs) ← Wire.get (α := String) bs
    let (head, bs) ← Wire.get (α := String) bs
    let (reviewHead, bs) ← Wire.get (α := String) bs
    let (reviewBody, bs) ← Wire.get (α := String) bs
    let (lacking, bs) ← Wire.get (α := List Input) bs
    let (unread, bs) ← Wire.get (α := Bool) bs
    let (moved, bs) ← Wire.get (α := String) bs
    pure (⟨task, place, input, head, reviewHead, reviewBody, lacking, unread, moved⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Owe where
  put x rest := Wire.put x.claim <| Wire.put x.role <| Wire.put x.task <| Wire.put x.place <|
    Wire.put x.phase <| Wire.put x.entry <| Wire.put x.movedBack <| Wire.put x.report <|
    Wire.put x.reason <| Wire.put x.failed <| Wire.put x.resent <| Wire.put x.fromAgentWait <|
    Wire.put x.accepted <| Wire.put x.fresh rest
  get bs := do
    let (claim, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (phase, bs) ← Wire.get (α := Phase) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (movedBack, bs) ← Wire.get (α := Bool) bs
    let (report, bs) ← Wire.get (α := Handoff) bs
    let (reason, bs) ← Wire.get (α := String) bs
    let (failed, bs) ← Wire.get (α := FailedInput) bs
    let (resent, bs) ← Wire.get (α := Bool) bs
    let (fromAgentWait, bs) ← Wire.get (α := Bool) bs
    let (accepted, bs) ← Wire.get (α := Int64) bs
    let (fresh, bs) ← Wire.get (α := Bool) bs
    pure (⟨claim, role, task, place, phase, entry, movedBack, report, reason, failed, resent, fromAgentWait, accepted,
      fresh⟩, bs)
  get_put x rest := by simp [bind, Option.bind]
instance : Wire AgentOccupant where
  put x rest := Wire.put x.task <| Wire.put x.place <| Wire.put x.agent <| Wire.put x.claimAgent <|
    Wire.put x.childrenHeld rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (agent, bs) ← Wire.get (α := String) bs
    let (claimAgent, bs) ← Wire.get (α := String) bs
    let (childrenHeld, bs) ← Wire.get (α := Bool) bs
    pure (⟨task, place, agent, claimAgent, childrenHeld⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire AgentWaiter where
  put x rest := Wire.put x.generation <| Wire.put x.task <| Wire.put x.place <| Wire.put x.role <|
    Wire.put x.claim <| Wire.put x.agent <| Wire.put x.claimAgent <| Wire.put x.since <|
    Wire.put x.episode <| Wire.put x.childrenHeld <| Wire.put x.start rest
  get bs := do
    let (generation, bs) ← Wire.get (α := Int64) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (agent, bs) ← Wire.get (α := String) bs
    let (claimAgent, bs) ← Wire.get (α := String) bs
    let (since, bs) ← Wire.get (α := Core.Time) bs
    let (episode, bs) ← Wire.get (α := Core.EffectID) bs
    let (childrenHeld, bs) ← Wire.get (α := Bool) bs
    let (start, bs) ← Wire.get (α := Owe) bs
    pure (⟨generation, task, place, role, claim, agent, claimAgent, since, episode, childrenHeld, start⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire AgentWaitIdentity where
  put x rest := Wire.put x.generation <| Wire.put x.since <| Wire.put x.agent <| Wire.put x.claimAgent rest
  get bs := do
    let (generation, bs) ← Wire.get (α := Int64) bs
    let (since, bs) ← Wire.get (α := Core.Time) bs
    let (agent, bs) ← Wire.get (α := String) bs
    let (claimAgent, bs) ← Wire.get (α := String) bs
    pure (⟨generation, since, agent, claimAgent⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire StartPlace where
  put x rest := Wire.put x.task <| Wire.put x.place <| Wire.put x.entry <| Wire.put x.role rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    pure (⟨task, place, entry, role⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire OpenRun where
  put x rest := Wire.put x.generation <| Wire.put x.task <| Wire.put x.place <| Wire.put x.role <|
    Wire.put x.claim <| Wire.put x.entry <| Wire.put x.retroOpen rest
  get bs := do
    let (generation, bs) ← Wire.get (α := Int64) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (retroOpen, bs) ← Wire.get (α := Bool) bs
    pure (⟨generation, task, place, role, claim, entry, retroOpen⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire StepEntry where
  put x rest := Wire.put x.task <| Wire.put x.kind <| Wire.put x.place <| Wire.put x.starts rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (kind, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (starts, bs) ← Wire.get (α := Int64) bs
    pure (⟨task, kind, place, starts⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire LostWorker where
  put x rest := Wire.put x.claim <| Wire.put x.task <| Wire.put x.place <| Wire.put x.entry <| Wire.put x.at <|
    Wire.put x.n rest
  get bs := do
    let (claim, bs) ← Wire.get (α := String) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let («at», bs) ← Wire.get (α := Core.Time) bs
    let (n, bs) ← Wire.get (α := Int64) bs
    pure (⟨claim, task, place, entry, «at», n⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire State where
  put x rest := Wire.put x.issue <| Wire.put x.tree <| Wire.put x.generation <| Wire.put x.owner <|
    Wire.put x.lingers <| Wire.put x.mergerOwed <| Wire.put x.receipts <| Wire.put x.attests <|
    Wire.put x.evidence <| Wire.put x.told <| Wire.put x.pullRequest <| Wire.put x.implementer <|
    Wire.put x.movedAt <| Wire.put x.tasks <| Wire.put x.runs <| Wire.put x.rows <|
    Wire.put x.applied <| Wire.put x.owed <| Wire.put x.lastEffect <|
    Wire.put x.outOfWorkflow <| Wire.put x.ownArchitect <| Wire.put x.childrenWait <|
    Wire.put x.childrenWaitedAt <| Wire.put x.openChildren <| Wire.put x.beneath <|
    Wire.put x.resting <| Wire.put x.linked <| Wire.put x.closeHeld <| Wire.put x.entries <|
    Wire.put x.agentWaiters <| Wire.put x.runningAgentsKnown <| Wire.put x.runningAgents <|
    Wire.put x.openRuns <| Wire.put x.treeWaits <| Wire.put x.mergeCannotLand <| Wire.put x.awaitingPerson <|
    Wire.put x.ownState <| Wire.put x.openStep <| Wire.put x.lostWorkers <| Wire.put x.attestationRun rest
  get bs := do
    let (issue, bs) ← Wire.get (α := String) bs
    let (tree, bs) ← Wire.get (α := String) bs
    let (generation, bs) ← Wire.get (α := Int64) bs
    let (owner, bs) ← Wire.get (α := String) bs
    let (lingers, bs) ← Wire.get (α := Bool) bs
    let (mergerOwed, bs) ← Wire.get (α := Bool) bs
    let (receipts, bs) ← Wire.get (α := List MergerReceipt) bs
    let (attests, bs) ← Wire.get (α := Bool) bs
    let (evidence, bs) ← Wire.get (α := List Attestation) bs
    let (told, bs) ← Wire.get (α := List Told) bs
    let (pullRequest, bs) ← Wire.get (α := PullRequest) bs
    let (implementer, bs) ← Wire.get (α := String) bs
    let (movedAt, bs) ← Wire.get (α := Core.Time) bs
    let (tasks, bs) ← Wire.get (α := List Task) bs
    let (runs, bs) ← Wire.get (α := List Run) bs
    let (rows, bs) ← Wire.get (α := List Row) bs
    let (applied, bs) ← Wire.get (α := List Applied) bs
    let (owed, bs) ← Wire.get (α := List Owed) bs
    let (lastEffect, bs) ← Wire.get (α := Core.EffectID) bs
    let (outOfWorkflow, bs) ← Wire.get (α := Bool) bs
    let (ownArchitect, bs) ← Wire.get (α := String) bs
    let (childrenWait, bs) ← Wire.get (α := ChildrenWait) bs
    let (childrenWaitedAt, bs) ← Wire.get (α := Core.Time) bs
    let (openChildren, bs) ← Wire.get (α := List OpenChild) bs
    let (beneath, bs) ← Wire.get (α := List String) bs
    let (resting, bs) ← Wire.get (α := List RestingRoot) bs
    let (linked, bs) ← Wire.get (α := List PullRequest) bs
    let (closeHeld, bs) ← Wire.get (α := Bool) bs
    let (entries, bs) ← Wire.get (α := List RoleEntry) bs
    let (agentWaiters, bs) ← Wire.get (α := List AgentWaiter) bs
    let (runningAgentsKnown, bs) ← Wire.get (α := Bool) bs
    let (runningAgents, bs) ← Wire.get (α := List AgentOccupant) bs
    let (openRuns, bs) ← Wire.get (α := List OpenRun) bs
    let (treeWaits, bs) ← Wire.get (α := Bool) bs
    let (mergeCannotLand, bs) ← Wire.get (α := Bool) bs
    let (awaitingPerson, bs) ← Wire.get (α := Bool) bs
    let (ownState, bs) ← Wire.get (α := String) bs
    let (openStep, bs) ← Wire.get (α := StepEntry) bs
    let (lostWorkers, bs) ← Wire.get (α := List LostWorker) bs
    let (attestationRun, bs) ← Wire.get (α := Run) bs
    pure (⟨issue, tree, generation, owner, lingers, mergerOwed, receipts, attests, evidence, told,
      pullRequest, implementer, movedAt, tasks, runs, rows, applied, owed, lastEffect,
      outOfWorkflow, ownArchitect, childrenWait, childrenWaitedAt, openChildren, beneath, resting,
      linked, closeHeld, entries, agentWaiters, runningAgentsKnown, runningAgents, openRuns, treeWaits,
      mergeCannotLand, awaitingPerson, ownState, openStep, lostWorkers, attestationRun⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire AttestationRead where
  put x rest := Wire.put x.task <| Wire.put x.position <| Wire.put x.entry <| Wire.put x.attempt <|
    Wire.put x.head <| Wire.put x.inputs rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (position, bs) ← Wire.get (α := Int64) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (attempt, bs) ← Wire.get (α := Int64) bs
    let (head, bs) ← Wire.get (α := String) bs
    let (inputs, bs) ← Wire.get (α := List Input) bs
    pure (⟨task, position, entry, attempt, head, inputs⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Report where
  put x rest := Wire.put x.key <| Wire.put x.claim <| Wire.put x.role <| Wire.put x.task <|
    Wire.put x.generation <| Wire.put x.serving <| Wire.put x.claimHolds <| Wire.put x.entry <|
    Wire.put x.commit <| Wire.put x.verdict <| Wire.put x.summary <| Wire.put x.returnTo <|
    Wire.put x.failedTasks <| Wire.put x.body <| Wire.put x.record <|
    Wire.put x.version <| Wire.put x.session <| Wire.put x.gitHubUnread <| Wire.put x.rating <|
    Wire.put x.reason <| Wire.put x.mustRate <| Wire.put x.ownClaim <| Wire.put x.read rest
  get bs := do
    let (key, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (generation, bs) ← Wire.get (α := Int64) bs
    let (serving, bs) ← Wire.get (α := Int64) bs
    let (claimHolds, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (commit, bs) ← Wire.get (α := String) bs
    let (verdict, bs) ← Wire.get (α := String) bs
    let (summary, bs) ← Wire.get (α := String) bs
    let (returnTo, bs) ← Wire.get (α := Int64) bs
    let (failedTasks, bs) ← Wire.get (α := List String) bs
    let (body, bs) ← Wire.get (α := String) bs
    let (record, bs) ← Wire.get (α := String) bs
    let (version, bs) ← Wire.get (α := Int64) bs
    let (session, bs) ← Wire.get (α := String) bs
    let (gitHubUnread, bs) ← Wire.get (α := Bool) bs
    let (rating, bs) ← Wire.get (α := Int64) bs
    let (reason, bs) ← Wire.get (α := String) bs
    let (mustRate, bs) ← Wire.get (α := Bool) bs
    let (ownClaim, bs) ← Wire.get (α := Bool) bs
    let (read, bs) ← Wire.get (α := AttestationRead) bs
    pure (⟨key, claim, role, task, generation, serving, claimHolds, entry, commit, verdict, summary,
      returnTo, failedTasks, body, record, version, session, gitHubUnread, rating, reason,
      mustRate, ownClaim, read⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire WorkPoint where
  put x rest := Wire.put x.kind <| Wire.put x.subject <| Wire.put x.episode rest
  get bs := do
    let (kind, bs) ← Wire.get (α := String) bs
    let (subject, bs) ← Wire.get (α := String) bs
    let (episode, bs) ← Wire.get (α := Int64) bs
    pure (⟨kind, subject, episode⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Review where
  put x rest := Wire.put x.repo <| Wire.put x.number <| Wire.put x.id <| Wire.put x.state <| Wire.put x.head <|
    Wire.put x.base <| Wire.put x.author <| Wire.put x.canWrite <| Wire.put x.byApp <| Wire.put x.claim <|
    Wire.put x.entry <| Wire.put x.submitted <| Wire.put x.body rest
  get bs := do
    let (repo, bs) ← Wire.get (α := String) bs
    let (number, bs) ← Wire.get (α := Int64) bs
    let (id, bs) ← Wire.get (α := Int64) bs
    let (state, bs) ← Wire.get (α := String) bs
    let (head, bs) ← Wire.get (α := String) bs
    let (base, bs) ← Wire.get (α := String) bs
    let (author, bs) ← Wire.get (α := String) bs
    let (canWrite, bs) ← Wire.get (α := Bool) bs
    let (byApp, bs) ← Wire.get (α := Bool) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (submitted, bs) ← Wire.get (α := Core.Time) bs
    let (body, bs) ← Wire.get (α := String) bs
    pure (⟨repo, number, id, state, head, base, author, canWrite, byApp, claim, entry, submitted, body⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire PullRequestEvent where
  put x rest := Wire.put x.task <| Wire.put x.pullRequest <| Wire.put x.tells <|
    Wire.put x.cause <| Wire.put x.review <| Wire.put x.newWork rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (pullRequest, bs) ← Wire.get (α := PullRequest) bs
    let (tells, bs) ← Wire.get (α := Bool) bs
    let (cause, bs) ← Wire.get (α := String) bs
    let (review, bs) ← Wire.get (α := Review) bs
    let (newWork, bs) ← Wire.get (α := Bool) bs
    pure (⟨task, pullRequest, tells, cause, review, newWork⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Backward where
  put x rest := Wire.put x.task <| Wire.put x.role <| Wire.put x.to <| Wire.put x.returnTo <|
    Wire.put x.reason <| Wire.put x.by_ <| Wire.put x.entry <| Wire.put x.generation <| Wire.put x.run rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (to, bs) ← Wire.get (α := Phase) bs
    let (returnTo, bs) ← Wire.get (α := Int64) bs
    let (reason, bs) ← Wire.get (α := String) bs
    let (by_, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (generation, bs) ← Wire.get (α := Int64) bs
    let (run, bs) ← Wire.get (α := StepEntry) bs
    pure (⟨task, role, to, returnTo, reason, by_, entry, generation, run⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Retry where
  put x rest := Wire.put x.task <| Wire.put x.role <| Wire.put x.claim <| Wire.put x.fresh <|
    Wire.put x.reason rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (fresh, bs) ← Wire.get (α := Bool) bs
    let (reason, bs) ← Wire.get (α := String) bs
    pure (⟨task, role, claim, fresh, reason⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire WorkerLost where
  put x rest := Wire.put x.claim <| Wire.put x.role <| Wire.put x.limit rest
  get bs := do
    let (claim, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (limit, bs) ← Wire.get (α := Int64) bs
    pure (⟨claim, role, limit⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Event where
  put x rest := Wire.put x.kind <| Wire.put x.at <| Wire.put x.report <| Wire.put x.effect <|
    Wire.put x.point <| Wire.put x.pullRequest <| Wire.put x.agentGeneration <| Wire.put x.agentStart <|
    Wire.put x.starting <| Wire.put x.signOffTask <| Wire.put x.backward <| Wire.put x.retry <|
    Wire.put x.workerLost rest
  get bs := do
    let (kind, bs) ← Wire.get (α := EventKind) bs
    let (at_, bs) ← Wire.get (α := Core.Time) bs
    let (report, bs) ← Wire.get (α := Report) bs
    let (effect, bs) ← Wire.get (α := Core.EffectID) bs
    let (point, bs) ← Wire.get (α := WorkPoint) bs
    let (pullRequest, bs) ← Wire.get (α := PullRequestEvent) bs
    let (agentGeneration, bs) ← Wire.get (α := Int64) bs
    let (agentStart, bs) ← Wire.get (α := Owe) bs
    let (starting, bs) ← Wire.get (α := StartPlace) bs
    let (signOffTask, bs) ← Wire.get (α := String) bs
    let (backward, bs) ← Wire.get (α := Backward) bs
    let (retry, bs) ← Wire.get (α := Retry) bs
    let (workerLost, bs) ← Wire.get (α := WorkerLost) bs
    pure (⟨kind, at_, report, effect, point, pullRequest, agentGeneration, agentStart, starting, signOffTask, backward,
      retry, workerLost⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire StepRecord where
  put x rest := Wire.put x.task <| Wire.put x.place <| Wire.put x.role <| Wire.put x.claim <|
    Wire.put x.entry <| Wire.put x.result <| Wire.put x.returnedTo <| Wire.put x.record <|
    Wire.put x.commit <| Wire.put x.rating <| Wire.put x.reason <| Wire.put x.generation rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (claim, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (result, bs) ← Wire.get (α := String) bs
    let (returnedTo, bs) ← Wire.get (α := Int64) bs
    let (record, bs) ← Wire.get (α := String) bs
    let (commit, bs) ← Wire.get (α := String) bs
    let (rating, bs) ← Wire.get (α := Int64) bs
    let (reason, bs) ← Wire.get (α := String) bs
    let (generation, bs) ← Wire.get (α := Int64) bs
    pure (⟨task, place, role, claim, entry, result, returnedTo, record, commit, rating, reason, generation⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire PullRequestKey where
  put x rest := Wire.put x.repo <| Wire.put x.number rest
  get bs := do
    let (repo, bs) ← Wire.get (α := String) bs
    let (number, bs) ← Wire.get (α := Int64) bs
    pure (⟨repo, number⟩, bs)
  get_put x rest := by simp [bind, Option.bind]


instance : Wire Tell where
  put x rest := Wire.put x.claim <| Wire.put x.role <| Wire.put x.task <| Wire.put x.why rest
  get bs := do
    let (claim, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (why, bs) ← Wire.get (α := String) bs
    pure (⟨claim, role, task, why⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire LateReview where
  put x rest := Wire.put x.claim <| Wire.put x.role <| Wire.put x.task <| Wire.put x.reviewed <|
    Wire.put x.report <| Wire.put x.reviewHead <| Wire.put x.reviewBody rest
  get bs := do
    let (claim, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (reviewed, bs) ← Wire.get (α := String) bs
    let (report, bs) ← Wire.get (α := Handoff) bs
    let (reviewHead, bs) ← Wire.get (α := String) bs
    let (reviewBody, bs) ← Wire.get (α := String) bs
    pure (⟨claim, role, task, reviewed, report, reviewHead, reviewBody⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire ReadInputs where
  put x rest := Wire.put x.task <| Wire.put x.attempt <| Wire.put x.position <| Wire.put x.entry rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (attempt, bs) ← Wire.get (α := Int64) bs
    let (position, bs) ← Wire.get (α := Int64) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    pure (⟨task, attempt, position, entry⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Join where
  put x rest := Wire.put x.task <| Wire.put x.attempt <| Wire.put x.role <| Wire.put x.place <|
    Wire.put x.phase <| Wire.put x.from <| Wire.put x.reason <| Wire.put x.carried rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (attempt, bs) ← Wire.get (α := Int64) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (phase, bs) ← Wire.get (α := Phase) bs
    let (from_, bs) ← Wire.get (α := Phase) bs
    let (reason, bs) ← Wire.get (α := String) bs
    let (carried, bs) ← Wire.get (α := Bool) bs
    pure (⟨task, attempt, role, place, phase, from_, reason, carried⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Message where
  put x rest := Wire.put x.to <| Wire.put x.role <| Wire.put x.body rest
  get bs := do
    let (to, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (body, bs) ← Wire.get (α := String) bs
    pure (⟨to, role, body⟩, bs)
  get_put x rest := by simp [bind, Option.bind]


instance : Wire Notice where
  put x rest := Wire.put x.to <| Wire.put x.kind <| Wire.put x.task <| Wire.put x.place <|
    Wire.put x.why <| Wire.put x.role <| Wire.put x.phase <| Wire.put x.summary <|
    Wire.put x.verdict <| Wire.put x.topic rest
  get bs := do
    let (to, bs) ← Wire.get (α := String) bs
    let (kind, bs) ← Wire.get (α := String) bs
    let (task, bs) ← Wire.get (α := String) bs
    let (place, bs) ← Wire.get (α := Int64) bs
    let (why, bs) ← Wire.get (α := String) bs
    let (role, bs) ← Wire.get (α := String) bs
    let (phase, bs) ← Wire.get (α := Phase) bs
    let (summary, bs) ← Wire.get (α := String) bs
    let (verdict, bs) ← Wire.get (α := String) bs
    let (topic, bs) ← Wire.get (α := String) bs
    pure (⟨to, kind, task, place, why, role, phase, summary, verdict, topic⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Refusal where
  put x rest := Wire.put x.status <| Wire.put x.code <| Wire.put x.words <| Wire.put x.unspent rest
  get bs := do
    let (status, bs) ← Wire.get (α := Int64) bs
    let (code, bs) ← Wire.get (α := String) bs
    let (words, bs) ← Wire.get (α := String) bs
    let (unspent, bs) ← Wire.get (α := Bool) bs
    pure (⟨status, code, words, unspent⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire ApprovalBinding where
  put x rest := Wire.put x.task <| Wire.put x.head <| Wire.put x.entry <| Wire.put x.pullRequest rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (head, bs) ← Wire.get (α := String) bs
    let (entry, bs) ← Wire.get (α := Int64) bs
    let (pullRequest, bs) ← Wire.get (α := Int64) bs
    pure (⟨task, head, entry, pullRequest⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire ReadForward where
  put x rest := Wire.put x.task <| Wire.put x.from <| Wire.put x.to rest
  get bs := do
    let (task, bs) ← Wire.get (α := String) bs
    let (from_, bs) ← Wire.get (α := String) bs
    let (to, bs) ← Wire.get (α := String) bs
    pure (⟨task, from_, to⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Wire Effect where
  put x rest := Wire.put x.id <| Wire.put x.kind <| Wire.put x.owe <| Wire.put x.notice <|
    Wire.put x.refuse <| Wire.put x.open <| Wire.put x.close <| Wire.put x.moot <|
    Wire.put x.step <| Wire.put x.read <| Wire.put x.merge <| Wire.put x.tell <| Wire.put x.late <|
    Wire.put x.inputs <| Wire.put x.join <| Wire.put x.agentWait <| Wire.put x.message <| Wire.put x.bind <|
    Wire.put x.forward rest
  get bs := do
    let (id, bs) ← Wire.get (α := Core.EffectID) bs
    let (kind, bs) ← Wire.get (α := EffectKind) bs
    let (owe, bs) ← Wire.get (α := Owe) bs
    let (notice, bs) ← Wire.get (α := Notice) bs
    let (refuse, bs) ← Wire.get (α := Refusal) bs
    let (o, bs) ← Wire.get (α := Core.Open) bs
    let (close, bs) ← Wire.get (α := Core.Close) bs
    let (moot, bs) ← Wire.get (α := Core.Moot) bs
    let (step, bs) ← Wire.get (α := StepRecord) bs
    let (read, bs) ← Wire.get (α := PullRequestKey) bs
    let (merge, bs) ← Wire.get (α := PullRequestKey) bs
    let (tell, bs) ← Wire.get (α := Tell) bs
    let (late, bs) ← Wire.get (α := LateReview) bs
    let (inputs, bs) ← Wire.get (α := ReadInputs) bs
    let (join, bs) ← Wire.get (α := Join) bs
    let (agentWait, bs) ← Wire.get (α := AgentWaitIdentity) bs
    let (message, bs) ← Wire.get (α := Message) bs
    let (approvalBinding, bs) ← Wire.get (α := ApprovalBinding) bs
    let (forward, bs) ← Wire.get (α := ReadForward) bs
    pure (⟨id, kind, owe, notice, refuse, o, close, moot, step, read, merge, tell, late, inputs, join,
      agentWait, message, approvalBinding, forward⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

/-! ## Each instance's law, by name -/

theorem state_get_put (v : State) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem pullRequest_get_put (v : PullRequest) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem task_get_put (v : Task) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem lineStep_get_put (v : LineStep) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem run_get_put (v : Run) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem row_get_put (v : Row) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem applied_get_put (v : Applied) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem owed_get_put (v : Owed) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem event_get_put (v : Event) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem report_get_put (v : Report) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem effect_get_put (v : Effect) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem owe_get_put (v : Owe) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem handoff_get_put (v : Handoff) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem notice_get_put (v : Notice) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem refusal_get_put (v : Refusal) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem workPoint_get_put (v : WorkPoint) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem mergerReceipt_get_put (v : MergerReceipt) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem attestation_get_put (v : Attestation) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem told_get_put (v : Told) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem mergeForward_get_put (v : MergeForward) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem landedMergeForward_get_put (v : LandedMergeForward) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem push_get_put (v : Push) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem reviewDecision_get_put (v : ReviewDecision) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem deferredStuck_get_put (v : DeferredStuck) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem stuckTold_get_put (v : StuckTold) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem childrenWait_get_put (v : ChildrenWait) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem openChild_get_put (v : OpenChild) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem restingRoot_get_put (v : RestingRoot) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem input_get_put (v : Input) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem reviewRead_get_put (v : ReviewRead) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem attestationRead_get_put (v : AttestationRead) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem pullRequestEvent_get_put (v : PullRequestEvent) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem approval_get_put (v : Approval) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem review_get_put (v : Review) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem stepRecord_get_put (v : StepRecord) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem pullRequestKey_get_put (v : PullRequestKey) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem tell_get_put (v : Tell) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem lateReview_get_put (v : LateReview) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem readInputs_get_put (v : ReadInputs) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem join_get_put (v : Join) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem message_get_put (v : Message) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem failedInput_get_put (v : FailedInput) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem stepEntry_get_put (v : StepEntry) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem backward_get_put (v : Backward) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem retry_get_put (v : Retry) (rest : List UInt8) : Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem workerLost_get_put (v : WorkerLost) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem forward_get_put (v : Forward) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest
theorem readForward_get_put (v : ReadForward) (rest : List UInt8) :
    Wire.get (Wire.put v rest) = some (v, rest) :=
  Wire.get_put v rest

/-! ## Marks: a record at place `p` marks its field `j` at place `p + j` -/

instance : Mark MergerReceipt where
  mark p x := ⟨Mark.mark (p + 1) x.claim, Mark.mark (p + 2) x.commit, Mark.mark (p + 3) x.generation,
    Mark.mark (p + 4) x.entry⟩

instance : Mark Attestation where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.attester, Mark.mark (p + 3) x.position,
    Mark.mark (p + 4) x.entry, Mark.mark (p + 5) x.stepID, Mark.mark (p + 6) x.attempt,
    Mark.mark (p + 7) x.sourceHead, Mark.mark (p + 8) x.readHead, Mark.mark (p + 9) x.verdict,
    Mark.mark (p + 10) x.report⟩

instance : Mark Told where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.key⟩

instance : Mark LandedMergeForward where
  mark p x := ⟨Mark.mark (p + 1) x.head, Mark.mark (p + 2) x.landed⟩

instance : Mark MergeForward where
  mark p x := ⟨Mark.mark (p + 1) x.head, Mark.mark (p + 2) x.base, Mark.mark (p + 3) x.role,
    Mark.mark (p + 4) x.phase, Mark.mark (p + 5) x.own, Mark.mark (p + 6) x.landed,
    Mark.mark (p + 7) x.earlier, Mark.mark (p + 8) x.withdrawn⟩

instance : Mark Push where
  mark p x := ⟨Mark.mark (p + 1) x.before, Mark.mark (p + 2) x.sha⟩

instance : Mark DeferredStuck where
  mark p x := ⟨Mark.mark (p + 1) x.repo, Mark.mark (p + 2) x.number, Mark.mark (p + 3) x.head,
    Mark.mark (p + 4) x.record, Mark.mark (p + 5) x.version⟩

instance : Mark StuckTold where
  mark p x := ⟨Mark.mark (p + 1) x.state, Mark.mark (p + 2) x.hold⟩

instance : Mark ReviewDecision where
  mark p x := ⟨Mark.mark (p + 1) x.state, Mark.mark (p + 2) x.head, Mark.mark (p + 3) x.body,
    Mark.mark (p + 4) x.person, Mark.mark (p + 5) x.refused, Mark.mark (p + 6) x.deferred,
    Mark.mark (p + 7) x.toldHead, Mark.mark (p + 8) x.toldState, Mark.mark (p + 9) x.told,
    Mark.mark (p + 10) x.review, Mark.mark (p + 11) x.entry, Mark.mark (p + 12) x.base,
    Mark.mark (p + 13) x.stuck⟩

instance : Mark Approval where
  mark p x := ⟨Mark.mark (p + 1) x.yes, Mark.mark (p + 2) x.head⟩

instance : Mark PullRequest where
  mark p x := ⟨Mark.mark (p + 1) x.state, Mark.mark (p + 2) x.head, Mark.mark (p + 3) x.draft,
    Mark.mark (p + 4) x.repo, Mark.mark (p + 5) x.number, Mark.mark (p + 6) x.task, Mark.mark (p + 7) x.branch,
    Mark.mark (p + 8) x.mergedIntoIssueBase, Mark.mark (p + 9) x.workingCopy,
    Mark.mark (p + 10) x.mergeForward, Mark.mark (p + 11) x.pushes, Mark.mark (p + 12) x.mergeState,
    Mark.mark (p + 13) x.mergeability, Mark.mark (p + 14) x.headChecks, Mark.mark (p + 15) x.checks,
    Mark.mark (p + 16) x.reviewRequests, Mark.mark (p + 17) x.reviewRequestsRead,
    Mark.mark (p + 18) x.nullMergeableReads, Mark.mark (p + 19) x.nullMergeableSince,
    Mark.mark (p + 20) x.stateReadAt, Mark.mark (p + 21) x.evidenceReadAt,
    Mark.mark (p + 22) x.conflictRead, Mark.mark (p + 23) x.conflictingHead,
    Mark.mark (p + 24) x.decision, Mark.mark (p + 25) x.base, Mark.mark (p + 26) x.seenAt,
    Mark.mark (p + 27) x.seenId, Mark.mark (p + 28) x.approval, Mark.mark (p + 29) x.resetWhy,
    Mark.mark (p + 30) x.mergerTold, Mark.mark (p + 31) x.commentReviews⟩

instance : Mark ChildrenWait where
  mark p x := ⟨Mark.mark (p + 1) x.owner, Mark.mark (p + 2) x.start, Mark.mark (p + 3) x.reason,
    Mark.mark (p + 4) x.since, Mark.mark (p + 5) x.children⟩

instance : Mark OpenChild where
  mark p x := ⟨Mark.mark (p + 1) x.key, Mark.mark (p + 2) x.status, Mark.mark (p + 3) x.cycle⟩

instance : Mark RestingRoot where
  mark p x := ⟨Mark.mark (p + 1) x.key, Mark.mark (p + 2) x.steps, Mark.mark (p + 3) x.phase⟩

instance : Mark Input where
  mark p x := ⟨Mark.mark (p + 1) x.key, Mark.mark (p + 2) x.head⟩

instance : Mark LineStep where
  mark p x := ⟨Mark.mark (p + 1) x.phase, Mark.mark (p + 2) x.role, Mark.mark (p + 3) x.claim,
    Mark.mark (p + 4) x.implements, Mark.mark (p + 5) x.attests, Mark.mark (p + 6) x.type,
    Mark.mark (p + 7) x.owner, Mark.mark (p + 8) x.agent, Mark.mark (p + 9) x.claimAgent, Mark.mark (p + 10) x.key⟩

instance : Mark Forward where
  mark p x := ⟨Mark.mark (p + 1) x.from, Mark.mark (p + 2) x.to, Mark.mark (p + 3) x.carries⟩

instance : Mark Task where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.line, Mark.mark (p + 3) x.at,
    Mark.mark (p + 4) x.state, Mark.mark (p + 5) x.pass,
    Mark.mark (p + 6) x.ownersRetro, Mark.mark (p + 7) x.retroHeldTold, Mark.mark (p + 8) x.needs,
    Mark.mark (p + 9) x.passedHead, Mark.mark (p + 10) x.joinedHead,
    Mark.mark (p + 11) x.joinedInputs, Mark.mark (p + 12) x.joinAttempt, Mark.mark (p + 13) x.wait,
    Mark.mark (p + 14) x.joinBlocked, Mark.mark (p + 15) x.joinUnqueued, Mark.mark (p + 16) x.pullState,
    Mark.mark (p + 17) x.pullHead, Mark.mark (p + 18) x.pullMergeForward, Mark.mark (p + 19) x.pullMergedIntoIssueBase,
    Mark.mark (p + 20) x.agentHeldByChildren, Mark.mark (p + 21) x.retroHeldMovedBack,
<<<<<<< HEAD
    Mark.mark (p + 22) x.passedHeadOnMain, Mark.mark (p + 23) x.reruns, Mark.mark (p + 24) x.rerunWhy,
    Mark.mark (p + 25) x.mergePull, Mark.mark (p + 26) x.mergePullHead, Mark.mark (p + 27) x.round,
    Mark.mark (p + 28) x.readCompared, Mark.mark (p + 29) x.readComparedKnown, Mark.mark (p + 30) x.pullRepo,
    Mark.mark (p + 31) x.pullNumber, Mark.mark (p + 32) x.forward⟩

instance : Mark PullRead where
  mark p x := ⟨Mark.mark (p + 1) x.repo, Mark.mark (p + 2) x.number, Mark.mark (p + 3) x.head⟩
||||||| merged common ancestors
    Mark.mark (p + 22) x.passedHeadOnMain, Mark.mark (p + 23) x.readCompared, Mark.mark (p + 24) x.readComparedKnown,
    Mark.mark (p + 25) x.pullRepo, Mark.mark (p + 26) x.pullNumber⟩
||||||||| a159b46f0b1d2
    Mark.mark (p + 20) x.agentHeldByChildren, Mark.mark (p + 21) x.passedHeadOnMain, Mark.mark (p + 22) x.readCompared,
    Mark.mark (p + 23) x.readComparedKnown, Mark.mark (p + 24) x.pullRepo, Mark.mark (p + 25) x.pullNumber⟩
=========
    Mark.mark (p + 20) x.agentHeldByChildren, Mark.mark (p + 21) x.passedHeadOnMain, Mark.mark (p + 22) x.readCompared,
    Mark.mark (p + 23) x.readComparedKnown, Mark.mark (p + 24) x.pullRepo, Mark.mark (p + 25) x.pullNumber,
    Mark.mark (p + 26) x.forward⟩
>>>>>>>>> Temporary merge branch 2
=======
    Mark.mark (p + 22) x.passedHeadOnMain, Mark.mark (p + 23) x.readCompared, Mark.mark (p + 24) x.readComparedKnown,
    Mark.mark (p + 25) x.pullRepo, Mark.mark (p + 26) x.pullNumber, Mark.mark (p + 27) x.forward,
    Mark.mark (p + 28) x.pullRequestWork⟩
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

instance : Mark Run where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.place, Mark.mark (p + 3) x.role,
    Mark.mark (p + 4) x.claim, Mark.mark (p + 5) x.entry, Mark.mark (p + 6) x.stepID,
    Mark.mark (p + 7) x.movedBack, Mark.mark (p + 8) x.given, Mark.mark (p + 9) x.reviewed,
    Mark.mark (p + 10) x.phase, Mark.mark (p + 11) x.reviewType, Mark.mark (p + 12) x.beforeWait,
    Mark.mark (p + 13) x.raisedAt, Mark.mark (p + 14) x.pullRequest, Mark.mark (p + 15) x.linkedPulls⟩

instance : Mark ReviewRead where
  mark p x := ⟨Mark.mark (p + 1) x.claim, Mark.mark (p + 2) x.head, Mark.mark (p + 3) x.entry⟩

instance : Mark Row where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.place, Mark.mark (p + 3) x.role,
    Mark.mark (p + 4) x.claim, Mark.mark (p + 5) x.commit, Mark.mark (p + 6) x.verdict,
    Mark.mark (p + 7) x.summary, Mark.mark (p + 8) x.record, Mark.mark (p + 9) x.version,
    Mark.mark (p + 10) x.report, Mark.mark (p + 11) x.session, Mark.mark (p + 12) x.completed,
    Mark.mark (p + 13) x.failedTasks, Mark.mark (p + 14) x.decision, Mark.mark (p + 15) x.rating,
    Mark.mark (p + 16) x.reason, Mark.mark (p + 17) x.reviewedHead, Mark.mark (p + 18) x.reviews⟩

instance : Mark Applied where
  mark p x := ⟨Mark.mark (p + 1) x.key, Mark.mark (p + 2) x.report⟩

instance : Mark Owed where
  mark p x := ⟨Mark.mark (p + 1) x.effect, Mark.mark (p + 2) x.claim, Mark.mark (p + 3) x.task,
    Mark.mark (p + 4) x.place, Mark.mark (p + 5) x.role, Mark.mark (p + 6) x.entry⟩

instance : Mark RoleEntry where
  mark p x := ⟨Mark.mark (p + 1) x.role, Mark.mark (p + 2) x.entry⟩

instance : Mark Handoff where
  mark p x := ⟨Mark.mark (p + 1) x.word, Mark.mark (p + 2) x.version, Mark.mark (p + 3) x.role,
    Mark.mark (p + 4) x.session, Mark.mark (p + 5) x.head, Mark.mark (p + 6) x.verdict,
    Mark.mark (p + 7) x.summary, Mark.mark (p + 8) x.body, Mark.mark (p + 9) x.record⟩
instance : Mark FailedInput where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.place, Mark.mark (p + 3) x.input,
    Mark.mark (p + 4) x.head, Mark.mark (p + 5) x.reviewHead, Mark.mark (p + 6) x.reviewBody,
    Mark.mark (p + 7) x.lacking, Mark.mark (p + 8) x.unread, Mark.mark (p + 9) x.moved⟩

instance : Mark Owe where
  mark p x := ⟨Mark.mark (p + 1) x.claim, Mark.mark (p + 2) x.role, Mark.mark (p + 3) x.task,
    Mark.mark (p + 4) x.place, Mark.mark (p + 5) x.phase, Mark.mark (p + 6) x.entry,
    Mark.mark (p + 7) x.movedBack, Mark.mark (p + 8) x.report, Mark.mark (p + 9) x.reason,
    Mark.mark (p + 10) x.failed, Mark.mark (p + 11) x.resent, Mark.mark (p + 12) x.fromAgentWait,
    Mark.mark (p + 13) x.accepted, Mark.mark (p + 14) x.fresh⟩
instance : Mark AgentOccupant where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.place, Mark.mark (p + 3) x.agent,
    Mark.mark (p + 4) x.claimAgent, Mark.mark (p + 5) x.childrenHeld⟩

instance : Mark OpenRun where
  mark p x := ⟨Mark.mark (p + 1) x.generation, Mark.mark (p + 2) x.task, Mark.mark (p + 3) x.place,
    Mark.mark (p + 4) x.role, Mark.mark (p + 5) x.claim, Mark.mark (p + 6) x.entry, Mark.mark (p + 7) x.retroOpen⟩

instance : Mark StartPlace where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.place, Mark.mark (p + 3) x.entry, Mark.mark (p + 4) x.role⟩

instance : Mark AgentWaiter where
  mark p x := ⟨Mark.mark (p + 1) x.generation, Mark.mark (p + 2) x.task, Mark.mark (p + 3) x.place,
    Mark.mark (p + 4) x.role, Mark.mark (p + 5) x.claim, Mark.mark (p + 6) x.agent,
    Mark.mark (p + 7) x.claimAgent, Mark.mark (p + 8) x.since, Mark.mark (p + 9) x.episode,
    Mark.mark (p + 10) x.childrenHeld, Mark.mark (p + 11) x.start⟩

instance : Mark AgentWaitIdentity where
  mark p x := ⟨Mark.mark (p + 1) x.generation, Mark.mark (p + 2) x.since,
    Mark.mark (p + 3) x.agent, Mark.mark (p + 4) x.claimAgent⟩

instance : Mark StepEntry where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.kind, Mark.mark (p + 3) x.place,
    Mark.mark (p + 4) x.starts⟩

instance : Mark LostWorker where
  mark p x := ⟨Mark.mark (p + 1) x.claim, Mark.mark (p + 2) x.task, Mark.mark (p + 3) x.place,
    Mark.mark (p + 4) x.entry, Mark.mark (p + 5) x.at, Mark.mark (p + 6) x.n⟩

instance : Mark State where
  mark p x := ⟨Mark.mark (p + 1) x.issue, Mark.mark (p + 2) x.tree, Mark.mark (p + 3) x.generation,
    Mark.mark (p + 4) x.owner, Mark.mark (p + 5) x.lingers, Mark.mark (p + 6) x.mergerOwed,
    Mark.mark (p + 7) x.receipts, Mark.mark (p + 8) x.attests, Mark.mark (p + 9) x.evidence,
    Mark.mark (p + 10) x.told, Mark.mark (p + 11) x.pullRequest, Mark.mark (p + 12) x.implementer,
    Mark.mark (p + 13) x.movedAt, Mark.mark (p + 14) x.tasks, Mark.mark (p + 15) x.runs,
    Mark.mark (p + 16) x.rows, Mark.mark (p + 17) x.applied, Mark.mark (p + 18) x.owed,
<<<<<<< HEAD
    Mark.mark (p + 19) x.lastEffect, Mark.mark (p + 20) x.planRoles,
    Mark.mark (p + 21) x.outOfWorkflow, Mark.mark (p + 22) x.ownArchitect,
    Mark.mark (p + 23) x.childrenWait, Mark.mark (p + 24) x.childrenWaitedAt,
    Mark.mark (p + 25) x.openChildren, Mark.mark (p + 26) x.beneath, Mark.mark (p + 27) x.resting,
    Mark.mark (p + 28) x.linked, Mark.mark (p + 29) x.closeHeld,
    Mark.mark (p + 30) x.entries, Mark.mark (p + 31) x.agentWaiters,
    Mark.mark (p + 32) x.runningAgentsKnown, Mark.mark (p + 33) x.runningAgents,
    Mark.mark (p + 34) x.openRuns, Mark.mark (p + 35) x.treeWaits, Mark.mark (p + 36) x.mergeCannotLand,
    Mark.mark (p + 37) x.awaitingPerson, Mark.mark (p + 38) x.ownState, Mark.mark (p + 39) x.openStep,
    Mark.mark (p + 40) x.lostWorkers, Mark.mark (p + 41) x.attestationRun⟩
||||||| merged common ancestors
    Mark.mark (p + 19) x.lastEffect, Mark.mark (p + 20) x.planRoles,
    Mark.mark (p + 21) x.outOfWorkflow, Mark.mark (p + 22) x.ownArchitect,
    Mark.mark (p + 23) x.childrenWait, Mark.mark (p + 24) x.childrenWaitedAt,
    Mark.mark (p + 25) x.openChildren, Mark.mark (p + 26) x.beneath, Mark.mark (p + 27) x.resting,
    Mark.mark (p + 28) x.linked, Mark.mark (p + 29) x.closeHeld,
    Mark.mark (p + 30) x.entries, Mark.mark (p + 31) x.agentWaiters,
    Mark.mark (p + 32) x.runningAgentsKnown, Mark.mark (p + 33) x.runningAgents,
    Mark.mark (p + 34) x.openRuns, Mark.mark (p + 35) x.treeWaits, Mark.mark (p + 36) x.mergeCannotLand,
    Mark.mark (p + 37) x.openStep, Mark.mark (p + 38) x.lostWorkers⟩
=======
    Mark.mark (p + 19) x.lastEffect,
    Mark.mark (p + 20) x.outOfWorkflow, Mark.mark (p + 21) x.ownArchitect,
    Mark.mark (p + 22) x.childrenWait, Mark.mark (p + 23) x.childrenWaitedAt,
    Mark.mark (p + 24) x.openChildren, Mark.mark (p + 25) x.beneath, Mark.mark (p + 26) x.resting,
    Mark.mark (p + 27) x.linked, Mark.mark (p + 28) x.closeHeld,
    Mark.mark (p + 29) x.entries, Mark.mark (p + 30) x.agentWaiters,
    Mark.mark (p + 31) x.runningAgentsKnown, Mark.mark (p + 32) x.runningAgents,
    Mark.mark (p + 33) x.openRuns, Mark.mark (p + 34) x.treeWaits, Mark.mark (p + 35) x.mergeCannotLand,
    Mark.mark (p + 36) x.openStep, Mark.mark (p + 37) x.lostWorkers⟩
>>>>>>> 547127feac86971aed9b1fa7562948293e53745d

instance : Mark AttestationRead where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.position, Mark.mark (p + 3) x.entry,
    Mark.mark (p + 4) x.attempt, Mark.mark (p + 5) x.head, Mark.mark (p + 6) x.inputs⟩

instance : Mark Report where
  mark p x := ⟨Mark.mark (p + 1) x.key, Mark.mark (p + 2) x.claim, Mark.mark (p + 3) x.role,
    Mark.mark (p + 4) x.task, Mark.mark (p + 5) x.generation, Mark.mark (p + 6) x.serving,
    Mark.mark (p + 7) x.claimHolds, Mark.mark (p + 8) x.entry, Mark.mark (p + 9) x.commit,
    Mark.mark (p + 10) x.verdict, Mark.mark (p + 11) x.summary, Mark.mark (p + 12) x.returnTo,
    Mark.mark (p + 13) x.failedTasks, Mark.mark (p + 14) x.body,
    Mark.mark (p + 15) x.record, Mark.mark (p + 16) x.version, Mark.mark (p + 17) x.session,
    Mark.mark (p + 18) x.gitHubUnread, Mark.mark (p + 19) x.rating, Mark.mark (p + 20) x.reason,
    Mark.mark (p + 21) x.mustRate, Mark.mark (p + 22) x.ownClaim, Mark.mark (p + 23) x.read⟩

instance : Mark WorkPoint where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.subject, Mark.mark (p + 3) x.episode⟩

instance : Mark Review where
  mark p x := ⟨Mark.mark (p + 1) x.repo, Mark.mark (p + 2) x.number, Mark.mark (p + 3) x.id,
    Mark.mark (p + 4) x.state, Mark.mark (p + 5) x.head, Mark.mark (p + 6) x.base, Mark.mark (p + 7) x.author,
    Mark.mark (p + 8) x.canWrite, Mark.mark (p + 9) x.byApp, Mark.mark (p + 10) x.claim,
    Mark.mark (p + 11) x.entry, Mark.mark (p + 12) x.submitted, Mark.mark (p + 13) x.body⟩

instance : Mark PullRequestEvent where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.pullRequest, Mark.mark (p + 3) x.tells,
    Mark.mark (p + 4) x.cause, Mark.mark (p + 5) x.review, Mark.mark (p + 6) x.newWork⟩

instance : Mark Backward where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.role, Mark.mark (p + 3) x.to,
    Mark.mark (p + 4) x.returnTo, Mark.mark (p + 5) x.reason, Mark.mark (p + 6) x.by_,
    Mark.mark (p + 7) x.entry, Mark.mark (p + 8) x.generation, Mark.mark (p + 9) x.run⟩

instance : Mark Retry where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.role, Mark.mark (p + 3) x.claim,
    Mark.mark (p + 4) x.fresh, Mark.mark (p + 5) x.reason⟩

instance : Mark WorkerLost where
  mark p x := ⟨Mark.mark (p + 1) x.claim, Mark.mark (p + 2) x.role, Mark.mark (p + 3) x.limit⟩

instance : Mark Event where
  mark p x := ⟨Mark.mark (p + 1) x.kind, Mark.mark (p + 2) x.at, Mark.mark (p + 3) x.report,
    Mark.mark (p + 4) x.effect, Mark.mark (p + 5) x.point, Mark.mark (p + 6) x.pullRequest,
    Mark.mark (p + 7) x.agentGeneration, Mark.mark (p + 8) x.agentStart, Mark.mark (p + 9) x.starting,
    Mark.mark (p + 10) x.signOffTask, Mark.mark (p + 11) x.backward, Mark.mark (p + 12) x.retry,
    Mark.mark (p + 13) x.workerLost⟩

instance : Mark StepRecord where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.place, Mark.mark (p + 3) x.role,
    Mark.mark (p + 4) x.claim, Mark.mark (p + 5) x.entry, Mark.mark (p + 6) x.result,
    Mark.mark (p + 7) x.returnedTo, Mark.mark (p + 8) x.record, Mark.mark (p + 9) x.commit,
    Mark.mark (p + 10) x.rating, Mark.mark (p + 11) x.reason, Mark.mark (p + 12) x.generation⟩

instance : Mark PullRequestKey where
  mark p x := ⟨Mark.mark (p + 1) x.repo, Mark.mark (p + 2) x.number⟩


instance : Mark Tell where
  mark p x := ⟨Mark.mark (p + 1) x.claim, Mark.mark (p + 2) x.role, Mark.mark (p + 3) x.task,
    Mark.mark (p + 4) x.why⟩

instance : Mark LateReview where
  mark p x := ⟨Mark.mark (p + 1) x.claim, Mark.mark (p + 2) x.role, Mark.mark (p + 3) x.task,
    Mark.mark (p + 4) x.reviewed, Mark.mark (p + 5) x.report, Mark.mark (p + 6) x.reviewHead,
    Mark.mark (p + 7) x.reviewBody⟩

instance : Mark ReadInputs where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.attempt, Mark.mark (p + 3) x.position,
    Mark.mark (p + 4) x.entry⟩

instance : Mark Join where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.attempt, Mark.mark (p + 3) x.role,
    Mark.mark (p + 4) x.place, Mark.mark (p + 5) x.phase, Mark.mark (p + 6) x.from,
    Mark.mark (p + 7) x.reason, Mark.mark (p + 8) x.carried⟩

instance : Mark Message where
  mark p x := ⟨Mark.mark (p + 1) x.to, Mark.mark (p + 2) x.role, Mark.mark (p + 3) x.body⟩

instance : Mark ReadForward where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.from, Mark.mark (p + 3) x.to⟩

instance : Mark Notice where
  mark p x := ⟨Mark.mark (p + 1) x.to, Mark.mark (p + 2) x.kind, Mark.mark (p + 3) x.task,
    Mark.mark (p + 4) x.place, Mark.mark (p + 5) x.why, Mark.mark (p + 6) x.role,
    Mark.mark (p + 7) x.phase, Mark.mark (p + 8) x.summary, Mark.mark (p + 9) x.verdict,
    Mark.mark (p + 10) x.topic⟩

instance : Mark Refusal where
  mark p x := ⟨Mark.mark (p + 1) x.status, Mark.mark (p + 2) x.code, Mark.mark (p + 3) x.words,
    Mark.mark (p + 4) x.unspent⟩

instance : Mark ApprovalBinding where
  mark p x := ⟨Mark.mark (p + 1) x.task, Mark.mark (p + 2) x.head, Mark.mark (p + 3) x.entry,
    Mark.mark (p + 4) x.pullRequest⟩

instance : Mark Effect where
  mark p x := ⟨Mark.mark (p + 1) x.id, Mark.mark (p + 2) x.kind, Mark.mark (p + 3) x.owe,
    Mark.mark (p + 4) x.notice, Mark.mark (p + 5) x.refuse, Mark.mark (p + 6) x.open,
    Mark.mark (p + 7) x.close, Mark.mark (p + 8) x.moot, Mark.mark (p + 9) x.step,
    Mark.mark (p + 10) x.read, Mark.mark (p + 11) x.merge, Mark.mark (p + 12) x.tell,
    Mark.mark (p + 13) x.late, Mark.mark (p + 14) x.inputs, Mark.mark (p + 15) x.join,
    Mark.mark (p + 16) x.agentWait, Mark.mark (p + 17) x.message, Mark.mark (p + 18) x.bind,
    Mark.mark (p + 19) x.forward⟩

/-! ## The axioms check: `lake build` fails when a law rests on any other axiom -/

/-- info: 'Workflow.state_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms state_get_put
/-- info: 'Workflow.pullRequest_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequest_get_put
/-- info: 'Workflow.task_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms task_get_put
/-- info: 'Workflow.lineStep_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lineStep_get_put
/-- info: 'Workflow.run_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms run_get_put
/-- info: 'Workflow.row_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms row_get_put
/-- info: 'Workflow.applied_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms applied_get_put
/-- info: 'Workflow.owed_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owed_get_put
/-- info: 'Workflow.event_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms event_get_put
/-- info: 'Workflow.report_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms report_get_put
/-- info: 'Workflow.effect_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms effect_get_put
/-- info: 'Workflow.owe_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms owe_get_put
/-- info: 'Workflow.handoff_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms handoff_get_put
/-- info: 'Workflow.notice_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms notice_get_put
/-- info: 'Workflow.refusal_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refusal_get_put
/-- info: 'Workflow.workPoint_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workPoint_get_put
/-- info: 'Workflow.mergerReceipt_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergerReceipt_get_put
/-- info: 'Workflow.attestation_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestation_get_put
/-- info: 'Workflow.told_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms told_get_put
/-- info: 'Workflow.mergeForward_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms mergeForward_get_put
/-- info: 'Workflow.landedMergeForward_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms landedMergeForward_get_put
/-- info: 'Workflow.push_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms push_get_put
/-- info: 'Workflow.reviewDecision_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewDecision_get_put
/-- info: 'Workflow.deferredStuck_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms deferredStuck_get_put
/-- info: 'Workflow.stuckTold_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stuckTold_get_put
/-- info: 'Workflow.childrenWait_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms childrenWait_get_put
/-- info: 'Workflow.openChild_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms openChild_get_put
/-- info: 'Workflow.restingRoot_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms restingRoot_get_put
/-- info: 'Workflow.input_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms input_get_put
/-- info: 'Workflow.reviewRead_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms reviewRead_get_put
/-- info: 'Workflow.attestationRead_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms attestationRead_get_put
/-- info: 'Workflow.pullRequestEvent_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequestEvent_get_put
/-- info: 'Workflow.approval_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms approval_get_put
/-- info: 'Workflow.review_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms review_get_put
/-- info: 'Workflow.stepRecord_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepRecord_get_put
/-- info: 'Workflow.pullRequestKey_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms pullRequestKey_get_put
/-- info: 'Workflow.tell_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms tell_get_put
/-- info: 'Workflow.lateReview_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms lateReview_get_put
/-- info: 'Workflow.readInputs_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readInputs_get_put
/-- info: 'Workflow.join_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms join_get_put
/-- info: 'Workflow.message_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms message_get_put
/-- info: 'Workflow.failedInput_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms failedInput_get_put
/-- info: 'Workflow.stepEntry_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stepEntry_get_put
/-- info: 'Workflow.backward_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms backward_get_put
/-- info: 'Workflow.retry_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms retry_get_put
/-- info: 'Workflow.workerLost_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms workerLost_get_put
/-- info: 'Workflow.forward_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms forward_get_put
/-- info: 'Workflow.readForward_get_put' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms readForward_get_put

end Workflow
