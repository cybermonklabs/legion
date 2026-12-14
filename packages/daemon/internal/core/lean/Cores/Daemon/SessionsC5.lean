import Cores.Daemon.TableSpec
import Cores.Sessions.Proofs.C5

/-!
# The sessions core's instance of the table's C5 premises

The obligation table (`Cores.Daemon.Table`) refuses an Open that names no work limit (`refuse_open`)
and a Moot whose By is no withdrawal (`refuse_moot`); its theorems (`Cores.Daemon.TableProofs`) are
stated over valid Opens and withdrawing Moots. The sessions core opens a declared wait's obligation
with no bound and the wait's end as its `until`, so its Opens are valid only where that end is not 0:
on every state the core reaches, not on every state. So `sessions_opens_valid` and
`sessions_moots_withdraw` are stated over `Sessions.Reach Sessions.step`. They rest on the core's own
`Sessions.c5_waits` and on the reach invariant `SessionsC5.untils_of_reach`: the clock of a reached
state is not below 0 and no stored wait ends at 0. Each is stated over a step function, so a planted
fault (`Cores/Daemon/Faults/SessionsWaitNoUntil.lean`, `SessionsMootByBlocked.lean`) states the same
thing of its faulted step.
-/

namespace Daemon

/-- `sessions_opens_valid`, stated for a step function: from every state `f` reaches, each Open of
its next step names a work limit the table reads, under every limits of the table. -/
def SessionsOpensValid (f : Sessions.StepFn) : Prop :=
  ∀ (tl : Limits) (l : Sessions.Limits) (s : Sessions.State) (e : Sessions.Event), Sessions.Reach f l s →
    ∀ x ∈ (f l s e).2, x.kind = Sessions.EffectOpen → OpenValid tl x.«open»

/-- `sessions_moots_withdraw`, stated for a step function: from every state `f` reaches, each Moot
of its next step names a withdrawal the table reads. -/
def SessionsMootsWithdraw (f : Sessions.StepFn) : Prop :=
  ∀ (l : Sessions.Limits) (s : Sessions.State) (e : Sessions.Event), Sessions.Reach f l s →
    ∀ x ∈ (f l s e).2, x.kind = Sessions.EffectMoot → withdrawing x.moot.by_ = true

namespace SessionsC5

open Sessions

/-- Both terms are below 2^63, so their `Int64` sum wraps at most once and never to 0. -/
theorem add_ne_zero_of_nonneg_pos {a b : Int64} (ha : 0 ≤ a) (hb : 0 < b) : a + b ≠ 0 := by
  intro h
  have h1 := congrArg Int64.toInt h
  rw [Int64.toInt_add, Int64.toInt_zero] at h1
  have ha' := Int64.le_iff_toInt_le.1 ha
  have hb' := Int64.lt_iff_toInt_lt.1 hb
  rw [Int64.toInt_zero] at ha' hb'
  have hla := Int64.toInt_lt a
  have hlb := Int64.toInt_lt b
  simp only [Int.bmod] at h1
  split at h1 <;> omega

theorem nonneg_max {a b : Int64} (ha : 0 ≤ a) : 0 ≤ max a b := by
  show 0 ≤ if a ≤ b then b else a
  split
  · exact Int64.le_trans ha ‹_›
  · exact ha

/-- What every state the sessions core reaches keeps: its clock is not below 0, and no stored wait
ends at 0. -/
def Untils (st : State) : Prop := 0 ≤ st.now ∧ ∀ w ∈ st.waits, w.until ≠ 0

def wn (c : Ctx) : Int64 × List Wait := (c.s.now, c.s.waits)

theorem wn_of_wq {c c' : Ctx} (h : wq c' = wq c) : wn c' = wn c := by
  have h1 : c'.s.now = c.s.now := congrArg (·.2.2.1) h
  have h2 : c'.s.waits = c.s.waits := congrArg (·.1) h
  simp only [wn, h1, h2]

namespace Untils

theorem of_wn {c c' : Ctx} (h : wn c' = wn c) (u : Untils c.s) : Untils c'.s := by
  have h1 : c'.s.now = c.s.now := congrArg Prod.fst h
  have h2 : c'.s.waits = c.s.waits := congrArg Prod.snd h
  exact ⟨h1 ▸ u.1, h2 ▸ u.2⟩

theorem of_wq {c c' : Ctx} (h : wq c' = wq c) (u : Untils c.s) : Untils c'.s := u.of_wn (wn_of_wq h)

theorem removeWait {c : Ctx} (w : Wait) (u : Untils c.s) : Untils (c.removeWait w).s :=
  ⟨u.1, fun x hx => u.2 x (List.mem_filter.1 hx).1⟩

