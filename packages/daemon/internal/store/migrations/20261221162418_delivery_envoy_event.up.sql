-- 20261221162418_delivery_envoy_event.up.sql — the Envoy message a pending task's publication
-- stored.
--
-- The daemon sends each task to the role its claim holds as an Envoy message, under the delivery
-- id as its dedupe key, and reads the agent's take of it from the card the session writes, which
-- names the stored message's event id. event_id is that id (supervise's Delivery.EventID), kept
-- with the task so a daemon started again matches the card the shim's backlog replays and does not
-- publish again a task whose message still waits on its holder's subject; '' is a task never
-- published. replaces is the delivery a task takes the place of where a turn had taken that task
-- (supervise's Delivery.Replaces), which the task's text names; '' for every other task.
-- publish_key is the dedupe key a task whose take was undone is published under (supervise's
-- Delivery.PublishKey), so it reaches the session that took its earlier message as a message of
-- its own; '' is the delivery id. sent_again is whether the task goes under such a key because
-- the bound for its take ran out on a publish the listener answered as a repeat (supervise's
-- Delivery.Again), whose card says it is the same task again. published_generation is the claim's
-- launch the stored publication was sent to (supervise's Delivery.PublishedGeneration): it stands
-- only for that launch; 0 for a task never published. published_hash is the hash of the text that
-- publication carried (supervise's Delivery.PublishedHash): a send of other text goes under a key
-- of its own. earlier_event_id is the event id of the copy such a send took the place of
-- (supervise's Delivery.EarlierEventID), whose card is a take of the task too.
-- earlier_carried_news is the news that earlier card showed, which may differ from what the
-- replacement shows.
--
-- marked_by and shim_record go: they recorded the prompt frame of a task on the worker stream (the
-- request whose acknowledgement set the read mark, and what the shim's record of the id carried),
-- and no task is sent as a prompt any more. Adding a column with a constant default and dropping
-- one write the catalog alone, so ACCESS EXCLUSIVE on pending_task_deliveries lasts for that write.
--
-- The way back is the one transaction that closes this header, its last paragraph
-- (migrations.WayBack). It restores the columns the release before this one reads and writes, as
-- 0018 and 20261215202014 made them, with no value kept: a row of that release reads an empty mark
-- request and no shim record, which it reads as a mark no acknowledgement of its own set, and
-- builds a send of the task again. It deletes the row schema_version records for this migration,
-- so the roll forward applies it again, and it runs twice with no error.
--
-- begin;
-- alter table pending_task_deliveries
--   drop column if exists event_id,
--   drop column if exists replaces,
--   drop column if exists publish_key,
--   drop column if exists sent_again,
--   drop column if exists published_generation,
--   drop column if exists published_hash,
--   drop column if exists earlier_event_id,
--   drop column if exists earlier_carried_news,
--   add column if not exists marked_by text not null default '',
--   add column if not exists shim_record jsonb;
-- delete from schema_version where version = 20261221162418;
-- commit;
alter table pending_task_deliveries
	add column event_id text not null default '',
	add column replaces text not null default '',
	add column publish_key text not null default '',
	add column sent_again boolean not null default false,
	add column published_generation bigint not null default 0,
	add column published_hash text not null default '',
	add column earlier_event_id text not null default '',
	add column earlier_carried_news jsonb,
	drop column marked_by,
	drop column shim_record;
