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
-- its own; '' is the delivery id.
-- published_generation is the claim's
-- launch the stored publication was sent to (supervise's Delivery.PublishedGeneration): it stands
-- only for that launch; 0 for a task never published. published_hash is the hash of the text that
-- publication carried (supervise's Delivery.PublishedHash): a send of other text goes under a key
-- of its own. earlier_event_id is the event id of the copy such a send took the place of
-- (supervise's Delivery.EarlierEventID), whose card is a take of the task too.
-- earlier_carried_news is the news that earlier card showed, which may differ from what the
-- replacement shows.
--
-- marked_by and shim_record stay. The release before set marked_by when the worker acknowledged a
-- task's prompt on the worker stream, and shim_record names the launch whose shim took that prompt.
-- An unconfirmed row with both is a prompt that launch's agent holds and has not begun a turn of
-- (supervise's Delivery.AckedPromptGeneration): no Envoy message goes for it, the next turn of
-- that launch takes the task, a turn whose start this daemon never saw included, and the plugin's
-- ask for its task is answered it. This release writes neither but to clear both once the task is
-- confirmed. Adding a column with a constant default writes the catalog alone, so ACCESS
-- EXCLUSIVE on pending_task_deliveries lasts for that write.
--
-- The way back is the one transaction that closes this header, its last paragraph
-- (migrations.WayBack). It drops the columns this migration added, which no release before this
-- one reads or writes. marked_by and shim_record stand as this release left them: a prompt the
-- release before acknowledged and no turn of this release took is still that release's
-- acknowledged prompt, and a task this release published or confirmed reads with no mark, which
-- that release reads as a mark no acknowledgement of its own set, and builds a send of the task
-- again. It deletes the row schema_version records for this migration, so the roll forward applies
-- it again, and it runs twice with no error.
--
-- begin;
-- alter table pending_task_deliveries
--   drop column if exists event_id,
--   drop column if exists replaces,
--   drop column if exists publish_key,
--   drop column if exists published_generation,
--   drop column if exists published_hash,
--   drop column if exists earlier_carried_news,
--   drop column if exists earlier_event_id;
-- delete from schema_version where version = 20261221162418;
-- commit;
alter table pending_task_deliveries
	add column event_id text not null default '',
	add column replaces text not null default '',
	add column publish_key text not null default '',
	add column published_generation bigint not null default 0,
	add column published_hash text not null default '',
	add column earlier_event_id text not null default '',
	add column earlier_carried_news jsonb;
