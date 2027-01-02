create table session_mcp_servers (
    session uuid primary key references sessions (id),
    servers jsonb not null
);

-- Client headers can contain credentials that no log reader needs.
revoke all on session_mcp_servers from agentsession_driver, agentsession_gateway, agentsession_executor, agentsession_reader;
grant select on session_mcp_servers to agentsession_driver;
grant insert on session_mcp_servers to agentsession_gateway;
