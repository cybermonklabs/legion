import Cores.Workflow.Step

/-!
# Planted comparison faults: two copies of `Workflow.step`, each with one change

The Go comparison runs each copy against Go's `Step` and must name the first event that differs
and the field. Each copy repeats only the definitions its change passes through and calls the
copy's own definitions for the rest.

- `stepMovedAt`: a taken report leaves `movedAt` as it was (one state field).
- `stepMovedBack`: an `owe_task` effect of a return carries `movedBack := false` (one effect field).
-/

namespace Workflow.Faults.Compare

/-- `report` without its write of `movedAt`. -/
def reportMovedAt (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [] }
  let (a, ok) := appliedOf s.applied r.key
  if ok then
    if a.report == r.body then
      return (s, [])
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  if r.write == WriteKeyReused then
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  else if r.write == WriteFailed then
    return refuse st 502 "DISPATCH_WRITE_FAILED" (writeFailedWords s.issue)
  if r.serving != s.generation || r.generation != s.generation then
    let mut reported := r.serving
    if reported == s.generation then
      reported := r.generation
    return refuseSpent st r "HANDOFF_STALE_GENERATION" (staleGenerationWords s.issue s.generation reported)
  if r.role == Architect then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  let (ti, found) := taskIndex s.tasks r.task
  if !found then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue)
  let t := s.tasks.getD ti default
  if t.state == TaskPassed then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue)
  let stands := standing t
  let place := rolePlace t r.role
  let mut row := rowAt s.rows t.id place r.role
  let (entry, ran) := entryRun s.runs t.id place r.role
  let mut worker := entry.claim
  let (step, ok) := stepAt t place
  if ok && !ran then
    worker := step.claim
  if worker != "" && r.claim != "" && r.claim != worker then
    return refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker)
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s.tasks stands r.role then
      return refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
    else if r.entry > entry.entry then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry)
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    if clause != "" then
      if !owes s.owed r.claim entry then
        let (step, _) := stepAt t entry.place
        st := owe st EffectOweEntry { claim := r.claim, role := entry.role, task := entry.task, place := entry.place,
                                      phase := step.phase, entry := entry.entry, movedBack := entry.movedBack,
                                      report := default }
      return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause)
  let reported := reportedPhase s r stands
  let current := reported == stands && (stands != StepPhase || runsAt s.tasks StepPhase r.role)
  let mut late := false
  if !current then
    let left := leftItsPhase s t row entry r
    late := !left && t.state == TaskStopped && stoodAt t == reported && stepOfRole t r.role == t.«at» &&
      isStepPlace t t.«at» && ranUnreported row entry r.claim
    if !left && !late then
      return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  if late then
    st := (emit st { (default : Effect) with
      kind := EffectStop
      notice := { (default : Notice) with
        to := s.owner, kind := NoticeLateReport, task := t.id, place := t.«at»,
        why := lateReportNoticeWords s.issue t.id t.stoppedReason t.«at» r.role r.record r.version } }).2
    return refuseSpent st r "TASK_STOPPED"
      (lateReportWords s.issue t.id t.stoppedReason t.«at» (stepAt t t.«at»).1.role)
  if r.returnTo > 0 then
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  if r.failedTasks.length > 0 && !(current && s.attests && isStepPlace t t.«at») then
    return refuse st 409 "FAILED_TASKS_UNEXPECTED" failedTasksUnexpectedWords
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

  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  st := { st with s.rows := putRow st.s.rows row }
  st := closeOwed st (fun o => o.task == t.id && o.place == place && o.role == r.role && o.entry == entry.entry)
    OutcomeAdvanced
  if !current then
    if r.role == Merger && stands == Verifying && s.mergerOwed then
      st := { st with s.mergerOwed := false }
    return (st.s, st.effects)
  if !takes then
    word := ""
  let carried : Handoff := { word, version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }
  let (ending, _) := stepAt t t.«at»
  let ended : Notice := { (default : Notice) with
    to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at», role := ending.role, phase := stands,
    summary := row.summary, verdict := row.verdict }
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOn st ti carried ended
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := (emit st { (default : Effect) with
        kind := EffectNotice
        notice := { (default : Notice) with
          to := s.owner, kind := NoticePullRequestAtOther, task := t.id, place := t.«at»,
          why := pullRequestAtOtherWords t.id s.issue r.commit pr.head } }).2
    else if pr.state == PullRequestOpen || pr.state == PullRequestMerged then
      st := moveOn st ti carried ended
  else if stands == Testing || stands == StepPhase then
    if r.verdict == VerdictPass then
      st := moveOn st ti carried ended
    else if r.verdict == VerdictFail then
      st := returnWork st ti r.returnTo carried ended
  else if stands == Reviewing then
    if row.decision == DecisionChangesRequested then
      st := returnWork st ti 0 carried ended
    else if row.decision == DecisionApproved && row.decisionHead == pr.head then
      st := moveOn st ti carried ended
    else
      st := (emit st { (default : Effect) with
        kind := EffectNotice
        notice := { (default : Notice) with
          to := s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at»,
          why := reviewStuckWords t.id s.issue row.decision row.decisionHead pr.head } }).2
  return (st.s, st.effects)

