import Cores.TaskGraph.Props

/-! # `TaskGraph.Proofs`: the copy keeps each promise of `Props` -/

namespace TaskGraph

/-! ## Failed work -/

private theorem mem_insertSorted {a s : String} : ∀ {l : List String},
    a ∈ insertSorted s l ↔ a = s ∨ a ∈ l
  | [] => by simp [insertSorted]
  | t :: l => by
    unfold insertSorted
    split
    · simp
    · simp only [List.mem_cons, mem_insertSorted (l := l)]; grind

private theorem mem_sorted {a : String} : ∀ {l : List String}, a ∈ sorted l ↔ a ∈ l
  | [] => by simp [sorted]
  | t :: l => by
    change a ∈ insertSorted t (sorted l) ↔ _
    rw [mem_insertSorted, mem_sorted, List.mem_cons]

private theorem memberSettled_iff (i : Issue) (round : FailureRound) (m : String) :
    memberSettled i round m = true ↔ Settled i round m := by
  simp only [memberSettled, Settled]
  cases i.failureAttempts.lookup m with
  | none => simp
  | some a =>
    simp only [Option.any_some, Option.some.injEq, exists_eq_left', roundMemberSettled]
    by_cases he : a.excused = true
    · simp [he]
    by_cases hr : m ∈ round.released ∧ (a.receipt = "" ∨ a.decision = "waiting")
    · have hb : (round.released.contains m && (a.receipt == "" || a.decision == "waiting")) = true := by
        simpa using hr
      rw [ite_eq_right he, ite_eq_left hb, ite_eq_left hr]
      simp [he]
    · have hb : ¬ (round.released.contains m && (a.receipt == "" || a.decision == "waiting")) = true := by
        simpa using hr
      rw [ite_eq_right he, ite_eq_right hb, ite_eq_right hr]
      simp [he, and_assoc]

private theorem mem_findings {i : Issue} {round : FailureRound} {id f : String} :
    f ∈ sorted (findingsOf i round id).eraseDups ↔ Finds i round id f := by
  rw [mem_sorted, List.mem_eraseDups]
  simp only [findingsOf, List.mem_map, List.mem_filter, Bool.and_eq_true, beq_iff_eq,
    List.contains_iff_mem]
  constructor
  · rintro ⟨_, ⟨⟨m, hm, rfl⟩, ⟨hd, hf⟩, hr⟩, rfl⟩
    exact ⟨m, hm, hd, hf, rfl, hr⟩
  · rintro ⟨m, hm, hd, hf, rfl, hr⟩
    exact ⟨_, ⟨⟨m, hm, rfl⟩, ⟨hd, hf⟩, hr⟩, rfl⟩

private theorem decideReturn_some {i : Issue} {id : String} {r : Retry}
    (h : decideReturn i id = some r) : Returns i id r := by
  unfold decideReturn at h
  dsimp only at h
  split at h
  · simp at h
  next ha =>
    split at h
    · simp at h
    next round hround =>
      split at h
      · simp at h
      next hs =>
        split at h
        · simp at h
        next hf =>
          obtain rfl := Option.some.inj h
          refine ⟨by grind, by grind, rfl, ?_, round, hround, rfl, by grind, ?_, fun f => mem_findings⟩
          · simp only [Bool.or_eq_true, Bool.and_eq_true, List.isEmpty_iff] at hf
            grind
          · intro hc m hm
            rw [← memberSettled_iff]
            have hc : ciFailuresOf i id = [] := hc
            simp only [hc, List.isEmpty_nil, Bool.true_and, Bool.not_eq_true', Bool.not_eq_false,
              List.all_eq_true] at hs
            exact hs m hm

private theorem decideReturn_none {i : Issue} {id : String} (h : decideReturn i id = none) :
    ¬ ∃ r, Returns i id r := by
  rintro ⟨r, hs, hfree, hci, hfail, round, hround, hid, hne, hset, hfind⟩
  have hfound : sorted (findingsOf i round id).eraseDups = [] → r.findings = [] := by
    intro he
    refine List.eq_nil_iff_forall_not_mem.mpr fun f hf => ?_
    have := mem_findings.mpr ((hfind f).mp hf)
    simp [he] at this
  have hall : ciFailuresOf i id = [] → round.members.all (memberSettled i round) = true := by
    intro hc
    exact List.all_eq_true.mpr fun m hm => (memberSettled_iff i round m).mpr (hset (hci.trans hc) m hm)
  unfold decideReturn at h
  simp only [hround] at h
  split at h
  · grind
  split at h
  next hw =>
    simp only [Bool.and_eq_true, List.isEmpty_iff, Bool.not_eq_true'] at hw
    simp [hall hw.1] at hw
  split at h
  next he =>
    simp only [Bool.or_eq_true, Bool.and_eq_true, List.isEmpty_iff, beq_iff_eq] at he
    rcases he with he | ⟨hf, hc⟩
    · exact hne (hid ▸ he)
    · rcases hfail with h' | h'
      · exact h' (hfound hf)
      · exact h' (hci.trans hc)
  · simp at h

/-! ## One slot -/

private theorem ended_iff (i : Issue) (s : Slot) :
    (s.cancelled || s.releasing || i.stopped ||
      i.closed && !(i.closed && (s.role == "retro" || s.continueAfterClose)) &&
        !(i.closed && s.retroWorker)) = true ↔ Ended i s := by
  simp only [Ended, GoesOn]
  grind

/-- What the loop body does with a slot, in the words of `Props`. -/
private theorem slotActions_cases (i : Issue) (s : Slot) :
    (slotActions i s = [] ∧ SlotWaits i s) ∨
    (slotActions i s = [release s] ∧ s.key ≠ "" ∧ Holds i s ∧ Ended i s) ∨
    (slotActions i s = [launch s] ∧ s.key ≠ "" ∧ (s.teamRun = "" ∨ Holds i s) ∧ ¬ Ended i s ∧
      (i.runnable = true ∧ i.admitted = true ∨ GoesOn i s ∧ Holds i s) ∧
      (¬ ∃ r, ReturnDue i s r) ∧ (s.ready = true ∨ Holds i s ∧ s.launchReady = true)) ∨
    ∃ r, slotActions i s = [giveBack s r] ∧ ReturnDue i s r := by
  unfold slotActions
  dsimp only
  split
  · left
    refine ⟨rfl, ?_⟩
    by_cases h : s.key = ""
    · exact .noKey h
    · exact .anotherTeams (by grind) (by grind)
  next hk =>
    split
    next he =>
      have he := (ended_iff i s).mp he
      split
      · right; left; exact ⟨rfl, by grind, by simp only [Holds]; grind, he⟩
      · left; exact ⟨rfl, .endedAndUnheld he (by grind)⟩
    next he =>
      have he := mt (ended_iff i s).mpr he
      split
      · left
        refine ⟨rfl, ?_⟩
        have hg : ¬ (GoesOn i s ∧ Holds i s) := by simp only [GoesOn, Holds]; grind
        by_cases h : i.runnable = false
        · exact .issueNotRunnable he hg h
        · exact .issueNotAdmitted he hg (by grind)
      next hr =>
        have hruns : i.runnable = true ∧ i.admitted = true ∨ GoesOn i s ∧ Holds i s := by
          simp only [GoesOn, Holds]; grind
        split
        next r hd =>
          right; right; right
          have ho : (s.teamRun != "" && s.teamRun == i.teamRun) = true := by
            by_cases ho : (s.teamRun != "" && s.teamRun == i.teamRun) = true
            · exact ho
            · simp [ho] at hd
          rw [ite_eq_left ho] at hd
          exact ⟨r, rfl, by grind, by simp only [Holds]; grind, he, hruns.imp id (·.1),
            decideReturn_some hd⟩
        next hd =>
          have hn : ¬ ∃ r, ReturnDue i s r := by
            rintro ⟨r, h⟩
            have ho : (s.teamRun != "" && s.teamRun == i.teamRun) = true := by
              have := h.holds; simp only [Holds] at this; grind
            rw [ite_eq_left ho] at hd
            exact decideReturn_none hd ⟨r, h.returns⟩
          split
          · right; right; left
            exact ⟨rfl, by grind, by simp only [Holds]; grind, he, hruns, hn, by simp only [Holds]; grind⟩
          · left; exact ⟨rfl, .notReady he (by grind) (by simp only [Holds]; grind) hn⟩

private theorem mem_slotActions {i : Issue} {s : Slot} {a : Action} (h : a ∈ slotActions i s) :
    (a = launch s ∨ a = release s ∨ ∃ r, a = giveBack s r) ∧ a.task = s.key ∧ s.key ≠ "" := by
  rcases slotActions_cases i s with h' | h' | h' | ⟨r, h', hd⟩
  · simp [h'.1] at h
  · rw [h'.1, List.mem_singleton] at h; exact ⟨.inr (.inl h), by simp [h, release], h'.2.1⟩
  · rw [h'.1, List.mem_singleton] at h; exact ⟨.inl h, by simp [h, launch], h'.2.1⟩
  · rw [h', List.mem_singleton] at h; exact ⟨.inr (.inr ⟨r, h⟩), by simp [h, giveBack], hd.keyed⟩

/-- A slot whose failed work is due back does not wait. -/
private theorem waits_not_due {i : Issue} {s : Slot} (h : SlotWaits i s) : ¬ ∃ r, ReturnDue i s r := by
  rintro ⟨r, hd⟩
  have hh := hd.holds
  cases h with
  | noKey h => exact hd.keyed h
  | anotherTeams _ h => exact h hh.2
  | endedAndUnheld h => exact hd.goesOn h
  | issueNotRunnable _ hg h =>
    rcases hd.runs with h' | h'
    · simp [h] at h'
    · exact hg ⟨h', hh⟩
  | issueNotAdmitted _ hg h =>
    rcases hd.runs with h' | h'
    · simp [h] at h'
    · exact hg ⟨h', hh⟩
  | notReady _ _ _ h => exact h ⟨r, hd⟩

/-- A slot that waits gets no action, so each reason of `SlotWaits` does hold the slot. -/
private theorem slotActions_eq_nil_iff (i : Issue) (s : Slot) : slotActions i s = [] ↔ SlotWaits i s := by
  constructor
  · intro h
    rcases slotActions_cases i s with h' | h' | h' | ⟨r, h', _⟩
    · exact h'.2
    · simp [h'.1] at h
    · simp [h'.1] at h
    · simp [h'] at h
  · intro h
    rcases slotActions_cases i s with h' | ⟨_, hk, hh, he⟩ | ⟨_, hk, ht, he, hi, _, hr⟩ | ⟨r, _, hd⟩
    · exact h'.1
    · cases h <;> simp_all [Holds]
    · cases h <;> simp_all [Holds]
    · exact absurd ⟨r, hd⟩ (waits_not_due h)

/-- The slots give work back exactly when some slot's failed work is due back. -/
private theorem returns_iff (i : Issue) :
    (i.slots.flatMap (slotActions i)).any (·.kind == .giveBack) = true ↔
      ∃ s ∈ i.slots, ∃ r, ReturnDue i s r := by
  simp only [List.any_eq_true, List.mem_flatMap, beq_iff_eq]
  constructor
  · rintro ⟨a, ⟨s, hs, ha⟩, hk⟩
    rcases slotActions_cases i s with h | h | h | ⟨r, _, hd⟩
    · simp [h.1] at ha
    · simp only [h.1, List.mem_singleton] at ha; simp [ha, release] at hk
    · simp only [h.1, List.mem_singleton] at ha; simp [ha, launch] at hk
    · exact ⟨s, hs, r, hd⟩
  · rintro ⟨s, hs, r, hd⟩
    rcases slotActions_cases i s with h | h | h | ⟨r', h, _⟩
    · exact absurd ⟨r, hd⟩ (waits_not_due h.2)
    · exact absurd h.2.2.2 hd.goesOn
    · exact absurd ⟨r, hd⟩ h.2.2.2.2.2.1
    · exact ⟨giveBack s r', ⟨s, hs, by simp [h]⟩, rfl⟩

/-! ## The issue -/

private theorem selectsDefault_iff (i : Issue) :
    (i.runnable && i.admitted && !i.selected && !i.defaultBlocked) = true ↔ SelectsDefault i := by
  simp only [SelectsDefault]; grind

private def closeDue (i : Issue) : Bool :=
  i.runnable && i.selected && !(i.slots.flatMap (slotActions i)).any (·.kind == .giveBack) &&
    (i.allTasksCancelled || selectedWorkFinished i.selectedWork)

private theorem closeDue_iff (i : Issue) : closeDue i = true ↔
    i.runnable = true ∧ i.selected = true ∧
      (i.allTasksCancelled = true ∨
        (∀ t ∈ i.selectedWork, t.cancelled = true ∨ t.finished = true) ∧
          ∃ t ∈ i.selectedWork, t.cancelled = false ∧ t.finished = true) ∧
      ¬ ∃ s ∈ i.slots, ∃ r, ReturnDue i s r := by
  rw [← returns_iff]
  simp only [closeDue, selectedWorkFinished, Bool.and_eq_true, Bool.or_eq_true, List.all_eq_true,
    List.any_eq_true (l := i.selectedWork), Bool.not_eq_true', and_assoc]
  grind

private theorem Decide_eq {i : Issue} (hd : ¬ SelectsDefault i) :
    Decide i = i.slots.flatMap (slotActions i) ++ if closeDue i then [requestClose] else [] := by
  unfold Decide
  exact ite_eq_right_iff.mpr fun h => absurd ((selectsDefault_iff i).mp h) hd

theorem defaultSelectedAlone : DefaultSelectedAlone Decide := fun i hd =>
  ite_eq_left ((selectsDefault_iff i).mpr hd)

private theorem mem_Decide {i : Issue} {a : Action} (h : a ∈ Decide i) :
    (SelectsDefault i ∧ a = selectDefault) ∨
    (¬ SelectsDefault i ∧ ((∃ s ∈ i.slots, a ∈ slotActions i s) ∨ a = requestClose ∧ closeDue i = true)) := by
  by_cases hd : SelectsDefault i
  · rw [defaultSelectedAlone i hd, List.mem_singleton] at h
    exact .inl ⟨hd, h⟩
  · right
    refine ⟨hd, ?_⟩
    rw [Decide_eq hd] at h
    rcases List.mem_append.mp h with h | h
    · left; simpa using h
    · right; split at h <;> simp_all

private theorem mem_of_slotActions {i : Issue} {s : Slot} {a : Action} (hd : ¬ SelectsDefault i)
    (hs : s ∈ i.slots) (h : a ∈ slotActions i s) : a ∈ Decide i := by
  rw [Decide_eq hd]
  exact List.mem_append_left _ (List.mem_flatMap.mpr ⟨s, hs, h⟩)

private theorem eq_of_key : ∀ {l : List Slot} {s t : Slot}, (l.map (·.key)).Nodup → s ∈ l → t ∈ l →
    s.key = t.key → s = t := by
  intro l
  induction l with
  | nil => simp
  | cons x xs ih => grind

/-- With distinct keys, an action that names a slot comes from that slot's own turn of the loop. -/
private theorem own_turn {i : Issue} {s : Slot} {a : Action} (hu : Distinct i) (hs : s ∈ i.slots)
    (ha : a ∈ Decide i) (hn : a = launch s ∨ a = release s ∨ ∃ r, a = giveBack s r) :
    a ∈ slotActions i s := by
  rcases mem_Decide ha with ⟨_, h⟩ | ⟨_, ⟨t, ht, h⟩ | ⟨h, _⟩⟩
  · rcases hn with h' | h' | ⟨r, h'⟩ <;> simp [h', launch, release, giveBack, selectDefault] at h
  · have hk : s.key = t.key := by
      have := (mem_slotActions h).2.1
      rcases hn with h' | h' | ⟨r, h'⟩ <;> simpa [h', launch, release, giveBack] using this
    rwa [eq_of_key hu hs ht hk]
  · rcases hn with h' | h' | ⟨r, h'⟩ <;> simp [h', launch, release, giveBack, requestClose] at h

private theorem launched {i : Issue} {s : Slot} (hu : Distinct i) (hs : s ∈ i.slots)
    (ha : launch s ∈ Decide i) :
    (s.teamRun = "" ∨ Holds i s) ∧ ¬ Ended i s ∧
      (i.runnable = true ∧ i.admitted = true ∨ GoesOn i s ∧ Holds i s) ∧
      (¬ ∃ r, ReturnDue i s r) ∧ (s.ready = true ∨ Holds i s ∧ s.launchReady = true) := by
  have h := own_turn hu hs ha (.inl rfl)
  rcases slotActions_cases i s with h' | h' | h' | ⟨r, h', _⟩
  · simp [h'.1] at h
  · simp [h'.1, launch, release] at h
  · exact h'.2.2
  · simp [h', launch, giveBack] at h

private theorem released {i : Issue} {s : Slot} (hu : Distinct i) (hs : s ∈ i.slots)
    (ha : release s ∈ Decide i) : Holds i s ∧ Ended i s := by
  have h := own_turn hu hs ha (.inr (.inl rfl))
  rcases slotActions_cases i s with h' | h' | h' | ⟨r, h', _⟩
  · simp [h'.1] at h
  · exact h'.2.2
  · simp [h'.1, launch, release] at h
  · simp [h', release, giveBack] at h

/-! ## The promises -/

theorem actionsNameSlots : ActionsNameSlots Decide := by
  intro i a ha
  rcases mem_Decide ha with h | ⟨_, ⟨s, hs, h⟩ | h⟩
  · exact .inl h.2
  · exact .inr (.inr ⟨s, hs, (mem_slotActions h).1⟩)
  · exact .inr (.inl h.1)

theorem launchOnlyWhenDue : LaunchOnlyWhenDue Decide := by
  intro i hu s hs ha
  have h := launched hu hs ha
  exact ⟨h.2.1, h.2.2.2⟩

theorem returnOnlyWhenDue : ReturnOnlyWhenDue Decide := by
  intro i hu s hs r ha
  have h := own_turn hu hs ha (.inr (.inr ⟨r, rfl⟩))
  rcases slotActions_cases i s with h' | h' | h' | ⟨r', h', hd⟩
  · simp [h'.1] at h
  · simp [h'.1, release, giveBack] at h
  · simp [h'.1, launch, giveBack] at h
  · simp only [h', List.mem_singleton, giveBack, Action.mk.injEq, Option.some.injEq, true_and] at h
    exact h ▸ hd

theorem neverAnotherTeams : NeverAnotherTeams Decide := fun _ hu _ hs =>
  ⟨fun ha => (launched hu hs ha).1, fun ha => (released hu hs ha).1⟩

theorem launchNeedsTheIssue : LaunchNeedsTheIssue Decide := by
  intro i
  constructor
  · intro ha
    rcases mem_Decide ha with h | ⟨_, ⟨s, _, h⟩ | h⟩
    · exact h.1
    · rcases (mem_slotActions h).1 with h | h | ⟨r, h⟩ <;>
        simp [selectDefault, launch, release, giveBack] at h
    · simp [selectDefault, requestClose] at h
  · intro hu s hs ha
    have h := launched hu hs ha
    simp only [Ended] at h
    exact ⟨by grind, h.2.2.1⟩

theorem releaseOnlyWhenEnded : ReleaseOnlyWhenEnded Decide := fun _ hu _ hs ha =>
  (released hu hs ha).2

theorem closeOnlyWhenSettled : CloseOnlyWhenSettled Decide := by
  intro i ha
  have hc : closeDue i = true := by
    rcases mem_Decide ha with ⟨_, h⟩ | ⟨_, ⟨s, _, h⟩ | h⟩
    · simp [requestClose, selectDefault] at h
    · rcases (mem_slotActions h).1 with h | h | ⟨r, h⟩ <;>
        simp [requestClose, launch, release, giveBack] at h
    · exact h.2
  obtain ⟨hr, hs, hw, hn⟩ := (closeDue_iff i).mp hc
  refine ⟨hr, hs, hw, fun s r hb => ?_⟩
  rcases mem_Decide hb with ⟨_, h⟩ | ⟨_, ⟨t, ht, h⟩ | ⟨h, _⟩⟩
  · simp [giveBack, selectDefault] at h
  · rcases slotActions_cases i t with h' | h' | h' | ⟨r', _, hd⟩
    · simp [h'.1] at h
    · simp [h'.1, release, giveBack] at h
    · simp [h'.1, launch, giveBack] at h
    · exact hn ⟨t, ht, r', hd⟩
  · simp [giveBack, requestClose] at h

private theorem nodup_slots (i : Issue) : ∀ l : List Slot, (l.map (·.key)).Nodup →
    ((l.flatMap (slotActions i)).map (·.task)).Nodup := by
  intro l
  induction l with
  | nil => simp
  | cons x xs ih =>
    intro h
    simp only [List.map_cons, List.nodup_cons] at h
    simp only [List.flatMap_cons, List.map_append, List.nodup_append]
    refine ⟨?_, ih h.2, ?_⟩
    · rcases slotActions_cases i x with h' | h' | h' | ⟨r, h', _⟩
      · simp [h'.1]
      · simp [h'.1]
      · simp [h'.1]
      · simp [h']
    · intro a ha b hb hab
      obtain ⟨c, hc, rfl⟩ := List.mem_map.mp ha
      obtain ⟨d, hd, rfl⟩ := List.mem_map.mp hb
      obtain ⟨y, hy, hd⟩ := List.mem_flatMap.mp hd
      apply h.1
      rw [← (mem_slotActions hc).2.1, hab, (mem_slotActions hd).2.1]
      exact List.mem_map_of_mem hy

theorem oneActionEach : OneActionEach Decide := by
  intro i hu
  by_cases hd : SelectsDefault i
  · simp [defaultSelectedAlone i hd]
  rw [Decide_eq hd]
  simp only [List.map_append, List.nodup_append]
  refine ⟨nodup_slots i _ hu, by split <;> simp, ?_⟩
  intro a ha b hb hab
  obtain ⟨c, hc, rfl⟩ := List.mem_map.mp ha
  obtain ⟨y, _, hc⟩ := List.mem_flatMap.mp hc
  have := (mem_slotActions hc).2
  split at hb <;> simp_all [requestClose]

theorem slotActsOrWaits : SlotActsOrWaits Decide := by
  intro i hd s hs
  rcases slotActions_cases i s with h | h | h | ⟨r, h, _⟩
  · exact .inr (.inr (.inr h.2))
  · exact .inr (.inl (mem_of_slotActions hd hs (by simp [h.1])))
  · exact .inl (mem_of_slotActions hd hs (by simp [h.1]))
  · exact .inr (.inr (.inl ⟨r, mem_of_slotActions hd hs (by simp [h])⟩))

private theorem closeWaits_iff (i : Issue) : ¬ closeDue i = true ↔ CloseWaits i := by
  rw [closeDue_iff]
  constructor
  · intro h
    by_cases hr : i.runnable = false
    · exact .notRunnable hr
    by_cases hs : i.selected = false
    · exact .notSelected hs
    by_cases hb : ∃ s ∈ i.slots, ∃ r, ReturnDue i s r
    · exact .workReturns hb
    have hc : i.allTasksCancelled = false := by grind
    by_cases hu : ∃ t ∈ i.selectedWork, t.cancelled = false ∧ t.finished = false
    · exact .taskUnfinished hc hu
    · exact .noTaskFinished hc (by grind)
  · intro h
    cases h with
    | workReturns h => exact fun h' => h'.2.2.2 h
    | _ => grind

theorem closeAskedOrWaits : CloseAskedOrWaits Decide := by
  intro i hd
  by_cases h : closeDue i = true
  · left
    rw [Decide_eq hd, ite_eq_left h]
    exact List.mem_append_right _ (.head _)
  · exact .inr ((closeWaits_iff i).mp h)

theorem silenceHasReasons : SilenceHasReasons Decide := by
  intro i
  rw [← closeWaits_iff]
  by_cases hd : SelectsDefault i
  · simp [defaultSelectedAlone i hd, hd]
  rw [Decide_eq hd, List.append_eq_nil_iff, List.flatMap_eq_nil_iff]
  simp only [slotActions_eq_nil_iff, hd, not_false_eq_true, true_and]
  refine and_congr_right fun _ => ?_
  split <;> simp_all

end TaskGraph
