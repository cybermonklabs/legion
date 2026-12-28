-- Take privacy from the mount, not from the immutable wake boundary.
-- A filtered consumer can acknowledge past a message on the other subject.
-- A floor without a known filter cannot authorize skipping that message.
--
-- The way back below lets the release before this one read and insert the column again. It gives
-- every row false, so it serves a rollback while no project is private: that release reads a
-- private project's committed row as public, and refuses the mount that says otherwise. Run it
-- with the daemon stopped.
--
-- begin;
-- alter table wake_trust add column private boolean not null default false;
-- alter table wake_trust alter column private drop default;
-- alter table wake_ack_floors drop column filter_subject;
-- delete from schema_version where version = 20261228070143;
-- commit;
alter table wake_trust drop column private;
alter table wake_ack_floors add column filter_subject text not null default '';