def stepMovedAt (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportMovedAt s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [] } (fun o => o.effect == e.effect) OutcomeDelivered
    (st.s, st.effects)
  else (s, [])

/-- `enter` whose `owe_task` carries `movedBack := false` while the run it keeps carries `movedBack`. -/
def enterMovedBack (st : Stepping) (t : Task) (movedBack : Bool) (carried : Handoff) : Stepping := Id.run do
  let mut st := st
  let step := (stepAt t t.«at»).1
  if step.phase == Accepting then
    st := { st with s.runs := putRun st.s.runs { task := t.id, place := t.«at», role := step.role,
                                                 claim := step.claim, entry := 0, movedBack := false,
                                                 given := false } }
    return st
  let entry := highestEntry st.s.runs step.role + 1
  st := { st with s.runs := putRun st.s.runs { task := t.id, place := t.«at», role := step.role, claim := step.claim,
                                               entry, movedBack, given := true } }
  let (row, ok) := rowOf st.s.rows t.id t.«at» step.role
  if ok then
    st := { st with s.rows := putRow st.s.rows { (default : Row) with task := row.task, place := row.place,
                                                                      role := row.role, claim := row.claim } }
  st := mootOwed st (fun o => o.task == t.id && o.place == t.«at» && o.role == step.role) MootEntrySuperseded
  st := owe st EffectOweTask { claim := step.claim, role := step.role, task := t.id, place := t.«at»,
                               phase := step.phase, entry, movedBack := false, report := carried }
  return st

def moveOnMovedBack (st : Stepping) (ti : Nat) (carried : Handoff) (ended : Notice) : Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  if t.«at» + 1 > Int64.ofNat t.line.length then
    t := { t with state := TaskDone }
    st := { st with s.tasks := putTask st.s.tasks ti t }
  else
    t := { t with «at» := t.«at» + 1 }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := enterMovedBack st t false carried
  st := (emit st { (default : Effect) with kind := EffectNotice, notice := ended }).2
  return st

def returnWorkMovedBack (st : Stepping) (ti : Nat) (returnTo : Int64) (carried : Handoff) (ended : Notice) :
    Stepping := Id.run do
  let mut st := st
  let mut t := st.s.tasks.getD ti default
  let mut target := returnTo
  if target == 0 then
    target := returnTarget t
  if target == 0 then
    let why := unreturnedReason t.«at» (stepAt t t.«at»).1.role
    t := { t with state := TaskStopped, stoppedReason := why }
    st := { st with s.tasks := putTask st.s.tasks ti t }
    st := mootOwed st (fun o => o.task == t.id) MootTaskStopped
    let (stop, st') := emit st { (default : Effect) with
      kind := EffectStop
      notice := { (default : Notice) with
        to := st.s.owner, kind := NoticeTaskStopped, task := t.id, place := t.«at»,
        why := stoppedSentence st.s.issue t.id why } }
    st := st'
    st := (emit st { (default : Effect) with
      kind := EffectOpen
      «open» := { kind := ObligationNotice, subject := st.s.issue ++ "/" ++ t.id, episode := stop,
                  owner := st.s.owner, workLimit := Core.NoticeBound, «until» := 0 } }).2
    return st
  t := { t with «at» := target, pass := t.pass + 1 }
  st := { st with s.tasks := putTask st.s.tasks ti t }
  st := enterMovedBack st t true carried
  st := (emit st { (default : Effect) with kind := EffectNotice, notice := ended }).2
  return st

