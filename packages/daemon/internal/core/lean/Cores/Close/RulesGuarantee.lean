import Cores.Close.Rules

/-!
# `Close.RulesGuarantee`: guarantee 7b over the close's judge

Guarantee 7b's three statements over `Rules.closeWaitOf`, the judge Go's `record.CloseWaitOf` is:

1. `ruled_sound`: a done wait means the newest read answered with a decoded answer, not
   `null` (CL-5); began after an entry stamped in the issue's generation, and is of that generation
   (CL-18/20); every check it lists counts and passes; every approved check block stands, and has
   a check in the answer that counts and passes, with no hypothesis on Dispatch (CL-1); every
   production check of the generation but a replaced assessment closed as recorded (CL-24); every
   open check row has a counted pass or an approved version that does not hold its check, and every
   other open row is a production row while production checking is on (CL-27); no task's passed
   head is on no merged head; and nothing else holds.
2. `ruled_every_agreed_check_passed`: every agreed check passed, with no hypothesis.
3. `ruled_reads_facts_only`: the judge reads the facts alone, so two issues of the same facts are
   judged alike whatever their status or closer: a person's close is no input, and makes no pass.

`ruled_tells_once`: while a block id stays missing over a run of judgments, the owner is told of it
exactly once.

CL-18/20's loader contract (`Loaded`): under it a read counts by its own terms
(`loaded_reads_count`), and a read that counts says the row met it (`fresh_needs_loaded`). The
deploy's migration (`Migrated`) meets it (`migrated_loaded`): it enters a row of an old shape at the
deploy's time in its generation (`migrated_stamps`), keeps a row that met it (`migrated_keeps`) and
every read that counted (`migrated_keeps_reads`), and writes once, whatever the second run's time
(`migrated_once`). None of statements 1 to 3 rests on the contract: it is what makes a read count.
-/

namespace Close.Rules

open Close

/-- A check of the answer counts for the newest merge and passes, read at a block of its own id
that Dispatch answers yes for. -/
def Passes (f : Facts) (a : CheckReadAnswer) (c : CheckBlock) : Prop :=
  ∃ x, f.checking.readAtNewestMerge c a = (some x, true) ∧ x.blockID = c.blockID ∧ x.passStands.answer = PassStandsYes

/-- An approved version documents that the check no longer belongs to the agreed set. -/
def ApprovedWithout (a : CheckReadAnswer) (id : String) : Prop :=
  ∃ ap, a.approval = some ap ∧ 0 < ap.version ∧
    ∀ b ∈ ap.approved, b.type = CheckBlockType → b.id ≠ id

/-- Statement 1's conclusion over the ruled facts. -/
def DoneMeans (f : Facts) : Prop :=
  (∃ r a, f.read = some r ∧ r.failure = "" ∧ r.answer = .decoded a ∧ r.readAt.after f.entered = true ∧
    f.entered.isZero = false ∧ f.enteredGeneration = f.generation ∧ r.generation = f.generation ∧
    (∀ c ∈ a.results, Passes f a c) ∧
    (∀ ap ∈ a.approval, ap.version ≠ 0 → ∀ b ∈ ap.approved, b.type = CheckBlockType →
      (∃ n, currentCheck ap.current b.id = some n ∧ sameCheckBlock b n = true) ∧
      ∃ c ∈ a.results, c.blockID = b.id ∧ Passes f a c) ∧
    (∀ d ∈ f.defects, d.isOpen = true → d.kind = DefectKindCheck →
      (∃ c ∈ a.results, c.blockID = d.check ∧ Passes f a c) ∨ ApprovedWithout a d.check)) ∧
  (f.productionOn = true →
    (∃ c ∈ f.production, f.replaced c = false ∧ c.generation ≠ 0 ∧ c.generation = f.generation ∧
      (Facts.copyCheck c).countsFor f.generation f.productionMerge = true) ∧
    ∀ c ∈ f.production, c.generation ≠ 0 → c.generation = f.generation → f.replaced c = false →
      c.closedAt.isSome = true ∧ c.outcome = CheckRecorded) ∧
  (∀ d ∈ f.defects, d.isOpen = true → d.kind = DefectKindCheck ∨ (d.kind = DefectKindProduction ∧ f.productionOn = true)) ∧
  f.beneath = [] ∧ f.openChildren = [] ∧ f.pullRequests = [] ∧ f.openChange = false ∧ f.unmerged = []

/-- Statement 1 of a ruled judge. -/
def Sound (judge : Facts → Wait) : Prop := ∀ f, (judge f).done = true → DoneMeans f

