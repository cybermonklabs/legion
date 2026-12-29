-- replaces: 20261101143203_outbox_claim.up.sql sha256:811ce7807b8286f945e6e1defffd8772c8322fa7fbfb5e067dedcbf4b2fbaf99
-- replaces: 20261101143203_outbox_claim.up.sql sha256:b5f56bb4223e4f326c00e9e8979a3183f22aa846ef7394ec2b70f3863cbd9550
-- replaces: 20261101143203_outbox_claim.up.sql sha256:485dca3ce0c7a895ab1d0e324bb7fb6e6498364b1ef93cbcf291c300b0be6bde
-- From the release that shipped `20261101143203_outbox_claim`, an unpublished event holds back its
-- owner's later events from each destination it has not reached. The rows that changed at deploy
-- were the unpublished events that were not pending subscription commands; to count them by attempt
-- before the deploy, run:
--
--     select attempt_count, count(*) from events
--     where published_at is null and (payload ->> 'pending') is distinct from 'true'
--     group by attempt_count order by attempt_count;
--
-- The earlier release took no publisher hold and still claimed and published batches of its own.
-- This release treated those one-minute claims as back-offs, so in a rolling update both could
-- publish an issue's events out of order and both could send the same event. The former was already
-- possible between two earlier processes. JetStream's message ID (`Nats-Msg-Id`) or the receiver's
-- dedupe dropped the second copy where its dedupe still covered it. To avoid both and the older
-- release's whole-table claim scans, deployments replaced the server rather than rolling it for
-- this one release (`strategy: Recreate`).
create index events_outbox_fresh on events (id)
  where published_at is null and next_attempt_at is null and (payload ->> 'pending') is distinct from 'true';

create index events_outbox_retry on events (next_attempt_at, id)
  where published_at is null and next_attempt_at is not null and (payload ->> 'pending') is distinct from 'true';

create index events_outbox_owner on events (coalesce(issue_key, artifact_id::text, project_key), id)
  where published_at is null and (payload ->> 'pending') is distinct from 'true';

alter table events add column publish_error text;

drop index events_unpublished;
drop index events_unpublished_ready;
