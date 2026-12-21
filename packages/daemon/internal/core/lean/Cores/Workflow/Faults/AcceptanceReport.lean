import Cores.Workflow.Step

/-!
# AcceptanceReport: a worker's report completes an acceptance's row (INFRA-3570 S4, the acceptance report guard)

Only the owner's sign-off completes an acceptance's row. The copy's `report` (Step.lean) refuses a report whose
resolved row is an acceptance's (`writesAcceptance`: the place of the row it resolved, the reporting task's or, through
the role's highest-entry run, another task's, is an Accepting step on that task's line): ACCEPTANCE_IS_SIGN_OFF, spent,
right after the left-phase adjudication and before the lingering tree's refusal. Before the guard only the architect's
role was refused.

- `PlantA.step`: the role-only rule. `PlantA.report` is the copy's `report` with no `writesAcceptance` check.
- `PlantB.step`: the guard read at the reporting task's own place. `PlantB.report` checks `(stepAt t place)`
  (`writesAcceptanceAt`), not the resolved row. It misses a report that resolves through `roleEntryRun` to another
  task's acceptance.
- `PlantC.step`: the guard read at the reported phase alone. `PlantC.report` checks `reportedPhase s r stands ==
  Accepting`, the phase the report reads, which on the fallback through the role's highest-entry run is that run's
  recorded phase. It misses a report whose run records another phase while its row is an acceptance's (Go's rule 10a,
  c96461d8, reads the resolved row's task and place).
- Each plant copies `report` and `step`, the one function that calls it, word for word but for its guard. Every other
  definition is the copy's.
- `KeepsAcceptanceRows`: the rule. After the step, each row at an Accepting place of its task's line has the input's
  completion. A report never completes an acceptance's row.
- `wa`: a non-owner Accepting step (role "acceptance") after the implementer. Task `a` stands at it with a run of that
  role, and that role's report against the run is valid there (`waReport`). `copy_meets_A`: the copy refuses it,
  spent, ACCEPTANCE_IS_SIGN_OFF, with no row changed. `refutes_A`: plant A completes the row, and the settle's sign-off
  pass moves `a` on.
- `wb`: task `a` stands at its tester. The role "acceptance" has no step on `a`'s line, and its highest-entry run is
  task `b`'s at `b`'s Accepting place, where `b` runs with no wait and its row is not completed. That role's report of
  `a` (`wbReport`) resolves to `b`'s row and is valid as a report of a task that left its phase. `copy_meets_B`: the
  copy refuses it. `refutes_B`: plant B, which reads `a`'s own place (0, no step), completes `b`'s row, and the settle
  moves `b` on.
- `wbWith phase`: `wb` with the acceptance role's run recording `phase`. At `wbWith Reviewing` (WC; Go's
  `TestAWorkerReportCannotCompleteAnotherTasksAcceptance/reviewing`) the run records Reviewing while its row is `b`'s
  acceptance. `copy_meets_C`: the copy refuses it, with no row changed. `refutes_C`: plant C completes `b`'s row.
  `control_C`: at `wbWith Accepting` (the `/accepting` case) plant C refuses as the copy does and meets the rule, so
  plant C fails only where the run's recorded phase differs from its row's step.
- `differs`: what plants A and B do at each witness, and `differs_C` what plant C does at WC. `control_late`: a legal
  late report of `a`'s implementer, an earlier place that is no acceptance, while `a` stands at its acceptance, is
  taken alike by the copy and the three plants. `control_signOff`: the owner's sign-off moves `a` on in the copy and the
  three plants, and the rule's check catches the completion it writes, so the check can fail.
-/

namespace Workflow.Faults.AcceptanceReport

/-! ## Plant A: the role-only rule -/

namespace PlantA

