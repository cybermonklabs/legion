import Cores.Notice.Cases

/-!
# #9473's conflict-notice rows: the delivery replay's answers as cases of the notice core

cybermonklabs/legion#9473 (head `f9797932`) replays the outbox's delivery of the conflict notice
against the publisher's and the listener's answers (`smAnswers`,
`internal/daemon/stall_model_delivery_test.go:657-669` at that head). A row of the Go notice core's
table names one answer, the core input it becomes, and the core's answer. Each theorem below is one
of those rows, checked by `decide` over the copy:

- `live_reached`: a live session takes the publish: Envoy's 200 `holder` (`stored`) holds the notice,
  and Envoy's receipt, once the session acknowledged the frame, ends it.
- `not_delivered_publishes_again`: `receipt_timeout` and `delivery_failed`: Envoy's `failed`; the
  notice is published again under its first keep.
- `holder_refusal_to_controller`: the holder refuses the delivery mode: `refused mode`; the
  controller at once.
- `denied_to_controller`: the listener's grant denies the forward: `refused denied`; the controller
  at once.
- `no_subscriber_kept_then_controller`: the owner's claim is live and its role topic has no
  subscriber: holder `running`, Envoy keeps the publish (`held`); the controller at the bound's end
  where no dead letter comes (`ExpiryRows` gives the dead letter).
- `no_claim_to_controller`: a role with no claim: holder `none`; the controller at once.
- `released_delivers_and_starts`: the role's claim is released: holder `startable`; delivered, and a
  start asked.
- `paused_to_controller` and `paused_with_controller_to_outage`: the project is paused: holder not
  eligible; the controller at once, or the outage item when the controller is paused too.
- `paused_controller_first_never_published`: one project pause, the controller's holder event told
  first, as the runner tells them: the outage item, with no publish to the paused controller.
- `paused_owner_first_publishes`: the same pause told the other way, which the runner does not do:
  the paused controller gets a publish before the outage item.

The conflict notice goes to a role: the phase owner's claim (`conflict_notice.go:19-41` at that
head), or the architect for a merge forward's checks-red notice of a conflict. That role is role 1
here, under the keep of 10 ms and the Envoy expiry lag of 5 ms of `Cases`. An Envoy answer is the
result of the publish to a running, eligible holder (`raised`). A holder answer is checked both
where the core meets it at the raise and as a change while the notice waits at its role.

"The conflict is no longer owed" (`smRecord.stale`, `stall_model_delivery_test.go:636-649`) is the
producer's check before the raise. The core has no event that withdraws a notice (`Event`,
`State.lean`), so that check has no row here.
-/

namespace Notice.ConflictRows

open Notice Notice.Cases

/-- The conflict notice raised to role 1, whose session runs: published there. -/
def raised : List Event := [ctlUp, role1 up, .raise 1 r1 .plain 0]

