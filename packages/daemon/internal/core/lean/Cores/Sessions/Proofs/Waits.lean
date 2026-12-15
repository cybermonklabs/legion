import Cores.Sessions.Proofs.WaitFrame

/-!
# The declared waits' obligations within a step

`GW s e c`: every `open`, `close` and `moot` emitted so far meets the clause of `C5Waits` for the
event `e` on the state `s`, each stored wait that is due and open may be closed by a wake, and agent
keys are distinct. The wait functions keep it, given what each emits.
-/

namespace Sessions

def dueCause (s : State) (e : Event) (id : String) : Prop :=
  e.kind = EventWorkPoint ∨ (e.kind = EventWaitEnded ∧ e.waitEnded.cause = WaitEndedFresh) ∨
    ∃ w ∈ s.waits, waitSubject w = id ∧ w.due = true

def openSpec (s : State) (e : Event) (own : String → String) (x : Effect) : Prop :=
  x.open.kind = KindWait ∧ x.open.workLimit = "" ∧
    ((e.kind = EventWaitDeclared ∧ e.waitDeclared.for > 0 ∧ e.waitDeclared.wait.toList.contains '/' = false ∧
        x.open.subject = e.waitDeclared.agent ++ "/" ++ e.waitDeclared.wait ∧
        x.open.episode = s.lastEpisode + 1 ∧ x.open.owner = own e.waitDeclared.agent ∧
        x.open.until = max s.now e.at + e.waitDeclared.for) ∨
     (reopening e ∧ ∃ w ∈ s.waits, waitSubject w = x.open.subject ∧ w.episode = 0 ∧ x.open.until = w.until ∧
        x.open.owner = own w.agent))

def opened (O : List Effect) (subj : String) (ep : Int64) : Prop :=
  ∃ y ∈ O, y.open.subject = subj ∧ y.open.episode = ep

def closeSpec (s : State) (e : Event) (O : List Effect) (x : Effect) : Prop :=
  x.close.kind = KindWait ∧ (storedWait s x.close.subject x.close.episode ∨ opened O x.close.subject x.close.episode) ∧
    ((e.kind = EventWaitDeclared ∧ x.close.outcome = "new_wait") ∨
     (e.kind = EventWaitEnded ∧ x.close.outcome = e.waitEnded.cause) ∨
     (x.close.outcome = "woken" ∧ dueCause s e x.close.subject))

def mootCause (e : Event) (by_ : Core.Withdrawal) : Prop :=
  (e.kind = EventIssueFacts ∧ e.issueFacts.status = Backlog ∧ by_ = Core.Backlog) ∨
  (e.kind = EventPauseSet ∧ e.paused = true ∧ by_ = Core.ProjectPause) ∨
  (e.kind = EventWaitEnded ∧ e.waitEnded.cause = WaitEndedRunEnd ∧ by_ = Core.RunEnd) ∨
  (e.kind = EventIssueFacts ∧ e.issueFacts.status = Closed ∧ by_ = Core.RunEnd)

def mootSpec (s : State) (e : Event) (x : Effect) : Prop :=
  x.moot.kind = KindWait ∧ storedWait s x.moot.subject x.moot.episode ∧ mootCause e x.moot.by_

/-- What a wake may later close: a due, open wait is due for a cause the event or `s` gives, and its
episode is stored in `s` or opened in this step. -/
def WI (s : State) (e : Event) (O : List Effect) (ws : List Wait) : Prop :=
  ∀ x ∈ ws, (x.due = true → x.episode ≠ 0 → dueCause s e (waitSubject x)) ∧
    (x.episode ≠ 0 → storedWait s (waitSubject x) x.episode ∨ opened O (waitSubject x) x.episode)

structure GW (s : State) (e : Event) (c : Ctx) : Prop where
  nd : (c.s.agents.map (·.key)).Nodup
  opn : ∀ x ∈ c.out, x.kind = EffectOpen → openSpec s e c.s.waitOwner x
  cls : ∀ x ∈ c.out, x.kind = EffectClose → closeSpec s e (opens c.out) x
  mt : ∀ x ∈ c.out, x.kind = EffectMoot → mootSpec s e x
  wi : WI s e (opens c.out) c.s.waits

