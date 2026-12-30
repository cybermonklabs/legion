-- replaces: 20261116235202_workflow_nodes.up.sql sha256:0f9d86a0aa66ac9414934eb00809c4affe9400ea9dee92b7f3a09aefcec4708a
-- replaces: 20261116235202_workflow_nodes.up.sql sha256:42e6c34256bc27d404f2a4263746adb5cdf8403e7a04ae2c67e950bbe3ddd8a0
-- replaces: 20261116235202_workflow_nodes.up.sql sha256:ef0911ae8f966c616cdcdc07f473b0d20adbcbe38f8b421032667be9d5c3915c
create table workflow_nodes (
  kind text not null,
  id text not null,
  supertag text not null,
  visibility text not null,
  state text not null,
  attributes jsonb not null default '{}',
  made_at timestamptz not null,
  made_by jsonb not null,
  source_event bigint not null,
  primary key (kind, id)
);

create table workflow_tuples (
  seq bigserial primary key,
  from_kind text not null,
  from_id text not null,
  kind text not null,
  to_kind text not null,
  to_id text not null,
  at timestamptz not null,
  who jsonb not null,
  source_event bigint not null,
  asserted boolean not null default true
);

-- The store's three read indexes. `workflow_tuples_current` is the current relations out of a node,
-- `workflow_tuples_values` the current value of an attribute, and `workflow_tuples_inbound` the
-- relations into a node, which answers "every step that is part of this issue".
create index workflow_tuples_current on workflow_tuples (from_kind, from_id, kind, to_kind, to_id, seq desc)
  where to_kind <> 'value';
create index workflow_tuples_values on workflow_tuples (from_kind, from_id, kind, seq desc)
  where to_kind = 'value';
create index workflow_tuples_inbound on workflow_tuples (to_kind, to_id, kind, from_kind, from_id, seq desc)
  where to_kind <> 'value';
