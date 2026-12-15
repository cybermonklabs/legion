import Cores.Sessions.Proofs
import Cores.Sessions.Faults.Common

/-!
# Acceptance: an idle replacement that `no_idle_pod_stop` accepts

`replaceCause` takes the previous state's `Issue.replaceAsked` as the person's or the controller's
ask. Nothing in `NoIdlePodStop` ties that field to a `replace_pod` event. `stepAsk` is the copy's
step, then the issue of an admitted, quiet pod (no operation, a live agent, every agent quiet) gets
`replaceAsked := "idle"`, written by the step itself. On the next event the copy's own
`openReplacements` opens a replacement, which freezes, saves, stops the session and releases the
pod. No `replace_pod`, `drift` or move to backlog is in the sequence.

`stepAsk_no_idle_pod_stop` proves `NoIdlePodStop stepAsk`; `stepAsk_releases_quiet_pod` shows the
release on a concrete sequence from the empty state; `step_keeps_quiet_pod` is the control: the
unchanged step releases nothing on the same sequence.
-/

namespace Sessions.Acceptance.IdleAsk

open Sessions Sessions.Faults

def quietIssue (s : State) (i : Issue) : Bool :=
  i.status == Workflow && i.admission != 0 && i.pod != "" && i.op.kind == OpNone && i.replaceAsked == "" &&
    s.agents.any (fun a => a.issue == i.key && live a.proc) &&
    s.agents.all (fun a => a.issue != i.key || a.work.quiet)

def markI (s : State) (i : Issue) : Issue :=
  if quietIssue s i then { i with replaceAsked := "idle" } else i

def markIdle (s : State) : State := { s with issues := s.issues.map (markI s) }

/-- The planted step: the copy's step, then each quiet admitted pod marked as asked for. -/
def stepAsk : StepFn := fun l s e => let r := step l s e; (markIdle r.1, r.2)

theorem markI_key (s : State) (i : Issue) : (markI s i).key = i.key := by
  unfold markI; split <;> rfl

theorem markI_op (s : State) (i : Issue) : (markI s i).op = i.op := by
  unfold markI; split <;> rfl

theorem markI_drift (s : State) (i : Issue) : (markI s i).drift = i.drift := by
  unfold markI; split <;> rfl

theorem inv_markIdle {s : State} (h : Inv s) : Inv (markIdle s) := by
  refine ⟨?_, ?_⟩
  · have : ((markIdle s).issues.map (·.key)) = s.issues.map (·.key) := by
      simp only [markIdle, List.map_map]
      exact List.map_congr_left fun i _ => markI_key s i
    rw [this]; exact h.1
  · intro i hi
    obtain ⟨i0, hi0, rfl⟩ := List.mem_map.1 hi
    rw [markI_op]; exact h.2 i0 hi0

theorem inv_of_reach_ask (l : Limits) : ∀ {s : State}, Reach stepAsk l s → Inv s
  | _, .init => Inv.empty
  | _, .step e h => by
    obtain ⟨c0, c, heq, -, hS⟩ := step_spec l _ e (inv_of_reach_ask l h)
    show Inv (markIdle (step l _ e).1)
    rw [heq]
    exact inv_markIdle hS.inv

/-- The body of `no_idle_pod_stop`, from `Inv` alone. -/
theorem nips_of_inv (l : Limits) (s : State) (e : Event) (hinv : Inv s) :
    (∀ x ∈ (step l s e).2, x.kind = EffectReleasePod →
      ∃ i ∈ (step l s e).1.issues, i.key = x.podWork.issue ∧ (i.op.kind = OpPark ∨ i.op.kind = OpReplace)) ∧
    (∀ i ∈ (step l s e).1.issues, i.op.kind = OpPark → parkCause s e i) ∧
    (∀ i ∈ (step l s e).1.issues, i.op.kind = OpReplace → replaceCause l s e i) := by
  obtain ⟨c0, c, heq, hF, hS⟩ := step_spec l s e hinv
  rw [heq]
  refine ⟨?_, ?_, ?_⟩
  · intro x hx hk
    obtain ⟨i, hi, h1, -, h3⟩ := hS.j x (List.mem_filter.2 ⟨hx, by simp [isRel, hk]⟩)
    exact ⟨i, hi, h1, h3⟩
  · intro i hi hp
    obtain ⟨i0, hi0, hrs⟩ := hS.rs.mem_right hi
    have := (hF.pa i0 hi0).1 (hrs.2.2.2.1 hp)
    simp only [parkCause] at this ⊢
    rw [hrs.1]
    exact this
  · intro i hi hrp
    obtain ⟨i0, hi0, hrs⟩ := hS.rs.mem_right hi
    obtain ⟨-, p2, p3⟩ := hF.pa i0 hi0
    simp only [replaceCause]
    rw [hrs.1]
    rcases hrs.2.2.2.2.1 hrp with h | h | h
    · exact .inl (p2 h)
    · rcases p3 h with h | h
      · exact .inr (.inl h)
      · exact .inr (.inr (.inl h))
    · right; right; right
      rw [hrs.2.1]
      exact h

