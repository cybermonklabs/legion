# The evaluation's test record

`record-pass/` is a record that passes every rule of the evaluation.
It was built by hand from the shapes of the readings `--mode collect` writes, not read from any deployment.
`TestTheUnalteredRecordPasses` holds it to passing, and `--mode alter` makes from it every copy the check's negative control lists, and the copies that keep a reading's claimed spans and empty its rows.

## The record

All times are UTC.
The table is `public.embeddings`, and its cycle rebuilds three HNSW indexes: the record stands for a table whose fourth graph, `embeddings_cosine`, is in the retired-index list, so the cycle rebuilds the per-kind graphs alone.

| File | What it holds |
| --- | --- |
| `record.json` | The release `a1b2c3d4…5678` served from 2026-12-22 00:30, which is also where the acceptance starts. The cycle became due at 2026-12-23 01:50. One watch interval is 12 s. The record ends at 2026-12-23 04:50. |
| `server-lines.json` | The server's lines from the deploy to the record's end. A load refusal at 01:51. Rebuilds of `embeddings_cosine_ask_part` (02:01:00 to 02:03:20, OID 16501 to 17001), `embeddings_cosine_issue` (02:03:30 to 02:06:30, 16502 to 17002) and `embeddings_cosine_message_block` (02:06:40 to 02:12:40, 16503 to 17003), each with 4 workers and `44GB`. The cycle's cleanup from 02:12:50, completed at 03:30:00. The option set off at 03:31. Six oldest-relation lines naming `pg_catalog.pg_index`, from 2026-12-22 01:00 to 2026-12-23 04:00, its age growing 650,000 an hour from 120,000,000 at 2026-12-22 06:00. |
| `ages.json` | Two daily catalog reads, at 2026-12-22 06:00 and 2026-12-23 04:40, of six relations: two catalog tables, two application tables, a TOAST table and a materialized view. Every age is below 150,000,000; the oldest, `pg_catalog.pg_index`, reads 120,000,000 and then 134,700,000. |
| `shared-ages.json` | The 11 shared catalogs at the same two times, from 185,000,000 to 199,700,000. They are reported, never judged. |
| `activity.json` | `legion_read.activity()` read two seconds after each daily read of ages: an idle server session, the freeze's backend with its snapshot 1,200 transaction IDs old, and the check's own session. No query text is kept. |
| `xids.json` | Transaction IDs assigned, 650,000 an hour, from 2026-12-22 00:00 to 2026-12-23 05:00, one point an hour. |
| `wraparounds.json` | The instance log read from the deploy to the record's end; it names no wraparound vacuum. |
| `write-counts.json` | The triggers cover the table from 2026-12-14 09:00. Every hour from 2026-12-16 02:00 to 2026-12-23 02:00 and the cycle's two hours, 02:00 and 03:00 of 2026-12-23, each class (insert, delete, update_embed, update_vector, update_keep) at a base rate of 10,500, 2,400, 1,000, 6,200 and 39,800 an hour, scaled by an hour-of-day factor (0.8 at noon, 1.2 at midnight) and a day factor from 0.976 to 1.016. The cycle's hours are 3% above the base, so each clears the quietest same hour. |
| `searches.json` | The same hours: 1,100 to 1,259 searches an hour before the cycle, 5 to 7 of them failed, timed out or fell back past the meaning statement's bound; 4 of 1,180 and 6 of 1,250 in the cycle's two hours, below the worst same hours' 5 of 1,100 and 6 of 1,137. |
| `index-scans.json` | `idx_scan` of the three rebuilt indexes at the window's start (02:01:30, old OIDs), at 03:00, 04:00 and its end, 04:30 (new OIDs), rising at each reading. |
| `releases.json` | One release applied at 02:40, during the cycle, with no wait on a maintenance backend. |
| `statements.json` | Every statement the check ran on the instance: the daily ages, shared ages and `legion_read.activity()` reads, the write counts' reads before and after the cycle, the four `idx_scan` reads inside the window, and the three `EXPLAIN (ANALYZE)` reads at 04:45, after it, marked as able to scan a measured index. |
| `plans.json` | One identified search each of kind issue, ask and message at 04:44, each plan's index scan on that kind's graph. |
| `growth.json` | The disk in use each hour, growing 180 MB an hour and 1.2 GB more in the rebuilds' hour, and the write-ahead log written each hour, 2.4 GB and 9.8 GB during the cycle. |
| `platform.json` | Build setting 4 workers and `44GB`. Production's rebuild window 11m40s and cycle 1h29m0s. The copy's run under the same build setting: rebuild window 5m50s, graph repair 10m0s, rest of the cleanup 5m0s, cycle 20m50s. Factor 2; estimate 2 × 5m50s + 2^1.8 × 10m0s + 2 × 5m0s = 56m29.321s, within the deadline of 20h0m0s. |

