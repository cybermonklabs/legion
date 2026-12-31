-- It carries no way back: earlier daemons can read and write claims without these columns.
alter table claims
  add column capacity_refusal_generation bigint not null default 0,
  add column capacity_refusal_ordinal numeric(20, 0) not null default 0;
