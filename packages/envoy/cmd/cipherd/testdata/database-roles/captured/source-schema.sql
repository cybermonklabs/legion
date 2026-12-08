--
-- PostgreSQL database dump
--


-- Dumped from database version 18.7 (Debian 18.7-1.pgdg13+5)
-- Dumped by pg_dump version 18.7 (Debian 18.7-1.pgdg13+5)

SET statement_timeout = 0;
SET lock_timeout = 0;
SET idle_in_transaction_session_timeout = 0;
SET transaction_timeout = 0;
SET client_encoding = 'UTF8';
SET standard_conforming_strings = on;
SELECT pg_catalog.set_config('search_path', '', false);
SET check_function_bodies = false;
SET xmloption = content;
SET client_min_messages = warning;
SET row_security = off;

--
-- Name: broker_outage_since(timestamp with time zone); Type: FUNCTION; Schema: public; Owner: postgres
--

CREATE FUNCTION public.broker_outage_since(at timestamp with time zone) RETURNS timestamp with time zone
    LANGUAGE sql STABLE
    AS $$
    select latest.last_serving_at from (
      select last_serving_at, not_serving_after from broker_serving
      order by last_serving_at desc limit 1) latest
    where at - latest.last_serving_at > latest.not_serving_after $$;


ALTER FUNCTION public.broker_outage_since(at timestamp with time zone) OWNER TO postgres;

--
-- Name: credential_requests_refuse_update(); Type: FUNCTION; Schema: public; Owner: postgres
--

CREATE FUNCTION public.credential_requests_refuse_update() RETURNS trigger
    LANGUAGE plpgsql
    AS $$ begin raise exception 'credential requests are append-only'; end $$;


ALTER FUNCTION public.credential_requests_refuse_update() OWNER TO postgres;

--
-- Name: enrollment_lease_live(timestamp with time zone); Type: FUNCTION; Schema: public; Owner: postgres
--

CREATE FUNCTION public.enrollment_lease_live(lease timestamp with time zone) RETURNS boolean
    LANGUAGE sql STABLE
    AS $$
    select lease > now() or coalesce(lease > broker_outage_since(now()), false) $$;


ALTER FUNCTION public.enrollment_lease_live(lease timestamp with time zone) OWNER TO postgres;

--
-- Name: guard_person_replacement_generations(); Type: FUNCTION; Schema: public; Owner: postgres
--

CREATE FUNCTION public.guard_person_replacement_generations() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  if tg_op in ('DELETE', 'TRUNCATE') then
    raise exception 'person_replacement_generations holds the latest replacement the broker applied at each address, and its rows are never removed: a row removed lets a late revoke apply again'
      using errcode = 'check_violation';
  end if;
  if new.person is distinct from old.person then
    raise exception 'person_replacement_generations.person names the address, and it is written once'
      using errcode = 'check_violation';
  end if;
  if new.session_generation < old.session_generation then
    raise exception 'person_replacement_generations.session_generation is the latest replacement the broker applied, and it only rises'
      using errcode = 'check_violation';
  end if;
  return new;
end
$$;


ALTER FUNCTION public.guard_person_replacement_generations() OWNER TO postgres;

--
-- Name: guard_person_signin_approve(); Type: FUNCTION; Schema: public; Owner: postgres
--

CREATE FUNCTION public.guard_person_signin_approve() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  if tg_op = 'INSERT' then
    raise exception 'a person sign-in is inserted without approve' using errcode = 'check_violation';
  end if;
  if old.approve is false and new.approve is true
      and old.revoked_at is null and new.revoked_at is null
      and (new.person, new.thumbprint) = (old.person, old.thumbprint)
      and exists (select 1 from person_signin_approve_requests
        where person = old.person and thumbprint = old.thumbprint and state = 'approved'
          and decided_xact = pg_current_xact_id()) then
    return new;
  end if;
  raise exception 'approve only changes to true in the transaction that approves this live sign-in''s request'
    using errcode = 'check_violation';
end
$$;


ALTER FUNCTION public.guard_person_signin_approve() OWNER TO postgres;

--
-- Name: guard_person_signin_approve_request(); Type: FUNCTION; Schema: public; Owner: postgres
--

CREATE FUNCTION public.guard_person_signin_approve_request() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  if tg_op = 'INSERT' then
    if new.state is distinct from 'pending' or new.decided_at is not null
        or new.decided_by is not null or new.decided_xact is not null
        or new.created_xact is distinct from pg_current_xact_id() then
      raise exception 'an approve request starts pending in its own creation transaction with no decision'
        using errcode = 'check_violation';
    end if;
    return new;
  end if;

  if (new.id, new.person, new.thumbprint, new.code, new.created_at, new.expires_at, new.created_xact)
      is distinct from (old.id, old.person, old.thumbprint, old.code, old.created_at, old.expires_at, old.created_xact) then
    raise exception 'an approve request keeps its identity, code, times and creation transaction'
      using errcode = 'check_violation';
  end if;
  if new is not distinct from old then
    return new;
  end if;
  if old.state = 'pending' and new.state in ('approved', 'refused')
      and new.decided_xact = pg_current_xact_id() and new.decided_at is not null
      and old.created_xact <> pg_current_xact_id() then
    return new;
  end if;
  raise exception 'an approve request is decided once, after its creation transaction, with the decision time and transaction ID'
    using errcode = 'check_violation';
end
$$;


ALTER FUNCTION public.guard_person_signin_approve_request() OWNER TO postgres;

--
-- Name: guard_replaced_person_subjects(); Type: FUNCTION; Schema: public; Owner: postgres
--

CREATE FUNCTION public.guard_replaced_person_subjects() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  if tg_op = 'TRUNCATE' then
    raise exception 'replaced_person_subjects records the accounts the broker refuses under an address, and it is never truncated'
      using errcode = 'check_violation';
  end if;
  if tg_op = 'DELETE' then
    if current_setting('broker.replaced_subject_delete', true) is distinct from
        jsonb_build_array(pg_current_xact_id()::text, old.person, old.issuer, old.subject)::text then
      raise exception 'replaced_person_subjects: a row is deleted only by a statement whose transaction names it in broker.replaced_subject_delete, as the revoke naming its account as the holder and the operator''s clear do'
        using errcode = 'check_violation';
    end if;
    return old;
  end if;
  if new.person is distinct from old.person or new.issuer is distinct from old.issuer or new.subject is distinct from old.subject then
    raise exception 'replaced_person_subjects.person, issuer and subject name the address and the replaced account, and they are written once'
      using errcode = 'check_violation';
  end if;
  if new.replaced_at is distinct from old.replaced_at then
    raise exception 'replaced_person_subjects.replaced_at is when the account was first recorded replaced, and it never moves'
      using errcode = 'check_violation';
  end if;
  if new.session_generation < old.session_generation then
    raise exception 'replaced_person_subjects.session_generation is the session generation the replacement happened at, and it only rises'
      using errcode = 'check_violation';
  end if;
  return new;
end
$$;


ALTER FUNCTION public.guard_replaced_person_subjects() OWNER TO postgres;

--
-- Name: refuse_audit_change(); Type: FUNCTION; Schema: public; Owner: postgres
--

CREATE FUNCTION public.refuse_audit_change() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  raise exception 'audit is the broker''s record of what it decided and released, and its rows are only appended: % is refused', tg_op
    using errcode = 'check_violation';
