import Cores.Delivery.Lists

/-!
# `Delivery.Frame`: what each primitive of a step under way writes

One lemma for each primitive of `St`, as the structure update it is. None is a global `simp`
lemma: `split` simplifies with the global set, and these lemmas turn each call of the copy into a
structure literal, which grows past `simp`'s step limit on the larger rows. A file that wants them
in `simp` says so with `attribute [local simp]`.
-/

namespace Delivery

variable (st : St)

theorem St.setState_eq (s : State) : st.setState s = { st with s := s } := rfl

theorem St.setSessions_eq (xs : List Session) :
    st.setSessions xs = { st with s := { st.s with sessions := xs } } := rfl
theorem St.setTasks_eq (us : List Task) : st.setTasks us = { st with s := { st.s with tasks := us } } := rfl
theorem St.setNotices_eq (ns : List Notice) :
    st.setNotices ns = { st with s := { st.s with notices := ns } } := rfl
theorem St.setOwed_eq (os : List Owed) : st.setOwed os = { st with s := { st.s with owed := os } } := rfl
theorem St.setPending_eq (ps : List Pending) :
    st.setPending ps = { st with s := { st.s with pending := ps } } := rfl

theorem St.emit_eq (e : Effect) : st.emit e =
    { st with s := { st.s with lastEffect := st.s.lastEffect + 1 },
              effects := st.effects ++ [{ e with id := st.s.lastEffect + 1 }] } := rfl

theorem St.emitAwaited_eq (e : Effect) : st.emitAwaited e =
    ({ st with s := { st.s with lastEffect := st.s.lastEffect + 1,
                                pending := st.s.pending ++ [⟨st.s.lastEffect + 1, e.kind, false, false⟩] },
               effects := st.effects ++ [{ e with id := st.s.lastEffect + 1 }] },
      st.s.lastEffect + 1) := rfl

theorem St.onSession_eq (a : String) (f : Session → Session) :
    st.onSession a f = { st with s := { st.s with sessions := modifyFirst (·.agent == a) f st.s.sessions } } := rfl
theorem St.onTask_eq (seq : Int64) (f : Task → Task) :
    st.onTask seq f = { st with s := { st.s with tasks := modifyFirst (·.seq == seq) f st.s.tasks } } := rfl
theorem St.onNotice_eq (id : String) (f : Notice → Notice) :
    st.onNotice id f = { st with s := { st.s with notices := modifyFirst (·.id == id) f st.s.notices } } := rfl
theorem St.onNoticeIdx_eq (i : Nat) (f : Notice → Notice) :
    st.onNoticeIdx i f = { st with s := { st.s with notices := modifyIdx i f st.s.notices } } := rfl
theorem St.addTask_eq (u : Task) :
    st.addTask u = { st with s := { st.s with tasks := insertBy compareTasksLt u st.s.tasks } } := rfl
theorem St.removeTask_eq (seq : Int64) :
    st.removeTask seq = { st with s := { st.s with tasks := removeFirst (·.seq == seq) st.s.tasks } } := rfl
theorem St.removeNotice_eq (id : String) :
    st.removeNotice id = { st with s := { st.s with notices := removeFirst (·.id == id) st.s.notices } } := rfl
theorem St.owe_eq (o : Owed) :
    st.owe o = { st with s := { st.s with owed := insertBy owedLt o st.s.owed } } := rfl

theorem St.sess_eq (a : String) : st.sess a = st.s.sessOf a := rfl

end Delivery
