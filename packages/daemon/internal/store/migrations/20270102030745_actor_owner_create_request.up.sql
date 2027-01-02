-- 20270102030745_actor_owner_create_request.up.sql gives each actor owner record the request ID of the
-- create of its actor, and what the owner last took from a lifecycle response of the actor: its
-- activation and the names of its volumes. Before CreateActor the owner writes the request ID with
-- the actor's atespace and name, sends it as CreateOptions.request_id, and sends the same create again
-- until a response carries the actor's UID. It never reads an actor's state from Agent Substrate, so
-- the record holds what a rescue needs of the actor's volume and the activation that an actor's
-- launchers must say hello from.
--
-- An open record that holds no UID holds its request ID (actor_owners_create_request), so the owner
-- can send its create again. No daemon before this migration writes an actor owner record, so no
-- open record without a UID lacks one; the constraint refuses the migration if one does.
--
-- Run the transaction below with every daemon of the database stopped. It drops the request IDs,
-- the activations and the volume names. A daemon of the earlier build then sends no request ID, and
-- a record whose create got no response cannot be sent again with its own request ID. Deleting the
-- version lets the next upgrade add the columns again.
--
-- begin;
-- alter table actor_owners drop constraint if exists actor_owners_create_request;
-- alter table actor_owners drop column if exists create_request_id, drop column if exists activation_uid, drop column if exists volumes;
-- delete from schema_version where version = 20270102030745;
-- commit;
alter table actor_owners
    add column create_request_id uuid,
    add column activation_uid text not null default '',
    add column volumes text[] not null default '{}',
    add constraint actor_owners_create_request check (actor_uid is not null or deleted_at is not null or create_request_id is not null);