end
$$;


ALTER FUNCTION public.refuse_audit_change() OWNER TO postgres;

--
-- Name: refuse_dispatch_scopes_change(); Type: FUNCTION; Schema: public; Owner: postgres
--

CREATE FUNCTION public.refuse_dispatch_scopes_change() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  raise exception 'the Dispatch scopes % records are written once, when it is made, and are never changed', tg_table_name
    using errcode = 'check_violation';
end
$$;


ALTER FUNCTION public.refuse_dispatch_scopes_change() OWNER TO postgres;

--
-- Name: refuse_recorded_account_change(); Type: FUNCTION; Schema: public; Owner: postgres
--

CREATE FUNCTION public.refuse_recorded_account_change() RETURNS trigger
    LANGUAGE plpgsql
    SET search_path TO 'pg_catalog', 'public', 'pg_temp'
    AS $$
begin
  raise exception 'the Google account % records is written once, when it is made, and is never changed', tg_table_name
    using errcode = 'check_violation';
end
$$;


ALTER FUNCTION public.refuse_recorded_account_change() OWNER TO postgres;

SET default_tablespace = '';

SET default_table_access_method = heap;

--
-- Name: airlock_placeholders; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.airlock_placeholders (
    placeholder_sha256 text NOT NULL,
    placeholder text NOT NULL,
    grant_id uuid NOT NULL,
    name text NOT NULL,
    slot text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone
);


ALTER TABLE public.airlock_placeholders OWNER TO postgres;

--
-- Name: approve_grants; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.approve_grants (
    id uuid NOT NULL,
    placeholder_sha256 text NOT NULL,
    credential_id uuid NOT NULL,
    subject text NOT NULL,
    session text NOT NULL,
    principal text NOT NULL,
    scopes text[] NOT NULL,
    extra jsonb NOT NULL,
    entry_digest text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT approve_grants_entry_digest_check CHECK ((entry_digest ~ '^[0-9a-f]{64}$'::text))
);


ALTER TABLE public.approve_grants OWNER TO postgres;

--
-- Name: audit; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.audit (
    id bigint NOT NULL,
    at timestamp with time zone DEFAULT now() NOT NULL,
    kind text NOT NULL,
    enrollment_id uuid,
    request_id uuid,
    grant_id uuid,
    actor text NOT NULL,
    detail jsonb DEFAULT '{}'::jsonb NOT NULL
);


ALTER TABLE public.audit OWNER TO postgres;

--
-- Name: audit_id_seq; Type: SEQUENCE; Schema: public; Owner: postgres
--

CREATE SEQUENCE public.audit_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


ALTER SEQUENCE public.audit_id_seq OWNER TO postgres;

--
-- Name: audit_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: postgres
--

ALTER SEQUENCE public.audit_id_seq OWNED BY public.audit.id;


--
-- Name: broker_schema_migrations; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.broker_schema_migrations (
    version bigint NOT NULL,
    applied_at timestamp with time zone DEFAULT now() NOT NULL,
    name text,
    checksum text,
    applied_checksum text
);


ALTER TABLE public.broker_schema_migrations OWNER TO postgres;

--
-- Name: broker_serving; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.broker_serving (
    process text NOT NULL,
    last_serving_at timestamp with time zone NOT NULL,
    not_serving_after interval NOT NULL
);


ALTER TABLE public.broker_serving OWNER TO postgres;

--
-- Name: browser_sessions; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.browser_sessions (
    secret_hash bytea NOT NULL,
    login text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    issuer text,
    subject text,
    CONSTRAINT browser_sessions_account CHECK ((((issuer IS NULL) AND (subject IS NULL)) OR ((issuer IS NOT NULL) AND (subject IS NOT NULL) AND (issuer <> ''::text) AND (subject <> ''::text)))),
    CONSTRAINT browser_sessions_login_check CHECK ((login <> ''::text)),
    CONSTRAINT browser_sessions_secret_hash_check CHECK ((octet_length(secret_hash) = 32))
);


ALTER TABLE public.browser_sessions OWNER TO postgres;

--
-- Name: credential_request_dismissals; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.credential_request_dismissals (
    record_id text NOT NULL,
    dismissed_by text NOT NULL,
    dismissed_at timestamp with time zone DEFAULT now() NOT NULL
);


ALTER TABLE public.credential_request_dismissals OWNER TO postgres;

--
-- Name: credential_request_events; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.credential_request_events (
    id bigint NOT NULL,
    record_id text NOT NULL,
    event text NOT NULL,
    credential_id text,
    actor text NOT NULL,
    detail text,
    at timestamp with time zone DEFAULT now() NOT NULL,
    login text,
    CONSTRAINT credential_request_events_event_check CHECK ((event = ANY (ARRAY['approved'::text, 'denied'::text, 'expired'::text, 'cancelled'::text, 'revoked'::text])))
);


ALTER TABLE public.credential_request_events OWNER TO postgres;

--
-- Name: credential_request_events_id_seq; Type: SEQUENCE; Schema: public; Owner: postgres
--

CREATE SEQUENCE public.credential_request_events_id_seq
    START WITH 1
    INCREMENT BY 1
    NO MINVALUE
    NO MAXVALUE
    CACHE 1;


ALTER SEQUENCE public.credential_request_events_id_seq OWNER TO postgres;

--
-- Name: credential_request_events_id_seq; Type: SEQUENCE OWNED BY; Schema: public; Owner: postgres
--

ALTER SEQUENCE public.credential_request_events_id_seq OWNED BY public.credential_request_events.id;


--
-- Name: credential_requests; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.credential_requests (
    id text NOT NULL,
    body text NOT NULL,
    kind text NOT NULL,
    approver text NOT NULL,
    enrollment_id uuid,
    code text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    notify text,
    dispatch_scopes text[],
    CONSTRAINT credential_requests_kind_check CHECK ((kind = ANY (ARRAY['agent_secret'::text, 'launcher_credential'::text])))
);


ALTER TABLE public.credential_requests OWNER TO postgres;

--
-- Name: enrollments; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.enrollments (
    id uuid NOT NULL,
    kind text NOT NULL,
    runtime_id text NOT NULL,
    operator text,
    thumbprint text NOT NULL,
    session_id text,
    launcher_credential_id uuid NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    lease_expires_at timestamp with time zone NOT NULL,
    revoked_at timestamp with time zone,
    subject text,
    slot text DEFAULT ''::text NOT NULL,
    pod_token_renewed_at timestamp with time zone,
    carry_principal text,
    dormant_since timestamp with time zone,
    claim text,
    owner text,
    projects text[] DEFAULT '{}'::text[] NOT NULL,
    CONSTRAINT enrollments_kind_check CHECK ((kind = ANY (ARRAY['session'::text, 'pod'::text]))),
    CONSTRAINT enrollments_projects_bounded CHECK (((cardinality(projects) <= 16) AND (array_position(projects, NULL::text) IS NULL))),
    CONSTRAINT enrollments_projects_keys CHECK ((array_to_string(projects, ' '::text) ~ '^([A-Z][A-Z0-9]{1,9}( [A-Z][A-Z0-9]{1,9})*)?$'::text))
);


ALTER TABLE public.enrollments OWNER TO postgres;

