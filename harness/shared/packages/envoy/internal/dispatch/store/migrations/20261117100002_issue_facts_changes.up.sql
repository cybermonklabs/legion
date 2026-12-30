-- 20261117100002_issue_facts_changes.up.sql
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:0fa65c43073a89a4b655d29cfc57d6d055ab5aa6900da12971be57678d5539fd
--
-- issue_facts logs its changes (dispatch://INFRA-2915, dispatch://INFRA-2916, R26), so a write of
-- the stored per-issue Legion facts wakes every view built on them and names the close days it
-- can move (t_old and t_new, below). Its own migration, after the outbox it records into
-- (20261117100001): the transaction holds issue_facts's lock alone, for milliseconds.
--
-- The function records each change in the change log's outbox through
-- delivery_change_log_pending (20261117100001), which takes no lock, so no write of the facts takes
-- the change log's lock (6900, 0100); the pending row's notification on 'delivery_changes' goes
-- out at the writer's commit, and a drain moves the row into delivery_changes
-- (delivery.DrainPending).
--
-- delivery_changes keeps two columns for a name, repo and ref. repo holds the project key here and
-- ref holds the issue key, because a Legion fact belongs to a project and an issue rather than to
-- a repository. A reader of an issue_facts row therefore reads a project out of repo, which is
-- true of no delivery kind.
--
-- t_old and t_new name the days that count the issue: a Legion eval's day counts an issue on its
-- close day alone (the <Measure>Day builders of legion/metrics), so the days a change of its facts
-- can move are its close day before the change and its close day after it, and no day of its
-- work. t_old is the row's closed_at before the change and t_new its closed_at after it, each null
-- where the issue was open (or had no row) before, or is open (or has no row) after:
--   an insert carries null and the new row's closed_at,
--   a delete carries the old row's closed_at and null,
--   an update carries the old row's closed_at and the new row's,
-- so an open issue's change carries null in both and names no day, though it is logged all the
-- same, since the Legion board serves every open issue's row (legionfacts.ReadOpen). No reader used
-- the two days at this release, which stored no day rows.
--
-- An update that moves the row's repo also logs an issue_filings change for the issue's filing, if
-- it has one, naming its filing day before and after, as that table's own trigger logs a change of
-- the filing (20261117100019). It was written for day rows that cut a filing by the repository
-- its issue resolves to, on the day it was filed, which can be another day than its close day.
-- The function reads issue_filings, which a later
-- migration creates (20261117100007); a plpgsql body names a table only when it runs, and no row
-- of issue_facts is written before that migration.
--
-- As the delivery tables' triggers do, it writes no change row when nothing a reader cares about
-- moved: updated_at is ignored, so a write that moved a row's time alone logs nothing.
--
-- One function and one trigger, reading and rewriting no row.
--
-- `issue_facts_changed` logs one pending `issue_facts` change per changed row; a repository change
-- can also log the filing change described above.
--
-- The migrations that create `issue_facts` and `issue_filings` are additive, as are their triggers.
-- `20261117100001_delivery_changes_pending` drops and adds the `delivery_changes` check `not
-- valid`: no row is scanned, and `ACCESS EXCLUSIVE` covers only the catalog change. The previous
-- release neither reads nor writes the new tables and writes only the kinds the old check admitted.
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:6ec52bfff46f49edca4828994bc6bdd1eda10d673772adf4d75c897dddd807a7
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:25e821abbd14f03f150712120f06716c7c45b4bfc85583fc89c5ce44ee14fc32
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:36c02f3182f5f48dca91e71c243e6182d4276cf5f45d94f5740b82ccf813a57c
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:c711e03abf55c7457238ec6311f87ff88368c8ffc738c8ad662528f4942bb896
-- replaces: 20261117100002_issue_facts_changes.up.sql sha256:8cf39bc2ea0e138fc919693a7585b3d8de78b485cc30ae8afce858b1a1a8e2c2
create function issue_facts_changed() returns trigger language plpgsql as $$
declare
  ignored constant text[] := array['updated_at'];
begin
  if tg_op = 'INSERT' then
    perform delivery_change_log_pending('issue_facts', null, new.project_key, new.issue_key, null, new.closed_at);
  elsif tg_op = 'DELETE' then
    perform delivery_change_log_pending('issue_facts', null, old.project_key, old.issue_key, old.closed_at, null);
  elsif (to_jsonb(old) - ignored) is distinct from (to_jsonb(new) - ignored) then
    perform delivery_change_log_pending('issue_facts', null, new.project_key, new.issue_key, old.closed_at, new.closed_at);
    if old.repo is distinct from new.repo then
      perform delivery_change_log_pending('issue_filings', null, filing.project_key, filing.issue_key, filing.filed_at, filing.filed_at)
      from issue_filings filing where filing.issue_key = new.issue_key;
    end if;
  end if;
  return null;
end $$;

create trigger issue_facts_changed after insert or update or delete on issue_facts
  for each row execute function issue_facts_changed();
