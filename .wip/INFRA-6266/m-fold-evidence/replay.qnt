// Evidence overlay, beside prfold.qnt in the historical archive. Every input is a model event;
// the archive supplies the production implementation, never a replacement fold.
module fold_replay_case {
  const ROW: int
  import prfold_model(BOUND = 16, EVENT_BOUND = 34) as core from "./prfold"
  action init = core::replayInit(ROW)
  action step = core::replayStep(ROW)
}
module fold_replay_push_last { import fold_replay_case(ROW = 4).* }
module fold_replay_push_first { import fold_replay_case(ROW = 47).* }
module fold_replay_empty_reopen { import fold_replay_case(ROW = 5).* }
module fold_replay_early { import fold_replay_case(ROW = 6).* }
module fold_replay_merge_read { import fold_replay_case(ROW = 8).* }
module fold_replay_run_bound { import fold_replay_case(ROW = 9).* }
module fold_replay_approval { import fold_replay_case(ROW = 24).* }
module fold_replay_follow { import fold_replay_case(ROW = 7).* }
module fold_replay_retire { import fold_replay_case(ROW = 46).* }
module fold_replay_blockers { import fold_replay_case(ROW = 40).* }
module fold_replay_completion { import fold_replay_case(ROW = 10).* }
module fold_replay_gate_off { import fold_replay_case(ROW = 36).* }
module fold_replay_gate_answer { import fold_replay_case(ROW = 37).* }
module fold_replay_retire_order { import fold_replay_case(ROW = 54).* }
module fold_replay_nil_empty { import fold_replay_case(ROW = 55).* }
module fold_replay_mixed { import fold_replay_case(ROW = 56).* }
module fold_replay_cancel { import fold_replay_case(ROW = 57).* }
module fold_replay_status { import fold_replay_case(ROW = 58).* }
module fold_replay_status_equal { import fold_replay_case(ROW = 59).* }
module fold_replay_skipped { import fold_replay_case(ROW = 60).* }
module fold_replay_tied { import fold_replay_case(ROW = 61).* }
module fold_replay_wait_log { import fold_replay_case(ROW = 41).* }
module fold_replay_catch_up { import fold_replay_case(ROW = 42).* }
module fold_replay_no_write { import fold_replay_case(ROW = 45).* }
module fold_replay_waiting_bound { import fold_replay_case(ROW = 48).* }
module fold_replay_copies_bound { import fold_replay_case(ROW = 49).* }
module fold_replay_repeats_bound { import fold_replay_case(ROW = 50).* }
module fold_replay_moves_bound { import fold_replay_case(ROW = 51).* }
module fold_replay_settled_bound { import fold_replay_case(ROW = 52).* }
module fold_replay_names_bound { import fold_replay_case(ROW = 53).* }