--
-- Name: grants; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.grants (
    id uuid NOT NULL,
    request_id uuid NOT NULL,
    enrollment_id uuid NOT NULL,
    approver text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone,
    revoked_at timestamp with time zone,
    revoked_by text
);


ALTER TABLE public.grants OWNER TO postgres;

--
-- Name: launcher_credentials; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.launcher_credentials (
    id uuid NOT NULL,
    operator text,
    service text,
    host text NOT NULL,
    issued_via_ask text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone,
    key_thumbprint text NOT NULL,
    public_jwk jsonb NOT NULL,
    record_id text,
    expires_at timestamp with time zone NOT NULL,
    subject text,
    pod_uid text,
    approver_issuer text,
    approver_subject text,
    dispatch_scopes text[],
    CONSTRAINT launcher_credentials_approver_account CHECK ((((approver_issuer IS NULL) AND (approver_subject IS NULL)) OR ((approver_issuer IS NOT NULL) AND (approver_subject IS NOT NULL) AND (approver_issuer <> ''::text) AND (approver_subject <> ''::text)))),
    CONSTRAINT launcher_credentials_subject_names_service CHECK (((subject IS NULL) OR ((service IS NOT NULL) AND (record_id IS NULL))))
);


ALTER TABLE public.launcher_credentials OWNER TO postgres;

--
-- Name: nats_cutover; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.nats_cutover (
    family text NOT NULL,
    state text NOT NULL,
    hold_id text NOT NULL,
    hold_gen bigint NOT NULL,
    written_at timestamp with time zone NOT NULL,
    written_by text NOT NULL,
    sig text NOT NULL,
    CONSTRAINT nats_cutover_state_check CHECK ((state = ANY (ARRAY['done'::text, 'rolled_back'::text])))
);


ALTER TABLE public.nats_cutover OWNER TO postgres;

--
-- Name: nats_hold; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.nats_hold (
    id smallint NOT NULL,
    gen bigint NOT NULL,
    phase text NOT NULL,
    hold_id text NOT NULL,
    reason text NOT NULL,
    updated_at timestamp with time zone NOT NULL,
    updated_by text NOT NULL,
    signed_at timestamp with time zone NOT NULL,
    sig text NOT NULL,
    CONSTRAINT nats_hold_gen_check CHECK ((gen >= 0)),
    CONSTRAINT nats_hold_id_check CHECK ((id = 1)),
    CONSTRAINT nats_hold_phase_check CHECK ((phase = ANY (ARRAY['released'::text, 'prepare'::text, 'held'::text])))
);


ALTER TABLE public.nats_hold OWNER TO postgres;

--
-- Name: nats_hold_log; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.nats_hold_log (
    gen bigint NOT NULL,
    phase text NOT NULL,
    hold_id text NOT NULL,
    reason text NOT NULL,
    written_at timestamp with time zone NOT NULL,
    written_by text NOT NULL,
    signed_at timestamp with time zone NOT NULL,
    sig text NOT NULL
);


ALTER TABLE public.nats_hold_log OWNER TO postgres;

--
-- Name: nats_hold_record_deletes; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.nats_hold_record_deletes (
    hold_id text NOT NULL,
    kind text NOT NULL,
    key text NOT NULL,
    gen bigint NOT NULL,
    deleted_at timestamp with time zone NOT NULL,
    sig text NOT NULL,
    CONSTRAINT nats_hold_record_deletes_gen_check CHECK ((gen >= 1)),
    CONSTRAINT nats_hold_record_deletes_kind_check CHECK ((kind = ANY (ARRAY['cohort'::text, 'convert'::text, 'done'::text, 'selection'::text])))
);


ALTER TABLE public.nats_hold_record_deletes OWNER TO postgres;

--
-- Name: nats_hold_records; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.nats_hold_records (
    hold_id text NOT NULL,
    kind text NOT NULL,
    key text NOT NULL,
    value jsonb NOT NULL,
    gen bigint NOT NULL,
    written_at timestamp with time zone NOT NULL,
    sig text NOT NULL,
    CONSTRAINT nats_hold_records_gen_check CHECK ((gen >= 1)),
    CONSTRAINT nats_hold_records_kind_check CHECK ((kind = ANY (ARRAY['cohort'::text, 'convert'::text, 'done'::text, 'selection'::text])))
);


ALTER TABLE public.nats_hold_records OWNER TO postgres;

--
-- Name: oauth_access_tokens; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.oauth_access_tokens (
    signature text NOT NULL,
    request_id text NOT NULL,
    credential_id uuid,
    request jsonb NOT NULL,
    active boolean DEFAULT true NOT NULL,
    expires_at timestamp with time zone NOT NULL
);


ALTER TABLE public.oauth_access_tokens OWNER TO postgres;

--
-- Name: oauth_device_codes; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.oauth_device_codes (
    signature text NOT NULL,
    user_code_signature text NOT NULL,
    request jsonb NOT NULL,
    status smallint DEFAULT 0 NOT NULL,
    expires_at timestamp with time zone NOT NULL
);


ALTER TABLE public.oauth_device_codes OWNER TO postgres;

--
-- Name: oauth_dpop_nonces; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.oauth_dpop_nonces (
    nonce text NOT NULL,
    expires_at timestamp with time zone NOT NULL
);


ALTER TABLE public.oauth_dpop_nonces OWNER TO postgres;

--
-- Name: oauth_dpop_proofs; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.oauth_dpop_proofs (
    jti text NOT NULL,
    htu text NOT NULL,
    expires_at timestamp with time zone NOT NULL
);


ALTER TABLE public.oauth_dpop_proofs OWNER TO postgres;

--
-- Name: oauth_exchange_jtis; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.oauth_exchange_jtis (
    jti text NOT NULL,
    expires_at timestamp with time zone NOT NULL
);


ALTER TABLE public.oauth_exchange_jtis OWNER TO postgres;

--
-- Name: oauth_narrowed_access_tokens; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.oauth_narrowed_access_tokens (
    signature text NOT NULL,
    request_id text NOT NULL,
    credential_id uuid,
    request jsonb NOT NULL,
    active boolean DEFAULT true NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    subject_signature text,
    jwk_thumbprint text NOT NULL
);


ALTER TABLE public.oauth_narrowed_access_tokens OWNER TO postgres;

--
-- Name: oauth_pod_sessions; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.oauth_pod_sessions (
    pod_uid text NOT NULL,
    session text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    jkt text,
    generation bigint DEFAULT 0 NOT NULL,
    registrar text,
    released_at timestamp with time zone
);


ALTER TABLE public.oauth_pod_sessions OWNER TO postgres;

--
-- Name: oauth_provider_secret; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.oauth_provider_secret (
    id boolean DEFAULT true NOT NULL,
    secret bytea NOT NULL,
    CONSTRAINT oauth_provider_secret_id_check CHECK (id),
    CONSTRAINT oauth_provider_secret_secret_check CHECK ((octet_length(secret) >= 32))
);


ALTER TABLE public.oauth_provider_secret OWNER TO postgres;

--
-- Name: oauth_refresh_tokens; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.oauth_refresh_tokens (
    signature text NOT NULL,
    request_id text NOT NULL,
    access_signature text,
    credential_id uuid,
    request jsonb NOT NULL,
    active boolean DEFAULT true NOT NULL,
    grace_until timestamp with time zone,
    expires_at timestamp with time zone NOT NULL
);


