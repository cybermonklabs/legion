import Engine.Proofs.R9A.FreshStart
import Engine.Proofs.R9A.LaunchFrame
import Engine.Proofs.R9A.EndedFrame

namespace Engine.V7.Contracts.Proofs.R9ADelivery

open Engine.V6 TimedFleet

private def LiveToken (s : RuleRunner.State) (key : EscalationKey) (id : SessionId) : Prop :=
  ∃ phase : AttemptPhase, (world s).daemon.attempts id = some ⟨key, .architect, phase⟩ ∧ phase ≠ .ended

private theorem tokenBlocksLaunch {s : RuleRunner.State} {key : EscalationKey} {id : SessionId}
    (token : LiveToken s key id) : LiveOrReplacing (world s) key := by
  obtain ⟨phase, found, retained⟩ := token
  refine ⟨id, ⟨key, .architect, phase⟩, found, rfl, rfl, ?_⟩
  cases phase
  · exact Or.inr rfl
  · exact Or.inl rfl
  · exact (retained rfl).elim

private theorem tokenOriginInterval (r : Runner Original) (boot : Boots r) (n : Nat)
    (key : EscalationKey) (id : SessionId) (token : LiveToken (r.state n) key id) :
    ∃ authored < n, Seen r authored (.start key id) ∧
      ∀ m, authored < m → m ≤ n → LiveToken (r.state m) key id := by
  obtain ⟨phase, found, live⟩ := token
  obtain ⟨ticket, writtenNow, sameKey, sameRole⟩ := R9A.attemptTicketMatches r boot n id ⟨key, .architect, phase⟩ found
  change ticket.key = key at sameKey
  change ticket.role = .architect at sameRole
  obtain ⟨authored, earlier, written⟩ := R9A.startTicketOrigin r boot n id ticket writtenNow
  have start : Seen r authored (.start key id) := by
    rcases R9A.startWrittenHasLabel r authored id ticket written with architect | worker
    · rwa [sameKey] at architect
    · have fields := (R9A.workerLaunchWrites r authored id ticket.key worker).1
      have impossible := congrArg StartClock.role (Option.some.inj (written.2.1.symm.trans fields))
      change ticket.role = .worker at impossible
      cases sameRole.symm.trans impossible
  refine ⟨authored, earlier, start, ?_⟩
  intro m afterward atMost
  obtain ⟨a, existsAt, keyAt, roleAt⟩ := R9A.attemptIdentityPersists r (authored + 1) id
    ⟨ticket.key, ticket.role, .pending⟩ written.2.2 m (Nat.succ_le_of_lt afterward)
  have keyEq : a.key = key := keyAt.trans sameKey
  have roleEq : a.role = .architect := roleAt.trans sameRole
  have notEnded : a.phase ≠ .ended := by
    intro ended
    have forever := R9A.endedAttemptPersists r m id a existsAt ended n atMost
    have sameAttempt := Option.some.inj (forever.symm.trans found)
    exact live ((congrArg Attempt.phase sameAttempt).symm.trans ended)
  obtain ⟨run, who, state⟩ := a
  change run = key at keyEq
  change who = .architect at roleEq
  subst run
  subst who
  exact ⟨state, existsAt, notEnded⟩

private theorem liveTokenUnique (r : Runner Original) (boot : Boots r) (n : Nat) (key : EscalationKey)
    {left right : SessionId} (l : LiveToken (r.state n) key left) (r' : LiveToken (r.state n) key right) : left = right := by
  obtain ⟨a, aBefore, startsA, liveA⟩ := tokenOriginInterval r boot n key left l
  obtain ⟨b, bBefore, startsB, liveB⟩ := tokenOriginInterval r boot n key right r'
  rcases Nat.lt_trichotomy a b with earlier | same | later
  · exact ((R9A.architectLaunchWrites r b right key startsB).2.2.1
      (tokenBlocksLaunch (liveA b earlier (Nat.le_of_lt bBefore)))).elim
  · subst b
    exact TimedFleet.Event.start.inj (Option.some.inj (startsA.symm.trans startsB)) |>.2
  · exact ((R9A.architectLaunchWrites r a left key startsA).2.2.1
      (tokenBlocksLaunch (liveB a later (Nat.le_of_lt aBefore)))).elim

/-- A live architect at an edge prevents any new architect for its run
from being authored on that edge. A still-live token after the edge is
therefore the same attempt, not a hidden pending replacement. -/
theorem liveArchitectCannotHideNewReplacement (r : Runner Original) (boot : Boots r) (n : Nat)
    (key : EscalationKey) (id : SessionId) (running : (world (r.state n)).currentArchitect key id)
    (other : SessionId) (a : Attempt) (found : (world (r.state (n + 1))).daemon.attempts other = some a)
    (exactKey : a.key = key) (role : a.role = .architect) (phase : a.phase = .running ∨ a.phase = .pending) : other = id := by
  obtain ⟨k, who, status⟩ := a
  change k = key at exactKey
  change who = .architect at role
  subst k
  subst who
  have token : LiveToken (r.state (n + 1)) key other := ⟨status, found, by
    intro ended
    rcases phase with running | pending
    · cases ended.symm.trans running
    · cases ended.symm.trans pending⟩
  obtain ⟨authored, earlier, started, sameInterval⟩ := tokenOriginInterval r boot (n + 1) key other token
  have currentToken : LiveToken (r.state n) key id := ⟨.running, running.2, by decide⟩
  by_cases sameCut : authored = n
  · subst authored
    exact ((R9A.architectLaunchWrites r n other key started).2.2.1 (tokenBlocksLaunch currentToken)).elim
  · exact liveTokenUnique r boot n key (sameInterval n (by omega) (Nat.le_refl _)) currentToken

/-- When the exact running attempt ends, no parallel pending architect
for its issue run was present or silently opened on the same edge. -/
theorem exactArchitectEndLeavesVacancy (r : Runner Original) (boot : Boots r) (n : Nat)
    (key : EscalationKey) (id : SessionId) (running : (world (r.state n)).currentArchitect key id)
    (ended : (world (r.state (n + 1))).daemon.attempts id = some ⟨key, .architect, .ended⟩) :
    ¬ LiveOrReplacing (world (r.state (n + 1))) key := by
  rintro ⟨other, a, found, keyEq, role, phase⟩
  have same := liveArchitectCannotHideNewReplacement r boot n key id running other a found keyEq role phase
  subst other
  have exactRow := Option.some.inj (found.symm.trans ended)
  subst a
  rcases phase with running | pending <;> contradiction

#print axioms liveArchitectCannotHideNewReplacement
#print axioms exactArchitectEndLeavesVacancy

end Engine.V7.Contracts.Proofs.R9ADelivery
