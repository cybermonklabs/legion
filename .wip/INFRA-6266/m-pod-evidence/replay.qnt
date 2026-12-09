// Evidence overlay only. Every step invokes the delivered pod protocol, not a replay model.
module pod_replay_case {
  const CASE: int
  import pod_protocol(MAX_PODS = 3, MAX_ROUNDS = 2, HORIZON = 20).* from "./protocol"
  import pod_scenarios.* from "./scenarios"
  pure val cases = List(
    SCRIPTS.nth(28), SCRIPTS.nth(25), SCRIPTS.nth(26), SCRIPTS.nth(29), SCRIPTS.nth(30),
    List("breaking-drift", "sweep", "answer", "held-task", "pod-gone", "sweep"),
    List("breaking-drift", "sweep", "answer", "peer-answer", "tick", "turn", "end-turn", "sweep"),
    SCRIPTS.nth(4), SCRIPTS.nth(5), SCRIPTS.nth(8), SCRIPTS.nth(9), SCRIPTS.nth(62),
    List("dirty-disk", "idle"), List("unread-disk", "idle"), List("idle"),
    SCRIPTS.nth(34), SCRIPTS.nth(35), SCRIPTS.nth(36), SCRIPTS.nth(39), SCRIPTS.nth(40),
    List("running", "idle", "settled", "idle"), SCRIPTS.nth(48), SCRIPTS.nth(51),
    SCRIPTS.nth(52), SCRIPTS.nth(54), SCRIPTS.nth(46), SCRIPTS.nth(47),
    SCRIPTS.nth(12), SCRIPTS.nth(13), SCRIPTS.nth(14), List("direct"), SCRIPTS.nth(17), SCRIPTS.nth(18),
    SCRIPTS.nth(56), SCRIPTS.nth(57), SCRIPTS.nth(58))
  action init = reset(CASE)
  action step = {
    nondet e = Set(if (pc < cases.nth(CASE).length()) cases.nth(CASE).nth(pc) else "stutter").oneOf()
    take(e)
  }
}
module pod_replay_round_background { import pod_replay_case(CASE = 0).* }
module pod_replay_named_end { import pod_replay_case(CASE = 1).* }
module pod_replay_legacy_end { import pod_replay_case(CASE = 2).* }
module pod_replay_dirty_round { import pod_replay_case(CASE = 3).* }
module pod_replay_breaking_dirty { import pod_replay_case(CASE = 4).* }
module pod_replay_held_task { import pod_replay_case(CASE = 5).* }
module pod_replay_old_report { import pod_replay_case(CASE = 6).* }
module pod_replay_pause_subagent { import pod_replay_case(CASE = 7).* }
module pod_replay_pause_job { import pod_replay_case(CASE = 8).* }
module pod_replay_pause_no_report { import pod_replay_case(CASE = 9).* }
module pod_replay_pause_late_report { import pod_replay_case(CASE = 10).* }
module pod_replay_pause_turn_bound { import pod_replay_case(CASE = 11).* }
module pod_replay_idle_dirty { import pod_replay_case(CASE = 12).* }
module pod_replay_idle_unread { import pod_replay_case(CASE = 13).* }
module pod_replay_idle_clean { import pod_replay_case(CASE = 14).* }
module pod_replay_before_hello { import pod_replay_case(CASE = 15).* }
module pod_replay_after_hello { import pod_replay_case(CASE = 16).* }
module pod_replay_binding_error { import pod_replay_case(CASE = 17).* }
module pod_replay_silent_launcher { import pod_replay_case(CASE = 18).* }
module pod_replay_disconnected_launcher { import pod_replay_case(CASE = 19).* }
module pod_replay_full_daemon_idle { import pod_replay_case(CASE = 20).* }
module pod_replay_service_environment { import pod_replay_case(CASE = 21).* }
module pod_replay_disabled_environment { import pod_replay_case(CASE = 22).* }
module pod_replay_content_drift { import pod_replay_case(CASE = 23).* }
module pod_replay_no_digest { import pod_replay_case(CASE = 24).* }
module pod_replay_new_hello { import pod_replay_case(CASE = 25).* }
module pod_replay_same_hello { import pod_replay_case(CASE = 26).* }
module pod_replay_leave_work { import pod_replay_case(CASE = 27).* }
module pod_replay_look_bound { import pod_replay_case(CASE = 28).* }
module pod_replay_refresh_work { import pod_replay_case(CASE = 29).* }
module pod_replay_direct_stop { import pod_replay_case(CASE = 30).* }
module pod_replay_orphan_dirty { import pod_replay_case(CASE = 31).* }
module pod_replay_orphan_clean { import pod_replay_case(CASE = 32).* }
module pod_replay_old_completion { import pod_replay_case(CASE = 33).* }
module pod_replay_current_completion { import pod_replay_case(CASE = 34).* }
module pod_replay_round_completion { import pod_replay_case(CASE = 35).* }
