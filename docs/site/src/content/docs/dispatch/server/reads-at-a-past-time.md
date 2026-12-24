---
title: Reads at a past time
---
## Reads at a past time

A fraction of a second in `as_of` follows a period, though Go's `time.Parse` also reads a comma.
Dispatch rounds an `as_of` time down to the microsecond, the precision of PostgreSQL (`asof.ParseCut`).

`asOfGate` resolves the caller before it puts the cut on the context, because a resolution can write the caller's own bookkeeping.
The database holds each statement bound at a cut to reading: the shared pool runs every statement at a cut in a read-only transaction, so PostgreSQL refuses a read that calls a function that writes, such as `nextval`, which `asof.Bind` passes.

An answer at a cut leaves a member that the records cannot supply out of its object, and never writes it as `null`, because `null` already means "none" on these answers.

## Fields left out at a cut

Code comments, test descriptions and the reasons in `asof.MachineryTables` name a reason of `asof.AbsentFields` by one letter.
L is `reasonLiveness`, G is `reasonGraph`, M is `reasonComponents`, P is `reasonParts`, D is `reasonProjectDefault`, B is `reasonMigrationFill` and T is `reasonBody`.
H is `reasonGitHub` and `reasonCurrentDeploy`.
E is `reasonNoEvent`, `reasonPullRequest`, `reasonDeliveryState`, `reasonSessionPublication`, `reasonReplyBlock`, `reasonAnchorBlock`, `reasonNoToken`, `reasonUntypedBlockID`, `reasonUndatedBlockIndex`, `reasonAnchorOrphaned`, `reasonAnchorBlockID`, `reasonAskWording`, `reasonReviewHashFill` and `reasonRewrite`.

## Read-only tokens with a cut

Dispatch does not compare a read-only token's cut with `now()`, because the broker refuses a cut later than the trade.

## Request refusals

On a route that answers `as_of`, a query that names `as_of` (a pair whose key, as sent or decoded, is `as_of`) and does not decode is refused `400 INVALID_AS_OF`, because the pair that `url.ParseQuery` drops can be the `as_of`.
Examples are `as_of=%zz`, an `as_of` whose value ends in a `%` that escapes nothing, and an `as_of` pair that holds a semicolon.

## Search at a cut

The keyword statement at a cut reads the keyword table of past text and took 2.9 s on production's data, where a search of the present gives its fallback 1 s.
Each batch of the keyword fill sets `idle_in_transaction_session_timeout` to 10 s, so Postgres ends the session of a fill that stalls inside a batch's transaction and frees its lock on the fill's cursor row.

**The error of a cut.**
Three measurements of production (INFRA-4620's plan, 2026-11-19) bound the error of a cut by the length of one write transaction.
The longest write request in a sample of the access log took 46,578 ms (`POST /api/v1/issues/{key}/results`), and a request's time bounds its transaction's time.
The sample was the write requests of at least 1 s from 2026-11-16 00:55Z to 2026-11-19 21:22Z, 20,000 lines, which is the most that Cloud Logging gives one read.
In the whole event log, the largest amount by which an event was older than an event with a lower id was 249 s (2026-10-26, `artifact.version`).
Within one issue, the largest amount by which an event was older than an event with a lower `seq` was 8.9 s.

A close written by a release older than the first one that answers `as_of` records in its event the start of its transaction, earlier than the stamp its row held by at most the length of that transaction, which is the error of a cut, so the answer does not leave `closed_at` out.

**What a read at a cut costs.**
On a copy of 1,307,926 events in a gVisor pod (to 2026-11-27T09:05Z), the listing of every issue at a cut took, on its first run, 2.9 s at 2026-10-26T12:00Z (1,410 issues), 4.9 s at 2026-11-10T00:00Z (5,465 issues) and 12.7 s at the copy's newest event (14,289 issues), where the present listing of the 14,289 issues took 1.5 s, and 0.8 s as the median of three.
The read of the issue with the most events took 1.3 s to 2.9 s on its first run at a cut, and 0.6 s to 0.8 s as the median of three where it ran three times, where the present read took 0.8 s on its first run and 0.2 s as the median.
On a copy of 1,127,985 events in the pod, with PostgreSQL restarted before each query and the copy in the pod's page cache, a keyword search for the commonest word at the copy's newest event took 6.3 s on its first run and 5.7 s warm, a common word 2.9 s and 2.6 s, and no past-time first run took more than 6.3 s.
With the copy out of the page cache, each first run read its pages from the pod's disk and took up to 15.1 s, as the present search for the commonest word took 16.6 s there, against 4.8 s with the copy in the page cache.
A query of excluded words alone at the copy's newest event, which matches nearly every post, took 19 s warm.