/-- The copy's `report` with no `writesAcceptance` check: only the architect's role is refused as a sign-off. -/
def report (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [], «at» }
  if r.returnTo < 0 then
    return refuse st 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo)
  if r.serving == 0 then
    let (ti, found) := taskIndex s.tasks r.task
    if found then
      return servesNoRun st (s.tasks.getD ti default) r
  else if r.serving != s.generation || r.generation != s.generation then
    let mut reported := r.serving
    if reported == s.generation then
      reported := r.generation
    return refuseSpent st r "HANDOFF_STALE_GENERATION" (staleGenerationWords s.issue s.generation reported)
  if r.role == Architect then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  let (ti, found) := taskIndex s.tasks (scopeTask s r)
  if !found then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue)
  let t := s.tasks.getD ti default
  if t.state == TaskPassed then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue)
  let stands := standing t
  let place := rolePlace t r.role
  let mut row := rowAt s.rows t.id place r.role
  let (entry, ran) := entryRun s.runs t.id place r.role
  let (entry, ran) := if place == 0 then roleEntryRun s.runs r.role else (entry, ran)
  if place == 0 && ran then
    row := rowAt s.rows entry.task entry.place r.role
  let mut worker := entry.claim
  let (_, ok) := stepAt t place
  if ok && !ran then
    worker := claimOf s t place
  if t.id != "" && worker != "" && r.claim != "" && r.claim != worker then
    return refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker)
  -- LEGION 2026-12-19 04:37:14Z (#10082 design row 3): a report read against a run whose entry is below a start the
  -- core owes the task at that place and role is of a superseded run (the owed start's run the record does not hold,
  -- its role or model gone): refused, unspent, as main, whose stop ends that run, never takes it.
  let superseding := supersedingEntry s.owed t.id place r.role entry.entry
  if superseding > entry.entry then
    return refuse st 409 "HANDOFF_RUN_SUPERSEDED" (runSupersededWords s.issue r.role stands entry.entry superseding)
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s stands r.role then
      return refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
    else if r.entry > entry.entry then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry)
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    if clause != "" then
      let (step, _) := stepAt t entry.place
      let owed : Owe := { (default : Owe) with
        claim := r.claim, role := entry.role, task := entry.task, place := entry.place, phase := step.phase,
        entry := entry.entry, movedBack := entry.movedBack }
      if runsFreeAt s.tasks entry.task entry.place then
        if owes s.owed r.claim entry then
          st := (emit st { (default : Effect) with kind := EffectOweEntry, owe := { owed with resent := true } }).2
        else
          st := owe st EffectOweEntry owed
      return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause)
  let reported := reportedPhase s r stands
  -- Rule 9a: phase alone would also read as current a report of another place of `t` whose phase is `t`'s, or one
  -- another task running `r.role` makes current, so past this rule a report of `t`'s phase is of `t`'s active place and
  -- of `t`'s own current run there.
  if reported == stands && !reportPlaced s t place r then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands)
  let current := reported == stands
  if !current && !leftItsPhase s t row entry r then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  if r.returnTo > 0 then
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words
  let lateReview := current && lateReviewReport s t row entry r
  let (kept, code, words) := attestationOf s t row entry r current lateReview
  if code != "" then
    return refuse st 409 code words
  let (word, writer) := handoffOf reported
  let mut word := word
  let takes := word != "" && writer == r.role
  if takes && r.body == "" then
    return refuse st 400 "HANDOFF_REPORT_REQUIRED" (reportRequiredWords r.role reported s.issue word)
  if !takes && r.body != "" then
    return refuse st 400 "HANDOFF_REPORT_UNEXPECTED" (reportUnexpectedWords r.role reported s.issue)
  let endsRetro := current && stands == Retro
  if endsRetro && r.rating == 0 && r.mustRate then
    return refuse st 400 "PLAN_RATING_REQUIRED" (ratingRequiredWords (completionOfWords reported s.issue))
  if !endsRetro && r.rating != 0 then
    return refuse st 400 "PLAN_RATING_UNEXPECTED" (ratingUnexpectedWords (completionOfWords reported s.issue))

  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row r.role }
  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  let deferred := current && technicalReadOwed s t row
  if deferred then
    row := { row with decision.deferred := deferredStuck s.pullRequest row }
  st := { st with s.rows := putRow st.s.rows row }
  st := { st with s.movedAt := «at» }
  st := closeOwed st (fun o => o.task == entry.task && o.place == entry.place && o.role == r.role &&
    o.entry == entry.entry) Core.Advanced
  if current && s.attests then
    st := keepAttestations st ti r kept
  if !current then
    if r.role == Merger && stands == Verifying && s.mergerOwed then
      st := { st with s.mergerOwed := false }
      st := mergerCompleted st r entry
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role, claim := row.claim, entry := entry.entry,
          record := row.record } }).2
    return settleStep st
  if !takes then
    word := ""
  let carried : Handoff := { word, version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }
  if lateReview then
    let (run, _) := reportedRun s r
    st := tellLateReview st ti run.entry carried row
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role,
          claim := row.claim, entry := entry.entry, record := row.record } }).2
    return settleStep st
  let (ended, worked) := endingOf s t stands row entry
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried "" ended worked
  else if stands == Reviewing then
    st := settleRound st ti row before «at» carried ended worked
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferred then
    st := (emit st { (default : Effect) with kind := EffectReadMergeState, read := { repo := pr.repo, number := pr.number } }).2
  return settleStep st
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := settleAttestations st
    (st.s, st.effects)

