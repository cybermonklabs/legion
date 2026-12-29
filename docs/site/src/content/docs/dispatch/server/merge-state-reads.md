---
title: Merge-state reads
---
## Merge-state reads

GitHub sends no event when a push to a pull request's base makes its head conflict, so the Envoy listener records which pull requests owe a read of their merge state, and Dispatch's merge-state reader (`mergestate.Reader.Pass`, `cmd/dispatch/merge_state.go`) reads GitHub's `mergeable` for them.
The listener's half is `internal/mergestate`, and `tests/models/stall-notice-envoy/README.md` holds the model, its claims and its assumptions.

- It runs only in a process whose roles include `worker`, as the job `merge-state reads`, and is on there when NATS is configured and the App's private key (`DISPATCH_APP_PEM_B64`) is present.
  When it is off it logs one line at start: `dispatch: merge-state reads off: they need NATS and the GitHub App private key`.
  A pass while NATS is not connected reads nothing and logs `merge state pass skipped: the bucket is not bound` at INFO; a pass that finds no bucket logs `merge state pass could not list the records` at WARN with the open's error.

- The records live in the dedicated JetStream KV bucket `envoy_merge_state`, which the listener creates (`mergestate.Open`), or the topology Job where the listener runs with `ENVOY_STREAMS_OPERATOR_MADE=1`, and which has no bucket-wide expiry, unlike the CI bucket's seven days.
  A record keeps each `(head, session)` identity the listener sent across restarts, closes and reopens, so a session is not told twice of one head.
  Dispatch opens the bucket once for each NATS connection, at the first pass that finds it (`mergestate.Bound`), and writes records through it, but creates no bucket and deletes no record.

- A read is owed only for a pull request with a live subscriber.
  A listener start aims at one read of each retained record with a live subscriber: in any order of events no subscriber goes without a read, and a race can add at most one more read or topic lookup of a record for a start.
  The start owes each canonical record it lists a read at a new sequence, once: when the start writes the record, or at the first scan that sees its subscriber, because the interest cache did not yet hold it, also when the record holds a confirmed conflict.
  A read owed when the start listed the bucket does not cover the start: the reader may have sent that query before the listener could record webhooks, and so read the pull request before a push that the listener took and acknowledged with no debt, and the new sequence keeps that answer from settling the record.
  A record whose sequence moved after that listing, by a webhook, discovery or an earlier attempt of the start whose write was stored but not acknowledged, owes no read for the start, so a start retried after a partial failure skips it.
  The start renews the 90-second interest lease of each canonical record with a live subscriber, so an owed record whose lease lapsed while the listener was down is read at once.
  The listener's scans owe no second read of a record the start wrote that already holds each of its sessions, nor of a record discovery made after the start, which a scan first sees then, unless that scan cannot make the missing topic record of the record's topic (below).
  The first scan also sends each topic to discovery once more, since one repository's record cannot show that its topic names no other repository, and a discovery still pending at the start can hold a catalog from before it.
  A session new to a record owes it a read; a confirmed conflict is copied to it instead.
  A scan that makes a topic record, which was missing because the topic's sessions left until a scan removed it or never subscribed before, owes each record of the topic one return read when the record is clean, owes no read and is not merged, also while the record's own lease is live, as the discovery of a new topic record did before; the return counts from that removal, not from a lease.
  The start's first scan owes that return only to a record the start has not yet covered, which owes one read for both, and to a record whose own lease is set and lapsed: the start's read came after the topic record went missing, and a record whose last read found the pull request closed has no lease, so no lapse.
  A scan writes the topic's record, which owes the discovery, then each record of the topic, also when one of those writes failed, so discovery still finds a repository of the topic that has no record yet.
  The topic's record holds each record still owed its return read until a scan writes or retires it, also when the write failed or the lookup of its sessions found none in that instant, and the record keeps, for each spelling of the topic, the incarnation of the topic record whose return it was owed, so a scan that then could not update the topic's record repeats no read, also after the topic record of another spelling of the topic owed the record its return; a scan removes no topic record while the interest cache reports a session for it.
  While the bucket refuses to make a missing topic record, no scan owes a return read; the scan that makes it does.
  Such a scan does owe a clean record that the start's listing did not hold and that no scan of the listener wrote, such as one discovery made after the start, the read a first scan of the record owed before, so a session that came back to it is read while the bucket refuses the topic record, and once more when the topic record is made, as before.
  A topic's records are the records discovery matches to it, and a record's sessions are those whose topic discovery matches to the record, so a session whose topic spells the owner or name in another letter case than GitHub does gets the same reads; each record keeps GitHub's spelling and its own key.
  Discovery sets the sessions and the lease only of a record it creates, so it cannot hide a new or returning session from a scan.
  A scan that makes a topic record gives it a new incarnation, and a discovery marks done, or a failed one delays, only the incarnation it listed: a discovery that outlived its topic record cannot settle or delay the record a new session made again, whose own discovery reads the catalog after the return.
  A same-process NATS reconnect only moves the interest caches to the new connection: it adds no debt of its own.
  Races that add one read or lookup of a record for a start: a read owed at the start's listing whose query was in flight across the start, which is read again at the new sequence; a session that joins while an older discovery is in flight, which made the record with the older sessions; a topic whose discovery was pending at the start, which is looked up once more; a start with no topic record whose first scan runs after the lease of the record it read, as after a NATS cut, which reads it once more with no change of session; a start with no topic record whose first scan could not make one, because the bucket refused or the lookup of the topic's sessions found none, or listed the bucket before the interest cache held a subscription of the topic, whose later scan makes it and owes each record of the topic its return read; and a conflict confirmation in flight at the start, which the start's read replaces.
  A start or scan that read the interest cache before a session left can renew a record's lease after that, so a read owed then can reach GitHub with no subscriber, until 90 seconds after the last cache reading that still showed the session.
  A second listener start owes again each record already read.
  The reader adds the second read that confirms a conflict, and the retries below.
  No pass reads a pull request no read is owed for, and no periodic read repairs a lost webhook.

