// Evidence overlay, never part of the model change. The events and decisions are the
// published protocol's, not an adapter's approximation of Limiter or Pacer.
module hold_replay_case {
  const ROW: int
  import hold_protocol.* from "./protocol"
  import hold_scenarios.* from "./scenarios"
  type Queries = { at: List[int], before: List[List[bool]] }
  pure def observe(a: State): Queries = {
    at: List(estimate(a, 0), estimate(a, 1)),
    before: List(List(before(a, 0, 0, true), before(a, 0, 1, true)),
      List(before(a, 1, 0, true), before(a, 1, 1, true)))
  }
  var queries: Queries
  action init = all {
    reset(ROW, rateAt(ROW), burstAt(ROW)),
    queries' = observe(fresh(rateAt(ROW), burstAt(ROW)))
  }
  action step = {
    nondet e = Set(if (pc < SCRIPTS.nth(ROW).length()) SCRIPTS.nth(ROW).nth(pc) else "tick").oneOf()
    nondet jitter = Set(jitterAt(ROW, pc)).oneOf()
    all { take(e, jitter), queries' = observe(effect(s, e, jitter)) }
  }
}
module hold_replay_share { import hold_replay_case(ROW = 11).* }
module hold_replay_leave { import hold_replay_case(ROW = 12).* }
module hold_replay_bind { import hold_replay_case(ROW = 13).* }
module hold_replay_mark { import hold_replay_case(ROW = 14).* }
module hold_replay_jitter { import hold_replay_case(ROW = 15).* }
module hold_replay_empty { import hold_replay_case(ROW = 22).* }
module hold_replay_detach { import hold_replay_case(ROW = 23).* }
module hold_replay_reenter { import hold_replay_case(ROW = 24).* }
module hold_replay_late { import hold_replay_case(ROW = 25).* }
module hold_replay_gone { import hold_replay_case(ROW = 27).* }
module hold_replay_out { import hold_replay_case(ROW = 28).* }
module hold_replay_limiter {
  const RATE: int
  const BURST: int
  import hold_protocol.* from "./protocol"
  pure val TIMES = List(1, 1, 1, 0, 8, 8, 8, 8)
  pure val JITTERS = List(0, 0, 1, -10, 0, 1, 0, 1)
  action init = reset(0, RATE, BURST)
  action step = {
    nondet at = Set(TIMES.nth(pc % TIMES.length())).oneOf()
    nondet spread = Set(JITTERS.nth(pc % JITTERS.length())).oneOf()
    all {
      s' = reserve({ ...clear(s), now: at }, spread)._1,
      ghost' = ghost, broken' = broken, scenario' = scenario, pc' = pc + 1, last' = "reserve"
    }
  }
}
module hold_replay_limiter_one { import hold_replay_limiter(RATE = 1, BURST = 1).* }
module hold_replay_limiter_two { import hold_replay_limiter(RATE = 1, BURST = 2).* }
module hold_replay_limiter_zero_burst { import hold_replay_limiter(RATE = 1, BURST = 0).* }
module hold_replay_limiter_negative_burst { import hold_replay_limiter(RATE = 1, BURST = -1).* }
module hold_replay_limiter_off { import hold_replay_limiter(RATE = 0, BURST = 1).* }
module hold_replay_limiter_negative_rate { import hold_replay_limiter(RATE = -1, BURST = 1).* }
