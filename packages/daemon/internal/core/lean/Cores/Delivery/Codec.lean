import Cores.Codec
import Cores.Delivery.Types

/-!
# `Delivery.Codec`: the C1 encoding of every type of the delivery core

Each instance writes the fields in the order the Go struct declares them, as
`internal/core/delivery/leancopy` writes them, and `get_put` proves that reading undoes writing.
-/

namespace Delivery

open Codec

instance : Wire Obs where
  put x rest :=
    Wire.put x.conn <|
    Wire.put x.frame <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure (⟨f1, f2⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Obs where
  mark p x := ⟨Mark.mark (p + 1) x.conn,
    Mark.mark (p + 2) x.frame⟩

instance : Wire RoleEntry where
  put x rest :=
    Wire.put x.role <|
    Wire.put x.given <|
    Wire.put x.served <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark RoleEntry where
  mark p x := ⟨Mark.mark (p + 1) x.role,
    Mark.mark (p + 2) x.given,
    Mark.mark (p + 3) x.served⟩

instance : Wire Facts where
  put x rest :=
    Wire.put x.launch <|
    Wire.put x.ready <|
    Wire.put x.sendable <|
    Wire.put x.recipient <|
    Wire.put x.blocked <|
    Wire.put x.frozen <|
    Wire.put x.controller <|
    Wire.put x.owner <|
    Wire.put x.owners <|
    Wire.put x.waiting <|
    Wire.put x.role <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    let (f10, bs) ← Wire.get bs
    let (f11, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9, f10, f11⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Facts where
  mark p x := ⟨Mark.mark (p + 1) x.launch,
    Mark.mark (p + 2) x.ready,
    Mark.mark (p + 3) x.sendable,
    Mark.mark (p + 4) x.recipient,
    Mark.mark (p + 5) x.blocked,
    Mark.mark (p + 6) x.frozen,
    Mark.mark (p + 7) x.controller,
    Mark.mark (p + 8) x.owner,
    Mark.mark (p + 9) x.owners,
    Mark.mark (p + 10) x.waiting,
    Mark.mark (p + 11) x.role⟩

instance : Wire Work where
  put x rest :=
    Wire.put x.busy <|
    Wire.put x.owes <|
    Wire.put x.queued <|
    Wire.put x.quiet <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Work where
  mark p x := ⟨Mark.mark (p + 1) x.busy,
    Mark.mark (p + 2) x.owes,
    Mark.mark (p + 3) x.queued,
    Mark.mark (p + 4) x.quiet⟩

instance : Wire Session where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.known <|
    Wire.put x.facts <|
    Wire.put x.launch <|
    Wire.put x.up <|
    Wire.put x.activity <|
    Wire.put x.turnBy <|
    Wire.put x.turn <|
    Wire.put x.turnAt <|
    Wire.put x.lastStep <|
    Wire.put x.seen <|
    Wire.put x.background <|
    Wire.put x.asked <|
    Wire.put x.compact <|
    Wire.put x.promptFailures <|
    Wire.put x.promptRetires <|
    Wire.put x.endToTell <|
    Wire.put x.endOOM <|
    Wire.put x.abandoned <|
    Wire.put x.entries <|
    Wire.put x.needs <|
    Wire.put x.told <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    let (f10, bs) ← Wire.get bs
    let (f11, bs) ← Wire.get bs
    let (f12, bs) ← Wire.get bs
    let (f13, bs) ← Wire.get bs
    let (f14, bs) ← Wire.get bs
    let (f15, bs) ← Wire.get bs
    let (f16, bs) ← Wire.get bs
    let (f17, bs) ← Wire.get bs
    let (f18, bs) ← Wire.get bs
    let (f19, bs) ← Wire.get bs
    let (f20, bs) ← Wire.get bs
    let (f21, bs) ← Wire.get bs
    let (f22, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9, f10, f11, f12, f13, f14, f15, f16, f17, f18, f19, f20, f21, f22⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Session where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.known,
    Mark.mark (p + 3) x.facts,
    Mark.mark (p + 4) x.launch,
    Mark.mark (p + 5) x.up,
    Mark.mark (p + 6) x.activity,
    Mark.mark (p + 7) x.turnBy,
    Mark.mark (p + 8) x.turn,
    Mark.mark (p + 9) x.turnAt,
    Mark.mark (p + 10) x.lastStep,
    Mark.mark (p + 11) x.seen,
    Mark.mark (p + 12) x.background,
    Mark.mark (p + 13) x.asked,
    Mark.mark (p + 14) x.compact,
    Mark.mark (p + 15) x.promptFailures,
    Mark.mark (p + 16) x.promptRetires,
    Mark.mark (p + 17) x.endToTell,
    Mark.mark (p + 18) x.endOOM,
    Mark.mark (p + 19) x.abandoned,
    Mark.mark (p + 20) x.entries,
    Mark.mark (p + 21) x.needs,
    Mark.mark (p + 22) x.told⟩

instance : Wire Assignment where
  put x rest :=
    Wire.put x.phase <|
    Wire.put x.generation <|
    Wire.put x.entry <|
    Wire.put x.planTask <|
    Wire.put x.phaseAssignment <|
    Wire.put x.revision <|
    Wire.put x.startAt <|
    Wire.put x.adopts <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Assignment where
  mark p x := ⟨Mark.mark (p + 1) x.phase,
    Mark.mark (p + 2) x.generation,
    Mark.mark (p + 3) x.entry,
    Mark.mark (p + 4) x.planTask,
    Mark.mark (p + 5) x.phaseAssignment,
    Mark.mark (p + 6) x.revision,
    Mark.mark (p + 7) x.startAt,
    Mark.mark (p + 8) x.adopts⟩

instance : Wire Invocation where
  put x rest :=
    Wire.put x.id <|
    Wire.put x.lastSend <|
    Wire.put x.launch <|
    Wire.put x.rendered <|
    Wire.put x.digest <|
    Wire.put x.prepared <|
    Wire.put x.accepted <|
    Wire.put x.sawStart <|
    Wire.put x.refusalTold <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Invocation where
  mark p x := ⟨Mark.mark (p + 1) x.id,
    Mark.mark (p + 2) x.lastSend,
    Mark.mark (p + 3) x.launch,
    Mark.mark (p + 4) x.rendered,
    Mark.mark (p + 5) x.digest,
    Mark.mark (p + 6) x.prepared,
    Mark.mark (p + 7) x.accepted,
    Mark.mark (p + 8) x.sawStart,
    Mark.mark (p + 9) x.refusalTold⟩

instance : Wire Task where
  put x rest :=
    Wire.put x.id <|
    Wire.put x.agent <|
    Wire.put x.seq <|
    Wire.put x.run <|
    Wire.put x.role <|
    Wire.put x.entry <|
    Wire.put x.newsOnly <|
    Wire.put x.wait <|
    Wire.put x.assignment <|
    Wire.put x.phase <|
    Wire.put x.sends <|
    Wire.put x.inv <|
    Wire.put x.closed <|
    Wire.put x.effect <|
    Wire.put x.started <|
    Wire.put x.doubt <|
    Wire.put x.sendAt <|
    Wire.put x.deadline <|
    Wire.put x.providerErrors <|
    Wire.put x.interrupted <|
    Wire.put x.note <|
    Wire.put x.withdrawn <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    let (f10, bs) ← Wire.get bs
    let (f11, bs) ← Wire.get bs
    let (f12, bs) ← Wire.get bs
    let (f13, bs) ← Wire.get bs
    let (f14, bs) ← Wire.get bs
    let (f15, bs) ← Wire.get bs
    let (f16, bs) ← Wire.get bs
    let (f17, bs) ← Wire.get bs
    let (f18, bs) ← Wire.get bs
    let (f19, bs) ← Wire.get bs
    let (f20, bs) ← Wire.get bs
    let (f21, bs) ← Wire.get bs
    let (f22, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9, f10, f11, f12, f13, f14, f15, f16, f17, f18, f19, f20, f21, f22⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Task where
  mark p x := ⟨Mark.mark (p + 1) x.id,
    Mark.mark (p + 2) x.agent,
    Mark.mark (p + 3) x.seq,
    Mark.mark (p + 4) x.run,
    Mark.mark (p + 5) x.role,
    Mark.mark (p + 6) x.entry,
    Mark.mark (p + 7) x.newsOnly,
    Mark.mark (p + 8) x.wait,
    Mark.mark (p + 9) x.assignment,
    Mark.mark (p + 10) x.phase,
    Mark.mark (p + 11) x.sends,
    Mark.mark (p + 12) x.inv,
    Mark.mark (p + 13) x.closed,
    Mark.mark (p + 14) x.effect,
    Mark.mark (p + 15) x.started,
    Mark.mark (p + 16) x.doubt,
    Mark.mark (p + 17) x.sendAt,
    Mark.mark (p + 18) x.deadline,
    Mark.mark (p + 19) x.providerErrors,
    Mark.mark (p + 20) x.interrupted,
    Mark.mark (p + 21) x.note,
    Mark.mark (p + 22) x.withdrawn⟩

instance : Wire Attempt where
  put x rest :=
    Wire.put x.n <|
    Wire.put x.recipient <|
    Wire.put x.launch <|
    Wire.put x.effect <|
    Wire.put x.acceptedAt <|
    Wire.put x.shown <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Attempt where
  mark p x := ⟨Mark.mark (p + 1) x.n,
    Mark.mark (p + 2) x.recipient,
    Mark.mark (p + 3) x.launch,
    Mark.mark (p + 4) x.effect,
    Mark.mark (p + 5) x.acceptedAt,
    Mark.mark (p + 6) x.shown⟩

instance : Wire Notice where
  put x rest :=
    Wire.put x.id <|
    Wire.put x.to <|
    Wire.put x.issue <|
    Wire.put x.seq <|
    Wire.put x.route <|
    Wire.put x.phase <|
    Wire.put x.attempt <|
    Wire.put x.attempts <|
    Wire.put x.retryAt <|
    Wire.put x.telling <|
    Wire.put x.cause <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    let (f10, bs) ← Wire.get bs
    let (f11, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9, f10, f11⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Notice where
  mark p x := ⟨Mark.mark (p + 1) x.id,
    Mark.mark (p + 2) x.to,
    Mark.mark (p + 3) x.issue,
    Mark.mark (p + 4) x.seq,
    Mark.mark (p + 5) x.route,
    Mark.mark (p + 6) x.phase,
    Mark.mark (p + 7) x.attempt,
    Mark.mark (p + 8) x.attempts,
    Mark.mark (p + 9) x.retryAt,
    Mark.mark (p + 10) x.telling,
    Mark.mark (p + 11) x.cause⟩

instance : Wire Owed where
  put x rest :=
    Wire.put x.kind <|
    Wire.put x.subject <|
    Wire.put x.episode <|
    Wire.put x.carrier <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Owed where
  mark p x := ⟨Mark.mark (p + 1) x.kind,
    Mark.mark (p + 2) x.subject,
    Mark.mark (p + 3) x.episode,
    Mark.mark (p + 4) x.carrier⟩

instance : Wire Pending where
  put x rest :=
    Wire.put x.id <|
    Wire.put x.kind <|
    Wire.put x.begun <|
    Wire.put x.cancel <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Pending where
  mark p x := ⟨Mark.mark (p + 1) x.id,
    Mark.mark (p + 2) x.kind,
    Mark.mark (p + 3) x.begun,
    Mark.mark (p + 4) x.cancel⟩

instance : Wire State where
  put x rest :=
    Wire.put x.now <|
    Wire.put x.alarm <|
    Wire.put x.lastEffect <|
    Wire.put x.lastSeq <|
    Wire.put x.lastEpisode <|
    Wire.put x.sessions <|
    Wire.put x.tasks <|
    Wire.put x.notices <|
    Wire.put x.owed <|
    Wire.put x.pending <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    let (f10, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9, f10⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark State where
  mark p x := ⟨Mark.mark (p + 1) x.now,
    Mark.mark (p + 2) x.alarm,
    Mark.mark (p + 3) x.lastEffect,
    Mark.mark (p + 4) x.lastSeq,
    Mark.mark (p + 5) x.lastEpisode,
    Mark.mark (p + 6) x.sessions,
    Mark.mark (p + 7) x.tasks,
    Mark.mark (p + 8) x.notices,
    Mark.mark (p + 9) x.owed,
    Mark.mark (p + 10) x.pending⟩

instance : Wire RoleBound where
  put x rest :=
    Wire.put x.role <|
    Wire.put x.bound <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure (⟨f1, f2⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark RoleBound where
  mark p x := ⟨Mark.mark (p + 1) x.role,
    Mark.mark (p + 2) x.bound⟩

instance : Wire Limits where
  put x rest :=
    Wire.put x.startBound <|
    Wire.put x.deliverBound <|
    Wire.put x.noticeBound <|
    Wire.put x.turnBound <|
    Wire.put x.resultBound <|
    Wire.put x.probeInterval <|
    Wire.put x.publishRetry <|
    Wire.put x.promptFailureLimit <|
    Wire.put x.promptRetireLimit <|
    Wire.put x.providerRetryFirst <|
    Wire.put x.providerRetryMax <|
    Wire.put x.stallBounds <|
    Wire.put x.controllerTurnBound <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    let (f10, bs) ← Wire.get bs
    let (f11, bs) ← Wire.get bs
    let (f12, bs) ← Wire.get bs
    let (f13, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9, f10, f11, f12, f13⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Limits where
  mark p x := ⟨Mark.mark (p + 1) x.startBound,
    Mark.mark (p + 2) x.deliverBound,
    Mark.mark (p + 3) x.noticeBound,
    Mark.mark (p + 4) x.turnBound,
    Mark.mark (p + 5) x.resultBound,
    Mark.mark (p + 6) x.probeInterval,
    Mark.mark (p + 7) x.publishRetry,
    Mark.mark (p + 8) x.promptFailureLimit,
    Mark.mark (p + 9) x.promptRetireLimit,
    Mark.mark (p + 10) x.providerRetryFirst,
    Mark.mark (p + 11) x.providerRetryMax,
    Mark.mark (p + 12) x.stallBounds,
    Mark.mark (p + 13) x.controllerTurnBound⟩

instance : Wire TaskReady where
  put x rest :=
    Wire.put x.task <|
    Wire.put x.agent <|
    Wire.put x.run <|
    Wire.put x.role <|
    Wire.put x.entry <|
    Wire.put x.resend <|
    Wire.put x.newsOnly <|
    Wire.put x.wait <|
    Wire.put x.assignment <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark TaskReady where
  mark p x := ⟨Mark.mark (p + 1) x.task,
    Mark.mark (p + 2) x.agent,
    Mark.mark (p + 3) x.run,
    Mark.mark (p + 4) x.role,
    Mark.mark (p + 5) x.entry,
    Mark.mark (p + 6) x.resend,
    Mark.mark (p + 7) x.newsOnly,
    Mark.mark (p + 8) x.wait,
    Mark.mark (p + 9) x.assignment⟩

instance : Wire Withdrawn where
  put x rest :=
    Wire.put x.id <|
    Wire.put x.why <|
    Wire.put x.agent <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Withdrawn where
  mark p x := ⟨Mark.mark (p + 1) x.id,
    Mark.mark (p + 2) x.why,
    Mark.mark (p + 3) x.agent⟩

instance : Wire NoticeReady where
  put x rest :=
    Wire.put x.notice <|
    Wire.put x.to <|
    Wire.put x.issue <|
    Wire.put x.cause <|
    Wire.put x.telling <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark NoticeReady where
  mark p x := ⟨Mark.mark (p + 1) x.notice,
    Mark.mark (p + 2) x.to,
    Mark.mark (p + 3) x.issue,
    Mark.mark (p + 4) x.cause,
    Mark.mark (p + 5) x.telling⟩

instance : Wire CompactAsked where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.request <|
    Wire.put x.«by» <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark CompactAsked where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.request,
    Mark.mark (p + 3) x.«by»⟩

instance : Wire Connected where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.conn <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Connected where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.conn⟩

instance : Wire Turn where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.obs <|
    Wire.put x.replay <|
    Wire.put x.task <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Turn where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.obs,
    Mark.mark (p + 4) x.replay,
    Mark.mark (p + 5) x.task⟩

instance : Wire Background where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.running <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Background where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.running⟩

instance : Wire PromptResult where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.obs <|
    Wire.put x.task <|
    Wire.put x.send <|
    Wire.put x.agentInvoked <|
    Wire.put x.failed <|
    Wire.put x.completed <|
    Wire.put x.httpStatus <|
    Wire.put x.code <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    let (f10, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9, f10⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark PromptResult where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.obs,
    Mark.mark (p + 4) x.task,
    Mark.mark (p + 5) x.send,
    Mark.mark (p + 6) x.agentInvoked,
    Mark.mark (p + 7) x.failed,
    Mark.mark (p + 8) x.completed,
    Mark.mark (p + 9) x.httpStatus,
    Mark.mark (p + 10) x.code⟩

instance : Wire LateRefusal where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.obs <|
    Wire.put x.task <|
    Wire.put x.send <|
    Wire.put x.code <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark LateRefusal where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.obs,
    Mark.mark (p + 4) x.task,
    Mark.mark (p + 5) x.send,
    Mark.mark (p + 6) x.code⟩

instance : Wire TurnOutcome where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.obs <|
    Wire.put x.refused <|
    Wire.put x.httpStatus <|
    Wire.put x.code <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark TurnOutcome where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.obs,
    Mark.mark (p + 4) x.refused,
    Mark.mark (p + 5) x.httpStatus,
    Mark.mark (p + 6) x.code⟩

instance : Wire NoticeShown where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.notice <|
    Wire.put x.attempt <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark NoticeShown where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.notice,
    Mark.mark (p + 4) x.attempt⟩

instance : Wire Rendered where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.nothing <|
    Wire.put x.digest <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Rendered where
  mark p x := ⟨Mark.mark (p + 1) x.effect,
    Mark.mark (p + 2) x.nothing,
    Mark.mark (p + 3) x.digest⟩

instance : Wire Prepared where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.obs <|
    Wire.put x.outcome <|
    Wire.put x.moved <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Prepared where
  mark p x := ⟨Mark.mark (p + 1) x.effect,
    Mark.mark (p + 2) x.obs,
    Mark.mark (p + 3) x.outcome,
    Mark.mark (p + 4) x.moved⟩

instance : Wire PromptAnswer where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.obs <|
    Wire.put x.outcome <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark PromptAnswer where
  mark p x := ⟨Mark.mark (p + 1) x.effect,
    Mark.mark (p + 2) x.obs,
    Mark.mark (p + 3) x.outcome⟩

instance : Wire AgentState where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.obs <|
    Wire.put x.streaming <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark AgentState where
  mark p x := ⟨Mark.mark (p + 1) x.effect,
    Mark.mark (p + 2) x.obs,
    Mark.mark (p + 3) x.streaming⟩

instance : Wire Published where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.outcome <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure (⟨f1, f2⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Published where
  mark p x := ⟨Mark.mark (p + 1) x.effect,
    Mark.mark (p + 2) x.outcome⟩

instance : Wire Up where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.abandoned <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Up where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.abandoned⟩

instance : Wire Down where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.cause <|
    Wire.put x.oom <|
    Wire.put x.cut <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Down where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.cause,
    Mark.mark (p + 4) x.oom,
    Mark.mark (p + 5) x.cut⟩

instance : Wire AgentFacts where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.facts <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure (⟨f1, f2⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark AgentFacts where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.facts⟩

instance : Wire WorkPoint where
  put x rest :=
    Wire.put x.kind <|
    Wire.put x.subject <|
    Wire.put x.episode <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark WorkPoint where
  mark p x := ⟨Mark.mark (p + 1) x.kind,
    Mark.mark (p + 2) x.subject,
    Mark.mark (p + 3) x.episode⟩

instance : Wire Event where
  put x rest :=
    Wire.put x.kind <|
    Wire.put x.«at» <|
    Wire.put x.effect <|
    Wire.put x.taskReady <|
    Wire.put x.withdrawn <|
    Wire.put x.noticeReady <|
    Wire.put x.compactAsked <|
    Wire.put x.connected <|
    Wire.put x.turn <|
    Wire.put x.background <|
    Wire.put x.promptResult <|
    Wire.put x.lateRefusal <|
    Wire.put x.turnOutcome <|
    Wire.put x.noticeShown <|
    Wire.put x.rendered <|
    Wire.put x.prepared <|
    Wire.put x.promptAnswer <|
    Wire.put x.agentState <|
    Wire.put x.published <|
    Wire.put x.compactOK <|
    Wire.put x.up <|
    Wire.put x.down <|
    Wire.put x.facts <|
    Wire.put x.workPoint <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    let (f10, bs) ← Wire.get bs
    let (f11, bs) ← Wire.get bs
    let (f12, bs) ← Wire.get bs
    let (f13, bs) ← Wire.get bs
    let (f14, bs) ← Wire.get bs
    let (f15, bs) ← Wire.get bs
    let (f16, bs) ← Wire.get bs
    let (f17, bs) ← Wire.get bs
    let (f18, bs) ← Wire.get bs
    let (f19, bs) ← Wire.get bs
    let (f20, bs) ← Wire.get bs
    let (f21, bs) ← Wire.get bs
    let (f22, bs) ← Wire.get bs
    let (f23, bs) ← Wire.get bs
    let (f24, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9, f10, f11, f12, f13, f14, f15, f16, f17, f18, f19, f20, f21, f22, f23, f24⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Event where
  mark p x := ⟨Mark.mark (p + 1) x.kind,
    Mark.mark (p + 2) x.«at»,
    Mark.mark (p + 3) x.effect,
    Mark.mark (p + 4) x.taskReady,
    Mark.mark (p + 5) x.withdrawn,
    Mark.mark (p + 6) x.noticeReady,
    Mark.mark (p + 7) x.compactAsked,
    Mark.mark (p + 8) x.connected,
    Mark.mark (p + 9) x.turn,
    Mark.mark (p + 10) x.background,
    Mark.mark (p + 11) x.promptResult,
    Mark.mark (p + 12) x.lateRefusal,
    Mark.mark (p + 13) x.turnOutcome,
    Mark.mark (p + 14) x.noticeShown,
    Mark.mark (p + 15) x.rendered,
    Mark.mark (p + 16) x.prepared,
    Mark.mark (p + 17) x.promptAnswer,
    Mark.mark (p + 18) x.agentState,
    Mark.mark (p + 19) x.published,
    Mark.mark (p + 20) x.compactOK,
    Mark.mark (p + 21) x.up,
    Mark.mark (p + 22) x.down,
    Mark.mark (p + 23) x.facts,
    Mark.mark (p + 24) x.workPoint⟩

instance : Wire TaskInvocation where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.task <|
    Wire.put x.invocation <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark TaskInvocation where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.task,
    Mark.mark (p + 3) x.invocation⟩

instance : Wire Prepare where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.task <|
    Wire.put x.invocation <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Prepare where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.task,
    Mark.mark (p + 4) x.invocation⟩

instance : Wire Prompt where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.task <|
    Wire.put x.invocation <|
    Wire.put x.send <|
    Wire.put x.digest <|
    Wire.put x.interrupted <|
    Wire.put x.note <|
    Wire.put x.endToTell <|
    Wire.put x.endOOM <|
    Wire.put x.abandoned <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    let (f10, bs) ← Wire.get bs
    let (f11, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9, f10, f11⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Prompt where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.task,
    Mark.mark (p + 4) x.invocation,
    Mark.mark (p + 5) x.send,
    Mark.mark (p + 6) x.digest,
    Mark.mark (p + 7) x.interrupted,
    Mark.mark (p + 8) x.note,
    Mark.mark (p + 9) x.endToTell,
    Mark.mark (p + 10) x.endOOM,
    Mark.mark (p + 11) x.abandoned⟩

instance : Wire AgentLaunch where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure (⟨f1, f2⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark AgentLaunch where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch⟩

instance : Wire Compact where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.request <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Compact where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.request⟩

instance : Wire Publish where
  put x rest :=
    Wire.put x.notice <|
    Wire.put x.attempt <|
    Wire.put x.recipient <|
    Wire.put x.launch <|
    Wire.put x.telling <|
    Wire.put x.cause <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Publish where
  mark p x := ⟨Mark.mark (p + 1) x.notice,
    Mark.mark (p + 2) x.attempt,
    Mark.mark (p + 3) x.recipient,
    Mark.mark (p + 4) x.launch,
    Mark.mark (p + 5) x.telling,
    Mark.mark (p + 6) x.cause⟩

instance : Wire TaskEnded where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.task <|
    Wire.put x.invocation <|
    Wire.put x.completed <|
    Wire.put x.assignment <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark TaskEnded where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.task,
    Mark.mark (p + 3) x.invocation,
    Mark.mark (p + 4) x.completed,
    Mark.mark (p + 5) x.assignment⟩

instance : Wire NoticeCarried where
  put x rest :=
    Wire.put x.notice <|
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.subject <|
    Wire.put x.episode <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark NoticeCarried where
  mark p x := ⟨Mark.mark (p + 1) x.notice,
    Mark.mark (p + 2) x.agent,
    Mark.mark (p + 3) x.launch,
    Mark.mark (p + 4) x.subject,
    Mark.mark (p + 5) x.episode⟩

instance : Wire Need where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.ref <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure (⟨f1, f2⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Need where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.ref⟩

instance : Wire ReplaceAsked where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.when <|
    Wire.put x.reason <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark ReplaceAsked where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.when,
    Mark.mark (p + 4) x.reason⟩

instance : Wire Fail where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.cause <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Fail where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.launch,
    Mark.mark (p + 3) x.cause⟩

instance : Wire WaitEnded where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.cause <|
    Wire.put x.task <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure (⟨f1, f2, f3⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark WaitEnded where
  mark p x := ⟨Mark.mark (p + 1) x.agent,
    Mark.mark (p + 2) x.cause,
    Mark.mark (p + 3) x.task⟩

instance : Wire Effect where
  put x rest :=
    Wire.put x.id <|
    Wire.put x.kind <|
    Wire.put x.agent <|
    Wire.put x.render <|
    Wire.put x.prepare <|
    Wire.put x.prompt <|
    Wire.put x.askState <|
    Wire.put x.compact <|
    Wire.put x.publish <|
    Wire.put x.task <|
    Wire.put x.taskEnded <|
    Wire.put x.«at» <|
    Wire.put x.«open» <|
    Wire.put x.close <|
    Wire.put x.moot <|
    Wire.put x.noticeCarried <|
    Wire.put x.need <|
    Wire.put x.replace <|
    Wire.put x.fail <|
    Wire.put x.work <|
    Wire.put x.waitEnded <| rest
  get bs := do
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    let (f10, bs) ← Wire.get bs
    let (f11, bs) ← Wire.get bs
    let (f12, bs) ← Wire.get bs
    let (f13, bs) ← Wire.get bs
    let (f14, bs) ← Wire.get bs
    let (f15, bs) ← Wire.get bs
    let (f16, bs) ← Wire.get bs
    let (f17, bs) ← Wire.get bs
    let (f18, bs) ← Wire.get bs
    let (f19, bs) ← Wire.get bs
    let (f20, bs) ← Wire.get bs
    let (f21, bs) ← Wire.get bs
    pure (⟨f1, f2, f3, f4, f5, f6, f7, f8, f9, f10, f11, f12, f13, f14, f15, f16, f17, f18, f19, f20, f21⟩, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Effect where
  mark p x := ⟨Mark.mark (p + 1) x.id,
    Mark.mark (p + 2) x.kind,
    Mark.mark (p + 3) x.agent,
    Mark.mark (p + 4) x.render,
    Mark.mark (p + 5) x.prepare,
    Mark.mark (p + 6) x.prompt,
    Mark.mark (p + 7) x.askState,
    Mark.mark (p + 8) x.compact,
    Mark.mark (p + 9) x.publish,
    Mark.mark (p + 10) x.task,
    Mark.mark (p + 11) x.taskEnded,
    Mark.mark (p + 12) x.«at»,
    Mark.mark (p + 13) x.«open»,
    Mark.mark (p + 14) x.close,
    Mark.mark (p + 15) x.moot,
    Mark.mark (p + 16) x.noticeCarried,
    Mark.mark (p + 17) x.need,
    Mark.mark (p + 18) x.replace,
    Mark.mark (p + 19) x.fail,
    Mark.mark (p + 20) x.work,
    Mark.mark (p + 21) x.waitEnded⟩


/-! ## Decode after encode is the identity, for each value that crosses the link -/

theorem state_decode_encode (s : State) : decode (encode s) = some s := decode_encode s
theorem event_decode_encode (e : Event) : decode (encode e) = some e := decode_encode e
theorem effects_decode_encode (es : List Effect) : decode (encode es) = some es := decode_encode es
theorem limits_decode_encode (l : Limits) : decode (encode l) = some l := decode_encode l

/-- info: 'Delivery.state_decode_encode' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms state_decode_encode
/-- info: 'Delivery.event_decode_encode' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms event_decode_encode
/-- info: 'Delivery.effects_decode_encode' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms effects_decode_encode
/-- info: 'Delivery.limits_decode_encode' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms limits_decode_encode

end Delivery