- One Dispatch process reads at a time (`mergestate.Reader.Run`), so neither more processes nor more pushes raise the reads past the limit below.
  That process has the hold `merge-state-reader`, a row of `duty_holds` that runs out after 45 seconds unless it is renewed.
  Each other process whose roles include `worker` tries to take it every 10 seconds.
  A process gives the hold up when it stops, and also when it cannot read: after 10 failures in a row, or 4 minutes after a query or a lookup failed if GitHub has answered no query since.
  It then leaves the hold to the others for a minute.
  A short loss of NATS is one failure and does not start the 4 minutes.
  A new holder sends its first query after 10 seconds, because the last holder's final query can still owe a rest that long.
  The log has `merge state hold taken`, and `merge state hold ended` with the `reason`.

- The reader lists the records every 5 seconds (`mergestate.PassInterval`) and claims each due one for 30 seconds (`mergestate.ClaimWait`) with a fresh clock before it asks GitHub.
  The claim keeps a Dispatch that does not take the hold, such as the release before this one while a deploy rolls, off the same pull request.
  It claims for at most 5 seconds: on a slow NATS the query then reads the pull requests claimed so far, at least one, and the others keep their place.
  One GraphQL query reads up to 100 pull requests (`mergestate.QueryChunk`) of one installation of the App, over all of its repositories.
  A request to GitHub ends after 10 seconds (`mergestate.QueryTimeout`), and the whole read within a 25-second deadline inside its 30-second claims.
  Only canonical positive GraphQL `Int` numbers, 1 through 2,147,483,647, join a query (`mergestate.CheckPulls`), so a record with another number cannot fail a valid pull request's query.

- Two queries of one installation start at least 4 seconds apart (`mergestate.QuerySpacing`), and after each query the installation rests at least as long as that query took GitHub.
  So an installation gets at most 901 queries in any hour, and at most 35 seconds of query time in any 60, however many pull requests have a subscriber and however often their bases move.
  When more reads are owed than fit, the pull request that was asked longest ago comes first, after those whose merge state GitHub is still computing.
  Those that are still computing lose this place once a pull request whose last query failed has been due for 30 seconds, so that it gets its turn too, unless the installation's last query failed.
  The limit holds only while every running Dispatch takes the hold.

- The process with the hold logs `merge state read counts` at INFO, at its first query sent to GitHub 10 minutes or more after its window began; a query refused before it was sent logs no line and opens no window.
  So an idle reader logs a window's counts late, at its next query, and a process that stops first does not log them.
  The line gives its window (`since`, `until`), the `queries` it sent GitHub, their `reads` (one for each pull request in a query), and the `records` they read.
  It splits the reads by what GitHub answered: `mergeable`, `conflicting`, `unknown` (GitHub is still computing), `closed`, and `unanswered` (the query failed or left the pull request out).
  A read whose answer NATS did not take still shows in the `merge state read failed` warning.
  `top` names the 20 records read most, each with its reads by class, for example `acme/widgets#7 reads=21 unknown=21`.
  Counting sends GitHub nothing.