/-- **Plant A**: the copy's `step` over the report above. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestEvent s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailable s e.«at» e.agentGeneration none
  else if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart
  else if e.kind == EventSettle then settle s e.«at»
  else if e.kind == EventSettleStart then settleStart s e.«at» e.starting
  else if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation (some e.point)
  else if e.kind == EventSignOff then signOff s e.«at» e.signOffTask
  else (s, [])

end PlantA

/-! ## Plant B: the guard read at the reporting task's own place -/

namespace PlantB

/-- Plant B's guard: the copy's `writesAcceptance` read at the reporting task `t`'s own place `place` (`rolePlace`),
not at the row the report resolved. -/
def writesAcceptanceAt (t : Task) (place : Int64) : Bool :=
  let (step, ok) := stepAt t place
  ok && step.phase == Accepting

/-- The copy's `report` with its guard read at `(stepAt t place)` (`writesAcceptanceAt`). -/
def report (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [], «at» }
  if r.returnTo < 0 then
    return refuse st 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo)
  if r.serving == 0 then
    let (ti, found) := taskIndex s.tasks r.task
    if found then
      return servesNoRun st (s.tasks.getD ti default) r
  else if r.serving != s.generation || r.generation != s.generation then
    let mut reported := r.serving
    if reported == s.generation then
      reported := r.generation
    return refuseSpent st r "HANDOFF_STALE_GENERATION" (staleGenerationWords s.issue s.generation reported)
  if r.role == Architect then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  let (ti, found) := taskIndex s.tasks (scopeTask s r)
  if !found then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue)
  let t := s.tasks.getD ti default
  if t.state == TaskPassed then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue)
  let stands := standing t
  let place := rolePlace t r.role
  let mut row := rowAt s.rows t.id place r.role
  let (entry, ran) := entryRun s.runs t.id place r.role
  let (entry, ran) := if place == 0 then roleEntryRun s.runs r.role else (entry, ran)
  if place == 0 && ran then
    row := rowAt s.rows entry.task entry.place r.role
  let mut worker := entry.claim
  let (_, ok) := stepAt t place
  if ok && !ran then
    worker := claimOf s t place
  if t.id != "" && worker != "" && r.claim != "" && r.claim != worker then
    return refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker)
  -- LEGION 2026-12-19 04:37:14Z (#10082 design row 3): a report read against a run whose entry is below a start the
  -- core owes the task at that place and role is of a superseded run (the owed start's run the record does not hold,
  -- its role or model gone): refused, unspent, as main, whose stop ends that run, never takes it.
  let superseding := supersedingEntry s.owed t.id place r.role entry.entry
  if superseding > entry.entry then
    return refuse st 409 "HANDOFF_RUN_SUPERSEDED" (runSupersededWords s.issue r.role stands entry.entry superseding)
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s stands r.role then
      return refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
    else if r.entry > entry.entry then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry)
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    if clause != "" then
      let (step, _) := stepAt t entry.place
      let owed : Owe := { (default : Owe) with
        claim := r.claim, role := entry.role, task := entry.task, place := entry.place, phase := step.phase,
        entry := entry.entry, movedBack := entry.movedBack }
      if runsFreeAt s.tasks entry.task entry.place then
        if owes s.owed r.claim entry then
          st := (emit st { (default : Effect) with kind := EffectOweEntry, owe := { owed with resent := true } }).2
        else
          st := owe st EffectOweEntry owed
      return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause)
  let reported := reportedPhase s r stands
  -- Rule 9a: phase alone would also read as current a report of another place of `t` whose phase is `t`'s, or one
  -- another task running `r.role` makes current, so past this rule a report of `t`'s phase is of `t`'s active place and
  -- of `t`'s own current run there.
  if reported == stands && !reportPlaced s t place r then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands)
  let current := reported == stands
  if !current && !leftItsPhase s t row entry r then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if writesAcceptanceAt t place then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  if r.returnTo > 0 then
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words
  let lateReview := current && lateReviewReport s t row entry r
  let (kept, code, words) := attestationOf s t row entry r current lateReview
  if code != "" then
    return refuse st 409 code words
  let (word, writer) := handoffOf reported
  let mut word := word
  let takes := word != "" && writer == r.role
  if takes && r.body == "" then
    return refuse st 400 "HANDOFF_REPORT_REQUIRED" (reportRequiredWords r.role reported s.issue word)
  if !takes && r.body != "" then
    return refuse st 400 "HANDOFF_REPORT_UNEXPECTED" (reportUnexpectedWords r.role reported s.issue)
  let endsRetro := current && stands == Retro
  if endsRetro && r.rating == 0 && r.mustRate then
    return refuse st 400 "PLAN_RATING_REQUIRED" (ratingRequiredWords (completionOfWords reported s.issue))
  if !endsRetro && r.rating != 0 then
    return refuse st 400 "PLAN_RATING_UNEXPECTED" (ratingUnexpectedWords (completionOfWords reported s.issue))

  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row r.role }
  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  let deferred := current && technicalReadOwed s t row
  if deferred then
    row := { row with decision.deferred := deferredStuck s.pullRequest row }
  st := { st with s.rows := putRow st.s.rows row }
  st := { st with s.movedAt := «at» }
  st := closeOwed st (fun o => o.task == entry.task && o.place == entry.place && o.role == r.role &&
    o.entry == entry.entry) Core.Advanced
  if current && s.attests then
    st := keepAttestations st ti r kept
  if !current then
    if r.role == Merger && stands == Verifying && s.mergerOwed then
      st := { st with s.mergerOwed := false }
      st := mergerCompleted st r entry
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role, claim := row.claim, entry := entry.entry,
          record := row.record } }).2
    return settleStep st
  if !takes then
    word := ""
  let carried : Handoff := { word, version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }
  if lateReview then
    let (run, _) := reportedRun s r
    st := tellLateReview st ti run.entry carried row
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role,
          claim := row.claim, entry := entry.entry, record := row.record } }).2
    return settleStep st
  let (ended, worked) := endingOf s t stands row entry
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried "" ended worked
  else if stands == Reviewing then
    st := settleRound st ti row before «at» carried ended worked
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferred then
    st := (emit st { (default : Effect) with kind := EffectReadMergeState, read := { repo := pr.repo, number := pr.number } }).2
  return settleStep st
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := settleAttestations st
    (st.s, st.effects)

