import Cores.Delivery.Lists

/-!
# `Delivery.Frame`: what each primitive of a step under way writes

One `simp` lemma for each primitive of `St`, as the structure update it is: the proofs of
`Cores.Delivery` unfold a function of the copy into these primitives and read off what it kept.
-/

namespace Delivery

variable (st : St)

@[simp] theorem St.setState_eq (s : State) : st.setState s = { st with s := s } := rfl

@[simp] theorem St.setSessions_eq (xs : List Session) :
    st.setSessions xs = { st with s := { st.s with sessions := xs } } := rfl
@[simp] theorem St.setTasks_eq (us : List Task) : st.setTasks us = { st with s := { st.s with tasks := us } } := rfl
@[simp] theorem St.setNotices_eq (ns : List Notice) :
    st.setNotices ns = { st with s := { st.s with notices := ns } } := rfl
@[simp] theorem St.setOwed_eq (os : List Owed) : st.setOwed os = { st with s := { st.s with owed := os } } := rfl
@[simp] theorem St.setPending_eq (ps : List Pending) :
    st.setPending ps = { st with s := { st.s with pending := ps } } := rfl

@[simp] theorem St.emit_eq (e : Effect) : st.emit e =
    { st with s := { st.s with lastEffect := st.s.lastEffect + 1 },
              effects := st.effects ++ [{ e with id := st.s.lastEffect + 1 }] } := rfl

@[simp] theorem St.emitAwaited_eq (e : Effect) : st.emitAwaited e =
    ({ st with s := { st.s with lastEffect := st.s.lastEffect + 1,
                                pending := st.s.pending ++ [⟨st.s.lastEffect + 1, e.kind, false, false⟩] },
               effects := st.effects ++ [{ e with id := st.s.lastEffect + 1 }] },
      st.s.lastEffect + 1) := rfl

@[simp] theorem St.onSession_eq (a : String) (f : Session → Session) :
    st.onSession a f = { st with s := { st.s with sessions := modifyFirst (·.agent == a) f st.s.sessions } } := rfl
@[simp] theorem St.onTask_eq (id : String) (f : Task → Task) :
    st.onTask id f = { st with s := { st.s with tasks := modifyFirst (·.id == id) f st.s.tasks } } := rfl
@[simp] theorem St.onNotice_eq (id : String) (f : Notice → Notice) :
    st.onNotice id f = { st with s := { st.s with notices := modifyFirst (·.id == id) f st.s.notices } } := rfl
@[simp] theorem St.onNoticeIdx_eq (i : Nat) (f : Notice → Notice) :
    st.onNoticeIdx i f = { st with s := { st.s with notices := modifyIdx i f st.s.notices } } := rfl
@[simp] theorem St.addTask_eq (u : Task) :
    st.addTask u = { st with s := { st.s with tasks := insertBy compareTasksLt u st.s.tasks } } := rfl
@[simp] theorem St.removeTask_eq (id : String) :
    st.removeTask id = { st with s := { st.s with tasks := removeFirst (·.id == id) st.s.tasks } } := rfl
@[simp] theorem St.removeNotice_eq (id : String) :
    st.removeNotice id = { st with s := { st.s with notices := removeFirst (·.id == id) st.s.notices } } := rfl
@[simp] theorem St.owe_eq (o : Owed) :
    st.owe o = { st with s := { st.s with owed := insertBy owedLt o st.s.owed } } := rfl

theorem St.sess_eq (a : String) : st.sess a = st.s.sessOf a := rfl

end Delivery