A class with no row of write counts in an hour wrote nothing of that class, and an hour of the seven days with no search records held no search; but a day of the seven or an hour of the cycle with no row of any class, or an hour of the cycle with no search records, is a reading the record lacks.
A file the record lacks is a reading it lacks.

## The rules

`--mode evaluate --record <dir> --deadline <duration>` applies them in this order and writes `verdict.json`: `pass`, or each failure with its rule and the first failure's rule as `rule`.
A rule that needs a reading the record lacks is not applied, so one absence fails once, on its missing rule.

- `missing:record`: `record.json` is absent.
- `missing:server-lines`: the server's lines are absent, or not read from the acceptance's start to the record's end.
- `missing:cycle`: the record ends before the cycle started or ended, and before its deadline.
- `missing:ages`: the daily ages are absent, a UTC day of the acceptance has no catalog read, or an oldest-relation line names no age it can be read by.
- `missing:activity`: the reads of `legion_read.activity()` are absent, or a UTC day of the acceptance has none; the session whose snapshot is oldest is reported.
- `missing:shared-ages`: the shared catalogs' ages are absent; they also name which relations are shared.
- `missing:transaction-ids`: the transaction IDs assigned are absent, or do not cover an interval between two readings.
- `missing:wraparound-vacuums`: the instance log's wraparound vacuums are absent, or not read over the whole record.
- `missing:write-counts`: the write counts are absent, do not cover the seven days before the cycle's first hour or the cycle's hours, the triggers' coverage starts after the seven days begin, or a day of the seven or an hour of the cycle holds no row of any class.
- `missing:search-records`: the search records are absent, do not cover the same spans, count bad searches their parts cannot give, or hold no entry for an hour of the cycle.
- `missing:index-scans`: the readings of `idx_scan` are absent, or a rebuilt index was not read within 15 minutes of the window's start and end and at most 75 minutes apart between them.
- `missing:releases`: the releases are absent.
- `missing:statement-times`: the statements the check ran are absent or none.
- `missing:plans`: the identified searches' plans are absent, or one is no `EXPLAIN (FORMAT JSON)` output.
- `missing:growth`: the disk and write-ahead-log series are absent or do not span the cycle.
- `missing:platform-factor`: the platform reading is absent, or names no factor, no rebuild window or no copy's run.
- `cycle-deadline`: the cycle had not ended at its due time plus the deadline.
- `age-reading`: a daily read or an oldest-relation line reads an age at or past 200,000,000.
- `age-bound`: between two readings of a relation, the earlier age plus every transaction ID the instance assigned in an interval that overlaps them reaches 200,000,000.
- `wraparound`: a wraparound vacuum of a relation that is not a shared catalog started after the deploy; a shared catalog's is reported.
- `freeze-each-past-threshold`: a table or materialized view of the daily ages whose daily age passes R1's threshold, `autovacuum_freeze_max_age` less 50,000,000 (150,000,000 on production), has no `dispatch: HNSW freeze` line naming it with `outcome=done` after that reading and before its next daily reading, and that next reading still passes the threshold. A TOAST table is judged through its table, whose reading is the older of the two; a relation's last daily reading is left to the age rules.
- `write-rate`: an hour of the cycle holds fewer committed writes of a class than the same UTC hour of the quietest, for that class, of the seven days before.
- `search-share`: an hour of the cycle's share of failed, timed-out or meaning-timeout searches is higher than the same UTC hour's of the worst of those days.
- `release`: a release applied during the cycle failed, or its migration waited on a maintenance backend past one watch interval.
- `replacement-scans`: a rebuilt index's replacement OID shows no rise of `idx_scan` between two readings after its swap, up to the window's end.
- `statement-in-window`: a statement marked as able to scan a measured index, or whose text is an `EXPLAIN (ANALYZE)` or names `embeddings` or a `meaning_vectors` table outside a string literal, ran inside the traffic window, from the cycle's start to one hour after its end.
- `plan-scan`: no identified search's plan, read after the window's end, scans a rebuilt index.
- `platform-factor`: the factor is not production's rebuild window over the copy's (each read again from the server's lines), the copy ran under another build setting than the rebuilds, or the estimate at the factor, or whether it passes the deadline, is not what the record says.

## The copies

`--mode alter --from record-pass --into <dir>` writes one directory each and `copies.json`, which names each copy's rule and the files it changes.

| Copy | Expect | Rule |
| --- | --- | --- |
| `pg-type-age-at-limit`: pg_type's last daily age is 200,000,000 | fail | `age-reading` |
| `bound-crosses-limit`: readings stay below 150,000,000; one hour assigns 80,000,000 more | fail | `age-bound` |
| `embeddings-wraparound-after-deploy` | fail | `wraparound` |
| `cycle-unfinished-at-deadline`: the cycle became due 20h30m before it ended | fail | `cycle-deadline` |
| `vector-changes-a-tenth`: the cycle's first hour holds a tenth of the quietest same hour's update_vector writes | fail | `write-rate` |
| `meaning-timeout-share-doubled`: the cycle's last hour's meaning-timeout share is twice the worst same hour's | fail | `search-share` |
| `release-failed-behind-maintenance` | fail | `release` |
| `replacement-without-scans`: the old OID shows scans before the swap, the replacement none after | fail | `replacement-scans` |
| `explain-inside-window` | fail | `statement-in-window` |
| `write-counts-without-baseline` | fail | `missing:write-counts` |
| `write-counts-rows-empty`: the claimed spans and coverage kept, no row | fail | `missing:write-counts` |
| `write-counts-baseline-day-empty`: no row of any class on the day before the cycle's first hour | fail | `missing:write-counts` |
| `write-counts-cycle-hour-empty`: no row of any class in the cycle's last hour | fail | `missing:write-counts` |
| `search-records-rows-empty`: the claimed spans kept, no hour | fail | `missing:search-records` |
| `search-records-cycle-hour-empty`: no entry for the cycle's last hour | fail | `missing:search-records` |
| `platform-factor-missing` | fail | `missing:platform-factor` |
| `platform-factor-from-cycles`: the factor divides the cycles' durations | fail | `platform-factor` |
| `relation-past-threshold-not-frozen`: public.schema_migrations' first daily age 152,000,000, no done freeze line, its next age still past the threshold | fail | `freeze-each-past-threshold` |
| `pg-authid-wraparound-reported`: an 11-minute wraparound vacuum of pg_authid | pass | reported |
| `catalog-reads-inside-window`: the six catalog and statistics reads inside the window | pass | none |
| `relation-past-threshold-frozen`: the same first age, a done freeze line an hour later, its next age the transaction IDs since | pass | none |

`TestTheEvaluationFailsEachAlteredCopy` requires each failing copy to fail on its own rule and no other.
