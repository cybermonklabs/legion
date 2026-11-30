import Classify.Model

/-!
# Why T1 needs `NoRedelivery`: the push's place changes the CI judgement

A settlement `cA` of h2 (run A:1, generation 5), then `cB` (A:1 and B:1, generation 3), then `cA`
again. With the push h1..h2 recorded before h2 arrives no head run is open, and the redelivered
`cA` is applied (an equal attempt set at a higher generation is newer): generation 5. With the
push recorded after, a head run is open, `redundantSettlement` drops the redelivery, and the push
then closes the run: generation 3. The Go code answers the same
(`TestSpikeRedeliveryAfterLowerGenerationDependsOnPushOrder`).
-/

namespace Classify.Counterexample

def run1 (id : Int) (name : String) : AttemptRun :=
  { name := name, id := id, head := "", conclusion := "", githubConclusion := "" }

def cA : Settlement :=
  { head := "h2", checkRuns := some [run1 1 "A"], generation := 5, snapshot := "s5", failing := [], cancelled := [],
    statuses := [] }

def cB : Settlement :=
  { head := "h2", checkRuns := some [run1 1 "A", run1 1 "B"], generation := 3, snapshot := "s3", failing := [],
    cancelled := [], statuses := [] }

def p : Push := { sha := "h2", before := "h1", byReviewApp := false, sender := "u" }

def pushFirst : List Input := [.push p, .close "h2" 0, .settle cA, .settle cB, .settle cA]
def pushLast : List Input := [.close "h2" 0, .settle cA, .settle cB, .settle cA, .push p]

theorem push_first_generation : (runFrom (emptyPR "h1") pushFirst).ci.fence.generation = 5 := by decide
theorem push_last_generation : (runFrom (emptyPR "h1") pushLast).ci.fence.generation = 3 := by decide
theorem push_last_closes_its_run : (runFrom (emptyPR "h1") pushLast).run = none := by decide

/-- The two sequences have the same non-push inputs in the same order, and different CI
judgements: T1 does not hold without `NoRedelivery`. -/
theorem push_order_changes_the_ci_judgement_on_a_redelivery :
    (runFrom (emptyPR "h1") pushFirst).ci ≠ (runFrom (emptyPR "h1") pushLast).ci := by
  intro h
  have := congrArg (fun ci => ci.fence.generation) h
  rw [push_first_generation, push_last_generation] at this
  cases this

/-! A reopen that names no head (`Reopen(pr, "")`) where a recorded push names no head either
(`SHA ""`) moves the head to "" with no run open, and replays as nothing inside a run (`applyStep`
reads a step with no head as no arrival): so T1 also needs `NoEmptyReopen`. [INFERENCE] Neither
a push nor a reopen with an empty head is known to reach the fold; the hypothesis is the price of
the model being exact on every input. -/

def q : Push := { sha := "", before := "h2", byReviewApp := false, sender := "u" }
def reopenFirst : List Input := [.push p, .close "h2" 0, .push q, .reopen ""]
def reopenLast : List Input := [.push p, .close "h2" 0, .reopen "", .push q]

theorem reopen_push_first_head : (runFrom (emptyPR "h1") reopenFirst).ci.head = "" := by decide
theorem reopen_push_last_head : (runFrom (emptyPR "h1") reopenLast).ci.head = "h2" := by decide
end Classify.Counterexample