ALTER TABLE public.oauth_refresh_tokens OWNER TO postgres;

--
-- Name: oauth_session_bindings; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.oauth_session_bindings (
    session text NOT NULL,
    principal text NOT NULL,
    expires_at timestamp with time zone NOT NULL
);


ALTER TABLE public.oauth_session_bindings OWNER TO postgres;

--
-- Name: person_member_kind; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.person_member_kind (
    person text NOT NULL,
    member_kind text,
    as_of timestamp with time zone NOT NULL,
    CONSTRAINT person_member_kind_person_check CHECK (((person <> ''::text) AND (person = btrim(person)) AND (person !~ '[A-Z]'::text)))
);


ALTER TABLE public.person_member_kind OWNER TO postgres;

--
-- Name: person_replacement_generations; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.person_replacement_generations (
    person text NOT NULL,
    session_generation bigint NOT NULL,
    CONSTRAINT person_replacement_generations_person_check CHECK (((person <> ''::text) AND (person = lower(person))))
);


ALTER TABLE public.person_replacement_generations OWNER TO postgres;

--
-- Name: person_signin_approve_requests; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.person_signin_approve_requests (
    id text NOT NULL,
    person text NOT NULL,
    thumbprint text NOT NULL,
    code text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_xact xid8 DEFAULT pg_current_xact_id() NOT NULL,
    state text DEFAULT 'pending'::text NOT NULL,
    decided_at timestamp with time zone,
    decided_by text,
    decided_xact xid8,
    CONSTRAINT person_signin_approve_requests_code_check CHECK ((code ~ '^[A-HJ-NP-Z2-9]{4}-[A-HJ-NP-Z2-9]{4}$'::text)),
    CONSTRAINT person_signin_approve_requests_id_check CHECK ((id ~ '^[0-9a-f]{64}$'::text)),
    CONSTRAINT person_signin_approve_requests_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'approved'::text, 'refused'::text])))
);


ALTER TABLE public.person_signin_approve_requests OWNER TO postgres;

--
-- Name: person_signins; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.person_signins (
    id uuid DEFAULT gen_random_uuid() NOT NULL,
    person text NOT NULL,
    thumbprint text NOT NULL,
    machine_account text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    last_used_at timestamp with time zone DEFAULT now() NOT NULL,
    revoked_at timestamp with time zone,
    issuer text,
    subject text,
    approve boolean DEFAULT false NOT NULL,
    CONSTRAINT person_signins_account CHECK ((((issuer IS NULL) AND (subject IS NULL)) OR ((issuer IS NOT NULL) AND (subject IS NOT NULL) AND (issuer <> ''::text) AND (subject <> ''::text)))),
    CONSTRAINT person_signins_check CHECK (((revoked_at IS NULL) OR (revoked_at >= created_at))),
    CONSTRAINT person_signins_machine_account_check CHECK (((machine_account <> ''::text) AND (machine_account = lower(machine_account)))),
    CONSTRAINT person_signins_person_check CHECK (((person <> ''::text) AND (person = lower(person)))),
    CONSTRAINT person_signins_thumbprint_check CHECK ((thumbprint ~ '^[A-Za-z0-9_-]{43}$'::text))
);


ALTER TABLE public.person_signins OWNER TO postgres;

--
-- Name: person_standing; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.person_standing (
    person text NOT NULL,
    held boolean NOT NULL,
    answered_at timestamp with time zone NOT NULL,
    not_held_until timestamp with time zone,
    CONSTRAINT person_standing_person_check CHECK (((person <> ''::text) AND (person = btrim(person)) AND (person !~ '[A-Z]'::text)))
);


ALTER TABLE public.person_standing OWNER TO postgres;

--
-- Name: pod_session_registrars; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.pod_session_registrars (
    session_name text NOT NULL,
    registrar text NOT NULL,
    registered_at timestamp with time zone DEFAULT now() NOT NULL
);


ALTER TABLE public.pod_session_registrars OWNER TO postgres;

--
-- Name: project_standing; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.project_standing (
    person text NOT NULL,
    project text NOT NULL,
    visibility text,
    visible boolean NOT NULL,
    asked_at timestamp with time zone NOT NULL,
    CONSTRAINT project_standing_person_check CHECK (((person = btrim(person)) AND (person !~ '[A-Z]'::text))),
    CONSTRAINT project_standing_project_check CHECK ((project <> ''::text)),
    CONSTRAINT project_standing_visibility_check CHECK ((visibility = ANY (ARRAY['public'::text, 'private'::text])))
);


ALTER TABLE public.project_standing OWNER TO postgres;

--
-- Name: proof_jtis; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.proof_jtis (
    jti text NOT NULL,
    expires_at timestamp with time zone NOT NULL
);


ALTER TABLE public.proof_jtis OWNER TO postgres;

--
-- Name: replaced_person_subjects; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.replaced_person_subjects (
    person text NOT NULL,
    issuer text NOT NULL,
    subject text NOT NULL,
    replaced_at timestamp with time zone DEFAULT now() NOT NULL,
    session_generation bigint NOT NULL,
    CONSTRAINT replaced_person_subjects_issuer_check CHECK ((issuer <> ''::text)),
    CONSTRAINT replaced_person_subjects_person_check CHECK (((person <> ''::text) AND (person = lower(person)))),
    CONSTRAINT replaced_person_subjects_subject_check CHECK ((subject <> ''::text))
);


ALTER TABLE public.replaced_person_subjects OWNER TO postgres;

--
-- Name: request_secrets; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.request_secrets (
    request_id uuid NOT NULL,
    name text NOT NULL,
    decision text NOT NULL,
    delivery text DEFAULT 'inject'::text NOT NULL,
    source text NOT NULL,
    airlock_digest text DEFAULT ''::text NOT NULL,
    target_account text,
    target_repositories text[],
    github_app_field boolean DEFAULT false NOT NULL,
    github_app_read_only boolean,
    airlock_kind jsonb,
    CONSTRAINT request_secrets_decision_check CHECK ((decision = ANY (ARRAY['automatic'::text, 'approval'::text, 'deny'::text]))),
    CONSTRAINT request_secrets_delivery_check CHECK ((delivery = ANY (ARRAY['inject'::text, 'proxy'::text])))
);


ALTER TABLE public.request_secrets OWNER TO postgres;

--
-- Name: requests; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.requests (
    id uuid NOT NULL,
    enrollment_id uuid NOT NULL,
    reason text NOT NULL,
    state text NOT NULL,
    allowed_approver text,
    rules_version text NOT NULL,
    lifetime_seconds integer,
    session_id text,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    pending_expires_at timestamp with time zone,
    decided_at timestamp with time zone,
    decided_by text,
    decision_detail text,
    ask_retracted_at timestamp with time zone,
    record_id text,
    judge_until timestamp with time zone,
    CONSTRAINT requests_state_check CHECK ((state = ANY (ARRAY['pending'::text, 'granted'::text, 'denied'::text, 'cancelled'::text, 'expired'::text])))
);


ALTER TABLE public.requests OWNER TO postgres;

