import Classify.Proofs

/-!
# The two histories that made the CI judgement depend on where a push fell before #6418

**A settlement delivered again after a renumbered one.** A settlement `cA` of h2 (run A:1,
generation 5), then `cB` (A:1 and B:1, generation 3: a listener record the bucket's TTL removed
and wrote again numbers its settlements afresh), then `cA` again. With the push h1..h2 recorded
before h2 arrives no head run is open, and the second `cA` is applied (an equal attempt set at a
higher generation is newer): generation 5. With the push recorded after, a head run is open. The
fold before #6418 dropped the second `cA` there as a copy (`redundantSettlement`), and the
push then closed the run at generation 3. Now a copy is dropped only when it changes nothing
(`redundantSettlement`, `settle`), so the second `cA` is a step and the run closes at generation 5,
as with the push first. The comparison's seeds `redelivery-push-first` and `redelivery-push-last`
hold the Go to the same answers.

**A reopen that names no head.** With a push from h2 to "" (no head) recorded, a reopen at "" moved
the head to "" when that push came first (it chained, so no run opened), and left it at h2 when the
push came after (a run opened, and a step with no head replays as nothing in `applyStep`). Now a
reopen that names no head moves none (`reopen`, `movesBy`), so the head stays h2 in both orders
(seeds `empty-reopen-push-first` and `empty-reopen-push-last`).

Each pair is judged alike by `push_order_never_changes_the_ci_judgement`, which needs no
hypothesis to exclude either history; the values below are checked by `decide`.
-/

namespace Classify.PushOrderRegressions

def run1 (id : Int) (name : String) : AttemptRun :=
  { name := name, id := id, head := "", conclusion := "", githubConclusion := "" }

def cA : Settlement :=
  { head := "h2", checkRuns := some [run1 1 "A"], generation := 5, snapshot := "s5", failing := some [],
    cancelled := some [], statuses := none }

def cB : Settlement :=
  { head := "h2", checkRuns := some [run1 1 "A", run1 1 "B"], generation := 3, snapshot := "s3", failing := some [],
    cancelled := some [], statuses := none }

def p : Push := { sha := "h2", before := "h1", byReviewApp := false, sender := "u" }

def pushFirst : List Input := [.push p, .close "h2" zeroTime, .settle cA, .settle cB, .settle cA]
def pushLast : List Input := [.close "h2" zeroTime, .settle cA, .settle cB, .settle cA, .push p]

theorem push_first_generation : (runFrom (openedPR "h1" zeroTime) pushFirst).ci.fence.generation = 5 := by decide
theorem push_last_generation : (runFrom (openedPR "h1" zeroTime) pushLast).ci.fence.generation = 5 := by decide
theorem push_last_closes_its_run : (runFrom (openedPR "h1" zeroTime) pushLast).run = none := by decide

/-- The settlement that stands does not depend on where the push fell. -/
theorem redelivery_judged_alike :
    (runFrom (openedPR "h1" zeroTime) pushFirst).ci = (runFrom (openedPR "h1" zeroTime) pushLast).ci :=
  push_order_never_changes_the_ci_judgement "h1" zeroTime pushFirst pushLast (by decide)

def q : Push := { sha := "", before := "h2", byReviewApp := false, sender := "u" }
def reopenFirst : List Input := [.push p, .close "h2" zeroTime, .push q, .reopen "" zeroTime]
def reopenLast : List Input := [.push p, .close "h2" zeroTime, .reopen "" zeroTime, .push q]

theorem reopen_push_first_head : (runFrom (openedPR "h1" zeroTime) reopenFirst).ci.head = "h2" := by decide
theorem reopen_push_last_head : (runFrom (openedPR "h1" zeroTime) reopenLast).ci.head = "h2" := by decide

/-- The head a reopen that names no head leaves does not depend on where the push fell. -/
theorem empty_reopen_judged_alike :
    (runFrom (openedPR "h1" zeroTime) reopenFirst).ci = (runFrom (openedPR "h1" zeroTime) reopenLast).ci :=
  push_order_never_changes_the_ci_judgement "h1" zeroTime reopenFirst reopenLast (by decide)

end Classify.PushOrderRegressions