/-- **Plant B**: the copy's `step` over the report above. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestEvent s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailable s e.«at» e.agentGeneration none
  else if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart
  else if e.kind == EventSettle then settle s e.«at»
  else if e.kind == EventSettleStart then settleStart s e.«at» e.starting
  else if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation (some e.point)
  else if e.kind == EventSignOff then signOff s e.«at» e.signOffTask
  else (s, [])

end PlantB

/-! ## Plant C: the guard read at the reported phase alone -/

namespace PlantC

/-- The copy's `report` with its guard read at the reported phase (`reportedPhase s r stands == Accepting`). -/
def report (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [], «at» }
  if r.returnTo < 0 then
    return refuse st 400 "INVALID_RETURN_TO" (invalidReturnToWords r.returnTo)
  if r.serving == 0 then
    let (ti, found) := taskIndex s.tasks r.task
    if found then
      return servesNoRun st (s.tasks.getD ti default) r
  else if r.serving != s.generation || r.generation != s.generation then
    let mut reported := r.serving
    if reported == s.generation then
      reported := r.generation
    return refuseSpent st r "HANDOFF_STALE_GENERATION" (staleGenerationWords s.issue s.generation reported)
  if r.role == Architect then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  let (ti, found) := taskIndex s.tasks (scopeTask s r)
  if !found then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue)
  let t := s.tasks.getD ti default
  if t.state == TaskPassed then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue)
  let stands := standing t
  let place := rolePlace t r.role
  let mut row := rowAt s.rows t.id place r.role
  let (entry, ran) := entryRun s.runs t.id place r.role
  let (entry, ran) := if place == 0 then roleEntryRun s.runs r.role else (entry, ran)
  if place == 0 && ran then
    row := rowAt s.rows entry.task entry.place r.role
  let mut worker := entry.claim
  let (_, ok) := stepAt t place
  if ok && !ran then
    worker := claimOf s t place
  if t.id != "" && worker != "" && r.claim != "" && r.claim != worker then
    return refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker)
  -- LEGION 2026-12-19 04:37:14Z (#10082 design row 3): a report read against a run whose entry is below a start the
  -- core owes the task at that place and role is of a superseded run (the owed start's run the record does not hold,
  -- its role or model gone): refused, unspent, as main, whose stop ends that run, never takes it.
  let superseding := supersedingEntry s.owed t.id place r.role entry.entry
  if superseding > entry.entry then
    return refuse st 409 "HANDOFF_RUN_SUPERSEDED" (runSupersededWords s.issue r.role stands entry.entry superseding)
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s stands r.role then
      return refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
    else if r.entry > entry.entry then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry)
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    if clause != "" then
      let (step, _) := stepAt t entry.place
      let owed : Owe := { (default : Owe) with
        claim := r.claim, role := entry.role, task := entry.task, place := entry.place, phase := step.phase,
        entry := entry.entry, movedBack := entry.movedBack }
      if runsFreeAt s.tasks entry.task entry.place then
        if owes s.owed r.claim entry then
          st := (emit st { (default : Effect) with kind := EffectOweEntry, owe := { owed with resent := true } }).2
        else
          st := owe st EffectOweEntry owed
      return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause)
  let reported := reportedPhase s r stands
  -- Rule 9a: phase alone would also read as current a report of another place of `t` whose phase is `t`'s, or one
  -- another task running `r.role` makes current, so past this rule a report of `t`'s phase is of `t`'s active place and
  -- of `t`'s own current run there.
  if reported == stands && !reportPlaced s t place r then
    return refuse st 409 "HANDOFF_NOT_CURRENT_STEP" (notCurrentStepWords r.role t.id s.issue t.«at» stands)
  let current := reported == stands
  if !current && !leftItsPhase s t row entry r then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if reportedPhase s r stands == Accepting then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  if r.returnTo > 0 then
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  let (words, fenced) := mergedForwardRefusal s t r reported current
  if fenced then
    return refuseSpent st r "HANDOFF_HEAD_MERGED_FORWARD" words
  let lateReview := current && lateReviewReport s t row entry r
  let (kept, code, words) := attestationOf s t row entry r current lateReview
  if code != "" then
    return refuse st 409 code words
  let (word, writer) := handoffOf reported
  let mut word := word
  let takes := word != "" && writer == r.role
  if takes && r.body == "" then
    return refuse st 400 "HANDOFF_REPORT_REQUIRED" (reportRequiredWords r.role reported s.issue word)
  if !takes && r.body != "" then
    return refuse st 400 "HANDOFF_REPORT_UNEXPECTED" (reportUnexpectedWords r.role reported s.issue)
  let endsRetro := current && stands == Retro
  if endsRetro && r.rating == 0 && r.mustRate then
    return refuse st 400 "PLAN_RATING_REQUIRED" (ratingRequiredWords (completionOfWords reported s.issue))
  if !endsRetro && r.rating != 0 then
    return refuse st 400 "PLAN_RATING_UNEXPECTED" (ratingUnexpectedWords (completionOfWords reported s.issue))

  let before := reviewRound s t row «at»
  row := { row with reviews := reviewHistory s t row r.role }
  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  let deferred := current && technicalReadOwed s t row
  if deferred then
    row := { row with decision.deferred := deferredStuck s.pullRequest row }
  st := { st with s.rows := putRow st.s.rows row }
  st := { st with s.movedAt := «at» }
  st := closeOwed st (fun o => o.task == entry.task && o.place == entry.place && o.role == r.role &&
    o.entry == entry.entry) Core.Advanced
  if current && s.attests then
    st := keepAttestations st ti r kept
  if !current then
    if r.role == Merger && stands == Verifying && s.mergerOwed then
      st := { st with s.mergerOwed := false }
      st := mergerCompleted st r entry
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role, claim := row.claim, entry := entry.entry,
          record := row.record } }).2
    return settleStep st
  if !takes then
    word := ""
  let carried : Handoff := { word, version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }
  if lateReview then
    let (run, _) := reportedRun s r
    st := tellLateReview st ti run.entry carried row
    if row.record != "" then
      st := (emit st { (default : Effect) with
        kind := EffectReportStep
        step := { (default : StepRecord) with
          task := entry.task, place := entry.place, role := r.role,
          claim := row.claim, entry := entry.entry, record := row.record } }).2
    return settleStep st
  let (ended, worked) := endingOf s t stands row entry
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended worked
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := tellPullRequestAtAnotherHead st t r.commit pr
    else if appliesImplementation pr then
      st := moveOn st ti carried ended worked
  else if stands == Testing || stands == StepPhase then
    if stands == StepPhase then
      st := { st with s.rows := putRow st.s.rows (reviewedHead s row entry r) }
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended worked
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried "" ended worked
  else if stands == Reviewing then
    st := settleRound st ti row before «at» carried ended worked
  if stands == Retro && r.rating != 0 then
    st := (emit st { (default : Effect) with
      kind := EffectRateRetro
      step := { (default : StepRecord) with
        task := t.id, place := t.«at», role := worked.role, claim := row.claim, entry := entry.entry, rating := r.rating,
        reason := r.reason } }).2
  if deferred then
    st := (emit st { (default : Effect) with kind := EffectReadMergeState, read := { repo := pr.repo, number := pr.number } }).2
  return settleStep st
