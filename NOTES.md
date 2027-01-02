# INFRA-10568: working notes of the implementer

- `INFRA-10568/scratch-first`: the first change (the range of scratch-g9 on main, without the 16 files).
- `INFRA-10568/scratch-last`: the last change, on top of the first (the 16 files, the remaining `/api/v1` lines, the address helpers).
- `INFRA-10568/scratch-all-joined`: the whole range joined with main of 2 January, 03:50Z.

Files that had a conflict when the range was joined, in the first change: check_states_live_done_reads_checks, check_states_live_github,
check_states_live, checker_wait (deleted on main), composed_workflows_live, done_by_checks_rig, done_by_checks, handoff_report_live (deleted on main),
issue_stop_live, outbox_scratch_dispatch, owner_steps_rig, person_handover_scratch_dispatch, plan_one_plan, plan_roles, rig_daemon_pane_live,
step_records_rig, task_backlog_reopen, tasks_live, tasks_release_rig. In the last change: composed_workflows_outside_live, dispatch_broker_live,
dispatch_broker_controller_live, step_models_live. Changed by the join without a conflict: late_count_recovery (the issue is read on each step).

Lines that stay on `/api/v1`, with the reason:
- Kubernetes or a Go import: cmd/legion/controller_exec, caller_records_boot, claude_plugin_layout_slots, podupdate_scoped_retention, runtime/sandbox/probe, actors/substrate/grpc.
- composed_workflows_v87_copy_live, composed_workflows_v87_preplan_writer_live: they drive the archived Dispatch of 0031d91331, which serves no `/api/v2`.
- composed_workflows_capture: the file runs in the archive of 4803fa099a; the text names the calls of that build's own helpers.
- scratch_dispatch_lines, role_holders_real_sessions_live: recorded log lines in testdata.
- store/plan_ratings_way_back, store/step_variant_way_back: recorded error texts.
- earlier_release_scratch_dispatch: SQL that puts a key on the route of the earlier release; no call.
- default-repository (architect_world_live, goal_context_recovery_live, project_release_kind_live, provider_capacity_native_slot): INFRA-10470.
- INFRA-10463's pull request 22098: late_count_http_deadline, late_count_recovery, step_model_legacy_delivery, outbox_core_outage, internal/dispatch.

An address helper must not be used in a file that runs in an archive: composed_workflows_capture, composed_workflows_v87_{plan,preplan,seal}_writer_live, composed_workflows_v87_chain_live.

## Runs of 2 January, from 04:20Z (remote Jobs, class build-nosandbox-spot)

- First change 60b834eae6: daemon_test in pod legion-rt-4q2kt-sbv4n; the part targets (bin/labels.sh) in legion-rt-6l28x-xwlbx.
- Last change 453d5c19b6: daemon_test in legion-rt-8h9nc-wpm5l; the part targets in legion-rt-c8pc6-jgkvp; live scripts (live.sh) in legion-rt-zlddr-q84t9;
  broker proofs and //:gazelle_test (labels-broker.txt); the composed tests that no target selects (composed.sh).
- `scripts/proof-selection.tsv` says which live test a Bazel target runs; proofs.py lists them for a diff.
- Gazelle cannot run in this pod (linux-sandbox ioctl); //:gazelle_test on the remote runner checks the same.
- INFRA-10463's #22098 is approved at 3f45a00c77 and merges cleanly with both changes.
- From 04:40Z on 453d5c19b6 (same tree as the last change 38d2c414aa): live.sh and composed.sh run again with `--pr-base main --omp`, in the Job's own TMPDIR (/work is not writable for uid 1000).
- The bodies of the two pull requests are drafts in pr-first.md and pr-last.md; FILL marks what the runs must give.
