import Cores.ProgressLine.Workflow.ProgressPullKeptReport
import Cores.ProgressLine.Workflow.StartRunFrame

namespace ProgressLine
open _root_.Workflow

/-!
# `PullKept` over every event of the copy's `step` (INFRA-6532)

The walk `KeepsPQ` (`ProgressPullKeptWalk.lean`) through each event of `step`: a taken report's stepping
(`PullKeptReport.ReachQ`, `ProgressPullKeptReport.lean`) keeps it, each row it writes of no task running at its merge
where the record holds no pull request (`PullKeptReport.key_safe`); `pullKept_of_keeps` reads `PullKept` off the
walk's end.
-/

namespace Workflow

open DoneOnly PassedNoMerge Progress

namespace PullKeptReport

open C5Reach

/-! ## A taken report keeps the walk -/

theorem phaseAt_congr {u v : Task} (hat : u.«at» = v.«at») (hl : u.line = v.line) : phaseAt u = phaseAt v := by sorry

theorem places_mem {l l' : List Task} (h : Places l' = Places l) {u : Task} (hu : u ∈ l') :
    ∃ v ∈ l, v.id = u.id ∧ v.«at» = u.«at» ∧ v.line = u.line ∧ v.state = u.state := by sorry

/-- In a stepping that keeps the input's places, where the record holds no pull request, no task of a merger's case
key's task runs at its merge (`taken_row_safe`). -/
theorem key_safe {s : State} {r : Report} {l : List Task} (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hT : Taken s r) (hO : ReportOwnRun s r) (hk : Places l = Places s.tasks) {w : Row} (hw : CaseKey s r w)
    (hp : s.pullRequest.state = "") (hr : w.role = Merger) :
    ∀ u ∈ l, u.id = w.task → ¬ (u.state = TaskRunning ∧ phaseAt u = Merging) := by sorry

theorem preQ_keepsPQ {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hT : Taken s r) (hO : ReportOwnRun s r) (h : PreQ s t r st) :
    KeepsPQ { s, effects := [], «at» := t } st [] := by sorry

theorem reachQ_keepsPQ {s : State} {t : Core.Time} {r : Report} {st : Stepping} (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hT : Taken s r) (hO : ReportOwnRun s r) (h : ReachQ s t r st) :
    KeepsPQ { s, effects := [], «at» := t } st [] := by sorry

end PullKeptReport

/-! ## `PullKept` of a walk's end -/

open PullKeptWalk in
/-- **A stepping the walk reaches from a state that keeps `PullKept` keeps it**, where its open runs are a sublist of
the start's at the same generation (`step_runs_sublist`): the pull request, the lines and the rows' order kept, and,
with no pull request recorded, no task running at its merge whose merger's row is completed (`KeepsPQ.done`). -/
theorem pullKept_of_keeps {a X : Stepping} (hK : PullKept a.s) (h : KeepsPQ a X [])
    (hsub : X.s.openRuns.Sublist a.s.openRuns) (hg : X.s.generation = a.s.generation) : PullKept X.s := by sorry

/-! ## Every event of `step` -/

namespace PullKeptStep

open PullKeptReport PullKeptWalk

/-- What `PullKept` reads of a step's output: the end of a walk from a stepping of the input state. -/
def PQOut (s : State) (out : State × List Effect) : Prop :=
  ∃ a X : Stepping, a.s = s ∧ KeepsPQ a X [] ∧ out.1 = X.s

theorem pqOut_of {s : State} {a X : Stepping} (h : KeepsPQ a X []) (hs : a.s = s) (E : List Effect) :
    PQOut s (X.s, E) := by sorry

theorem pqOut_same {s : State} {out : State × List Effect} (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (h : out.1 = s) : PQOut s out := by sorry

theorem pqOut_refuse {s : State} {a X : Stepping} {status : Int64} {code w : String} (h : KeepsPQ a X [])
    (hs : a.s = s) : PQOut s (refuse X status code w) := by sorry

theorem pqOut_refuseSpent {s : State} {a X : Stepping} {r : Report} {code w : String} (h : KeepsPQ a X [])
    (hs : a.s = s) : PQOut s (refuseSpent X r code w) := by sorry

/-- A report's output: a refusal, the state it reads, or a taken report's stepping settled (`report_takenQ`). -/
theorem pqOut_report (s : State) (t : Core.Time) (r : Report) (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hO : ReportOwnRun s r) : PQOut s (report s t r) := by sorry

theorem pqOut_agentAvailable (s : State) (at_ : Core.Time) (g : Int64) (point : Option WorkPoint) (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) : PQOut s (agentAvailable s at_ g point) := by sorry

/-- An `AwaitAgent` changes nothing, ends the task's wait (and owes its start at once, `enterReady`), or holds it in
a wait (`waitAgent`): `AwaitAgentRepeat.awaitAgent_cases`. -/
theorem pqOut_awaitAgent (s : State) (t : Core.Time) (start : Owe) (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) : PQOut s (awaitAgent s t start) := by sorry

/-- The state of an event's output, as the end of a walk from `a` (`kqR_mk`, `kqR_state`). -/
def KeepsPQR (a : Stepping) (p : State × List Effect) : Prop :=
  ∃ (E : List Effect) (t : Core.Time), KeepsPQ a ⟨p.1, E, t⟩ []

theorem kqR_mk {a x : Stepping} {l : List Effect} (h : KeepsPQ a x []) : KeepsPQR a (x.s, l) := by sorry

theorem kqR_state {a : Stepping} {e : State} {l : List Effect} (h : KeepsPQ a ⟨e, [], 0⟩ []) : KeepsPQR a (e, l) := by sorry

/-- The own pull request's event, from the stepping whose pull request it writes (`PullRecorded`: a state the record
writes, so `MergerKept` holds of it at once). -/
theorem pullKept_pullRequestEvent (s : State) (at_ : Core.Time) (p : PullRequestEvent) (hK : PullKept s)
    (hN : (s.tasks.map (·.id)).Nodup) (hP : PullRecorded p)
    (hsub : (pullRequestEvent s at_ p).1.openRuns.Sublist s.openRuns)
    (hg : (pullRequestEvent s at_ p).1.generation = s.generation) : PullKept (pullRequestEvent s at_ p).1 := by sorry

/-- **Every event of the copy's `step` keeps `PullKept`**, from a state with distinct task ids, under the contracts a
fact reads: a report's row is of its task where its role gives its task no place (`ReportOwnRun`), an own pull
request's state is one the record writes (`PullRecorded`). -/
theorem step_pullKept (s : State) (e : Event) (hK : PullKept s) (hN : (s.tasks.map (·.id)).Nodup)
    (hR : e.kind = EventReport → ReportOwnRun s e.report)
    (hP : e.kind = EventPullRequest → PullRecorded e.pullRequest) : PullKept (step s e).1 := by sorry

end PullKeptStep

end Workflow




end ProgressLine