where
  settleStep (st : Stepping) : State × List Effect :=
    let st := settleAttestations st
    (st.s, st.effects)

/-- **Plant C**: the copy's `step` over the report above. -/
def step (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then report s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [], «at» := 0 } (fun o => o.effect == e.effect) Core.Delivered
    (st.s, st.effects)
  else if e.kind == EventPullRequest then pullRequestEvent s e.«at» e.pullRequest
  else if e.kind == EventAgentAvailable then agentAvailable s e.«at» e.agentGeneration none
  else if e.kind == EventAwaitAgent then awaitAgent s e.«at» e.agentStart
  else if e.kind == EventSettle then settle s e.«at»
  else if e.kind == EventSettleStart then settleStart s e.«at» e.starting
  else if e.kind == EventWorkPoint && e.point.kind == "start" then agentAvailable s e.«at» s.generation (some e.point)
  else if e.kind == EventSignOff then signOff s e.«at» e.signOffTask
  else (s, [])

end PlantC

/-! ## The rule -/

/-- The row `row` is at an Accepting place of its task's line, as `s` holds that task. -/
def AcceptanceRow (s : State) (row : Row) : Prop :=
  (stepAt (taskOf s.tasks row.task).1 row.place).2 = true ∧
    (stepAt (taskOf s.tasks row.task).1 row.place).1.phase = Accepting

