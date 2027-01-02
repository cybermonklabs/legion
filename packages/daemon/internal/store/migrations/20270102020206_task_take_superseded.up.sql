-- It carries no way back: older daemons still see these rows as refused, and
-- dropping the distinction would lose evidence of a settled obsolete Take.
alter table task_take_requests
    add column superseded boolean not null default false,
    add constraint task_take_requests_superseded_check
        check (not superseded or (refused and attempt is null and return_basis is null));
