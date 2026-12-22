-- When a claim stops (retired, failed or suspended), the hash of its last launch's secret moves
-- from capability_hash to terminal_capability_hash, with the generation it was issued for in
-- terminal_capability_generation. claims/activity, claims/turn-outcome and claims/owed check a
-- refused caller's secret against it, so only that launch's holder learns that the claim stopped
-- (dispatch://INFRA-9152).
--
-- An older daemon neither reads nor writes either column, and its rows get generation 0. A hash it
-- leaves behind is ignored after a roll forward: each launch raises the generation, and a kept hash
-- of another generation, or of generation 0, proves nothing. So the migration carries no way back.
alter table claims
    add column terminal_capability_hash bytea,
    add column terminal_capability_generation bigint not null default 0;
