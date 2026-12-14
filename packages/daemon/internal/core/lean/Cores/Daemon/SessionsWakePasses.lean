import Cores.Daemon.SessionsWake
import Cores.Daemon.SessionsRequests

/-!
# `wake_passes`: a declared wait's wake passes into the delivery core's deliver obligation

R7 lets a declared wait end when its time comes by opening a task row; R8 has the composed step
apply each request of one core to the other in the same commit. In a step `StepSessions` does not
refuse, its log (`Cores.Daemon.SessionsTrace`) is its execution (`Replays`), and each Close of an
episode of a wait as `woken` that the routing gives the table has its own wake: the `task_ready` of
that episode's wake (`Sessions.wakeTask`) made in the same sessions call, before the Close, with no
other wake or woken Close between them. That request is the one the queue applies (the same count
of requests made before it and applied before its application), after the Close, followed at once by
the delivery core's call on it. Where the delivery core is ready for the task (`ReadyForTask`), the
place's table holds the entry of each deliver obligation the core owes, and the table opened no
deliver episode of the task's subject at or above the core's next one, that call leaves the core
owing a deliver obligation the wake's task carries (opened, or carried over from a news-only task)
and the place's table holding its entry.

It rests on the cores' facts of `Cores.Daemon.SessionsWake`: the sessions core's wakes and Closes as
`woken` come in pairs (`wake_first`), and the place takes the record (`place_records`); and on the
queue: a step the routing does not refuse leaves no request waiting (`Cores.Daemon.SessionsRequests`).
-/

namespace Daemon

open Core

/-- The log gives the table, at `i`, the Close of episode `ep` of the wait `subj` as `woken`. -/
def WokenAt (L : List Call) (i : Nat) (subj : String) (ep : Int64) : Prop :=
  ∃ t, L[i]? = some (.table (closeEvent t ⟨Sessions.KindWait, subj, ep, "woken"⟩))

/-- `te` is the `task_ready` of the wake of episode `ep` of the wait `subj`: of task `wakeTask`
(`wait:`, the subject, `:` and the episode), whose agent and wait form the subject, of entry 0,
neither news-only nor a resend. -/
def WakeTask (te : Delivery.Event) (subj : String) (ep : Int64) : Prop :=
  te.kind = Delivery.EventTaskReady ∧ te.taskReady.task = "wait:" ++ subj ++ ":" ++ toString ep ∧
    subj = te.taskReady.agent ++ "/" ++ te.taskReady.wait ∧ te.taskReady.entry = 0 ∧
    te.taskReady.newsOnly = false ∧ te.taskReady.resend = false

/-- An entry of a wake's `task_ready` made, or of a Close of a wait as `woken`. -/
def isWakeEntry : Call → Bool
  | .made (.delivery te) => te.kind == Delivery.EventTaskReady
  | .table e => e.kind == "close" && e.close.kind == Sessions.KindWait && e.close.outcome == "woken"
  | _ => false

