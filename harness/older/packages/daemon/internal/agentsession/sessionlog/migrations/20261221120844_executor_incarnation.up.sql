-- The lease holder can detect a restart even when the executor keeps its address and token.
alter table executors add column incarnation uuid not null default gen_random_uuid();
grant select (incarnation), update (incarnation), delete on executors to agentsession_executor;
