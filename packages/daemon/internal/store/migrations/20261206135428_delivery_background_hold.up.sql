-- 20261206135428_delivery_background_hold.up.sql — the background hold of a claim's pending task:
-- the reported running background work that holds it, and its holder.
--
-- Seven columns of pending_task_deliveries hold supervise.Delivery.BackgroundHold, one episode of
-- a hold: background_holder is the token of the claim whose reported running work holds the task,
-- another role of the issue or the held claim itself; background_holder_generation is the launch
-- generation of that holder's report; background_kinds is the sorted set of the known kinds the
-- report named, comma-joined as claims.activity_kinds is, '' for none; background_since is the
-- time of the report that opened the episode, which a refresh does not move; background_episode
-- is the id the daemon minted when the episode opened, the once-only key of the holder's notice;
-- background_notice_queued says that notice is in the outbox; and background_delivery_id is the
-- delivery id the hold was written for. The store reads a hold only where background_delivery_id
-- is the row's delivery_id (store's claimSelect), and writes all seven on every write of a
-- delivery: the hold with the delivery's own id, or each column's default where the delivery holds
-- none. Each delivery the upgrade finds takes the defaults, '' for background_delivery_id, and so
-- holds no hold. It changes no outbox kind and no outbox row.
--
-- The release before names none of the seven columns, in its read of a claim (claimSelect) or in
-- its write of a delivery (putDelivery). A delivery it inserts takes their defaults. A delivery it
-- writes over a row this release wrote, its upsert on claim_token, leaves the seven as this release
-- last wrote them: over another task, the hold stays under the delivery id of the task it
-- replaced, which this release reads as no hold once it is rolled forward; over the same task,
-- under the same delivery id, the hold stays as it stood.
--
-- There is no down file. This directory keeps none — migrations here are forward-only — so the way
-- back is the one transaction that closes this header, its last paragraph (migrations.WayBack), run
-- with every daemon of the database stopped and before the earlier image is pinned. It drops the
-- seven columns and deletes this migration's row, so the roll forward runs this file again and adds
-- them again, with no hold on any task. The release before names none of them, so it boots after
-- the transaction. Each statement runs again with no error.
--
-- begin;
-- alter table pending_task_deliveries drop column if exists background_holder,
--   drop column if exists background_holder_generation, drop column if exists background_kinds,
--   drop column if exists background_since, drop column if exists background_episode,
--   drop column if exists background_notice_queued, drop column if exists background_delivery_id;
-- delete from schema_version where version = 20261206135428;
-- commit;
alter table pending_task_deliveries
  add column background_holder text not null default '',
  add column background_holder_generation bigint not null default 0,
  add column background_kinds text not null default '',
  add column background_since timestamptz default null,
  add column background_episode text not null default '',
  add column background_notice_queued boolean not null default false,
  add column background_delivery_id text not null default '';
