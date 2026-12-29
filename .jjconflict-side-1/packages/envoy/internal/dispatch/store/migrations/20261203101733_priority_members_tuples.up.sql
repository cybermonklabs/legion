-- replaces: 20261203101733_priority_members_tuples.up.sql sha256:008760f3210a3d83ede58b81ad9a017d3b611aec7bca45d179ffec3a849d3542
-- replaces: 20261203101733_priority_members_tuples.up.sql sha256:96bd7950a614170d402333e4675bda8c935ad75379b5ebf56178d227bca552c2
-- replaces: 20261203101733_priority_members_tuples.up.sql sha256:d9f2667056d1197db578dfdaa8537e01f30203dae89f3cd4b8acc7533a7bb3cd
-- replaces: 20261203101733_priority_members_tuples.up.sql sha256:bbafa1aac77bb32d1300c1b24f7d20fa25292c28a1e46bc935e24839f51ce9cf
-- replaces: 20261203101733_priority_members_tuples.up.sql sha256:b27774f02b5d66911c3355387726e2e80eef5b0eb67e9fb73860e76d8d8d25a8
set local lock_timeout = '500ms';

create or replace function priority_tuples_priority_members_recompute() returns trigger language plpgsql as $$
begin
  perform public.priority_members_recompute(array[new.from_id], new.to_id, true);
  return null;
end $$;

create constraint trigger priority_tuples_priority_members
  after insert on priority_tuples
  deferrable initially deferred
  for each row
  when (new.from_kind = 'issue' and new.kind = 'advances' and new.to_kind = 'priority')
  execute function priority_tuples_priority_members_recompute();
