-- 20261111212544_claim_failure_cause.up.sql — the one word for what failed a claim, beside the
-- sentence the daemon already keeps, and the cause of the episode a relaunch is under way for
-- (INFRA-3083).
--
-- claims.failure_cause is supervise.Claim.FailureCause and claims.failed_at is
-- supervise.Claim.FailedAt: the cause the site that failed the claim chose (supervise's fail) and
-- the moment it did. One sentence covers four different events today, so a reader of the sentence
-- alone cannot tell a dead process from an agent that never came up; the word is chosen by the
-- site rather than read back out of the sentence, and it is persisted so an agent reading the
-- claim after a daemon restart reads what the daemon that failed it chose. claims.pending_cause is
-- supervise.Claim.PendingCause: what failed the process whose relaunch is under way, which a
-- launch the runtime then refuses fails under, so a claim that died and whose relaunch was refused
-- reads died rather than launch_refused. Both of the first two are cleared where the sentence is,
-- by the launch that runs the claim again, and the third by the agent that comes up.
--
-- The backfill reads the sentences this release's predecessors wrote, and only those three that
-- name one event each:
--
--   'prompt retirements ran out'                                   -> prompt_retires_exhausted
--   'a provider error that cannot clear ended this claim''s turn: ' -> provider_error
--   'launch failures ran out: <the runtime's refusal>'              -> launch_refused
--
-- Each is matched on its whole leading sentence and not on a prefix of it, because two of them
-- begin alike: the colon-and-space form of the launch sentence is written by launchNow alone, over
-- a launch the runtime refused, while the bare 'launch failures ran out' is written by four
-- different events under one sentence (supervise's relaunchAfterFailure) and says which of them
-- nowhere. That bare sentence takes `unrecorded`, and so does 'deaths with work outstanding ran
-- out': it names one site, but a backfilled row may say only what the stored sentence proves of
-- the build that wrote it, and nothing distinguishes a row an older build wrote under that
-- sentence from one this release would. `unrecorded` over rows the daemon has no fact for is what
-- 0038_claim_suspended_by.up.sql does with 'unknown'.
--
-- failed_at is left null for a backfilled row: the release this upgrades from recorded the moment
-- nowhere, and a null reads as absent where an invented time would read as evidence. What is
-- served for such a claim omits the time rather than naming one.
--
-- Every claim that holds a sentence is backfilled, whatever state it stands in, and a claim that
-- holds none takes the empty default. The sentence is what the record keeps and what the served
-- member is keyed on, and a claim leaves 'failed' with its sentence standing: an operator who
-- stops a claim that already failed retires it, and that row would otherwise hold the evidence
-- and serve nothing. Only the launch that runs a claim again clears the sentence, and such a
-- claim holds none here to read.
--
-- pending_cause is empty for every row the table already holds, and nothing backfills it: the
-- release this upgrades from kept the cause of a relaunch under way in memory alone, and empty is
-- exactly what that release's own restart read. A launch the runtime refuses over such a claim
-- fails it under launch_refused, as it would have without this column.
--
-- Rolling the image back needs no restore of the schema: store's claims.go is the only reader and
-- writer of these three columns, and the release before it names them in no statement, so its
-- upserts leave whatever the columns last held and a daemon rolled forward again reads the cause
-- back. Two things do not survive the round trip, and an operator rolling back should expect
-- them. The older daemon clears `failure` at every launch and leaves `failure_cause` and
-- `failed_at` where they stand, so a claim it relaunched, or failed again under its own
-- sentence, holds a cause from one failure beside the sentence and the moment of another; the
-- served record is keyed on the cause and the sentence together (api.FailureViewOf), which drops
-- the first of those two states and cannot tell the second from an ordinary failure. And an
-- unfinished `held` or `worker-died` outbox row that carries `failure`, or an escalated `held`
-- row that carries `escalation`, is a payload the older daemon's decoder refuses outright
-- (record.DecodeOutboxPayload, DisallowUnknownFields, which refuses any key it does not know): its
-- outbox calls no notice row's failure permanent, so the row is retried on its backoff, logged
-- `outbox row failed` each time, and the architect and the controller are never told of that
-- hold for as long as that binary runs. Nothing else is held back — notices run in the board
-- lane, which orders no rows behind each other — and a daemon rolled forward decodes and
-- delivers them. So let the outbox drain before rolling back, or expect those notices to sit
-- until the roll forward.
--
-- There is no down file: migrations here are forward-only.
--
-- It carries no way back: rolling the image back needs no restore of the schema.
alter table claims add column failure_cause text not null default '';
alter table claims add column failed_at timestamptz;
alter table claims add column pending_cause text not null default '';

update claims set failure_cause = case
  when failure like 'prompt retirements ran out%' then 'prompt_retires_exhausted'
  when failure like 'a provider error that cannot clear ended this claim''s turn:%' then 'provider_error'
  when failure like 'launch failures ran out: %' then 'launch_refused'
  else 'unrecorded'
end where failure <> '';
