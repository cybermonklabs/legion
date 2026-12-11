-- Private normal-embed fixture. No shipped migration is modified.
CREATE TABLE public.role_proof_first(id bigint PRIMARY KEY, session_identity name NOT NULL, current_identity name NOT NULL, transaction_id bigint NOT NULL);
CREATE SEQUENCE public.role_proof_first_seq;
CREATE FUNCTION public.role_proof_first_function() RETURNS bigint LANGUAGE sql AS 'SELECT 1::bigint';
INSERT INTO public.role_proof_first VALUES(1,session_user,current_user,txid_current());
-- The driver releases this test-only transaction fence after committed old-image
-- writes, then observes the concurrent index through PostgreSQL's progress view.
SET LOCAL lock_timeout = '5min';
SELECT pg_catalog.pg_advisory_xact_lock(83300991);
