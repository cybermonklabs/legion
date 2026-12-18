import Cores.Close.Rules

/-!
# `Close.RulesGuarantee`: guarantee 7b over the close's judge

Guarantee 7b's three statements over `Rules.closeWaitOf`, the judge Go's `record.CloseWaitOf` is:

1. `ruled_sound`: a done wait means the newest read answered with a decoded answer, not
   `null` (CL-5); began after an entry stamped in the issue's generation, and is of that generation
   (CL-18/20); every check it lists counts and passes; every approved check block stands, and has
   a check in the answer that counts and passes, with no hypothesis on Dispatch (CL-1); every
   production check of the generation but a replaced assessment closed as recorded (CL-24); every
   open check row names a check the answer lists, counted and passing, and every other open row is
   a production row while production checking is on (CL-27); no task's passed head is on no merged
   head (LEGION 2026-12-18 15:49Z); and nothing else holds.
2. `ruled_every_agreed_check_passed`: every agreed check passed, with no hypothesis.
3. `ruled_reads_facts_only`: the judge reads the facts alone, so two issues of the same facts are
   judged alike whatever their status or closer: a person's close is no input, and makes no pass.

`ruled_tells_once`: while a block id stays missing over a run of judgments, the owner is told of it
exactly once. `boot_once`, `boot_keeps` and `boot_stamps`: the boot's stamp is one-time, keeps an
entry of the issue's generation, and stamps one that is missing or of another generation in the
issue's generation.
-/

namespace Close.Rules

open Close

/-- A check of the answer counts for the newest merge and passes, read at a block of its own id
that Dispatch answers yes for. -/
def Passes (f : Facts) (a : CheckReadAnswer) (c : CheckBlock) : Prop :=
  ∃ x, f.checking.readAtNewestMerge c a = (some x, true) ∧ x.blockID = c.blockID ∧ x.passStands.answer = PassStandsYes

/-- Statement 1's conclusion over the ruled facts. -/
def DoneMeans (f : Facts) : Prop :=
  (∃ r a, f.read = some r ∧ r.failure = "" ∧ r.answer = .decoded a ∧ r.readAt.after f.entered = true ∧
    f.entered.isZero = false ∧ f.enteredGeneration = f.generation ∧ r.generation = f.generation ∧
    (∀ c ∈ a.results, Passes f a c) ∧
    (∀ ap ∈ a.approval, ap.version ≠ 0 → ∀ b ∈ ap.approved, b.type = CheckBlockType →
      (∃ n, currentCheck ap.current b.id = some n ∧ sameCheckBlock b n = true) ∧
      ∃ c ∈ a.results, c.blockID = b.id ∧ Passes f a c) ∧
    (∀ d ∈ f.defects, d.isOpen = true → d.kind = DefectKindCheck → ∃ c ∈ a.results, c.blockID = d.check ∧ Passes f a c)) ∧
  (f.productionOn = true →
    (∃ c ∈ f.production, f.replaced c = false ∧ c.generation ≠ 0 ∧ c.generation = f.generation ∧
      (Facts.copyCheck c).countsFor f.generation f.merge = true) ∧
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

theorem ruled_production {f : Facts} (h : f.productionTerm = "") (hon : f.productionOn = true) :
    (∃ c ∈ f.production, f.replaced c = false ∧ c.generation ≠ 0 ∧ c.generation = f.generation ∧
      (Facts.copyCheck c).countsFor f.generation f.merge = true) ∧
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
      simp only [Facts.answered, hk, beq_self_eq_true, ite_true] at this
      obtain ⟨c, hc, hid⟩ := passesAll_some this
      exact ⟨c, hc, hid, hpass c hc⟩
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

/-! ## CL-18/20's boot stamp -/

theorem boot_once (now : Time) (f : Facts) : bootStamp now (bootStamp now f) = bootStamp now f := by
  unfold bootStamp
  by_cases h : (f.entered.isZero || f.enteredGeneration != f.generation) = true
  · simp only [h, ↓reduceIte]
    split <;> rfl
  · simp only [h, Bool.false_eq_true, ↓reduceIte]

theorem boot_keeps (now : Time) (f : Facts) (h : f.entered.isZero = false)
    (hg : f.enteredGeneration = f.generation) : bootStamp now f = f := by
  simp [bootStamp, h, hg]

theorem boot_stamps (now : Time) (f : Facts) (h : f.entered.isZero = true ∨ f.enteredGeneration ≠ f.generation) :
    (bootStamp now f).entered = now ∧ (bootStamp now f).enteredGeneration = f.generation := by
  have hc : (f.entered.isZero || f.enteredGeneration != f.generation) = true := by
    rcases h with h | h <;> simp [h]
  simp [bootStamp, hc]

/-! ## The axioms check -/

/-- info: 'Close.Rules.ruled_sound' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruled_sound
/-- info: 'Close.Rules.ruled_every_agreed_check_passed' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruled_every_agreed_check_passed
/-- info: 'Close.Rules.ruled_reads_facts_only' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruled_reads_facts_only
/-- info: 'Close.Rules.ruled_tells_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms ruled_tells_once
/-- info: 'Close.Rules.boot_once' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms boot_once
/-- info: 'Close.Rules.boot_keeps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms boot_keeps
/-- info: 'Close.Rules.boot_stamps' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms boot_stamps

end Close.Rules
