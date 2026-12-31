# Sourced by run.sh. Each dmn_* set runs in internal/daemon, each api_* set in internal/api.
dmn_launch=$(names 'daemon/task_launch*_test.go')
dmn_moves=$(names 'daemon/carried_child_*_test.go' daemon/handover_outbox_move_test.go daemon/left_tree_step_stop_test.go \
	daemon/outbox_start_left_test.go daemon/boot_start_left_test.go 'daemon/stop_moved_*_test.go' daemon/native_listing_stop_after_move_test.go \
	'daemon/project_move*_test.go' daemon/every_claim_walk_test.go daemon/outbox_deployment_role_test.go daemon/design_news_carried_test.go \
	daemon/design_news_agents_moves_test.go daemon/sub_architect_catch_up_moved_test.go daemon/task_claim_left_release_test.go)
# The daemon test files part two adds or changes (git diff --name-only of #18515's head and part two's head).
dmn_changed=$(names daemon/burstable_kind_test.go daemon/controller_sweep_test.go daemon/end_senders_scan_test.go daemon/outbox_end_run_test.go daemon/outbox_stale_retree_test.go daemon/outbox_tree_cleanup_test.go daemon/pause_closed_retro_test.go daemon/reopened_root_cleanup_test.go daemon/reopened_root_waits_test.go daemon/task_launch_failed_moved_test.go daemon/task_launch_lingering_root_test.go daemon/task_launch_moved_reuse_test.go daemon/task_launch_stale_retree_test.go daemon/tree_close_late_claim_test.go daemon/tree_close_later_start_test.go)
# The daemon's existing tests that send or meet ends, closes and releases (rule A's set), read from their files.
dmn_ends=$(cd packages/daemon/internal/daemon && { git grep -l -e 'releaseOutsideForTeam' -e '"tree_close"' -e '"end_session"' -e '"step_stop"' -e 'stopInLeftTree' -e 'stopElsewhere' -e '"pause_stop"' -e 'prepareClaimForStep' -- '*_test.go'; ls pause_*_test.go project_release*_test.go task_retry_launch_test.go task_outside*_test.go outbox_tree_cleanup_test.go 2>/dev/null; } | grep -v -e '_live_test.go$' | sort -u | xargs grep -hoE '^func (Test[A-Za-z0-9_]+)\(t \*testing\.T\)' | sed -E 's/^func (Test[A-Za-z0-9_]+).*/\1/' | sort -u | paste -sd'|' -)
api_retry=$(names api/claim_start_answers_test.go 'api/claim_retry*_test.go' 'api/task_retry*_test.go' api/launch_failure_retry_test.go)
SETS="dmn_launch dmn_moves dmn_ends dmn_changed api_retry"
