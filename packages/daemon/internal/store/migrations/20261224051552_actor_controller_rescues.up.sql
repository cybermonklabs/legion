CREATE TABLE actor_controller_rescues (
    actor_uid text PRIMARY KEY CHECK (actor_uid <> ''),
    project text NOT NULL CHECK (project <> ''),
    atespace text NOT NULL CHECK (atespace <> ''),
    receipt text NOT NULL CHECK (receipt <> ''),
    recorded_at timestamptz NOT NULL DEFAULT now()
);