theorem modWait {c : Ctx} {w : Wait} {f : Wait → Wait} (hf : ∀ x, (f x).until = x.until) (u : Untils c.s) :
    Untils (c.modWait w f).s := by
  refine ⟨u.1, fun y hy => ?_⟩
  obtain ⟨x, hx, rfl⟩ := List.mem_map.1 hy
  split
  · rw [hf]; exact u.2 x hx
  · exact u.2 x hx

theorem emit_ {c : Ctx} (x : Effect) (u : Untils c.s) : Untils (c.emit_ x).s := u

theorem endWait {c : Ctx} (w : Wait) (o : String) (u : Untils c.s) : Untils (c.endWait w o).s := by
  unfold Ctx.endWait
  split
  · exact (u.removeWait w).emit_ _
  · exact u.removeWait w

theorem moot {c : Ctx} (w : Wait) (b : Core.Withdrawal) (u : Untils c.s) : Untils (c.moot w b).s := by
  unfold Ctx.moot
  split
  · exact u.emit_ _
  · exact u

theorem wakeC {c : Ctx} (w : Wait) (u : Untils c.s) : Untils (c.wakeC w).s := by
  rw [Ctx.wakeC_eq]
  split
  · have u0 : Untils (c.wakeFrom w).s := by
      unfold Ctx.wakeFrom
      split <;> exact u
    exact (u0.emit_ _).endWait w _
  · exact u

theorem openWaitC {c : Ctx} (w : Wait) (u : Untils c.s) : Untils (c.openWaitC w).s := by
  rw [Ctx.openWaitC_eq]
  exact u

/-- The one place a wait is stored with a new end: the clock, not below 0, plus a positive `For`. -/
theorem waitDeclared {c : Ctx} (ev : WaitDeclared) (u : Untils c.s) : Untils (c.waitDeclared ev).s := by
  unfold Ctx.waitDeclared
  split
  · exact u
  · rename_i hle
    simp only [Bool.or_eq_true, decide_eq_true_eq, not_or, Bool.not_eq_true] at hle
    have hgt : 0 < ev.for := Int64.not_le.1 hle.1
    split
    · exact u
    · extract_lets c2 w o
      have u2 : Untils c2.s := by
        simp only [c2]
        split
        · exact u.endWait _ _
        · exact u
      have u3 : Untils (if o = true then (c2.openWaitC w, c2.openWaitE w) else (c2, 0)).1.s := by
        split
        · exact u2.openWaitC w
        · exact u2
      refine ⟨u3.1, fun x hx => ?_⟩
      rcases mem_putBy hx with rfl | hx
      · exact add_ne_zero_of_nonneg_pos u2.1 hgt
      · exact u3.2 x hx

theorem waitEnded {c : Ctx} (ev : WaitEnded) (u : Untils c.s) : Untils (c.waitEnded ev).s := by
  unfold Ctx.waitEnded
  dsimp only
  split
  · exact u.emit_ _
  split
  · exact u
  · split
    · exact u.modWait fun _ => rfl
    · split
      · exact (u.removeWait _).moot _ _
      · exact u.endWait _ _

theorem workPoint {c : Ctx} (ev : WorkPoint) (u : Untils c.s) : Untils (c.workPoint ev).s := by
  unfold Ctx.workPoint
  split
  · exact u
  · split
    · exact u
    · simp only [Ctx.wake_eq]
      split
      · exact u.wakeC _
      · exact (u.wakeC _).modWait fun _ => rfl

theorem wakeDue {c : Ctx} (u : Untils c.s) : Untils c.wakeDue.s := by
  unfold Ctx.wakeDue
  refine foldl_inv_mem (P := fun c => Untils c.s) _ (fun c' w _ u' => ?_) c u
  try dsimp only
  split
  · exact u'.wakeC w
  · exact u'