variable {s : State} {e : Event}

/-! ## Lists of effects -/

theorem opens_filterW (l : List Effect) : opens l = (l.filter isW).filter (·.kind == EffectOpen) := by
  unfold opens
  rw [List.filter_filter]
  congr 1
  funext x
  by_cases h : x.kind = EffectOpen <;> simp [isW, h]

theorem mem_filterW {l : List Effect} {x : Effect} (h : x.kind = EffectOpen ∨ x.kind = EffectClose ∨ x.kind = EffectMoot) :
    x ∈ l.filter isW ↔ x ∈ l := by
  rw [List.mem_filter]
  constructor
  · exact fun h => h.1
  · intro hx; refine ⟨hx, ?_⟩
    rcases h with h | h | h <;> simp [isW, h]

theorem opens_append_of {l : List Effect} {x : Effect} (h : x.kind ≠ EffectOpen) : opens (l ++ [x]) = opens l := by
  simp [opens, List.filter_append, h]

theorem opens_append_open {l : List Effect} {x : Effect} (h : x.kind = EffectOpen) :
    opens (l ++ [x]) = opens l ++ [x] := by
  simp [opens, List.filter_append, h]

theorem opened.mono {O O' : List Effect} (h : ∀ y ∈ O, y ∈ O') {subj : String} {ep : Int64} :
    opened O subj ep → opened O' subj ep := fun ⟨y, hy, h1, h2⟩ => ⟨y, h y hy, h1, h2⟩

theorem closeSpec.mono {O O' : List Effect} (h : ∀ y ∈ O, y ∈ O') {x : Effect} :
    closeSpec s e O x → closeSpec s e O' x := fun ⟨h1, h2, h3⟩ => ⟨h1, h2.imp id (opened.mono h), h3⟩

theorem WI.mono {O O' : List Effect} (h : ∀ y ∈ O, y ∈ O') {ws : List Wait} : WI s e O ws → WI s e O' ws :=
  fun hw x hx => ⟨(hw x hx).1, fun hep => ((hw x hx).2 hep).imp id (opened.mono h)⟩

theorem WI.sub {O : List Effect} {ws ws' : List Wait} (h : ∀ x ∈ ws', x ∈ ws) : WI s e O ws → WI s e O ws' :=
  fun hw x hx => hw x (h x hx)

theorem WI.base (O : List Effect) : WI s e O s.waits := fun x hx =>
  ⟨fun hd _ => .inr (.inr ⟨x, hx, rfl, hd⟩), fun _ => .inl ⟨x, hx, rfl, rfl⟩⟩

/-! ## Owners -/

def ownersOf (ag : List (String × String)) (io : List (String × List String)) (k : String) : String :=
  let ctl := ((ag.find? (·.2 == "")).map (·.1)).getD ""
  let ofIssue (i : String) : String :=
    match (io.find? (·.1 == i)).map (·.2) with
    | some (o :: _) => o
    | _ => if ctl != "" then ctl else ownerOperator
  match (ag.find? (·.1 == k)).map (·.2) with
  | some i => if i != "" then ofIssue i else ownerOperator
  | none => ownerOperator

theorem waitOwner_eq (s : State) : s.waitOwner = ownersOf (agIss s) (isOwn s) := by
  funext k
  have ha : (s.agent? k).map (·.issue) = ((agIss s).find? (·.1 == k)).map (·.2) := by
    simp only [State.agent?, agIss, List.find?_map, Option.map_map]
    rfl
  have hi : ∀ i, (s.issue? i).map (·.owners) = ((isOwn s).find? (·.1 == i)).map (·.2) := by
    intro i
    simp only [State.issue?, isOwn, List.find?_map, Option.map_map]
    rfl
  have hc : s.controller = (((agIss s).find? (·.2 == "")).map (·.1)).getD "" := by
    simp only [State.controller, agIss, List.find?_map, Option.map_map]
    rfl
  unfold State.waitOwner ownersOf
  dsimp only
  rw [← ha]
  cases s.agent? k with
  | none => rfl
  | some a =>
    simp only [Option.map_some]
    split
    · unfold State.ownerOfIssue
      rw [← hc, ← hi]
      rfl
    · rfl

