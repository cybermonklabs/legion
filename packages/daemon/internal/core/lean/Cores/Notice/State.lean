/-!
# The notice core's state, events and effects

A notice holds no obligation (INFRA-3570 R42, spec v107: "The daemon holds no obligation for these
waits, which changes R7 of dispatch://INFRA-6532/spec"). A pure notice core decides each notice
from its recipient, the state of the recipient's holder and the clock (INFRA-6532 R14, as LEGION
aligned it on 2026-12-17 22:36Z). It delivers the notice to its recipient, a role or the project's
controller. Where Legion cannot start the recipient, where the recipient refuses it, and where it
reached no session within Envoy's one-hour keep, the core writes the notice on its issue as a
Dispatch message, and the deployment's alert route takes one alert of it (one post in
#fleet-alerts), as R42's upgrade exception already did. So each notice reaches one of two places:
its recipient, or its issue page with one alert.

No agent carries a notice for another, the controller included (the owner's answer of 2026-12-19
00:47:49Z, by his proxy, citing his words of 12-05: the controller "should not be the one responding
to outages" and "should not be an agent that ferries messages",
dispatch://INFRA-3570/ask/fb707f6b-8ac2-4358-a1b5-74b32d43ce39). LEGION's restatement of 00:49Z
removed the controller as a carrier, and its ruling of 00:52-00:59Z removed R7's controller point,
so a notice addressed to the controller follows the same rule as any other: published to the
controller where Legion can start it, else onto its issue page with one alert. The notice core
writes nothing into the project's outage item any more; that item stays in the composed table core,
for obligations at their outage point.

The issue-page write is the runner's obligation, which the guarantee rests on: the daemon queues the
message as an outbox row of its own, in the transaction that settles the effect, and that row's
executor posts it, retried until Dispatch takes it (`noticeOnIssue`,
`internal/daemon/notice_core.go:313-322` and `:840-855` on `origin/infra-3570/notice-core`
`d9ea37c8`). So the core reads the effect as done once the runner settles it. Dispatch refuses such
a post for good in two cases (`permanentRefusal`, `outbox.go:1165-1169`): an issue Dispatch does not
have (`ISSUE_NOT_FOUND`), and a block over Dispatch's limit, which the runner removes by cutting the
post under that limit. A refused post of a moved notice ends its row and queues nothing further: no
`message-refused` notice to the issue's architect, which would move onto the same issue and be
refused again, but one ERROR log line. Its alert, which already went, is then its one word
(LEGION's runner decision for NoticeCore, 2026-12-19; no change to the core).

This module holds one project's state. Every identity is a `Nat`: a notice's id (producer-qualified
in Go, so two producers never share one), a role, a time in milliseconds of runner time.

- `Target`: whom a notice is addressed to: a role the producer names (for an architect notice, the
  architect today's owner walk finds, `notice_routing.go:373-386`), or the project's controller.
- `Kind`: `upgrade` is R42's upgrade exception, a held stale-plugin refresh or a pod notice
  (`workspace-kept`, `workspace-taken`), which never goes to the controller; every other notice is
  `plain`.
- `Holder`: what the core was last told of a role's holder: its `HolderState` and whether its
  issue is eligible (R14: "An owner is eligible when its issue is in the workflow, neither in
  backlog nor without its `legion` label, with no issue above it in backlog or without that label,
  and its project is not paused"). For the controller, eligible is its project not paused (R42: "A
  person stops the controller by pausing its project").
- `Notice`: one notice the core holds: published to its recipient (`Notice.target`) and not yet
  taken by a session there. `attempts` counts its publishes; `sent` is when its first publish went
  out, so its bound ends at `sent` plus `Limits.bound`; `awaiting` says its current publish has no
  answer yet (#10368).
- `expired`: Envoy's dead letter of a notice's kept copy (#10289's `keep_for`: a daemon's kept copy
  that no session takes goes back to the daemon as a dead letter). LEGION decided at 2026-12-18
  04:39Z that the core sends a notice on from its recipient on that dead letter, and keeps its own
  bound only for when no dead letter comes; at 08:25Z, the same at the controller.
- `taken`: Envoy's receipt that a session took a notice, sent once the holder's session consumer
  acknowledged the frame: the one input that ends a notice as taken (LEGION, 2026-12-18 08:25Z, and
  for #10420 at 15:35Z and 15:58Z). A publish answered 200 `holder` (`Outcome.stored`) still owes it.
-/

namespace Notice

abbrev Time := Nat
abbrev Id := Nat
abbrev Role := Nat

/-- Whom a notice goes to: a role its producer names, or the project's controller. -/
inductive Target where
  | role (r : Role)
  | controller
  deriving DecidableEq, Repr

/-- `upgrade`: R42's upgrade exception, a held stale-plugin refresh or a pod notice; `plain`: every
other notice. -/
inductive Kind where
  | plain
  | upgrade
  deriving DecidableEq, Repr

/-- The state of a role's holder, as the sessions core and admission report it.

- `running`: a session of the role runs (R42's "running").
- `startable`: no session runs, and Legion can start one (R42: "The daemon starts, restarts or
  stops sessions until the two states match, under the admission ceiling of R39").
- `notStartable`: Legion cannot start one: its start failed (R42's "failed to start"), its role or
  model is gone, or its claim failed or retired.
- `suspended`: today's suspension by the controller, an operator or admission. R42 deletes it ("no
  suspension from any source"); until then the core reads it as a holder Legion cannot start.
- `notAdmitted`: its tree waits in the admission line with no slot.
- `none`: no holder and no claim. -/
inductive HolderState where
  | running
  | startable
  | notStartable
  | suspended
  | notAdmitted
  | none
  deriving DecidableEq, Repr

structure Holder where
  state : HolderState
  eligible : Bool
  deriving DecidableEq, Repr

/-- What the core knows of a role it was told nothing of: no holder, not eligible. -/
def Holder.absent : Holder := ⟨.none, false⟩

structure Notice where
  id : Id
  /-- The recipient its producer named. -/
  to : Target
  kind : Kind
  created : Time
  /-- Its publishes so far; a result names the publish it answers by this count. -/
  attempts : Nat
  /-- When its first publish went out: its bound ends at `sent` plus `Limits.bound`. -/
  sent : Time
  /-- Its current publish has no answer yet: set by the publish of its current attempt (a `deliver`
  or an `escalate`), cleared by Envoy's answer to that attempt. A notice that awaits an answer stays
  put: no move until that publish is answered (ProtocolModels' Quint model, #10368, as LEGION
  relayed it on 2026-12-18), so the core never moves a notice while its copy may be in flight to
  its recipient, across a daemon restart between the publish and its answer too. -/
  awaiting : Bool
  deriving DecidableEq, Repr

/-- Where a notice waits: its recipient. No notice goes on to another agent (the owner's answer of
2026-12-19), so this is `to`; the statements name it as the target its publishes go to and its
bound counts at. -/
def Notice.target (x : Notice) : Target := x.to

structure State where
  /-- The notices the core holds, in the order they came. -/
  notices : List Notice
  /-- Each role's holder as last told, newest first. -/
  holders : List (Role × Holder)
  /-- The project's controller's holder. -/
  controller : Holder
  /-- The clock: the latest runner time of an event. -/
  now : Time
  deriving DecidableEq, Repr

def State.init : State := ⟨[], [], Holder.absent, 0⟩

/-- Why a target's session or Envoy's listener refused a publish: the holder does not take the
notice's delivery mode (`notify.ErrRefusedByHolder`), the listener's NATS grant denied the forward
(`notify.ErrPublishDenied`), or the listener refused the message itself
(`notify.ErrMessageRefused`). -/
inductive Refusal where
  | mode
  | denied
  | message
  deriving DecidableEq, Repr

/-- What Envoy answered one publish. No answer says a session took the publish: only Envoy's take
receipt does (`Event.taken`; LEGION for #10420, 2026-12-18 15:35Z and 15:58Z). The core's publishes
are the daemon's own, sent under its session `legion-daemon:<P>` (`WithSourceSession`,
`internal/daemon/workflow_supervision_attach.go:101`), which is what earns them a 200 `holder`
answer and a take receipt at all (LEGION's relay of #10420).

- `stored`: Envoy answered 200 `holder`: the stream stored the publish on the holder's agent
  subject, and the holder's receipt is owed. Today's daemon reads it as a session having taken the
  notice (`noticeOutcome`, `internal/daemon/notice_core.go:366-367` on `origin/infra-3570/notice-core`
  `53fce86d`; ported as `Stored` at `5e58256c`, `:381-382`); the holder can lose the role before
  its session acknowledges the frame, so the core reads it as `held` (LEGION, 15:35Z). It takes the
  codec's tag 0, where `reached` was.
- `held`: Envoy may hold the message, and no session took it yet. It is Envoy's kept answer (202),
  a lost answer (`notify.ErrAnswerLost`), and the 503 whose code is `maybe_stored`, which a role
  send whose publish went out unacknowledged gets (`listenerwire.CodeMaybeStored`,
  `packages/envoy/listenerwire/listenerwire.go:136-142`; `send_role.go:274-276` on
  `origin/infra-3570/notice-core` `5e58256c`). A send that may have stored is never the 504
  (LEGION's relay of #10420), so the core holds it and republishes none of it: a repeat could
  double-send.
- `refused`: the target's session or the listener refused it, for a `Refusal`.
- `failed`: the publish did not reach Envoy, or the send stored nothing: the 504
  `RoleSendFailure`, whose reason is `delivery_failed` (`listenerwire.go:894-899`; an earlier
  release also answered `receipt_timeout`, which a send that may have stored no longer gets). -/
inductive Outcome where
  | stored
  | held
  | refused (why : Refusal)
  | failed
  deriving DecidableEq, Repr

/-- The core's inputs. Each carries its runner time.

- `raise`: a producer raises notice `n` to `to`, of kind `k`.
- `result`: Envoy's answer to publish `attempt` of notice `n`.
- `holder`: the state of `t`'s holder changed to `h` (the controller's too).
- `tick`: the runner's clock event.
- `expired`: Envoy's dead letter of notice `n`'s copy kept for target `t` (its recipient's role, or
  the controller): Envoy dropped the copy it kept for that target, and no session took it
  (`endKeptCopyWithDeadLetter`, `packages/envoy/cmd/listener/role_keep.go:2562-2607` on #10289's
  head `2d385593`, which writes the drop's claim to the lane's cursor before it publishes the dead
  letter, `endKeptCopyWithPublish`, `:2654-2680`). The daemon reads it on the reports subject of
  its own project, `notifications.legion.<P>.reports` (LEGION's relay of #10420; I did not find
  that subject in the code on `origin/infra-3570/notice-core` `5e58256c`). The dead letter names
  the copy's key, which names the notice, and its role topic, which names the target.
- `taken`: Envoy's receipt that a session of target `t` took notice `n`: Envoy sends it only once
  the holder's session consumer acknowledged the frame, whether the frame came from the holder's
  agent subject (a publish answered `stored`) or from the role's kept lane, a later holder's take or
  a takeover's copy (LEGION, 2026-12-18 08:25Z; for #10420, 15:35Z and 15:58Z: "a take receipt
  means delivered"). Envoy sends it for a daemon's publish under its own session, and the daemon
  reads it on `notifications.legion.<P>.reports`, as it reads a dead letter. It is the one input
  that says a session took a notice. Today's listener sends no such receipt (`role_keep.go:1631`:
  "no holder answers a receipt"); LEGION's NoticeCore lane adds it to Envoy. -/
inductive Event where
  | raise (n : Id) (to : Target) (k : Kind) (at_ : Time)
  | result (n : Id) (attempt : Nat) (o : Outcome) (at_ : Time)
  | holder (t : Target) (h : Holder) (at_ : Time)
  | tick (at_ : Time)
  | expired (n : Id) (t : Target) (at_ : Time)
  | taken (n : Id) (t : Target) (at_ : Time)
  deriving DecidableEq, Repr

def Event.time : Event → Time
  | .raise _ _ _ t | .result _ _ _ t | .holder _ _ t | .tick t | .expired _ _ t | .taken _ _ t => t

/-- The core's outputs.

- `deliver`: publish `attempt` of notice `n` to role `r`'s topic, asking Envoy to keep it for
  `keepFor`: the time left of the notice's keep, its first publish plus `Limits.keep` less the clock
  (ProtocolModels' Quint model, #10368, as LEGION relayed its fault and chose the fix on
  2026-12-18).
- `start`: a session of `t` is wanted for notice `n` (design row 21: "A session started for a
  message stays wanted until its first turn ends").
- `escalate`: publish `attempt` of notice `n`, addressed to the project's controller, to the
  controller, asking Envoy to keep it for `keepFor`, the time left of its keep. Only a notice
  addressed to the controller is published there, and only while the controller takes it
  (`Cores.Notice.Spec.ControllerNeverCarries`).
- `issue`: write notice `n` on its issue as a Dispatch message.
- `alert`: the deployment's alert route takes one alert of notice `n` (one post in #fleet-alerts),
  or the daemon writes the log line where no alert topic is set.

Each publish asks for the time left, never the full keep again, so no copy Envoy keeps outlives the
notice's bound (`Cores.Notice.Spec.KeptWithinBound`). -/
inductive Effect where
  | deliver (n : Id) (r : Role) (attempt : Nat) (keepFor : Time)
  | start (n : Id) (t : Target)
  | escalate (n : Id) (attempt : Nat) (keepFor : Time)
  | issue (n : Id)
  | alert (n : Id)
  deriving DecidableEq, Repr

/-- The core's allowances.

- `keep`: Envoy's keep, the time a published message waits for a session of its role (design row
  22, which kept Envoy's keep; `roleKeepWindow`, one hour,
  `packages/envoy/cmd/listener/role_keep.go:53`, the most a daemon's `keep_for` may ask,
  `send_role.go:189-204` on #10289's head `2d385593`).
- `lag`: Envoy's longest lag from a kept copy's keep end to its drop. Envoy keeps a copy from its
  store time, which is at or after the daemon's publish, until `keptCopyDeadline` (store time plus
  the keep, `role_keep.go:69-76`), and drops it at the first walk after that end
  (`keptCopyExpired`, `role_keep.go:78-84`), with its dead letter after the drop's claim
  (`endKeptCopyWithPublish`, `role_keep.go:2654-2680`). The walk runs at the next claim, keep or
  registration of the role, or else at the sweep, every `roleWakeInterval` (5 minutes,
  `wake.go:188`) at a phase of that interval (`startKeptRoleSweep`, `main.go:2528-2529`;
  `startSweep`, `main.go:2704-2720`). The code sets no hard bound past that: a pass waits for a
  slot of 16 handovers (`roleKeepSweepHandovers`, `role_keep_sweep.go:36`), a handover runs up to 10
  minutes (`roleKeepHandoverWindow`, `role_keep.go:229`), a walk scans 200 copies
  (`roleKeepScanMax`, `role_keep.go:100`), and a listener that is down walks nothing. The one
  bound the code names is the age it reports at WARN: a copy an hour past its window is "one no
  handover ends" (`keptCopySweepWarnAge`, `role_keep_sweep.go:38-46`). So `lag` is a parameter:
  every statement holds for every lag, and `EnvoyKeeps` assumes of Envoy that it drops each copy
  by its publish's time plus `keep` plus `lag`. LEGION chose the deployed lag at 2026-12-18 08:25Z:
  one hour, that warning's age; the sweep's WARN at that age is the production signal that a copy
  outlived the bound.
- `grain`: the unit of the keep Envoy takes. Envoy takes `keep_for` only in whole minutes, from one
  minute up (`ParseKeepFor`, `packages/envoy/internal/bus/kept_expiry.go:69-81` on `origin/main`
  `6ad3bb3e`, which holds #10289), and keys its kept lanes by those minutes
  (`keptRoleForSubject`, `stream.go:566-570`). So each keep a publish asks for is the keep left
  floored to the grain (`Limits.floor`), and a publish goes only while at least one grain is left
  (NoticeCore's port of LEGION's keep-left rule in Envoy's units, 2026-12-18). One minute
  deployed; 1 ms in the tables, where flooring changes nothing.

The core's bound is `keep + lag`: it sends a notice on from its recipient on Envoy's dead letter of
the recipient's copy (LEGION, 2026-12-18 04:39Z for a role, 08:25Z for the controller), and at
`keep + lag` only where no dead letter came. -/
structure Limits where
  keep : Time
  lag : Time
  grain : Time
  deriving DecidableEq, Repr

/-- Envoy's one-hour keep, the hour `keptCopySweepWarnAge` names (`role_keep_sweep.go:38-46`), the
deployed lag LEGION chose, and Envoy's one-minute grain. -/
def Limits.default : Limits := ⟨3_600_000, 3_600_000, 60_000⟩

/-- `t` floored to a whole number of grains (`t` itself where the grain is 1; 0 where it is 0). -/
def Limits.floor (l : Limits) (t : Time) : Time := t / l.grain * l.grain

/-- Limits whose keep Envoy can take: a grain above 0, and a keep of at least one grain and a whole
number of grains (Envoy's one hour is sixty minutes). -/
def Limits.Grained (l : Limits) : Prop := 0 < l.grain ∧ l.grain ≤ l.keep ∧ l.keep % l.grain = 0

instance (l : Limits) : Decidable l.Grained := by unfold Limits.Grained; infer_instance

/-- The core's bound at target `t`: Envoy's keep plus its longest expiry lag, where the core waits
for Envoy's dead letter of `t`'s copy. It is the same at every target; it names the target so that a
statement reads which recipient it bounds. -/
def Limits.bound (l : Limits) (_t : Target) : Time := l.keep + l.lag

/-- The first notice of id `n`. -/
def find (n : Id) : List Notice → Option Notice
  | [] => none
  | x :: xs => if x.id = n then some x else find n xs

/-- The newest holder told of role `r`. -/
def lookup (r : Role) : List (Role × Holder) → Option Holder
  | [] => none
  | (q, h) :: hs => if q = r then some h else lookup r hs

/-- What the core was last told of `t`'s holder. -/
def holderOf (s : State) : Target → Holder
  | .controller => s.controller
  | .role r => (lookup r s.holders).getD Holder.absent

/-- The ids of the notices `s` holds are distinct. -/
def Unique (s : State) : Prop := (s.notices.map Notice.id).Nodup

end Notice