theorem mootWaits {c : Ctx} {inA : Agent → Bool} {b : Core.Withdrawal} (u : Untils c.s) :
    Untils (c.mootWaits inA b).s := by
  unfold Ctx.mootWaits
  refine foldl_inv_mem (P := fun c => Untils c.s) _ (fun c' w _ u' => ?_) c u
  try dsimp only
  split
  · split
    · exact u'
    · exact (u'.moot _ _).modWait fun _ => rfl
  · exact u'

theorem reopenWaits {c : Ctx} {inA : Agent → Bool} (u : Untils c.s) : Untils (c.reopenWaits inA).s := by
  unfold Ctx.reopenWaits
  refine foldl_inv_mem (P := fun c => Untils c.s) _ (fun c' w _ u' => ?_) c u
  try dsimp only
  split
  · split
    · exact u'
    · split
      · exact u'
      · simp only [Ctx.openWait_eq]
        exact (u'.openWaitC w).modWait fun _ => rfl
  · exact u'

theorem pauseSet {c : Ctx} (p : Bool) (u : Untils c.s) : Untils (c.pauseSet p).s := by
  unfold Ctx.pauseSet
  dsimp only
  have u1 : Untils (c.setS { c.s with paused := p }).s := u
  split
  · exact u1.mootWaits
  · split
    · exact u1.reopenWaits
    · exact u1

end Untils

theorem wn_issueFactsSet (c : Ctx) (ev : IssueFacts) : wn (c.issueFactsSet ev) = wn c := by
  have hm : ∀ (d : Ctx) k f, wn (d.modIssue k f) = wn d := fun _ _ _ => rfl
  have hmo : ∀ (d : Ctx) k f, wn (d.modOp k f) = wn d := fun _ _ _ => rfl
  have he : ∀ (d : Ctx) x, wn (d.emit_ x) = wn d := fun _ _ => rfl
  have hn : wn (c.issueOrNew ev.issue) = wn c := by unfold Ctx.issueOrNew; split <;> rfl
  have hite : ∀ (p : Prop) [Decidable p] (a b : Ctx), wn (if p then a else b) = if p then wn a else wn b := by
    intros; split <;> rfl
  unfold Ctx.issueFactsSet
  dsimp only
  split
  · rw [hm, hn]
  · simp only [hm, hmo, hite, he, ite_self, hn]

theorem wn_desired (c : Ctx) (ev : Desired) : wn (c.desired ev) = wn c := by
  unfold Ctx.desired
  dsimp only
  repeat' split
  all_goals rfl

theorem wn_podSeen (c : Ctx) (ev : PodSeen) : wn (c.podSeen ev) = wn c := by
  unfold Ctx.podSeen
  rw [wn_of_wq (Ctx.wq_setPod (c.issueOrNew ev.issue) ev.issue ev.pod ev.podUID ev.volume)]
  unfold Ctx.issueOrNew
  split <;> rfl

namespace Untils

theorem issueFacts {c : Ctx} (ev : IssueFacts) (u : Untils c.s) : Untils (c.issueFacts ev).s := by
  unfold Ctx.issueFacts
  dsimp only
  have u1 : Untils (c.issueFactsSet ev).s := u.of_wn (wn_issueFactsSet c ev)
  split
  · exact u1.mootWaits
  · split
    · exact u1.reopenWaits
    · split
      · have u2 := foldl_inv_mem (P := fun d : Ctx => Untils d.s) (g := fun d w => d.moot w Core.RunEnd)
          ((c.issueFactsSet ev).s.waits.filter fun w => ((c.issueFactsSet ev).s.agent? w.agent).any
            fun a => a.issue == ev.issue) (fun d w _ ud => ud.moot w _) _ u1
        unfold Ctx.endWaitsAtClose
        exact ⟨u2.1, fun x hx => u2.2 x (List.mem_filter.1 hx).1⟩
      · exact u1

theorem apply {c : Ctx} (e : Event) (u : Untils c.s) : Untils (c.apply e).s := by
  have hd : ∀ {c₁ c₂ : Ctx} {p : Prop} [Decidable p], (p → Untils c₁.s) → (¬p → Untils c₂.s) →
      Untils (if p then c₁ else c₂).s := by
    intro c₁ c₂ p _ h₁ h₂
    split
    · exact h₁ ‹_›
    · exact h₂ ‹_›
  have hq : ∀ {c' : Ctx}, wq c' = wq c → Untils c'.s := fun h => u.of_wq h
  unfold Ctx.apply
  dsimp only
  refine hd (fun _ => u.of_wn (wn_desired _ _)) fun _ => ?_
  refine hd (fun _ => u.issueFacts _) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_admitted _ _)) fun _ => ?_
  refine hd (fun _ => u.pauseSet _) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_replacePod _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_drift _ _)) fun _ => ?_
  refine hd (fun _ => u.of_wn (wn_podSeen _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_need _ _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_need _ _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_retry _ _)) fun _ => ?_
  refine hd (fun _ => u.waitDeclared _) fun _ => ?_
  refine hd (fun _ => u.waitEnded _) fun _ => ?_
  refine hd (fun _ => u.workPoint _) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_forget _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_stopAsked _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_ended _ _)) fun _ => ?_
  refine hd (fun _ => hq (wq_foldl _ (fun c b => Ctx.wq_ended c b) _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_inventory _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_stale _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_registered _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_registerRefused _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_ready _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_begin _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_result _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_replace _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_fail _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_progress _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_work _ _ _)) fun _ => ?_
  refine hd (fun _ => hq (Ctx.wq_releaseKept _ _)) fun _ => ?_
  exact u

