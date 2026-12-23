-- 20261214012351_intake_failures_gone.up.sql — a give-up of a kept review GitHub reports gone,
-- and the stream each give-up's message was stored on (dispatch://INFRA-9065, task U1).
--
-- A review of a pull request the daemon does not record yet is kept (20261213141837_kept_pull_request_facts),
-- and the recording reads its body and its author's permission before it applies it. Where GitHub
-- answers either read 404 or 410, the review is gone: the recorder gives it up in its own
-- transaction, as an intake_failures row whose give_up_reason is 'gone', holding the message the
-- kept row holds, and records the pull request (intake's replayRecorded, record's
-- GiveUpGoneKeptReview). The row is an ordinary give-up: the state counts and lists it, and the
-- operator's or the controller's replay or discard takes it. intake_failures_give_up_reason admits
-- the sixth reason.
--
-- stream_created is the creation time of the stream that stored the message, the first part of its
-- stream position (intake's StreamPoint), written with each new record. A replay of a record from
-- an earlier stream keeps that stream's time, so a fact it keeps or records orders against the
-- facts kept on that stream as their stream order says. A record written before this migration,
-- or by a consumer that read no stream, holds null, and its replay orders as before: before every
-- message of the current stream where it was stored before that stream was made, else on it.
--
-- Run the way back with every daemon sharing the database stopped. The give-ups of gone reviews
-- are deleted, as a release before this one drops such a review, and the check admits the five
-- reasons it admitted before; the release before reads no stream_created.
--
-- begin;
-- delete from intake_failures where give_up_reason = 'gone';
-- alter table intake_failures drop constraint intake_failures_give_up_reason;
-- alter table intake_failures add constraint intake_failures_give_up_reason check (
--   (given_up_at is null and give_up_reason is null)
--   or (given_up_at is not null and give_up_reason is not null
--     and give_up_reason in ('bound', 'did not end', 'retention', 'undecodable', 'consumer moved past')));
-- alter table intake_failures drop column if exists stream_created;
-- delete from schema_version where version = 20261214012351;
-- commit;
alter table intake_failures drop constraint intake_failures_give_up_reason;
alter table intake_failures add constraint intake_failures_give_up_reason check (
  (given_up_at is null and give_up_reason is null)
  or (given_up_at is not null and give_up_reason is not null
    and give_up_reason in ('bound', 'did not end', 'retention', 'undecodable', 'consumer moved past', 'gone')));
alter table intake_failures add column stream_created timestamptz;
