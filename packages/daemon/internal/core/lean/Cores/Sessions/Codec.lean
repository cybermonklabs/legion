import Cores.Codec
import Cores.Sessions.Types

/-!
# `Sessions.Codec`: the C1 encoding of the sessions core's types

Each structure is its fields in declaration order (`Codec`'s record rule); Go's
`internal/core/sessions/leancopy` writes and reads the same bytes. Each instance proves that reading
undoes writing, and `Mark` marks each field by its place, as `Codec`'s marks say.
-/

namespace Sessions

open Codec

instance : Wire Target where
  put x rest :=
    Wire.put x.pod <|
    Wire.put x.podUID <|
    Wire.put x.volume <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      pod := f0,
      podUID := f1,
      volume := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Target where
  mark p x := {
    pod := Mark.mark (p + 1) x.pod,
    podUID := Mark.mark (p + 2) x.podUID,
    volume := Mark.mark (p + 3) x.volume }

instance : Wire SavedCopy where
  put x rest :=
    Wire.put x.copy <|
    Wire.put x.ref <|
    Wire.put x.commit <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      copy := f0,
      ref := f1,
      commit := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark SavedCopy where
  mark p x := {
    copy := Mark.mark (p + 1) x.copy,
    ref := Mark.mark (p + 2) x.ref,
    commit := Mark.mark (p + 3) x.commit }

instance : Wire Op where
  put x rest :=
    Wire.put x.kind <|
    Wire.put x.phase <|
    Wire.put x.epoch <|
    Wire.put x.target <|
    Wire.put x.admission <|
    Wire.put x.effect <|
    Wire.put x.attempts <|
    Wire.put x.retryAt <|
    Wire.put x.drainBy <|
    Wire.put x.final <|
    Wire.put x.frozen <|
    Wire.put x.back <|
    Wire.put x.«then» <|
    Wire.put x.cause <|
    Wire.put x.manifest <|
    Wire.put x.saveTold <|
    Wire.put x.unsavedTold <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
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
    pure ({
      kind := f0,
      phase := f1,
      epoch := f2,
      target := f3,
      admission := f4,
      effect := f5,
      attempts := f6,
      retryAt := f7,
      drainBy := f8,
      final := f9,
      frozen := f10,
      back := f11,
      «then» := f12,
      cause := f13,
      manifest := f14,
      saveTold := f15,
      unsavedTold := f16 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Op where
  mark p x := {
    kind := Mark.mark (p + 1) x.kind,
    phase := Mark.mark (p + 2) x.phase,
    epoch := Mark.mark (p + 3) x.epoch,
    target := Mark.mark (p + 4) x.target,
    admission := Mark.mark (p + 5) x.admission,
    effect := Mark.mark (p + 6) x.effect,
    attempts := Mark.mark (p + 7) x.attempts,
    retryAt := Mark.mark (p + 8) x.retryAt,
    drainBy := Mark.mark (p + 9) x.drainBy,
    final := Mark.mark (p + 10) x.final,
    frozen := Mark.mark (p + 11) x.frozen,
    back := Mark.mark (p + 12) x.back,
    «then» := Mark.mark (p + 13) x.«then»,
    cause := Mark.mark (p + 14) x.cause,
    manifest := Mark.mark (p + 15) x.manifest,
    saveTold := Mark.mark (p + 16) x.saveTold,
    unsavedTold := Mark.mark (p + 17) x.unsavedTold }

instance : Wire Issue where
  put x rest :=
    Wire.put x.key <|
    Wire.put x.status <|
    Wire.put x.admission <|
    Wire.put x.rank <|
    Wire.put x.owners <|
    Wire.put x.pod <|
    Wire.put x.podUID <|
    Wire.put x.volume <|
    Wire.put x.drift <|
    Wire.put x.replaceAsked <|
    Wire.put x.epoch <|
    Wire.put x.op <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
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
    pure ({
      key := f0,
      status := f1,
      admission := f2,
      rank := f3,
      owners := f4,
      pod := f5,
      podUID := f6,
      volume := f7,
      drift := f8,
      replaceAsked := f9,
      epoch := f10,
      op := f11 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Issue where
  mark p x := {
    key := Mark.mark (p + 1) x.key,
    status := Mark.mark (p + 2) x.status,
    admission := Mark.mark (p + 3) x.admission,
    rank := Mark.mark (p + 4) x.rank,
    owners := Mark.mark (p + 5) x.owners,
    pod := Mark.mark (p + 6) x.pod,
    podUID := Mark.mark (p + 7) x.podUID,
    volume := Mark.mark (p + 8) x.volume,
    drift := Mark.mark (p + 9) x.drift,
    replaceAsked := Mark.mark (p + 10) x.replaceAsked,
    epoch := Mark.mark (p + 11) x.epoch,
    op := Mark.mark (p + 12) x.op }

instance : Wire Want where
  put x rest :=
    Wire.put x.reason <|
    Wire.put x.ref <|
    Wire.put x.planAgent <|
    Wire.put x.head <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      reason := f0,
      ref := f1,
      planAgent := f2,
      head := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Want where
  mark p x := {
    reason := Mark.mark (p + 1) x.reason,
    ref := Mark.mark (p + 2) x.ref,
    planAgent := Mark.mark (p + 3) x.planAgent,
    head := Mark.mark (p + 4) x.head }

instance : Wire Conversation where
  put x rest :=
    Wire.put x.session <|
    Wire.put x.file <|
    Wire.put x.planAgent <|
    Wire.put x.profile <|
    Wire.put x.born <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure ({
      session := f0,
      file := f1,
      planAgent := f2,
      profile := f3,
      born := f4 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Conversation where
  mark p x := {
    session := Mark.mark (p + 1) x.session,
    file := Mark.mark (p + 2) x.file,
    planAgent := Mark.mark (p + 3) x.planAgent,
    profile := Mark.mark (p + 4) x.profile,
    born := Mark.mark (p + 5) x.born }

instance : Wire Replace where
  put x rest :=
    Wire.put x.when <|
    Wire.put x.reason <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    pure ({
      when := f0,
      reason := f1 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Replace where
  mark p x := {
    when := Mark.mark (p + 1) x.when,
    reason := Mark.mark (p + 2) x.reason }

instance : Wire Work where
  put x rest :=
    Wire.put x.busy <|
    Wire.put x.owes <|
    Wire.put x.queued <|
    Wire.put x.quiet <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      busy := f0,
      owes := f1,
      queued := f2,
      quiet := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Work where
  mark p x := {
    busy := Mark.mark (p + 1) x.busy,
    owes := Mark.mark (p + 2) x.owes,
    queued := Mark.mark (p + 3) x.queued,
    quiet := Mark.mark (p + 4) x.quiet }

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
    let (f0, bs) ← Wire.get bs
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
    pure ({
      launch := f0,
      ready := f1,
      sendable := f2,
      recipient := f3,
      blocked := f4,
      frozen := f5,
      controller := f6,
      owner := f7,
      owners := f8,
      waiting := f9,
      role := f10 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Facts where
  mark p x := {
    launch := Mark.mark (p + 1) x.launch,
    ready := Mark.mark (p + 2) x.ready,
    sendable := Mark.mark (p + 3) x.sendable,
    recipient := Mark.mark (p + 4) x.recipient,
    blocked := Mark.mark (p + 5) x.blocked,
    frozen := Mark.mark (p + 6) x.frozen,
    controller := Mark.mark (p + 7) x.controller,
    owner := Mark.mark (p + 8) x.owner,
    owners := Mark.mark (p + 9) x.owners,
    waiting := Mark.mark (p + 10) x.waiting,
    role := Mark.mark (p + 11) x.role }

instance : Wire Agent where
  put x rest :=
    Wire.put x.key <|
    Wire.put x.issue <|
    Wire.put x.role <|
    Wire.put x.backend <|
    Wire.put x.profile <|
    Wire.put x.noPlugin <|
    Wire.put x.wants <|
    Wire.put x.taskStopped <|
    Wire.put x.proc <|
    Wire.put x.launch <|
    Wire.put x.pod <|
    Wire.put x.effect <|
    Wire.put x.deadline <|
    Wire.put x.stopWhy <|
    Wire.put x.line <|
    Wire.put x.recover <|
    Wire.put x.retryAt <|
    Wire.put x.owedSince <|
    Wire.put x.failures <|
    Wire.put x.deaths <|
    Wire.put x.failure <|
    Wire.put x.failureText <|
    Wire.put x.retries <|
    Wire.put x.replace <|
    Wire.put x.conversation <|
    Wire.put x.abandoned <|
    Wire.put x.abandonedWhy <|
    Wire.put x.fresh <|
    Wire.put x.freshWhy <|
    Wire.put x.mode <|
    Wire.put x.lookupUnavailable <|
    Wire.put x.byAgentLaunch <|
    Wire.put x.inPlaceOfResume <|
    Wire.put x.plugin <|
    Wire.put x.launchHead <|
    Wire.put x.ends <|
    Wire.put x.work <|
    Wire.put x.told <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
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
    let (f25, bs) ← Wire.get bs
    let (f26, bs) ← Wire.get bs
    let (f27, bs) ← Wire.get bs
    let (f28, bs) ← Wire.get bs
    let (f29, bs) ← Wire.get bs
    let (f30, bs) ← Wire.get bs
    let (f31, bs) ← Wire.get bs
    let (f32, bs) ← Wire.get bs
    let (f33, bs) ← Wire.get bs
    let (f34, bs) ← Wire.get bs
    let (f35, bs) ← Wire.get bs
    let (f36, bs) ← Wire.get bs
    let (f37, bs) ← Wire.get bs
    pure ({
      key := f0,
      issue := f1,
      role := f2,
      backend := f3,
      profile := f4,
      noPlugin := f5,
      wants := f6,
      taskStopped := f7,
      proc := f8,
      launch := f9,
      pod := f10,
      effect := f11,
      deadline := f12,
      stopWhy := f13,
      line := f14,
      recover := f15,
      retryAt := f16,
      owedSince := f17,
      failures := f18,
      deaths := f19,
      failure := f20,
      failureText := f21,
      retries := f22,
      replace := f23,
      conversation := f24,
      abandoned := f25,
      abandonedWhy := f26,
      fresh := f27,
      freshWhy := f28,
      mode := f29,
      lookupUnavailable := f30,
      byAgentLaunch := f31,
      inPlaceOfResume := f32,
      plugin := f33,
      launchHead := f34,
      ends := f35,
      work := f36,
      told := f37 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Agent where
  mark p x := {
    key := Mark.mark (p + 1) x.key,
    issue := Mark.mark (p + 2) x.issue,
    role := Mark.mark (p + 3) x.role,
    backend := Mark.mark (p + 4) x.backend,
    profile := Mark.mark (p + 5) x.profile,
    noPlugin := Mark.mark (p + 6) x.noPlugin,
    wants := Mark.mark (p + 7) x.wants,
    taskStopped := Mark.mark (p + 8) x.taskStopped,
    proc := Mark.mark (p + 9) x.proc,
    launch := Mark.mark (p + 10) x.launch,
    pod := Mark.mark (p + 11) x.pod,
    effect := Mark.mark (p + 12) x.effect,
    deadline := Mark.mark (p + 13) x.deadline,
    stopWhy := Mark.mark (p + 14) x.stopWhy,
    line := Mark.mark (p + 15) x.line,
    recover := Mark.mark (p + 16) x.recover,
    retryAt := Mark.mark (p + 17) x.retryAt,
    owedSince := Mark.mark (p + 18) x.owedSince,
    failures := Mark.mark (p + 19) x.failures,
    deaths := Mark.mark (p + 20) x.deaths,
    failure := Mark.mark (p + 21) x.failure,
    failureText := Mark.mark (p + 22) x.failureText,
    retries := Mark.mark (p + 23) x.retries,
    replace := Mark.mark (p + 24) x.replace,
    conversation := Mark.mark (p + 25) x.conversation,
    abandoned := Mark.mark (p + 26) x.abandoned,
    abandonedWhy := Mark.mark (p + 27) x.abandonedWhy,
    fresh := Mark.mark (p + 28) x.fresh,
    freshWhy := Mark.mark (p + 29) x.freshWhy,
    mode := Mark.mark (p + 30) x.mode,
    lookupUnavailable := Mark.mark (p + 31) x.lookupUnavailable,
    byAgentLaunch := Mark.mark (p + 32) x.byAgentLaunch,
    inPlaceOfResume := Mark.mark (p + 33) x.inPlaceOfResume,
    plugin := Mark.mark (p + 34) x.plugin,
    launchHead := Mark.mark (p + 35) x.launchHead,
    ends := Mark.mark (p + 36) x.ends,
    work := Mark.mark (p + 37) x.work,
    told := Mark.mark (p + 38) x.told }

instance : Wire PodHold where
  put x rest :=
    Wire.put x.pod <|
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.phase <|
    Wire.put x.«until» <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure ({
      pod := f0,
      agent := f1,
      launch := f2,
      phase := f3,
      «until» := f4 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark PodHold where
  mark p x := {
    pod := Mark.mark (p + 1) x.pod,
    agent := Mark.mark (p + 2) x.agent,
    launch := Mark.mark (p + 3) x.launch,
    phase := Mark.mark (p + 4) x.phase,
    «until» := Mark.mark (p + 5) x.«until» }

instance : Wire Wait where
  put x rest :=
    Wire.put x.id <|
    Wire.put x.agent <|
    Wire.put x.run <|
    Wire.put x.«until» <|
    Wire.put x.due <|
    Wire.put x.episode <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    pure ({
      id := f0,
      agent := f1,
      run := f2,
      «until» := f3,
      due := f4,
      episode := f5 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Wait where
  mark p x := {
    id := Mark.mark (p + 1) x.id,
    agent := Mark.mark (p + 2) x.agent,
    run := Mark.mark (p + 3) x.run,
    «until» := Mark.mark (p + 4) x.«until»,
    due := Mark.mark (p + 5) x.due,
    episode := Mark.mark (p + 6) x.episode }

instance : Wire Pending where
  put x rest :=
    Wire.put x.id <|
    Wire.put x.kind <|
    Wire.put x.begun <|
    Wire.put x.cancel <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      id := f0,
      kind := f1,
      begun := f2,
      cancel := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Pending where
  mark p x := {
    id := Mark.mark (p + 1) x.id,
    kind := Mark.mark (p + 2) x.kind,
    begun := Mark.mark (p + 3) x.begun,
    cancel := Mark.mark (p + 4) x.cancel }

instance : Wire State where
  put x rest :=
    Wire.put x.now <|
    Wire.put x.alarm <|
    Wire.put x.lastEffect <|
    Wire.put x.lastSeq <|
    Wire.put x.lastEpisode <|
    Wire.put x.paused <|
    Wire.put x.issues <|
    Wire.put x.agents <|
    Wire.put x.holds <|
    Wire.put x.waits <|
    Wire.put x.rateTAT <|
    Wire.put x.replaceTAT <|
    Wire.put x.pending <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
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
    pure ({
      now := f0,
      alarm := f1,
      lastEffect := f2,
      lastSeq := f3,
      lastEpisode := f4,
      paused := f5,
      issues := f6,
      agents := f7,
      holds := f8,
      waits := f9,
      rateTAT := f10,
      replaceTAT := f11,
      pending := f12 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark State where
  mark p x := {
    now := Mark.mark (p + 1) x.now,
    alarm := Mark.mark (p + 2) x.alarm,
    lastEffect := Mark.mark (p + 3) x.lastEffect,
    lastSeq := Mark.mark (p + 4) x.lastSeq,
    lastEpisode := Mark.mark (p + 5) x.lastEpisode,
    paused := Mark.mark (p + 6) x.paused,
    issues := Mark.mark (p + 7) x.issues,
    agents := Mark.mark (p + 8) x.agents,
    holds := Mark.mark (p + 9) x.holds,
    waits := Mark.mark (p + 10) x.waits,
    rateTAT := Mark.mark (p + 11) x.rateTAT,
    replaceTAT := Mark.mark (p + 12) x.replaceTAT,
    pending := Mark.mark (p + 13) x.pending }

instance : Wire Limits where
  put x rest :=
    Wire.put x.registerBound <|
    Wire.put x.readyBound <|
    Wire.put x.stopBound <|
    Wire.put x.stopRetry <|
    Wire.put x.probeInterval <|
    Wire.put x.launchFailureLimit <|
    Wire.put x.launchWindow <|
    Wire.put x.launchBackoff <|
    Wire.put x.launchBackoffDoublings <|
    Wire.put x.launchBackoffMax <|
    Wire.put x.controllerRetryFirst <|
    Wire.put x.controllerRetryMax <|
    Wire.put x.controllerSessionMaxAge <|
    Wire.put x.controllerSessionEnds <|
    Wire.put x.pluginFloor <|
    Wire.put x.podLoadBound <|
    Wire.put x.podLoadSettle <|
    Wire.put x.ratePerMinute <|
    Wire.put x.rateBurst <|
    Wire.put x.rateExemptAfter <|
    Wire.put x.drainBound <|
    Wire.put x.opRetryFirst <|
    Wire.put x.opRetryMax <|
    Wire.put x.replaceMaxOpen <|
    Wire.put x.replacePerMinute <|
    Wire.put x.breakingDrift <|
    Wire.put x.startWaitDrift <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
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
    let (f25, bs) ← Wire.get bs
    let (f26, bs) ← Wire.get bs
    pure ({
      registerBound := f0,
      readyBound := f1,
      stopBound := f2,
      stopRetry := f3,
      probeInterval := f4,
      launchFailureLimit := f5,
      launchWindow := f6,
      launchBackoff := f7,
      launchBackoffDoublings := f8,
      launchBackoffMax := f9,
      controllerRetryFirst := f10,
      controllerRetryMax := f11,
      controllerSessionMaxAge := f12,
      controllerSessionEnds := f13,
      pluginFloor := f14,
      podLoadBound := f15,
      podLoadSettle := f16,
      ratePerMinute := f17,
      rateBurst := f18,
      rateExemptAfter := f19,
      drainBound := f20,
      opRetryFirst := f21,
      opRetryMax := f22,
      replaceMaxOpen := f23,
      replacePerMinute := f24,
      breakingDrift := f25,
      startWaitDrift := f26 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Limits where
  mark p x := {
    registerBound := Mark.mark (p + 1) x.registerBound,
    readyBound := Mark.mark (p + 2) x.readyBound,
    stopBound := Mark.mark (p + 3) x.stopBound,
    stopRetry := Mark.mark (p + 4) x.stopRetry,
    probeInterval := Mark.mark (p + 5) x.probeInterval,
    launchFailureLimit := Mark.mark (p + 6) x.launchFailureLimit,
    launchWindow := Mark.mark (p + 7) x.launchWindow,
    launchBackoff := Mark.mark (p + 8) x.launchBackoff,
    launchBackoffDoublings := Mark.mark (p + 9) x.launchBackoffDoublings,
    launchBackoffMax := Mark.mark (p + 10) x.launchBackoffMax,
    controllerRetryFirst := Mark.mark (p + 11) x.controllerRetryFirst,
    controllerRetryMax := Mark.mark (p + 12) x.controllerRetryMax,
    controllerSessionMaxAge := Mark.mark (p + 13) x.controllerSessionMaxAge,
    controllerSessionEnds := Mark.mark (p + 14) x.controllerSessionEnds,
    pluginFloor := Mark.mark (p + 15) x.pluginFloor,
    podLoadBound := Mark.mark (p + 16) x.podLoadBound,
    podLoadSettle := Mark.mark (p + 17) x.podLoadSettle,
    ratePerMinute := Mark.mark (p + 18) x.ratePerMinute,
    rateBurst := Mark.mark (p + 19) x.rateBurst,
    rateExemptAfter := Mark.mark (p + 20) x.rateExemptAfter,
    drainBound := Mark.mark (p + 21) x.drainBound,
    opRetryFirst := Mark.mark (p + 22) x.opRetryFirst,
    opRetryMax := Mark.mark (p + 23) x.opRetryMax,
    replaceMaxOpen := Mark.mark (p + 24) x.replaceMaxOpen,
    replacePerMinute := Mark.mark (p + 25) x.replacePerMinute,
    breakingDrift := Mark.mark (p + 26) x.breakingDrift,
    startWaitDrift := Mark.mark (p + 27) x.startWaitDrift }

instance : Wire Desired where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.issue <|
    Wire.put x.role <|
    Wire.put x.backend <|
    Wire.put x.profile <|
    Wire.put x.noPlugin <|
    Wire.put x.wants <|
    Wire.put x.taskStopped <|
    Wire.put x.kept <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    pure ({
      agent := f0,
      issue := f1,
      role := f2,
      backend := f3,
      profile := f4,
      noPlugin := f5,
      wants := f6,
      taskStopped := f7,
      kept := f8 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Desired where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    issue := Mark.mark (p + 2) x.issue,
    role := Mark.mark (p + 3) x.role,
    backend := Mark.mark (p + 4) x.backend,
    profile := Mark.mark (p + 5) x.profile,
    noPlugin := Mark.mark (p + 6) x.noPlugin,
    wants := Mark.mark (p + 7) x.wants,
    taskStopped := Mark.mark (p + 8) x.taskStopped,
    kept := Mark.mark (p + 9) x.kept }

instance : Wire IssueFacts where
  put x rest :=
    Wire.put x.issue <|
    Wire.put x.status <|
    Wire.put x.rank <|
    Wire.put x.owners <|
    Wire.put x.pod <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure ({
      issue := f0,
      status := f1,
      rank := f2,
      owners := f3,
      pod := f4 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark IssueFacts where
  mark p x := {
    issue := Mark.mark (p + 1) x.issue,
    status := Mark.mark (p + 2) x.status,
    rank := Mark.mark (p + 3) x.rank,
    owners := Mark.mark (p + 4) x.owners,
    pod := Mark.mark (p + 5) x.pod }

instance : Wire Admitted where
  put x rest :=
    Wire.put x.issue <|
    Wire.put x.admission <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    pure ({
      issue := f0,
      admission := f1 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Admitted where
  mark p x := {
    issue := Mark.mark (p + 1) x.issue,
    admission := Mark.mark (p + 2) x.admission }

instance : Wire ReplacePod where
  put x rest :=
    Wire.put x.issue <|
    Wire.put x.reason <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    pure ({
      issue := f0,
      reason := f1 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark ReplacePod where
  mark p x := {
    issue := Mark.mark (p + 1) x.issue,
    reason := Mark.mark (p + 2) x.reason }

instance : Wire Drift where
  put x rest :=
    Wire.put x.issue <|
    Wire.put x.podUID <|
    Wire.put x.kinds <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      issue := f0,
      podUID := f1,
      kinds := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Drift where
  mark p x := {
    issue := Mark.mark (p + 1) x.issue,
    podUID := Mark.mark (p + 2) x.podUID,
    kinds := Mark.mark (p + 3) x.kinds }

instance : Wire PodSeen where
  put x rest :=
    Wire.put x.issue <|
    Wire.put x.pod <|
    Wire.put x.podUID <|
    Wire.put x.volume <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      issue := f0,
      pod := f1,
      podUID := f2,
      volume := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark PodSeen where
  mark p x := {
    issue := Mark.mark (p + 1) x.issue,
    pod := Mark.mark (p + 2) x.pod,
    podUID := Mark.mark (p + 3) x.podUID,
    volume := Mark.mark (p + 4) x.volume }

instance : Wire Need where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.ref <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    pure ({
      agent := f0,
      ref := f1 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Need where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    ref := Mark.mark (p + 2) x.ref }

instance : Wire Retry where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.«by» <|
    Wire.put x.fresh <|
    Wire.put x.force <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      agent := f0,
      «by» := f1,
      fresh := f2,
      force := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Retry where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    «by» := Mark.mark (p + 2) x.«by»,
    fresh := Mark.mark (p + 3) x.fresh,
    force := Mark.mark (p + 4) x.force }

instance : Wire WaitDeclared where
  put x rest :=
    Wire.put x.wait <|
    Wire.put x.agent <|
    Wire.put x.run <|
    Wire.put x.«for» <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      wait := f0,
      agent := f1,
      run := f2,
      «for» := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark WaitDeclared where
  mark p x := {
    wait := Mark.mark (p + 1) x.wait,
    agent := Mark.mark (p + 2) x.agent,
    run := Mark.mark (p + 3) x.run,
    «for» := Mark.mark (p + 4) x.«for» }

instance : Wire WaitEnded where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.wait <|
    Wire.put x.cause <|
    Wire.put x.task <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      agent := f0,
      wait := f1,
      cause := f2,
      task := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark WaitEnded where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    wait := Mark.mark (p + 2) x.wait,
    cause := Mark.mark (p + 3) x.cause,
    task := Mark.mark (p + 4) x.task }

instance : Wire Asked where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.«by» <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    pure ({
      agent := f0,
      «by» := f1 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Asked where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    «by» := Mark.mark (p + 2) x.«by» }

instance : Wire Ended where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.cause <|
    Wire.put x.oom <|
    Wire.put x.outside <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1,
      cause := f2,
      oom := f3,
      outside := f4 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Ended where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch,
    cause := Mark.mark (p + 3) x.cause,
    oom := Mark.mark (p + 4) x.oom,
    outside := Mark.mark (p + 5) x.outside }

instance : Wire PodEnded where
  put x rest :=
    Wire.put x.pod <|
    Wire.put x.ended <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    pure ({
      pod := f0,
      ended := f1 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark PodEnded where
  mark p x := {
    pod := Mark.mark (p + 1) x.pod,
    ended := Mark.mark (p + 2) x.ended }

instance : Wire Process where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.pod <|
    Wire.put x.podUID <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1,
      pod := f2,
      podUID := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Process where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch,
    pod := Mark.mark (p + 3) x.pod,
    podUID := Mark.mark (p + 4) x.podUID }

instance : Wire Inventory where
  put x rest :=
    Wire.put x.complete <|
    Wire.put x.live <|
    Wire.put x.gone <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      complete := f0,
      live := f1,
      gone := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Inventory where
  mark p x := {
    complete := Mark.mark (p + 1) x.complete,
    live := Mark.mark (p + 2) x.live,
    gone := Mark.mark (p + 3) x.gone }

instance : Wire Stale where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.what <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1,
      what := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Stale where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch,
    what := Mark.mark (p + 3) x.what }

instance : Wire Registered where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.session <|
    Wire.put x.file <|
    Wire.put x.profile <|
    Wire.put x.plugin <|
    Wire.put x.born <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1,
      session := f2,
      file := f3,
      profile := f4,
      plugin := f5,
      born := f6 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Registered where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch,
    session := Mark.mark (p + 3) x.session,
    file := Mark.mark (p + 4) x.file,
    profile := Mark.mark (p + 5) x.profile,
    plugin := Mark.mark (p + 6) x.plugin,
    born := Mark.mark (p + 7) x.born }

instance : Wire RegisterRefused where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.cause <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1,
      cause := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark RegisterRefused where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch,
    cause := Mark.mark (p + 3) x.cause }

instance : Wire AgentLaunch where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark AgentLaunch where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch }

instance : Wire Spawned where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.pod <|
    Wire.put x.podUID <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      effect := f0,
      pod := f1,
      podUID := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Spawned where
  mark p x := {
    effect := Mark.mark (p + 1) x.effect,
    pod := Mark.mark (p + 2) x.pod,
    podUID := Mark.mark (p + 3) x.podUID }

instance : Wire StartRefused where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.fact <|
    Wire.put x.text <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      effect := f0,
      fact := f1,
      text := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark StartRefused where
  mark p x := {
    effect := Mark.mark (p + 1) x.effect,
    fact := Mark.mark (p + 2) x.fact,
    text := Mark.mark (p + 3) x.text }

instance : Wire Stopped where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.outcome <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    pure ({
      effect := f0,
      outcome := f1 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Stopped where
  mark p x := {
    effect := Mark.mark (p + 1) x.effect,
    outcome := Mark.mark (p + 2) x.outcome }

instance : Wire Frozen where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.ok <|
    Wire.put x.cause <|
    Wire.put x.moved <|
    Wire.put x.live <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure ({
      effect := f0,
      ok := f1,
      cause := f2,
      moved := f3,
      live := f4 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Frozen where
  mark p x := {
    effect := Mark.mark (p + 1) x.effect,
    ok := Mark.mark (p + 2) x.ok,
    cause := Mark.mark (p + 3) x.cause,
    moved := Mark.mark (p + 4) x.moved,
    live := Mark.mark (p + 5) x.live }

instance : Wire Thawed where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.moved <|
    Wire.put x.live <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      effect := f0,
      moved := f1,
      live := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Thawed where
  mark p x := {
    effect := Mark.mark (p + 1) x.effect,
    moved := Mark.mark (p + 2) x.moved,
    live := Mark.mark (p + 3) x.live }

instance : Wire Saved where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.ok <|
    Wire.put x.cause <|
    Wire.put x.manifest <|
    Wire.put x.moved <|
    Wire.put x.live <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    pure ({
      effect := f0,
      ok := f1,
      cause := f2,
      manifest := f3,
      moved := f4,
      live := f5 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Saved where
  mark p x := {
    effect := Mark.mark (p + 1) x.effect,
    ok := Mark.mark (p + 2) x.ok,
    cause := Mark.mark (p + 3) x.cause,
    manifest := Mark.mark (p + 4) x.manifest,
    moved := Mark.mark (p + 5) x.moved,
    live := Mark.mark (p + 6) x.live }

instance : Wire Released where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.outcome <|
    Wire.put x.cause <|
    Wire.put x.live <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      effect := f0,
      outcome := f1,
      cause := f2,
      live := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Released where
  mark p x := {
    effect := Mark.mark (p + 1) x.effect,
    outcome := Mark.mark (p + 2) x.outcome,
    cause := Mark.mark (p + 3) x.cause,
    live := Mark.mark (p + 4) x.live }

instance : Wire Restored where
  put x rest :=
    Wire.put x.effect <|
    Wire.put x.ok <|
    Wire.put x.cause <|
    Wire.put x.pod <|
    Wire.put x.podUID <|
    Wire.put x.volume <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    pure ({
      effect := f0,
      ok := f1,
      cause := f2,
      pod := f3,
      podUID := f4,
      volume := f5 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Restored where
  mark p x := {
    effect := Mark.mark (p + 1) x.effect,
    ok := Mark.mark (p + 2) x.ok,
    cause := Mark.mark (p + 3) x.cause,
    pod := Mark.mark (p + 4) x.pod,
    podUID := Mark.mark (p + 5) x.podUID,
    volume := Mark.mark (p + 6) x.volume }

instance : Wire ReplaceAsked where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.when <|
    Wire.put x.reason <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1,
      when := f2,
      reason := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark ReplaceAsked where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch,
    when := Mark.mark (p + 3) x.when,
    reason := Mark.mark (p + 4) x.reason }

instance : Wire Fail where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.cause <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1,
      cause := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Fail where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch,
    cause := Mark.mark (p + 3) x.cause }

instance : Wire WorkPoint where
  put x rest :=
    Wire.put x.kind <|
    Wire.put x.subject <|
    Wire.put x.episode <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      kind := f0,
      subject := f1,
      episode := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark WorkPoint where
  mark p x := {
    kind := Mark.mark (p + 1) x.kind,
    subject := Mark.mark (p + 2) x.subject,
    episode := Mark.mark (p + 3) x.episode }

instance : Wire ReleaseKept where
  put x rest :=
    Wire.put x.issue <|
    Wire.put x.«by» <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    pure ({
      issue := f0,
      «by» := f1 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark ReleaseKept where
  mark p x := {
    issue := Mark.mark (p + 1) x.issue,
    «by» := Mark.mark (p + 2) x.«by» }

instance : Wire Event where
  put x rest :=
    Wire.put x.kind <|
    Wire.put x.«at» <|
    Wire.put x.effect <|
    Wire.put x.agent <|
    Wire.put x.desired <|
    Wire.put x.issueFacts <|
    Wire.put x.admitted <|
    Wire.put x.paused <|
    Wire.put x.replacePod <|
    Wire.put x.drift <|
    Wire.put x.podSeen <|
    Wire.put x.need <|
    Wire.put x.retry <|
    Wire.put x.waitDeclared <|
    Wire.put x.waitEnded <|
    Wire.put x.asked <|
    Wire.put x.ended <|
    Wire.put x.podEnded <|
    Wire.put x.inventory <|
    Wire.put x.stale <|
    Wire.put x.registered <|
    Wire.put x.registerRefused <|
    Wire.put x.ready <|
    Wire.put x.spawned <|
    Wire.put x.startRefused <|
    Wire.put x.stopped <|
    Wire.put x.frozen <|
    Wire.put x.thawed <|
    Wire.put x.saved <|
    Wire.put x.released <|
    Wire.put x.restored <|
    Wire.put x.replace <|
    Wire.put x.fail <|
    Wire.put x.work <|
    Wire.put x.workPoint <|
    Wire.put x.releaseKept <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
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
    let (f25, bs) ← Wire.get bs
    let (f26, bs) ← Wire.get bs
    let (f27, bs) ← Wire.get bs
    let (f28, bs) ← Wire.get bs
    let (f29, bs) ← Wire.get bs
    let (f30, bs) ← Wire.get bs
    let (f31, bs) ← Wire.get bs
    let (f32, bs) ← Wire.get bs
    let (f33, bs) ← Wire.get bs
    let (f34, bs) ← Wire.get bs
    let (f35, bs) ← Wire.get bs
    pure ({
      kind := f0,
      «at» := f1,
      effect := f2,
      agent := f3,
      desired := f4,
      issueFacts := f5,
      admitted := f6,
      paused := f7,
      replacePod := f8,
      drift := f9,
      podSeen := f10,
      need := f11,
      retry := f12,
      waitDeclared := f13,
      waitEnded := f14,
      asked := f15,
      ended := f16,
      podEnded := f17,
      inventory := f18,
      stale := f19,
      registered := f20,
      registerRefused := f21,
      ready := f22,
      spawned := f23,
      startRefused := f24,
      stopped := f25,
      frozen := f26,
      thawed := f27,
      saved := f28,
      released := f29,
      restored := f30,
      replace := f31,
      fail := f32,
      work := f33,
      workPoint := f34,
      releaseKept := f35 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Event where
  mark p x := {
    kind := Mark.mark (p + 1) x.kind,
    «at» := Mark.mark (p + 2) x.«at»,
    effect := Mark.mark (p + 3) x.effect,
    agent := Mark.mark (p + 4) x.agent,
    desired := Mark.mark (p + 5) x.desired,
    issueFacts := Mark.mark (p + 6) x.issueFacts,
    admitted := Mark.mark (p + 7) x.admitted,
    paused := Mark.mark (p + 8) x.paused,
    replacePod := Mark.mark (p + 9) x.replacePod,
    drift := Mark.mark (p + 10) x.drift,
    podSeen := Mark.mark (p + 11) x.podSeen,
    need := Mark.mark (p + 12) x.need,
    retry := Mark.mark (p + 13) x.retry,
    waitDeclared := Mark.mark (p + 14) x.waitDeclared,
    waitEnded := Mark.mark (p + 15) x.waitEnded,
    asked := Mark.mark (p + 16) x.asked,
    ended := Mark.mark (p + 17) x.ended,
    podEnded := Mark.mark (p + 18) x.podEnded,
    inventory := Mark.mark (p + 19) x.inventory,
    stale := Mark.mark (p + 20) x.stale,
    registered := Mark.mark (p + 21) x.registered,
    registerRefused := Mark.mark (p + 22) x.registerRefused,
    ready := Mark.mark (p + 23) x.ready,
    spawned := Mark.mark (p + 24) x.spawned,
    startRefused := Mark.mark (p + 25) x.startRefused,
    stopped := Mark.mark (p + 26) x.stopped,
    frozen := Mark.mark (p + 27) x.frozen,
    thawed := Mark.mark (p + 28) x.thawed,
    saved := Mark.mark (p + 29) x.saved,
    released := Mark.mark (p + 30) x.released,
    restored := Mark.mark (p + 31) x.restored,
    replace := Mark.mark (p + 32) x.replace,
    fail := Mark.mark (p + 33) x.fail,
    work := Mark.mark (p + 34) x.work,
    workPoint := Mark.mark (p + 35) x.workPoint,
    releaseKept := Mark.mark (p + 36) x.releaseKept }

instance : Wire StartSession where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.issue <|
    Wire.put x.role <|
    Wire.put x.pod <|
    Wire.put x.mode <|
    Wire.put x.resume <|
    Wire.put x.freshWhy <|
    Wire.put x.inPlaceOfResume <|
    Wire.put x.head <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    let (f5, bs) ← Wire.get bs
    let (f6, bs) ← Wire.get bs
    let (f7, bs) ← Wire.get bs
    let (f8, bs) ← Wire.get bs
    let (f9, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1,
      issue := f2,
      role := f3,
      pod := f4,
      mode := f5,
      resume := f6,
      freshWhy := f7,
      inPlaceOfResume := f8,
      head := f9 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark StartSession where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch,
    issue := Mark.mark (p + 3) x.issue,
    role := Mark.mark (p + 4) x.role,
    pod := Mark.mark (p + 5) x.pod,
    mode := Mark.mark (p + 6) x.mode,
    resume := Mark.mark (p + 7) x.resume,
    freshWhy := Mark.mark (p + 8) x.freshWhy,
    inPlaceOfResume := Mark.mark (p + 9) x.inPlaceOfResume,
    head := Mark.mark (p + 10) x.head }

instance : Wire StopSession where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.why <|
    Wire.put x.release <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1,
      why := f2,
      release := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark StopSession where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch,
    why := Mark.mark (p + 3) x.why,
    release := Mark.mark (p + 4) x.release }

instance : Wire PodWork where
  put x rest :=
    Wire.put x.issue <|
    Wire.put x.epoch <|
    Wire.put x.target <|
    Wire.put x.final <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      issue := f0,
      epoch := f1,
      target := f2,
      final := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark PodWork where
  mark p x := {
    issue := Mark.mark (p + 1) x.issue,
    epoch := Mark.mark (p + 2) x.epoch,
    target := Mark.mark (p + 3) x.target,
    final := Mark.mark (p + 4) x.final }

instance : Wire SavedWork where
  put x rest :=
    Wire.put x.issue <|
    Wire.put x.epoch <|
    Wire.put x.manifest <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      issue := f0,
      epoch := f1,
      manifest := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark SavedWork where
  mark p x := {
    issue := Mark.mark (p + 1) x.issue,
    epoch := Mark.mark (p + 2) x.epoch,
    manifest := Mark.mark (p + 3) x.manifest }

instance : Wire Up where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.abandoned <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1,
      abandoned := f2 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Up where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch,
    abandoned := Mark.mark (p + 3) x.abandoned }

instance : Wire Down where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.launch <|
    Wire.put x.cause <|
    Wire.put x.oom <|
    Wire.put x.cut <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    let (f4, bs) ← Wire.get bs
    pure ({
      agent := f0,
      launch := f1,
      cause := f2,
      oom := f3,
      cut := f4 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Down where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    launch := Mark.mark (p + 2) x.launch,
    cause := Mark.mark (p + 3) x.cause,
    oom := Mark.mark (p + 4) x.oom,
    cut := Mark.mark (p + 5) x.cut }

instance : Wire AgentFacts where
  put x rest :=
    Wire.put x.agent <|
    Wire.put x.facts <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    pure ({
      agent := f0,
      facts := f1 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark AgentFacts where
  mark p x := {
    agent := Mark.mark (p + 1) x.agent,
    facts := Mark.mark (p + 2) x.facts }

instance : Wire Tell where
  put x rest :=
    Wire.put x.notice <|
    Wire.put x.to <|
    Wire.put x.issue <|
    Wire.put x.cause <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      notice := f0,
      to := f1,
      issue := f2,
      cause := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Tell where
  mark p x := {
    notice := Mark.mark (p + 1) x.notice,
    to := Mark.mark (p + 2) x.to,
    issue := Mark.mark (p + 3) x.issue,
    cause := Mark.mark (p + 4) x.cause }

instance : Wire Wake where
  put x rest :=
    Wire.put x.task <|
    Wire.put x.agent <|
    Wire.put x.run <|
    Wire.put x.wait <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      task := f0,
      agent := f1,
      run := f2,
      wait := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Wake where
  mark p x := {
    task := Mark.mark (p + 1) x.task,
    agent := Mark.mark (p + 2) x.agent,
    run := Mark.mark (p + 3) x.run,
    wait := Mark.mark (p + 4) x.wait }

instance : Wire Refusal where
  put x rest :=
    Wire.put x.event <|
    Wire.put x.agent <|
    Wire.put x.wait <|
    Wire.put x.cause <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
    let (f1, bs) ← Wire.get bs
    let (f2, bs) ← Wire.get bs
    let (f3, bs) ← Wire.get bs
    pure ({
      event := f0,
      agent := f1,
      wait := f2,
      cause := f3 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Refusal where
  mark p x := {
    event := Mark.mark (p + 1) x.event,
    agent := Mark.mark (p + 2) x.agent,
    wait := Mark.mark (p + 3) x.wait,
    cause := Mark.mark (p + 4) x.cause }

instance : Wire Effect where
  put x rest :=
    Wire.put x.id <|
    Wire.put x.kind <|
    Wire.put x.startSession <|
    Wire.put x.stopSession <|
    Wire.put x.podWork <|
    Wire.put x.savedWork <|
    Wire.put x.returnSlot <|
    Wire.put x.launch <|
    Wire.put x.«at» <|
    Wire.put x.«open» <|
    Wire.put x.close <|
    Wire.put x.moot <|
    Wire.put x.up <|
    Wire.put x.down <|
    Wire.put x.facts <|
    Wire.put x.tell <|
    Wire.put x.wake <|
    Wire.put x.refused <| rest
  get bs := do
    let (f0, bs) ← Wire.get bs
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
    pure ({
      id := f0,
      kind := f1,
      startSession := f2,
      stopSession := f3,
      podWork := f4,
      savedWork := f5,
      returnSlot := f6,
      launch := f7,
      «at» := f8,
      «open» := f9,
      close := f10,
      moot := f11,
      up := f12,
      down := f13,
      facts := f14,
      tell := f15,
      wake := f16,
      refused := f17 }, bs)
  get_put x rest := by simp [bind, Option.bind]

instance : Mark Effect where
  mark p x := {
    id := Mark.mark (p + 1) x.id,
    kind := Mark.mark (p + 2) x.kind,
    startSession := Mark.mark (p + 3) x.startSession,
    stopSession := Mark.mark (p + 4) x.stopSession,
    podWork := Mark.mark (p + 5) x.podWork,
    savedWork := Mark.mark (p + 6) x.savedWork,
    returnSlot := Mark.mark (p + 7) x.returnSlot,
    launch := Mark.mark (p + 8) x.launch,
    «at» := Mark.mark (p + 9) x.«at»,
    «open» := Mark.mark (p + 10) x.«open»,
    close := Mark.mark (p + 11) x.close,
    moot := Mark.mark (p + 12) x.moot,
    up := Mark.mark (p + 13) x.up,
    down := Mark.mark (p + 14) x.down,
    facts := Mark.mark (p + 15) x.facts,
    tell := Mark.mark (p + 16) x.tell,
    wake := Mark.mark (p + 17) x.wake,
    refused := Mark.mark (p + 18) x.refused }

/-! ## C1's law for the step's values: decoding undoes encoding -/

theorem state_decode_encode (v : State) : decode (encode v) = some v := decode_encode v
theorem event_decode_encode (v : Event) : decode (encode v) = some v := decode_encode v
theorem effect_decode_encode (v : Effect) : decode (encode v) = some v := decode_encode v
theorem limits_decode_encode (v : Limits) : decode (encode v) = some v := decode_encode v

/-- info: 'Sessions.state_decode_encode' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms state_decode_encode
/-- info: 'Sessions.event_decode_encode' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms event_decode_encode
/-- info: 'Sessions.effect_decode_encode' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms effect_decode_encode
/-- info: 'Sessions.limits_decode_encode' depends on axioms: [propext, Classical.choice, Quot.sound] -/
#guard_msgs in #print axioms limits_decode_encode

end Sessions
