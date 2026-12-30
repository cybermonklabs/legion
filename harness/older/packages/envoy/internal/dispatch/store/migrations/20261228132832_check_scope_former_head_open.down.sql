drop trigger check_scope_owe_former_head_update on pull_request_former_heads;
create or replace trigger check_scope_owe_former_head after insert or delete or update of repo, number, head_sha, event_at
  on pull_request_former_heads for each row execute function check_scope_owe_applicability();
drop function check_scope_owe_former_head();
