-- A consumer epoch keeps its completed prefix and any range that needs repair.
-- A failure's origin distinguishes a stream sequence from a Dispatch event id.
--
-- create table consumer_positions (consumer text primary key, stream_seq bigint not null, stream_time timestamptz not null);
-- insert into consumer_positions select distinct on (consumer) consumer, checkpoint_seq, checkpoint_time from intake_epochs order by consumer, epoch desc;
-- delete from intake_failures where origin = 'repair';
-- alter table intake_failures drop constraint intake_failures_message;
-- alter table intake_failures add unique (consumer, stream_seq, stored_at);
-- alter table intake_failures drop column origin;
-- drop table intake_epochs;

create table intake_epochs (
  consumer text not null,
  epoch bigint not null,
  stream_created timestamptz,
  filter_generation bigint not null default 1,
  filters text[],
  start_seq bigint not null,
  checkpoint_seq bigint not null default 0,
  checkpoint_time timestamptz not null,
  checkpoint_dispatch_id bigint,
  checkpointed_at timestamptz,
  gap_from bigint,
  gap_to bigint,
  gap_reason text check (gap_reason in ('retention', 'stream restored')),
  gap_resolved_at timestamptz,
  gap_filters text[],
  opened_at timestamptz,
  created_at timestamptz not null default now(),
  primary key (consumer, epoch),
  check ((gap_from is null) = (gap_reason is null) and (gap_to is null) = (gap_reason is null))
);

insert into intake_epochs (consumer, epoch, start_seq, checkpoint_seq, checkpoint_time)
  select consumer, 1, 0, stream_seq, stream_time from consumer_positions;
drop table consumer_positions;
alter table intake_failures add column origin text not null default 'stream' check (origin in ('stream', 'repair'));
alter table intake_failures drop constraint intake_failures_consumer_stream_seq_stored_at_key;
alter table intake_failures add constraint intake_failures_message unique (consumer, origin, stream_seq, stored_at);
