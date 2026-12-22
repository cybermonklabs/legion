alter table executors add column workdir text not null default '';
grant select (id, workdir) on executors to agentsession_gateway;
grant select (workdir), update (workdir) on executors to agentsession_executor;
