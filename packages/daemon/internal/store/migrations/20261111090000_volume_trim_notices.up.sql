-- 20261111090000_volume_trim_notices.up.sql — what the daemon has told an issue's architect about
-- the volume its pod's roles share, so it can tell it again without telling it endlessly.
--
-- The cache trimmer in each issue pod's launcher process reports a sweep that ends with the volume
-- still above its low mark, unless the settings stopped it (shimwire.LauncherVolumeReport). A pod
-- that is filling can report at every interval it sweeps in — one a minute by default, and the
-- eleventh interval after a sweep that freed under one point — and nothing else in Legion sees that
-- volume at all, so the daemon's answer is a notice to the issue's architect under bounds: at
-- most three for one trimmer and episode, and at most one an hour for one pod. Those bounds are
-- counted here rather than in the daemon's memory, because a daemon that restarts in the middle
-- of a filling pod's episode would otherwise start the count over and tell that architect three
-- more times, which is exactly the pod already reporting at every sweep (INFRA-2009).
--
-- One row per project, issue, pod uid, trimmer and episode, shaped as pod_holds is
-- (20261102002500_pod_release_records.up.sql): a counted streak rather than a row per report,
-- upserted on the key, with at the newest notice of that line and notices counting them. The
-- trimmer is in the key because it is what the daemon counts a restarted roles container apart
-- by: a new launcher process mints a new identifier, and its first episode is news again rather
-- than the fourth report of the episode before it. The pod uid is in the key for the same reason
-- one level up, so a replaced pod never inherits the counts of the pod it replaced.
--
-- The hour is read off this table too, by the newest row of (project, issue, pod_uid) whatever
-- trimmer or episode it names, which is what makes the hour the pod's and not the episode's.
-- pod_volume_notices_pod_at serves that read; the unique index serves the count.
--
-- No path of the daemon deletes a row here, and none deletes a pod_holds row either: a tree's
-- close takes neither table's rows with it. The one statement that deletes rows of this table
-- is this migration's way back, the statement that closes this header (migrations.WayBack), which
-- deletes every row of each pod whose queued volume-near-full notice it deletes. A row is one line
-- of counters per pod, trimmer and episode of a project that ever filled a volume, so the table
-- grows with those and not with the reports, which is the cost this shape was chosen for; what it
-- buys is the account of what an architect was told, which the issue's production check reads
-- beside the daemon's log lines.
--
-- A daemon of a release before this one decodes an outbox payload strictly and knows neither the
-- notice kind volume-near-full nor its member volume, so a queued row of it can never be decoded,
-- and it fails every read of the project's state. The way back runs with the daemon stopped, before
-- that image is pinned. psql answers DELETE with the number of count rows the statement deleted,
-- not the number of notices.
-- The trimmer itself needs no statement either: runtime.kubernetes.volume_trim is a key an earlier
-- loader refuses by name, so take the block out of legion.yaml before pinning that image, and a pod
-- of the earlier release's own worker image runs no trimmer at all. The runbook is
-- docs/kubernetes/the-ways-back-a-rollback-runs.md. The way back runs at the runbook's step 5, with
-- every daemon stopped. The key comes out of legion.yaml at the runbook's step 6, before its step 7
-- pins the earlier image. This migration asks for nothing before the runbook's step 2 stops the
-- daemons, and nothing after its step 7 has started the earlier daemons.
--
-- The second half of the way back, the delete of pod_volume_notices, is not bookkeeping. A pod the
-- rollback leaves running keeps its trimmer and the identifier that trimmer minted, so without it
-- that pod's next report, once the newer release is pinned again, would be counted against a
-- notice that never reached its architect, and the three-notice bound or the hour could hold it
-- back. With the counts gone, nothing of these notices need come back except one kind: a notice of
-- a filling volume is reported again by its trimmer at its next sweep that ends above the low mark
-- once the newer release is pinned again, but the notice that a trimmer switched itself off is
-- not, since that trimmer sends nothing more until its roles container restarts.
--
-- with dropped as (
--   delete from outbox where kind = 'notice' and payload->>'kind' = 'volume-near-full'
--   returning issue, payload->'volume'->>'podUid' as pod_uid
-- )
-- delete from pod_volume_notices where (issue, pod_uid) in (select issue, pod_uid from dropped);
create table pod_volume_notices (
  id bigserial primary key,
  project text not null,
  issue text not null,
  pod_uid text not null,
  trimmer text not null,
  episode bigint not null,
  notices bigint not null default 1,
  at timestamptz not null
);
create unique index pod_volume_notices_line on pod_volume_notices (project, issue, pod_uid, trimmer, episode);
create index pod_volume_notices_pod_at on pod_volume_notices (project, issue, pod_uid, at desc);
