-- The revoke ends active tokens for one person and box key, and counts narrowed tokens on every
-- credential with that key, including revoked credentials. The partial token index matches the
-- update's predicate; the credential index includes revoked rows for the count's join.
--
-- As in 0056 and 0057, the broker's migration runner applies this in a transaction, so these are
-- plain builds that block writes until the transaction commits. An operator can build each index
-- CONCURRENTLY before deployment; IF NOT EXISTS then skips it. Check pg_index.indisvalid first:
-- a failed concurrent build leaves an invalid index that must be dropped before retrying.
-- squawk-ignore require-concurrent-index-creation
create index if not exists oauth_access_tokens_signin on oauth_access_tokens
  ((request #>> '{session,extra,person}'), (request #>> '{session,jwk_thumbprint}')) where active;
-- squawk-ignore require-concurrent-index-creation
create index if not exists launcher_credentials_thumbprint on launcher_credentials (key_thumbprint);
