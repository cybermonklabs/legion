-- ended_rights holds each token, credential and binding that was revoked and whose connections at the NATS
-- hub no copy of the broker has asked yet to be cut. The transaction that ends the right writes the row, and
-- a copy that cuts deletes it (internal/cipher/oauthstore, EndedRights). record is the right's id as the
-- label of a connection has it (internal/cipher/natscallout): a token's is its request id. No token lives
-- for two hours, so an older row has no connection left to cut. The sweep deletes it, since a broker that
-- cuts nothing never reads the table.
create table ended_rights (
  number bigint generated always as identity primary key,
  kind text not null check (kind in ('token', 'credential', 'binding')),
  record text not null,
  cause text not null,
  expires_at timestamptz not null default now() + interval '2 hours'
);
create index ended_rights_expires on ended_rights (expires_at);
