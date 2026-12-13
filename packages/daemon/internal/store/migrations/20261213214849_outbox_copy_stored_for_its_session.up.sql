-- A listener receipt timeout can still mean the stream stored the copy. Keeping the publishing
-- session and generation lets a resumed process finish that row without another publish.
--
-- This migration carries no way back: the previous release ignores both additive columns
-- and retries the row as before.
alter table outbox add column stored_for text not null default '';
alter table outbox add column stored_generation bigint not null default 0;