/-- No entry of a wake or of a Close as `woken` lies strictly between `i'` and `i`. -/
def NoWakeBetween (L : List Call) (i' i : Nat) : Prop :=
  ∀ k x, i' < k → k < i → L[k]? = some x → isWakeEntry x = false

/-- The request made at `i'` is one of the sessions call at `k` before it, with only requests and
table events between them, and `te`'s agent, wait and run are those of a wait of that call's state. -/
def CallMade (L : List Call) (i' : Nat) (te : Delivery.Event) : Prop :=
  ∃ k b ev, k < i' ∧ L[k]? = some (.sessions b ev) ∧
    (∀ m x, k < m → m ≤ i' → L[m]? = some x → x.isMT = true) ∧
    ∃ w ∈ b.waits, w.agent = te.taskReady.agent ∧ w.id = te.taskReady.wait ∧ w.run = te.taskReady.run

/-- What the delivery core's call from `d` on the wake's `task_ready` `te` leaves: where the core is
ready for the task, the place's table holds the entry of each deliver obligation the core owes and has
opened no deliver episode of the task's subject at or above the core's next one, the core owes a
deliver obligation the task carries and the table holds its entry. -/
def RecordAfter (l : SessionsLimits) (d : DeliveryState) (te : Delivery.Event) : Prop :=
  Wake.ReadyForTask d.delivery te.taskReady.agent te.taskReady.task →
  (∀ o ∈ d.delivery.owed, o.kind = Delivery.KindDeliver → Wake.InTable d.table ⟨o.kind, o.subject, o.episode⟩) →
  above d.table.highest
    ⟨Delivery.KindDeliver, Delivery.deliverSubject te.taskReady.agent te.taskReady.task, d.delivery.lastEpisode + 1⟩ =
      true →
  ∃ o ∈ (stepDelivery l.delivery d (deliveryCoreEvent te)).1.delivery.owed, o.kind = Delivery.KindDeliver ∧
    o.carrier = Delivery.deliverSubject te.taskReady.agent te.taskReady.task ∧
    Wake.InTable (stepDelivery l.delivery d (deliveryCoreEvent te)).1.table ⟨o.kind, o.subject, o.episode⟩

/-- `wake_passes`' clause for one log: each Close of an episode of a wait as `woken`, at `i`, has its
own wake's `task_ready` made at `i'` before it, by the sessions call that closed it and for a wait of
that call's state with the wake's agent, wait and run, with no wake or woken Close between; the queue
applies that request at `j` after the Close (as many requests made before `i'` as applied before `j`),
and calls the delivery core on it at once, which leaves the record (`RecordAfter`). -/
def WakeClause (l : SessionsLimits) (L : List Call) : Prop :=
  ∀ i subj ep, WokenAt L i subj ep → ∃ i' te, i' < i ∧ L[i']? = some (.made (.delivery te)) ∧
    WakeTask te subj ep ∧ CallMade L i' te ∧ NoWakeBetween L i' i ∧
    ∃ j d, i < j ∧ L[j]? = some (.applied (.delivery te)) ∧
      (appliedOf (L.take j)).length = (madeOf (L.take i')).length ∧
      L[j + 1]? = some (.delivery d (deliveryCoreEvent te)) ∧ RecordAfter l d te

/-- `wake_passes`, stated for a traced step function: a step it does not refuse has a log that is its
execution and meets `WakeClause`. -/
def WakePassesOf (f : TracedStep) : Prop :=
  ∀ l s e, (f l s e).1 ≠ (s, [overflowEffect l s]) → Replays l s e (f l s e).2 (f l s e).1 ∧ WakeClause l (f l s e).2

/-- `wake_passes`: in a step `StepSessions` does not refuse, the log is the execution, and each Close
of an episode of a wait as `woken` has its own wake, whose `task_ready` the queue applies to the
delivery core, which leaves the task's record in the core and the place's table. -/
def WakePasses : Prop :=
  ∀ l s e, stepSessions l s e ≠ (s, [overflowEffect l s]) →
    Replays l s e (stepSessionsTraced l s e).2 (stepSessions l s e) ∧ WakeClause l (stepSessionsTraced l s e).2

/-- A traced step function whose log, at one step it does not refuse, does not replay to the step
does not meet `wake_passes`. -/
theorem not_wakePasses {f : TracedStep} {l : SessionsLimits} {s : SessionsState} {e : SessionsEvent}
    (hne : (f l s e).1 ≠ (s, [overflowEffect l s])) (h : ¬ Replays l s e (f l s e).2 (f l s e).1) :
    ¬ WakePassesOf f :=
  fun hw => h (hw l s e hne).1

namespace WakeProof

open RoutedProof ReplayProof

/-! ## Lists -/

theorem flatMap_getElem? {α β : Type} (E : α → List β) : ∀ (fx : List α) (k : Nat) (x : β),
    (fx.flatMap E)[k]? = some x → ∃ A f B m, fx = A ++ f :: B ∧ k = (A.flatMap E).length + m ∧ (E f)[m]? = some x
  | [], k, x, h => by simp at h
  | f :: fs, k, x, h => by
    rw [List.flatMap_cons] at h
    by_cases hk : k < (E f).length
    · rw [List.getElem?_append_left hk] at h
      exact ⟨[], f, fs, k, rfl, by simp, h⟩
    · rw [List.getElem?_append_right (by omega)] at h
      obtain ⟨A, g, B, m, h1, h2, h3⟩ := flatMap_getElem? E fs _ x h
      exact ⟨f :: A, g, B, m, by rw [h1]; rfl, by simp only [List.flatMap_cons, List.length_append]; omega, h3⟩

theorem lt_of_getElem? {L : List Call} {i : Nat} {x : Call} (h : L[i]? = some x) : i < L.length := by
  rcases Nat.lt_or_ge i L.length with hc | hc
  · exact hc
  · rw [List.getElem?_eq_none hc] at h; cases h

/-- The made request at `i'` is the `k`-th of the log, `k` the requests made before it. -/
theorem madeOf_at {L : List Call} {i' : Nat} {q : Request} (h : L[i']? = some (.made q)) :
    (madeOf L)[(madeOf (L.take i')).length]? = some q := by
  have hi := lt_of_getElem? h
  have hx : L[i'] = .made q := by
    rw [List.getElem?_eq_getElem hi] at h; exact Option.some.inj h
  have hm : madeOf L = madeOf (L.take i') ++ q :: madeOf (L.drop (i' + 1)) := by
    conv => lhs; rw [← List.take_append_drop i' L, List.drop_eq_getElem_cons hi, hx]
    simp [madeOf, Call.made?, List.filterMap_append]
  rw [hm, List.getElem?_append_right (Nat.le_refl _), Nat.sub_self]
  rfl

/-- The `k`-th request applied, `k` below the count, is applied at some `j` with `k` applied before. -/
theorem appliedOf_at : ∀ (L : List Call) (k : Nat) (q : Request), (appliedOf L)[k]? = some q →
    ∃ j, L[j]? = some (.applied q) ∧ (appliedOf (L.take j)).length = k
  | [], k, q, h => by simp [appliedOf] at h
  | x :: L, k, q, h => by
    cases x with
    | applied r =>
      cases k with
      | zero =>
        simp only [appliedOf, List.filterMap_cons, Call.applied?, List.getElem?_cons_zero, Option.some.injEq] at h
        exact ⟨0, by simp [h], by simp [appliedOf]⟩
      | succ k =>
        simp only [appliedOf, List.filterMap_cons, Call.applied?, List.getElem?_cons_succ] at h
        obtain ⟨j, hj, hc⟩ := appliedOf_at L k q h
        exact ⟨j + 1, by simpa using hj, by simpa [appliedOf, Call.applied?] using hc⟩
    | made r =>
      obtain ⟨j, hj, hc⟩ := appliedOf_at L k q h
      exact ⟨j + 1, by simpa using hj, hc⟩
    | sessions b e =>
      obtain ⟨j, hj, hc⟩ := appliedOf_at L k q h
      exact ⟨j + 1, by simpa using hj, hc⟩
    | delivery b e =>
      obtain ⟨j, hj, hc⟩ := appliedOf_at L k q h
      exact ⟨j + 1, by simpa using hj, hc⟩
    | table e =>
      obtain ⟨j, hj, hc⟩ := appliedOf_at L k q h
      exact ⟨j + 1, by simpa using hj, hc⟩
    | check a r w =>
      obtain ⟨j, hj, hc⟩ := appliedOf_at L k q h
      exact ⟨j + 1, by simpa using hj, hc⟩

/-! ## A sessions call's block: each woken Close right after its wake -/

theorem deliveryRequest_wake {at_ : Time} {y : Sessions.Effect} (hy : y.kind = Sessions.EffectWake) :
    ∃ te, deliveryRequest at_ y = some te ∧ te.kind = Delivery.EventTaskReady ∧ te.taskReady.task = y.wake.task ∧
      te.taskReady.agent = y.wake.agent ∧ te.taskReady.wait = y.wake.wait ∧ te.taskReady.entry = 0 ∧
      te.taskReady.newsOnly = false ∧ te.taskReady.resend = false ∧ te.taskReady.run = y.wake.run := by
  unfold deliveryRequest
  simp only [hy, ↓reduceIte]
  exact ⟨_, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl, rfl⟩

theorem deliveryRequest_taskReady {at_ : Time} {g : Sessions.Effect} {d : Delivery.Event}
    (h : deliveryRequest at_ g = some d) (hd : d.kind = Delivery.EventTaskReady) : g.kind = Sessions.EffectWake := by
  unfold deliveryRequest at h
  repeat' split at h
  all_goals first
    | (cases h; simp_all [Delivery.EventUp, Delivery.EventDown, Delivery.EventFacts, Delivery.EventNoticeReady,
        Delivery.EventTaskReady]; done)
    | (cases h; assumption)
    | cases h

theorem closeEvent_ne_open (tm a : Time) (c : Core.Close) (o : Core.Open) : closeEvent tm c ≠ openEvent a o := by
  intro h; have := congrArg TableEvent.kind h; simp [closeEvent, openEvent] at this

theorem closeEvent_ne_moot (tm a : Time) (c : Core.Close) (m : Core.Moot) : closeEvent tm c ≠ mootEvent a m := by
  intro h; have := congrArg TableEvent.kind h; simp [closeEvent, mootEvent] at this

theorem close_of_entry {at_ : Time} {f : Sessions.Effect} {tm : Time} {c : Core.Close}
    (h : Call.table (closeEvent tm c) ∈ sessionsEntries at_ f) : f.kind = Sessions.EffectClose ∧ f.close = c := by
  unfold sessionsEntries at h
  split at h
  · simp only [List.mem_singleton, Call.table.injEq] at h
    exact absurd h (closeEvent_ne_open _ _ _ _)
  · split at h
    · rename_i _ hk
      simp only [List.mem_singleton, Call.table.injEq] at h
      exact ⟨hk, (congrArg TableEvent.close h).symm⟩
    · split at h
      · simp only [List.mem_singleton, Call.table.injEq] at h
        exact absurd h (closeEvent_ne_moot _ _ _ _)
      · split at h <;> simp at h

/-- An effect that is neither a wake nor a Close as `woken` gives no entry of either. -/
theorem entries_quiet (at_ : Time) (g : Sessions.Effect) (hg : Wake.wakeOrWoken g = false) :
    ∀ x ∈ sessionsEntries at_ g, isWakeEntry x = false := by
  have hw : g.kind ≠ Sessions.EffectWake := by
    intro h; simp [Wake.wakeOrWoken, h] at hg
  unfold sessionsEntries
  split
  · simp [isWakeEntry, openEvent]
  · split
    · rename_i _ hk
      have : g.close.outcome ≠ "woken" := by
        intro ho; simp [Wake.wakeOrWoken, hk, ho] at hg
      simp [isWakeEntry, closeEvent, this]
    · split
      · simp [isWakeEntry, mootEvent]
      · cases hd : deliveryRequest at_ g with
        | none => simp
        | some d =>
          simp only [List.mem_singleton, forall_eq, isWakeEntry, beq_eq_false_iff_ne, ne_eq]
          exact fun h => hw (deliveryRequest_taskReady hd h)

theorem woken_isWake {L : List Call} {i : Nat} {subj : String} {ep : Int64} {x : Call} (hw : WokenAt L i subj ep)
    (hx : L[i]? = some x) : isWakeEntry x = true := by
  obtain ⟨t, h⟩ := hw
  rw [hx] at h
  cases h
  simp [isWakeEntry, closeEvent]

/-- In the entries of effects whose wakes and Closes as `woken` come in pairs, and whose wakes name
waits of `b`, each Close as `woken` comes after its wake's `task_ready`, for a wait of `b` with its
agent, wait and run, with no wake or woken Close between them. -/
theorem block_wakes (at_ : Time) (b : Sessions.State) (fx : List Sessions.Effect)
    (hadj : Wake.WakeFirst (fx.filter Wake.wakeOrWoken)) (hrun : Wake.WakesStored b fx) :
    ∀ k subj ep, WokenAt (fx.flatMap (sessionsEntries at_)) k subj ep →
      ∃ k' te, k' < k ∧ (fx.flatMap (sessionsEntries at_))[k']? = some (.made (.delivery te)) ∧
        WakeTask te subj ep ∧
        (∃ w ∈ b.waits, w.agent = te.taskReady.agent ∧ w.id = te.taskReady.wait ∧ w.run = te.taskReady.run) ∧
        NoWakeBetween (fx.flatMap (sessionsEntries at_)) k' k := by
  intro k subj ep ⟨tm, hw⟩
  obtain ⟨A, f, B, m, hfx, hk, hm⟩ := flatMap_getElem? (sessionsEntries at_) fx k _ hw
  obtain ⟨hfk, hfc⟩ := close_of_entry (List.mem_of_getElem? hm)
  have hwf : Wake.WokenClose f := ⟨hfk, by rw [hfc], by rw [hfc]⟩
  have hEf : sessionsEntries at_ f = [.table (closeEvent at_ f.close)] := by
    unfold sessionsEntries
    rw [ite_eq_right (by rw [hfk]; decide), ite_eq_left hfk]
  rw [hEf] at hm
  have hm0 : m = 0 := by
    rcases m with _ | m
    · rfl
    · simp at hm
  subst hm0
  have hpf : Wake.wakeOrWoken f = true := by simp [Wake.wakeOrWoken, hwf.1, hwf.2.2]
  have hff : fx.filter Wake.wakeOrWoken = A.filter Wake.wakeOrWoken ++ f :: B.filter Wake.wakeOrWoken := by
    rw [hfx, List.filter_append, List.filter_cons_of_pos hpf]
  obtain ⟨A0, y, hA0, hyf⟩ := hadj _ f _ hff hwf
  obtain ⟨A', A'', hAs, -, hA''⟩ := List.filter_eq_append_iff.1 hA0
  obtain ⟨l1, l2, hA''s, -, -, hl2⟩ := List.filter_eq_cons_iff.1 hA''
  have hA : A = (A' ++ l1) ++ y :: l2 := by rw [hAs, hA''s, List.append_assoc]
  have hq2 : ∀ g ∈ l2, Wake.wakeOrWoken g = false := by
    intro g hg
    have := List.filter_eq_nil_iff.1 hl2 g hg
    simpa using this
  obtain ⟨te, hte, htk, htask, hag, hwt, hent, hno, hre, hrn⟩ := deliveryRequest_wake (at_ := at_) hyf.1
  have hyx : y ∈ fx := by rw [hfx, hA]; simp
  obtain ⟨w0, hw0, hwa, hwi, hwr⟩ := hrun y hyx hyf.1
  have hEy : sessionsEntries at_ y = [.made (.delivery te)] := by
    unfold sessionsEntries
    rw [ite_eq_right (by rw [hyf.1]; decide), ite_eq_right (by rw [hyf.1]; decide),
      ite_eq_right (by rw [hyf.1]; decide), hte]
  have hX : fx.flatMap (sessionsEntries at_) =
      ((A' ++ l1).flatMap (sessionsEntries at_) ++ [.made (.delivery te)]) ++
        (l2.flatMap (sessionsEntries at_) ++ .table (closeEvent at_ f.close) :: B.flatMap (sessionsEntries at_)) := by
    rw [hfx, hA]
    simp [List.flatMap_append, hEy, hEf]
  have hk' : k = ((A' ++ l1).flatMap (sessionsEntries at_)).length + 1 + (l2.flatMap (sessionsEntries at_)).length := by
    rw [hk, hA]; simp [List.flatMap_append, hEy]; omega
  refine ⟨((A' ++ l1).flatMap (sessionsEntries at_)).length, te, by omega, ?_, ?_,
    ⟨w0, hw0, hwa.trans hag.symm, hwi.trans hwt.symm, hwr.trans hrn.symm⟩, ?_⟩
  · rw [hX, List.getElem?_append_left (by simp), List.getElem?_append_right (Nat.le_refl _)]
    simp
  · obtain ⟨-, hyt, hys⟩ := hyf
    rw [hfc] at hyt hys
    exact ⟨htk, by rw [htask]; exact hyt, by rw [hag, hwt]; exact hys, hent, hno, hre⟩
  · intro n x h1 h2 hx
    rw [hX, List.getElem?_append_right (by simp only [List.length_append, List.length_singleton]; omega),
      List.getElem?_append_left (by simp only [List.length_append, List.length_singleton]; omega)] at hx
    obtain ⟨g, hg, hgx⟩ := List.mem_flatMap.1 (List.mem_of_getElem? hx)
    exact entries_quiet at_ g (hq2 g hg) x hgx

/-! ## The invariant of the routing -/

/-- What the routing keeps: what was made is what was applied and what waits, and each Close as
`woken` in the log has its wake's `task_ready` made before it, with no wake between, and that request
applied after it and its call made at once, or not applied yet. -/
structure WI (l : SessionsLimits) (t : Traced) : Prop where
  inv : RoutedProof.Inv l t
  wake : ∀ i subj ep, WokenAt t.log i subj ep → ∃ i' te, i' < i ∧ t.log[i']? = some (.made (.delivery te)) ∧
    WakeTask te subj ep ∧ CallMade t.log i' te ∧ NoWakeBetween t.log i' i ∧
    ((∃ j d, i < j ∧ t.log[j]? = some (.applied (.delivery te)) ∧
        (appliedOf (t.log.take j)).length = (madeOf (t.log.take i')).length ∧
        t.log[j + 1]? = some (.delivery d (deliveryCoreEvent te))) ∨
      (appliedOf t.log).length ≤ (madeOf (t.log.take i')).length)

theorem getElem?_of_prefix {L M : List Call} {i : Nat} {x : Call} (h : L[i]? = some x) : (L ++ M)[i]? = some x := by
  have hi : i < L.length := by
    rcases Nat.lt_or_ge i L.length with hc | hc
    · exact hc
    · rw [List.getElem?_eq_none hc] at h; cases h
  rw [List.getElem?_append_left hi]; exact h

theorem CallMade.append {L M : List Call} {i' : Nat} {te : Delivery.Event} (h : CallMade L i' te)
    (hi : i' < L.length) : CallMade (L ++ M) i' te := by
  obtain ⟨k, b, ev, hk, hL, hmt, hw⟩ := h
  refine ⟨k, b, ev, hk, getElem?_of_prefix hL, fun m x h1 h2 hx => ?_, hw⟩
  rw [List.getElem?_append_left (by omega)] at hx
  exact hmt m x h1 h2 hx

/-- A log extended by entries that apply nothing: what the old log held stays; a new Close as
`woken` that `hM` pairs with its wake inside the new entries is not applied yet. -/
theorem WI.extend {l : SessionsLimits} {t t' : Traced} {M : List Call} (hi : WI l t) (hinv : RoutedProof.Inv l t')
    (hlog : t'.log = t.log ++ M) (happ : appliedOf t'.log = appliedOf t.log)
    (hM : ∀ i subj ep, t.log.length ≤ i → WokenAt t'.log i subj ep → ∃ i' te, t.log.length ≤ i' ∧ i' < i ∧
      t'.log[i']? = some (.made (.delivery te)) ∧ WakeTask te subj ep ∧ CallMade t'.log i' te ∧
      NoWakeBetween t'.log i' i) : WI l t' := by
  refine ⟨hinv, fun i subj ep hw => ?_⟩
  rcases Nat.lt_or_ge i t.log.length with hlt | hge
  · have hw' : WokenAt t.log i subj ep := by
      obtain ⟨tm, h⟩ := hw
      rw [hlog, List.getElem?_append_left hlt] at h
      exact ⟨tm, h⟩
    obtain ⟨i', te, hi'i, hi', hwt, hcm, hnb, hst⟩ := hi.wake i subj ep hw'
    refine ⟨i', te, hi'i, by rw [hlog]; exact getElem?_of_prefix hi', hwt,
      by rw [hlog]; exact CallMade.append hcm (by omega), ?_, ?_⟩
    · intro k x h1 h2 hx
      rw [hlog, List.getElem?_append_left (by omega)] at hx
      exact hnb k x h1 h2 hx
    · have htk : t'.log.take i' = t.log.take i' := by
        rw [hlog, List.take_append_of_le_length (by omega)]
      rw [htk, happ]
      rcases hst with ⟨j, d, hij, hj, hc, hj1⟩ | hna
      · refine Or.inl ⟨j, d, hij, by rw [hlog]; exact getElem?_of_prefix hj, ?_, by rw [hlog]; exact getElem?_of_prefix hj1⟩
        rw [hlog, List.take_append_of_le_length (Nat.le_of_lt (lt_of_getElem? hj))]
        exact hc
      · exact Or.inr hna
  · obtain ⟨i', te, hli', hi'i, hi', hwt, hcm, hnb⟩ := hM i subj ep hge hw
    refine ⟨i', te, hi'i, hi', hwt, hcm, hnb, Or.inr ?_⟩
    rw [happ]
    have h1 : (appliedOf t.log).length ≤ (madeOf t.log).length := by
      rw [hi.inv.qi]; simp
    have h2 : (madeOf t.log).length ≤ (madeOf (t'.log.take i')).length := by
      rw [hlog, List.take_append, List.take_of_length_le (by omega)]
      simp [madeOf, List.filterMap_append]
    omega

/-- A call block whose entries hold no Close as `woken`. -/
theorem quiet_block {L X : List Call} {h : Call} (hh : ∀ e, h ≠ .table e ∨ e.kind ≠ "close")
    (hX : ∀ x ∈ X, ∀ e, x ≠ .table e) :
    ∀ i subj ep, L.length ≤ i → ¬ WokenAt (L ++ h :: X) i subj ep := by
  intro i subj ep hle ⟨tm, hw⟩
  rw [List.getElem?_append_right hle] at hw
  rcases hk : i - L.length with _ | k
  · rw [hk] at hw
    simp only [List.getElem?_cons_zero, Option.some.injEq] at hw
    rcases hh _ with h1 | h1
    · exact h1 hw
    · exact h1 rfl
  · rw [hk, List.getElem?_cons_succ] at hw
    exact hX _ (List.mem_of_getElem? hw) _ rfl

theorem made_of_mem {X : List Call} (hX : ∀ x ∈ X, ∃ r, x = .made r) : ∀ x ∈ X, ∀ e, x ≠ .table e := by
  intro x hx e he
  obtain ⟨r, rfl⟩ := hX x hx
  cases he

theorem made_deliveryEntries (at_ : Time) (x : DeliveryEffect) : ∀ y ∈ deliveryEntries at_ x, ∃ r, y = .made r := by
  unfold deliveryEntries
  cases placeRequest at_ x <;> simp

theorem made_checkEntries (at_ : Time) (h : TableEffect) : ∀ y ∈ checkEntries at_ h, ∃ r, y = .made r := by
  unfold checkEntries; split <;> simp

theorem made_pointEntries (at_ : Time) (g : TableEffect) : ∀ y ∈ pointEntries at_ g, ∃ r, y = .made r := by
  unfold pointEntries
  repeat' split
  all_goals simp

theorem made_flatMap {α : Type} {E : α → List Call} (h : ∀ a, ∀ y ∈ E a, ∃ r, y = .made r) (xs : List α) :
    ∀ y ∈ xs.flatMap E, ∃ r, y = .made r := by
  intro y hy
  obtain ⟨a, -, ha⟩ := List.mem_flatMap.1 hy
  exact h a y ha

/-- A sessions call block: each new Close as `woken` right after its wake, inside the block, made by
the call for a wait of its state. -/
theorem sessions_block (L : List Call) (l : Sessions.Limits) (b : Sessions.State) (ev : Sessions.Event) :
    let X := (Sessions.step l b ev).2.flatMap (sessionsEntries (Sessions.step l b ev).1.now)
    ∀ i subj ep, L.length ≤ i → WokenAt (L ++ .sessions b ev :: X) i subj ep → ∃ i' te, L.length ≤ i' ∧ i' < i ∧
      (L ++ .sessions b ev :: X)[i']? = some (.made (.delivery te)) ∧ WakeTask te subj ep ∧
      CallMade (L ++ .sessions b ev :: X) i' te ∧ NoWakeBetween (L ++ .sessions b ev :: X) i' i := by
  intro X i subj ep hle ⟨tm, hw⟩
  rw [List.getElem?_append_right hle] at hw
  rcases hk : i - L.length with _ | k
  · rw [hk] at hw; simp at hw
  · rw [hk, List.getElem?_cons_succ] at hw
    obtain ⟨k', te, hk'k, hk', hwt, hwb, hnb⟩ :=
      block_wakes _ b _ (Wake.wake_first l b ev) (Wake.wake_run l b ev) k subj ep ⟨tm, hw⟩
    have hXmt : ∀ x ∈ X, x.isMT = true := mt_flatMap (mt_sessionsEntries _) _
    refine ⟨L.length + 1 + k', te, by omega, by omega, ?_, hwt, ⟨L.length, b, ev, by omega, ?_, ?_, hwb⟩, ?_⟩
    · rw [List.getElem?_append_right (by omega), show L.length + 1 + k' - L.length = k' + 1 by omega,
        List.getElem?_cons_succ]
      exact hk'
    · rw [List.getElem?_append_right (Nat.le_refl _), Nat.sub_self]; rfl
    · intro m x h1 h2 hx
      rw [List.getElem?_append_right (by omega), show m - L.length = (m - L.length - 1) + 1 by omega,
        List.getElem?_cons_succ] at hx
      exact hXmt x (List.mem_of_getElem? hx)
    · intro n x h1 h2 hx
      rw [List.getElem?_append_right (by omega), show n - L.length = (n - L.length - 1) + 1 by omega,
        List.getElem?_cons_succ] at hx
      exact hnb (n - L.length - 1) x (by omega) (by omega) hx

theorem WI.seg_quiet {l : SessionsLimits} {t t' : Traced} {h : Call} {X : List Call} (hi : WI l t)
    (hinv : RoutedProof.Inv l t')
    (hs : Seg t t' h X) (ha : h.applied? = none) (hXmt : ∀ x ∈ X, x.isMT = true)
    (hh : ∀ e, h ≠ .table e ∨ e.kind ≠ "close") (hX : ∀ x ∈ X, ∀ e, x ≠ .table e) : WI l t' :=
  hi.extend hinv hs.log (by rw [hs.log, appliedOf_cons_call ha hXmt]) fun i subj ep hle hw => by
    rw [hs.log] at hw
    exact absurd hw (quiet_block hh hX i subj ep hle)

theorem WI.sessions {l : SessionsLimits} {t : Traced} (hi : WI l t) (e : Sessions.Event) :
    WI l (t.sessions Rules.exact l e) := by
  have hs := seg_sessions l t e
  refine hi.extend (hi.inv.sessions e) hs.log
    (by rw [hs.log, appliedOf_cons_call rfl (mt_flatMap (mt_sessionsEntries _) _)]) fun i subj ep hle hw => ?_
  rw [hs.log] at hw ⊢
  exact sessions_block t.log l.sessions t.c.s.sessions e i subj ep hle hw

theorem WI.delivery {l : SessionsLimits} {t : Traced} (hi : WI l t) (e : DeliveryEvent) :
    WI l (t.delivery Rules.exact l e) :=
  hi.seg_quiet (hi.inv.delivery e) (seg_delivery l t e) rfl (mt_flatMap (mt_deliveryEntries _) _)
    (fun _ => Or.inl (by intro h; cases h)) (made_of_mem (made_flatMap (made_deliveryEntries _) _))

theorem WI.tell {l : SessionsLimits} {t : Traced} (hi : WI l t) (at_ : Time) (ref : ID) (who to : String) :
    WI l (t.apply Rules.exact l (.tell at_ ref who to)) :=
  hi.seg_quiet (hi.inv.apply _) (seg_tell l t at_ ref who to) rfl (mt_flatMap (mt_deliveryEntries _) _)
    (fun _ => Or.inl (by intro h; cases h)) (made_of_mem (made_flatMap (made_deliveryEntries _) _))

theorem WI.ownerCheck {l : SessionsLimits} {t : Traced} (hi : WI l t) (at_ : Time) (ref : ID) :
    WI l (Traced.ownerCheck Rules.exact l t at_ ref) :=
  hi.seg_quiet (hi.inv.ownerCheck at_ ref) (seg_ownerCheck l t at_ ref) rfl (mt_flatMap (mt_checkEntries _) _)
    (fun _ => Or.inl (by intro h; cases h)) (made_of_mem (made_flatMap (made_checkEntries _) _))

theorem WI.apply {l : SessionsLimits} {t : Traced} (hi : WI l t) (r : Request) : WI l (t.apply Rules.exact l r) := by
  cases r with
  | sessions e => exact hi.sessions e
  | delivery e => exact hi.delivery (deliveryCoreEvent e)
  | tell at_ ref who to => exact hi.tell at_ ref who to

/-- Taking `r` from the queue and applying it: a Close whose wake's `task_ready` is the request at
the head is served by the `applied` entry and the call that follows it. -/
theorem WI.pop {l : SessionsLimits} {t : Traced} {r : Request} {rs : List Request} (hi : WI l t)
    (hq : t.c.queue = r :: rs) :
    WI l (Traced.apply Rules.exact l ⟨{ t.c with queue := rs }, t.log ++ [.applied r]⟩ r) := by
  let t1 : Traced := ⟨{ t.c with queue := rs }, t.log ++ [.applied r]⟩
  have hinv1 : RoutedProof.Inv l t1 := hi.inv.pop hq
  have hqi := hi.inv.qi
  rw [hq] at hqi
  have ha1 : appliedOf t1.log = appliedOf t.log ++ [r] := by
    show appliedOf (t.log ++ [.applied r]) = _
    simp [appliedOf, List.filterMap_append, Call.applied?]
  have hm1 : madeOf t1.log = madeOf t.log := by
    show madeOf (t.log ++ [.applied r]) = _
    simp [madeOf, List.filterMap_append, Call.made?]
  -- the call block of `r`, after `applied r`
  have hblock : ∃ h X, (t1.apply Rules.exact l r).log = t1.log ++ h :: X ∧
      appliedOf (t1.apply Rules.exact l r).log = appliedOf t1.log ∧
      (∀ te, r = .delivery te → h = .delivery t.c.s.delivery (deliveryCoreEvent te)) ∧
      (∀ i subj ep, t1.log.length ≤ i → WokenAt (t1.log ++ h :: X) i subj ep → ∃ i' te, t1.log.length ≤ i' ∧
        i' < i ∧ (t1.log ++ h :: X)[i']? = some (.made (.delivery te)) ∧ WakeTask te subj ep ∧
        CallMade (t1.log ++ h :: X) i' te ∧ NoWakeBetween (t1.log ++ h :: X) i' i) := by
    cases r with
    | sessions e =>
      have hs := seg_sessions l t1 e
      have hap : t1.apply Rules.exact l (.sessions e) = t1.sessions Rules.exact l e := rfl
      rw [hap]
      exact ⟨_, _, hs.log, by rw [hs.log, appliedOf_cons_call rfl (mt_flatMap (mt_sessionsEntries _) _)],
        (fun te h => by cases h), sessions_block t1.log l.sessions t1.c.s.sessions e⟩
    | delivery e =>
      have hs := seg_delivery l t1 (deliveryCoreEvent e)
      have hap : t1.apply Rules.exact l (.delivery e) = t1.delivery Rules.exact l (deliveryCoreEvent e) := rfl
      rw [hap]
      refine ⟨_, _, hs.log, by rw [hs.log, appliedOf_cons_call rfl (mt_flatMap (mt_deliveryEntries _) _)],
        (fun te h => by cases h; rfl), fun i subj ep hle hw => absurd hw (quiet_block ?_ ?_ i subj ep hle)⟩
      · exact fun _ => Or.inl (by intro h; cases h)
      · exact made_of_mem (made_flatMap (made_deliveryEntries _) _)
    | tell at_ ref who to =>
      have hs := seg_tell l t1 at_ ref who to
      refine ⟨_, _, hs.log, by rw [hs.log, appliedOf_cons_call rfl (mt_flatMap (mt_deliveryEntries _) _)],
        (fun te h => by cases h), fun i subj ep hle hw => absurd hw (quiet_block ?_ ?_ i subj ep hle)⟩
      · exact fun _ => Or.inl (by intro h; cases h)
      · exact made_of_mem (made_flatMap (made_deliveryEntries _) _)
  obtain ⟨h, X, hlog, happ, hcall, hnew⟩ := hblock
  have hlog' : (t1.apply Rules.exact l r).log = t.log ++ (.applied r :: h :: X) := by
    rw [hlog]; simp [t1]
  refine ⟨hinv1.apply r, fun i subj ep hw => ?_⟩
  rcases Nat.lt_or_ge i t.log.length with hlt | hge
  · have hw' : WokenAt t.log i subj ep := by
      obtain ⟨tm, hh⟩ := hw
      rw [hlog', List.getElem?_append_left hlt] at hh
      exact ⟨tm, hh⟩
    obtain ⟨i', te, hi'i, hi', hwt, hcm, hnb, hst⟩ := hi.wake i subj ep hw'
    have hi'lt : i' < t.log.length := by omega
    refine ⟨i', te, hi'i, by rw [hlog']; exact getElem?_of_prefix hi', hwt,
      by rw [hlog']; exact CallMade.append hcm hi'lt, ?_, ?_⟩
    · intro k x h1 h2 hx
      rw [hlog', List.getElem?_append_left (by omega)] at hx
      exact hnb k x h1 h2 hx
    · have htk : (t1.apply Rules.exact l r).log.take i' = t.log.take i' := by
        rw [hlog', List.take_append_of_le_length (by omega)]
      rw [htk]
      rcases hst with ⟨j, d, hij, hj, hc, hj1⟩ | hna
      · refine Or.inl ⟨j, d, hij, by rw [hlog']; exact getElem?_of_prefix hj, ?_,
          by rw [hlog']; exact getElem?_of_prefix hj1⟩
        rw [hlog', List.take_append_of_le_length (Nat.le_of_lt (lt_of_getElem? hj))]
        exact hc
      · rcases Nat.lt_or_ge (appliedOf t.log).length (madeOf (t.log.take i')).length with hk | hk
        · refine Or.inr ?_
          rw [happ, ha1]
          simp only [List.length_append, List.length_singleton]
          omega
        · -- the request made at `i'` is the head `r`
          have hkeq : (madeOf (t.log.take i')).length = (appliedOf t.log).length := by omega
          have hmk := madeOf_at hi'
          rw [hkeq, hqi, List.getElem?_append_right (Nat.le_refl _), Nat.sub_self, List.getElem?_cons_zero,
            Option.some.injEq] at hmk
          subst hmk
          refine Or.inl ⟨t.log.length, t.c.s.delivery, hlt, ?_, ?_, ?_⟩
          · rw [hlog', List.getElem?_append_right (Nat.le_refl _), Nat.sub_self]; rfl
          · rw [hlog', List.take_left, hkeq]
          · rw [hlog', List.getElem?_append_right (by omega), show t.log.length + 1 - t.log.length = 1 by omega,
              hcall te rfl]
            rfl
  · rcases Nat.eq_or_lt_of_le hge with heq | hgt
    · exfalso
      obtain ⟨tm, hh⟩ := hw
      rw [hlog', ← heq, List.getElem?_append_right (Nat.le_refl _), Nat.sub_self] at hh
      simp at hh
    · have hw1 : WokenAt (t1.log ++ h :: X) i subj ep := by rw [← hlog]; exact hw
      have hle : t1.log.length ≤ i := by simp [t1]; omega
      obtain ⟨i', te, hli', hi'i, hi', hwt, hcm, hnb⟩ := hnew i subj ep hle hw1
      refine ⟨i', te, hi'i, by rw [hlog]; exact hi', hwt, by rw [hlog]; exact hcm, by rw [hlog]; exact hnb, Or.inr ?_⟩
      rw [happ, ha1]
      have h1 : (madeOf t.log).length ≤ (madeOf ((t1.apply Rules.exact l r).log.take i')).length := by
        rw [hlog, List.take_append, List.take_of_length_le hli']
        have : madeOf t1.log = madeOf t.log := hm1
        simp only [madeOf, List.filterMap_append, List.length_append] at this ⊢
        rw [this]
        omega
      have h2 : (appliedOf t.log).length + 1 ≤ (madeOf t.log).length := by
        rw [hqi]; simp
      calc (appliedOf t.log ++ [r]).length = (appliedOf t.log).length + 1 := by simp
        _ ≤ _ := h2
        _ ≤ _ := h1

theorem WI.drain {l : SessionsLimits} : ∀ (n : Nat) {t : Traced}, WI l t → WI l (Traced.drain Rules.exact l n t).1
  | 0, t, hi => by
    unfold Traced.drain
    cases t.c.queue <;> exact hi
  | n + 1, t, hi => by
    unfold Traced.drain
    cases hq : t.c.queue with
    | nil => exact hi
    | cons r rs =>
      dsimp only
      exact WI.drain n (hi.pop hq)

theorem WI.checksThen {l : SessionsLimits} : ∀ (ks : List (Time × ID)) {t : Traced} (f : Nat), WI l t →
    WI l (Traced.checksThen Rules.exact l ks t f).1
  | [], _, _, hi => hi
  | (at_, ref) :: ks, t, f, hi => by
    unfold Traced.checksThen
    have hd := WI.drain (l := l) f (hi.ownerCheck at_ ref)
    generalize Traced.drain Rules.exact l f (Traced.ownerCheck Rules.exact l t at_ ref) = p at hd
    obtain ⟨t', o⟩ := p
    cases o with
    | none => exact hd
    | some f' => exact WI.checksThen ks f' hd

theorem WI.start (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) :
    WI l (Traced.start Rules.exact l s e).1 := by
  have h0 : WI l ⟨⟨s, [], []⟩, []⟩ :=
    ⟨⟨rfl, CallsMake.nil l⟩, fun i subj ep hw => by obtain ⟨_, h⟩ := hw; simp at h⟩
  unfold Traced.start
  split
  · exact h0.sessions e.sessions
  · split
    · exact h0.delivery (deliveryCoreEvent e.delivery)
    · split
      · split
        · rename_i hp
          refine h0.seg_quiet (h0.inv.seg (seg_point l _ _) (mt_flatMap (mt_pointEntries _) _) rfl rfl trivial
            (fun h => absurd rfl h)) (seg_point l _ _) rfl (mt_flatMap (mt_pointEntries _) _) ?_
            (made_of_mem (made_flatMap (made_pointEntries _) _))
          intro ev
          by_cases h : Call.table e.point = Call.table ev
          · cases h
            exact Or.inr (by rw [hp]; decide)
          · exact Or.inl h
        · split <;> exact h0
      · exact h0

/-- At the end of an accepted step, with no request waiting, each Close is served. -/
theorem WI.served {l : SessionsLimits} {t : Traced} (hi : WI l t) (hq : t.c.queue = []) : WakeClause l t.log := by
  intro i subj ep hw
  obtain ⟨i', te, hi'i, hi', hwt, hcm, hnb, hst⟩ := hi.wake i subj ep hw
  refine ⟨i', te, hi'i, hi', hwt, hcm, hnb, ?_⟩
  rcases hst with ⟨j, d, hij, hj, hc, hj1⟩ | hna
  · exact ⟨j, d, hij, hj, hc, hj1, fun hr hh hf => Wake.place_records l.delivery d te hwt.1 hwt.2.2.2.1
      hwt.2.2.2.2.1 hwt.2.2.2.2.2 hr hh hf⟩
  · exfalso
    have hqi := hi.inv.qi
    rw [hq, List.append_nil] at hqi
    have hmk := madeOf_at hi'
    have : (madeOf (t.log.take i')).length < (madeOf t.log).length := by
      rcases Nat.lt_or_ge (madeOf (t.log.take i')).length (madeOf t.log).length with h | h
      · exact h
      · rw [List.getElem?_eq_none h] at hmk; cases hmk
    rw [hqi] at this
    omega

end WakeProof

open WakeProof RoutedProof ReplayProof in
theorem wake_passes_of : WakePassesOf stepSessionsTraced := by
  intro l s e hne
  refine ⟨?_, ?_⟩
  · rcases stepSessionsTraced_replays l s e with h | ⟨h, -⟩
    · rw [stepSessionsTraced_eq]; exact h
    · rw [stepSessionsTraced_eq] at hne; exact absurd h hne
  · have hi := WI.start l s e
    have hq0 := drain_queue l (l.fuel s) (Traced.start Rules.exact l s e).1
    have hd := WI.drain (l.fuel s) hi
    unfold stepSessionsTraced stepSessionsTracedBy at hne ⊢
    generalize Traced.start Rules.exact l s e = p at hi hq0 hd hne ⊢
    obtain ⟨t, checks⟩ := p
    dsimp only at hi hq0 hd hne ⊢
    generalize Traced.drain Rules.exact l (l.fuel s) t = q at hq0 hd hne ⊢
    obtain ⟨t', o⟩ := q
    cases o with
    | none => exact absurd rfl hne
    | some f =>
      dsimp only at hne ⊢
      have hc := WI.checksThen (l := l) checks f hd
      have hcq := checksThen_queue l checks t' f
      generalize Traced.checksThen Rules.exact l checks t' f = q at hc hcq hne ⊢
      obtain ⟨t'', o'⟩ := q
      cases o' with
      | none => exact absurd rfl hne
      | some f' => exact hc.served (hcq f' (hq0 f rfl) rfl)

/-- `wake_passes`. -/
theorem wake_passes : WakePasses := by
  intro l s e hne
  rw [← stepSessionsTraced_eq] at hne ⊢
  exact wake_passes_of l s e hne

/-- info: 'Daemon.wake_passes' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wake_passes

/-! ## The record at the end of the step

No unconditional final-state claim holds: a later call of the same step may end the obligation with
its own cause (a Moot of the agent's obligations when its facts block it, a Close of a turn's
outcome). `wake_record_final` takes that as an explicit hypothesis over the replay of the log
(`KeepsRecord`): every replay step after the wake's delivery call keeps each deliver obligation the
task carries, and its table entry. -/

/-- The replay step from `m` to `m'` keeps each deliver obligation the task `X` carries whose entry
the place's table holds, and that entry. -/
def KeepsStep (X : String) (m m' : Replay) : Prop :=
  ∀ o ∈ m.c.s.delivery.delivery.owed, o.kind = Delivery.KindDeliver → o.carrier = X →
    Wake.InTable m.c.s.delivery.table ⟨o.kind, o.subject, o.episode⟩ →
    o ∈ m'.c.s.delivery.delivery.owed ∧ Wake.InTable m'.c.s.delivery.table ⟨o.kind, o.subject, o.episode⟩

instance (X : String) (m m' : Replay) : Decidable (KeepsStep X m m') := by
  unfold KeepsStep Wake.InTable; infer_instance

/-- Every replay step of `xs` from `m` keeps the task `X`'s record. -/
def KeepsFrom (l : SessionsLimits) (X : String) : Replay → List Call → Prop
  | _, [] => True
  | m, x :: xs => match Replay.step l m x with
    | none => True
    | some m' => KeepsStep X m m' ∧ KeepsFrom l X m' xs

instance KeepsFrom.dec (l : SessionsLimits) (X : String) : ∀ (m : Replay) (xs : List Call),
    Decidable (KeepsFrom l X m xs)
  | _, [] => isTrue trivial
  | m, x :: xs => by
    unfold KeepsFrom
    split
    · exact isTrue trivial
    · exact @instDecidableAnd _ _ inferInstance (KeepsFrom.dec l X _ xs)

/-- Every replay step of `L` from entry `n` on keeps the task `X`'s record. -/
def KeepsRecord (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) (L : List Call) (n : Nat)
    (X : String) : Prop :=
  match replay l s e (L.take n) with
  | some m => KeepsFrom l X m (L.drop n)
  | none => True

instance (l s e L n X) : Decidable (KeepsRecord l s e L n X) := by
  unfold KeepsRecord; split <;> infer_instance

/-- The step that answered `out` with the log `L`: each `task_ready` of entry 0, neither news-only nor
a resend, that the log applies and calls the delivery core on from `d`, where the core is ready for the
task, the table held the entries of the obligations the core owed and opened none of the task's subject
at or above the core's next episode, and every later replay step keeps the task's record
(`KeepsRecord`), leaves the final state owing a deliver obligation the task carries and the final table
holding its entry. -/
def RecordFinal (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent)
    (out : SessionsState × List SessionsEffect) (L : List Call) : Prop :=
  ∀ j d te, L[j]? = some (.applied (.delivery te)) → L[j + 1]? = some (.delivery d (deliveryCoreEvent te)) →
    te.kind = Delivery.EventTaskReady → te.taskReady.entry = 0 → te.taskReady.newsOnly = false →
    te.taskReady.resend = false → Wake.ReadyForTask d.delivery te.taskReady.agent te.taskReady.task →
    (∀ o ∈ d.delivery.owed, o.kind = Delivery.KindDeliver → Wake.InTable d.table ⟨o.kind, o.subject, o.episode⟩) →
    above d.table.highest
      ⟨Delivery.KindDeliver, Delivery.deliverSubject te.taskReady.agent te.taskReady.task, d.delivery.lastEpisode + 1⟩ =
        true →
    KeepsRecord l s e L (j + 2) (Delivery.deliverSubject te.taskReady.agent te.taskReady.task) →
    ∃ o ∈ out.1.delivery.delivery.owed, o.kind = Delivery.KindDeliver ∧
      o.carrier = Delivery.deliverSubject te.taskReady.agent te.taskReady.task ∧
      Wake.InTable out.1.delivery.table ⟨o.kind, o.subject, o.episode⟩

/-- `wake_record_final`, stated for a traced step function. -/
def RecordFinalOf (f : TracedStep) : Prop :=
  ∀ l s e, (f l s e).1 ≠ (s, [overflowEffect l s]) → RecordFinal l s e (f l s e).1 (f l s e).2

namespace FinalProof

open ReplayProof

theorem flush_s : ∀ (c : Composing) (as : List Act), (flush c as).1.s = c.s
  | c, .pass x :: as => by rw [flush, flush_s]; rfl
  | _, [] => rfl
  | _, .call _ :: _ => rfl
  | _, .point _ :: _ => rfl
  | _, .entry _ :: _ => rfl

/-- A delivery call replayed leaves the place in the state its step reaches. -/
theorem step_delivery_state {l : SessionsLimits} {m m' : Replay} {b : DeliveryState} {ev : DeliveryEvent}
    (h : Replay.step l m (.delivery b ev) = some m') : m'.c.s.delivery = (stepDelivery l.delivery b ev).1 := by
  unfold Replay.step at h
  split at h
  · split at h
    · rename_i hxy
      simp only [doCall, Option.map] at h
      cases h
      show (flush _ _).1.s.delivery = _
      rw [flush_s]
    · cases h
  · split at h
    · rename_i hx; cases hx
    · cases h
  · split at h
    · simp [doEntry] at h
    · cases h
  · cases h
  · cases h

theorem replay_some_take {l : SessionsLimits} {s : SessionsState} {e : SessionsEvent} {L : List Call} {mf : Replay}
    (h : replay l s e L = some mf) (k : Nat) : ∃ m, replay l s e (L.take k) = some m := by
  have hL : L = L.take k ++ L.drop k := (List.take_append_drop k L).symm
  unfold replay at h ⊢
  rw [hL, replayFrom_append] at h
  cases hk : replayFrom l (Replay.start s e) (L.take k) with
  | none => rw [hk] at h; cases h
  | some m => exact ⟨m, rfl⟩

theorem replay_take_succ (l : SessionsLimits) (s : SessionsState) (e : SessionsEvent) (L : List Call) (k : Nat)
    (hk : k < L.length) : replay l s e (L.take (k + 1)) = (replay l s e (L.take k)).bind (Replay.step l · L[k]) := by
  unfold replay
  rw [List.take_add_one, List.getElem?_eq_getElem hk, Option.toList_some, replayFrom_append]
  cases replayFrom l (Replay.start s e) (L.take k) with
  | none => rfl
  | some m => exact replayFrom_single l m _

/-- A record kept along every replay step of `xs` from `m` holds where the replay ends. -/
theorem keeps_along {l : SessionsLimits} {X : String} {o : Delivery.Owed} (hok : o.kind = Delivery.KindDeliver)
    (hoc : o.carrier = X) : ∀ (xs : List Call) (m mf : Replay), KeepsFrom l X m xs → replayFrom l m xs = some mf →
      o ∈ m.c.s.delivery.delivery.owed → Wake.InTable m.c.s.delivery.table ⟨o.kind, o.subject, o.episode⟩ →
      o ∈ mf.c.s.delivery.delivery.owed ∧ Wake.InTable mf.c.s.delivery.table ⟨o.kind, o.subject, o.episode⟩
  | [], m, mf, _, hr, h1, h2 => by
    unfold replayFrom at hr
    cases hr
    exact ⟨h1, h2⟩
  | x :: xs, m, mf, hk, hr, h1, h2 => by
    rw [show x :: xs = [x] ++ xs from rfl, replayFrom_append, replayFrom_single] at hr
    unfold KeepsFrom at hk
    cases hs : Replay.step l m x with
    | none => rw [hs] at hr; cases hr
    | some m' =>
      rw [hs] at hr hk
      obtain ⟨k1, k2⟩ := hk
      obtain ⟨g1, g2⟩ := k1 o h1 hok hoc h2
      exact keeps_along hok hoc xs m' mf k2 hr g1 g2

end FinalProof

open FinalProof WakeProof in
theorem record_final_of : RecordFinalOf stepSessionsTraced := by
  intro l s e hne j d te hj hj1 hk hent hno hre hr hheld hfresh hkeep
  have hrep : Replays l s e (stepSessionsTraced l s e).2 (stepSessionsTraced l s e).1 := by
    rcases stepSessionsTraced_replays l s e with h | ⟨h, -⟩
    · rw [stepSessionsTraced_eq]; exact h
    · rw [stepSessionsTraced_eq] at hne; exact absurd h hne
  generalize stepSessionsTraced l s e = r at hrep hne hj hj1 hkeep ⊢
  obtain ⟨out, L⟩ := r
  dsimp only at hrep hj hj1 hkeep ⊢
  unfold Replays at hrep
  split at hrep
  · rename_i mf hmf
    obtain ⟨-, -, -, hout⟩ := hrep
    have hj1l : j + 1 < L.length := lt_of_getElem? hj1
    obtain ⟨m1, hm1⟩ := replay_some_take hmf (j + 1)
    obtain ⟨m2, hm2⟩ := replay_some_take hmf (j + 2)
    have hLj : L[j + 1] = .delivery d (deliveryCoreEvent te) := by
      rw [List.getElem?_eq_getElem hj1l] at hj1; exact Option.some.inj hj1
    have hstep : Replay.step l m1 (.delivery d (deliveryCoreEvent te)) = some m2 := by
      have := replay_take_succ l s e L (j + 1) hj1l
      rw [hm1, hm2, Option.bind_some, hLj] at this
      exact this.symm
    obtain ⟨o, ho, hok, hoc, hot⟩ :=
      Wake.place_records l.delivery d te hk hent hno hre hr hheld hfresh
    have hd2 := step_delivery_state hstep
    have hrest : replayFrom l m2 (L.drop (j + 2)) = some mf := by
      have h := hmf
      unfold replay at h hm2
      rw [← List.take_append_drop (j + 2) L, ReplayProof.replayFrom_append, hm2, Option.bind_some] at h
      exact h
    have hkeep' : KeepsFrom l (Delivery.deliverSubject te.taskReady.agent te.taskReady.task) m2 (L.drop (j + 2)) := by
      unfold KeepsRecord at hkeep
      rw [hm2] at hkeep
      exact hkeep
    obtain ⟨h1, h2⟩ := keeps_along hok hoc _ m2 mf hkeep' hrest (by rw [hd2]; exact ho) (by rw [hd2]; exact hot)
    rw [← hout]
    exact ⟨o, h1, hok, hoc, h2⟩
  · exact hrep.elim

/-- `wake_record_final`: in a step `StepSessions` does not refuse, a ready agent's `task_ready` the log
applies leaves the final state owing a deliver obligation the task carries and the final table
holding its entry, where every later replay step keeps that record. -/
theorem wake_record_final : ∀ l s e, stepSessions l s e ≠ (s, [overflowEffect l s]) →
    RecordFinal l s e (stepSessions l s e) (stepSessionsTraced l s e).2 := by
  intro l s e hne
  rw [← stepSessionsTraced_eq] at hne ⊢
  exact record_final_of l s e hne

/-- info: 'Daemon.wake_record_final' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms wake_record_final

end Daemon
