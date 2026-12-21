import Std

namespace Workflow.CrossNeeds.WaitGraph

variable {Vertex : Type}

abbrev Graph (Vertex : Type) := List (Vertex × Vertex)

/-- Each consecutive pair is an edge in the original graph. The list excludes its first vertex. -/
inductive Walk (g : Graph Vertex) : Vertex → List Vertex → Vertex → Prop where
  | nil (v) : Walk g v [] v
  | cons : (src, next) ∈ g → Walk g next tail last → Walk g src (next :: tail) last

def Acyclic (g : Graph Vertex) : Prop :=
  ∀ root tail, tail ≠ [] → ¬ Walk g root tail root

private def nodes (g : Graph Vertex) : List Vertex := g.flatMap fun (a, b) => [a, b]

private theorem target_mem {g : Graph Vertex} {a z : Vertex} {tail : List Vertex}
    (w : Walk g a tail z) (h : tail ≠ []) : z ∈ tail := by
  induction w with
  | nil => exact (h rfl).elim
  | @cons a b tail z edge rest ih =>
    by_cases ht : tail = []
    · subst tail
      cases rest
      exact List.mem_cons_self
    · exact List.mem_cons_of_mem _ (ih ht)

private theorem tail_nodes {g : Graph Vertex} {a z : Vertex} {tail : List Vertex}
    (w : Walk g a tail z) : ∀ v ∈ tail, v ∈ nodes g := by
  induction w with
  | nil => simp
  | @cons a b tail z edge rest ih =>
    intro v hv
    rcases List.mem_cons.mp hv with rfl | ht
    · exact List.mem_flatMap.mpr ⟨(a, v), edge, by simp⟩
    · exact ih v ht

private def AcyclicOn (g : Graph Vertex) (vertices : List Vertex) : Prop :=
  ∀ root tail, tail ≠ [] → root ∈ vertices → (∀ v ∈ tail, v ∈ vertices) → ¬ Walk g root tail root

private theorem avoids_removed {g : Graph Vertex} {vertices : List Vertex} {v a z : Vertex}
    {tail : List Vertex} (w : Walk g a tail z)
    (noIncoming : ∀ x ∈ vertices, (x, v) ∉ g)
    (ha : a ∈ vertices) (ht : ∀ x ∈ tail, x ∈ vertices) : v ∉ tail := by
  induction w with
  | nil => simp
  | @cons a b tail z edge rest ih =>
    intro hv
    rcases List.mem_cons.mp hv with rfl | hv
    · exact noIncoming a ha edge
    · exact ih (ht b List.mem_cons_self) (fun x hm => ht x (List.mem_cons_of_mem _ hm)) hv

variable [DecidableEq Vertex]

private def remove (v : Vertex) (vs : List Vertex) : List Vertex :=
  vs.filter fun x => decide (x ≠ v)

private theorem mem_remove {v x : Vertex} {vs : List Vertex} :
    x ∈ remove v vs ↔ x ∈ vs ∧ x ≠ v := by simp [remove]

private theorem remove_shorter {v : Vertex} {vs : List Vertex} (h : v ∈ vs) :
    (remove v vs).length < vs.length := by
  apply List.length_filter_lt_length_iff_exists.mpr
  exact ⟨v, h, by simp⟩

private theorem acyclic_insert {g : Graph Vertex} {vs : List Vertex} {v : Vertex}
    (noIncoming : ∀ x ∈ vs, (x, v) ∉ g) (smaller : AcyclicOn g (remove v vs)) : AcyclicOn g vs := by
  intro root tail hn hr ht w
  have avoid := avoids_removed w noIncoming hr ht
  have notRemoved : ∀ x ∈ tail, x ≠ v := fun x hm he => avoid (he ▸ hm)
  exact smaller root tail hn (mem_remove.mpr ⟨hr, notRemoved root (target_mem w hn)⟩)
    (fun x hm => mem_remove.mpr ⟨ht x hm, notRemoved x hm⟩) w

private def prefixTo (v a : Vertex) (tail : List Vertex) : List Vertex :=
  if a = v then [] else
    match tail with
    | [] => []
    | b :: rest => b :: prefixTo v b rest

private theorem walk_prefix {g : Graph Vertex} {v a z : Vertex} {tail : List Vertex}
    (w : Walk g a tail z) (h : v ∈ a :: tail) : Walk g a (prefixTo v a tail) v := by
  induction w with
  | nil a =>
    have : v = a := by simpa using h
    subst v
    simpa [prefixTo] using Walk.nil (g := g) a
  | @cons a b tail z edge rest ih =>
    by_cases hEq : a = v
    · subst v
      simpa [prefixTo] using Walk.nil (g := g) a
    · have hv : v ∈ b :: tail := (List.mem_cons.mp h).resolve_left (Ne.symm hEq)
      simpa [prefixTo, hEq] using Walk.cons edge (ih hv)