- An `UNKNOWN` answer, which means that GitHub is still computing, is read again 4, 8, 16 and then each 30 seconds later (`mergestate.SettleWait`, `mergestate.LadderWait`).
  A new trigger starts these waits at 4 seconds again.
  There is no limit on the number of tries, for as long as the listener's scans renew the record's 90-second interest lease.
  Once the lease lapses, the retries stop.
  Two `CONFLICTING` reads of one head and base at least a minute apart (`mergestate.ConfirmWait`) decide its notice, and an answer read for an older trigger cannot discharge a newer one.

- A read that fails is tried again too, for as long as the lease runs:

  - A pull request that GitHub leaves out of its answer waits 30 seconds.
    An answer with no pull request at all is a failed query, unless GitHub says of each that it does not exist.
    One in a repository where the App is not installed, or is suspended, waits 10 minutes (`mergestate.UnresolvedWait`).

  - When a whole query fails, each of its pull requests is next asked in a query of at most half the size, so one that fails every query is soon asked alone.
    It then waits 30 seconds, 1, 2, 4 and then each time 8 minutes, and joins full queries again once GitHub answers it.
    Only the process that reads remembers this wait, so a process that takes the hold asks for the pull request again at once.
    After three failed queries in a row the installation gets queries of one pull request, until GitHub answers one.

  - When the lookup of a repository's installation fails, its pull requests wait 30 seconds, which also ends with the hold.

  - A rate limit stops the queries of its installation until it ends, and lengthens no pull request's own wait.

  - When NATS is lost before an answer is written, the claims run out after 30 seconds and their pull requests are asked again.

- A subscription topic does not name a repository exactly: `site.io` and `site_io` are both `site_io` in a NATS subject.
  The process that has the hold resolves the topics every 5 seconds beside its queries (`mergestate.Reader.ResolveTopics`), so a slow list holds back no pull request.
  For each topic that owes a discovery, the reader lists the App's installations and each matching installation's repositories from GitHub (`githubapp.Client.ReadInstallations`, `githubapp.Client.ReadInstallationRepositoriesByID`), once for all the discoveries of one round, past the client's ten-minute caches and leaving them as they were.
  It records every installed repository whose owner and name, spelled as a subject spells them, match the topic's without regard to letter case, makes a new record with the topic's sessions and lease for each repository that has none and owes it a read, and leaves an existing record as it is: its sessions and lease are the listener's scans', which owe the reads its sessions need, and a topic record can still hold sessions that left.
  A failed list records nothing and is tried again 30 seconds later (`mergestate.LadderWait`).
  A topic no repository matches records nothing and is tried again 10 minutes later (`mergestate.UnresolvedWait`), or in the next round after a new session subscribes to it.

- A session subscribes to the logical topic `notifications.github.<owner>.<repo>.pr.<n>.merge_state`, which `pr.<n>.>` covers, but the listener publishes nothing on it.
  It puts one `merge_state` envelope in each subscribed session's existing inbox (`notifications.agent.<session>`), once for each head and session.

- The queries spend the installation's GraphQL points under the rate limits every process shares (`github_rate_limits`).
  The reader's App client counts its calls on the process's one counter for the rate reading, under the caller kind `merge_state`.
  The model's README derives the limit above and names the tests that hold it.

- One notice for each head and session assumes that the listener recovers from a crash between a publication and its record within the notification stream's 72-hour duplicate window, that a subscribed session reads its notice within the stream's 72-hour retention, and that the listener renews a live subscription's interest within its 90-second lease.
  The model's README names the control that drops each of these assumptions and must fail.

- Deploy in this order, all from `main`.
  First the NATS permissions, from `packages/envoy/infra` or, on a hub whose auth service admits the clients, from the secrets broker's own build: the nine ordinary permissions of the `envoy_merge_state` bucket, which Dispatch's grant takes from the listener's, and `$JS.API.STREAM.PURGE.KV_envoy_merge_state` for each listener with a NATS user of its own, except an edge one.
  Update the listeners' grants, not only Dispatch's user.
  Then the listener, and then Dispatch, since a Dispatch that runs before any upgraded listener finds no bucket and logs that at every pass.
  A listener whose new permissions lag keeps its webhook routes open, accepts the webhooks that ask for a merge-state read and retries its store in the background; once the store opens, its start covers each retained record as above.
  A grant that lacks only the purge delays the retirement of closed records and loses no sent identity.
  Notices need both the listener's store and this reader.

- A listener can be rolled back, but keep the bucket and its permissions while any upgraded listener remains, and never delete the bucket: a new one forgets every sent identity, and a later upgrade would tell each session again of a head it was told of.
