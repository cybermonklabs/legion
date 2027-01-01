import Cores.TaskGraph.Props

/-! # `TaskGraph.Proofs`: the copy keeps each promise of `Props` -/

namespace TaskGraph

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
      (s.ready = true ∨ Holds i s ∧ s.launchReady = true)) := by
  unfold slotActions
  dsimp only
  split
  · left
    refine ⟨rfl, ?_⟩
    by_cases h : s.key = ""
    · exact .noKey h
    · exact .anotherTeams (by grind) (by grind)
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
    split
    · right; right
      exact ⟨rfl, by grind, by simp only [Holds]; grind, he, by simp only [GoesOn, Holds]; grind,
        by simp only [Holds]; grind⟩
    · left; exact ⟨rfl, .notReady he (by grind) (by simp only [Holds]; grind)⟩

private theorem mem_slotActions {i : Issue} {s : Slot} {a : Action} (h : a ∈ slotActions i s) :
    (a = launch s ∨ a = release s) ∧ a.task = s.key ∧ s.key ≠ "" := by
  rcases slotActions_cases i s with h' | h' | h' <;> rw [h'.1] at h <;> simp_all [launch, release]

/-- A slot that waits gets no action, so each reason of `SlotWaits` does hold the slot. -/
private theorem slotActions_eq_nil_iff (i : Issue) (s : Slot) : slotActions i s = [] ↔ SlotWaits i s := by
  constructor
  · intro h
    rcases slotActions_cases i s with h' | h' | h'
    · exact h'.2
    · simp [h'.1] at h
    · simp [h'.1] at h
  · intro h
    rcases slotActions_cases i s with h' | ⟨_, hk, hh, he⟩ | ⟨_, hk, ht, he, hi, hr⟩
    · exact h'.1
    · cases h <;> simp_all [Holds]
    · cases h <;> simp_all [Holds]

/-! ## The issue -/

private theorem selectsDefault_iff (i : Issue) :
    (i.runnable && i.admitted && !i.selected && !i.defaultBlocked) = true ↔ SelectsDefault i := by
  simp only [SelectsDefault]; grind

private theorem closeDue_iff (i : Issue) :
    (i.runnable && i.selected && (i.allTasksCancelled || selectedWorkFinished i.selectedWork)) = true ↔
      i.runnable = true ∧ i.selected = true ∧
        (i.allTasksCancelled = true ∨
          (∀ t ∈ i.selectedWork, t.cancelled = true ∨ t.finished = true) ∧
            ∃ t ∈ i.selectedWork, t.cancelled = false ∧ t.finished = true) := by
  simp only [selectedWorkFinished, Bool.and_eq_true, Bool.or_eq_true, List.all_eq_true,
    List.any_eq_true, Bool.not_eq_true', and_assoc]
  grind

private theorem mem_Decide {i : Issue} {a : Action} (h : a ∈ Decide i) :
    (SelectsDefault i ∧ a = selectDefault) ∨
    (¬ SelectsDefault i ∧ ((∃ s ∈ i.slots, a ∈ slotActions i s) ∨ a = requestClose)) := by
  unfold Decide at h
  split at h
  next hd => left; exact ⟨(selectsDefault_iff i).mp hd, by simpa [selectDefault] using h⟩
  next hd =>
    right
    refine ⟨mt (selectsDefault_iff i).mpr hd, ?_⟩
    rcases List.mem_append.mp h with h | h
    · left; simpa using h
    · right; split at h <;> simp_all [requestClose]

private theorem mem_of_slotActions {i : Issue} {s : Slot} {a : Action} (hd : ¬ SelectsDefault i)
    (hs : s ∈ i.slots) (h : a ∈ slotActions i s) : a ∈ Decide i := by
  unfold Decide
  rw [ite_eq_right_iff.mpr (fun h' => absurd ((selectsDefault_iff i).mp h') hd)]
  exact List.mem_append_left _ (List.mem_flatMap.mpr ⟨s, hs, h⟩)

private theorem eq_of_key : ∀ {l : List Slot} {s t : Slot}, (l.map (·.key)).Nodup → s ∈ l → t ∈ l →
    s.key = t.key → s = t := by
  intro l
  induction l with
  | nil => simp
  | cons x xs ih => grind

/-- With distinct keys, an action that names a slot comes from that slot's own turn of the loop. -/
private theorem own_turn {i : Issue} {s : Slot} {a : Action} (hu : Distinct i) (hs : s ∈ i.slots)
    (ha : a ∈ Decide i) (hn : a = launch s ∨ a = release s) : a ∈ slotActions i s := by
  rcases mem_Decide ha with ⟨_, h⟩ | ⟨_, ⟨t, ht, h⟩ | h⟩
  · rcases hn with h' | h' <;> simp [h', launch, release, selectDefault] at h
  · have hk : s.key = t.key := by
      have := (mem_slotActions h).2.1
      rcases hn with h' | h' <;> simpa [h', launch, release] using this
    rwa [eq_of_key hu hs ht hk]
  · rcases hn with h' | h' <;> simp [h', launch, release, requestClose] at h

private theorem launched {i : Issue} {s : Slot} (hu : Distinct i) (hs : s ∈ i.slots)
    (ha : launch s ∈ Decide i) :
    (s.teamRun = "" ∨ Holds i s) ∧ ¬ Ended i s ∧
      (i.runnable = true ∧ i.admitted = true ∨ GoesOn i s ∧ Holds i s) ∧
      (s.ready = true ∨ Holds i s ∧ s.launchReady = true) := by
  have h := own_turn hu hs ha (.inl rfl)
  rcases slotActions_cases i s with h' | h' | h'
  · simp [h'.1] at h
  · simp [h'.1, launch, release] at h
  · exact h'.2.2

private theorem released {i : Issue} {s : Slot} (hu : Distinct i) (hs : s ∈ i.slots)
    (ha : release s ∈ Decide i) : Holds i s ∧ Ended i s := by
  have h := own_turn hu hs ha (.inr rfl)
  rcases slotActions_cases i s with h' | h' | h'
  · simp [h'.1] at h
  · exact h'.2.2
  · simp [h'.1, launch, release] at h

/-! ## The promises -/

theorem actionsNameSlots : ActionsNameSlots Decide := by
  intro i a ha
  rcases mem_Decide ha with h | ⟨_, ⟨s, hs, h⟩ | h⟩
  · exact .inl h.2
  · exact .inr (.inr ⟨s, hs, (mem_slotActions h).1⟩)
  · exact .inr (.inl h)

theorem launchOnlyWhenDue : LaunchOnlyWhenDue Decide := by
  intro i hu s hs ha
  have h := launched hu hs ha
  exact ⟨h.2.1, h.2.2.2⟩

theorem neverAnotherTeams : NeverAnotherTeams Decide := fun _ hu _ hs =>
  ⟨fun ha => (launched hu hs ha).1, fun ha => (released hu hs ha).1⟩

theorem launchNeedsTheIssue : LaunchNeedsTheIssue Decide := by
  intro i
  constructor
  · intro ha
    rcases mem_Decide ha with h | ⟨_, ⟨s, _, h⟩ | h⟩
    · exact h.1
    · rcases (mem_slotActions h).1 with h | h <;> simp [selectDefault, launch, release] at h
    · simp [selectDefault, requestClose] at h
  · intro hu s hs ha
    have h := launched hu hs ha
    simp only [Ended] at h
    exact ⟨by grind, h.2.2.1⟩

theorem releaseOnlyWhenEnded : ReleaseOnlyWhenEnded Decide := fun _ hu _ hs ha =>
  (released hu hs ha).2

theorem closeOnlyWhenSettled : CloseOnlyWhenSettled Decide := by
  intro i ha
  apply (closeDue_iff i).mp
  unfold Decide at ha
  split at ha
  · simp [requestClose] at ha
  rcases List.mem_append.mp ha with h | h
  · obtain ⟨s, _, h⟩ := List.mem_flatMap.mp h
    rcases (mem_slotActions h).1 with h | h <;> simp [requestClose, launch, release] at h
  · split at h
    · assumption
    · simp at h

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
    · rcases slotActions_cases i x with h' | h' | h' <;> simp [h'.1]
    · intro a ha b hb hab
      obtain ⟨c, hc, rfl⟩ := List.mem_map.mp ha
      obtain ⟨d, hd, rfl⟩ := List.mem_map.mp hb
      obtain ⟨y, hy, hd⟩ := List.mem_flatMap.mp hd
      apply h.1
      rw [← (mem_slotActions hc).2.1, hab, (mem_slotActions hd).2.1]
      exact List.mem_map_of_mem hy

theorem oneActionEach : OneActionEach Decide := by
  intro i hu
  unfold Decide
  split
  · simp
  simp only [List.map_append, List.nodup_append]
  refine ⟨nodup_slots i _ hu, by split <;> simp, ?_⟩
  intro a ha b hb hab
  obtain ⟨c, hc, rfl⟩ := List.mem_map.mp ha
  obtain ⟨y, _, hc⟩ := List.mem_flatMap.mp hc
  have := (mem_slotActions hc).2
  split at hb <;> simp_all

theorem slotActsOrWaits : SlotActsOrWaits Decide := by
  intro i hd s hs
  rcases slotActions_cases i s with h | h | h
  · exact .inr (.inr h.2)
  · exact .inr (.inl (mem_of_slotActions hd hs (by simp [h.1])))
  · exact .inl (mem_of_slotActions hd hs (by simp [h.1]))

private theorem closeWaits_iff (i : Issue) :
    ¬ (i.runnable && i.selected && (i.allTasksCancelled || selectedWorkFinished i.selectedWork)) = true ↔
      CloseWaits i := by
  rw [closeDue_iff]
  constructor
  · intro h
    by_cases hr : i.runnable = false
    · exact .notRunnable hr
    by_cases hs : i.selected = false
    · exact .notSelected hs
    have hc : i.allTasksCancelled = false := by grind
    by_cases hu : ∃ t ∈ i.selectedWork, t.cancelled = false ∧ t.finished = false
    · exact .taskUnfinished hc hu
    · exact .noTaskFinished hc (by grind)
  · intro h; cases h <;> grind

theorem closeAskedOrWaits : CloseAskedOrWaits Decide := by
  intro i hd
  by_cases h : (i.runnable && i.selected && (i.allTasksCancelled || selectedWorkFinished i.selectedWork)) = true
  · left
    unfold Decide
    rw [ite_eq_right_iff.mpr (fun h' => absurd ((selectsDefault_iff i).mp h') hd), ite_eq_left h]
    exact List.mem_append_right _ (.head _)
  · exact .inr ((closeWaits_iff i).mp h)

theorem defaultSelectedAlone : DefaultSelectedAlone Decide := fun i hd =>
  ite_eq_left ((selectsDefault_iff i).mpr hd)

theorem silenceHasReasons : SilenceHasReasons Decide := by
  intro i
  rw [← closeWaits_iff, ← selectsDefault_iff]
  unfold Decide
  split
  · simp_all
  · simp_all [List.flatMap_eq_nil_iff, slotActions_eq_nil_iff]

end TaskGraph
