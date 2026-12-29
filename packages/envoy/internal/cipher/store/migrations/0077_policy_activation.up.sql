-- packages/envoy/internal/cipher/store/migrations/0077_policy_activation.up.sql
-- A profile generation above the head's now activates in one explicit authorized transaction
-- (store ActivatePolicy), never as a side effect of a process starting, refreshing or rereading.
-- Two things that transaction needs are new here.
--
-- First, a process can hold two policies at once: the one it serves, and a candidate it has
-- loaded completely and published nowhere. policy_replicas keeps the serving identity in the
-- columns 0069 created (profile_generation, profile_file_digest, configuration_digest,
-- snapshot_digest) and the candidate in the prepared_ columns beside them, with prepared_at, the
-- moment that candidate's listing began, for an operator to read. A row whose
-- prepared_snapshot_digest is empty offers no candidate: that is every row an older image writes. An
-- activation counts such a row only where the policy it serves is the candidate's own, and refuses
-- while any other can still answer.
-- draining marks a process that has begun its drain: it still answers, so it still counts, and it
-- leaves the inventory only when its own row goes at its clean stop.
-- exit_lock identifies the file whose lock the process holds until it exits (cmd/cipherd
-- processLock), and is empty for a process that holds none, every one of an older image among them.
-- access_digest identifies the settings that say who may do what and that neither the profiles file's
-- digest nor the configuration's covers. The processes at one address must agree on it.
--
-- registered_at is when the process registered, and each end is recorded (policy_replica_ends, below).
--
-- Second, an activation leaves a receipt. policy_activations holds one row per committed
-- activation, named by the request the apply rendered, with the identity it committed, the
-- revision it left, the addresses it required and the processes it bound. An identical request
-- after it finds this row and commits nothing more, so an activation whose answer was lost
-- resumes as the success it already was; a request of a generation an activation has passed is
-- refused against it. The row is written in the activation's own transaction, so there is no
-- committed revision of a raised generation without the receipt that says who asked for it.
--
-- From here on no age takes a silent row off (keep_silent_replica, below), and a process of an older
-- image leaves nothing that proves its exit. So a row that is silent now could never leave, and this
-- refuses to run over one: the process that runs it fails its start, the older processes go on
-- serving, and the database stays as it is. The lock comes first, so no process falls silent
-- unseen between the check and the change.
do $$
declare
  silent text;
begin
  lock table policy_replicas in access exclusive mode;
  select string_agg(process || ' at ' || serves, ', ' order by process) into silent
    from policy_replicas where seen_at + live_for < clock_timestamp();
  if silent is not null then
    raise exception 'policy_replicas records processes that have stopped beating, and nothing proves that they have exited: %', silent
      using errcode = 'object_not_in_prerequisite_state';
  end if;
end
$$;

-- An address no longer takes the rows registered at it along when it goes. An older image's
-- policy-addresses --retire deletes an address whose processes are all silent, and any address with
-- --force: on an operator's word, and not on proof that a process has exited.
-- The new foreign key is checked at once: the table holds one row for each running process, and the
-- lock above is held until the broker's one transaction of migrations commits, so NOT VALID and a
-- later validation would shorten nothing.
alter table policy_replicas
  -- squawk-ignore ban-drop-constraint
  drop constraint policy_replicas_serves_fkey,
  -- squawk-ignore adding-foreign-key-constraint, constraint-missing-not-valid
  add constraint policy_replicas_serves_fkey foreign key (serves) references policy_addresses (serves),
  add column prepared_generation bigint not null default 0 check (prepared_generation >= 0),
  add column prepared_profile_file_digest text not null default '',
  add column prepared_configuration_digest text not null default '',
  add column prepared_snapshot_digest text not null default '',
  add column prepared_at timestamptz,
  add column draining boolean not null default false,
  add column pod text not null default '',
  add column exit_lock text not null default '',
  add column access_digest text not null default '',
  add column registered_at timestamptz;
-- A row from before this migration was registered at a time nobody recorded, so it holds none. From
-- here on each insert takes the time, an older image's too, and no statement changes it.
alter table policy_replicas alter column registered_at set default clock_timestamp();

