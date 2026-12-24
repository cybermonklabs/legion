CREATE TABLE actor_bootstrap_uses (
    token_hash bytea PRIMARY KEY CHECK (octet_length(token_hash) = 32),
    project text NOT NULL,
    owner_kind text NOT NULL,
    owner_key text NOT NULL,
    actor_uid text NOT NULL CHECK (actor_uid <> ''),
    launcher_generation bigint NOT NULL CHECK (launcher_generation > 0),
    thumbprint text NOT NULL CHECK (thumbprint <> ''),
    binding_id text NOT NULL DEFAULT '',
    state text NOT NULL CHECK (state IN ('consumed', 'registered', 'revoking', 'ended', 'reset')),
    UNIQUE (actor_uid, launcher_generation),
    CHECK (state <> 'registered' OR binding_id <> '')
);

CREATE INDEX actor_bootstrap_pending ON actor_bootstrap_uses (project, owner_kind, owner_key)
    WHERE state IN ('revoking', 'ended');

CREATE TABLE actor_launcher_proofs (
    jti text NOT NULL,
    htu text NOT NULL,
    expires_at timestamptz NOT NULL,
    PRIMARY KEY (jti, htu)
);

CREATE INDEX actor_launcher_proofs_expires_at ON actor_launcher_proofs (expires_at);

CREATE TABLE actor_role_bindings (
    actor_uid text NOT NULL,
    role text NOT NULL,
    launcher_generation bigint NOT NULL CHECK (launcher_generation > 0),
    process_generation bigint NOT NULL CHECK (process_generation > 0),
    binding_generation bigint NOT NULL CHECK (binding_generation > 0),
    session text NOT NULL CHECK (session <> ''),
    binding_id text NOT NULL CHECK (binding_id <> ''),
    thumbprint text NOT NULL CHECK (thumbprint <> ''),
    PRIMARY KEY (actor_uid, role),
    UNIQUE (actor_uid, session)
);