/-- The same, with Envoy's answer `held` to the publish, at 1: a notice whose publish has no answer
stays put (#10368), so a holder change moves it on only once its publish is answered. -/
def answered : List Event := raised ++ [.result 1 1 .held 1]

/-- Each notice the core holds after `es`, with where it waits. -/
def waiting (es : List Event) : List (Id × Target) :=
  (after es).notices.map fun x => (x.id, x.target)

/-- Every holder state. -/
def states : List HolderState :=
  [.running, .startable, .notStartable, .suspended, .notAdmitted, .none]

/-- A project pause told while the notice waits: the controller running and not eligible. -/
def ctlPaused : Event := .holder .controller ⟨.running, false⟩ 2

/-- A project pause told while the notice waits: role 1's session running and not eligible. -/
def rolePaused : Event := .holder r1 ⟨.running, false⟩ 2

/-- #9473's "live session" (`smLive`): the role's session takes the forward. Core input: Envoy's
answer 200 `holder` to the publish to the running holder (`stored`: the stream stored it on the
holder's agent subject), then Envoy's receipt once the holder's session acknowledged the frame
(`taken`; LEGION for #10420, 2026-12-18 15:35Z and 15:58Z). The core publishes at the raise, holds
the notice at the answer, and removes it at the receipt, with no other effect. -/
theorem live_reached :
    lastEffects raised = [.deliver 1 1 1 10] ∧
    lastEffects (raised ++ [.result 1 1 .stored 1]) = [] ∧
    waiting (raised ++ [.result 1 1 .stored 1]) = [(1, r1)] ∧
    lastEffects (raised ++ [.result 1 1 .stored 1, .taken 1 r1 2]) = [] ∧
    waiting (raised ++ [.result 1 1 .stored 1, .taken 1 r1 2]) = [] := by
  decide

/--
info: 'Notice.ConflictRows.live_reached' does not depend on any axioms
-/
#guard_msgs in #print axioms live_reached

/-- #9473's "receipt timeout" and "delivery failure" (`smNotDelivered`, `smDeliveryFailed`:
`notify.ErrNotDelivered` with reason `receipt_timeout` or `delivery_failed`,
`stall_model_delivery_test.go:747-750`). Core input: Envoy's answer `failed`, for both. The core
publishes the notice again to the role at once. It still waits there under the bound of its first
publish (sent at 0): once Envoy answers the second publish (`held`, at 2), it goes to the controller
at the first event at or past that bound (tick 15), not at 16, 15 ms after the second publish. -/
theorem not_delivered_publishes_again :
    lastEffects (raised ++ [.result 1 1 .failed 1]) = [.deliver 1 1 2 9] ∧
    waiting (raised ++ [.result 1 1 .failed 1]) = [(1, r1)] ∧
    lastEffects (raised ++ [.result 1 1 .failed 1, .result 1 2 .held 2, .tick 14]) = [] ∧
    lastEffects (raised ++ [.result 1 1 .failed 1, .result 1 2 .held 2, .tick 14, .tick 15]) =
      [.escalate 1 3 10] ∧
    waiting (raised ++ [.result 1 1 .failed 1, .result 1 2 .held 2, .tick 14, .tick 15]) =
      [(1, .controller)] := by
  decide

/--
info: 'Notice.ConflictRows.not_delivered_publishes_again' does not depend on any axioms
-/
#guard_msgs in #print axioms not_delivered_publishes_again

/-- #9473's "holder refusal" (`smRefusedByHolder`: `notify.ErrRefusedByHolder`,
`stall_model_delivery_test.go:751-752`). Core input: Envoy's answer `refused mode`. The core sends
the notice to the controller at once, where it waits. -/
theorem holder_refusal_to_controller :
    lastEffects (raised ++ [.result 1 1 (.refused .mode) 1]) = [.escalate 1 2 10] ∧
    waiting (raised ++ [.result 1 1 (.refused .mode) 1]) = [(1, .controller)] := by
  decide

/--
info: 'Notice.ConflictRows.holder_refusal_to_controller' does not depend on any axioms
-/
#guard_msgs in #print axioms holder_refusal_to_controller

/-- #9473's "denied forward" (`smPublishDenied`: `notify.ErrPublishDenied`,
`stall_model_delivery_test.go:753-754`). Core input: Envoy's answer `refused denied`. The core sends
the notice to the controller at once, where it waits. -/
theorem denied_to_controller :
    lastEffects (raised ++ [.result 1 1 (.refused .denied) 1]) = [.escalate 1 2 10] ∧
    waiting (raised ++ [.result 1 1 (.refused .denied) 1]) = [(1, .controller)] := by
  decide

/--
info: 'Notice.ConflictRows.denied_to_controller' does not depend on any axioms
-/
#guard_msgs in #print axioms denied_to_controller

/-- #9473's "no session" (`smNoHolder`: a live claim whose role topic has no subscriber, so the
listener answers `notify.ErrNoHolder`, `stall_model_delivery_test.go:1190-1192`). Core input: the
holder `running`, since Envoy is between connections, and Envoy's answer `held` to the publish, which
carries the keep. Where no dead letter comes, the core keeps the notice at the role until the bound's
end (tick 15, the keep plus Envoy's expiry lag), and then sends it to the controller. -/
theorem no_subscriber_kept_then_controller :
    lastEffects raised = [.deliver 1 1 1 10] ∧
    lastEffects (raised ++ [.result 1 1 .held 1]) = [] ∧
    waiting (raised ++ [.result 1 1 .held 1]) = [(1, r1)] ∧
    lastEffects (raised ++ [.result 1 1 .held 1, .tick 14]) = [] ∧
    lastEffects (raised ++ [.result 1 1 .held 1, .tick 14, .tick 15]) = [.escalate 1 2 10] ∧
    waiting (raised ++ [.result 1 1 .held 1, .tick 14, .tick 15]) = [(1, .controller)] := by
  decide

/--
info: 'Notice.ConflictRows.no_subscriber_kept_then_controller' does not depend on any axioms
-/
#guard_msgs in #print axioms no_subscriber_kept_then_controller

/-- A role with no claim (holder `none`, eligible or not). The core sends the notice to the
controller at once: at the raise (attempt 1), and when the claim goes while the notice waits at the
role, its publish answered (attempt 2). -/
theorem no_claim_to_controller :
    (∀ el ∈ [false, true],
      lastEffects [ctlUp, role1 ⟨.none, el⟩, .raise 1 r1 .plain 0] = [.escalate 1 1 10] ∧
      waiting [ctlUp, role1 ⟨.none, el⟩, .raise 1 r1 .plain 0] = [(1, .controller)] ∧
      lastEffects (answered ++ [.holder r1 ⟨.none, el⟩ 2]) = [.escalate 1 2 10] ∧
      waiting (answered ++ [.holder r1 ⟨.none, el⟩ 2]) = [(1, .controller)]) := by
  decide

/--
info: 'Notice.ConflictRows.no_claim_to_controller' depends on axioms: [propext]
-/
#guard_msgs in #print axioms no_claim_to_controller

/-- #9473's "released claim" (`smReleased`: an idle-released claim, no session at the listener,
`stall_model_delivery_test.go:1193-1195`). Core input: the role's holder `startable` and eligible.
At the raise the core delivers the notice and asks a start; the notice waits at the role under
Envoy's keep. When the claim is released while the notice waits there, the core asks a start only:
the publish went out at the raise. #9473's "pause's hold" (`smPaused`, `:1196-1209`) is this row
too: the pause it records has ended (`ended_at` set), and the pause left the claim released. -/
theorem released_delivers_and_starts :
    lastEffects [ctlUp, role1 startable, .raise 1 r1 .plain 0] = [.deliver 1 1 1 10, .start 1 r1] ∧
    waiting [ctlUp, role1 startable, .raise 1 r1 .plain 0] = [(1, r1)] ∧
    lastEffects (raised ++ [.holder r1 startable 1]) = [.start 1 r1] ∧
    waiting (raised ++ [.holder r1 startable 1]) = [(1, r1)] := by
  decide

