import Cores.Workflow.StaleEvidenceRules

/-!
# The stale-join rejoin of an attester whose own work is on main keeps its merged work (INFRA-6532, #10082)

LEGION's decision of 2026-12-18 20:16Z: the settle's stale-join rejoin (`RejoinsIdle`, doc.go lines 654-657) takes a
task that implements nothing, passed or running with no wait, whose join went stale, also where its own work is on main
(`onMain`). Main's engine does so: `workflow/attestation.go:672-677` at 689380f4 (and 3161ca6b) reads no own pull
request in that clause, for a passed task and for one running with no wait alike, and its `rejoinAttester` (`:586-615`)
refuses only a task that implements. Before the decision the copy skipped such a task (`!onMain t`), so a tester whose
own pull request a person merged kept its pass of an input's old head, and the input was never attested
(`Faults/OnMainStaleJoinSkips.lean`, ClassifyB's state).

The rejoin runs the task's attesting step again and sends none of its merged work back: it implements nothing, and the
rejoin keeps its id, its own pull request's merge (`pullState`, `pullMergedIntoIssueBase`), the loader's fact
`passedHeadOnMain` and its passed head (`passedHead`).

- `rejoins_on_main` (`RejoinsOnMain`): over every stepping with distinct task ids, on a plan that attests and a tree
  that does not linger, the settle of the attestations rejoins each task on main in `RejoinsIdle` whose join the rerun
  of the done attesters leaves ready and whose first attesting place is on its line: back at that place, running,
  waiting for its join, its count raised by one (the next move M5), and those five fields kept (`KeepsMergedWork`).
  Each pass of the settle is that rerun, then `settlePass` (`settlePassDone`, LEGION 2026-12-18 15:08Z), and the rerun
  can take a need of the task, whose join is then not ready: `rerun_need_counterexample` (`rerunNeedCase`) shows the
  statement without that hypothesis (`RejoinsOnMainAnyJoin`) false on the copy, and
  `StaleEvidence.settle_waits_on_rerun_need` states what the settle does there.
- Over every step, no task on main is sent back but by this rejoin of one that implements nothing
  (`MergedNeverBack.lean`, `step_merged_never_back`), and over every run but by such rejoins (`run_merged_never_back`).
-/

namespace Workflow

namespace OnMainRejoin

open SettleAttest SettleFrame DoneOnly SettleRepeat SettleFixpoint RejoinMono SettleWaits StaleEvidence

/-- `T'`, the settle's output of the input's task `T`: `T` rejoined (back at its first attesting place, running, waiting
for its join, its count raised by one), its merged work kept: its id, its own pull request's merge, `passedHeadOnMain`
and its passed head. -/
def KeepsMergedWork (T T' : Task) : Prop :=
  T'.id = T.id ∧ T'.pullState = T.pullState ∧ T'.pullMergedIntoIssueBase = T.pullMergedIntoIssueBase ∧
    T'.passedHeadOnMain = T.passedHeadOnMain ∧ T'.passedHead = T.passedHead ∧
    T'.«at» = firstAttesting T ∧ T'.state = TaskRunning ∧ T'.wait = WaitJoin ∧ T'.pass = T.pass + 1

instance (T T' : Task) : Decidable (KeepsMergedWork T T') := by unfold KeepsMergedWork; infer_instance

/-- The rule over a settle of the attestations `pass` (LEGION 2026-12-18 20:16Z): from every stepping with distinct task
ids, on a plan that attests and a tree that does not linger, each task on main that the stale-join rejoin takes
(`RejoinsIdle`), whose join the rerun of the done attesters leaves ready (`rerunDone`, the first step of each pass,
LEGION 15:08Z), its first attesting place on its line, is rejoined, its merged work kept. -/
def RejoinsOnMain (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j < st.s.tasks.length, onMain (st.s.tasks.getD j default) = true →
      RejoinsIdle st.s (st.s.tasks.getD j default) →
      JoinReady (rerunDone st).s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      KeepsMergedWork (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

/-- Where the rerun leaves `T`'s join ready, it is the input's join: no task of it was rerun. -/
theorem joinedCurrent_rerun (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (T : Task)
    (hr : JoinReady (rerunDone st).s T) : joinedCurrent (rerunDone st).s.tasks T = joinedCurrent st.s.tasks T :=
  joinedCurrent_rej (RerunDone.rerunDone_rej st hN).tasks T hr

/-- **The rule.** The copy's settle of the attestations rejoins each task on main that the stale-join rejoin takes,
whose join the rerun leaves ready, and keeps its merged work: the first pass's `settle_rule` on the rerun's output,
`outT = Rejoined T`, which the later passes keep (it waits for its join). -/
theorem rejoins_on_main : RejoinsOnMain settleAttestations := by
  intro st hN ha hl j hj _ hR hready hok
  have hRj := RerunDone.rerunDone_rej st hN
  have hNr : ((rerunDone st).s.tasks.map (·.id)).Nodup := by rw [RerunDone.rerunDone_ids]; exact hN
  have har : (rerunDone st).s.attests = true := (RerunDone.rerunDone_attests st).trans ha
  have hlr : (rerunDone st).s.lingers = false := (RerunDone.rerunDone_lingers st).trans hl
  have hjr : j < (rerunDone st).s.tasks.length := by
    rw [length_of_ids (RerunDone.rerunDone_ids st)]; exact hj
  -- the rerun keeps `T`: it is not done
  have hT : (rerunDone st).s.tasks.getD j default = st.s.tasks.getD j default := by
    rcases RerunDone.rerunDone_task st hN j with h | ⟨hr, -, -⟩
    · exact h
    · exfalso
      have := ((RerunDone.rerunsDone_iff _ _).mp hr).1
      rcases hR.2.2.2.1 with hp | ⟨hs, -⟩
      · rw [hp] at this; exact absurd this (by decide)
      · rw [hs] at this; exact absurd this (by decide)
  have hR' : RejoinsIdle (rerunDone st).s ((rerunDone st).s.tasks.getD j default) := by
    rw [hT]
    refine ⟨hR.1, hready, ?_, hR.2.2.2.1, hR.2.2.2.2⟩
    rcases hR.2.2.1 with hc | ⟨hp, he⟩
    · exact Or.inl (by rw [joinedCurrent_rerun st hN _ hready]; exact hc)
    · exact Or.inr ⟨hp, by rw [ownEvidenceStale_rej hRj]; exact he⟩
  obtain ⟨m, -, hA⟩ := settle_rule (rerunDone st) hNr har hlr
  have h1 := ((hA j hjr).2.1 (Or.inl hR') (by rw [hT]; exact hok)).1
  rw [hT] at h1
  have hp1 : (settlePassDone st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) := h1
  have hset : (settleAttestations st).s.tasks.getD j default = Rejoined (st.s.tasks.getD j default) := by
    obtain ⟨k, -, hS, -, hfix⟩ := SettleFixpoint.settle_repeats st hN
    cases k with
    | zero =>
      exfalso
      have hfix' : settlePassDone st = st := hfix
      rw [hfix'] at hp1
      rcases hR.2.2.2.1 with hp | ⟨hs, hw, -⟩
      · have := congrArg Task.state hp1
        simp only [Rejoined] at this
        rw [hp] at this
        exact absurd this (by decide)
      · have := congrArg Task.wait hp1
        simp only [Rejoined] at this
        rw [hw] at this
        exact absurd this (by decide)
    | succ k =>
      rw [hS]
      show (SettleRepeat.passes k (settlePassDone st)).s.tasks.getD j default = _
      rw [RerunDone.joins_passes k (settlePassDone st) (RerunDone.passDone_ids st hN) j (by rw [hp1]; rfl)
        (by rw [hp1]; rfl), hp1]
  rw [hset]
  exact ⟨rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

/-- **The companion: the case `rejoins_on_main` leaves out.** A task in `RejoinsIdle` (on main or not) whose join is
not ready after the first pass's rerun: some need of it is a done tester that the same pass reruns (LEGION 2026-12-18
15:08Z (b)), the settle's result holds that need running and waiting for its join (a next move, M5), and the task's
join is not ready there: it waits on that need (M6). Once the need passes again, `rejoins_on_main` rejoins it.
`rerunNeedCase` is such a state (`rerun_need_control`). -/
theorem rejoin_waits_on_rerun_need (st : Stepping) (hN : (st.s.tasks.map (·.id)).Nodup) (ha : st.s.attests = true)
    (hl : st.s.lingers = false) (j : Nat) (hj : j < st.s.tasks.length)
    (hR : RejoinsIdle st.s (st.s.tasks.getD j default))
    (hnr : ¬ JoinReady (rerunDone st).s (st.s.tasks.getD j default)) :
    ∃ n, n < st.s.tasks.length ∧
      (st.s.tasks.getD n default).id ∈ (st.s.tasks.getD j default).needs ++
        implementationInputs st.s.tasks (st.s.tasks.getD j default) ∧
      rerunsDone st.s (st.s.tasks.getD n default) = true ∧
      (settleAttestations st).s.tasks.getD n default = Rejoined (st.s.tasks.getD n default) ∧
      (Rejoined (st.s.tasks.getD n default)).state = TaskRunning ∧
      (Rejoined (st.s.tasks.getD n default)).wait = WaitJoin ∧
      ¬ JoinReady (settleAttestations st).s (st.s.tasks.getD j default) :=
  settle_waits_on_rerun_need st hN ha hl j hj hR.2.1 hnr

/-! ## The statement without the rerun's hypothesis is false on the copy -/

/-- `RejoinsOnMain` without the hypothesis that the rerun leaves the task's join ready: the statement before the
combination with the rerun of the done attesters (LEGION 2026-12-18 15:08Z). -/
def RejoinsOnMainAnyJoin (pass : Stepping → Stepping) : Prop :=
  ∀ st : Stepping, (st.s.tasks.map (·.id)).Nodup → st.s.attests = true → st.s.lingers = false →
    ∀ j < st.s.tasks.length, onMain (st.s.tasks.getD j default) = true →
      RejoinsIdle st.s (st.s.tasks.getD j default) →
      (stepAt (st.s.tasks.getD j default) (firstAttesting (st.s.tasks.getD j default))).2 = true →
      KeepsMergedWork (st.s.tasks.getD j default) ((pass st).s.tasks.getD j default)

def implStep : LineStep :=
  { (default : LineStep) with phase := Implementing, role := Implementer, claim := "i", implements := true }
def testStep : LineStep := { (default : LineStep) with phase := Testing, role := Tester, claim := "t", attests := true }

/-- `e` implements and is done at `e1`; `a` tests `e`, is done at `h1`, and holds its pass of `e` at `e0` (stale);
`b` tests `a`, passed, its own pull request merged to main, its join holding `a` at `h0`. -/
def rerunNeedCase : Stepping :=
  { s := { (default : State) with
      attests := true, runningAgentsKnown := true,
      tasks := [
        { (default : Task) with
          id := "e", line := [implStep], «at» := 1, state := TaskDone, passedHead := "e1", joinedHead := "e1",
          joinedInputs := [{ key := "head:e", head := "e1" }] },
        { (default : Task) with
          id := "a", line := [testStep], «at» := 1, state := TaskDone, needs := ["e"], passedHead := "h1",
          joinedHead := "h1", joinedInputs := [{ key := "e", head := "e1" }] },
        { (default : Task) with
          id := "b", line := [testStep], «at» := 1, state := TaskPassed, needs := ["a"], passedHead := "hb",
          joinedHead := "hb", joinedInputs := [{ key := "a", head := "h0" }], pullState := PullRequestMerged,
          pullHead := "hb" }],
      evidence := [{ (default : Attestation) with
        task := "e", attester := "a", position := 1, sourceHead := "e0", readHead := "h1", verdict := VerdictPass }] },
    effects := [], «at» := 300 }

/-- **The counterexample.** In `rerunNeedCase`, `b` is on main and in `RejoinsIdle` (its join holds `a` at `h0`, `a`
passed at `h1`), and its first attesting place is on its line; the rerun takes `a` (done, its pass of `e` stale), so
`b`'s join is not ready after it, and the settle leaves `b` passed: not rejoined. -/
theorem rerun_need_counterexample : ¬ RejoinsOnMainAnyJoin settleAttestations := by
  intro h
  have hk := h rerunNeedCase (by decide +kernel) rfl rfl 2 (by decide +kernel) (by decide +kernel)
    (by unfold RejoinsIdle JoinReady; decide +kernel) (by decide +kernel)
  have hn : ¬ KeepsMergedWork (rerunNeedCase.s.tasks.getD 2 default)
      ((settleAttestations rerunNeedCase).s.tasks.getD 2 default) := by decide +kernel
  exact hn hk

/-- The control: the rerun takes `a`, and leaves `b`'s join not ready. -/
theorem rerun_need_control :
    rerunsDone rerunNeedCase.s (rerunNeedCase.s.tasks.getD 1 default) = true ∧
      ¬ JoinReady (rerunDone rerunNeedCase).s (rerunNeedCase.s.tasks.getD 2 default) ∧
      ((settleAttestations rerunNeedCase).s.tasks.getD 2 default).state = TaskPassed := by
  unfold JoinReady
  decide +kernel

/-- info: 'Workflow.OnMainRejoin.rejoins_on_main' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rejoins_on_main
/--
info: 'Workflow.OnMainRejoin.rerun_need_counterexample' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rerun_need_counterexample
/-- info: 'Workflow.OnMainRejoin.rerun_need_control' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms rerun_need_control
/--
info: 'Workflow.OnMainRejoin.rejoin_waits_on_rerun_need' depends on axioms: [propext, Classical.choice, Quot.sound]
-/
#guard_msgs in #print axioms rejoin_waits_on_rerun_need

end OnMainRejoin

end Workflow
