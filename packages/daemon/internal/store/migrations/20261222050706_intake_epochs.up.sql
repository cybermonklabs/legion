-- A consumer epoch keeps its completed prefix and any range that needs repair. A consumer's
-- first epoch carries its position from consumer_positions, opened and with no chain start: the
-- consumer ran before epochs were kept. A failure's origin distinguishes a stream sequence from a
-- Dispatch event id read during a repair.
--
-- The way back below runs with every daemon of the database stopped. It deletes the repair
-- records, which the release before cannot replay: save them first (docs/rollbacks).
--
-- create table consumer_positions (consumer text primary key, stream_seq bigint not null, stream_time timestamptz not null);
-- insert into consumer_positions select distinct on (consumer) consumer, checkpoint_seq, checkpoint_time from intake_epochs order by consumer, epoch desc;
-- delete from intake_failures where origin = 'repair';
-- alter table intake_failures drop constraint intake_failures_message;
-- alter table intake_failures add unique (consumer, stream_seq, stored_at);
-- alter table intake_failures drop column origin;
-- drop table intake_epochs;
-- delete from schema_version where version = 20261222050706;

create table intake_epochs (
  consumer text not null,
  epoch bigint not null,
  physical text not null default '',
  consumer_created timestamptz,
  stream_created timestamptz,
  filter_generation bigint not null default 1,
  filters text[],
  start_seq bigint not null,
  checkpoint_seq bigint not null default 0,
  checkpoint_time timestamptz not null,
  checkpoint_dispatch_id bigint,
  checkpointed_at timestamptz,
  chain_started_at timestamptz,
  gap_from bigint,
  gap_to bigint,
  gap_reason text check (gap_reason in ('retention', 'stream restored')),
  gap_resolved_at timestamptz,
  gap_filters text[],
  gap_note text,
  gap_given_up boolean not null default false,
  gap_held text check (gap_held in ('log down', 'run past the gap''s end', 'no Dispatch event past the gap',
    'run past the stream''s newest event')),
  gap_repair_error text,
  opened_at timestamptz,
  created_at timestamptz not null default now(),
  primary key (consumer, epoch),
  check ((gap_from is null) = (gap_reason is null) and (gap_to is null) = (gap_reason is null))
);

insert into intake_epochs (consumer, epoch, start_seq, checkpoint_seq, checkpoint_time, opened_at)
  select consumer, 1, 0, stream_seq, stream_time, now() from consumer_positions;
drop table consumer_positions;
alter table intake_failures add column origin text not null default 'stream' check (origin in ('stream', 'repair'));
alter table intake_failures drop constraint intake_failures_consumer_stream_seq_stored_at_key;
alter table intake_failures add constraint intake_failures_message unique (consumer, origin, stream_seq, stored_at);
