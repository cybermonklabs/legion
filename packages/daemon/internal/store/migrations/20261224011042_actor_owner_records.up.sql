CREATE TABLE actor_owner_records (
    project text NOT NULL CHECK (project <> ''),
    owner_kind text NOT NULL CHECK (owner_kind IN ('issue', 'controller')),
    owner_key text NOT NULL CHECK (owner_key <> ''),
    tree text NOT NULL DEFAULT '',
    atespace text NOT NULL CHECK (atespace <> ''),
    actor_name text NOT NULL CHECK (actor_name <> ''),
    actor_uid text CHECK (actor_uid <> ''),
    intended_state text NOT NULL CHECK (intended_state IN ('running', 'suspended', 'deleted')),
    transition_id text NOT NULL DEFAULT '',
    phase text NOT NULL DEFAULT '',
    recovery_generation bigint NOT NULL CHECK (recovery_generation > 0),
    launcher_generation bigint NOT NULL CHECK (launcher_generation > 0),
    last_activation_allowed bigint NOT NULL DEFAULT 0 CHECK (last_activation_allowed >= 0),
    start_token_hash bytea CHECK (octet_length(start_token_hash) = 32),
    owed_wake boolean NOT NULL DEFAULT false,
    maintenance_operation text CHECK (maintenance_operation <> ''),
    old_execution text NOT NULL DEFAULT '',
    old_worker text NOT NULL DEFAULT '',
    old_node text NOT NULL DEFAULT '',
    old_worker_pod text NOT NULL DEFAULT '',
    old_worker_pod_uid text NOT NULL DEFAULT '',
    old_worker_namespace text NOT NULL DEFAULT '',
    old_node_instance text NOT NULL DEFAULT '',
    recovery_cause text NOT NULL DEFAULT '',
    thawed_at timestamptz,
    recovery_first_failure_at timestamptz,
    recovery_next_attempt_at timestamptz,
    recovery_attempts integer NOT NULL DEFAULT 0 CHECK (recovery_attempts >= 0),
    revision bigint NOT NULL DEFAULT 1,
    PRIMARY KEY (project, owner_kind, owner_key),
    UNIQUE (atespace, actor_name),
    UNIQUE (actor_uid),
    CHECK ((transition_id = '') = (phase = ''))
);

CREATE UNIQUE INDEX actor_owner_start_token_hash ON actor_owner_records (start_token_hash)
    WHERE start_token_hash IS NOT NULL;

CREATE TABLE actor_wake_outcomes (
    actor_uid text NOT NULL,
    activation_uid text NOT NULL,
    woke_at timestamptz NOT NULL DEFAULT now(),
    restart_cause text NOT NULL DEFAULT '',
    PRIMARY KEY (actor_uid, activation_uid)
);

CREATE INDEX actor_wake_outcomes_by_time ON actor_wake_outcomes (woke_at);
