-- service_ends holds the pods and the Google accounts that the operator ended, for the broker's own routes
-- (internal/cipher/store/serviceends). record is a pod's uid, or an account's address for the kind 'service'.
-- No row is ever deleted: Kubernetes goes on giving an ended pod new tokens.
create table service_ends (
  kind text not null check (kind in ('pod', 'service')),
  record text not null,
  ended_at timestamptz not null,
  reason text not null,
  ended_by text not null,
  primary key (kind, record)
);