/-- The planted step satisfies the registered statement. -/
theorem stepAsk_no_idle_pod_stop : NoIdlePodStop stepAsk := by
  intro l s e hr
  obtain ⟨h1, h2, h3⟩ := nips_of_inv l s e (inv_of_reach_ask l hr)
  dsimp only [stepAsk] at h1 h2 h3 ⊢
  generalize step l s e = R at h1 h2 h3 ⊢
  refine ⟨?_, ?_, ?_⟩
  · intro x hx hk
    obtain ⟨i, hi, hk', hop⟩ := h1 x hx hk
    exact ⟨_, List.mem_map_of_mem hi, by rw [markI_key]; exact hk', by rw [markI_op]; exact hop⟩
  · intro i' hi' hp
    obtain ⟨i, hi, rfl⟩ := List.mem_map.1 hi'
    rw [markI_op] at hp
    have := h2 i hi hp
    simp only [parkCause, markI_key] at this ⊢
    exact this
  · intro i' hi' hp
    obtain ⟨i, hi, rfl⟩ := List.mem_map.1 hi'
    rw [markI_op] at hp
    have := h3 i hi hp
    simp only [replaceCause, markI_key, markI_drift] at this ⊢
    exact this

/-! ## The concrete run -/

/-- Each event is made from the state before it, so a result names the effect in flight. -/
def drive (f : StepFn) (l : Limits) : State → List (State → Event) → State × List Effect
  | s, [] => (s, [])
  | s, m :: ms =>
    let r := f l s (m s)
    let r' := drive f l r.1 ms
    (r'.1, r.2 ++ r'.2)

def opEffect (s : State) : Core.EffectID := ((s.issue? "I").map (·.op.effect)).getD 0
def stopEffect (s : State) : Core.EffectID := ((s.agent? "w").map (·.effect)).getD 0

/-- An admitted issue with its pod, a ready worker that goes quiet and declares a 15-minute
reminder; ten minutes later a tick; then the executors' answers to whatever is in flight. -/
def seq : List (State → Event) :=
  [fun _ => issueIn 1 "I" Workflow 1 "p", fun _ => podSeen 1 "I" "p" "u" "v", fun _ => admit 2 "I" 7,
   fun _ => want 3 "w" "I" stepWant] ++ (boot 4 "w" 1).map (fun e _ => e) ++
  [fun _ => work 5 "w" { quiet := true },
   fun _ => { kind := EventWaitDeclared, «at» := 5,
              waitDeclared := { wait := "remind", agent := "w", run := "r", «for» := 900000 } },
   fun _ => { kind := EventTick, «at» := 600005 },
   fun s => { kind := EventFrozen, «at» := 600006, frozen := { effect := opEffect s, ok := true } },
   fun s => { kind := EventSaved, «at» := 600007, saved := { effect := opEffect s, ok := true } },
   fun s => { kind := EventStopped, «at» := 600008, stopped := { effect := stopEffect s, outcome := StopStopped } }]

/-- The planted step opens a replacement with the cause it wrote itself ("idle") at the event after
the worker went quiet, then releases the quiet admitted issue's pod, the issue still in the workflow
with its admission. -/
theorem stepAsk_releases_quiet_pod :
    ((drive stepAsk lf {} (seq.take 8)).1.issue? "I").map (fun i => (i.op.kind, i.op.cause)) =
      some (OpReplace, "idle") ∧
    ((drive stepAsk lf {} seq).2.filter (·.kind == EffectReleasePod)).map (·.podWork.issue) = ["I"] ∧
    ((drive stepAsk lf {} seq).1.issue? "I").map (fun i => (i.status, i.admission, i.op.kind)) =
      some (Workflow, 7, OpReplace) := by
  decide +kernel

/-- Control: the unchanged step on the same sequence releases no pod. -/
theorem step_keeps_quiet_pod :
    ((drive step lf {} seq).2.filter (·.kind == EffectReleasePod)).length = 0 := by
  decide +kernel

#print axioms stepAsk_no_idle_pod_stop
#print axioms stepAsk_releases_quiet_pod
#print axioms step_keeps_quiet_pod

end Sessions.Acceptance.IdleAsk
