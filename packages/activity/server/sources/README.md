# Activity source readers

`createSources` reads the configured ClickHouse endpoint with typed parameters.
It does not supply a store hostname or a credential.
The endpoint can authenticate its caller, or the reader can use a projected token file or a configured metadata identity endpoint.

- Issues use Dispatch snapshots and keep the recorded ancestors.
- Membership uses the latest live issue/session index row for each issue, host and session.
  Title, folder, parent and dated claim evidence can coexist on that row.
  A date on a claim does not turn folder or parent evidence into a time allocation.
- Activity counts assistant messages, compactions and tool starts in minute buckets.
  It keeps the first and last native event times in each session-minute so a display bucket can start between them.
  This preserves counts across each full minute but does not locate middle events in a sub-minute selection.
  It does not estimate activity from a session's lifetime.
- Interval reads preserve the original states and classifier labels.
  They read whole-clock intervals only when the latest classifier outcome is successful.
  Transcript spans come from native start and end records, not from membership lifetimes.
- Markers use Dispatch receipts, recorded stage visits, pull request milestones and native compactions.
  If Dispatch repeats an event identity, the marker uses the latest receipt within the observation cut.
  Only transcript compactions carry a host and session; issue-level markers make no session attribution.

The event window is `[from,to)`.
The import window is `[previous,observedAt)` and uses committed `(host,batch)` records.
Reset and invalidation records also identify sessions whose previously stored rows can disappear.
On a rolling event window, the new tail can require reads even without a new import.
The writer replaces affected session rows rather than adding counts to the prior generation.
It compares interval revisions separately because the classifier can finish after the import checkpoint advances.
A missing classifier frontier is unknown, not zero work.
A clean host frontier certifies classification of the imported records, not that every native transcript has arrived.
Dispatch, membership, stage and pull request receipts report the generation observation, not a completeness claim.

Transcript pages bind `(host, sessionId)`, the event window, the generation observation and the `(time, id)` cursor.
A page cannot recover transcript rows that a later reset or revision removed.
When the store cannot reproduce that observation, the reader rejects the page rather than returning incomplete history.
The caller signal cancels the HTTP read and row iteration.
The store may continue an aborted query until its execution limit if the deployed profile does not cancel on disconnect.

Run the focused transport controls from the repository root:

```sh
bun test packages/activity/server/sources/sources.test.ts
```

With a read-only `tq` login, run the SQL and loopback HTTP controls:

```sh
bun packages/activity/server/sources/sql-controls.ts
```

The SQL controls replace the input relations with synthetic rows.
They execute the emitted queries without creating tables or returning production records.