/-- **The rule** at the state `s` and the event `e`: after the step `f`, each row at an Accepting place of its task's
line has the completion of the input's row of its key (0 where the input holds none). Only the owner's sign-off
completes an acceptance's row; a report never does. -/
def KeepsAcceptanceRows (f : State → Event → State × List Effect) (s : State) (e : Event) : Prop :=
  ∀ row ∈ (f s e).1.rows, AcceptanceRow s row →
    row.completed = (rowAt s.rows row.task row.place row.role).completed

/-! ## The witnesses -/

/-- An implementing step of claim `claim`. -/
def implStep (claim : String) : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim, implements := true }

/-- A non-owner Accepting step, of role "acceptance". -/
def accStep : LineStep := { (default : LineStep) with phase := Accepting, role := "acceptance", claim := "acc" }

/-- A tester's step. -/
def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t" }

/-- WA: on a plan that does not attest, task `a`, the implementer then the non-owner acceptance, stands at the
acceptance (place 2), running with no wait. Its runs: the implementer's entry 1, and the acceptance role's entry 1. No
row of either step is completed. -/
def wa : State := { (default : State) with
  issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect",
  tasks := [{ (default : Task) with id := "a", line := [implStep "i", accStep], «at» := 2, state := TaskRunning }],
  runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
           { (default : Run) with task := "a", place := 2, role := "acceptance", claim := "acc", entry := 1,
                                  given := true }] }

/-- The acceptance role's report against its run at `a`'s acceptance, with no body (its phase hands off no report). -/
def waReport : Report := { (default : Report) with
  key := "acc-a", claim := "acc", role := "acceptance", task := "a", generation := 3, serving := 3, entry := 1,
  commit := "h2", record := "rec-acc", version := 1, session := "s-acc" }

/-- WB: on a plan that does not attest, task `a` stands at its tester (place 2), and the role "acceptance" has no step
on `a`'s line. Task `b`, the implementer then the non-owner acceptance, stands at its acceptance (place 2), running with
no wait. The acceptance role's highest-entry run is `b`'s there, given, and `b`'s row there is not completed. -/
def wb : State := { (default : State) with
  issue := "LEG-7", tree := "LEG-1", generation := 3, owner := "LEG-1/architect",
  tasks := [{ (default : Task) with id := "a", line := [implStep "i", testStep], «at» := 2, state := TaskRunning },
            { (default : Task) with id := "b", line := [implStep "ib", accStep], «at» := 2, state := TaskRunning }],
  runs := [{ (default : Run) with task := "a", place := 1, role := Implementer, claim := "i", entry := 1, given := true },
           { (default : Run) with task := "a", place := 2, role := Tester, claim := "t", entry := 1, given := true },
           { (default : Run) with task := "b", place := 1, role := Implementer, claim := "ib", entry := 1,
                                  given := true },
           { (default : Run) with task := "b", place := 2, role := "acceptance", claim := "acc", entry := 1,
                                  given := true }],
  rows := [{ (default : Row) with task := "b", place := 2, role := "acceptance", completed := 0 }] }

/-- The acceptance role's report of `a`: it resolves through `roleEntryRun` to `b`'s row at `b`'s acceptance, and is
read as a report of a task that left its phase. -/
def wbReport : Report := { (default : Report) with
  key := "acc-b", claim := "acc", role := "acceptance", task := "a", generation := 3, serving := 3, entry := 1,
  commit := "h2", record := "rec-acc", version := 1, session := "s-acc" }

/-- A late report of `a`'s implementer at WA: its run at place 1 was given and never reported, and `a` has since moved
to its acceptance. -/
def lateImpl : Report := { (default : Report) with
  key := "impl-late", claim := "i", role := Implementer, task := "a", generation := 3, serving := 3, entry := 1,
  commit := "h2", body := "{\"head\":\"h2\"}", record := "rec-impl", version := 1, session := "s-impl" }

