-- pgmigrate:non-transactional
-- The revoke counts narrowed tokens on credentials with this key, including revoked credentials.
create index concurrently if not exists launcher_credentials_thumbprint on launcher_credentials (key_thumbprint);
