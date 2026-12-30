-- 20261218072706_intake_consumers.up.sql -- the selection records of the daemon's durable
-- consumers, which a daemon whose legion.yaml says `consumer_names: fresh` reads and writes, and
-- whose cutover marker a daemon on the fixed names (the default) reads at its boot and again after
-- each reconnect of its NATS connection, and writes nothing.
--
-- Each project's daemon has a store of its own in the table, its family daemon/<project>
-- (consumernames.DaemonFamily), and reads and writes only that family's rows:
--   - daemon/<project>/<logical> (consumernames.PGKey), one row per logical name,
--     legion-go-<project>-dispatch, -github, -wake and the hand-off consumer's
--     legion-go-<token>-answers, never deleted: record is the record
--     github.com/sjawhar/envoy/consumernames keeps for it (consumernames.Record as JSON: the physical
--     name selected, the operation in flight, the saved start, the last ack floor read and the
--     retired names);
--   - envoy.sentinel/daemon/<project> (consumernames.PGSentinelKey), the project's sentinel: the
--     cutover marker and the stream identity the operator's convert writes, which a fresh daemon
--     reads before it calls the server at all.
-- revision is what each conditional write compares, 1 at the insert and one more at each update
-- (pgstore.Store, consumernames/pgstore). Several projects' daemons share one database, as the
-- checkpoints of consumer_positions do, and one project's cutover leaves another's daemon as it
-- was. No row is written here: with no sentinel a fresh daemon refuses every consumer call, and a
-- fixed one opens the fixed names.
--
-- A daemon of the release before never reads the table, so it runs beside it unchanged. The way
-- back, the paragraph below, run with every daemon sharing the database stopped, drops the table.
-- A daemon on the fixed names, the default, wrote no row of it, so it loses nothing there; a
-- project whose daemon runs `consumer_names: fresh` loses the record of the name each of its
-- durables reads.
--
-- begin;
-- drop table if exists intake_consumers;
-- delete from schema_version where version = 20261218072706;
-- commit;
create table intake_consumers (
  logical text primary key,
  record jsonb not null,
  revision bigint not null check (revision > 0)
);
