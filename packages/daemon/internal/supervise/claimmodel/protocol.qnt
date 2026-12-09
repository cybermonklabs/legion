// The claim lifecycle decisions of supervise.Machine that INFRA-6266 states: starts, launch and
// registration outcomes, charges, the project's run, process ends, restarts and fresh sessions.
// External answers (a runtime error, a registration attempt, a death report) are inputs; each
// decision below says what the code does with one of them. The README maps each function to the
// Go it states and to the requirement clauses its properties hold.
module claim_protocol {
  const MAX_GENERATION: int
  const MAX_EVENTS: int
  pure val FAULT = ""
  // supervise.Limits of the shipped daemon: launch failures (which bound deaths too), prompt
  // failures and prompt retirements.
  pure val LIMIT = 3
  pure val PROMPT_LIMIT = 3
  pure val RETIRE_LIMIT = 2
  // Scheduler opportunities (pulses) within which owed work and a due relaunch must arrive.
  pure val PROGRESS_BOUND = 3
  // R1's backoff ceiling, in seconds.
  pure val BACKOFF_CAP = 64
  // R1's classes, spelt as fault.Class.String spells them. Charge ownership is a separate fact.
  pure val CLASSES = Set("transient", "permanent", "caller_fault", "gone")
  type Fact = { boundary: str, class: str, code: str, pod: int, generation: int, at: int }
  type Failed = { cause: str, boundary: str, class: str, code: str, pod: int, generation: int }
  type Ended = { pod: int, generation: int, cause: str, at: int }
  type Note = { pod: int, generation: int, at: int, task: int }
  type DeferredEnd = { event: str, pod: int, generation: int, at: int }
  pure val NO_DEFERRED: DeferredEnd = { event: "", pod: 0, generation: 0, at: 0 }
  type Ask = { active: bool, generation: int, pod: int, state: str }
  pure val NO_ASK: Ask = { active: false, generation: 0, pod: 0, state: "" }
  pure val NO_REC: Fact = { boundary: "", class: "", code: "", pod: 0, generation: 0, at: 0 }
  pure val NO_FAILURE: Failed = { cause: "", boundary: "", class: "", code: "", pod: 0, generation: 0 }
  pure val NO_END: Ended = { pod: 0, generation: 0, cause: "", at: 0 }
  pure val NO_NOTE: Note = { pod: 0, generation: 0, at: 0, task: 0 }
  type Claim = {
    state: str, generation: int, live: Set[int], pod: int, procUnknown: bool,
    session: int, launchSession: int, abandoned: int, fresh: str, freshTaken: str,
    storeReadable: bool, sessionGone: bool, exitCause: str, likeExits: int,
    failures: int, deaths: int, promptFailures: int, promptRetires: int,
    deathCharged: bool, pendingCause: str,
    pending: bool, confirmed: bool, turns: int, background: bool, owed: bool, owedAge: int,
    wake: bool, wakeKind: str, wakeAge: int, pace: int, waitFor: int, waited: int, reraised: bool,
    retryDelay: int, capacityHold: bool, runningHold: bool, lifecycle: bool, suspendHeld: bool,
    peerLive: bool, peerSession: int, peerFailures: int,
    projectRun: int, runTold: bool, controllerNotices: int,
    startFailure: Fact, failure: Failed, death: Fact,
    contract: int, pluginMark: bool, pluginIntent: bool, staleHeld: bool, canInstall: bool,
    note: Note, noteUsed: bool, sentNote: Note, ended: Ended, endedUsed: bool, sentEnded: Ended,
    registerAttempts: int, intakeDeliveries: int, intakeMinutes: int, intakeGaveUp: bool,
    clock: int, gone: bool, closedSession: int, ask: Ask, architect: bool, phase: int, phaseStarts: int,
    stopPending: bool, deferred: DeferredEnd, process: int, predecessor: int,
    task: int, work: int, worksPhase: bool
  }
  pure val initial: Claim = {
    state: "queued", generation: 0, live: Set(), pod: 1, procUnknown: false,
    session: 0, launchSession: 0, abandoned: 0, fresh: "", freshTaken: "",
    storeReadable: true, sessionGone: false, exitCause: "", likeExits: 0,
    failures: 0, deaths: 0, promptFailures: 0, promptRetires: 0,
    deathCharged: false, pendingCause: "",
    pending: false, confirmed: false, turns: 0, background: false, owed: false, owedAge: 0,
    wake: false, wakeKind: "launch", wakeAge: 0, pace: 0, waitFor: 0, waited: 0, reraised: false,
    retryDelay: 0, capacityHold: false, runningHold: false, lifecycle: true, suspendHeld: false,
    peerLive: false, peerSession: 1, peerFailures: 0,
    projectRun: 0, runTold: false, controllerNotices: 0,
    startFailure: NO_REC, failure: NO_FAILURE, death: NO_REC,
    contract: 2, pluginMark: false, pluginIntent: false, staleHeld: false, canInstall: true,
    note: NO_NOTE, noteUsed: false, sentNote: NO_NOTE, ended: NO_END, endedUsed: false, sentEnded: NO_END,
    registerAttempts: 0, intakeDeliveries: 0, intakeMinutes: 0, intakeGaveUp: false,
    clock: 0, gone: false, closedSession: 0, ask: NO_ASK, architect: false, phase: 1, phaseStarts: 1,
    stopPending: false, deferred: NO_DEFERRED, process: 0, predecessor: 0,
    task: 0, work: 0, worksPhase: true
  }
  pure def cap(n: int, bound: int): int = if (n > bound) bound else n
  pure def unready(c: Claim): bool = Set("launching", "shim_connected", "registered").contains(c.state)
  pure def runnable(c: Claim): bool = Set("ready", "idle", "working").contains(c.state)
  // The holds a paced wake and owed work wait under: the capacity hold, the disruption row's
  // running-work hold, and the tree lifecycle's refusal of a launch.
  pure def held(c: Claim): bool = c.capacityHold or c.runningHold or not(c.lifecycle)
  pure def rec(c: Claim, boundary: str, class: str, code: str): Fact =
    { boundary: boundary, class: class, code: code, pod: c.pod, generation: c.generation, at: c.clock }
  // backoff.Wait's step for the charged relaunch (2 s doubled per failure since ready, at most
  // 64 s), at the top of its jittered range [step/2, step].
  pure def chargedWait(failures: int): int =
    if (failures <= 1) 2 else if (failures == 2) 4 else if (failures == 3) 8
    else if (failures == 4) 16 else if (failures == 5) 32 else 64
  // fault.Backoff: R1's transient retry waits one second, then twice the last wait, at most 64 s.
  pure def backoff(previous: int): int =
    if (previous == 0) 1
    else if (FAULT == "retry-constant") previous
    else if (FAULT == "retry-linear") cap(previous + 1, BACKOFF_CAP)
    else if (FAULT == "retry-uncapped") cap(previous * 2, 2 * BACKOFF_CAP)
    else cap(previous * 2, BACKOFF_CAP)
  // A new paced wake: it takes a place at the back of the pacing and waits `wait` seconds.
  pure def queueWake(c: Claim, kind: str, wait: int): Claim =
    { ...c, wake: true, wakeKind: kind, wakeAge: 0, pace: 1, waitFor: wait, waited: 0, reraised: false }
  // The let-go of the claim's live process (letGo): its end is recorded with the pod and the
  // generation it ran in, and a task whose turn it cut goes back to waiting (interrupted).
  pure def letGo(c: Claim, cause: str): Claim =
    if (c.live == Set() and not(c.gone)) c
    else { ...c, live: Set(), gone: false, procUnknown: false, confirmed: false, deferred: NO_DEFERRED,
      ended: if (c.ended.generation == c.generation) c.ended
        else { pod: if (c.deferred.event != "") c.deferred.pod else c.pod,
          generation: c.generation, cause: cause,
          at: if (c.deferred.event != "") c.deferred.at else c.clock }, endedUsed: false }
  // fail writes the terminal record and revokes the process capability before asking the
  // runtime to stop. Physical liveness remains until that stop answers; a refusal retries nothing.
  pure def failClaim(c: Claim, cause: str, r: Fact): Claim =
    { ...letGo(c, cause), live: c.live, state: "failed", wake: false, wakeAge: 0, pace: 0, waitFor: 0, waited: 0,
      staleHeld: false, pluginIntent: false, suspendHeld: false,
      pendingCause: if (FAULT == "fail-keeps-cause") c.pendingCause else "",
      stopPending: c.live != Set(),
      failure: { cause: cause, boundary: r.boundary, class: r.class, code: r.code, pod: r.pod, generation: r.generation } }
  // R2's project run: each infrastructure start failure adds one, and the sixth in a row tells
  // the controller once.
  pure def countProject(c: Claim): Claim = {
    val count = cap(c.projectRun + 1, 7)
    val tell = if (FAULT == "run-notice") count >= 6 else count == 6 and not(c.runTold)
    { ...c, projectRun: count, runTold: c.runTold or tell,
      controllerNotices: cap(c.controllerNotices + (if (tell) 1 else 0), 3) }
  }
  // A launch or a stop that failed because the runtime, the cluster or the launcher failed
  // (R2). It charges no budget. A failed start is recorded and counted in the project's run; a
  // permanent one fails the claim, and a transient one is retried after R1's backoff. A refused
  // stop keeps its process and is tried again after the backoff.
  pure def infrastructure(c: Claim, boundary: str, class: str, code: str, isStart: bool): Claim = {
    val r = rec(c, boundary, class, code)
    val charged = if (FAULT == "infra-charge") cap(c.failures + 1, LIMIT) else c.failures
    val delay = backoff(c.retryDelay)
    if (not(isStart)) {
      if (class == "permanent" and FAULT != "permanent-stop-retried")
        failClaim({ ...c, failures: charged }, "launch_refused", r)
      else { ...c, failures: charged, retryDelay: delay, waitFor: delay, waited: 0 }
    }
    else {
      val recorded = countProject({ ...c, failures: charged, live: Set(), gone: false, procUnknown: false,
        process: if (code == "launcher_unconnected") c.process else c.predecessor,
        predecessor: 0, deferred: NO_DEFERRED,
        startFailure: if (FAULT == "failure-record") { ...r, class: "", code: "" } else r })
      if (class == "permanent" and FAULT != "permanent-retry") failClaim(recorded, "launch_refused", r)
      else if (FAULT == "retry-backoff") start({ ...recorded, retryDelay: delay })
      else queueWake({ ...recorded, state: "launching", retryDelay: delay }, "launch", delay)
    }
  }
  // One try of a launch (writeTry, launchNow, start): the next generation, the stale-plugin mark
  // committed, and the session chosen. A recorded session is resumed unless a fresh reason
  // applies; the store's ErrSessionStore starts nothing and keeps the session; a missing session
  // file starts fresh (startFresh). A fresh start needs no session store.
  pure def start(c: Claim): Claim = {
    val g = c.generation + 1
    val honoured = c.fresh != "" and not(FAULT == "load-mark-ignored" and c.fresh == "memory-load")
    val missing = c.session != 0 and c.sessionGone and c.storeReadable and FAULT != "missing-session-resume"
    val fresh = c.session == 0 or honoured or missing
    val why = if (honoured) c.fresh else if (missing) "missing" else ""
    val tried = { ...c, generation: g, state: "launching",
      pluginMark: c.pluginMark or c.pluginIntent, pluginIntent: false,
      wake: false, wakeKind: "launch", wakeAge: 0, pace: 0, waitFor: 0, waited: 0,
      turns: 0, background: false, procUnknown: false, gone: false, deathCharged: false,
      retryDelay: if (FAULT == "retry-reset-at-relaunch") 0 else c.retryDelay,
      deferred: NO_DEFERRED,
      registerAttempts: 0, staleHeld: false, stopPending: false }
    if (not(fresh) and not(c.storeReadable)) {
      val failed = countProject({ ...tried,
        session: if (FAULT == "store-forgets-session") 0 else c.session,
        startFailure: { boundary: "launch", class: "transient", code: "session_store", pod: c.pod, generation: g, at: c.clock } })
      queueWake({ ...failed, retryDelay: backoff(c.retryDelay) }, "launch", backoff(c.retryDelay))
    } else {
      val forget = fresh and c.session != 0
      { ...tried, live: c.live.union(Set(g)), process: g, predecessor: c.process,
        peerFailures: if (c.fresh == "memory-load" and FAULT == "sibling-budget-change") 0 else c.peerFailures,
        session: if (forget) 0 else c.session,
        abandoned: if (forget) c.session else c.abandoned,
        launchSession: if (fresh) 0 else c.session,
        fresh: if (fresh) "" else c.fresh, freshTaken: why,
        failures: if (c.fresh == "memory-load" and c.promptRetires > 0 and FAULT == "load-start-resets-budget") 0 else c.failures,
        phase: if (c.fresh == "memory-load" and FAULT == "load-restarts-phase") 1 else c.phase,
        phaseStarts: if (c.fresh == "memory-load" and FAULT == "load-restarts-phase") cap(c.phaseStarts + 1, 3) else c.phaseStarts,
        sessionGone: if (forget) false else c.sessionGone }
    }
  }
  // relaunchAfterFailure under OutcomeProcessDied, for a death the claim holds decided
  // (DeathCharged). The tree lifecycle's refusal keeps the claim over its dead process with no
  // wake and no charge (relaunchRefused). The first raise that passes charges the death's launch
  // failure and records died as the cause pending; a later raise charges none
  // (deathLaunchFailureCharged). The relaunch waits the charged backoff, or the claim fails at
  // the launch limit.
  pure def raiseDeathRelaunch(c: Claim): Claim = {
    if (not(c.lifecycle)) c
    else {
      val already = c.pendingCause == "died"
      val f = if (already or FAULT == "agent-uncharged") c.failures else c.failures + 1
      if (f >= LIMIT) failClaim({ ...c, failures: cap(f, LIMIT), pendingCause: "died" }, "died", c.death)
      else queueWake({ ...c, failures: f, pendingCause: "died", pluginIntent: false },
        "launch", if (FAULT == "charged-no-backoff") 0 else chargedWait(f))
    }
  }
  // Machine.died for an end of the claim's live process. What it ended is recorded first, a task
  // whose turn it cut goes back to waiting, and an out-of-memory end of that turn sets the note
  // naming this process. A held suspension ends it suspended, charged nothing (endHeld). Else the
  // death is decided once (DeathCharged): a death after ready with a task or an open turn counts
  // against the deaths limit (chargeDeath), and the relaunch is raised. The decision also takes the
  // two session rules of R7: two like exits of a resume before it registers (INFRA-3651 R3), and a
  // memory kill the session's load caused (INFRA-3651 R5), each choosing a new session for the
  // next launch.
  pure def died(c: Claim, code: str, oom: bool, matched: bool): Claim = {
    val beforeRegister = Set("launching", "shim_connected").contains(c.state)
    val resumed = c.launchSession != 0
    val likes = if (beforeRegister and resumed) (if (c.exitCause == code) cap(c.likeExits + 1, 2) else 1) else 0
    val attributable = oom and matched and unready(c) and resumed and not(c.peerLive)
    val fresh =
      if (FAULT == "memory-attribution" and oom) "memory-load"
      else if (attributable and FAULT != "repeat-memory-load") "memory-load"
      else if ((likes == 2 or (FAULT == "one-exit-forgets" and code == "sigterm" and resumed and beforeRegister))
        and FAULT != "repeat-like-exits") "two-like-exits"
      else c.fresh
    val r = { ...rec(c, "proc", if (FAULT == "failure-class") "agent" else "gone", code),
      at: if (FAULT == "old-death-time") c.death.at else c.clock }
    val cutTurn = oom and c.pending and c.confirmed
    val ended = { ...letGo(c, "died"), gone: true, death: r, likeExits: likes,
      exitCause: if (beforeRegister and resumed) code else "", fresh: fresh, pluginIntent: false, staleHeld: false,
      wake: false, wakeAge: 0, pace: 0, waitFor: 0, waited: 0,
      note: if (cutTurn) { pod: c.pod, generation: c.generation, at: c.clock, task: c.task } else c.note,
      noteUsed: if (cutTurn) false else c.noteUsed,
      peerSession: if (attributable and FAULT == "sibling-session-change") 0 else c.peerSession,
      peerLive: if (attributable and FAULT == "sibling-process-change") true else c.peerLive }
    if (c.suspendHeld and FAULT != "held-death-relaunched")
      { ...ended, state: "suspended", suspendHeld: false, wake: false, wakeAge: 0, pace: 0 }
    else {
      val counts = if (FAULT == "parked-death-counted") not(unready(c)) else not(unready(c)) and (c.pending or c.state == "working")
      val deaths = if (counts and FAULT != "death-uncounted") c.deaths + 1 else c.deaths
      val decided = { ...ended, suspendHeld: false, deathCharged: true, deaths: cap(deaths, LIMIT), pendingCause: "" }
      if (deaths >= LIMIT) failClaim(decided, "died", r)
      else {
        val raised = raiseDeathRelaunch(decided)
        if (attributable and FAULT == "memory-budget-reset") { ...raised, failures: 0 } else raised
      }
    }
  }
  // The issue pod replaced or ended from outside it (displaced, endedFromOutside): no death and no
  // launch failure; the claim resumes in its own session at once, through the pacing. A held
  // suspension ends it suspended.
  pure def podReplaced(c: Claim): Claim =
    if (c.state == "failed") { ...letGo(c, "failed"), live: Set(), pod: 2, stopPending: false }
    else if (c.wake and c.live != Set()) deferEnd(c, "pod-replaced")
    else if (c.live == Set()) { ...c, pod: 2 }
    else {
      val gone = { ...letGo(c, "displaced"), pod: 2, likeExits: 0, exitCause: "", pluginIntent: false, staleHeld: false,
        gone: true,
        ended: { pod: if (FAULT == "ended-new-pod") 2 else c.pod, generation: c.generation, cause: "displaced", at: c.clock } }
      if (c.suspendHeld) { ...gone, state: "suspended", suspendHeld: false, wake: false, wakeAge: 0, pace: 0 }
      else queueWake({ ...gone, state: "launching",
        failures: if (FAULT == "displaced-charged") cap(c.failures + 1, LIMIT) else c.failures }, "launch", 0)
    }
  // registrationDeadline, the agent never ready by it. A held suspension that holds completes
  // here (suspendHeld). A launcher that never connected is the infrastructure's (p1b): the stop and
  // R1's retry, no charge. A connected agent that never registered or never said ready is charged
  // OutcomeNeverRegistered: its process is stopped and relaunched after the charged backoff, or the
  // claim fails at the launch limit.
  pure def deadlinePassed(c: Claim): Claim = {
    if (c.suspendHeld and FAULT != "held-deadline-ignored") suspendNow(c)
    else if (c.wake and FAULT != "deadline-over-refresh") c
    else if (c.state != "launching" and c.failures + 1 >= LIMIT) {
      val terminal = if (FAULT == "deadline-stops-before-fail") letGo(c, "never_ready") else c
      failClaim({ ...terminal, failures: if (FAULT == "deadline-waived") c.failures else LIMIT,
        pendingCause: "never_registered",
        ended: { pod: c.pod, generation: c.generation, cause: "never_ready", at: c.clock } },
        "never_registered", rec(c, "registration", "transient", "never_registered"))
    } else {
      val stopped = letGo(c, "never_ready")
      if (c.state == "launching") infrastructure(stopped, "launch", "transient", "launcher_unconnected", true)
      else {
        val f = if (FAULT == "deadline-waived") c.failures else c.failures + 1
        queueWake({ ...stopped, state: "launching", failures: f, pendingCause: "never_registered" }, "launch", chargedWait(f))
      }
    }
  }
  // The deadline's stop refused by the runtime: nothing is charged, the process is kept, and the
  // deadline's decision is made again after R1's backoff.
  pure def stopRefused(c: Claim): Claim = {
    if (c.wake and FAULT != "deadline-over-refresh") c
    else {
      val retried = infrastructure(c, "kubernetes", "transient", "stop_unanswered", false)
      if (FAULT == "duplicate-generation") queueWake({ ...retried, state: "launching" }, "launch", retried.waitFor) else retried
    }
  }
  // A physical end under a waiting launch is not judged by that launch's timer. The runtime's
  // next sweep still reports it if the refresh is cancelled, retaining its original identity.
  pure def deferEnd(c: Claim, e: str): Claim =
    { ...c, live: Set(), gone: true,
      deferred: { event: e, pod: c.pod, generation: c.generation, at: c.clock },
      pod: if (e == "pod-replaced") 2 else c.pod }
  pure def sweep(c: Claim): Claim = {
    if (c.wake or c.deferred.event == "" or FAULT == "drop-deferred-end") c
    else {
      val observed = { ...c, pod: c.deferred.pod, clock: c.deferred.at, deferred: NO_DEFERRED }
      val judged = if (c.deferred.event == "pod-replaced")
        podReplaced({ ...observed, live: Set(c.deferred.generation) })
        else died(observed, endCode(c.deferred.event),
          Set("memory-load", "unmatched-memory").contains(c.deferred.event), c.deferred.event == "memory-load")
      { ...judged, pod: c.pod, clock: c.clock }
    }
  }
  // register and reregister record the session the agent became and the contract its plugin
  // declared. The first registration of a launch is the launch's success: it ends R1's retry run
  // and the project's run. A current contract clears the stale-plugin mark (PluginRelaunchFor).
  pure def recordRegistration(c: Claim, contract: int): Claim = {
    val first = c.state == "shim_connected"
    { ...c, state: if (first) "registered" else c.state,
      session: if (first and c.launchSession == 0) c.generation + 1 else c.session,
      contract: contract,
      pluginMark: if (contract == 2 and FAULT != "mark-kept") false else c.pluginMark,
      likeExits: if (first) 0 else c.likeExits, exitCause: if (first) "" else c.exitCause,
      sessionGone: if (first) false else c.sessionGone,
      retryDelay: if (first and FAULT != "retry-not-reset") 0 else c.retryDelay,
      projectRun: if (first and FAULT != "run-not-reset") 0 else c.projectRun,
      runTold: if (first and FAULT != "run-not-reset") false else c.runTold,
      waitFor: if (first and not(c.wake)) 0 else c.waitFor, waited: if (first and not(c.wake)) 0 else c.waited,
      registerAttempts: if (first) cap(c.registerAttempts + 1, 3) else c.registerAttempts }
  }
  // staleRegistration over a registration whose plugin declared a stale contract. A claim whose
  // launch installs no plugin stands. A relaunch that already waits is the one that replaces this
  // process. A claim whose last relaunch ran onto this contract is charged OutcomeStalePlugin
  // (charged backoff, fail at the limit); any other is relaunched uncharged onto the current plugin.
  // The refused agent exits.
  pure def staleRegistered(c: Claim): Claim = {
    val r = recordRegistration(c, 1)
    if (not(c.canInstall)) r
    else if (c.wake and FAULT != "stale-over-wait") r
    else if (not(c.lifecycle)) r
    else {
      val left = { ...letGo(r, "stale_plugin"), state: "launching" }
      if (c.pluginMark) {
        val f = if (FAULT == "stale-uncharged") c.failures else c.failures + 1
        if (f >= LIMIT and FAULT != "stale-limit")
          failClaim({ ...(if (FAULT == "stale-stops-before-fail") left else r),
            failures: cap(f, LIMIT), pendingCause: "stale_plugin",
            ended: { pod: c.pod, generation: c.generation, cause: "stale_plugin", at: c.clock } },
            "stale_plugin", rec(c, "registration", "caller_fault", "stale_plugin_contract"))
        else queueWake({ ...left, failures: cap(f, LIMIT), pendingCause: "stale_plugin", pluginIntent: false },
          "launch", chargedWait(cap(f, LIMIT)))
      } else queueWake({ ...left, pluginIntent: true }, "launch", 0)
    }
  }
  // refreshPlugin, the stale-plugin lane's pass: a claim in a turn has its relaunch wait for the
  // turn's end (holdStaleRelaunch); an idle one gets a refresh wake over its live process, which
  // lets that process go only at the wake's turn.
  pure def refreshPlugin(c: Claim): Claim =
    if (c.contract == 2 or c.wake or c.live == Set() or not(Set("registered", "ready", "idle", "working").contains(c.state))) c
    else if (c.state == "working") { ...c, staleHeld: true }
    else if (not(c.lifecycle)) c
    else queueWake({ ...c, pluginIntent: true, staleHeld: false }, "refresh", 0)
  pure def suspendNow(c: Claim): Claim =
    { ...letGo(c, "suspended"), state: "suspended", suspendHeld: false, wake: false, wakeAge: 0, pace: 0,
      staleHeld: false, pluginIntent: false }
  // A suspension: decided at once for an agent with no turn or a claim with no process, held for
  // a turn's end or a launch's ready otherwise (holdSuspension, holdSuspendUntilReady).
  pure def suspendAsked(c: Claim): Claim =
    if (c.live == Set() or Set("ready", "idle").contains(c.state)) suspendNow(c) else { ...c, suspendHeld: true }
  // A note is owed to one task's first post-OOM turn in the death's pod. Failed intermediate
  // launches consume generations, not this obligation. A sentence instead belongs to the actual
  // predecessor process, and is suppressed after background work in its successor.
  pure def beginTurn(c: Claim): Claim = {
    val noteDue = c.note.generation > 0 and (c.note.task == c.task or FAULT == "note-for-new-task") and c.note.pod == c.pod
      and not(c.noteUsed) and c.pending
      and (FAULT != "note-skips-failed-launch" or c.note.generation == c.generation - 1)
    val endedDue = c.ended.generation > 0 and c.ended.generation == c.predecessor and not(c.endedUsed)
      and c.turns == 0 and not(c.background)
      and (FAULT != "sentence-skips-failed-launch" or c.ended.generation == c.generation - 1)
    { ...c, state: "working", confirmed: c.pending, turns: 1, promptFailures: 0, promptRetires: 0,
      noteUsed: c.noteUsed or (c.pending and c.note.task == c.task),
      sentNote: if (noteDue or (FAULT == "repeat-oom-note" and c.note.generation > 0 and c.pending))
        { ...c.note, at: if (FAULT == "note-send-time") c.clock else c.note.at } else NO_NOTE,
      endedUsed: c.endedUsed or c.turns == 0,
      sentEnded: if (endedDue or (FAULT == "repeat-relaunch-sentence" and c.ended.generation > 0))
        { ...c.ended, at: if (FAULT == "sentence-send-time") c.clock else c.ended.at } else NO_END }
  }
  // A turn's end retires the task, ends the deaths count, and runs a held suspension or the
  // stale-plugin relaunch the turn held.
  pure def turnEnded(c: Claim): Claim = {
    val idle = { ...c, state: "idle", pending: false, confirmed: false, deaths: 0, note: NO_NOTE, noteUsed: false }
    if (c.suspendHeld) suspendNow(idle)
    else if (c.staleHeld)
      if (FAULT == "drop-held-refresh") { ...idle, staleHeld: false }
      else refreshPlugin({ ...idle, staleHeld: false })
    else idle
  }
  // chargePrompt over a charged refusal of the pending task's prompt: counted below the limit;
  // at it, the process is retired and relaunched in the same session, or, once retirements run
  // out, the claim fails. Only a retirement that relaunches asks the lifecycle for permission.
  pure def promptRefused(c: Claim): Claim = {
    val f = c.promptFailures + 1
    if (FAULT == "prompt-uncounted") c
    else if (f < PROMPT_LIMIT) { ...c, promptFailures: f }
    else if (c.promptRetires + 1 < RETIRE_LIMIT and not(c.lifecycle)) c
    else if (FAULT == "last-retirement-obeys-lifecycle" and not(c.lifecycle)) c
    else {
      val r = c.promptRetires + 1
      if (r >= RETIRE_LIMIT) failClaim({ ...c, promptFailures: f, promptRetires: r,
        ended: { pod: c.pod, generation: c.generation, cause: "retired", at: c.clock } },
        "prompt_retires_exhausted", rec(c, "envoy", "transient", "prompt_refused"))
      else queueWake({ ...letGo(c, "retired"), state: "launching", promptFailures: 0, promptRetires: r, pluginIntent: false },
        "launch", 0)
    }
  }
  // INFRA-3651 R4 and R6 over today's fresh session (api/freshsession.go). Refused: a held
  // suspension, a turn whose process runs, an unknown process, a queued claim, and a launch in
  // flight with no failure since ready. Taken: a running agent, a stopped claim, a claim stored
  // working with no process, a launch in flight after a failure (R4), and a confirmed dead process
  // whose relaunch waits (R6).
  pure def failedSinceReady(c: Claim): bool =
    c.failures > 0 or (c.startFailure != NO_REC and FAULT != "ignore-uncharged-start")
  pure def freshTakes(c: Claim): bool =
    if (c.suspendHeld) false
    else if (c.state == "working") (c.live == Set() and c.gone and not(c.procUnknown)) or FAULT == "unsafe-fresh-session"
    else if (Set("registered", "ready", "idle", "suspended", "failed", "retired").contains(c.state)) true
    else if (Set("launching", "shim_connected").contains(c.state))
      not(c.procUnknown) and (if (c.live == Set()) (c.gone and c.wake) or failedSinceReady(c)
        else failedSinceReady(c) and FAULT != "fresh-refused")
    else false
  // A taken fresh session stops the process, forgets the recorded session (kept as abandoned,
  // never deleted), takes back the task's turn and launches fresh. A relaunch that already waits
  // keeps its place, pacing, wait and kind; any other launch takes a new paced wake. A stopped claim
  // is retried with its budgets reset; a claim owing no task has its phase restarted (owed work).
  pure def freshEffect(c: Claim): Claim = {
    val phaseRestart = c.worksPhase and (not(c.architect) or FAULT == "architect-restarts-phase")
      and (if (FAULT == "failed-retry-keeps-owed-phase") not(c.pending or c.owed)
        else Set("failed", "retired").contains(c.state) or not(c.pending or c.owed))
      or (FAULT == "restart-other-role-phase" and not(c.architect))
    val forgot = { ...letGo(c, "fresh_session"),
      abandoned: if (c.session != 0) c.session else if (FAULT == "fresh-forgets-abandoned") 0 else c.abandoned,
      session: 0, fresh: "operator", likeExits: 0, exitCause: "", confirmed: false, staleHeld: false,
      deathCharged: false, stopPending: false, owed: c.owed or phaseRestart,
      work: if (phaseRestart) cap(c.work + 1, MAX_EVENTS) else c.work,
      phaseStarts: if (phaseRestart) cap(c.phaseStarts + 1, 3) else c.phaseStarts }
    val retried = if (Set("failed", "retired").contains(c.state))
      { ...forgot, failures: 0, deaths: 0, promptFailures: 0, promptRetires: 0, pendingCause: "", failure: NO_FAILURE }
      else forgot
    if (c.wake and FAULT != "fresh-resets-wake") { ...retried, state: c.state, reraised: true }
    else queueWake({ ...retried, state: "launching", pluginIntent: false }, "launch", 0)
  }
  // The request's initial read and the transition's recheck are separate windows. The shorthand
  // fresh-session event below is the same request with no intervening event.
  pure def sameAsk(c: Claim): bool =
    c.ask.active and c.ask.generation == c.generation and c.ask.pod == c.pod and c.ask.state == c.state
  pure def freshDecision(c: Claim): Claim = {
    val matches = sameAsk(c)
      or (FAULT == "fresh-chases-launch" and c.ask.generation != c.generation)
      or (FAULT == "fresh-after-registration" and c.ask.generation == c.generation and c.ask.state != c.state)
      or (FAULT == "fresh-ignores-pod" and c.ask.generation == c.generation and c.ask.state == c.state)
    val cleared = { ...c, ask: NO_ASK }
    if (matches and freshTakes(c)) freshEffect(cleared) else cleared
  }
  // A daemon restart. The claim's row, the project's run row and the outbox survive; the
  // machine's memory does not: the capacity hold, a held suspension, a stale-plugin intent, R1's
  // retry run and every wake. The boot raises again the relaunch of a claim that waited for one
  // (relaunchRecordedDeath for a decided death, the unfinished launch otherwise).
  pure def restart(c: Claim): Claim = {
    val kept = { ...c, capacityHold: false, suspendHeld: false, pluginIntent: false, staleHeld: false,
      retryDelay: if (FAULT == "restart-keeps-delay") c.retryDelay else 0,
      owedAge: 0, reraised: false, wake: false, wakeKind: "launch", wakeAge: 0, pace: 0, waitFor: 0, waited: 0, ask: NO_ASK,
      projectRun: if (FAULT == "restart-loses-run") 0 else c.projectRun }
    val awaiting = c.live == Set() and c.deferred.event == "" and (c.wake or c.deathCharged)
      and Set("launching", "shim_connected", "registered", "ready", "idle", "working").contains(c.state)
    if (not(awaiting) or FAULT == "restart-drops-relaunch") kept
    else if (c.deathCharged) raiseDeathRelaunch(kept)
    else queueWake({ ...kept, state: "launching" }, "launch", 0)
  }
  // One scheduler opportunity. Unheld owed work moves toward delivery, an unheld wake whose place
  // and wait have come launches, and then time advances to the claim's next timer (the scheduler
  // sleeps until it). A refresh wake whose claim registered current or started a turn is dropped
  // at its turn (refreshOverturned); otherwise it lets the stale process go first.
  pure def pulse(c: Claim): Claim = {
    val stalled = held(c) and FAULT != "count-held-time"
    val owes = c.owed and not(stalled)
    val age = if (owes) c.owedAge + 1 else c.owedAge
    val deliver = owes and age >= 2 and FAULT != "lose-owed-work" and FAULT != "discard-owed-work"
    val wakes = c.wake and not(stalled)
    val due = wakes and c.pace == 0 and c.waited >= c.waitFor and c.generation < MAX_GENERATION and FAULT != "lose-relaunch-wake"
    val updated = { ...c,
      clock: cap(c.clock + 1, MAX_EVENTS),
      owed: c.owed and not(deliver or (owes and age >= 2 and FAULT == "discard-owed-work")),
      pending: c.pending or deliver, owedAge: if (deliver) 0 else cap(age, PROGRESS_BOUND + 1),
      task: if (deliver) c.work else c.task,
      wakeAge: cap(if (wakes) c.wakeAge + 1 else c.wakeAge, PROGRESS_BOUND + 1),
      pace: if (wakes and c.pace > 0) c.pace - 1 else c.pace, waited: c.waitFor }
    if (not(due)) updated
    else if (c.wakeKind == "launch" and c.reraised and FAULT == "discard-relaunch")
      { ...updated, wake: false, wakeAge: 0, pace: 0 }
    else if (c.wakeKind == "refresh" and ((c.contract == 2 and FAULT != "refresh-ignores-current")
      or (c.state == "working" and FAULT != "refresh-over-turn")))
      { ...updated, wake: false, wakeAge: 0, pace: 0, pluginIntent: false }
    else start(if (c.wakeKind == "refresh") letGo(updated, "stale_plugin") else updated)
  }
  pure def closed(c: Claim): Claim =
    { ...letGo(c, "closed"), state: "retired", closedSession: c.session,
      wake: false, wakeAge: 0, pace: 0, staleHeld: false, pluginIntent: false }
  // A reopen is the retry of a retired claim (A10 of INFRA-714): its recorded session is resumed,
  // and its budgets start again.
  pure def reopened(c: Claim): Claim =
    queueWake({ ...c, state: "launching", session: if (FAULT == "reopen-new-session") 0 else c.session,
      failures: 0, deaths: 0, promptFailures: 0, promptRetires: 0, pendingCause: "", failure: NO_FAILURE }, "launch", 0)
  pure val EVENTS = Set(
    "spawn", "hello", "register", "register-unanswered", "register-4xx", "stale-register", "ready",
    "deadline", "stop-refused", "permanent-register", "permanent-stop", "final-stop-refused", "final-stop-succeeded",
    "infra-launch", "permanent-start", "peer-infra",
    "agent-exit", "different-exit", "memory-load", "unmatched-memory", "repeat-death", "pod-replaced", "sweep",
    "process-unreadable", "turn", "end-turn", "owe", "background-work", "prompt-refused",
    "close", "reopen", "fresh-session", "fresh-read", "fresh-decide", "phase-move", "architect",
    "issue-other-role", "issue-this-role", "suspend", "resume",
    "store-unreadable", "store-readable", "session-missing", "peer-alive", "peer-gone", "peer-relaunched",
    "capacity-on", "capacity-off", "running-on", "running-off", "lifecycle-off", "lifecycle-on",
    "stale-plugin", "upgrade", "no-install", "restart", "pulse",
    "intake-permanent", "intake-transient", "intake-hour")
  pure def canTake(c: Claim, e: str): bool = {
    val inFlight = c.live != Set()
    if (e == "spawn") c.state == "queued" and c.generation < MAX_GENERATION
    else if (e == "hello" or e == "infra-launch" or e == "permanent-start") c.state == "launching" and inFlight
    else if (e == "register") Set("shim_connected", "registered", "ready", "idle", "working").contains(c.state) and inFlight
    else if (e == "register-unanswered" or e == "permanent-register") c.state == "shim_connected" and inFlight
    else if (e == "register-4xx") Set("shim_connected", "registered").contains(c.state) and inFlight
    else if (e == "stale-register") Set("shim_connected", "registered", "ready", "idle").contains(c.state) and inFlight
    else if (e == "ready") c.state == "registered" and inFlight
    else if (e == "deadline") unready(c)
      and (c.wake or (c.suspendHeld and (inFlight or c.gone))
        or (inFlight and c.lifecycle and c.waited >= c.waitFor))
    else if (e == "stop-refused" or e == "permanent-stop")
      unready(c) and not(c.suspendHeld) and (c.wake or (inFlight and c.lifecycle
        and (c.waited >= c.waitFor or FAULT == "stop-before-wait")
        and (c.state == "launching" or c.failures + 1 < LIMIT)))
    else if (e == "sweep") c.deferred.event != ""
    else if (e == "final-stop-refused" or e == "final-stop-succeeded") c.state == "failed" and c.stopPending
    else if (Set("agent-exit", "different-exit", "memory-load", "unmatched-memory").contains(e)) inFlight and c.state != "failed"
    else if (e == "repeat-death")
      c.deathCharged and not(inFlight) and not(c.wake) and c.lifecycle
        and not(Set("failed", "suspended", "retired", "queued").contains(c.state))
    else if (e == "pod-replaced") c.pod == 1
    else canTakeWork(c, e)
  }
  pure def canTakeWork(c: Claim, e: str): bool = {
    val inFlight = c.live != Set()
    if (e == "process-unreadable") inFlight and not(c.procUnknown)
    else if (e == "turn") Set("ready", "idle").contains(c.state) and inFlight
    else if (e == "end-turn") c.state == "working" and inFlight
    else if (e == "owe") not(c.owed) and not(c.pending)
    else if (e == "background-work") runnable(c) and inFlight and not(c.background)
    else if (e == "prompt-refused") Set("ready", "idle").contains(c.state) and inFlight and c.pending
    else if (e == "close") Set("ready", "idle").contains(c.state) and inFlight
    else if (e == "reopen") c.state == "retired"
    else if (e == "fresh-session") c.state != "queued"
    else if (e == "fresh-read") c.state != "queued" and not(c.ask.active) and freshTakes(c)
    else if (e == "fresh-decide") c.ask.active
    else if (e == "phase-move") not(c.architect) and c.phase == 1 and c.generation > 0 and not(c.pending or c.owed)
    else if (e == "architect") c.state == "queued" and c.generation == 0 and not(c.architect)
    else if (e == "issue-other-role") c.worksPhase
    else if (e == "issue-this-role") not(c.worksPhase)
    else if (e == "suspend") (unready(c) or runnable(c)) and not(c.suspendHeld)
    else if (e == "resume") c.state == "suspended"
    else if (e == "store-unreadable") c.storeReadable
    else if (e == "store-readable") not(c.storeReadable)
    else if (e == "session-missing") c.session != 0 and not(c.sessionGone)
    else if (e == "peer-alive") not(c.peerLive)
    else if (e == "peer-gone") c.peerLive
    // The sibling's own relaunch and the intake read nothing of this claim, so their events come
    // before its first launch; every interleaving with the claim's events gives the same states.
    else if (e == "peer-relaunched") c.state == "queued" and c.generation == 0 and c.peerSession == 1
    else if (e == "capacity-on") not(c.capacityHold)
    else if (e == "capacity-off") c.capacityHold
    else if (e == "running-on") not(c.runningHold)
    else if (e == "running-off") c.runningHold
    else if (e == "lifecycle-off") c.lifecycle
    else if (e == "lifecycle-on") not(c.lifecycle)
    else if (e == "stale-plugin") c.contract == 1 and c.canInstall and not(c.suspendHeld)
    else if (e == "upgrade") c.contract == 2 and c.generation > 0
    else if (e == "no-install") c.canInstall
    else if (e == "restart") c.generation > 0
    else if (e == "intake-permanent") c.state == "queued" and c.generation == 0 and not(c.intakeGaveUp)
    else if (e == "intake-transient") c.state == "queued" and c.generation == 0 and not(c.intakeGaveUp)
    else if (e == "intake-hour") c.state == "queued" and c.generation == 0 and c.intakeMinutes == 0
      and (c.intakeDeliveries > 0 or FAULT == "intake-hour-before-failure")
    else true
  }
  pure def effect(c: Claim, e: str): Claim = {
    if (e == "spawn") start(c)
    else if (e == "hello") { ...c, state: "shim_connected" }
    else if (e == "register") recordRegistration(c, 2)
    else if (e == "register-unanswered")
      if (FAULT == "register-no-retry") { ...letGo(c, "never_ready"), state: "launching" }
      else { ...c, registerAttempts: cap(c.registerAttempts + 1, 3) }
    else if (e == "register-4xx")
      if (FAULT == "register-4xx-waits") { ...c, registerAttempts: cap(c.registerAttempts + 1, 3) }
      else if (c.wake and FAULT != "judge-during-wait")
        deferEnd({ ...c, registerAttempts: cap(c.registerAttempts + 1, 3) }, e)
      else died({ ...c, registerAttempts: cap(c.registerAttempts + 1, 3) }, "exit-2", false, false)
    else if (e == "stale-register") staleRegistered(c)
    else if (e == "ready") {
      val up = { ...c, state: "ready", failures: 0,
        startFailure: if (FAULT == "ready-keeps-failure") c.startFailure else NO_REC,
        pendingCause: if (FAULT == "ready-keeps-failure") c.pendingCause else "" }
      if (c.suspendHeld) suspendNow(up) else up
    }
    else if (e == "deadline") deadlinePassed(c)
    else if (e == "stop-refused") stopRefused(c)
    else if (e == "permanent-register")
      if (FAULT == "permanent-registration-retried") c
      else failClaim(c, "launch_refused", rec(c, "postgres", "permanent", "registration_forbidden"))
    else if (e == "permanent-stop")
      if (c.wake and FAULT != "deadline-over-refresh") c
      else infrastructure(c, "kubernetes", "permanent", "Forbidden", false)
    else if (e == "final-stop-refused")
      if (FAULT == "final-stop-retried") queueWake({ ...c, stopPending: false }, "launch", 0)
      else { ...c, stopPending: false }
    else if (e == "final-stop-succeeded") { ...c, live: Set(), stopPending: false }
    else if (e == "infra-launch") infrastructure(c, "kubernetes", "transient", "ServiceUnavailable", true)
    else if (e == "permanent-start") infrastructure(c, "kubernetes", "permanent", "Forbidden", true)
    else if (e == "peer-infra") countProject(c)
    else if (isAgentEnd(e)) {
      if (c.wake and FAULT != "judge-during-wait") deferEnd(c, e)
      else died(c, endCode(e), e == "memory-load" or e == "unmatched-memory", e == "memory-load")
    }
    else if (e == "repeat-death")
      raiseDeathRelaunch(if (FAULT == "double-death-charge") { ...c, deaths: cap(c.deaths + 1, LIMIT) } else c)
    else if (e == "pod-replaced") podReplaced(c)
    else if (e == "sweep") sweep(c)
    else effectWork(c, e)
  }
  pure def effectWork(c: Claim, e: str): Claim = {
    if (e == "process-unreadable") { ...c, procUnknown: true }
    else if (e == "turn") beginTurn(c)
    else if (e == "end-turn") turnEnded(c)
    else if (e == "owe") { ...c, owed: true, owedAge: 0, work: cap(c.work + 1, MAX_EVENTS) }
    else if (e == "background-work") { ...c, background: true }
    else if (e == "prompt-refused") promptRefused(c)
    else if (e == "close") closed(c)
    else if (e == "reopen") reopened(c)
    else if (e == "fresh-session") if (freshTakes(c)) freshEffect(c) else c
    else if (e == "fresh-read") { ...c, ask: { active: true, generation: c.generation, pod: c.pod, state: c.state } }
    else if (e == "fresh-decide") freshDecision(c)
    else if (e == "phase-move") { ...c, phase: 2, phaseStarts: 1, owed: true, owedAge: 0, work: cap(c.work + 1, MAX_EVENTS) }
    else if (e == "architect") { ...c, architect: true, phase: 0, phaseStarts: 0 }
    else if (e == "issue-other-role") { ...c, worksPhase: false }
    else if (e == "issue-this-role") { ...c, worksPhase: true }
    else if (e == "suspend") suspendAsked(c)
    else if (e == "resume") queueWake({ ...c, state: "launching" }, "launch", 0)
    else if (e == "store-unreadable") { ...c, storeReadable: false }
    else if (e == "store-readable") { ...c, storeReadable: true }
    else if (e == "session-missing") { ...c, sessionGone: true }
    else if (e == "peer-alive") { ...c, peerLive: true }
    else if (e == "peer-gone") { ...c, peerLive: false }
    else if (e == "peer-relaunched") { ...c, peerSession: 2, peerFailures: 1 }
    else if (e == "capacity-on")
      if (FAULT == "capacity-hold-stops-turn" and c.state == "working")
        { ...c, capacityHold: true, live: Set(), state: "ready", confirmed: false }
      else { ...c, capacityHold: true }
    else if (e == "capacity-off") { ...c, capacityHold: false }
    else if (e == "running-on") { ...c, runningHold: true }
    else if (e == "running-off") { ...c, runningHold: false }
    else if (e == "lifecycle-off") { ...c, lifecycle: false }
    else if (e == "lifecycle-on") { ...c, lifecycle: true }
    else if (e == "stale-plugin") refreshPlugin(c)
    // A daemon release with a newer plugin contract: the restart, and every recorded contract and
    // relaunch mark now names a contract the daemon has moved past.
    else if (e == "upgrade") { ...restart(c), contract: 1, pluginMark: false }
    else if (e == "no-install") { ...c, canInstall: false }
    else if (e == "restart") restart(c)
    else if (e == "pulse") pulse(c)
    else if (e == "intake-permanent")
      { ...c, intakeGaveUp: FAULT != "intake-retry-permanent", intakeDeliveries: cap(c.intakeDeliveries + 1, 21) }
    else if (e == "intake-transient")
      if (c.intakeDeliveries >= 21 and FAULT == "intake-blocks-late") c
      else { ...c, intakeDeliveries: cap(c.intakeDeliveries + 1, 22),
        intakeGaveUp: (c.intakeDeliveries + 1 >= 21 and c.intakeMinutes >= 60) or FAULT == "intake-transient-early" }
    else if (e == "intake-hour") { ...c, intakeMinutes: 60 }
    else c
  }

