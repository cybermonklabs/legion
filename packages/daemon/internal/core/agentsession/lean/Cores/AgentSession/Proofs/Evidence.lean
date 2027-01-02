import Cores.AgentSession.Props

namespace AgentSession

private theorem endFirstWait_preserves (waits : List EvidenceWait) (w : EvidenceWait)
    (i : Incarnation) (cutoff : Int64) (scope : EvidenceScope)
    (hw : w ∈ waits) (hi : w.incarnation = i)
    (hbad : cutoff < w.lastStarted ∨ (w.lost = true ∧ scope = .generation)) :
    ∃ w' ∈ endFirstWait waits i cutoff scope, w'.incarnation = i := by
  induction waits with
  | nil => simp at hw
  | cons a rest ih =>
    simp only [List.mem_cons] at hw
    simp only [endFirstWait]
    split
    · rename_i eligible
      split
      · rcases hw with rfl | hw
        · exact ⟨{ w with covered := cutoff }, by simp, hi⟩
        · exact ⟨w, by simp [hw], hi⟩
      · rename_i notLost
        rcases hw with rfl | hw
        · simp only [Bool.and_eq_true, decide_eq_true_eq] at eligible
          rcases hbad with hcut | ⟨hlost, hscope⟩
          · exact False.elim (Int64.not_le.mpr hcut eligible.2)
          · simp [hlost, hscope] at notLost
        · exact ⟨w, hw, hi⟩
    · rcases hw with rfl | hw
      · exact ⟨w, by simp, hi⟩
      · obtain ⟨w', hw', hi'⟩ := ih hw
        exact ⟨w', by simp [hw'], hi'⟩

@[simp] private theorem tryComplete_evidence (s : State) :
    (tryComplete s).1.awaitingEvidence = s.awaitingEvidence := by
  unfold tryComplete
  by_cases h1 : (s.stops.isEmpty || !quiet s) = true
  · rw [ite_eq_left_of_eq_true _ _ (eq_true h1)]
  · rw [ite_eq_right_of_eq_false _ _ (eq_false h1)]
    by_cases h2 : (!s.awaitingEvidence.isEmpty) = true
    · rw [ite_eq_left_of_eq_true _ _ (eq_true h2)]
      dsimp only
      split <;> rfl
    · rw [ite_eq_right_of_eq_false _ _ (eq_false h2)]

theorem noStaleEvidence : NoStaleEvidence step := by
  intro s w q i g c sc hw hi hbad
  by_cases hl : s.lost = true
  · exact ⟨w, by simpa [step, hl] using hw, hi⟩
  · have hl' : s.lost = false := by simpa using hl
    by_cases hq : s.seq < q
    · have h := endFirstWait_preserves s.awaitingEvidence w i c sc hw hi hbad
      simpa [step, hl', seqOfFresh, hq, processesEnded] using h
    · exact ⟨w, by simpa [step, hl', seqOfFresh, hq] using hw, hi⟩

example :
    let i : Incarnation := ⟨"executor", "incarnation"⟩
    let events : List Event := [.input 1 true, .turnStarted 2 1,
      .reply 3 1 1 2 [⟨"call", .executor⟩] false .none, .toolPlanned 4 "call" false,
      .toolStarted 5 "call" i]
    let s := (runWith step default events).1
    ∃ w ∈ (step s (.processesEnded 6 i 1 4 .generation)).1.awaitingEvidence,
      w.incarnation = i := by
  exact ⟨⟨⟨"executor", "incarnation"⟩, 5, 0, false⟩, by decide, rfl⟩

/-- info: 'AgentSession.noStaleEvidence' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms noStaleEvidence

end AgentSession
