-- 20270102030745_actor_owner_create_request.up.sql gives each actor owner record the request ID of the
-- create of its actor, and what the owner last took from a lifecycle response of the actor: its
-- activation and the names of its volumes. Before CreateActor the owner writes the request ID with
-- the actor's atespace and name, sends it as CreateOptions.request_id, and sends the same create again
-- until a response carries the actor's UID. It never reads an actor's state from Agent Substrate, so
-- the record holds what a rescue needs of the actor's volume and the activation that an actor's
-- launchers must say hello from.
--
-- The store writes the request ID with each new record, and refuses a new record without one
-- (ReserveActorOwner). The table has no constraint for it: the release before inserts its records
-- without the column, and a daemon rolled back to that release must still write them (the daemon
-- rollback check, .github/scripts/release-check-daemon-rollback.sh). No daemon before this migration
-- writes an actor owner record. For an open record with no UID and no request ID the owner sends no
-- create, since the actor client refuses a create without a request ID: the owner closes the record
-- with no actor, and the next spawn records a new name.
--
-- Run the transaction below with every daemon of the database stopped. It drops the request IDs,
-- the activations and the volume names. A daemon of the earlier build then sends no request ID, and
-- a record whose create got no response cannot be sent again with its own request ID. Deleting the
-- version lets the next upgrade add the columns again.
--
-- begin;
-- alter table actor_owners drop column if exists create_request_id, drop column if exists activation_uid, drop column if exists volumes;
-- delete from schema_version where version = 20270102030745;
-- commit;
alter table actor_owners
    add column create_request_id uuid,
    add column activation_uid text not null default '',
    add column volumes text[] not null default '{}';