--
-- Name: result_grants; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.result_grants (
    id uuid NOT NULL,
    placeholder_sha256 text NOT NULL,
    subject text NOT NULL,
    session text NOT NULL,
    principal text NOT NULL,
    scopes text[] NOT NULL,
    extra jsonb NOT NULL,
    entry_digest text NOT NULL,
    expires_at timestamp with time zone NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL,
    CONSTRAINT result_grants_entry_digest_check CHECK ((entry_digest ~ '^[0-9a-f]{64}$'::text))
);


ALTER TABLE public.result_grants OWNER TO postgres;

--
-- Name: signin_status; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.signin_status (
    only_row boolean DEFAULT true NOT NULL,
    client_check_state text,
    client_checked_at timestamp with time zone,
    last_sign_in_at timestamp with time zone,
    last_failed_sign_in_at timestamp with time zone,
    last_failed_sign_in_reason text,
    last_decision_at timestamp with time zone,
    CONSTRAINT signin_status_check CHECK (((client_check_state IS NULL) = (client_checked_at IS NULL))),
    CONSTRAINT signin_status_check1 CHECK (((last_failed_sign_in_reason IS NULL) = (last_failed_sign_in_at IS NULL))),
    CONSTRAINT signin_status_client_check_state_check CHECK ((client_check_state = ANY (ARRAY['ready'::text, 'client_rejected'::text, 'issuer_unreachable'::text]))),
    CONSTRAINT signin_status_last_failed_sign_in_reason_check CHECK ((last_failed_sign_in_reason = ANY (ARRAY['invalid_client'::text, 'unauthorized_client'::text, 'redirect_uri_mismatch'::text, 'invalid_grant'::text, 'issuer_unreachable'::text, 'bad_issuer'::text, 'bad_audience'::text, 'bad_signature'::text, 'bad_nonce'::text, 'not_in_domain'::text, 'email_not_verified'::text]))),
    CONSTRAINT signin_status_only_row_check CHECK (only_row)
);


ALTER TABLE public.signin_status OWNER TO postgres;

--
-- Name: withheld_secrets; Type: TABLE; Schema: public; Owner: postgres
--

CREATE TABLE public.withheld_secrets (
    enrollment_id uuid NOT NULL,
    name text NOT NULL,
    created_at timestamp with time zone DEFAULT now() NOT NULL
);


ALTER TABLE public.withheld_secrets OWNER TO postgres;

--
-- Name: audit id; Type: DEFAULT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.audit ALTER COLUMN id SET DEFAULT nextval('public.audit_id_seq'::regclass);


--
-- Name: credential_request_events id; Type: DEFAULT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.credential_request_events ALTER COLUMN id SET DEFAULT nextval('public.credential_request_events_id_seq'::regclass);


--
-- Name: airlock_placeholders airlock_placeholders_grant_id_name_slot_key; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.airlock_placeholders
    ADD CONSTRAINT airlock_placeholders_grant_id_name_slot_key UNIQUE (grant_id, name, slot);


--
-- Name: airlock_placeholders airlock_placeholders_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.airlock_placeholders
    ADD CONSTRAINT airlock_placeholders_pkey PRIMARY KEY (placeholder_sha256);


--
-- Name: approve_grants approve_grants_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.approve_grants
    ADD CONSTRAINT approve_grants_pkey PRIMARY KEY (id);


--
-- Name: approve_grants approve_grants_placeholder_sha256_key; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.approve_grants
    ADD CONSTRAINT approve_grants_placeholder_sha256_key UNIQUE (placeholder_sha256);


--
-- Name: audit audit_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.audit
    ADD CONSTRAINT audit_pkey PRIMARY KEY (id);


--
-- Name: broker_schema_migrations broker_schema_migrations_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.broker_schema_migrations
    ADD CONSTRAINT broker_schema_migrations_pkey PRIMARY KEY (version);


--
-- Name: broker_serving broker_serving_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.broker_serving
    ADD CONSTRAINT broker_serving_pkey PRIMARY KEY (process);


--
-- Name: browser_sessions browser_sessions_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.browser_sessions
    ADD CONSTRAINT browser_sessions_pkey PRIMARY KEY (secret_hash);


--
-- Name: credential_request_dismissals credential_request_dismissals_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.credential_request_dismissals
    ADD CONSTRAINT credential_request_dismissals_pkey PRIMARY KEY (record_id);


--
-- Name: credential_request_events credential_request_events_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.credential_request_events
    ADD CONSTRAINT credential_request_events_pkey PRIMARY KEY (id);


--
-- Name: credential_requests credential_requests_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.credential_requests
    ADD CONSTRAINT credential_requests_pkey PRIMARY KEY (id);


--
-- Name: enrollments enrollments_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.enrollments
    ADD CONSTRAINT enrollments_pkey PRIMARY KEY (id);


--
-- Name: grants grants_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.grants
    ADD CONSTRAINT grants_pkey PRIMARY KEY (id);


--
-- Name: launcher_credentials launcher_credentials_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.launcher_credentials
    ADD CONSTRAINT launcher_credentials_pkey PRIMARY KEY (id);


--
-- Name: nats_cutover nats_cutover_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.nats_cutover
    ADD CONSTRAINT nats_cutover_pkey PRIMARY KEY (family);


--
-- Name: nats_hold_log nats_hold_log_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.nats_hold_log
    ADD CONSTRAINT nats_hold_log_pkey PRIMARY KEY (gen);


--
-- Name: nats_hold nats_hold_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.nats_hold
    ADD CONSTRAINT nats_hold_pkey PRIMARY KEY (id);


--
-- Name: nats_hold_record_deletes nats_hold_record_deletes_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.nats_hold_record_deletes
    ADD CONSTRAINT nats_hold_record_deletes_pkey PRIMARY KEY (hold_id, kind, key);


--
-- Name: nats_hold_records nats_hold_records_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.nats_hold_records
    ADD CONSTRAINT nats_hold_records_pkey PRIMARY KEY (hold_id, kind, key);


--
-- Name: oauth_access_tokens oauth_access_tokens_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_access_tokens
    ADD CONSTRAINT oauth_access_tokens_pkey PRIMARY KEY (signature);


--
-- Name: oauth_device_codes oauth_device_codes_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_device_codes
    ADD CONSTRAINT oauth_device_codes_pkey PRIMARY KEY (signature);


--
-- Name: oauth_device_codes oauth_device_codes_user_code_signature_key; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_device_codes
    ADD CONSTRAINT oauth_device_codes_user_code_signature_key UNIQUE (user_code_signature);


--
-- Name: oauth_dpop_nonces oauth_dpop_nonces_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_dpop_nonces
    ADD CONSTRAINT oauth_dpop_nonces_pkey PRIMARY KEY (nonce);


--
-- Name: oauth_dpop_proofs oauth_dpop_proofs_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_dpop_proofs
    ADD CONSTRAINT oauth_dpop_proofs_pkey PRIMARY KEY (jti, htu);


--
-- Name: oauth_exchange_jtis oauth_exchange_jtis_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_exchange_jtis
    ADD CONSTRAINT oauth_exchange_jtis_pkey PRIMARY KEY (jti);


--
-- Name: oauth_narrowed_access_tokens oauth_narrowed_access_tokens_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_narrowed_access_tokens
    ADD CONSTRAINT oauth_narrowed_access_tokens_pkey PRIMARY KEY (signature);


