-- 20261207224058_claim_process_lifetime.up.sql — when a claim's process was found gone, and when
-- the launch it is owed was raised.
--
-- claims.process_ended_at is when a report of the runtime first found gone the process the claim
-- records, and claims.process_ended_generation and process_ended_incarnation bind the end to that
-- process's launch. The first verdict of gone the supervisor judges sets them (supervise's judge,
-- markProcessEnded), and a later verdict moves none. Every verdict that finds the process running
-- clears them, a judged report and a recovery read alike (outlivedEnd), and so does the let-go of
-- the process (letGo, supervise.Claim.ProcessEnded). A recovery read that finds the process gone
-- records no end. They are read only beside that launch: a claim recording no locator, or another
-- generation or incarnation, holds no end. The three turn columns beside them are the undo of the
-- turn a decision on that end closed (chargeDeath, endedFromOutside): that turn's start, the end
-- the decision dated it at, and the end it replaced, which a verdict that then finds the process
-- running puts back over that same turn alone.
-- claims.start_owed_since is when the launch the claim is owed was raised (supervise's
-- reserveWake, supervise.Claim.StartOwedSince), kept through every retry and every state of the
-- start that launch makes until its agent's ready, and cleared where that launch ends with no
-- start or the claim stops. The slots reading reads a claim's open turn only while its process has
-- no recorded end, and dates a start on its way by start_owed_since (record.Store.HolderClaims,
-- record.HolderClaimFacts).
-- start_owed_generation binds the queue time to the current launch and advances with every try.
-- A generation an earlier writer moved without these columns reads no queue time from them.
--
-- Every timestamp is null, every generation 0 and the incarnation empty on claims the upgrade finds.
-- No earlier record proves when a
-- process was first found gone (last_death_at is the latest report's moment, and an end from
-- outside the pod or a displacement records none) or when a launch now owed was raised, so the
-- upgrade writes neither: a claim whose process ended before the upgrade reads by its other facts
-- until the restarted daemon's first report of that process marks it, and a launch the restart
-- raises again (the boot's replay of a decided end, a relaunch of an unfinished launch, the next
-- report of a displacement) is dated by that raise. It changes no outbox kind and no queued row.
-- It changes none of the six columns removed by the phase-entry rollback.
--
-- There is no down file. This directory keeps none — migrations here are forward-only — so the way
-- back is the one transaction that closes this header, its last paragraph (migrations.WayBack), run
-- with every daemon of the database stopped and before the earlier image is pinned. The earlier
-- daemon names none of these columns, so it boots with them in place, but it never writes them, and
-- so never clears them either: left standing, an end this release recorded of one process, or a
-- start it dated, would outlive what that release did to the claim meanwhile, and after the
-- roll-forward read a later launch of the claim by an earlier one. So the way back drops the eight
-- columns and deletes this migration's row, and the roll-forward adds them again, empty on every
-- claim. Run this way back before those of older releases, whatever their migration stamps.
-- Each statement runs again with no error.
--
-- begin;
-- alter table claims drop column if exists process_ended_at, drop column if exists process_ended_generation, drop column if exists process_ended_incarnation, drop column if exists process_turn_start, drop column if exists process_turn_closed_at, drop column if exists process_turn_end_before, drop column if exists start_owed_since, drop column if exists start_owed_generation;
-- delete from schema_version where version = 20261207224058;
-- commit;
alter table claims
	add column process_ended_at timestamptz,
	add column process_ended_generation bigint not null default 0,
	add column process_turn_start timestamptz,
	add column process_turn_closed_at timestamptz,
	add column process_turn_end_before timestamptz,
	add column start_owed_since timestamptz,
	add column process_ended_incarnation text not null default '',
	add column start_owed_generation bigint not null default 0;
