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

- A pull request has one record whatever letter case names it.
  The listener, and the reader when it resolves a topic, write a pull request's record under `mergestate.Canonical`: the owner and repository folded to lower case, after the listener maps a configured rename's former name to the current name.
  So a subscription to `CyberMonkLabs/Legion#6058` and webhooks as `cybermonklabs/legion` reach the one record `merge.cybermonklabs.legion.pr6058.state`, and a scan writes it once for every subscribed spelling.
  A rename moves a former name's record into the canonical record, and creates that record when it does not exist.
  A session that subscribes in another letter case is matched from the listener's next scan, and at the latest 60 seconds after its row reaches the listener's registry cache, whenever the registry can list.
  Dispatch caches a repository's installation under its name in lower case (`githubapp.repositoryKey`), so a read in any spelling uses one cached installation.
  A base push named in another letter case than the record now owes that record a read, where an earlier release found no record: a read a webhook owes, not a timer.

- A record an earlier release kept under another letter case, such as `merge.CyberMonkLabs.Legion.pr6058.state`, is a legacy record, and this release treats it as read-only history (`internal/mergestate/legacy.go`).
  The listener never creates, owes, renews, prunes, publishes from or moves into a legacy record, and never creates or owes a record because one exists.
  Its one effect: when a listener's scan finds a legacy record's owed count (`owed_seq`) risen since that listener's previous scan, an earlier writer owed it a read, and the scan owes the pull request's canonical record one read.
  Dispatch still reads a legacy record that is due, which it is only while an earlier process renews its interest, and logs each such read at INFO as `merge state read a record kept under an earlier letter case`, with the key and the process's running count (`legacy_reads`), so the log shows when those reads end.
  While earlier and upgraded processes overlap, a pull request can have a due legacy record and a due canonical record, each read for its trigger and again to confirm a conflict: up to four GraphQL reads where one record takes two.
  A session can be told of one conflict once from each record, and an earlier Dispatch can look up a repository's installation once more for the canonical spelling.
  This lasts while an earlier listener or an earlier Dispatch still writes the legacy record, and ends at most 90 seconds after the last such write, when its interest lease lapses.
  A later cleanup deletes the legacy records; until then they stay in the bucket, which has no expiry.

- A read is owed only for a pull request with a live subscriber: after a push to its head or to its base, after a session's first subscription to a pull request with no record, after a new subscriber joins a pull request whose last reading was clean, and, when the listener's store becomes ready at its start or recovery, for every retained record with a live subscriber.
  The reader adds the second read that confirms a conflict, and the retries below.
  No pass reads a pull request no read is owed for, and no periodic read repairs a lost webhook.

- Every 5 seconds (`mergestate.PassInterval`) each Dispatch process whose roles include `worker`, with no lease, lists the records and claims each due one for 30 seconds (`mergestate.ClaimWait`) with a fresh clock for each record, so two processes never read one pull request at once.
  It reads up to five pull requests of one repository in one GraphQL query (`mergestate.QueryChunk`), as that repository's installation, each query within a 25-second deadline inside its 30-second claims.
  Only canonical positive GraphQL `Int` numbers, 1 through 2,147,483,647, join a query (`mergestate.CheckNumbers`), so a record with another number cannot fail a valid pull request's query.

- A failed read or an `UNKNOWN` answer is read again 30 seconds later (`mergestate.LadderWait`), with no limit on the number of tries, for as long as the listener's scans renew the record's 90-second interest lease.
  Once the lease lapses, the retries stop.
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

- One notice for each head and session assumes that the listener recovers from a crash between a publication and its record within the notification stream's 72-hour duplicate window, that a subscribed session reads its notice within the stream's 72-hour retention, and that the listener renews a live subscription's interest within its 90-second lease.
  The model's README names the control that drops each of these assumptions and must fail.

- Deploy in this order, all from `main`.
  First the NATS permissions from `packages/envoy/infra`: the nine ordinary permissions of the `envoy_merge_state` bucket, which Dispatch's grant takes from the listener's, and `$JS.API.STREAM.PURGE.KV_envoy_merge_state` for the listener that receives GitHub's webhook alone.
  Update that listener's grant, not only Dispatch's user.
  Then the listener, and then Dispatch, since a Dispatch that runs before any upgraded listener finds no bucket and logs that at every pass.
  A listener whose new permissions lag keeps its webhook routes open, accepts the merge-state triggers and retries its store in the background; once the store opens, it owes a fresh read of every retained record with a live subscriber.
  A grant that lacks only the purge delays the retirement of closed records and loses no sent identity.
  Notices need both the listener's store and this reader.

- Dispatch can be rolled back alone: an older Dispatch runs no reader, so the owed reads and the notices they decide wait in the bucket until a reader runs again.
  A listener can be rolled back too, but keep the bucket and its permissions while any upgraded listener remains, and never delete the bucket: a new one forgets every sent identity, and a later upgrade would tell each session again of a head it was told of.
