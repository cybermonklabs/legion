---
title: Merge-state reads
---
## Merge-state reads

GitHub sends no event when a push to a pull request's base makes its head conflict, so the Envoy listener records which pull requests owe a read of their merge state, and Dispatch's merge-state reader (`mergestate.Reader.Pass`, `cmd/dispatch/merge_state.go`) reads GitHub's `mergeable` for them.
The listener's half is `internal/mergestate`, and `tests/models/stall-notice-envoy/README.md` holds the model, its claims and its assumptions.

- It runs only in a process whose roles include `worker`, as the job `merge-state reads`, and is on there when NATS is configured and the App's private key (`DISPATCH_APP_PEM_B64`) is present.
  When it is off it logs one line at start: `dispatch: merge-state reads off: they need NATS and the GitHub App private key`.
  A pass while NATS is not connected reads nothing and logs `merge state pass skipped: the bucket is not bound` at INFO; a pass that finds no bucket logs `merge state pass could not list the records` at WARN with the open's error.

- The records live in the dedicated JetStream KV bucket `envoy_merge_state`, which the listener creates (`mergestate.Open`) and which has no bucket-wide expiry, unlike the CI bucket's seven days.
  A record keeps each `(head, session)` identity the listener sent across restarts, closes and reopens, so a session is not told twice of one head.
  Dispatch opens the bucket once for each NATS connection, at the first pass that finds it (`mergestate.Bound`), and writes records through it, but creates no bucket and deletes no record.

- A read is owed only for a pull request with a live subscriber: after a push to its head or to its base, after a session's first subscription to a pull request with no record, after a new subscriber joins a pull request whose last reading was clean, and, when the listener's store becomes ready at its start or recovery, for every retained record with a live subscriber.
  The reader adds the second read that confirms a conflict, and the retries below.
  No pass reads a pull request no read is owed for, and no periodic read repairs a lost webhook.

- Every 5 seconds (`mergestate.PassInterval`) each Dispatch process whose roles include `worker`, with no lease, lists the records and claims each due one for 30 seconds (`mergestate.ClaimWait`) with a fresh clock for each record, so two processes never read one pull request at once.
  It reads up to five pull requests of one repository in one GraphQL query (`mergestate.QueryChunk`), as that repository's installation, each query within a 25-second deadline inside its 30-second claims.
  Only canonical positive GraphQL `Int` numbers, 1 through 2,147,483,647, join a query (`mergestate.CheckNumbers`), so a record with another number cannot fail a valid pull request's query.

- Only the listener's scan writes a record's read interest (`interest`), and only when it changes: `subscribed` when the scan reads a session for the pull request at its write, `ended` when it reads none.
  A scan that changes nothing writes no record, so the bucket takes one heartbeat write for each listener for each scan, plus the writes of what changed.
  A webhook or a topic resolution owes a read and grants none: a record it creates waits for the next scan, and a webhook that reads no session holds the read it owes (`awaits_scan`) until the next scan.
  A topic record the scan ends stays, resolved, until that listener has seen it ended for 90 seconds of its own clock, as an earlier release kept it until its lease lapsed, so a session that drops a topic and takes it back sooner causes no new resolution and no new read.
  At the end of each scan whose listings and interest writes succeeded, the listener writes the key `merge_heartbeat`, which no release lists as a record.
  Dispatch reads only that key's revision, on its own clock: it dates a revision change to its previous look, and reads a subscribed record while less than 65 seconds (`mergestate.StopAfter`) have passed since then, so no process compares its clock with another's.
  Once every listener stops, Dispatch starts no read of a subscribed record 65 seconds after the change it saw last.
  After Dispatch starts, it reads no subscribed record until it sees a change, at most a minute while the listeners scan on time.
  A record an earlier listener wrote has no `interest` and keeps that listener's 90-second lease (`interest_until`).
  Every interest this release writes also writes `interest_until`: 0 for `subscribed` with no hold, which an earlier Dispatch reads as no limit, and 1 otherwise, which it reads as lapsed.
  The lease path and that mirror exist only for the upgrade, and the first release after Dispatch and every listener run this one removes them.