/-- WB with the acceptance role's run (`b`'s at its acceptance) recording `phase`: at `Reviewing`, WC, the run records
another phase than its row's step, as Go's `TestAWorkerReportCannotCompleteAnotherTasksAcceptance/reviewing` states
it; at `Accepting`, its `/accepting` case. -/
def wbWith (phase : Phase) : State :=
  { wb with runs := wb.runs.map fun run => if run.role == "acceptance" then { run with phase } else run }

/-! ## The proofs -/

/-- **The copy meets the rule at WA**: it refuses the acceptance role's report, 409 ACCEPTANCE_IS_SIGN_OFF, spends its
key, and changes no row. -/
theorem copy_meets_A :
    KeepsAcceptanceRows step wa (NewReport 200 waReport) ∧
      (step wa (NewReport 200 waReport)).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "ACCEPTANCE_IS_SIGN_OFF")] ∧
      (step wa (NewReport 200 waReport)).1.applied.any (·.key == waReport.key) = true ∧
      (step wa (NewReport 200 waReport)).1.rows = wa.rows := by
  unfold KeepsAcceptanceRows AcceptanceRow
  decide +kernel

/-- **The rule refutes plant A** at WA. -/
theorem refutes_A : ¬ KeepsAcceptanceRows PlantA.step wa (NewReport 200 waReport) := by
  unfold KeepsAcceptanceRows AcceptanceRow
  decide +kernel

/-- **The copy meets the rule at WB**: it refuses the report that resolves to `b`'s acceptance, 409
ACCEPTANCE_IS_SIGN_OFF, and changes no row. -/
theorem copy_meets_B :
    KeepsAcceptanceRows step wb (NewReport 200 wbReport) ∧
      (step wb (NewReport 200 wbReport)).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "ACCEPTANCE_IS_SIGN_OFF")] ∧
      (step wb (NewReport 200 wbReport)).1.rows = wb.rows := by
  unfold KeepsAcceptanceRows AcceptanceRow
  decide +kernel

/-- **The rule refutes plant B** at WB. -/
theorem refutes_B : ¬ KeepsAcceptanceRows PlantB.step wb (NewReport 200 wbReport) := by
  unfold KeepsAcceptanceRows AcceptanceRow
  decide +kernel

/-- What each plant does. At WA, plant A completes `a`'s acceptance row at 200, and the settle's sign-off pass moves
`a` on past its last place (done); plant B refuses as the copy does, since `a`'s own place is the acceptance. At WB,
plant B (and plant A) complete `b`'s acceptance row at 200, the settle moves `b` on (done), and `a` stays at its
tester. -/
theorem differs :
    (rowAt (PlantA.step wa (NewReport 200 waReport)).1.rows "a" 2 "acceptance").completed = 200 ∧
      ((taskOf (PlantA.step wa (NewReport 200 waReport)).1.tasks "a").1).state = TaskDone ∧
      PlantB.step wa (NewReport 200 waReport) = step wa (NewReport 200 waReport) ∧
      (rowAt (PlantB.step wb (NewReport 200 wbReport)).1.rows "b" 2 "acceptance").completed = 200 ∧
      ((taskOf (PlantB.step wb (NewReport 200 wbReport)).1.tasks "b").1).state = TaskDone ∧
      ((taskOf (PlantB.step wb (NewReport 200 wbReport)).1.tasks "a").1).«at» = 2 ∧
      PlantA.step wb (NewReport 200 wbReport) = PlantB.step wb (NewReport 200 wbReport) := by
  decide +kernel

