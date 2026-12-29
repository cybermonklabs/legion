-- replaces: 20261201082432_search_items_queue.up.sql sha256:2363c25ac430b559eb2e6a200062f7d980b04167de1e35222038bdfef654ece1
-- replaces: 20261201082432_search_items_queue.up.sql sha256:372c7f31fc5992bf6b0755d17af4a060898f8d249814156a3bcfd12c0d3fab90
-- replaces: 20261201082432_search_items_queue.up.sql sha256:03464928f3e9766676ab53dce092cd5b2a29a2099ef474af697360abdfddfdd9
-- replaces: 20261201082432_search_items_queue.up.sql sha256:61297d7d67e0fa61d8db546ba8c523cb812115af771eb14184ae908c4c3a1c8b
set local lock_timeout = '500ms';

create table search_items_queue (
  -- The order the writes were queued in, which is the order the worker takes them in.
  id bigserial primary key,
  kind text not null check (kind in ('issue', 'document', 'comment', 'ask', 'message')),
  -- The id search_items keys the item by: an issue's key, and the uuid of a document's
  -- artifact, a comment, an ask or a message, as text.
  item_id text not null
);

-- The trigger function of the artifacts, asks and comments triggers, whose item is keyed by the
-- row's own id: the item's kind is the trigger's argument.
create or replace function search_items_queue_by_id() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    insert into search_items_queue (kind, item_id) values (tg_argv[0], old.id::text);
  else
    insert into search_items_queue (kind, item_id) values (tg_argv[0], new.id::text);
  end if;
  return null;
end $$;

create or replace function issues_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    insert into search_items_queue (kind, item_id) values ('issue', old.key);
  else
    insert into search_items_queue (kind, item_id) values ('issue', new.key);
  end if;
  return null;
end $$;

create or replace function messages_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    if old.issue_key is not null then
      insert into search_items_queue (kind, item_id) values ('message', old.id::text);
    end if;
  elsif tg_op = 'INSERT' then
    if new.issue_key is not null then
      insert into search_items_queue (kind, item_id) values ('message', new.id::text);
    end if;
  elsif old.issue_key is not null or new.issue_key is not null then
    insert into search_items_queue (kind, item_id) values ('message', new.id::text);
  end if;
  return null;
end $$;

create or replace function document_search_items_queue() returns trigger language plpgsql as $$
begin
  if tg_op = 'DELETE' then
    insert into search_items_queue (kind, item_id) values ('document', old.artifact_id::text);
  else
    insert into search_items_queue (kind, item_id) values ('document', new.artifact_id::text);
  end if;
  return null;
end $$;

create trigger artifacts_search_items_queue
  after insert or delete or update of name, slug, kind, project_key, issue_key, ref_key, created_by on artifacts
  for each row execute function search_items_queue_by_id('document');
create trigger asks_search_items_queue
  after insert or delete or update of question, options, answer, search, edited_at, issue_key, artifact_id, block_artifact_id, author on asks
  for each row execute function search_items_queue_by_id('ask');
create trigger comments_search_items_queue
  after insert or delete or update of body, search, edited_at, issue_key, artifact_id, author on comments
  for each row execute function search_items_queue_by_id('comment');
create trigger issues_search_items_queue
  after insert or delete or update of title, search, project_key on issues
  for each row execute function issues_search_items_queue();
create trigger messages_search_items_queue
  after insert or delete or update of body, search, edited_at, issue_key, author on messages
  for each row execute function messages_search_items_queue();
create trigger document_search_items_queue
  after insert or delete or update on document_search
  for each row execute function document_search_items_queue();
