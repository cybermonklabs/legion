import Engine.Authority

namespace Engine.V6

inductive CandidateKind where
  | fresh | returning
  deriving DecidableEq, Repr

structure Candidate where
  issue : IssueId
  eligibleAt : Nat
  passed : Nat
  kind : CandidateKind
  deriving DecidableEq, Repr

structure AdmissionQueue where
  pending : List Candidate := []
  rank : Table IssueId Nat := fun _ => none

-- Rank does not change either the eligibility timestamp or the pass counter.
def AdmissionQueue.commitRank (q : AdmissionQueue) (rank : Table IssueId Nat) : AdmissionQueue :=
  { q with rank }

def Candidate.older (a b : Candidate) : Prop :=
  a.eligibleAt < b.eligibleAt ∨ (a.eligibleAt = b.eligibleAt ∧ a.issue < b.issue)

def AdmissionQueue.mayPass (q : AdmissionQueue) (limit : Option Nat) (winner : Candidate) : Prop :=
  ∀ c ∈ q.pending, c.older winner →
    (q.rank winner.issue).getD winner.eligibleAt < (q.rank c.issue).getD c.eligibleAt ∧
    ∀ n, limit = some n → c.passed < n

def AdmissionQueue.afterGrant (q : AdmissionQueue) (winner : Candidate) : AdmissionQueue :=
  { q with pending := (q.pending.filter (·.issue != winner.issue)).map fun c =>
      if c.eligibleAt < winner.eligibleAt ∨
          (c.eligibleAt = winner.eligibleAt ∧ c.issue < winner.issue)
      then { c with passed := c.passed + 1 }
      else c }

inductive QueueGrant (limit : Option Nat) : AdmissionQueue → Candidate → AdmissionQueue → Prop where
  | grant (q : AdmissionQueue) (winner : Candidate) (eligible : winner ∈ q.pending)
      (passing : q.mayPass limit winner) : QueueGrant limit q winner (q.afterGrant winner)

theorem exhaustedOlderCannotBePassed {q after : AdmissionQueue} {winner older : Candidate} {limit : Nat}
    (move : QueueGrant (some limit) q winner after) (present : older ∈ q.pending)
    (first : older.older winner) (exhausted : limit ≤ older.passed) : False := by
  cases move with
  | grant _ passing =>
    exact (Nat.not_lt_of_ge exhausted) ((passing older present first).2 limit rfl)

private def rank : Table IssueId Nat := put (put (fun _ => none) 0 (some 1)) 1 (some 0)
private def waiting (n : Nat) : Candidate := ⟨0, 0, n, .fresh⟩
private def returning (n : Nat) : Candidate := ⟨1, n + 1, 0, .returning⟩
private def queued (n : Nat) : AdmissionQueue := ⟨[waiting n, returning n], rank⟩

/-- In a one-slot mutant with no cumulative budget, the returning candidate
    takes the slot at every cycle; on its next wake it joins behind the same
    fresh candidate, whose pass counter has increased by one. -/
theorem unboundedRankCanStarveFresh (n : Nat) :
    QueueGrant none (queued n) (returning n) (⟨[waiting (n + 1)], rank⟩ : AdmissionQueue) := by
  have passing : (queued n).mayPass none (returning n) := by
    intro c member older
    simp only [queued, List.mem_cons, List.not_mem_nil, or_false] at member
    rcases member with rfl | rfl
    · refine ⟨(by decide : 0 < 1), ?_⟩
      intro k impossible
      cases impossible
    · change n + 1 < n + 1 ∨ (n + 1 = n + 1 ∧ (1 : Nat) < 1) at older
      omega
  have selected := QueueGrant.grant (limit := none) (queued n) (returning n) (by simp [queued]) passing
  have next : (queued n).afterGrant (returning n) = (⟨[waiting (n + 1)], rank⟩ : AdmissionQueue) := by
    change (⟨[if 0 < n + 1 ∨ (0 = n + 1 ∧ (0 : Nat) < 1)
                then { waiting n with passed := n + 1 } else waiting n], rank⟩ : AdmissionQueue) = _
    simp [waiting]
  simpa only [next] using selected

theorem rankRevisionDoesNotRefreshPasses (q : AdmissionQueue) (next : Table IssueId Nat) :
    (q.commitRank next).pending = q.pending := rfl

end Engine.V6
