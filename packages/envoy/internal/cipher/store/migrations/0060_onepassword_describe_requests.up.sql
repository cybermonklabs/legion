-- Describe requests are a subset of requests, counted under the same advisory lock.
-- Their own cap prevents rereads from spending the headroom reloads need.
alter table onepassword_requests
  add column describe_requests bigint not null default 0 check (describe_requests >= 0);
