import Engine.TerminalV7

namespace Engine.V7

open Engine.V6

private def baseIssue : Issue := { row := ⟨.in_progress, true, ⟨2, 0⟩⟩ }
private def childIssue : Issue := { row := ⟨.todo, true, ⟨1, 0⟩⟩ }
private def rootKey : EscalationKey := ⟨0, 0⟩
private def childKey : EscalationKey := ⟨1, 0⟩
private def root : World := {
  dispatch := { issues := put (fun _ => none) 0 (some baseIssue) }
  daemon := { slots := [0], attempts := put (fun _ => none) 0 (some ⟨rootKey, .architect, .pending⟩) } }
private def original : State := { world := root }
private def failed : State := { original with
  world := { root with daemon := { root.daemon with
    attempts := put root.daemon.attempts 0 (some ⟨rootKey, .architect, .ended⟩) } }
  retries := put original.retries rootKey (some ⟨1, 1⟩)
  failures := put original.failures 0 (some .runtimeRefused) }
private def retrying : State := { failed with world := { failed.world with daemon := { failed.world.daemon with
  attempts := put failed.world.daemon.attempts 1 (some ⟨rootKey, .architect, .pending⟩) } } }

private theorem noRootPersonWait : ¬ failed.world.openPersonWait rootKey := by
  rintro ⟨_, _, impossible, _⟩
  cases impossible

theorem rootFailureRetriesWithoutNotice :
    Step original .daemon (.failedAttempt 0) failed ∧
    failed.failures 0 = some .runtimeRefused ∧
    Step failed .daemon (.retryArchitect rootKey 1) retrying ∧
    retrying.world.daemon.exhausted = [] ∧ retrying.world.daemon.deadlock.notices = [] :=
  ⟨.failAttempt original 0 ⟨rootKey, .architect, .pending⟩ 0 2 .runtimeRefused rfl (by decide),
    rfl, .retryArchitect failed rootKey 1 baseIssue 1 rfl rfl (Or.inl rfl) (by decide) rfl noRootPersonWait
      (by decide : 1 ≤ 1), rfl, rfl⟩

private def mixed : State := {
  capacity := 2
  eligibleSince := put (fun _ => none) childKey (some 0)
  world := {
    dispatch := {
      issues := put (put (put (fun _ => none) 0 (some baseIssue)) 1 (some childIssue)) 2 (some baseIssue)
      parents := put (fun _ => none) 1 (some 0) }
    daemon := {
      slots := [0, 2]
      attempts := put (put (fun _ => none) 2 (some ⟨⟨2, 0⟩, .worker, .running⟩))
        0 (some ⟨rootKey, .architect, .running⟩)
      architectAuthority := put (fun _ => none) rootKey (some 0) } } }
private def parentKey : ParentDutyKey := ⟨rootKey, childKey, .childOverdue, 0, 0⟩
private def notice : ParentDuty := ⟨4, 8⟩
private def queued : State := { mixed with pending := put mixed.pending parentKey (some notice) }
private def committed : State := { queued with owed := put queued.owed parentKey (some notice) }
private def response : ParentChoice := ⟨0, 0, 0, .waitUntil 9⟩
private def choice : State := { committed with parentChoices := put committed.parentChoices parentKey (some response) }
private def decided : State := { choice with decisions := put choice.decisions parentKey (some (.waitUntil 9)) }
private def rearmed : ParentDutyKey := { parentKey with episode := 1 }
private def later : State := { decided with pending := put decided.pending rearmed (some ⟨9, 13⟩) }

private theorem currentMixed (episode : Nat) : ({ parentKey with episode }).current mixed.world :=
  ⟨rfl, baseIssue, childIssue, rfl, rfl, rfl, rfl, Or.inl rfl,
    (fun _ => (by decide : 1 ∉ ([0, 2] : List Nat))), rfl⟩

/-- With no free slot and a productive second holder, the old all-held-waiting
    predicate is false. The child timer still creates the parent's owed decision. -/
