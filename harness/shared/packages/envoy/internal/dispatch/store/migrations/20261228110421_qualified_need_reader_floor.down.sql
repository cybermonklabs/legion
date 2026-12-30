-- The rollback an operator runs by hand. It removes the floor that refuses the registration of a
-- process below block schema 25 while a stored plan needs another issue, and the fleet read the
-- writers of such needs call. Run it only when no plan needs another issue or no process below
-- block schema 25 can start, and only after every build that calls the fleet read is gone. The
-- drops hold ACCESS EXCLUSIVE on server_processes for their catalog writes alone, which every
-- registration and heartbeat waits behind; under the lock timeout below the script gives up with
-- 55P03, and as it runs as one transaction it can simply be run again. It also takes the
-- migration's version off schema_migrations, so the next boot of any build that carries the
-- migration applies it again.
begin;
set local lock_timeout = '2s';
drop trigger if exists server_processes_qualified_need_reader_floor on public.server_processes;
drop function if exists public.qualified_need_reader_floor();
drop function if exists public.qualified_need_fleet_shares_graph(double precision);
delete from schema_migrations where version = 20261228110421;
commit;
