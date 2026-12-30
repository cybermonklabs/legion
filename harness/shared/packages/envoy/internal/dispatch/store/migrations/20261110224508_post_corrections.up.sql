-- replaces: 20261110224508_post_corrections.up.sql sha256:3bc7a28509f9403ecebd62ebe66fbe40fa74165fa1c607b3041a584be99c6fa1
-- replaces: 20261110224508_post_corrections.up.sql sha256:a0f71501f8495c035d5d06d153d962afe066c92cf93454c0bba165cc47b59b99
alter table comments add column deleted_at timestamptz, add column deleted_by jsonb;

alter table messages add column edited_at timestamptz, add column deleted_at timestamptz, add column deleted_by jsonb;

alter table artifact_versions add column renamed_by_delete uuid, add column accepted_from uuid;

create table post_body_history (
    id bigint generated always as identity primary key,
    comment_id uuid references comments(id) on delete cascade,
    message_id uuid references messages(id) on delete cascade,
    body text not null,
    edited_by jsonb not null,
    edited_at timestamptz not null default clock_timestamp(),
    constraint post_body_history_one_owner check ((comment_id is null) <> (message_id is null))
);

create index post_body_history_comment on post_body_history (comment_id, edited_at desc, id desc)
  where comment_id is not null;
create index post_body_history_message on post_body_history (message_id, edited_at desc, id desc)
  where message_id is not null;

create table going_request_posts (
    request_id uuid not null references going_requests(id) on delete cascade,
    comment_id uuid,
    message_id uuid,
    constraint going_request_posts_one_post check ((comment_id is null) <> (message_id is null))
);

create index going_request_posts_request on going_request_posts (request_id);

create or replace trigger messages_item_blocks_owed after insert or update of body on messages
  for each row execute function item_blocks_owe('message');