theorem parentDutyMixedHolderAndRearms :
    mixed.world.blocked 2 = false ∧
    Step mixed .daemon (.enqueue parentKey) queued ∧
    Step queued .dispatch (.commit parentKey) committed ∧
    Step committed .agent (.decide parentKey) choice ∧
    Step choice .dispatch (.commitParentChoice parentKey) decided ∧
    Step decided .daemon (.engine .reboot) decided ∧
    Step decided .daemon (.enqueue rearmed) later ∧
    later.pending rearmed = some ⟨9, 13⟩ := by
  refine ⟨rfl, .overdueChild mixed parentKey 0 4 4 8 rfl (currentMixed 0) rfl (by decide) (by decide)
    (Or.inl rfl) rfl, .commitDuty queued parentKey notice rfl (currentMixed 0) rfl rfl,
    .parentDecides committed parentKey notice baseIssue response rfl (currentMixed 0) rfl rfl rfl ⟨rfl, rfl⟩ rfl,
    .commitParentChoice choice parentKey response baseIssue rfl (currentMixed 0) rfl rfl rfl ⟨rfl, rfl⟩
      rfl rfl (by decide),
    .engine decided .daemon .reboot mixed.world (.reboot _) rfl,
    .overdueChild decided rearmed 0 9 4 13 rfl (currentMixed 1) rfl (by decide) (by decide) ?_ rfl, rfl⟩
  exact Or.inr ⟨0, 9, rfl, rfl, Nat.le_refl _⟩

/-- The original mixed-holder trigger never creates this request, even though
    the new rule opens it at the child's own admission deadline. -/
theorem mixedHolderRuleRemovalControl :
    mixed.world.blocked 2 = false ∧ mixed.pending parentKey = none ∧
      Step mixed .daemon (.enqueue parentKey) queued ∧ queued.pending parentKey = some notice :=
  ⟨rfl, rfl, parentDutyMixedHolderAndRearms.2.1, rfl⟩

private def ignoredParentRequest : Run where
  state _ := queued
  owner _ := .daemon
  action _ := .engine .reboot
  valid _ := .engine queued .daemon .reboot queued.world (.reboot _) rfl

theorem parentRequestWithoutDispatchFairness :
    (∀ n, ¬ (ignoredParentRequest.state n).parentRequestAnswered parentKey notice) ∧
    ¬ ignoredParentRequest.weakFair parentKey.answer := by
  constructor
  · intro _ answered
    rcases answered with committed | refused
    · cases committed
    · cases refused
  · intro fair
    obtain ⟨_, _, reply⟩ := fair 0 (fun _ _ =>
      ⟨.dispatch, .commit parentKey, committed,
        .commitDuty queued parentKey notice rfl (currentMixed 0) rfl rfl, rfl⟩)
    exact reply

private def ask : PersonAsk := ⟨rootKey, 8, .workDecision 11⟩
private def asking : World := {
  dispatch := { root.dispatch with personAsks := put root.dispatch.personAsks 3 (some ask) }
  daemon := { root.daemon with
    attempts := put root.daemon.attempts 0 (some ⟨rootKey, .architect, .running⟩)
    architectAuthority := put root.daemon.architectAuthority rootKey (some 0) } }
private def declared : World := { asking with agents := { asking.agents with
  personWaitIntents := put asking.agents.personWaitIntents 0 (some 3) } }
private def waiting : World := { declared with daemon := { declared.daemon with
  personWaits := put declared.daemon.personWaits 0 (some 3) } }
private def answered : World := { waiting with dispatch := { waiting.dispatch with
  personAnswers := put waiting.dispatch.personAnswers 3 (some ())
  obligations := put waiting.dispatch.obligations 11 (some ⟨rootKey, 5, 10⟩) } }
private def woken : World := { answered with daemon := { answered.daemon with
  personWaits := put answered.daemon.personWaits 0 none } }

theorem personWaitAndWakeControl :
    Move asking .agent (.declarePersonWait 0 3 0) declared ∧
    Move declared .daemon (.acceptPersonWait 0) waiting ∧
    waiting.openPersonWait rootKey ∧ waiting.daemon.slots = [0] ∧
    (∀ t, ¬ Step { world := waiting } .daemon (.retryArchitect rootKey 1) t) ∧
    Move waiting .dispatch (.answerAsk 3) answered ∧
    Move answered .daemon (.wakePersonWait 0) woken ∧ woken.daemon.personWaits 0 = none := by
  have person : waiting.openPersonWait rootKey := ⟨3, ask, rfl, rfl, rfl, rfl⟩
  refine ⟨.declarePersonWait asking 3 0 0 ask baseIssue rfl rfl rfl rfl ⟨rfl, rfl⟩ (by decide),
    .acceptPersonWait declared 0 3 rfl rfl, person, rfl,
    fun _ => r9B_noReplacementDuringPersonWait person,
    .answerAsk waiting 3 11 5 10 ask rfl rfl rfl, .wakePersonWait answered 0 3 rfl rfl, rfl⟩

