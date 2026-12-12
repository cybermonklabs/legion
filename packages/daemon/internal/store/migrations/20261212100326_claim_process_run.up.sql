-- 20261212100326_claim_process_run.up.sql — the newest run of a claim's issue in which the claim ran
-- a process.
--
-- claims.process_run is the newest run of the claim's issue in which the daemon knew a process of
-- the claim alive, and 0 for none (supervise.Claim.ProcessRun). A run is the generation a start of
-- the claim's role serves: the tree's run, issues.tree_generation, for a tree root's architect, and
-- the issue's own generation for every other claim (claim.StartGeneration). The supervisor writes
-- it with the claim (store's upsertClaim), and stamps it in three places, each keeping the larger
-- of the stamp and the run it names: the launch try that starts a process, with the run that
-- start serves (launchTries); the first gone verdict of the process the claim records
-- (markProcessEnded); and the let-go of a process whose end the claim does not record (letGo), the
-- last two with the run read from the record then. Nothing lowers or clears it. The wake pacing
-- reads it: the launch of a claim that records no live process and has run none in its issue's
-- current run is a first start, which waits in the pacing's new queue ahead of every restart and
-- plugin refresh (supervise.WakeQueue).
--
-- The upgrade stamps a claim with its issue's current run for its role where the store records a
-- turn of the claim in that run, and leaves 0 everywhere else. It reads three facts, each naming
-- the issue generation of a turn: claims.serving_generation, the generation of the last confirmed
-- delivery the claim retired; the claim's pending delivery where a turn confirmed it or its process
-- died in a turn of it (pending_task_deliveries.confirmed_at, interrupted), with that delivery's
-- generation; and the entry handshake a turn of its worker confirmed (handshake_confirmed_at), with
-- handshake_generation. Each new run of an issue starts at a generation above every earlier one —
-- a re-admission raises generation before tree_generation takes it, and a next change raises
-- generation alone — so a fact lies in the current run exactly when its generation is at or above
-- the run, for a tree root's architect too. A claim stamped so reads as a restart, as every launch
-- did before this release: no resume of an idle-released claim, no relaunch of an unfinished launch
-- and no relaunch after a death goes ahead of the line as a first start. A claim with no such fact
-- keeps 0, and so does a claim whose issue the record does not hold, the project controller's among
-- them. A claim whose process is alive needs no stamp: the gone verdict or the let-go that ends
-- that process stamps it. One case the store cannot settle: a claim that started a process in the
-- current run which confirmed nothing before it ended or was let go keeps 0, so its next launch is
-- a first start once. No column dates the start of an issue's run, and a row of claim_launches
-- names a launch of the claim, never the run that launch served, so neither tells a start in this
-- run from one in an earlier run. It changes no other column, no outbox kind and no queued row.
--
-- There is no down file. This directory keeps none — migrations here are forward-only — so the way
-- back is the one transaction that closes this header, its last paragraph (migrations.WayBack), run
-- with every daemon of the database stopped and before the earlier image is pinned. The earlier
-- daemon names no process_run, so it boots with the column in place, but it never writes it: left
-- standing, the stamp of a claim whose process that daemon then ran in a later run would stay at
-- the older run, and after the roll-forward the claim's next restart would read as a first start
-- and go ahead of the line. So the way back drops the column and deletes this migration's row, and
-- the roll-forward adds it again with the upgrade's stamps. Each statement runs again with no error.
--
-- begin;
-- alter table claims drop column if exists process_run;
-- delete from schema_version where version = 20261212100326;
-- commit;
alter table claims add column process_run bigint not null default 0;

with runs as (
	select k.token, case
			when k.role = 'architect' and i.key = i.tree and i.tree_generation <> 0 then i.tree_generation
			else i.generation
		end as run
	from claims k join issues i on i.key = k.issue)
update claims c set process_run = r.run
	from runs r
	where r.token = c.token and r.run > 0 and (
		c.serving_generation >= r.run
		or exists (select 1 from pending_task_deliveries d
			where d.claim_token = c.token and (d.confirmed_at is not null or d.interrupted) and d.generation >= r.run)
		or (c.handshake_confirmed_at is not null and c.handshake_generation >= r.run));
