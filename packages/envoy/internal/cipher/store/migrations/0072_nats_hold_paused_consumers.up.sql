-- packages/envoy/internal/cipher/store/migrations/0072_nats_hold_paused_consumers.up.sql
-- The paused consumers a held row lists for its hold to resume, a JSON array of
-- {"stream", "consumer"} that the row's signature covers (signedrecord.HoldRow), NULL for none.
-- A broker of the release before this one writes neither column: its move of a row that lists any
-- keeps the list under a signature without it, which every reader of this release reads as unknown.
alter table nats_hold add column paused_consumers jsonb;
alter table nats_hold_log add column paused_consumers jsonb;