private def ignoredWake : FleetRun where
  state _ := answered
  owner _ := .daemon
  event _ := .reboot
  valid _ := .reboot answered

theorem answeredPersonWaitWithoutWakeFairness :
    (∀ n, (ignoredWake.state n).daemon.personWaits 0 = some 3) ∧
    ¬ ignoredWake.weakFair (· = .wakePersonWait 0) := by
  refine ⟨fun _ => rfl, ?_⟩
  intro fairness
  obtain ⟨_, _, impossible⟩ := fairness 0 (fun _ _ =>
    ⟨.daemon, .wakePersonWait 0, woken, .wakePersonWait answered 0 3 rfl rfl, rfl⟩)
  cases impossible

private def deliveryCheck : CheckSubject := ⟨0, 0⟩
private def closeBasis (withResult : Bool) : CloseBasis := {
  issueRevision := 2
  verification := some ⟨1, [], .noRepository deliveryCheck⟩
  results := if withResult then put (fun _ => none) deliveryCheck (some .holds) else fun _ => none }
private def closeWorld (withResult : Bool) : World := { root with
  dispatch := { root.dispatch with
    issues := put root.dispatch.issues 0 (some { baseIssue with closeBasis := closeBasis withResult }) }
  daemon := { root.daemon with
    attempts := put root.daemon.attempts 0 (some ⟨rootKey, .architect, .running⟩)
    architectAuthority := put root.daemon.architectAuthority rootKey (some 0) } }
private def request : TerminalRequest := .close rootKey 0 0 0
private def closing (allowed : Bool) : TerminalState := {
  engine := { world := closeWorld allowed }, outbox := put (fun _ => none) 2 (some request) }

private theorem readyClose : request.ready (closeWorld true) := by
  refine ⟨_, rfl, rfl, Or.inl rfl, rfl, ⟨rfl, _, rfl, ?_, rfl, rfl, rfl⟩, rfl, rfl, rfl, rfl⟩
  intro c member
  cases member

private theorem missingClose : ¬ request.ready (closeWorld false) := by
  intro ready
  obtain ⟨x, found, _, _, _, basis, _⟩ := ready
  have same : { baseIssue with closeBasis := closeBasis false } = x := Option.some.inj found
  subst x
  obtain ⟨_, v, verified, agreed, delivered, _⟩ := basis
  have actual : ⟨1, [], .noRepository deliveryCheck⟩ = v := Option.some.inj verified
  subst v
  cases delivered

theorem finalRequestCommitAndRefusalControl :
    (∃ t, TerminalStep (closing true) .dispatch (.answer 2) t ∧ request.completed t.engine.world) ∧
    (∃ t, TerminalStep (closing false) .dispatch (.answer 2) t ∧
      t.replies 2 = some .refused ∧ t.architectNext 2 = some 0 ∧ ¬ request.completed t.engine.world) := by
  obtain ⟨after, committed⟩ := readyTerminalCommit request _ readyClose
  refine ⟨⟨_, .accept (closing true) 2 request after rfl rfl committed,
    committed.completed⟩, ?_⟩
  refine ⟨_, .refuse (closing false) 2 request rfl rfl missingClose, rfl, rfl, ?_⟩
  rintro ⟨x, found, closed | stopped⟩
  · have same : { baseIssue with closeBasis := closeBasis false } = x := Option.some.inj found
    subst x
    cases closed
  · obtain ⟨_, receipt, _⟩ := stopped
    have same : { baseIssue with closeBasis := closeBasis false } = x := Option.some.inj found
    subst x
    cases receipt

private theorem answerRequiresPending {s t : TerminalState} {p : Part} {id : Nat}
    (step : TerminalStep s p (.answer id) t) :
    (∃ req, s.outbox id = some req) ∧ s.replies id = none := by
  cases step <;> exact ⟨⟨_, by assumption⟩, by assumption⟩