--
-- Name: oauth_pod_sessions oauth_pod_sessions_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_pod_sessions
    ADD CONSTRAINT oauth_pod_sessions_pkey PRIMARY KEY (pod_uid, session);


--
-- Name: oauth_provider_secret oauth_provider_secret_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_provider_secret
    ADD CONSTRAINT oauth_provider_secret_pkey PRIMARY KEY (id);


--
-- Name: oauth_refresh_tokens oauth_refresh_tokens_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_refresh_tokens
    ADD CONSTRAINT oauth_refresh_tokens_pkey PRIMARY KEY (signature);


--
-- Name: oauth_session_bindings oauth_session_bindings_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_session_bindings
    ADD CONSTRAINT oauth_session_bindings_pkey PRIMARY KEY (session);


--
-- Name: person_member_kind person_member_kind_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.person_member_kind
    ADD CONSTRAINT person_member_kind_pkey PRIMARY KEY (person);


--
-- Name: person_replacement_generations person_replacement_generations_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.person_replacement_generations
    ADD CONSTRAINT person_replacement_generations_pkey PRIMARY KEY (person);


--
-- Name: person_signin_approve_requests person_signin_approve_requests_code_key; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.person_signin_approve_requests
    ADD CONSTRAINT person_signin_approve_requests_code_key UNIQUE (code);


--
-- Name: person_signin_approve_requests person_signin_approve_requests_person_thumbprint_key; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.person_signin_approve_requests
    ADD CONSTRAINT person_signin_approve_requests_person_thumbprint_key UNIQUE (person, thumbprint);


--
-- Name: person_signin_approve_requests person_signin_approve_requests_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.person_signin_approve_requests
    ADD CONSTRAINT person_signin_approve_requests_pkey PRIMARY KEY (id);


--
-- Name: person_signins person_signins_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.person_signins
    ADD CONSTRAINT person_signins_pkey PRIMARY KEY (id);


--
-- Name: person_standing person_standing_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.person_standing
    ADD CONSTRAINT person_standing_pkey PRIMARY KEY (person);


--
-- Name: pod_session_registrars pod_session_registrars_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.pod_session_registrars
    ADD CONSTRAINT pod_session_registrars_pkey PRIMARY KEY (session_name);


--
-- Name: project_standing project_standing_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.project_standing
    ADD CONSTRAINT project_standing_pkey PRIMARY KEY (project, person);


--
-- Name: proof_jtis proof_jtis_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.proof_jtis
    ADD CONSTRAINT proof_jtis_pkey PRIMARY KEY (jti);


--
-- Name: replaced_person_subjects replaced_person_subjects_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.replaced_person_subjects
    ADD CONSTRAINT replaced_person_subjects_pkey PRIMARY KEY (person, issuer, subject);


--
-- Name: request_secrets request_secrets_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.request_secrets
    ADD CONSTRAINT request_secrets_pkey PRIMARY KEY (request_id, name);


--
-- Name: requests requests_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.requests
    ADD CONSTRAINT requests_pkey PRIMARY KEY (id);


--
-- Name: result_grants result_grants_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.result_grants
    ADD CONSTRAINT result_grants_pkey PRIMARY KEY (id);


--
-- Name: result_grants result_grants_placeholder_sha256_key; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.result_grants
    ADD CONSTRAINT result_grants_placeholder_sha256_key UNIQUE (placeholder_sha256);


--
-- Name: signin_status signin_status_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.signin_status
    ADD CONSTRAINT signin_status_pkey PRIMARY KEY (only_row);


--
-- Name: withheld_secrets withheld_secrets_pkey; Type: CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.withheld_secrets
    ADD CONSTRAINT withheld_secrets_pkey PRIMARY KEY (enrollment_id, name);


--
-- Name: approve_grants_credential; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX approve_grants_credential ON public.approve_grants USING btree (credential_id);


--
-- Name: approve_grants_expires; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX approve_grants_expires ON public.approve_grants USING btree (expires_at);


--
-- Name: audit_request; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX audit_request ON public.audit USING btree (request_id);


--
-- Name: broker_serving_latest; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX broker_serving_latest ON public.broker_serving USING btree (last_serving_at DESC);


--
-- Name: browser_sessions_expires; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX browser_sessions_expires ON public.browser_sessions USING btree (expires_at);


--
-- Name: credential_request_decision; Type: INDEX; Schema: public; Owner: postgres
--

CREATE UNIQUE INDEX credential_request_decision ON public.credential_request_events USING btree (record_id) WHERE (event = ANY (ARRAY['approved'::text, 'denied'::text, 'expired'::text, 'cancelled'::text]));


--
-- Name: credential_requests_approver; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX credential_requests_approver ON public.credential_requests USING btree (approver);


--
-- Name: enrollments_carry; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX enrollments_carry ON public.enrollments USING btree (carry_principal, session_id);


--
-- Name: enrollments_claim_owner_dormant; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX enrollments_claim_owner_dormant ON public.enrollments USING btree (owner) WHERE ((owner ~~ 'claim:%'::text) AND (dormant_since IS NOT NULL));


--
-- Name: enrollments_claim_owner_live; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX enrollments_claim_owner_live ON public.enrollments USING btree (owner) WHERE ((owner ~~ 'claim:%'::text) AND (revoked_at IS NULL));


--
-- Name: enrollments_dormant; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX enrollments_dormant ON public.enrollments USING btree (dormant_since) WHERE (dormant_since IS NOT NULL);


--
-- Name: enrollments_live_runtime_slot; Type: INDEX; Schema: public; Owner: postgres
--

CREATE UNIQUE INDEX enrollments_live_runtime_slot ON public.enrollments USING btree (launcher_credential_id, runtime_id, slot) WHERE (revoked_at IS NULL);


--
-- Name: enrollments_pod_token_renewed; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX enrollments_pod_token_renewed ON public.enrollments USING btree (runtime_id) WHERE ((kind = 'pod'::text) AND (pod_token_renewed_at IS NOT NULL));


--
-- Name: grants_enrollment; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX grants_enrollment ON public.grants USING btree (enrollment_id);


--
-- Name: grants_enrollment_live; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX grants_enrollment_live ON public.grants USING btree (enrollment_id) WHERE (revoked_at IS NULL);


--
-- Name: grants_enrollment_live_expiry; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX grants_enrollment_live_expiry ON public.grants USING btree (enrollment_id, COALESCE(expires_at, 'infinity'::timestamp with time zone)) WHERE (revoked_at IS NULL);


--
-- Name: grants_live_expiry; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX grants_live_expiry ON public.grants USING btree (expires_at) WHERE (revoked_at IS NULL);


--
-- Name: grants_request; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX grants_request ON public.grants USING btree (request_id) WHERE (revoked_at IS NULL);


--
-- Name: launcher_credentials_live_account_login; Type: INDEX; Schema: public; Owner: postgres
--

CREATE UNIQUE INDEX launcher_credentials_live_account_login ON public.launcher_credentials USING btree (subject) WHERE ((subject IS NOT NULL) AND (pod_uid IS NULL) AND (revoked_at IS NULL));


--
-- Name: launcher_credentials_live_key; Type: INDEX; Schema: public; Owner: postgres
--

CREATE UNIQUE INDEX launcher_credentials_live_key ON public.launcher_credentials USING btree (key_thumbprint) WHERE (revoked_at IS NULL);


