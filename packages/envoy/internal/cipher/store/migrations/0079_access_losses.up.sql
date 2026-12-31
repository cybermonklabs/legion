-- access_counts holds how often each person and each project lost access, as Dispatch tells the broker
-- (internal/cipher/accesscount). person is a login as record.CanonicalLogin spells it. A name without
-- a row has the count 0.
create table access_counts (
  kind text not null check (kind in ('person', 'project')),
  name text not null,
  count bigint not null default 0,
  primary key (kind, name)
);
-- access_losses holds the id of each loss that Dispatch told, so a loss that is told again ends
-- nothing. tokens are the request ids of the tokens that it ended and whose connections at the hub are
-- still to be cut.
create table access_losses (
  id uuid primary key,
  tokens text[] not null default '{}',
  recorded_at timestamptz not null default now()
);
