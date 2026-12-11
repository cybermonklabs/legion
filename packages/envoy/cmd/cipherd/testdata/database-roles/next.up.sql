-- The build appends the real policy renderer's cumulative grants to this file.
CREATE TABLE public.role_proof_next(id bigint PRIMARY KEY, session_identity name NOT NULL, current_identity name NOT NULL, transaction_id bigint NOT NULL);
CREATE SEQUENCE public.role_proof_next_seq;
CREATE FUNCTION public.role_proof_next_function() RETURNS bigint LANGUAGE sql AS 'SELECT 2::bigint';
INSERT INTO public.role_proof_next VALUES(2,session_user,current_user,txid_current());
