drop trigger pull_request_heads_ci_version on pull_request_heads;
drop function pull_request_heads_ci_version();
alter table pull_request_heads
  drop column ci_read_version,
  drop column ci_head_version;