theorem reconcile {c : Ctx} (hnd : (c.s.agents.map (·.key)).Nodup) (u : Untils c.s) :
    Untils c.reconcile.s := by
  unfold Ctx.reconcile
  dsimp only
  have h1 := wq_foldl _ (fun c k => Ctx.wq_opStep c k) (c.s.issues.map (·.key)) c
  generalize (c.s.issues.map (·.key)).foldl Ctx.opStep c = c1 at h1
  have h2 := (Ctx.wq_openReplacements c1).trans h1
  generalize c1.openReplacements = c2 at h2
  have h3 := (wq_foldl (fun c k => (c.markOwed k).agentRule k)
    (fun c k => by simp only [Ctx.wq_agentRule, Ctx.wq_markOwed]) (c2.s.agents.map (·.key)) c2).trans h2
  generalize (c2.s.agents.map (·.key)).foldl (fun c k => (c.markOwed k).agentRule k) c2 = c3 at h3
  have h4 := (Ctx.wq_line c3 (by rw [keys_of_wq h3]; exact hnd)).trans h3
  exact (u.of_wq h4).wakeDue

theorem settle {s : State} {e : Event} : ∀ (n : Nat) {c : Ctx}, GW s e c → Untils c.s → Untils (Ctx.settle n c).s
  | 0, _, _, u => u
  | n + 1, c, g, u => by
    unfold Ctx.settle
    dsimp only
    have u1 := u.reconcile g.nd
    split
    · exact u1
    · exact settle n g.reconcile.1 u1

end Untils

theorem untils_step (l : Sessions.Limits) (s : State) (e : Event) (hnd : (s.agents.map (·.key)).Nodup)
    (u : Untils s) : Untils (step l s e).1 := by
  obtain ⟨-, -, -, has, -, -, -⟩ := c5_step l s e hnd
  let ci : Ctx := { l, s := { s with now := max s.now e.at } }
  have u0 : Untils ci.s := ⟨nonneg_max u.1, u.2⟩
  have u1 := (u0.of_wq (Ctx.wq_expire ci)).apply e
  have u2 := Untils.settle (3 * (ci.expire.apply e).s.agents.length + 2 * (ci.expire.apply e).s.issues.length + 2)
    has.apply.1 u1
  have u3 := u2.of_wq ((Ctx.wq_updateAlarm _).trans (Ctx.wq_tellFacts _))
  obtain ⟨c, hc, hu⟩ : ∃ c : Ctx, step l s e = (c.s, c.out) ∧ Untils c.s := ⟨_, rfl, u3⟩
  rw [hc]
  exact hu

/-- The reach invariant: in every state the sessions core reaches, the clock is not below 0 and no
stored wait ends at 0. -/
theorem untils_of_reach (l : Sessions.Limits) : ∀ {s : State}, Reach step l s → Untils s
  | _, .init => ⟨Int64.le_refl 0, by simp⟩
  | _, .step e h => untils_step l _ e (nodup_of_reach l h) (untils_of_reach l h)

end SessionsC5

open SessionsC5 in
/-- `sessions_opens_valid`: from every state the sessions core reaches, each Open of its next step
names a work limit the table reads: its `until` is the declared wait's end, the clock (never below
0) plus a positive `For`, or the stored end of a wait opened again, and neither is 0. -/
theorem sessions_opens_valid : SessionsOpensValid Sessions.step := by
  intro tl l s e hr x hx hk hz
  have u := untils_of_reach l hr
  obtain ⟨-, -, ho⟩ := (Sessions.c5_waits l s e hr).1 x hx hk
  rcases ho with ⟨-, hfor, -, -, -, -, hu⟩ | ⟨-, w, hw, -, -, hu, -⟩
  · exact add_ne_zero_of_nonneg_pos (nonneg_max u.1) hfor (hu.symm.trans hz.1)
  · exact u.2 w hw (hu.symm.trans hz.1)

/-- `sessions_moots_withdraw`: from every state the sessions core reaches, each Moot of its next step
is by a withdrawal the table reads: `Backlog`, `ProjectPause` or `RunEnd`. -/
theorem sessions_moots_withdraw : SessionsMootsWithdraw Sessions.step := by
  intro l s e hr x hx hk
  obtain ⟨-, -, hb⟩ := (Sessions.c5_waits l s e hr).2.2.2.2.1 x hx hk
  rcases hb with ⟨-, -, h⟩ | ⟨-, -, h⟩ | ⟨-, -, h⟩ | ⟨-, -, h⟩ <;> rw [h] <;> decide

/-- info: 'Daemon.sessions_opens_valid' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sessions_opens_valid
/-- info: 'Daemon.sessions_moots_withdraw' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms sessions_moots_withdraw

end Daemon