theorem waitOwner_congr {s s' : State} (h1 : agIss s' = agIss s) (h2 : isOwn s' = isOwn s) :
    s'.waitOwner = s.waitOwner := by
  rw [waitOwner_eq, waitOwner_eq, h1, h2]

/-! ## `GW` under the frame and the wait functions -/

theorem GW.of_wq {c c' : Ctx} (h : wq c' = wq c) (g : GW s e c) : GW s e c' := by
  have hw : c'.s.waits = c.s.waits := congrArg (·.1) h
  have hout : c'.out.filter isW = c.out.filter isW := congrArg (·.2.2.2.1) h
  have hag : agIss c'.s = agIss c.s := congrArg (·.2.2.2.2.1) h
  have hio : isOwn c'.s = isOwn c.s := congrArg (·.2.2.2.2.2) h
  have hop : opens c'.out = opens c.out := by rw [opens_filterW, hout, ← opens_filterW]
  have hmem : ∀ x, (x.kind = EffectOpen ∨ x.kind = EffectClose ∨ x.kind = EffectMoot) → x ∈ c'.out → x ∈ c.out :=
    fun x hk hx => (mem_filterW hk).1 (hout ▸ (mem_filterW hk).2 hx)
  refine ⟨?_, ?_, ?_, ?_, ?_⟩
  · rw [keys_of_agIss hag]; exact g.nd
  · intro x hx hk
    rw [waitOwner_congr hag hio]
    exact g.opn x (hmem x (.inl hk) hx) hk
  · intro x hx hk
    rw [hop]
    exact g.cls x (hmem x (.inr (.inl hk)) hx) hk
  · intro x hx hk
    exact g.mt x (hmem x (.inr (.inr hk)) hx) hk
  · rw [hop, hw]; exact g.wi

theorem GW.of_noOpens {c c' : Ctx} (hw : c'.s.waits = c.s.waits) (hout : c'.out.filter isW = c.out.filter isW)
    (hnd : (c'.s.agents.map (·.key)).Nodup) (h0 : opens c.out = []) (g : GW s e c) : GW s e c' := by
  have hop : opens c'.out = opens c.out := by rw [opens_filterW, hout, ← opens_filterW]
  have hmem : ∀ x, (x.kind = EffectOpen ∨ x.kind = EffectClose ∨ x.kind = EffectMoot) → x ∈ c'.out → x ∈ c.out :=
    fun x hk hx => (mem_filterW hk).1 (hout ▸ (mem_filterW hk).2 hx)
  refine ⟨hnd, ?_, ?_, ?_, ?_⟩
  · intro x hx hk
    have : x ∈ opens c.out := List.mem_filter.2 ⟨hmem x (.inl hk) hx, by simp [hk]⟩
    rw [h0] at this; simp at this
  · intro x hx hk
    rw [hop]
    exact g.cls x (hmem x (.inr (.inl hk)) hx) hk
  · intro x hx hk
    exact g.mt x (hmem x (.inr (.inr hk)) hx) hk
  · rw [hop, hw]; exact g.wi

theorem emit__waitOwner (c : Ctx) (x : Effect) : (c.emit_ x).s.waitOwner = c.s.waitOwner :=
  waitOwner_congr rfl rfl

theorem GW.emit_close {c : Ctx} {x : Effect} (g : GW s e c) (hk : x.kind = EffectClose)
    (hx : closeSpec s e (opens c.out) x) : GW s e (c.emit_ x) := by
  have hk' : ({ x with id := c.s.lastEffect + 1 } : Effect).kind ≠ EffectOpen := by
    show x.kind ≠ _; rw [hk]; decide
  have hop : opens (c.emit_ x).out = opens c.out := by rw [Ctx.emit__out, opens_append_of hk']
  refine ⟨g.nd, ?_, ?_, ?_, ?_⟩
  · intro y hy hyk
    rw [emit__waitOwner]
    rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact g.opn y hy hyk
    · exact absurd hyk hk'
  · intro y hy hyk
    rw [hop]
    rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact g.cls y hy hyk
    · exact hx
  · intro y hy hyk
    rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact g.mt y hy hyk
    · simp [hk] at hyk
  · rw [hop]; exact g.wi

theorem GW.emit_moot {c : Ctx} {x : Effect} (g : GW s e c) (hk : x.kind = EffectMoot)
    (hx : mootSpec s e x) : GW s e (c.emit_ x) := by
  have hk' : ({ x with id := c.s.lastEffect + 1 } : Effect).kind ≠ EffectOpen := by
    show x.kind ≠ _; rw [hk]; decide
  have hop : opens (c.emit_ x).out = opens c.out := by rw [Ctx.emit__out, opens_append_of hk']
  refine ⟨g.nd, ?_, ?_, ?_, ?_⟩
  · intro y hy hyk
    rw [emit__waitOwner]
    rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact g.opn y hy hyk
    · exact absurd hyk hk'
  · intro y hy hyk
    rw [hop]
    rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact g.cls y hy hyk
    · simp [hk] at hyk
  · intro y hy hyk
    rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact g.mt y hy hyk
    · exact hx
  · rw [hop]; exact g.wi

theorem GW.emit_open {c : Ctx} {x : Effect} (g : GW s e c) (hk : x.kind = EffectOpen)
    (hx : openSpec s e c.s.waitOwner x) : GW s e (c.emit_ x) := by
  have hk' : ({ x with id := c.s.lastEffect + 1 } : Effect).kind = EffectOpen := hk
  have hop : opens (c.emit_ x).out = opens c.out ++ [{ x with id := c.s.lastEffect + 1 }] := by
    rw [Ctx.emit__out, opens_append_open hk']
  have hsub : ∀ y ∈ opens c.out, y ∈ opens (c.emit_ x).out := fun y hy => by
    rw [hop]; exact List.mem_append_left _ hy
  refine ⟨g.nd, ?_, ?_, ?_, ?_⟩
  · intro y hy hyk
    rw [emit__waitOwner]
    rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact g.opn y hy hyk
    · exact hx
  · intro y hy hyk
    rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact (g.cls y hy hyk).mono hsub
    · simp [hk] at hyk
  · intro y hy hyk
    rw [Ctx.emit__out, List.mem_append, List.mem_singleton] at hy
    rcases hy with hy | rfl
    · exact g.mt y hy hyk
    · simp [hk] at hyk
  · exact g.wi.mono hsub

theorem GW.emit_other {c : Ctx} {x : Effect} (g : GW s e c) (hk : isW x = false) : GW s e (c.emit_ x) :=
  g.of_wq (wq_emit_ c x hk)

theorem GW.setWaits {c : Ctx} {ws : List Wait} (g : GW s e c) (hw : WI s e (opens c.out) ws) :
    GW s e (c.setS { c.s with waits := ws }) :=
  ⟨g.nd, fun x hx hk => by rw [waitOwner_congr rfl rfl]; exact g.opn x hx hk, g.cls, g.mt, hw⟩

theorem GW.removeWait {c : Ctx} (w : Wait) (g : GW s e c) : GW s e (c.removeWait w) :=
  g.setWaits (g.wi.sub fun _ hx => (List.mem_filter.1 hx).1)

theorem GW.endWait {c : Ctx} {w : Wait} {o : String} (g : GW s e c)
    (hc : w.episode ≠ 0 → closeSpec s e (opens c.out)
      { kind := EffectClose, close := { kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := o } }) :
    GW s e (c.endWait w o) := by
  unfold Ctx.endWait
  have g1 := g.removeWait w
  dsimp only
  split
  · rename_i hep
    simp only [bne_iff_ne, ne_eq] at hep
    exact g1.emit_close rfl (hc hep)
  · exact g1

theorem GW.moot {c : Ctx} {w : Wait} {b : Core.Withdrawal} (g : GW s e c)
    (hm : w.episode ≠ 0 → mootSpec s e
      { kind := EffectMoot, moot := { kind := KindWait, subject := waitSubject w, episode := w.episode, by_ := b } }) :
    GW s e (c.moot w b) := by
  unfold Ctx.moot
  split
  · rename_i hep
    simp only [bne_iff_ne, ne_eq] at hep
    exact g.emit_moot rfl (hm hep)
  · exact g

theorem Ctx.openWait_owner (c : Ctx) (w : Wait) :
    (match c.s.agent? w.agent with
      | some a => if a.issue != "" then c.s.ownerOfIssue a.issue else ownerOperator
      | none => ownerOperator) = c.s.waitOwner w.agent := rfl

theorem Ctx.openWaitC_eq (c : Ctx) (w : Wait) : c.openWaitC w =
    (c.setS { c.s with lastEpisode := c.s.lastEpisode + 1 }).emit_ { kind := EffectOpen, «open» := {
      kind := KindWait, subject := waitSubject w, episode := c.s.lastEpisode + 1, owner := c.s.waitOwner w.agent,
      workLimit := "", «until» := w.until } } := rfl

theorem Ctx.openWaitE_eq (c : Ctx) (w : Wait) : c.openWaitE w = c.s.lastEpisode + 1 := rfl

theorem GW.openWait {c : Ctx} {w : Wait} (g : GW s e c)
    (ho : openSpec s e c.s.waitOwner { kind := EffectOpen, «open» := {
      kind := KindWait, subject := waitSubject w, episode := c.s.lastEpisode + 1, owner := c.s.waitOwner w.agent,
      workLimit := "", «until» := w.until } }) : GW s e (c.openWaitC w) := by
  rw [Ctx.openWaitC_eq]
  have g1 : GW s e (c.setS { c.s with lastEpisode := c.s.lastEpisode + 1 }) :=
    ⟨g.nd, fun x hx hk => by rw [waitOwner_congr rfl rfl]; exact g.opn x hx hk, g.cls, g.mt, g.wi⟩
  exact g1.emit_open rfl (by rw [waitOwner_congr rfl rfl]; exact ho)

theorem GW.wake {c : Ctx} {w : Wait} (g : GW s e c)
    (hc : w.episode ≠ 0 → closeSpec s e (opens c.out)
      { kind := EffectClose, close := {
        kind := KindWait, subject := waitSubject w, episode := w.episode, outcome := "woken" } }) :
    GW s e (c.wakeC w) := by
  have hw : ∀ (d : Ctx) (n : Int64), GW s e d → opens d.out = opens c.out →
      GW s e ((d.emit_ { kind := EffectWake, wake := {
        task := wakeTask w n, agent := w.agent, run := w.run, wait := w.id } }).endWait w waitWoken) := by
    intro d n gd hd
    have g1 := gd.emit_other (x := { kind := EffectWake, wake := {
      task := wakeTask w n, agent := w.agent, run := w.run, wait := w.id } }) (by simp [isW])
    refine g1.endWait fun hep => ?_
    rw [Ctx.emit__out, opens_append_of (by simp), hd]
    exact hc hep
  unfold Ctx.wakeC Ctx.wake
  split
  · split
    rename_i d n heq
    split at heq
    · cases heq
      exact hw _ _ ⟨g.nd, fun x hx hk => by rw [waitOwner_congr rfl rfl]; exact g.opn x hx hk, g.cls, g.mt, g.wi⟩ rfl
    · cases heq
      exact hw _ _ g rfl
  · exact g

end Sessions