/-! ## The parts of the proof -/

theorem fresh_some {f : Facts} {a : CheckReadAnswer} (h : f.fresh = some a) :
    ∃ r, f.read = some r ∧ r.failure = "" ∧ r.answer = .decoded a ∧ r.readAt.after f.entered = true ∧
      f.entered.isZero = false ∧ f.enteredGeneration = f.generation ∧ r.generation = f.generation := by
  unfold Facts.fresh at h
  cases hr : f.read with
  | none => simp [hr] at h
  | some r =>
    simp only [hr] at h
    by_cases hb : (r.failure != "" || !r.readAt.after f.entered || f.entered.isZero ||
        f.enteredGeneration != f.generation || r.generation != f.generation) = true
    · simp [hb] at h
    · simp only [hb, Bool.false_eq_true, ite_false] at h
      simp only [Bool.or_eq_true, bne_iff_ne, ne_eq, Bool.not_eq_true', not_or, Decidable.not_not,
        Bool.not_eq_false] at hb
      cases ha : r.answer with
      | absent => simp [ha] at h
      | null => simp [ha] at h
      | decoded a' =>
        simp only [ha, Option.some.injEq] at h
        subst h
        exact ⟨r, rfl, hb.1.1.1.1, ha, hb.1.1.1.2, by simpa using hb.1.1.2, hb.1.2, hb.2⟩

theorem passes_of {f : Facts} {a : CheckReadAnswer} (hw : f.checking.waitingChecks a = [])
    (hu : f.checking.unreadCheck a = false) : ∀ c ∈ a.results, Passes f a c := by
  intro c hc
  obtain ⟨x, hx, hy⟩ := checks_pass hw hu c hc
  exact ⟨x, hx, readAtNewestMerge_block hx, hy⟩

