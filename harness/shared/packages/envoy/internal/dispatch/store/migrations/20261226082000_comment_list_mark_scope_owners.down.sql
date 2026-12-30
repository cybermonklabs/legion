create or replace function public.comment_list_mark_scope(seeds uuid[]) returns void
language plpgsql as $$
declare
  reached record;
begin
  for reached in
    with recursive moved (id) as (
      select c.id from public.comments c where c.id = any(seeds)
      union
      select below.id from moved
      cross join lateral (
        select c.id from public.comments c where c.reply_to = moved.id
        union all
        select c.id from public.comments c
        where c.replies_to_block is not null and public.comment_quoted_item(c.replies_to_block) = moved.id
      ) below
    )
    select c.issue_key, c.artifact_id, c.id
    from moved join public.comments c on c.id = moved.id
    order by c.issue_key, c.artifact_id, c.id
  loop
    perform public.comment_list_mark(reached.issue_key, reached.artifact_id, reached.id);
  end loop;
end $$;
