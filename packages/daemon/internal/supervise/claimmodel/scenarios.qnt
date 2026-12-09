// Reproducible inputs for the rare cases. Row 0 offers every enabled event at each step; each
// other row is one input sequence that the unrestricted row can also take, after which the
// sample continues with pulses. Each row names the witnesses and planted faults it reaches.
module claim_scenarios {
  pure val BOOT = List("spawn", "hello", "register", "ready")
  pure val TASK = List("owe", "pulse", "pulse")
  pure val AGAIN = List("pulse", "pulse", "hello", "register", "ready")
  pure val REOPENED = BOOT.concat(List("close", "reopen", "pulse", "pulse"))
  pure val SCRIPTS = List(
    List(),
    // 1: transient starts retried at 1, 2 and 4 s, then the registration that ends both runs.
    List("spawn", "infra-launch", "pulse", "pulse", "infra-launch", "pulse", "pulse", "infra-launch", "pulse", "pulse",
      "hello", "register"),
    // 2: a permanent first start.
    List("spawn", "permanent-start"),
    // 3: a run of six told once, ended by a registration, then a new run of seven.
    List("peer-infra", "peer-infra", "peer-infra", "peer-infra", "peer-infra", "spawn", "infra-launch", "pulse", "pulse",
      "hello", "register", "peer-infra", "peer-infra", "peer-infra", "peer-infra", "peer-infra", "peer-infra", "peer-infra"),
    // 4: a death in a task's turn whose relaunch the lifecycle refused, reported again.
    BOOT.concat(TASK).concat(List("turn", "lifecycle-off", "agent-exit", "lifecycle-on", "repeat-death")),
    // 5: a reopened session that exits the same way twice before it registers.
    REOPENED.concat(List("agent-exit", "pulse", "pulse", "agent-exit", "pulse", "pulse")),
    // 6: a memory kill of the reopened session's load.
    REOPENED.concat(List("memory-load", "pulse", "pulse")),
    // 7: two unanswered registration attempts, then the registration.
    List("spawn", "hello", "register-unanswered", "register-unanswered", "register"),
    // 8: an out-of-memory note told in the next process's turn and in no later one.
    BOOT.concat(TASK).concat(List("turn", "memory-load")).concat(AGAIN)
      .concat(List("turn", "agent-exit")).concat(AGAIN).concat(List("turn")),
    // 9: a note of pod 1 held across the replacement of the pod.
    BOOT.concat(TASK).concat(List("turn", "memory-load", "pulse", "pulse", "pod-replaced")).concat(AGAIN).concat(List("turn")),
    // 10: fresh sessions over a failed resume's launch in flight, twice.
    REOPENED.concat(List("agent-exit", "pulse", "pulse", "fresh-session", "pulse", "pulse", "fresh-session")),
    // 11: a fresh session over a dead resume whose relaunch waits.
    REOPENED.concat(List("agent-exit", "pulse", "fresh-session", "pulse")),
    // 12: a connected agent's registration deadline.
    List("spawn", "hello", "deadline", "pulse", "pulse"),
    // 13: a launcher that never connected.
    List("spawn", "deadline"),
    // 14: the deadline's stop refused seven times, then made.
    List("spawn", "stop-refused", "pulse", "stop-refused", "pulse", "stop-refused", "pulse", "stop-refused", "pulse",
      "stop-refused", "pulse", "stop-refused", "pulse", "stop-refused", "pulse", "deadline", "pulse", "pulse"),
    // 15: a refused stop followed by the time its relaunch would take.
    List("spawn", "stop-refused", "pulse", "pulse"),
    // 16: owed work held by the capacity hold.
    List("owe", "capacity-on", "pulse", "pulse", "pulse", "capacity-off", "pulse", "pulse"),
    // 17: a relaunch held by the running-work hold.
    List("spawn", "agent-exit", "running-on", "pulse", "pulse", "running-off", "pulse", "pulse"),
    // 18 and 19: the intake's two classes.
    List("intake-permanent"),
    List("intake-transient", "intake-hour", "intake-transient", "intake-transient", "intake-transient", "intake-transient",
      "intake-transient", "intake-transient", "intake-transient", "intake-transient", "intake-transient", "intake-transient",
      "intake-transient", "intake-transient", "intake-transient", "intake-transient", "intake-transient", "intake-transient",
      "intake-transient", "intake-transient", "intake-transient", "intake-transient"),
    // 20: a 4xx registration.
    List("spawn", "hello", "register-4xx"),
    // 21 and 22: memory kills that are not the load's.
    REOPENED.concat(List("peer-alive", "memory-load")),
    REOPENED.concat(List("unmatched-memory")),
    // 23: a fresh session asked of a turn.
    BOOT.concat(List("turn", "fresh-session")),
    // 24: a load's memory kill over a pending task, with a sibling whose own session changed.
    List("peer-relaunched").concat(BOOT).concat(TASK).concat(List("agent-exit", "pulse", "pulse", "memory-load")),
    // 25 and 26: the relaunch's sentence, after and before the new process's background work.
    BOOT.concat(TASK).concat(List("turn", "agent-exit")).concat(AGAIN).concat(List("background-work", "turn")),
    BOOT.concat(TASK).concat(List("turn", "agent-exit")).concat(AGAIN).concat(List("turn")),
    // 27 and 28: stale registrations after a relaunch onto the current plugin, to the limit.
    BOOT.concat(List("upgrade", "stale-plugin", "pulse", "pulse", "hello", "stale-register")),
    BOOT.concat(List("upgrade", "stale-plugin", "pulse", "pulse", "hello", "stale-register", "pulse", "pulse", "hello",
      "stale-register", "pulse", "pulse", "hello", "stale-register")),
    // 29: a turn begun while the refresh waits.
    BOOT.concat(List("upgrade", "stale-plugin", "turn", "pulse", "pulse")),
    // 30: a refresh held for a turn, run at its end, and a current registration after it.
    BOOT.concat(List("upgrade", "turn", "stale-plugin", "end-turn", "pulse", "pulse", "hello", "register")),
    // 31: a stale re-registration while the refresh waits.
    BOOT.concat(List("upgrade", "stale-plugin", "pulse", "stale-register")),
    // 32 and 33: a missing session file and an unreadable session store at the reopened start.
    BOOT.concat(List("close", "reopen", "session-missing", "pulse", "pulse")),
    BOOT.concat(List("close", "reopen", "store-unreadable", "pulse", "pulse", "store-readable", "pulse", "pulse")),
    // 34: a restart while a transient retry waits.
    List("spawn", "infra-launch", "restart", "pulse", "pulse"),
    // 35: prompt refusals to one retirement, then to the failure.
    BOOT.concat(TASK).concat(List("prompt-refused", "prompt-refused", "prompt-refused")).concat(AGAIN)
      .concat(List("prompt-refused", "prompt-refused", "prompt-refused")),
    // 36: a death under a held suspension.
    List("spawn", "suspend", "agent-exit"),
    // 37: a parked agent's death.
    BOOT.concat(List("agent-exit")),
    // 38 and 39: permanent failures of registration and of the deadline's stop.
    List("spawn", "hello", "permanent-register"),
    List("spawn", "permanent-stop"),
    // 40: automatic load recovery keeps a second phase and its pending task.
    List("spawn", "hello", "stale-register", "phase-move", "pulse", "pulse", "memory-load", "pulse", "pulse"),
    // 41 and 42: the architect has no phase; the worker owing nothing restarts its phase.
    List("architect").concat(BOOT).concat(List("fresh-session")),
    BOOT.concat(List("fresh-session")),
    // 43: the dead recorded process stays shim_connected while the relaunch waits.
    List("spawn", "hello", "stale-register", "pulse", "pulse", "hello", "agent-exit", "fresh-session"),
    // 44 and 45: a newer generation, or a registration, lands between the request's windows.
    BOOT.concat(List("agent-exit", "fresh-read", "pulse", "pulse", "fresh-decide")),
    BOOT.concat(List("agent-exit", "pulse", "pulse", "fresh-read", "hello", "register", "fresh-decide")),
    // 46: twenty-one failures before the hour, then a delivery after it.
    List("intake-transient", "intake-transient", "intake-transient", "intake-transient", "intake-transient",
      "intake-transient", "intake-transient", "intake-transient", "intake-transient", "intake-transient",
      "intake-transient", "intake-transient", "intake-transient", "intake-transient", "intake-transient",
      "intake-transient", "intake-transient", "intake-transient", "intake-transient", "intake-transient",
      "intake-transient", "intake-hour", "intake-transient"),
    // 47: current re-registration cancels the refresh, not just a new working turn.
    BOOT.concat(List("upgrade", "stale-plugin", "register", "pulse", "pulse")),
    // 48: the first resumed exit has a different cause; it must keep the session.
    List("spawn", "hello", "stale-register", "pulse", "pulse", "different-exit"),
    // 49: a memory-recovery start after a prompt retirement keeps non-default budgets.
    BOOT.concat(TASK).concat(List("prompt-refused", "prompt-refused", "prompt-refused",
      "pulse", "pulse", "memory-load", "pulse", "pulse")),
    // 50: the last retirement fails even while the lifecycle refuses launches.
    BOOT.concat(TASK).concat(List("prompt-refused", "prompt-refused", "prompt-refused")).concat(AGAIN)
      .concat(List("prompt-refused", "prompt-refused", "lifecycle-off", "prompt-refused")),
    // 51: judge leaves the refresh's observation to the wake that owns the replacement.
    List("spawn", "hello", "register", "upgrade", "stale-plugin", "agent-exit"),
    // 52 and 53: ready clears a start failure; terminal failure clears a pending cause.
    List("spawn", "infra-launch", "pulse", "pulse", "hello", "register", "ready"),
    List("spawn", "agent-exit", "pulse", "pulse", "agent-exit", "pulse", "pulse", "agent-exit"),
    // 54: the final retirement's refused stop is not retried.
    BOOT.concat(TASK).concat(List("prompt-refused", "prompt-refused", "prompt-refused")).concat(AGAIN)
      .concat(List("prompt-refused", "prompt-refused", "prompt-refused", "final-stop-refused")),
    // 55: six actual launches whose launchers never connect, followed by a registration.
    List("spawn", "deadline", "pulse", "pulse", "deadline", "pulse", "pulse", "deadline", "pulse", "pulse",
      "deadline", "pulse", "pulse", "deadline", "pulse", "pulse", "deadline", "pulse", "pulse", "hello", "register"),
    // 56: a working-turn cancellation leaves an ordinary end for the next sweep to judge.
    BOOT.concat(List("upgrade", "stale-plugin", "turn", "agent-exit", "pulse", "pulse", "sweep")),
    // 57 and 58: a current registration cancels refresh after a 4xx exit or pod displacement.
    List("spawn", "hello", "register", "upgrade", "stale-plugin", "register", "register-4xx", "pulse", "pulse", "sweep"),
    List("spawn", "hello", "register", "upgrade", "stale-plugin", "register", "pod-replaced", "pulse", "pulse", "sweep"),
    // 59: all three deadline/stop inputs leave the queued refresh alone.
    List("spawn", "hello", "register", "upgrade", "stale-plugin", "deadline", "stop-refused", "permanent-stop"),
    // 60: the intake hour starts only after the first failed delivery.
    List("intake-transient", "intake-hour"),
    // 61: restart drops the in-memory retry delay, not the durable project run.
    List("spawn", "infra-launch", "restart"),
    // 62: a failed intermediate launched process does not spend the task's first-note obligation.
    BOOT.concat(TASK).concat(List("turn", "memory-load", "pulse", "pulse", "deadline"))
      .concat(AGAIN).concat(List("turn")),
    // 63: an unstarted try consumes a generation, but is not the sentence's predecessor.
    BOOT.concat(List("agent-exit", "pulse", "pulse", "infra-launch")).concat(AGAIN).concat(List("turn")),
    // 64: failed/retired workers retry through the issue's phase even while owing a task.
    BOOT.concat(TASK).concat(List("prompt-refused", "prompt-refused", "prompt-refused")).concat(AGAIN)
      .concat(List("prompt-refused", "prompt-refused", "prompt-refused", "fresh-session")),
    // 65: an issue working another role does not restart this worker's phase.
    BOOT.concat(List("issue-other-role", "fresh-session")),
    // 66: a terminal registration deadline fails before the stop, whose refusal retries nothing.
    List("spawn", "hello", "deadline", "pulse", "pulse", "hello", "deadline",
      "pulse", "pulse", "hello", "deadline", "final-stop-refused"),
    // 67: the stale-plugin limit also fails over the live process before its stop.
    List("spawn", "hello", "stale-register", "pulse", "pulse", "hello", "stale-register",
      "pulse", "pulse", "hello", "stale-register", "pulse", "pulse", "hello", "stale-register", "final-stop-refused"),
    // 68: ending the working turn raises its held refresh.
    BOOT.concat(List("upgrade", "turn", "stale-plugin", "end-turn")),
    // 69: independent sibling budget/session/process frame at the consuming load-recovery start.
    List("peer-relaunched", "spawn", "hello", "stale-register", "pulse", "pulse", "memory-load", "pulse", "pulse"),
    // 70: recorded infrastructure failure permits fresh despite zero charged launch failures.
    List("spawn", "hello", "stale-register", "pulse", "pulse", "infra-launch", "pulse", "pulse", "fresh-session"),
    // 71: pod identity can change between request windows without changing generation or state.
    List("spawn", "hello", "register", "agent-exit", "fresh-read", "pod-replaced", "fresh-decide"),
    // 72: a retryable stop's wait is not bypassed by another stop answer.
    List("spawn", "stop-refused"),
    // 73: the current-role answer also gates failed-worker retry with a pending task.
    BOOT.concat(TASK).concat(List("prompt-refused", "prompt-refused", "prompt-refused")).concat(AGAIN)
      .concat(List("prompt-refused", "prompt-refused", "prompt-refused", "issue-other-role", "fresh-session")),
    // 74: retrying a retired worker restarts its phase with a new task, not the old OOM note.
    BOOT.concat(TASK).concat(List("turn", "memory-load")).concat(AGAIN)
      .concat(List("close", "fresh-session")).concat(AGAIN).concat(List("turn")),
    // 75 and 76: installing/removing capacity hold preserves a real turn; a separate death does not.
    BOOT.concat(TASK).concat(List("turn", "capacity-on", "capacity-off")),
    BOOT.concat(TASK).concat(List("turn", "capacity-on", "agent-exit")),
    // 77: registrationDeadline completes a held suspension before it reaches probe's wake guard.
    List("spawn", "hello", "register", "upgrade", "stale-plugin", "suspend", "deadline")
  )
}
