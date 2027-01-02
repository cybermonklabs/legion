-- access_counts holds how often each person and each project lost access, as Dispatch tells the broker
-- (internal/cipher/accesscount). A person's name is a login as record.CanonicalLogin spells it. A name
-- without a row has the count 0.
create table access_counts (
  kind text not null check (kind in ('person', 'project')),
  name text not null,
  count bigint not null default 0,
  primary key (kind, name)
);
-- access_losses holds each loss that Dispatch told, so that a loss that is told again ends nothing. It
-- keeps what the note said for 40 days: after a restore of Dispatch's database the operator reads here who
-- had lost what since the backup. An empty person is everybody. tokens are the request ids of the tokens
-- that the loss named and whose connections at the hub no copy of the broker has asked yet to be cut.
create table access_losses (
  id uuid primary key,
  person text not null default '',
  project text not null default '',
  limited boolean not null default false,
  recorded_at timestamptz not null,
  received_at timestamptz not null default now(),
  tokens text[] not null default '{}',
  expires_at timestamptz not null default now() + interval '40 days'
);
create index access_losses_expires on access_losses (expires_at);
create index access_losses_unwritten on access_losses (received_at) where tokens <> '{}';