- A failed read or an `UNKNOWN` answer is read again 30 seconds later (`mergestate.LadderWait`), with no limit on the number of tries, for as long as the record's interest stays `subscribed` and the listeners scan.
  The retries stop at the first scan that reads no session for the pull request, or 65 seconds after the heartbeat change Dispatch saw last, whichever comes first.
  Two `CONFLICTING` reads of one head and base a minute apart (`mergestate.ConfirmWait`) decide its notice, and an answer read for an older trigger cannot discharge a newer one.

- A subscription topic does not name a repository exactly: `site.io` and `site_io` are both `site_io` in a NATS subject.
  For each topic that owes a discovery, the reader lists the App's installations and each matching installation's repositories from GitHub (`githubapp.Client.ReadInstallations`, `githubapp.Client.ReadInstallationRepositoriesByID`), once for all of a pass's discoveries, past the client's ten-minute caches and leaving them as they were.
  It records every installed repository whose owner and name, spelled as a subject spells them, match the topic's without regard to letter case, and owes each of them a read unless its record already holds a confirmed conflict.
  A failed list records nothing and is tried again 30 seconds later (`mergestate.LadderWait`).
  A topic no repository matches records nothing and is tried again 10 minutes later (`mergestate.UnresolvedWait`), or at the next pass after a new session subscribes to it.

- A session subscribes to the logical topic `notifications.github.<owner>.<repo>.pr.<n>.merge_state`, which `pr.<n>.>` covers, but the listener publishes nothing on it.
  It puts one `merge_state` envelope in each subscribed session's existing inbox (`notifications.agent.<session>`), once for each head and session.

- The queries spend the installation's GraphQL points under the rate limits every process shares (`github_rate_limits`).
  The reader's App client counts its calls on the process's one counter for the rate reading, under the caller kind `other`.
  The model's README gives the query budget for a number of subscribed pull requests and base pushes.

- One notice for each head and session assumes that the listener recovers from a crash between a publication and its record within the notification stream's 72-hour duplicate window, that a subscribed session reads its notice within the stream's 72-hour retention, and, for the reads of a subscribed pull request, that a listener's scan plus the gap between two of Dispatch's looks at the heartbeat stays under 35 seconds.
  Past that bound Dispatch can judge a scanning listener stopped and delay its reads until it sees the next heartbeat change.
  The model's README names the control that drops each of these assumptions and must fail, and `tests/models/stall-notice-envoy/interest_clocks.qnt` checks the heartbeat bound on clocks that differ between processes.

- Deploy in this order, all from `main`.
  First the NATS permissions from `packages/envoy/infra`: the nine ordinary permissions of the `envoy_merge_state` bucket, which Dispatch's grant takes from the listener's, and `$JS.API.STREAM.PURGE.KV_envoy_merge_state` for the listener that receives GitHub's webhook alone.
  Update that listener's grant, not only Dispatch's user.
  Then the listener, and then Dispatch, since a Dispatch that runs before any upgraded listener finds no bucket and logs that at every pass.
  A listener whose new permissions lag keeps its webhook routes open, accepts the merge-state triggers and retries its store in the background; once the store opens, it owes a fresh read of every retained record with a live subscriber.
  A grant that lacks only the purge delays the retirement of closed records and loses no sent identity.
  Notices need both the listener's store and this reader.

- To upgrade to the release in which only the scan writes interest, deploy Dispatch first, then the listeners.
  An upgraded Dispatch reads an earlier listener's records by their lease, as before.
  An earlier Dispatch with an upgraded listener reads by the `interest_until` mirror and has no stopped-listener bound: while every listener is stopped, it keeps reading owed subscribed records until Dispatch is upgraded, which is the cost of rolling Dispatch back alone.
  While an earlier and an upgraded listener both run, the earlier one's records fall back to its lease, and the two write each subscribed record up to twice a scan.
  Either side rolls back with no data change: an earlier release ignores `interest`, `awaits_scan` and `merge_heartbeat`.

- Dispatch can be rolled back alone: an older Dispatch runs no reader, so the owed reads and the notices they decide wait in the bucket until a reader runs again.
  A listener can be rolled back too, but keep the bucket and its permissions while any upgraded listener remains, and never delete the bucket: a new one forgets every sent identity, and a later upgrade would tell each session again of a head it was told of.
