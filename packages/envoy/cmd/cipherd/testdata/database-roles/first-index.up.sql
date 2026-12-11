-- pgmigrate:non-transactional
CREATE INDEX CONCURRENTLY IF NOT EXISTS role_proof_first_concurrent ON public.role_proof_first(session_identity,current_identity);