private def answerThenReboot (before after : TerminalState) (id : Nat)
    (answer : TerminalStep before .dispatch (.answer id) after) : TerminalRun where
  state | 0 => before | _ + 1 => after
  owner | 0 => .dispatch | _ + 1 => .daemon
  action | 0 => .answer id | _ + 1 => .engine (.engine .reboot)
  valid n := by
    cases n with
    | zero => exact answer
    | succ =>
      exact .engine after .daemon (.engine .reboot) after.engine
        (.engine after.engine .daemon .reboot after.engine.world (.reboot _) rfl)

theorem authorizedCloseHasFairInfiniteWitness :
    ∃ run : TerminalRun, run.dispatchAvailable ∧
      (run.state 0).outbox 2 = some request ∧
      (run.state 0).replies 2 = none ∧
      request.completed (run.state 1).engine.world := by
  obtain ⟨world, commit⟩ := readyTerminalCommit request _ readyClose
  let before := closing true
  let after := { before with
    engine := { before.engine with world }
    replies := put before.replies 2 (some .committed) }
  let run := answerThenReboot before after 2 (.accept before 2 request world rfl rfl commit)
  refine ⟨run, ?_, rfl, rfl, commit.completed⟩
  intro id n enabled
  obtain ⟨_, step⟩ := enabled (n + 1) (Nat.le_succ _)
  obtain ⟨⟨payload, sent⟩, pending⟩ := answerRequiresPending step
  change put (fun _ => none) 2 (some request) id = some payload at sent
  change put (fun _ => none) 2 (some TerminalReply.committed) id = none at pending
  by_cases same : id = 2
  · simp [put, same] at pending
  · simp [put, same] at sent

theorem closeCanBecomeReadyBeforeHandling :
    ∃ run : TerminalRun, run.dispatchAvailable ∧
      (run.state 0).outbox 2 = some request ∧ (run.state 0).replies 2 = none ∧
      ¬ request.ready (run.state 0).engine.world ∧ run.action 1 = .answer 2 ∧
      request.ready (run.state 1).engine.world ∧
      TerminalCommit request (run.state 1).engine.world (run.state 2).engine.world := by
  obtain ⟨world, commit⟩ := readyTerminalCommit request _ readyClose
  let before := closing true
  let after := { before with
    engine := { before.engine with world }
    replies := put before.replies 2 (some .committed) }
  let suffix := answerThenReboot before after 2 (.accept before 2 request world rfl rfl commit)
  let run : TerminalRun := {
    state | 0 => closing false | n + 1 => suffix.state n
    owner | 0 => .dispatch | n + 1 => suffix.owner n
    action | 0 => .engine (.engine (.basisRecorded 0)) | n + 1 => suffix.action n
    valid n := by
      cases n with
      | zero =>
        have basis := Move.recordBasis (closeWorld false) 0
          { baseIssue with closeBasis := closeBasis false } (closeBasis true) rfl rfl
        have updated : Move (closeWorld false) .dispatch (.basisRecorded 0) (closeWorld true) := by
          have overwrite : ∀ (a b : Issue), put (put root.dispatch.issues 0 (some a)) 0 (some b) =
              put root.dispatch.issues 0 (some b) := by
            intro a b
            funext i
            by_cases h : i = 0 <;> simp [put, h]
          simpa only [closeWorld, overwrite] using basis
        exact .engine _ .dispatch (.engine (.basisRecorded 0)) before.engine
          (.engine _ _ _ _ updated rfl)
      | succ k => exact suffix.valid k }
  refine ⟨run, ?_, rfl, rfl, missingClose, rfl, readyClose, commit⟩
  intro id n enabled
  obtain ⟨_, step⟩ := enabled (n + 2) (by omega)
  obtain ⟨⟨payload, sent⟩, pending⟩ := answerRequiresPending step
  change put (fun _ => none) 2 (some request) id = some payload at sent
  change put (fun _ => none) 2 (some TerminalReply.committed) id = none at pending
  by_cases same : id = 2
  · simp [put, same] at pending
  · simp [put, same] at sent

end Engine.V7