/-- A diagnostic carries a nonempty closed walk in the original graph, not just blocked vertices. -/
structure Cycle (g : Graph Vertex) where
  root : Vertex
  tail : List Vertex
  nonempty : tail ≠ []
  walk : Walk g root tail root

/-- With no vertex free of incoming waits, follow predecessors until one recurs. The unexplored
pool shrinks on every fresh predecessor, so a repetition needs no unchecked fuel bound. -/
private def findCycle (g : Graph Vertex) (vs : List Vertex)
    (stuck : ∀ v ∈ vs, ∃ p ∈ vs, (p, v) ∈ g)
    (fuel : Nat) (root current : Vertex) (tail : List Vertex) (w : Walk g current tail root)
    (hc : current ∈ vs) (pool : List Vertex) (cover : ∀ x ∈ vs, x ∈ current :: tail ∨ x ∈ pool)
    (bound : pool.length ≤ fuel) : Cycle g :=
  let incoming := fun p => decide ((p, current) ∈ g)
  match h : vs.find? incoming with
  | none => False.elim (by
    obtain ⟨p, hp, he⟩ := stuck current hc
    exact (List.find?_eq_none.mp h p hp) (by simpa [incoming] using he))
  | some p =>
    have hp : p ∈ vs := List.mem_of_find?_eq_some h
    have he : (p, current) ∈ g := by simpa [incoming] using List.find?_some h
    if seen : p ∈ current :: tail then
      ⟨p, current :: prefixTo p current tail, List.cons_ne_nil _ _, .cons he (walk_prefix w seen)⟩
    else
      have fresh : p ∈ pool := (cover p hp).resolve_left seen
      match fuel with
      | 0 => False.elim (by have := remove_shorter fresh; omega)
      | nextFuel + 1 =>
        findCycle g vs stuck nextFuel root p (current :: tail) (.cons he w) hp (remove p pool) (by
          intro x hx
          rcases cover x hx with here | later
          · exact .inl (List.mem_cons_of_mem _ here)
          · by_cases eq : x = p
            · exact .inl (List.mem_cons.mpr (.inl eq))
            · exact .inr (mem_remove.mpr ⟨later, eq⟩)) (by
          have := remove_shorter fresh
          omega)
termination_by structural fuel

private inductive Scan (g : Graph Vertex) (remaining : List Vertex) where
  | acyclic (proof : AcyclicOn g remaining)
  | cycle (cycle : Cycle g)

/-- Peel the first available vertex in input order. A stalled peel is diagnosed by a closed walk. -/
private def scan (g : Graph Vertex) (fuel : Nat) (vs : List Vertex) (bound : vs.length ≤ fuel) : Scan g vs :=
  match fuel, vs with
  | _, [] => .acyclic (by intro root tail hn hr; cases hr)
  | 0, _ :: _ => False.elim (by simp at bound)
  | nextFuel + 1, v :: rest =>
    let incoming := fun dst => g.any fun edge => decide (edge.2 = dst ∧ edge.1 ∈ v :: rest)
    match h : (v :: rest).find? (fun dst => !incoming dst) with
    | none => .cycle (findCycle g (v :: rest) (by
        intro x hx
        have yes : incoming x = true := by
          have no := List.find?_eq_none.mp h x hx
          cases hi : incoming x <;> simp [hi] at no ⊢
        obtain ⟨⟨p, y⟩, edge, he⟩ := List.any_eq_true.mp yes
        have facts : y = x ∧ p ∈ v :: rest := by simpa using he
        exact ⟨p, facts.2, facts.1 ▸ edge⟩)
        (v :: rest).length v v [] (.nil v) List.mem_cons_self (v :: rest) (fun _ hx => .inr hx)
        (Nat.le_refl _))
    | some x =>
      have hx : x ∈ v :: rest := List.mem_of_find?_eq_some h
      have free : ∀ p ∈ v :: rest, (p, x) ∉ g := by
        have no := List.find?_some h
        intro p hp edge
        have yes : incoming x = true := List.any_eq_true.mpr ⟨(p, x), edge, by simpa using hp⟩
        simp [yes] at no
      match scan g nextFuel (remove x (v :: rest)) (by have := remove_shorter hx; omega) with
      | .acyclic good => .acyclic (acyclic_insert free good)
      | .cycle c => .cycle c
termination_by structural fuel

inductive Verdict (g : Graph Vertex) where
  | acyclic (proof : Acyclic g)
  | cycle (cycle : Cycle g)

def validate (g : Graph Vertex) : Verdict g :=
  let vs := nodes g
  match scan g vs.length vs (Nat.le_refl _) with
  | .cycle c => .cycle c
  | .acyclic good => .acyclic (by
    intro root tail hn w
    have ht := tail_nodes w
    exact good root tail hn (ht root (target_mem w hn)) ht w)

end Workflow.CrossNeeds.WaitGraph
