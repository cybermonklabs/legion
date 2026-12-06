20261205212853_claim_launch_failure_times, of dispatch://INFRA-8048, adds the columns `claims.launch_failure_times`, the moments of a claim's failed launches within the hour, the empty array on every claim it finds, `claims.readmission_issue` and `claims.readmission_seq`, the re-admission whose reset a claim took, none on every claim it finds, and `issues.readmitted_generation` and `issues.readmitted_seq`, the generation of an issue its newest re-admission opened and the sequence of that move in its Dispatch event log, 0 on every issue it finds; it touches none of the six, so the block holds over it, and it writes no outbox kind check and inserts no row into `outbox_kinds`; a rollback past it first runs the way back of each migration above it that the store recorded, newest first, and then the block of [Rolling back the release that holds a claim to its failed launches within the hour](#rolling-back-the-release-that-holds-a-claim-to-its-failed-launches-within-the-hour), its own section.

## Rolling back the release that holds a claim to its failed launches within the hour

This release's migration `20261205212853_claim_launch_failure_times.up.sql` adds `claims.launch_failure_times`, when each failed launch the launch budget counted within the last hour was charged, oldest first, and at most `launch_failure_limit` of them.
A claim whose column holds the limit within the hour is launched no more, and takes no turn of the wake pacing, until the oldest of them is an hour old.
The agent's ready, a retry a person or the controller asks, and the first start of a person's re-admission that reaches the claim empty it; the workflow's every other retry of a failed claim leaves it.
The column keeps that hour across a daemon restart.
It adds `issues.readmitted_generation` and `issues.readmitted_seq`, the generation of an issue that its newest re-admission opened, a person's or the controller's move of it back to `todo`, and the sequence of that move in the issue's Dispatch event log: the issue and that sequence name the re-admission, and every start it produces names it, the key `readmission` of a `supervise` start (`record.SuperviseRequest.Readmission`).
A person's `todo` on a held root, which opens no generation, names its own sequence on the starts it writes and records neither column.
It adds `claims.readmission_issue` and `claims.readmission_seq`, the newest re-admission whose reset the claim took, written with the window it emptied, so each re-admission empties each claim's window once, however often the outbox attempts a start.
Every row the migration finds takes the defaults: the empty array, which counts no failed launch, since the release before kept no moment of a failed launch to fill it from, and no re-admission, since the release before recorded none.
The release before names each column of `claims` and `issues` it reads and writes, so it neither reads nor writes these, and every row it inserts takes the defaults.
The release before decodes an outbox payload strictly (`DisallowUnknownFields` in `record/outbox.go`) and knows no key `readmission`, so a start left queued with it fails its decode at every attempt, and so does every read of its role's runs; the migration writes no queued row, so the way back takes the key off.

Run the way back below in a rollback to a release that does not hold this migration, with every project's daemon on that database stopped.
Which ways back a rollback runs depends on the release it goes to: `git ls-tree --name-only <tag> packages/daemon/internal/store/migrations`, with `<tag>` that release's tag, lists the migrations that release holds, and `select version from schema_version order by version desc` lists the versions the store recorded.
A rollback runs the way back of each migration above `20261201223437_done_by_checks` that the store recorded and that release does not hold, newest first, each as that migration's own rollback section gives it, then block A of [the release that closes an issue when its checks pass](../kubernetes.md#rolling-back-the-release-that-closes-an-issue-when-its-checks-pass) for each project, and block B only where that release does not hold `20261201223437` either, as that section says.
Run this one after the ways back of the migrations above it that the rollback runs, before the way back of [the release that clears stacked merge snapshots](20261204000500_stacked_merge_snapshots.md#rolling-back-the-release-that-clears-stacked-merge-snapshots) and before the way back of every migration below it, since the ways back of a rollback run newest first.
It touches only `claims.launch_failure_times`, `claims.readmission_issue`, `claims.readmission_seq`, `issues.readmitted_generation`, `issues.readmitted_seq`, the key `readmission` of each queued `supervise` row and this migration's version row, which no other way back reads or writes (each way back that strips a key of the queued `supervise` rows strips its own), so it changes nothing another way back depends on.
Run it with `psql '<postgres_dsn>' -X -v ON_ERROR_STOP=1`.
It is one transaction, and each of its statements runs again with no error.

```sql
begin;
update outbox set payload = payload - 'readmission' where kind = 'supervise' and payload ? 'readmission';
alter table claims drop column if exists launch_failure_times;
alter table claims drop column if exists readmission_issue;
alter table claims drop column if exists readmission_seq;
alter table issues drop column if exists readmitted_generation;
alter table issues drop column if exists readmitted_seq;
delete from schema_version where version = 20261205212853;
commit;
```

The header of `20261205212853_claim_launch_failure_times.up.sql` carries this same block.

The way back takes the key `readmission` off each queued `supervise` row and leaves every other key, so the release before starts the claim as it did, a re-admission's start leaving the hour of the claim's failed launches as its every other start does; it drops the five columns and deletes this migration's version row, so the roll forward applies the migration again and gives every row the defaults.
What the drops cost is the hour of each claim's failed launches and the re-admissions on record: after the roll forward a claim held for its failed launches counts none, so a claim that keeps failing to start launches up to `launch_failure_limit` more times before the hold meets it again, and the first phase of an issue re-admitted before the rollback names no re-admission.