/--
info: 'Notice.ConflictRows.released_delivers_and_starts' does not depend on any axioms
-/
#guard_msgs in #print axioms released_delivers_and_starts

/-- #9473's active pause (`smActivePause`, and a case whose model state is paused,
`stall_model_delivery_test.go:1211-1238`): the project is paused. Core input: the role's holder not
eligible, whatever its state. With the controller running and eligible, the core sends the notice to
the controller at once: at the raise, and when the pause comes while the notice waits at the role,
its publish answered. -/
theorem paused_to_controller :
    (∀ st ∈ states,
      lastEffects [ctlUp, role1 ⟨st, false⟩, .raise 1 r1 .plain 0] = [.escalate 1 1 10] ∧
      waiting [ctlUp, role1 ⟨st, false⟩, .raise 1 r1 .plain 0] = [(1, .controller)] ∧
      lastEffects (answered ++ [.holder r1 ⟨st, false⟩ 2]) = [.escalate 1 2 10] ∧
      waiting (answered ++ [.holder r1 ⟨st, false⟩ 2]) = [(1, .controller)]) := by
  decide

/--
info: 'Notice.ConflictRows.paused_to_controller' does not depend on any axioms
-/
#guard_msgs in #print axioms paused_to_controller

/-- The paused row's second half: the controller is paused too (not eligible, whatever its state).
At the raise the core writes the notice into the outage item, holds nothing and publishes to no
controller. `paused_controller_first_never_published` gives the pause that comes while the notice
waits at the role. -/
theorem paused_with_controller_to_outage :
    ∀ st ∈ states, ∀ ct ∈ states,
      lastEffects [.holder .controller ⟨ct, false⟩ 0, role1 ⟨st, false⟩, .raise 1 r1 .plain 0] =
        [.outage 1] ∧
      waiting [.holder .controller ⟨ct, false⟩ 0, role1 ⟨st, false⟩, .raise 1 r1 .plain 0] = [] := by
  decide

/--
info: 'Notice.ConflictRows.paused_with_controller_to_outage' does not depend on any axioms
-/
#guard_msgs in #print axioms paused_with_controller_to_outage

/-- One project pause makes the owner and the controller not eligible (R14; `State.lean`'s
`Holder`). The runner tells the core the controller's holder event first, and then each role's. While
the notice waits at the owner, its publish answered, the controller's event changes nothing, since
the owner still takes the notice; the owner's event writes it into the outage item. No event of the
run publishes the notice to the controller. -/
theorem paused_controller_first_never_published :
    lastEffects (answered ++ [ctlPaused]) = [] ∧
    waiting (answered ++ [ctlPaused]) = [(1, r1)] ∧
    lastEffects (answered ++ [ctlPaused, rolePaused]) = [.outage 1] ∧
    waiting (answered ++ [ctlPaused, rolePaused]) = [] ∧
    ∀ i ∈ List.range 6, ∀ f ∈ effectsAt step l (answered ++ [ctlPaused, rolePaused]) i,
      f.escalates 1 = false := by
  decide

/--
info: 'Notice.ConflictRows.paused_controller_first_never_published' depends on axioms: [propext]
-/
#guard_msgs in #print axioms paused_controller_first_never_published

/-- Why the runner tells the controller's pause first: told the other way, the owner's event sends
the notice to the paused controller (attempt 2), and once Envoy answers that publish, the notice
goes into the outage item. -/
theorem paused_owner_first_publishes :
    lastEffects (answered ++ [rolePaused]) = [.escalate 1 2 10] ∧
    lastEffects (answered ++ [rolePaused, ctlPaused]) = [] ∧
    lastEffects (answered ++ [rolePaused, ctlPaused, .result 1 2 .held 2]) = [.outage 1] ∧
    waiting (answered ++ [rolePaused, ctlPaused, .result 1 2 .held 2]) = [] := by
  decide

/--
info: 'Notice.ConflictRows.paused_owner_first_publishes' does not depend on any axioms
-/
#guard_msgs in #print axioms paused_owner_first_publishes

end Notice.ConflictRows
