// Overlay beside protocol.qnt in the archived checkout; not part of the model PR. Each case is a
// fixed sequence of the protocol's own events, followed by pulses.
module claim_replay_protocol {
  const CASE: int
  import claim_protocol(MAX_GENERATION = 8, MAX_EVENTS = 32).* from "./protocol"
  pure val boot = List("spawn", "hello", "register", "ready")
  pure val afterReopen = boot.concat(List("close", "reopen", "pulse", "pulse"))
  pure val scripts = List(
    afterReopen.concat(List("hello", "register", "ready")),
    List("spawn", "infra-launch"),
    List("spawn", "permanent-start"),
    afterReopen.concat(List("agent-exit", "pulse", "pulse", "agent-exit", "pulse", "pulse")),
    boot.concat(List("agent-exit", "pulse", "pulse")),
    afterReopen.concat(List("memory-load", "pulse", "pulse")),
    boot.concat(List("owe", "pulse", "pulse", "turn", "memory-load", "pulse", "pulse", "hello", "register", "ready", "turn")),
    List("spawn", "hello", "deadline", "pulse", "pulse"),
    List("spawn", "deadline"),
    boot.concat(List("owe", "pulse", "pulse", "turn", "memory-load", "pulse", "pulse",
      "deadline", "pulse", "pulse", "hello", "register", "ready", "turn")),
    boot.concat(List("upgrade", "stale-plugin", "turn", "agent-exit", "pulse", "pulse", "sweep", "pulse", "pulse")),
    List("spawn", "hello", "register", "upgrade", "stale-plugin", "register", "register-4xx",
      "pulse", "pulse", "sweep", "pulse", "pulse"),
    List("spawn", "hello", "register", "upgrade", "stale-plugin", "register", "pod-replaced",
      "pulse", "pulse", "sweep", "pulse", "pulse"),
    List("spawn", "hello", "register", "upgrade", "stale-plugin", "deadline", "stop-refused", "permanent-stop")
  )
  action init = reset(CASE)
  action step = {
    nondet e = Set(if (pc < scripts.nth(CASE).length()) scripts.nth(CASE).nth(pc) else "pulse").oneOf()
    take(e)
  }
}
module claim_replay_reopen { import claim_replay_protocol(CASE = 0).* }
module claim_replay_infra { import claim_replay_protocol(CASE = 1).* }
module claim_replay_permanent { import claim_replay_protocol(CASE = 2).* }
module claim_replay_like_exits { import claim_replay_protocol(CASE = 3).* }
module claim_replay_agent_charge { import claim_replay_protocol(CASE = 4).* }
module claim_replay_memory_load { import claim_replay_protocol(CASE = 5).* }
module claim_replay_oom_note { import claim_replay_protocol(CASE = 6).* }
module claim_replay_connected_deadline { import claim_replay_protocol(CASE = 7).* }
module claim_replay_unconnected_deadline { import claim_replay_protocol(CASE = 8).* }
module claim_replay_oom_intermediate { import claim_replay_protocol(CASE = 9).* }
module claim_replay_refresh_exit { import claim_replay_protocol(CASE = 10).* }
module claim_replay_refresh_4xx { import claim_replay_protocol(CASE = 11).* }
module claim_replay_refresh_displacement { import claim_replay_protocol(CASE = 12).* }
module claim_replay_refresh_deadline { import claim_replay_protocol(CASE = 13).* }