theorem unlisted_nil {a : CheckReadAnswer} (h : unlisted a = []) :
    ∀ ap ∈ a.approval, ap.version ≠ 0 → ∀ b ∈ ap.approved, b.type = CheckBlockType →
      (currentCheck ap.current b.id).isSome = true → ∃ c ∈ a.results, c.blockID = b.id := by
  intro ap hap hv b hb ht hc
  simp only [Option.mem_def] at hap
  have hv' : (ap.version == 0) = false := by simpa using hv
  simp only [unlisted, hap, hv', Bool.false_eq_true, ite_false, List.filterMap_eq_nil_iff] at h
  have := h b hb
  by_cases hany : a.results.any (·.blockID == b.id) = true
  · obtain ⟨c, hc', hid⟩ := List.any_eq_true.mp hany
    exact ⟨c, hc', by simpa using hid⟩
  · simp [ht, hc, hany] at this

theorem passesAll_some {f : Facts} {a : CheckReadAnswer} {id : String} (h : f.passesAll a id = true) :
    ∃ c ∈ a.results, c.blockID = id := by
  simp only [Facts.passesAll, Bool.and_eq_true, Bool.not_eq_true', List.isEmpty_eq_false_iff] at h
  obtain ⟨c, hc⟩ := List.exists_mem_of_ne_nil _ h.1
  simp only [List.mem_filter, beq_iff_eq] at hc
  exact ⟨c, hc.1, hc.2⟩

private theorem approvedWithout_evidence {a : CheckReadAnswer} {id : String}
    (h : Facts.approvedWithout a id = true) : ApprovedWithout a id := by
  cases hap : a.approval with
  | none => simp [Facts.approvedWithout, hap] at h
  | some ap =>
    simp only [Facts.approvedWithout, hap, Bool.and_eq_true] at h
    refine ⟨ap, by simp [hap], of_decide_eq_true h.1, ?_⟩
    intro b hb ht hi
    have ha : (ap.approved.any fun b => b.type == CheckBlockType && b.id == id) = true :=
      List.any_eq_true.mpr ⟨b, hb, by simp [ht, hi]⟩
    simp [ha] at h

theorem ruled_production {f : Facts} (h : f.productionTerm = "") (hon : f.productionOn = true) :
    (∃ c ∈ f.production, f.replaced c = false ∧ c.generation ≠ 0 ∧ c.generation = f.generation ∧
      (Facts.copyCheck c).countsFor f.generation f.productionMerge = true) ∧
    ∀ c ∈ f.production, c.generation ≠ 0 → c.generation = f.generation → f.replaced c = false →
      c.closedAt.isSome = true ∧ c.outcome = CheckRecorded := by
  obtain ⟨⟨c', hc', hz, hg, hcount⟩, hall⟩ := production_holds (f := f.productionFacts) h hon
  simp only [Facts.productionFacts, Facts.assessed, List.mem_map, List.mem_filter, Bool.not_eq_true'] at hc' hall
  obtain ⟨c, ⟨hp, hr⟩, rfl⟩ := hc'
  refine ⟨⟨c, hp, hr, hz, hg, hcount⟩, ?_⟩
  intro c hp hz hg hr
  exact hall (Facts.copyCheck c) ⟨c, ⟨hp, hr⟩, rfl⟩ hz hg

/-! ## Statement 1 -/

theorem ruled_sound : Sound closeWaitOf := by
  intro f hdone
  simp only [closeWaitOf, closeWaitBy] at hdone
  cases hfa : f.fresh with
  | none => simp [hfa, Wait.done] at hdone
  | some a =>
    simp only [hfa, Wait.done, Bool.and_eq_true, Bool.not_eq_true', List.isEmpty_iff, beq_iff_eq,
      and_assoc] at hdone
    obtain ⟨hben, hch, hpr, hck, hul, hun, hur, hprod, hdef, hreq, hoc, hum⟩ := hdone
    obtain ⟨r, hr, hf, ha, haf, hz, heg, hrg⟩ := fresh_some hfa
    have hpass := passes_of hck hur
    have answered : ∀ d ∈ f.defects, d.isOpen = true → d.kind ≠ DefectKindRequest → f.answered (some a) d = true := by
      intro d hd ho hk
      rw [Facts.defectIds, List.filterMap_eq_nil_iff] at hdef
      have := hdef d hd
      by_cases hans : f.answered (some a) d = true
      · exact hans
      · simp [ho, hk, hans] at this
    have norequest : ∀ d ∈ f.defects, d.isOpen = true → d.kind ≠ DefectKindRequest := by
      intro d hd ho hk
      rw [Facts.requestIds, List.filterMap_eq_nil_iff] at hreq
      have := hreq d hd
      simp [ho, hk] at this
    refine ⟨⟨r, a, hr, hf, ha, haf, hz, heg, hrg, hpass, ?_, ?_⟩, fun hon => ruled_production hprod hon, ?_,
      hben, hch, hpr, hoc, hum⟩
    · intro ap hap hv b hb ht
      obtain ⟨n, hn, hs⟩ := approved_kept hun ap hap hv b hb ht
      obtain ⟨c, hc, hid⟩ := unlisted_nil hul ap hap hv b hb ht (by simp [hn])
      exact ⟨⟨n, hn, hs⟩, c, hc, hid, hpass c hc⟩
    · intro d hd ho hk
      have := answered d hd ho (norequest d hd ho)
      simp only [Facts.answered, hk, beq_self_eq_true, ite_true, Bool.or_eq_true] at this
      rcases this with hp | hr
      · obtain ⟨c, hc, hid⟩ := passesAll_some hp
        exact Or.inl ⟨c, hc, hid, hpass c hc⟩
      · exact Or.inr (approvedWithout_evidence hr)
    · intro d hd ho
      have := answered d hd ho (norequest d hd ho)
      by_cases hk : d.kind = DefectKindCheck
      · exact Or.inl hk
      · by_cases hp : d.kind = DefectKindProduction
        · have hon : f.productionOn = true := by
            simp only [Facts.answered, hp, DefectKindProduction, DefectKindCheck] at this
            simp_all
          exact Or.inr ⟨hp, hon⟩
        · simp [Facts.answered, hk, hp] at this

/-! ## Statement 2 -/

theorem ruled_every_agreed_check_passed (f : Facts) (done : (closeWaitOf f).done = true) :
    ∃ r a, f.read = some r ∧ r.answer = .decoded a ∧
      ∀ ap ∈ a.approval, ap.version ≠ 0 → ∀ b ∈ ap.approved, b.type = CheckBlockType →
        ∃ c ∈ a.results, c.blockID = b.id ∧ Passes f a c := by
  obtain ⟨⟨r, a, hr, -, ha, -, -, -, -, -, hagreed, -⟩, -⟩ := ruled_sound f done
  exact ⟨r, a, hr, ha, fun ap hap hv b hb ht => (hagreed ap hap hv b hb ht).2⟩

/-! ## Statement 3 -/

/-- The issue at its close beside the ruled facts. -/
structure IssueAt where
  facts : Facts
  status : String
  phase : String
  closedBy : String

/-- Statement 3 of a judge over the issue: two issues of the same facts are judged alike, whatever
their status, phase or closer. -/
def ReadsFactsOnly (judge : IssueAt → Wait) : Prop :=
  ∀ i j : IssueAt, i.facts = j.facts → judge i = judge j

theorem ruled_reads_facts_only : ReadsFactsOnly fun i => closeWaitOf i.facts := by
  intro i j h
  simp [h]

/-! ## CL-1's tell -/

/-- A judge tells each missing block id exactly once while it stays missing over a run. -/
def TellsOnce (judge : Facts → Wait) : Prop :=
  ∀ id fs, fs ≠ [] → (∀ f ∈ fs, ∃ a, f.fresh = some a ∧ id ∈ unlisted a) →
    (tellsOf judge [] fs).countP (fun t => t.contains id) = 1

theorem fresh_told (f : Facts) (t : List String) : ({ f with told := t } : Facts).fresh = f.fresh := rfl

theorem told_keeps (id : String) :
    ∀ (told : List String) (fs : List Facts), told.contains id = true →
      (∀ f ∈ fs, ∃ a, f.fresh = some a ∧ id ∈ unlisted a) →
      (tellsOf closeWaitOf told fs).countP (fun t => t.contains id) = 0 := by
  intro told fs
  induction fs generalizing told with
  | nil => intro _ _; rfl
  | cons f fs ih =>
    intro ht hall
    obtain ⟨a, hfa, hin⟩ := hall f (List.mem_cons_self ..)
    have hfa' : ({ f with told := told } : Facts).fresh = some a := by rw [fresh_told]; exact hfa
    simp only [tellsOf, closeWaitOf, closeWaitBy, hfa']
    rw [List.countP_cons]
    have ht' : id ∈ told := by simpa using ht
    have hnot : ((unlisted a).filter (fun id => !told.contains id)).contains id = false := by
      simp [ht']
    simp only [hnot, Bool.false_eq_true, ite_false, Nat.add_zero]
    exact ih (unlisted a) (by simpa using hin) (fun g hg => hall g (List.mem_cons_of_mem _ hg))

theorem ruled_tells_once : TellsOnce closeWaitOf := by
  intro id fs hne hall
  cases fs with
  | nil => exact absurd rfl hne
  | cons f fs =>
    obtain ⟨a, hfa, hin⟩ := hall f (List.mem_cons_self ..)
    have hfa' : ({ f with told := [] } : Facts).fresh = some a := by rw [fresh_told]; exact hfa
    simp only [tellsOf, closeWaitOf, closeWaitBy, hfa']
    rw [List.countP_cons]
    have hyes : ((unlisted a).filter (fun id => ![].contains id)).contains id = true := by simpa using hin
    simp only [hyes, ite_true]
    have h0 := told_keeps id (unlisted a) fs (by simpa using hin) (fun g hg => hall g (List.mem_cons_of_mem _ hg))
    unfold closeWaitOf at h0
    omega

/-! ## CL-18/20: the loader contract and the deploy's migration -/

/-- A read counts by its own terms: where it answered with a decoded answer, is of the issue's
generation and began after the issue's entry, it is the fresh answer. -/
def ReadsCount (f : Facts) : Prop :=
  ∀ r a, f.read = some r → r.failure = "" → r.answer = .decoded a → r.generation = f.generation →
    r.readAt.after f.entered = true → f.fresh = some a

/-- Under the loader contract, a read counts by its own terms. -/
theorem loaded_reads_count (f : Facts) (h : Loaded f) : ReadsCount f := by
  intro r a hr hf ha hg haf
  obtain ⟨hz, heg⟩ := h
  simp [Facts.fresh, hr, hf, ha, hg, haf, hz, heg]

/-- A read that counts says the loaded row met the contract: no read of a row of an old shape ever
counts, so such an issue would wait for a read for good. -/
theorem fresh_needs_loaded {f : Facts} {a : CheckReadAnswer} (h : f.fresh = some a) : Loaded f := by
  obtain ⟨-, -, -, -, -, hz, heg, -⟩ := fresh_some h
  exact ⟨hz, heg⟩

/-- The migration meets the contract: each row it writes at a deploy time that is not zero is
loaded with an entry of its current generation. -/
theorem migrated_loaded {deployAt : Time} {before after : Facts} (hat : deployAt.isZero = false)
    (h : Migrated deployAt before after) : Loaded after := by
  by_cases hl : Loaded before
  · rw [h.1 hl]; exact hl
  · rw [h.2 hl]; exact ⟨hat, rfl⟩

/-- A row whose entry is missing, has no generation or is of another generation is entered at the
deploy's time, in its generation. -/
theorem migrated_stamps {deployAt : Time} {before after : Facts} (h : Migrated deployAt before after)
    (hs : before.entered.isZero = true ∨ before.enteredGeneration ≠ before.generation) :
    after.entered = deployAt ∧ after.enteredGeneration = before.generation := by
  have hl : ¬ Loaded before := by
    rintro ⟨hz, heg⟩
    rcases hs with hs | hs
    · simp [hz] at hs
    · exact hs heg
  rw [h.2 hl]
  exact ⟨rfl, rfl⟩

/-- A row that meets the contract stays as it was. -/
theorem migrated_keeps {deployAt : Time} {before after : Facts} (h : Migrated deployAt before after)
    (hl : Loaded before) : after = before := h.1 hl

/-- A read that counted before the deploy still counts after it. -/
theorem migrated_keeps_reads {deployAt : Time} {before after : Facts} {a : CheckReadAnswer}
    (h : Migrated deployAt before after) (hb : before.fresh = some a) : after.fresh = some a := by
  rw [h.1 (fresh_needs_loaded hb)]
  exact hb

/-- The migration writes once: a second run, at any deploy time, keeps every row the first wrote. -/
theorem migrated_once {deployAt deployAt' : Time} {before mid after : Facts} (hat : deployAt.isZero = false)
    (h : Migrated deployAt before mid) (h' : Migrated deployAt' mid after) : after = mid :=
  h'.1 (migrated_loaded hat h)

/-- At the same migration time, applying the entry update twice has the same effect as once,
even at the zero time. -/
theorem stamp_once (now : Time) (f : Facts) : stampEntry now (stampEntry now f) = stampEntry now f := by
  unfold stampEntry
  by_cases h : (f.entered.isZero || f.enteredGeneration != f.generation) = true
  · simp only [h, ↓reduceIte]
    split <;> rfl
  · simp only [h, Bool.false_eq_true, ↓reduceIte]

/-- An already current entry remains unchanged. -/
theorem stamp_keeps (now : Time) (f : Facts) (h : f.entered.isZero = false)
    (hg : f.enteredGeneration = f.generation) : stampEntry now f = f := by
  simp [stampEntry, h, hg]

/-- A missing or stale entry takes the supplied time and the row's generation. -/
theorem stamp_stamps (now : Time) (f : Facts)
    (h : f.entered.isZero = true ∨ f.enteredGeneration ≠ f.generation) :
    (stampEntry now f).entered = now ∧ (stampEntry now f).enteredGeneration = f.generation := by
  have hc : (f.entered.isZero || f.enteredGeneration != f.generation) = true := by
    rcases h with h | h <;> simp [h]
  simp [stampEntry, hc]

/-- The entry update implements the migration's row contract. -/
theorem stamp_migrated (now : Time) (f : Facts) : Migrated now f (stampEntry now f) := by
  constructor
  · rintro ⟨h, hg⟩
    exact stamp_keeps now f h hg
  · intro h
    cases hz : f.entered.isZero with
    | true => simp [stampEntry, hz]
    | false =>
      have hg : f.enteredGeneration ≠ f.generation := fun he => h ⟨hz, he⟩
      simp [stampEntry, hz, hg]

/-! ## The axioms check -/

/-- info: 'Close.Rules.ruled_sound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruled_sound
/-- info: 'Close.Rules.ruled_every_agreed_check_passed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruled_every_agreed_check_passed
/-- info: 'Close.Rules.ruled_reads_facts_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruled_reads_facts_only
/-- info: 'Close.Rules.ruled_tells_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruled_tells_once
/-- info: 'Close.Rules.loaded_reads_count' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms loaded_reads_count
/-- info: 'Close.Rules.fresh_needs_loaded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms fresh_needs_loaded
/-- info: 'Close.Rules.migrated_loaded' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrated_loaded
/-- info: 'Close.Rules.migrated_stamps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrated_stamps
/-- info: 'Close.Rules.migrated_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrated_keeps
/-- info: 'Close.Rules.migrated_keeps_reads' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrated_keeps_reads
/-- info: 'Close.Rules.migrated_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms migrated_once
/-- info: 'Close.Rules.stamp_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stamp_once
/-- info: 'Close.Rules.stamp_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stamp_keeps
/-- info: 'Close.Rules.stamp_stamps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stamp_stamps
/-- info: 'Close.Rules.stamp_migrated' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms stamp_migrated

end Close.Rules