def reportMovedBack (s : State) («at» : Core.Time) (r : Report) : State × List Effect := Id.run do
  let mut st : Stepping := { s, effects := [] }
  let (a, ok) := appliedOf s.applied r.key
  if ok then
    if a.report == r.body then
      return (s, [])
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  if r.write == WriteKeyReused then
    return refuse st 409 "HANDOFF_RETRY_CHANGED" (retryChangedWords s.issue)
  else if r.write == WriteFailed then
    return refuse st 502 "DISPATCH_WRITE_FAILED" (writeFailedWords s.issue)
  if r.serving != s.generation || r.generation != s.generation then
    let mut reported := r.serving
    if reported == s.generation then
      reported := r.generation
    return refuseSpent st r "HANDOFF_STALE_GENERATION" (staleGenerationWords s.issue s.generation reported)
  if r.role == Architect then
    return refuseSpent st r "ACCEPTANCE_IS_SIGN_OFF" (signOffWords s.issue)
  let (ti, found) := taskIndex s.tasks r.task
  if !found then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (noStepOfPlanWords r.role s.issue)
  let t := s.tasks.getD ti default
  if t.state == TaskPassed then
    return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (passedWords t.id s.issue)
  let stands := standing t
  let place := rolePlace t r.role
  let mut row := rowAt s.rows t.id place r.role
  let (entry, ran) := entryRun s.runs t.id place r.role
  let mut worker := entry.claim
  let (step, ok) := stepAt t place
  if ok && !ran then
    worker := step.claim
  if worker != "" && r.claim != "" && r.claim != worker then
    return refuse st 409 "HANDOFF_NOT_THE_STEPS_WORKER" (notTheStepsWorkerWords r.claim r.role s.issue worker)
  if r.entry != 0 && entry.entry != 0 && r.entry != entry.entry then
    if !runsAt s.tasks stands r.role then
      return refuse st 409 "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
    else if r.entry > entry.entry then
      return refuse st 409 "HANDOFF_STALE_ENTRY" (unraisedEntryWords s.issue r.role stands entry.entry r.entry)
    let (word, _) := handoffOf stands
    let clause := behindClause (word != "") r.commit s.pullRequest.head entry.movedBack
    if clause != "" then
      if !owes s.owed r.claim entry then
        let (step, _) := stepAt t entry.place
        st := owe st EffectOweEntry { claim := r.claim, role := entry.role, task := entry.task, place := entry.place,
                                      phase := step.phase, entry := entry.entry, movedBack := entry.movedBack,
                                      report := default }
      return refuse st 409 "HANDOFF_STALE_ENTRY" (staleEntryWords s.issue r.role stands entry.entry r.entry clause)
  let reported := reportedPhase s r stands
  let current := reported == stands && (stands != StepPhase || runsAt s.tasks StepPhase r.role)
  let mut late := false
  if !current then
    let left := leftItsPhase s t row entry r
    late := !left && t.state == TaskStopped && stoodAt t == reported && stepOfRole t r.role == t.«at» &&
      isStepPlace t t.«at» && ranUnreported row entry r.claim
    if !left && !late then
      return refuseSpent st r "HANDOFF_NOT_CURRENT_PHASE" (notCurrentPhaseWords r.role stands s.issue)
  if s.lingers then
    return refuseSpent st r "TREE_LINGERING" (lingeringWords s.tree r.role reported s.issue)
  if late then
    st := (emit st { (default : Effect) with
      kind := EffectStop
      notice := { (default : Notice) with
        to := s.owner, kind := NoticeLateReport, task := t.id, place := t.«at»,
        why := lateReportNoticeWords s.issue t.id t.stoppedReason t.«at» r.role r.record r.version } }).2
    return refuseSpent st r "TASK_STOPPED"
      (lateReportWords s.issue t.id t.stoppedReason t.«at» (stepAt t t.«at»).1.role)
  if r.returnTo > 0 then
    let mut site := stepOfRole t r.role
    if current then
      site := t.«at»
    let words := returnRefusal s.issue t site reported r.returnTo
    if words != "" then
      return refuseSpent st r "RETURN_REFUSED" words
  if r.failedTasks.length > 0 && !(current && s.attests && isStepPlace t t.«at») then
    return refuse st 409 "FAILED_TASKS_UNEXPECTED" failedTasksUnexpectedWords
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

  st := spend st r
  row := { row with claim := r.claim, commit := r.commit, verdict := r.verdict, summary := r.summary }
  row := { row with record := r.record, version := r.version, report := r.body, session := r.session }
  row := { row with completed := «at», failedTasks := r.failedTasks }
  if endsRetro then
    row := { row with rating := r.rating, reason := r.reason }
  st := { st with s.rows := putRow st.s.rows row }
  st := { st with s.movedAt := «at» }
  st := closeOwed st (fun o => o.task == t.id && o.place == place && o.role == r.role && o.entry == entry.entry)
    OutcomeAdvanced
  if !current then
    if r.role == Merger && stands == Verifying && s.mergerOwed then
      st := { st with s.mergerOwed := false }
    return (st.s, st.effects)
  if !takes then
    word := ""
  let carried : Handoff := { word, version := row.version, role := row.role, session := row.session,
                             head := row.commit, verdict := row.verdict, summary := row.summary, body := row.report }
  let (ending, _) := stepAt t t.«at»
  let ended : Notice := { (default : Notice) with
    to := s.owner, kind := NoticePhaseFinished, task := t.id, place := t.«at», role := ending.role, phase := stands,
    summary := row.summary, verdict := row.verdict }
  let pr := s.pullRequest
  if stands == Planning || stands == Retro then
    st := moveOnMovedBack st ti carried ended
  else if stands == Implementing then
    if r.gitHubUnread && pr.state == PullRequestOpen && pr.head != r.commit then
      st := (emit st { (default : Effect) with
        kind := EffectNotice
        notice := { (default : Notice) with
          to := s.owner, kind := NoticePullRequestAtOther, task := t.id, place := t.«at»,
          why := pullRequestAtOtherWords t.id s.issue r.commit pr.head } }).2
    else if pr.state == PullRequestOpen || pr.state == PullRequestMerged then
      st := moveOnMovedBack st ti carried ended
  else if stands == Testing || stands == StepPhase then
    if r.verdict == VerdictPass then
      st := moveOnMovedBack st ti carried ended
    else if r.verdict == VerdictFail then
      st := returnWorkMovedBack st ti r.returnTo carried ended
  else if stands == Reviewing then
    if row.decision == DecisionChangesRequested then
      st := returnWorkMovedBack st ti 0 carried ended
    else if row.decision == DecisionApproved && row.decisionHead == pr.head then
      st := moveOnMovedBack st ti carried ended
    else
      st := (emit st { (default : Effect) with
        kind := EffectNotice
        notice := { (default : Notice) with
          to := s.owner, kind := NoticeReviewStuck, task := t.id, place := t.«at»,
          why := reviewStuckWords t.id s.issue row.decision row.decisionHead pr.head } }).2
  return (st.s, st.effects)

def stepMovedBack (s : State) (e : Event) : State × List Effect :=
  if e.kind == EventReport then reportMovedBack s e.«at» e.report
  else if e.kind == EventDelivered then
    let st := closeOwed { s, effects := [] } (fun o => o.effect == e.effect) OutcomeDelivered
    (st.s, st.effects)
  else (s, [])

end Workflow.Faults.Compare
