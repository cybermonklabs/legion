-- The OAuth tokens of the MCP servers drivers call, one row per authorization server, client and
-- resource. Every driver reads them and refreshes one under its row's lock, so two drivers never
-- spend one rotating refresh token twice. A token is a credential to the server it names, so the
-- driver alone may read one: the reader's default grant on new tables is taken back.
create table mcp_tokens (
    issuer text,
    client_id text,
    resource text,
    token jsonb not null,
    updated_at timestamptz not null default clock_timestamp(),
    primary key (issuer, client_id, resource)
);

revoke all on mcp_tokens from agentsession_reader, agentsession_gateway, agentsession_executor;
grant select, insert, update on mcp_tokens to agentsession_driver;
