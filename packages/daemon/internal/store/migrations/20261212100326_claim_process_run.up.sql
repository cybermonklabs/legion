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
-- The upgrade gives every claim that has started a process — one with a row of claim_launches,
-- which the claim write that records a launch's process adds — the current run of its issue for
-- its role, so each claim the upgrade finds that ever ran reads as a restart, as every launch did
-- before this release: no resume of an idle-released claim, no relaunch of an unfinished launch
-- and no relaunch after a death goes ahead of the line as a first start. A claim that never started
-- a process keeps 0, and so does a claim whose issue the record does not hold, the project
-- controller's among them. It changes no other column, no outbox kind and no queued row.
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

update claims c set process_run = case
		when c.role = 'architect' and i.key = i.tree and coalesce(i.tree_generation, 0) <> 0 then i.tree_generation
		else i.generation
	end
	from issues i
	where i.key = c.issue and exists (select 1 from claim_launches l where l.claim = c.token);
