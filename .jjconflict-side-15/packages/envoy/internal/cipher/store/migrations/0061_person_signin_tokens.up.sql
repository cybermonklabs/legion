-- pgmigrate:non-transactional
-- The revoke ends active tokens for one person and box key. This partial index matches its
-- predicate. The concurrent build leaves token writes running during deployment.
create index concurrently if not exists oauth_access_tokens_signin on oauth_access_tokens
  ((request #>> '{session,extra,person}'), (request #>> '{session,jwk_thumbprint}')) where active;
