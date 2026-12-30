-- replaces: 20261101143201_duty_holds.up.sql sha256:2bb23bad46427383233cbd305612fcfde83e1dd80ae42c50962f75b47a1ccb00
-- replaces: 20261101143201_duty_holds.up.sql sha256:904026f998ef0fba819b48ab8da4f491ccbebf26a120cbdc05c1a885df0a8b8d
-- replaces: 20261101143201_duty_holds.up.sql sha256:f0de2b7809daf504ec0541db32090b20f96af2537b39a5c185d6cbd9fdcb4f2a
create table duty_holds (
    name text primary key,
    holder uuid not null,
    token text not null default '',
    expires_at timestamptz not null
);