create table policy_activations (
  request_id text primary key check (request_id <> ''),
  request_version bigint not null check (request_version >= 1),
  profile_generation bigint not null check (profile_generation > 0),
  profile_file_digest text not null,
  configuration_digest text not null,
  snapshot_digest text not null check (snapshot_digest <> ''),
  revision bigint not null unique references policy_revisions (revision),
  addresses text[] not null check (cardinality(addresses) > 0),
  processes jsonb not null,
  apply jsonb not null,
  committed_at timestamptz not null
);
create index policy_activations_generation on policy_activations (profile_generation);

-- A process that records its row only after an activation committed, and that can hold the new
-- head neither as the policy it serves nor as its candidate, must stay out of service. An image
-- from before RegisterPolicyReplica, from #12334 on, records itself with a plain upsert just before
-- it serves, and does not serve where that write fails. ActivatePolicy locks this table, so such a
-- write waits for the commit and then runs, and this refuses it. It refuses the same row of a new
-- image, whose registration then fails and so does its start.
-- A row that already exists is checked at each beat too: a BEFORE INSERT trigger also fires for the
-- insert half of the older image's upsert, and the beat of a new image is an update that sets
-- profile_generation. A row that an activation counted passes while it serves the head or still
-- names the candidate; a process that dropped the candidate and serves the old policy fails, and its
-- row then goes silent. A silent row blocks the next activation until its process stops cleanly or is
-- proved to have exited (store RetireExitedReplica).
-- Admitted are: a database with no head; a row whose serving identity the head admits (the head's
-- own, or a generation above it, which waits); and a row whose candidate is the head's
-- generation, profile file and configuration.
--
-- The functions here read tables and settings and compare, so each runs under a search_path of its
-- own (the do block at the end), as 0047's guards do and for the reason 0047 gives.
create function refuse_replica_beyond_head() returns trigger language plpgsql as $$
declare
  head record;
begin
  -- An image that does not pin its isolation level beats at the database's default. At repeatable
  -- read its snapshot can be older than the commit it waited for, so the head is locked: that fails
  -- where the head has moved since, and fails at once while an activation holds it, rather than wait
  -- with this table held.
  if current_setting('transaction_isolation') <> 'read committed' then
    perform from policy_head where singleton for share nowait;
  end if;
  select r.profile_generation, r.profile_file_digest, r.configuration_digest into head
    from policy_head h join policy_revisions r on r.revision = h.revision where h.singleton;
  if not found
    or new.profile_generation > head.profile_generation
    or (new.profile_generation = head.profile_generation and new.profile_file_digest = head.profile_file_digest
        and new.configuration_digest = head.configuration_digest)
    or (new.prepared_generation = head.profile_generation and new.prepared_profile_file_digest = head.profile_file_digest
        and new.prepared_configuration_digest = head.configuration_digest) then
    return new;
  end if;
  raise exception 'process % serves profile generation % and prepares none of the committed head''s generation %, so it may not record itself to serve',
    new.process, new.profile_generation, head.profile_generation
    using errcode = 'check_violation';
end
$$;

create trigger policy_replicas_hold_the_head before insert or update of profile_generation on policy_replicas
  for each row execute function refuse_replica_beyond_head();

-- An image from before this migration raises the generation by starting: its own commit counts one
-- process at each address, or none, and leaves no receipt. The head refuses a revision of a higher
-- generation that no receipt names, so that image's start fails instead. The first revision of a
-- database raises nothing. The check waits for the end of the transaction, since ActivatePolicy
-- writes the head before the receipt.
create function refuse_unrequested_generation() returns trigger language plpgsql as $$
declare
  was bigint;
  raised bigint;
begin
  select profile_generation into was from policy_revisions where revision = old.revision;
  select profile_generation into raised from policy_revisions where revision = new.revision;
  if raised > was and not exists (select from policy_activations where revision = new.revision) then
    raise exception 'revision % raises the profile generation from % to % and no activation request committed it',
      new.revision, was, raised
      using errcode = 'check_violation';
  end if;
  return null;
end
$$;

