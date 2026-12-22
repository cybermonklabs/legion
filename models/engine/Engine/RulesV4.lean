import Engine.RulesV3

namespace Engine.V4

inductive Escalation where
  | workerExtensions | backwardMoves
  deriving DecidableEq, Repr

structure Issue where
  status : IssueStatus := .in_progress
  epoch : Nat := 0
  backward : Nat := 0
  asked : Option Escalation := none
  recordedStop : Bool := false
  deriving DecidableEq, Repr

def statusOrder : IssueStatus → Nat
  | .triage => 0 | .icebox => 1 | .backlog => 2 | .todo => 3 | .in_progress => 4
  | .testing => 5 | .needs_review => 6 | .retro => 7 | .done => 8

/-- The backward-move budget never refuses an otherwise legal status move. -/
def Issue.move (s : Issue) (target : IssueStatus) : Issue :=
  { s with status := target, backward := s.backward + if statusOrder target < statusOrder s.status then 1 else 0 }

def Issue.mustAskAboutBackwards (limit : Option Nat) (s : Issue) : Bool :=
  match limit with
  | none => false
  | some k => s.asked.isNone && decide (k ≤ s.backward)

def Issue.answer (s : Issue) : Issue := { s with backward := 0, asked := none }

def Issue.resolved (s : Issue) : Prop := s.status = .done ∨ s.asked.isSome ∨ s.recordedStop

/-- An outcome resets the lifecycle clock; an ordinary line of output and a
    still-working report do not. A keep-running answer rearms its own deadline. -/
structure ExtensionClock where
  extensions : Nat := 0
  dueAt : Nat := 0
  deriving DecidableEq, Repr

def ExtensionClock.extend (c : ExtensionClock) (now window : Nat) : ExtensionClock :=
  ⟨c.extensions + 1, now + window⟩

def ExtensionClock.outcome (_ : ExtensionClock) (now window : Nat) : ExtensionClock :=
  ⟨0, now + window⟩

def ExtensionClock.stillWorking (c : ExtensionClock) : ExtensionClock := c

def ExtensionClock.mustAsk (limit : Option Nat) (c : ExtensionClock) (now : Nat) : Bool :=
  match limit with
  | none => false
  | some k => decide (c.dueAt ≤ now ∧ k ≤ c.extensions)

-- An architect obligation retains its own key and deadline across other reports.
structure OwedAct where
  key : Nat
  dueAt : Nat
  deriving DecidableEq, Repr

def OwedAct.expiredAfter (act : OwedAct) (differentEvent now : Nat) : Bool :=
  decide (differentEvent ≠ act.key ∧ act.dueAt ≤ now)

theorem workerExtensionControls :
    let first : ExtensionClock := ⟨0, 2⟩
    let extended := first.extend 2 2
    (extended.stillWorking).dueAt = 4 ∧
    extended.mustAsk (some 1) 3 = false ∧ extended.mustAsk (some 1) 4 = true ∧
    extended.mustAsk none 4 = false ∧ (extended.outcome 4 2).mustAsk (some 1) 6 = false ∧
    (OwedAct.mk 8 4).expiredAfter 9 4 = true := ⟨rfl, rfl, rfl, rfl, rfl, rfl⟩

private def atRework (n : Nat) : Issue := { backward := n }
private def atTest (n : Nat) : Issue := (atRework n).move .testing

def DisplayMove (s : Issue) (target : IssueStatus) (t : Issue) : Prop :=
  ArchitectMove s.status target ∧ t = s.move target

/-- An unbounded backward counter admits an infinite real status cycle, despite
    each move itself being legal and making the authoritative status change. -/
theorem unboundedBackwardsCycle (n : Nat) :
    DisplayMove (atRework n) .testing (atTest n) ∧
    DisplayMove (atTest n) .in_progress (atRework (n + 1)) ∧
    (atRework n).mustAskAboutBackwards none = false ∧
    (atTest n).mustAskAboutBackwards none = false ∧
    ¬ (atRework n).resolved ∧ ¬ (atTest n).resolved := by
  refine ⟨⟨.test, rfl⟩, ⟨.reworkTest, rfl⟩, rfl, rfl, ?_, ?_⟩
  all_goals intro h; rcases h with h | h | h <;> cases h

