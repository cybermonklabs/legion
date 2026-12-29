alter table delivery_pull_requests add column attribution_title_only_keys text[];

create function delivery_forget_title_only_keys() returns trigger language plpgsql as $$
begin
  new.attribution_title_only_keys := null;
  return new;
end $$;

create trigger delivery_forget_title_only_keys
  before update of title, attribution_inputs_stale on delivery_pull_requests
  for each row when (
    new.attribution_title_only_keys is not null and (
      new.attribution_inputs_stale or (
        new.title is distinct from old.title
        and new.attribution_title_only_keys is not distinct from old.attribution_title_only_keys
      )
    )
  ) execute function delivery_forget_title_only_keys();

-- squawk-ignore require-concurrent-index-deletion
drop index delivery_pull_requests_attribution_unread;
-- squawk-ignore require-concurrent-index-creation
create index delivery_pull_requests_attribution_unread on delivery_pull_requests (merged_at desc)
  where (attribution_title_keys is null or attribution_body_trailer_keys is null or attribution_head_repo is null
    or attribution_title_only_keys is null or attribution_inputs_stale)
    and not partial and unfetchable_at is null;