create constraint trigger policy_head_raise_has_receipt after update on policy_head
  deferrable initially deferred
  for each row when (old.revision is distinct from new.revision)
  execute function refuse_unrequested_generation();

-- Every beat of an image from before this migration deletes the rows of other processes an hour
-- past their own live_for. Silence does not prove that a process cannot still answer, so such a row
-- stays unless the transaction says that it retires one (store retiring).
create function keep_silent_replica() returns trigger language plpgsql as $$
begin
  if current_setting('broker.policy_replica_retired', true) = 'on' then
    return old;
  end if;
  return null;
end
$$;

create trigger policy_replicas_keep_silent before delete on policy_replicas
  for each row when (old.seen_at + old.live_for < clock_timestamp() - interval '1 hour')
  execute function keep_silent_replica();

-- A process leaves policy_replicas as it ends, so a reader that has to match every process of a window
-- to its log lines could miss one that ended between two readings. policy_replica_ends keeps each end,
-- written in the transaction that deletes the row, whoever deletes it: where the end cannot be written,
-- the row stays. A process that lost its row and registered again ends more than once, so process is no
-- key. proved is whether the deleting transaction holds proof that the process answers nothing any more
-- (store retiring); an older image's own stop and a delete by hand hold none.
-- complete_from is since when the record names every end. It is set here under the lock that this
-- migration took on policy_replicas, and only moves up, as proved ends older than 48 hours go. An end
-- that is not proved never goes for its age: its process may still answer.
create table policy_replica_ends (
  process text not null,
  serves text not null,
  pod text not null,
  registered_at timestamptz,
  ended_at timestamptz not null,
  proved boolean not null
);
create index policy_replica_ends_process on policy_replica_ends (process, ended_at);

create table policy_replica_record (
  singleton boolean primary key default true check (singleton),
  complete_from timestamptz not null
);
insert into policy_replica_record (complete_from) values (clock_timestamp());

create function record_replica_end() returns trigger language plpgsql as $$
begin
  insert into policy_replica_ends (process, serves, pod, registered_at, ended_at, proved)
    values (old.process, old.serves, old.pod, old.registered_at, clock_timestamp(),
      coalesce(current_setting('broker.policy_replica_retired', true) = 'on', false));
  -- One end prunes at a time, and no other waits for it: a later one prunes what is left. At a stricter
  -- isolation level the lock could fail the delete itself, so an end there prunes nothing.
  if current_setting('transaction_isolation') <> 'read committed' then
    return null;
  end if;
  perform from policy_replica_record where singleton for update skip locked;
  if not found then
    return null;
  end if;
  with gone as (
    delete from policy_replica_ends as ended
      where exists (select from policy_replica_ends as last
        where last.process = ended.process and last.proved and last.ended_at >= ended.ended_at
          and last.ended_at < clock_timestamp() - interval '48 hours')
      returning ended.ended_at)
  update policy_replica_record set complete_from = greatest(complete_from, (select max(ended_at) from gone))
    where singleton and exists (select from gone);
  return null;
end
$$;

-- After the delete, since policy_replicas_keep_silent can cancel one, which then ends nothing.
create trigger policy_replicas_record_end after delete on policy_replicas
  for each row execute function record_replica_end();

create function refuse_replica_truncate() returns trigger language plpgsql as $$
begin
  raise exception 'policy_replicas is not truncated: the end of each process it holds has to be recorded'
    using errcode = 'check_violation';
end
$$;

create trigger policy_replicas_not_truncated before truncate on policy_replicas
  for each statement execute function refuse_replica_truncate();

-- Always, so that no session_replication_role skips them. A reader takes the record to cover nothing
-- where either is not (store PolicyInventory).
alter table policy_replicas
  enable always trigger policy_replicas_record_end,
  enable always trigger policy_replicas_not_truncated;

do $$
declare
  guard text;
begin
  foreach guard in array array['refuse_replica_beyond_head', 'refuse_unrequested_generation', 'keep_silent_replica',
      'record_replica_end', 'refuse_replica_truncate'] loop
    execute format('alter function %I.%I() set search_path = pg_catalog, %I, pg_temp', current_schema(), guard, current_schema());
  end loop;
end
$$;