--
-- Name: launcher_credentials_live_pod_login; Type: INDEX; Schema: public; Owner: postgres
--

CREATE UNIQUE INDEX launcher_credentials_live_pod_login ON public.launcher_credentials USING btree (subject, pod_uid) WHERE ((subject IS NOT NULL) AND (pod_uid IS NOT NULL) AND (revoked_at IS NULL));


--
-- Name: launcher_credentials_live_subject; Type: INDEX; Schema: public; Owner: postgres
--

CREATE UNIQUE INDEX launcher_credentials_live_subject ON public.launcher_credentials USING btree (subject) WHERE ((subject IS NOT NULL) AND (revoked_at IS NULL));


--
-- Name: oauth_access_tokens_expires; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_access_tokens_expires ON public.oauth_access_tokens USING btree (expires_at);


--
-- Name: oauth_access_tokens_read_key; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_access_tokens_read_key ON public.oauth_access_tokens USING btree (((request #>> '{session,jwk_thumbprint}'::text[]))) WHERE (active AND ((request #>> '{session,extra,project_scope}'::text[]) = 'none'::text));


--
-- Name: oauth_access_tokens_request; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_access_tokens_request ON public.oauth_access_tokens USING btree (request_id);


--
-- Name: oauth_device_codes_expires; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_device_codes_expires ON public.oauth_device_codes USING btree (expires_at);


--
-- Name: oauth_dpop_nonces_expires; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_dpop_nonces_expires ON public.oauth_dpop_nonces USING btree (expires_at);


--
-- Name: oauth_dpop_proofs_expires; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_dpop_proofs_expires ON public.oauth_dpop_proofs USING btree (expires_at);


--
-- Name: oauth_exchange_jtis_expires; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_exchange_jtis_expires ON public.oauth_exchange_jtis USING btree (expires_at);


--
-- Name: oauth_narrowed_access_tokens_credential; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_narrowed_access_tokens_credential ON public.oauth_narrowed_access_tokens USING btree (credential_id);


--
-- Name: oauth_narrowed_access_tokens_expires; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_narrowed_access_tokens_expires ON public.oauth_narrowed_access_tokens USING btree (expires_at);


--
-- Name: oauth_narrowed_access_tokens_key; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_narrowed_access_tokens_key ON public.oauth_narrowed_access_tokens USING btree (jwk_thumbprint) WHERE active;


--
-- Name: oauth_narrowed_access_tokens_request; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_narrowed_access_tokens_request ON public.oauth_narrowed_access_tokens USING btree (request_id);


--
-- Name: oauth_pod_sessions_expires; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_pod_sessions_expires ON public.oauth_pod_sessions USING btree (expires_at);


--
-- Name: oauth_pod_sessions_session; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_pod_sessions_session ON public.oauth_pod_sessions USING btree (session);


--
-- Name: oauth_refresh_tokens_credential; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_refresh_tokens_credential ON public.oauth_refresh_tokens USING btree (credential_id) WHERE active;


--
-- Name: oauth_refresh_tokens_request; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_refresh_tokens_request ON public.oauth_refresh_tokens USING btree (request_id);


--
-- Name: oauth_refresh_tokens_sweep; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_refresh_tokens_sweep ON public.oauth_refresh_tokens USING btree (expires_at, signature);


--
-- Name: oauth_session_bindings_expires; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX oauth_session_bindings_expires ON public.oauth_session_bindings USING btree (expires_at);


--
-- Name: person_signins_key; Type: INDEX; Schema: public; Owner: postgres
--

CREATE UNIQUE INDEX person_signins_key ON public.person_signins USING btree (person, thumbprint);


--
-- Name: person_signins_person; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX person_signins_person ON public.person_signins USING btree (person, created_at DESC);


--
-- Name: project_standing_missing; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX project_standing_missing ON public.project_standing USING btree (asked_at, project) WHERE ((person = ''::text) AND (visibility IS NULL));


--
-- Name: proof_jtis_expiry; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX proof_jtis_expiry ON public.proof_jtis USING btree (expires_at);


--
-- Name: requests_enrollment; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX requests_enrollment ON public.requests USING btree (enrollment_id);


--
-- Name: requests_pending; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX requests_pending ON public.requests USING btree (state) WHERE (state = 'pending'::text);


--
-- Name: requests_record; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX requests_record ON public.requests USING btree (record_id);


--
-- Name: result_grants_expires; Type: INDEX; Schema: public; Owner: postgres
--

CREATE INDEX result_grants_expires ON public.result_grants USING btree (expires_at);


--
-- Name: audit audit_append_only; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER audit_append_only BEFORE DELETE OR UPDATE OR TRUNCATE ON public.audit FOR EACH STATEMENT EXECUTE FUNCTION public.refuse_audit_change();


--
-- Name: browser_sessions browser_sessions_account_unchanged; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER browser_sessions_account_unchanged BEFORE UPDATE OF issuer, subject, created_at ON public.browser_sessions FOR EACH ROW WHEN (((old.issuer IS DISTINCT FROM new.issuer) OR (old.subject IS DISTINCT FROM new.subject) OR (old.created_at IS DISTINCT FROM new.created_at))) EXECUTE FUNCTION public.refuse_recorded_account_change();


--
-- Name: credential_requests credential_requests_no_update; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER credential_requests_no_update BEFORE DELETE OR UPDATE ON public.credential_requests FOR EACH ROW EXECUTE FUNCTION public.credential_requests_refuse_update();


--
-- Name: launcher_credentials launcher_credentials_approver_unchanged; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER launcher_credentials_approver_unchanged BEFORE UPDATE OF approver_issuer, approver_subject, created_at ON public.launcher_credentials FOR EACH ROW WHEN (((old.approver_issuer IS DISTINCT FROM new.approver_issuer) OR (old.approver_subject IS DISTINCT FROM new.approver_subject) OR (old.created_at IS DISTINCT FROM new.created_at))) EXECUTE FUNCTION public.refuse_recorded_account_change();


--
-- Name: launcher_credentials launcher_credentials_dispatch_scopes_unchanged; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER launcher_credentials_dispatch_scopes_unchanged BEFORE UPDATE OF dispatch_scopes ON public.launcher_credentials FOR EACH ROW WHEN ((old.dispatch_scopes IS DISTINCT FROM new.dispatch_scopes)) EXECUTE FUNCTION public.refuse_dispatch_scopes_change();


--
-- Name: oauth_access_tokens oauth_access_tokens_account_unchanged; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER oauth_access_tokens_account_unchanged BEFORE UPDATE OF request ON public.oauth_access_tokens FOR EACH ROW WHEN ((((old.request #>> '{session,extra,account_issuer}'::text[]) IS DISTINCT FROM (new.request #>> '{session,extra,account_issuer}'::text[])) OR ((old.request #>> '{session,extra,account_subject}'::text[]) IS DISTINCT FROM (new.request #>> '{session,extra,account_subject}'::text[])) OR ((old.request #>> '{session,extra,credential_created_at}'::text[]) IS DISTINCT FROM (new.request #>> '{session,extra,credential_created_at}'::text[])))) EXECUTE FUNCTION public.refuse_recorded_account_change();


--
-- Name: oauth_refresh_tokens oauth_refresh_tokens_account_unchanged; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER oauth_refresh_tokens_account_unchanged BEFORE UPDATE OF request ON public.oauth_refresh_tokens FOR EACH ROW WHEN ((((old.request #>> '{session,extra,account_issuer}'::text[]) IS DISTINCT FROM (new.request #>> '{session,extra,account_issuer}'::text[])) OR ((old.request #>> '{session,extra,account_subject}'::text[]) IS DISTINCT FROM (new.request #>> '{session,extra,account_subject}'::text[])) OR ((old.request #>> '{session,extra,credential_created_at}'::text[]) IS DISTINCT FROM (new.request #>> '{session,extra,credential_created_at}'::text[])))) EXECUTE FUNCTION public.refuse_recorded_account_change();


--
-- Name: person_replacement_generations person_replacement_generations_guarded; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER person_replacement_generations_guarded BEFORE DELETE OR UPDATE ON public.person_replacement_generations FOR EACH ROW EXECUTE FUNCTION public.guard_person_replacement_generations();


--
-- Name: person_replacement_generations person_replacement_generations_not_truncated; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER person_replacement_generations_not_truncated BEFORE TRUNCATE ON public.person_replacement_generations FOR EACH STATEMENT EXECUTE FUNCTION public.guard_person_replacement_generations();


--
-- Name: person_signin_approve_requests person_signin_approve_requests_guard; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER person_signin_approve_requests_guard BEFORE INSERT OR UPDATE ON public.person_signin_approve_requests FOR EACH ROW EXECUTE FUNCTION public.guard_person_signin_approve_request();


--
-- Name: person_signins person_signins_account_unchanged; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER person_signins_account_unchanged BEFORE UPDATE OF issuer, subject, created_at ON public.person_signins FOR EACH ROW WHEN (((old.issuer IS DISTINCT FROM new.issuer) OR (old.subject IS DISTINCT FROM new.subject) OR (old.created_at IS DISTINCT FROM new.created_at))) EXECUTE FUNCTION public.refuse_recorded_account_change();


--
-- Name: person_signins person_signins_approve_insert_guard; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER person_signins_approve_insert_guard BEFORE INSERT ON public.person_signins FOR EACH ROW WHEN (new.approve) EXECUTE FUNCTION public.guard_person_signin_approve();


--
-- Name: person_signins person_signins_approve_update_guard; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER person_signins_approve_update_guard BEFORE UPDATE OF approve ON public.person_signins FOR EACH ROW WHEN ((old.approve IS DISTINCT FROM new.approve)) EXECUTE FUNCTION public.guard_person_signin_approve();


--
-- Name: replaced_person_subjects replaced_person_subjects_guarded; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER replaced_person_subjects_guarded BEFORE DELETE OR UPDATE ON public.replaced_person_subjects FOR EACH ROW EXECUTE FUNCTION public.guard_replaced_person_subjects();


--
-- Name: replaced_person_subjects replaced_person_subjects_not_truncated; Type: TRIGGER; Schema: public; Owner: postgres
--

CREATE TRIGGER replaced_person_subjects_not_truncated BEFORE TRUNCATE ON public.replaced_person_subjects FOR EACH STATEMENT EXECUTE FUNCTION public.guard_replaced_person_subjects();


--
-- Name: airlock_placeholders airlock_placeholders_grant_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.airlock_placeholders
    ADD CONSTRAINT airlock_placeholders_grant_id_fkey FOREIGN KEY (grant_id) REFERENCES public.grants(id) ON DELETE CASCADE;


--
-- Name: approve_grants approve_grants_credential_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.approve_grants
    ADD CONSTRAINT approve_grants_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES public.launcher_credentials(id) ON DELETE CASCADE;


--
-- Name: credential_request_dismissals credential_request_dismissals_record_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.credential_request_dismissals
    ADD CONSTRAINT credential_request_dismissals_record_id_fkey FOREIGN KEY (record_id) REFERENCES public.credential_requests(id);


--
-- Name: credential_request_events credential_request_events_record_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.credential_request_events
    ADD CONSTRAINT credential_request_events_record_id_fkey FOREIGN KEY (record_id) REFERENCES public.credential_requests(id);


--
-- Name: credential_requests credential_requests_enrollment_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.credential_requests
    ADD CONSTRAINT credential_requests_enrollment_id_fkey FOREIGN KEY (enrollment_id) REFERENCES public.enrollments(id);


--
-- Name: enrollments enrollments_launcher_credential_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.enrollments
    ADD CONSTRAINT enrollments_launcher_credential_id_fkey FOREIGN KEY (launcher_credential_id) REFERENCES public.launcher_credentials(id);


--
-- Name: grants grants_enrollment_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.grants
    ADD CONSTRAINT grants_enrollment_id_fkey FOREIGN KEY (enrollment_id) REFERENCES public.enrollments(id);


--
-- Name: grants grants_request_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.grants
    ADD CONSTRAINT grants_request_id_fkey FOREIGN KEY (request_id) REFERENCES public.requests(id);


--
-- Name: launcher_credentials launcher_credentials_record_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.launcher_credentials
    ADD CONSTRAINT launcher_credentials_record_id_fkey FOREIGN KEY (record_id) REFERENCES public.credential_requests(id);


--
-- Name: oauth_access_tokens oauth_access_tokens_credential_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_access_tokens
    ADD CONSTRAINT oauth_access_tokens_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES public.launcher_credentials(id);


--
-- Name: oauth_narrowed_access_tokens oauth_narrowed_access_tokens_credential_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_narrowed_access_tokens
    ADD CONSTRAINT oauth_narrowed_access_tokens_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES public.launcher_credentials(id) ON DELETE CASCADE;


--
-- Name: oauth_refresh_tokens oauth_refresh_tokens_credential_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.oauth_refresh_tokens
    ADD CONSTRAINT oauth_refresh_tokens_credential_id_fkey FOREIGN KEY (credential_id) REFERENCES public.launcher_credentials(id);


--
-- Name: person_signin_approve_requests person_signin_approve_requests_person_thumbprint_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.person_signin_approve_requests
    ADD CONSTRAINT person_signin_approve_requests_person_thumbprint_fkey FOREIGN KEY (person, thumbprint) REFERENCES public.person_signins(person, thumbprint) ON DELETE CASCADE;


--
-- Name: request_secrets request_secrets_request_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.request_secrets
    ADD CONSTRAINT request_secrets_request_id_fkey FOREIGN KEY (request_id) REFERENCES public.requests(id);


--
-- Name: requests requests_enrollment_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.requests
    ADD CONSTRAINT requests_enrollment_id_fkey FOREIGN KEY (enrollment_id) REFERENCES public.enrollments(id);


--
-- Name: requests requests_record_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.requests
    ADD CONSTRAINT requests_record_id_fkey FOREIGN KEY (record_id) REFERENCES public.credential_requests(id);


--
-- Name: withheld_secrets withheld_secrets_enrollment_id_fkey; Type: FK CONSTRAINT; Schema: public; Owner: postgres
--

ALTER TABLE ONLY public.withheld_secrets
    ADD CONSTRAINT withheld_secrets_enrollment_id_fkey FOREIGN KEY (enrollment_id) REFERENCES public.enrollments(id);


--
-- PostgreSQL database dump complete
--