/-- **Control, a legal late report**: at WA, `a`'s implementer reports its place 1, no acceptance, while `a` stands at
its acceptance. The copy takes it (no refusal, the implementer's row completed at 200, `a` left at its acceptance),
meets the rule, and the three plants give the same state and effects. -/
theorem control_late :
    (step wa (NewReport 200 lateImpl)).2.all (·.kind != EffectRefuse) = true ∧
      (rowAt (step wa (NewReport 200 lateImpl)).1.rows "a" 1 Implementer).completed = 200 ∧
      ((taskOf (step wa (NewReport 200 lateImpl)).1.tasks "a").1).«at» = 2 ∧
      KeepsAcceptanceRows step wa (NewReport 200 lateImpl) ∧
      PlantA.step wa (NewReport 200 lateImpl) = step wa (NewReport 200 lateImpl) ∧
      PlantB.step wa (NewReport 200 lateImpl) = step wa (NewReport 200 lateImpl) ∧
      PlantC.step wa (NewReport 200 lateImpl) = step wa (NewReport 200 lateImpl) := by
  unfold KeepsAcceptanceRows AcceptanceRow
  decide +kernel

/-- **Control, a real sign-off**: at WA, the owner's sign-off of `a` completes its acceptance row at 310 and moves `a`
on (done), in the copy and in the three plants alike. The rule's check catches that completion: it fails for the
sign-off, so a clean result at a report is not a blind one. -/
theorem control_signOff :
    (rowAt (step wa (NewSignOff 310 "a")).1.rows "a" 2 "acceptance").completed = 310 ∧
      ((taskOf (step wa (NewSignOff 310 "a")).1.tasks "a").1).state = TaskDone ∧
      PlantA.step wa (NewSignOff 310 "a") = step wa (NewSignOff 310 "a") ∧
      PlantB.step wa (NewSignOff 310 "a") = step wa (NewSignOff 310 "a") ∧
      PlantC.step wa (NewSignOff 310 "a") = step wa (NewSignOff 310 "a") ∧
      ¬ KeepsAcceptanceRows step wa (NewSignOff 310 "a") := by
  unfold KeepsAcceptanceRows AcceptanceRow
  decide +kernel

/-- **The copy meets the rule at WC**: the run records Reviewing, and the copy still refuses the report whose row is
`b`'s acceptance, 409 ACCEPTANCE_IS_SIGN_OFF, and changes no row. -/
theorem copy_meets_C :
    KeepsAcceptanceRows step (wbWith Reviewing) (NewReport 200 wbReport) ∧
      (step (wbWith Reviewing) (NewReport 200 wbReport)).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "ACCEPTANCE_IS_SIGN_OFF")] ∧
      (step (wbWith Reviewing) (NewReport 200 wbReport)).1.rows = (wbWith Reviewing).rows := by
  unfold KeepsAcceptanceRows AcceptanceRow
  decide +kernel

/-- **The rule refutes plant C** at WC. -/
theorem refutes_C : ¬ KeepsAcceptanceRows PlantC.step (wbWith Reviewing) (NewReport 200 wbReport) := by
  unfold KeepsAcceptanceRows AcceptanceRow
  decide +kernel

/-- What plant C does at WC: the report reads Reviewing, so plant C takes it, completes `b`'s acceptance row at 200,
and the settle moves `b` on (done); `a` stays at its tester. -/
theorem differs_C :
    reportedPhase (wbWith Reviewing) wbReport Testing = Reviewing ∧
      (rowAt (PlantC.step (wbWith Reviewing) (NewReport 200 wbReport)).1.rows "b" 2 "acceptance").completed = 200 ∧
      ((taskOf (PlantC.step (wbWith Reviewing) (NewReport 200 wbReport)).1.tasks "b").1).state = TaskDone ∧
      ((taskOf (PlantC.step (wbWith Reviewing) (NewReport 200 wbReport)).1.tasks "a").1).«at» = 2 := by
  decide +kernel

/-- **Control for plant C**: where the run records Accepting (`/accepting`), plant C refuses as the copy does and meets
the rule, and so it does at WB, whose run records no phase (the report reads the step at the run's place). So plant C
fails only where the run's recorded phase differs from its row's step. -/
theorem control_C :
    KeepsAcceptanceRows PlantC.step (wbWith Accepting) (NewReport 200 wbReport) ∧
      PlantC.step (wbWith Accepting) (NewReport 200 wbReport) = step (wbWith Accepting) (NewReport 200 wbReport) ∧
      (step (wbWith Accepting) (NewReport 200 wbReport)).2.map (fun f => (f.kind, f.refuse.status, f.refuse.code)) =
        [(EffectRefuse, 409, "ACCEPTANCE_IS_SIGN_OFF")] ∧
      PlantC.step wb (NewReport 200 wbReport) = step wb (NewReport 200 wbReport) := by
  unfold KeepsAcceptanceRows AcceptanceRow
  decide +kernel

/-- info: 'Workflow.Faults.AcceptanceReport.copy_meets_A' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets_A
/-- info: 'Workflow.Faults.AcceptanceReport.refutes_A' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_A
/-- info: 'Workflow.Faults.AcceptanceReport.copy_meets_B' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets_B
/-- info: 'Workflow.Faults.AcceptanceReport.refutes_B' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_B
/-- info: 'Workflow.Faults.AcceptanceReport.differs' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs
/-- info: 'Workflow.Faults.AcceptanceReport.control_late' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_late
/--
info: 'Workflow.Faults.AcceptanceReport.control_signOff' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms control_signOff
/-- info: 'Workflow.Faults.AcceptanceReport.copy_meets_C' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms copy_meets_C
/-- info: 'Workflow.Faults.AcceptanceReport.refutes_C' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms refutes_C
/-- info: 'Workflow.Faults.AcceptanceReport.differs_C' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms differs_C
/-- info: 'Workflow.Faults.AcceptanceReport.control_C' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms control_C

end Workflow.Faults.AcceptanceReport