theorem backwardAskDoesNotRefuseMove :
    DisplayMove (atTest 0) .in_progress (atRework 1) ∧
      (atRework 1).mustAskAboutBackwards (some 1) = true ∧
      ({ atRework 1 with asked := some .backwardMoves } : Issue).resolved ∧
      (({ atRework 1 with asked := some .backwardMoves } : Issue).answer).backward = 0 :=
  ⟨⟨.reworkTest, rfl⟩, rfl, Or.inr (Or.inl rfl), rfl⟩

/-- Counters are prefixes keyed by the next freshly allocated work identity.
    Each event touches the prefix owned by its named part. Every report in this
    trace has a genuine outcome; no still-working report is needed. -/
structure WorkCycle where
  issue : Issue := {}
  architectRequested : Nat := 0
  dispatchCommitted : Nat := 0
  daemonStarted : Nat := 0
  workerReported : Nat := 0
  daemonEnded : Nat := 0

inductive WorkEvent where
  | request (key : Nat) | answerCommitted (key : Nat) | start (key : Nat)
  | reportOutcome (key : Nat) | endSession (key : Nat)

inductive WorkStep : WorkCycle → Part → WorkEvent → WorkCycle → Prop where
  | request (s : WorkCycle) (previousHandled : s.workerReported = s.architectRequested) :
      WorkStep s .agent (.request s.architectRequested)
        { s with architectRequested := s.architectRequested + 1 }
  | answerCommitted (s : WorkCycle) (sent : s.dispatchCommitted < s.architectRequested) :
      WorkStep s .dispatch (.answerCommitted s.dispatchCommitted)
        { s with dispatchCommitted := s.dispatchCommitted + 1 }
  | start (s : WorkCycle) (granted : s.daemonStarted < s.dispatchCommitted)
      (previousEnded : s.daemonEnded = s.daemonStarted) :
      WorkStep s .daemon (.start s.daemonStarted) { s with daemonStarted := s.daemonStarted + 1 }
  | reportOutcome (s : WorkCycle) (running : s.workerReported < s.daemonStarted) :
      WorkStep s .agent (.reportOutcome s.workerReported) { s with workerReported := s.workerReported + 1 }
  | endSession (s : WorkCycle) (reported : s.daemonEnded < s.workerReported) :
      WorkStep s .daemon (.endSession s.daemonEnded) { s with daemonEnded := s.daemonEnded + 1 }

private def ready (n : Nat) : WorkCycle := ⟨{}, n, n, n, n, n⟩
private def requested (n : Nat) : WorkCycle := { ready n with architectRequested := n + 1 }
private def committed (n : Nat) : WorkCycle := { requested n with dispatchCommitted := n + 1 }
private def started (n : Nat) : WorkCycle := { committed n with daemonStarted := n + 1 }
private def reported (n : Nat) : WorkCycle := { started n with workerReported := n + 1 }

/-- Each cycle begins with a fresh work id, gets its committed answer, starts
    the worker, records its actual outcome and lets the worker end. The next
    request handles the current report and starts the same path at a new id. -/
theorem freshWorkCycle (n : Nat) :
    WorkStep (ready n) .agent (.request n) (requested n) ∧
    WorkStep (requested n) .dispatch (.answerCommitted n) (committed n) ∧
    WorkStep (committed n) .daemon (.start n) (started n) ∧
    WorkStep (started n) .agent (.reportOutcome n) (reported n) ∧
    WorkStep (reported n) .daemon (.endSession n) (ready (n + 1)) :=
  ⟨.request _ rfl, .answerCommitted _ (Nat.lt_succ_self _), .start _ (Nat.lt_succ_self _) rfl,
    .reportOutcome _ (Nat.lt_succ_self _), .endSession _ (Nat.lt_succ_self _)⟩

/-- Every cycle phase fails the v4 issue goal, despite all per-work obligations
    being answered by the next path through the cycle. No backward move occurs. -/
theorem freshWorkNeverResolves (n : Nat) :
    ∀ s ∈ [ready n, requested n, committed n, started n, reported n],
      s.issue.backward = 0 ∧ s.issue.status = .in_progress ∧ ¬ s.issue.resolved := by
  intro s member
  simp only [List.mem_cons, List.not_mem_nil, or_false] at member
  rcases member with rfl | rfl | rfl | rfl | rfl
  all_goals refine ⟨rfl, rfl, ?_⟩
  all_goals intro h; rcases h with h | h | h <;> cases h

end Engine.V4
