alter table events drop constraint events_kind_check;
alter table events add constraint events_kind_check check (kind in (
    'input', 'turn_started', 'model_reply', 'tool_planned', 'tool_started', 'tool_result', 'hook_ran',
    'cancel_requested', 'compact_requested', 'close_requested', 'workspace_set', 'cancel_applied',
    'compaction_failed', 'turn_ended', 'checkpoint', 'doc_revision', 'session_ended', 'child_end_published',
    'rewind_requested'
));