  // The monitors below read the state before an event, the event and the state after it. They are
  // written apart from the transitions above, from the requirements' own terms.
  pure def isAgentEnd(e: str): bool = Set("agent-exit", "different-exit", "register-4xx", "memory-load", "unmatched-memory").contains(e)
  pure def endCode(e: str): str =
    if (e == "agent-exit") "exit-1" else if (e == "different-exit") "sigterm" else if (e == "register-4xx") "exit-2" else "OOMKilled"
  pure def beforeReady(a: Claim): bool = Set("launching", "shim_connected", "registered").contains(a.state)
  // INFRA-3651 R5's attribution: a matched memory kill of a launch that loaded the recorded
  // session, before its agent was ready, with no other live role process in the container.
  pure def loadKill(a: Claim, e: str): bool = e == "memory-load" and beforeReady(a) and a.launchSession != 0 and not(a.peerLive)
  pure def stepOf(failures: int): int =
    if (failures == 1) 2 else if (failures == 2) 4 else if (failures == 3) 8 else if (failures == 4) 16 else if (failures == 5) 32 else 64
  pure def inJitter(wait: int, failures: int): bool = 2 * wait >= stepOf(failures) and wait <= stepOf(failures)
  pure def doubled(previous: int): int = if (previous == 0) 1 else if (previous >= 32) 64 else 2 * previous
  pure def wakeDue(a: Claim): bool =
    a.wake and not(a.capacityHold or a.runningHold or not(a.lifecycle)) and a.pace == 0 and a.waited >= a.waitFor
      and a.generation < MAX_GENERATION
  pure def mayTakeFresh(a: Claim): bool =
    not(a.suspendHeld) and (
      (a.state == "working" and a.live == Set() and a.gone and not(a.procUnknown))
      or Set("registered", "ready", "idle", "suspended", "failed", "retired").contains(a.state)
      or (Set("launching", "shim_connected").contains(a.state) and not(a.procUnknown)
        and ((a.live == Set() and ((a.gone and a.wake) or a.failures > 0 or a.startFailure != NO_REC))
          or (a.live != Set() and (a.failures > 0 or a.startFailure != NO_REC)))))
  pure def noteDueAt(a: Claim): bool =
    a.note.generation > 0 and a.note.task == a.task and a.note.pod == a.pod and not(a.noteUsed) and a.pending
  pure def sentenceDueAt(a: Claim): bool =
    a.ended.generation > 0 and a.ended.generation == a.predecessor and not(a.endedUsed) and a.turns == 0 and not(a.background)
  pure def failedBy(a: Claim, e: str): Failed = {
    val at = { pod: a.pod, generation: a.generation }
    if (e == "permanent-start") { cause: "launch_refused", boundary: "kubernetes", class: "permanent", code: "Forbidden", pod: at.pod, generation: at.generation }
    else if (e == "permanent-register") { cause: "launch_refused", boundary: "postgres", class: "permanent", code: "registration_forbidden", pod: at.pod, generation: at.generation }
    else if (e == "permanent-stop") { cause: "launch_refused", boundary: "kubernetes", class: "permanent", code: "Forbidden", pod: at.pod, generation: at.generation }
    else if (isAgentEnd(e)) { cause: "died", boundary: "proc", class: "gone", code: endCode(e), pod: at.pod, generation: at.generation }
    else if (e == "deadline") { cause: "never_registered", boundary: "registration", class: "transient", code: "never_registered", pod: at.pod, generation: at.generation }
    else if (e == "stale-register") { cause: "stale_plugin", boundary: "registration", class: "caller_fault", code: "stale_plugin_contract", pod: at.pod, generation: at.generation }
    else if (e == "prompt-refused") { cause: "prompt_retires_exhausted", boundary: "envoy", class: "transient", code: "prompt_refused", pod: at.pod, generation: at.generation }
    else { cause: "died", boundary: a.death.boundary, class: a.death.class, code: a.death.code, pod: a.death.pod, generation: a.death.generation }
  }
  pure def monitor(a: Claim, e: str, b: Claim): Set[str] = {
    val observedEvent = if (e == "sweep") a.deferred.event else e
    val observed = if (e == "sweep")
      { ...a, pod: a.deferred.pod, generation: a.deferred.generation, clock: a.deferred.at } else a
    val agent = not(a.wake) and ((isAgentEnd(e) and a.live != Set())
      or (e == "sweep" and isAgentEnd(a.deferred.event)))
    val displaced = e == "sweep" and a.deferred.event == "pod-replaced" and not(a.wake)
    val timer = Set("deadline", "stop-refused", "permanent-stop").contains(e)
    val launched = b.generation > a.generation
    val started = launched and b.live.contains(b.generation)
    val storeFailed = launched and not(started)
    val unconnected = e == "deadline" and not(a.wake) and a.state == "launching" and not(a.suspendHeld)
    val connected = e == "deadline" and not(a.wake) and a.state != "launching" and not(a.suspendHeld)
    val infraStart = e == "infra-launch" or e == "permanent-start" or unconnected or storeFailed
    val infra = infraStart or e == "permanent-register"
      or (Set("stop-refused", "permanent-stop").contains(e) and not(a.wake))
    val firstRegistration = (e == "register" or e == "stale-register") and a.state == "shim_connected"
    val counted = infraStart or e == "peer-infra"
    val runAfter = if (firstRegistration) 0 else if (counted) cap(a.projectRun + 1, 7) else a.projectRun
    val told = counted and a.projectRun == 5 and not(a.runTold)
    val countsDeath = not(beforeReady(a)) and (a.pending or a.state == "working")
    val deathsAfter = a.deaths + (if (countsDeath) 1 else 0)
    val load = agent and loadKill(a, observedEvent)
    val loadStart = started and a.fresh == "memory-load"
    val restarting = e == "restart" or e == "upgrade"
    val awaiting = a.live == Set() and a.deferred.event == "" and (a.wake or a.deathCharged)
      and Set("launching", "shim_connected", "registered", "ready", "idle", "working").contains(a.state)
    val bootCharges = awaiting and a.deathCharged and a.lifecycle and a.pendingCause != "died"
    val freshEvent = e == "fresh-session" or e == "fresh-decide"
    val freshOk = freshEvent and mayTakeFresh(a) and (e == "fresh-session" or sameAsk(a))
    val refreshCancelled = e == "pulse" and wakeDue(a) and a.wakeKind == "refresh" and (a.contract == 2 or a.state == "working")
    val lostAtRestart = restarting and not(awaiting)
    val expectStart =
      if (e == "infra-launch") rec(a, "kubernetes", "transient", "ServiceUnavailable")
      else if (e == "permanent-start") rec(a, "kubernetes", "permanent", "Forbidden")
      else if (unconnected) rec(a, "launch", "transient", "launcher_unconnected")
      else rec(b, "launch", "transient", "session_store")
    val expectedFailure = if (agent) failedBy(observed, observedEvent) else failedBy(a, e)
    val phaseRestart = not(a.architect) and a.worksPhase
      and (Set("failed", "retired").contains(a.state) or not(a.pending or a.owed))
    val lateStop = (connected and a.failures + 1 >= LIMIT)
      or (e == "stale-register" and not(a.wake) and a.lifecycle and a.canInstall and a.pluginMark and a.failures + 1 >= LIMIT)
    Set(
      {rule: "infraFailureChargesNothing", ok: not(infra) or (b.failures == a.failures and b.deaths == a.deaths
        and b.promptFailures == a.promptFailures and b.promptRetires == a.promptRetires)},
      {rule: "permanentStartFailsAtOnce", ok: e != "permanent-start" or (b.state == "failed" and b.live == Set() and not(b.wake)
        and b.failure == failedBy(a, e))},
      {rule: "permanentInfrastructureFailsAtOnce", ok: not(e == "permanent-register" or (e == "permanent-stop" and not(a.wake)))
        or (b.state == "failed" and b.live == a.live and b.stopPending and not(b.wake) and b.failure == failedBy(a, e))},
      {rule: "controllerToldOnceAtTheSixthInARun", ok: b.projectRun == runAfter
        and b.controllerNotices == (if (told) cap(a.controllerNotices + 1, 3) else a.controllerNotices)
        and b.runTold == (if (firstRegistration) false else a.runTold or told)},
      {rule: "agentFailureCharged", ok: not(agent) or a.suspendHeld or (
        if (deathsAfter >= LIMIT) b.state == "failed" and b.failure.cause == "died" and b.failures == a.failures
        else if (not(a.lifecycle)) b.failures == a.failures and b.deaths == deathsAfter and b.deathCharged and not(b.wake)
        else if (a.failures + 1 >= LIMIT) b.state == "failed" and b.failure.cause == "died" and b.failures == LIMIT and b.deaths == deathsAfter
        else b.failures == a.failures + 1 and b.deaths == deathsAfter and b.wake and b.state == a.state
          and b.pendingCause == "died" and inJitter(b.waitFor, a.failures + 1))},
      {rule: "loadMemoryKillIsTheAgents", ok: not(load) or a.suspendHeld or deathsAfter >= LIMIT
        or b.failures == (if (a.lifecycle) cap(a.failures + 1, LIMIT) else a.failures)},
      {rule: "aReopenResumesItsSession", ok: (e != "reopen" or b.session == a.session)
        and (not(started) or a.session == 0 or a.fresh != "" or a.sessionGone or (b.launchSession == a.session and b.session == a.session))},
      {rule: "twoLikeExitsStartNew", ok: (not(agent and Set("launching", "shim_connected").contains(a.state) and a.launchSession != 0
          and a.likeExits >= 1 and a.exitCause == endCode(observedEvent)) or a.suspendHeld or b.fresh != "")
        and (not(started and a.fresh == "two-like-exits") or (b.launchSession == 0 and b.abandoned == a.session and b.freshTaken == "two-like-exits"))
        and (not(b.fresh == "two-like-exits" and a.fresh != "two-like-exits")
          or (agent and Set("launching", "shim_connected").contains(a.state) and a.launchSession != 0
            and a.likeExits == 1 and a.exitCause == endCode(observedEvent)))},
      {rule: "loadMemoryKillStartsNew", ok: (not(load) or b.fresh == "memory-load")
        and (not(started and a.fresh == "memory-load") or (b.launchSession == 0 and b.abandoned == a.session and b.freshTaken == "memory-load"))},
      {rule: "registerRetriedInsideTheDeadline", ok: e != "register-unanswered" or (b.state == a.state and b.live == a.live
        and b.wake == a.wake and b.failures == a.failures and b.registerAttempts == cap(a.registerAttempts + 1, 3))},
      {rule: "outOfMemoryNoteOnlyInItsPodsFirstTurn", ok: (e != "turn" or b.sentNote == (if (noteDueAt(a)) a.note else NO_NOTE))
        and (not(agent and Set("memory-load", "unmatched-memory").contains(observedEvent) and a.pending and a.confirmed)
          or (b.note == { pod: observed.pod, generation: observed.generation, at: observed.clock, task: a.task } and not(b.noteUsed)))},
      {rule: "freshSessionTakenBetweenFailedLaunches", ok: not(freshOk) or (b.session == 0 and b.live == Set()
        and b.abandoned == (if (a.session != 0) a.session else a.abandoned) and b.state == (if (a.wake) a.state else "launching") and b.wake
        and b.pending == a.pending and b.failures == (if (Set("failed", "retired").contains(a.state)) 0 else a.failures))},
      {rule: "NoDuplicateLiveGeneration", ok: b.live.size() <= 1},
      {rule: "owedWorkReachesTheClaim", ok: b.owedAge <= PROGRESS_BOUND
        and (not(a.owed) or b.owed or (e == "pulse" and b.pending and b.task == a.work))},
      {rule: "relaunchWakeReachesLaunch", ok: (b.wakeAge <= PROGRESS_BOUND or b.generation >= MAX_GENERATION)
        and (not(a.wake) or b.wake or launched or Set("failed", "suspended", "retired").contains(b.state)
          or refreshCancelled or lostAtRestart)},
      {rule: "failureFieldsRecorded", ok: (not(infraStart) or b.startFailure == expectStart)
        and (not(b.state == "failed" and a.state != "failed") or (b.failure == expectedFailure and CLASSES.contains(b.failure.class)))
        and (not(agent) or (b.death == rec(observed, "proc", "gone", endCode(observedEvent)) and CLASSES.contains(b.death.class)))},
      {rule: "transientRetryBackoff", ok: (not(infra and not(b.state == "failed")) or (b.retryDelay == doubled(a.retryDelay)
          and b.waitFor == b.retryDelay and b.waited == 0 and b.generation == a.generation + (if (storeFailed) 1 else 0)))
        and (not(firstRegistration) or b.retryDelay == 0)
        and (not(restarting) or b.retryDelay == 0)
        and (infra or firstRegistration or restarting or b.retryDelay == a.retryDelay)},
      {rule: "intakeGivesUpByClass", ok: (e != "intake-permanent" or b.intakeGaveUp)
        and (e != "intake-transient" or b.intakeGaveUp == (a.intakeDeliveries + 1 >= 21 and a.intakeMinutes >= 60))
        and (b.intakeMinutes == 0 or b.intakeDeliveries > 0)
        and (not(canTake(b, "intake-hour")) or b.intakeDeliveries > 0)},
      {rule: "registration4xxStopsAtOnce", ok: e != "register-4xx" or (b.live == Set()
        and (not(a.lifecycle) or Set("failed", "suspended").contains(b.state)
          or (b.wake and b.waitFor <= stepOf(cap(a.failures + 1, LIMIT)))))},
      {rule: "memoryRecoveryIsAttributed", ok: not(b.fresh == "memory-load" and a.fresh != "memory-load") or load},
      {rule: "freshSessionRefusesUnsafeProcesses", ok: not(freshEvent) or freshOk
        or b == (if (e == "fresh-decide") { ...a, ask: NO_ASK } else a)},
      {rule: "memoryRecoveryKeepsWorkAndSiblings", ok: not(load or loadStart) or (
        b.pending == (a.pending or (e == "pulse" and a.owed and not(held(a)) and a.owedAge + 1 >= 2))
        and (not(load) or b.session == a.session)
        and (not(a.owed) or b.owed or b.pending) and b.peerSession == a.peerSession
        and b.work == a.work
        and b.task == (if (e == "pulse" and a.owed and not(held(a)) and a.owedAge + 1 >= 2) a.work else a.task)
        and b.peerFailures == a.peerFailures and b.peerLive == a.peerLive
        and b.phase == a.phase and b.phaseStarts == a.phaseStarts
        and (not(loadStart) or (b.failures == a.failures and b.deaths == a.deaths
          and b.promptFailures == a.promptFailures and b.promptRetires == a.promptRetires)))},
      {rule: "relaunchSentenceOnlyInTheFirstTurn", ok: (e != "turn" or b.sentEnded == (if (sentenceDueAt(a)) a.ended else NO_END))
        and (b.ended == a.ended or (b.ended.pod == (if (a.deferred.event != "") a.deferred.pod else a.pod)
          and b.ended.generation == a.generation
          and b.ended.at == (if (a.deferred.event != "") a.deferred.at else b.clock)))},
      {rule: "stalePluginChargesOnlyARepeatedStaleRegistration", ok: e != "stale-register" or (
        if (not(a.canInstall) or not(a.lifecycle)) b.failures == a.failures and b.live == a.live
        else if (a.wake) b.failures == a.failures and b.live == a.live and b.wake and b.wakeAge == a.wakeAge and b.pace == a.pace
        else if (a.pluginMark)
          (if (a.failures + 1 >= LIMIT) b.state == "failed" and b.failure.cause == "stale_plugin"
           else b.failures == a.failures + 1 and b.wake and b.live == Set() and b.waitFor == stepOf(a.failures + 1))
        else b.failures == a.failures and b.wake and b.live == Set() and b.pluginIntent and b.waitFor == 0)},
      {rule: "holdTimeIsExcluded", ok: e != "pulse" or not(held(a)) or (b.owedAge == a.owedAge and b.wakeAge == a.wakeAge
        and b.generation == a.generation and b.pending == a.pending)},
      {rule: "oneDeathChargesOnce", ok: e != "repeat-death" or (b.deaths == a.deaths and b.death == a.death and b.ended == a.ended
        and b.failures == (if (a.pendingCause == "died") a.failures else cap(a.failures + 1, LIMIT)))},
      {rule: "aMissingSessionStartsFresh", ok: not(started and a.session != 0 and a.fresh == "" and a.sessionGone and a.storeReadable)
        or (b.launchSession == 0 and b.abandoned == a.session and b.freshTaken == "missing")},
      {rule: "aReraiseKeepsItsOwedPlace", ok: not(freshOk and a.wake) or (b.wakeAge == a.wakeAge and b.pace == a.pace
        and b.waitFor == a.waitFor and b.waited == a.waited and b.wakeKind == a.wakeKind)},
      {rule: "sessionStoreFailureKeepsItsSession", ok: not(launched and a.session != 0 and a.fresh == "" and not(a.storeReadable))
        or (not(started) and b.session == a.session and b.failures == a.failures and b.wake)},
      {rule: "restartKeepsDurableState", ok: not(restarting) or (b.session == a.session and b.abandoned == a.abandoned
        and b.fresh == a.fresh and b.likeExits == a.likeExits and b.deaths == a.deaths and b.promptFailures == a.promptFailures
        and b.promptRetires == a.promptRetires and b.projectRun == a.projectRun and b.runTold == a.runTold
        and b.controllerNotices == a.controllerNotices and b.pending == a.pending and b.owed == a.owed and b.note == a.note
        and b.ended == a.ended and b.live == a.live and b.generation == a.generation
        and not(b.capacityHold) and not(b.suspendHeld) and not(b.pluginIntent) and not(b.staleHeld)
        and (b.state == "failed" or (b.wake == (awaiting and (a.lifecycle or not(a.deathCharged)))
          and b.failures == (if (bootCharges) a.failures + 1 else a.failures)))
        and (if (e == "upgrade") b.contract == 1 and not(b.pluginMark) else b.contract == a.contract and b.pluginMark == a.pluginMark))},
      {rule: "staleRelaunchWaitsOutTheTurn", ok: (not(e == "stale-plugin" and a.state == "working" and a.contract == 1
          and not(a.wake) and a.live != Set()) or (b.staleHeld and b.live == a.live and not(b.wake)))
        and (not(e == "pulse" and wakeDue(a) and a.wakeKind == "refresh" and (a.contract == 2 or a.state == "working"))
          or (b.generation == a.generation and not(b.wake) and b.live == a.live))
        and (e != "register" or not(b.pluginMark))},
      {rule: "aDeadlineChargesOnlyAConnectedAgent", ok: (not(connected) or (
          if (a.failures + 1 >= LIMIT) b.state == "failed" and b.failure.cause == "never_registered"
          else b.failures == a.failures + 1 and b.wake and b.live == Set() and b.pendingCause == "never_registered"
            and b.waitFor == stepOf(a.failures + 1)))
        and (not(e == "deadline" and a.suspendHeld) or (b.state == "suspended" and b.failures == a.failures))},
      {rule: "aRefusedPromptIsChargedAsToday", ok: (e != "prompt-refused" or (
          if (a.promptFailures + 1 < PROMPT_LIMIT) b.promptFailures == a.promptFailures + 1 and b.live == a.live and b.state == a.state
          else if (a.promptRetires + 1 >= RETIRE_LIMIT) b.state == "failed" and b.failure.cause == "prompt_retires_exhausted" and b.failures == a.failures
          else if (not(a.lifecycle)) b == a
          else b.promptRetires == a.promptRetires + 1 and b.promptFailures == 0 and b.live == Set() and b.wake
            and b.session == a.session and b.failures == a.failures))
        and (e != "turn" or (b.promptFailures == 0 and b.promptRetires == 0))},
      {rule: "heldOrDisplacedEndChargesNothing", ok: (not(e == "pod-replaced" and a.live != Set() and not(a.wake) and a.state != "failed") or (b.failures == a.failures
          and b.deaths == a.deaths and not(b.deathCharged) and b.live == Set() and b.pod != a.pod
          and (if (a.suspendHeld) b.state == "suspended" else b.wake and b.waitFor == 0)))
        and (not(displaced) or (b.failures == a.failures and b.deaths == a.deaths and b.live == Set()
          and (if (a.suspendHeld) b.state == "suspended" else b.wake and b.waitFor == 0)))
        and (not(agent and a.suspendHeld) or (b.state == "suspended" and b.failures == a.failures and b.deaths == a.deaths and not(b.wake)))},
      {rule: "aWaitingLaunchOwnsItsObservation", ok: not((isAgentEnd(e) or e == "pod-replaced" or timer) and a.wake
          and not(e == "deadline" and a.suspendHeld))
        or (b.failures == a.failures and b.deaths == a.deaths and b.death == a.death and b.ended == a.ended
          and b.wake and b.wakeKind == a.wakeKind and b.wakeAge == a.wakeAge and b.pace == a.pace and b.waitFor == a.waitFor
          and (not(timer) or b == a))},
      {rule: "readyAndFailureClearTheirCauses", ok: (e != "ready" or (b.startFailure == NO_REC and b.pendingCause == ""))
        and (b.state != "failed" or b.pendingCause == "")},
      {rule: "freshDecisionIsFenced", ok: e != "fresh-decide"
        or (a.ask.active and a.ask.generation == a.generation and a.ask.pod == a.pod and a.ask.state == a.state)
        or b == { ...a, ask: NO_ASK }},
      {rule: "freshSessionRestartsOnlyItsWorkerPhase", ok: not(freshOk) or (
        b.phase == a.phase and b.architect == a.architect
        and b.phaseStarts == (if (phaseRestart) cap(a.phaseStarts + 1, 3) else a.phaseStarts)
        and b.owed == (a.owed or phaseRestart)
        and b.work == (if (phaseRestart) cap(a.work + 1, MAX_EVENTS) else a.work))},
      {rule: "aFinalStopRefusalIsNotRetried", ok: (e != "final-stop-refused" or b == { ...a, stopPending: false })
        and (e != "final-stop-succeeded" or b == { ...a, stopPending: false, live: Set() })},
      {rule: "deferredEndIsJudgedOnSweep", ok:
        (not((isAgentEnd(e) or e == "pod-replaced") and a.wake and a.live != Set()) or
          b.deferred == { event: e, pod: a.pod, generation: a.generation, at: a.clock })
        and (not(e == "sweep" and not(a.wake)) or (b.deferred == NO_DEFERRED
          and (b.wake or Set("failed", "suspended").contains(b.state) or (not(a.lifecycle) and b.deathCharged))))
        and (not(b.gone and b.live == Set() and not(b.wake or b.deathCharged)
          and Set("launching", "shim_connected", "registered", "ready", "idle", "working").contains(b.state))
          or b.deferred.event != "")},
      {rule: "aHeldRefreshRunsAtTurnEnd", ok: not(e == "end-turn" and a.staleHeld and not(a.suspendHeld or a.wake)
          and a.contract == 1 and a.lifecycle and a.live != Set())
        or (b.state == "idle" and b.wake and b.wakeKind == "refresh" and b.pluginIntent and b.waitFor == 0)},
      {rule: "terminalBudgetFailureStopsAfterRecord", ok: not(lateStop)
        or (b.state == "failed" and b.live == a.live and b.stopPending and not(b.wake))},
      {rule: "deadlineStopRespectsItsWait", ok: not(unready(b) and b.live != Set() and not(b.wake) and b.waited < b.waitFor)
        or (not(canTake(b, "stop-refused")) and not(canTake(b, "permanent-stop")))},
      {rule: "capacityHoldPreservesRunningTurn", ok: not(Set("capacity-on", "capacity-off").contains(e)
          and a.state == "working" and a.live != Set())
        or (b.state == a.state and b.live == a.live and b.generation == a.generation and b.pod == a.pod
          and b.process == a.process and b.predecessor == a.predecessor and b.session == a.session
          and b.pending == a.pending and b.task == a.task and b.confirmed == a.confirmed
          and b.turns == a.turns and b.background == a.background)}
    ).filter(r => not(r.ok)).map(r => r.rule)
  }

  var s: Claim
  var broken: Set[str]
  var last: str
  var scenario: int
  var pc: int
  action reset(which: int): bool = all { s' = initial, broken' = Set(), last' = "init", scenario' = which, pc' = 0 }
  action take(e: str): bool = {
    val after = effect(s, e)
    all {
      canTake(s, e),
      s' = after,
      broken' = broken.union(monitor(s, e, after)),
      last' = e,
      scenario' = scenario,
      pc' = cap(pc + 1, MAX_EVENTS),
    }
  }
}
