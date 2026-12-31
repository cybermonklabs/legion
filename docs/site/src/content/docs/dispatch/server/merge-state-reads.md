---
title: Merge-state reads
---
## Merge-state reads

GitHub sends no event when a push to a pull request's base makes its head conflict, so the Envoy listener records which pull requests owe a read of their merge state, and Dispatch's merge-state reader (`mergestate.Reader.Pass`, `cmd/dispatch/merge_state.go`) reads GitHub's `mergeable` for them.
The listener's half is `internal/mergestate`, and `tests/models/stall-notice-envoy/README.md` holds the model, its claims and its assumptions.

- It runs only in a process whose roles include `worker`, as the job `merge-state reads`, and is on there when NATS is configured and the App's private key (`DISPATCH_APP_PEM_B64`) is present.
  When it is off it logs one line at start: `dispatch: merge-state reads off: they need NATS and the GitHub App private key`.
  A pass while NATS is not connected reads nothing and logs `merge state pass skipped: the bucket is not bound` at INFO; a pass that finds no bucket logs `merge state pass could not list the records` at WARNING with the open's error.

- The records live in the dedicated JetStream KV bucket `envoy_merge_state`, which the listener creates (`mergestate.Open`), or the topology Job where the listener runs with `ENVOY_STREAMS_OPERATOR_MADE=1`, and which has no bucket-wide expiry, unlike the CI bucket's seven days.
  A record keeps each `(head, session)` identity the listener sent across restarts, closes and reopens, so a session is not told twice of one head.
  Dispatch opens the bucket once for each NATS connection, at the first pass that finds it (`mergestate.Bound`), and writes records through it, but creates no bucket and deletes no record.

- A read is owed only for a pull request with a live subscriber.
  The reader adds the second read that confirms a conflict, and the retries below.
  No pass reads a pull request no read is owed for, and no periodic read repairs a lost webhook.

- One Dispatch process reads at a time (`mergestate.Reader.Run`), so neither more processes nor more pushes raise the reads past the limit below.
  That process has the hold `merge-state-reader`, a row of `duty_holds` that runs out after 45 seconds unless it is renewed.
  Each other process whose roles include `worker` tries to take it every 10 seconds.
  A process gives the hold up when it stops, and also when it cannot read: after 10 failures in a row, or 4 minutes after a query or a lookup failed if GitHub has answered no query since.
  It then leaves the hold to the others for a minute.
  A NATS disconnect wakes the reader, even when it was idle.
  A pass that fails because NATS is unavailable counts toward the ten consecutive failures and does not start the four-minute GitHub deadline.
  A new holder sends its first query after 10 seconds, because the last holder's final query can still owe a rest that long.
  The log has `merge state hold taken`, and `merge state hold ended` with the `reason`.

- Dispatch lists the merge-state records when it takes the hold and when a write leaves work owed, such as a pull request update, a push to its base branch, or a new subscription.
  The reader groups writes for up to one second, until an earlier deadline if one exists.
  The JetStream watch replays gaps in the retained stream.
  When the watch attaches or reattaches, the reader lists work written while it was detached.
  The `merge state records enumerated` log gives the counts for each initial listing, each listing triggered by the watch, and each empty listing.
  An enumeration with no readable records reports `result=UNKNOWN`.
  Without another write the reader waits for the first known deadline, such as a retry while GitHub is still computing mergeability, a conflict confirmation, a claim ending, or the four-minute hold release deadline after GitHub fails.
  An idle reader with no known deadline waits for a write or a change to its NATS connection.
  The reader claims each due record for 30 seconds (`mergestate.ClaimWait`) with a fresh clock before it asks GitHub.
  The claim keeps a Dispatch that does not take the hold, such as the release before this one while a deploy rolls, off the same pull request.
  It claims for at most 5 seconds: on a slow NATS the query then reads the pull requests claimed so far, at least one, and the others keep their place.
  One GraphQL query reads up to 100 pull requests (`mergestate.QueryChunk`) of one installation of the App, over all of its repositories.
  A request to GitHub ends after 10 seconds (`mergestate.QueryTimeout`), and the whole read within a 25-second deadline inside its 30-second claims.
  Only canonical positive GraphQL `Int` numbers, 1 through 2,147,483,647, join a query (`mergestate.CheckPulls`), so a record with another number cannot fail a valid pull request's query.

- Two queries of one installation start at least 6 seconds apart (`mergestate.QuerySpacing`), and after each query the installation rests at least as long as that query took GitHub.
  So an installation gets at most 601 queries in any hour, and at most 35 seconds of query time in any 60, however many pull requests have a subscriber and however often their bases move.
  When more reads are owed than fit, the pull request that was asked longest ago comes first, after those whose merge state GitHub is still computing.
  Those that are still computing lose this place once a pull request whose last query failed has been due for 30 seconds, so that it gets its turn too, unless the installation's last query failed.
  The limit holds only while every running Dispatch takes the hold.

- An `UNKNOWN` answer, which means that GitHub is still computing, is due again 4, 8, 16 and then each 30 seconds later (`mergestate.SettleWait`, `mergestate.LadderWait`).
  It is read then, or once its installation's rest has ended.
  A new trigger starts these waits at 4 seconds again.
  There is no limit on the number of tries, for as long as the listener's scans renew the record's 90-second interest lease.
  Once the lease lapses, the retries stop.
  Every 30 seconds (`mergestate.ScanInterval`) a scan renews the lease of each followed topic and of its records, and retires ended records only after its last renewal.
  The scan, the refresh at the listener's start and a push to a base branch each write up to 64 records at once.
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
    A rate limit met while the reader first looks up a repository's installation makes that repository's due pull requests wait 30 seconds instead.

  - When NATS is lost before an answer is written, the claims run out after 30 seconds and their pull requests are asked again.

- A subscription topic does not name a repository exactly: `site.io` and `site_io` are both `site_io` in a NATS subject.
  The process that has the hold resolves topics after writes and at each topic's deadline, beside its queries (`mergestate.Reader.ResolveTopics`), so a slow list holds back no pull request.
  For each topic that owes a discovery, the reader takes the App's installations and each matching installation's repositories (`githubapp.Client.ListInstallations`, `githubapp.Client.ListInstallationRepositoriesByID`), once for all the discoveries of one round, from the lists that its GitHub client keeps for ten minutes.
  A kept list lacks a repository that was installed after it was read.
  So when no repository matches a topic in a round that did not read each of its lists from GitHub itself, the reader drops the lists (`githubapp.Client.ForgetInstallationLists`) and resolves the topic once more in the same round.
  It drops them at most once in ten minutes for all topics together, so in any hour GitHub is asked at most 12 times for each page of a list that it answers, however many topics there are.
  A topic that a kept list does match is resolved from it, so a second repository with the same spelling that was installed since is found only when the topic is resolved again, as when a new session subscribes to it.
  The reader records every installed repository whose owner and name, spelled as a subject spells them, match the topic's without regard to letter case, and owes each of them a read unless its record already holds a confirmed conflict.
  A failed list records nothing and is tried again 30 seconds later (`mergestate.LadderWait`).
  A topic no repository matches records nothing and is tried again 10 minutes later (`mergestate.UnresolvedWait`), or in the next round after a new session subscribes to it.
  A scan that makes a topic record gives it a new `incarnation`, and discovery marks the topic resolved, or makes it wait, only while its record still holds the owed sequence and the incarnation that discovery listed.
  A topic record that a scan removed and made again starts its sequence at 1 again, so without the incarnation a discovery that read its catalog before the removal could mark the new record resolved, and a repository installed behind the topic since would get no read.
  The cost: when the topic record is made again, or a release before this one drops the incarnation by writing the record, while a discovery runs, the next round resolves the topic once more and owes each clean record of the topic one more read.

- A session subscribes to the logical topic `notifications.github.<owner>.<repo>.pr.<n>.merge_state`, which `pr.<n>.>` covers, but the listener publishes nothing on it.
  It stores one `merge_state` envelope for each subscribed session, once for each head and session: in the session's inbox (`notifications.agent.<session>`), or, with `ENVOY_GITHUB_MERGE_STATE_FORM=on`, on `notifications.github._._.merge_state.<session>.<owner>.<repo>.<n>`.
  Where that second subject cannot name the repository or the session, the listener stores no copy, logs `merge state copy not stored: its session's merge-state form cannot name it` at ERROR with the pull request and the session, and goes on with the next copy.

- The queries spend the installation's GraphQL points under the rate limits every process shares (`github_rate_limits`).
  The reader's App client counts its calls on the process's one counter for the rate reading, under the caller kind `merge_state`.
  The model's README derives the limit above and names the tests that hold it.

- The reader logs `merge state read counts` at INFO at the first query it sends GitHub 10 minutes or more after the last such line, or after its first sent query; the 10 minutes count from when the reader began to claim each query's pull requests.
  The line gives the window (`since`, `until`), the `queries` sent in it, the pull requests those queries named (`reads`, one for each pull request in each query), the number of `records` named, those reads by what GitHub answered (`mergeable`, `conflicting`, `unknown`, `closed`, `unanswered`, which counts a failed query and a pull request GitHub left out of its answer), and in `top` the 20 records read most, for example `acme/widgets#7 reads=21 unknown=21`.
  A query refused before it was sent is not counted and starts no window.
  The line names no installation and no listener start, and counts only the paced reader's merge-state queries: not the repository lists of discovery.
  An idle reader logs a window late, at its next query, and a reader that stops first does not log it.
  Counting asks GitHub nothing.

- One notice for each head and session assumes that the listener recovers from a crash between a publication and its record within the notification stream's 72-hour duplicate window, that a subscribed session reads its notice within the stream's 72-hour retention, and that the listener renews a live subscription's interest within its 90-second lease.
  The model's README names the control that drops each of these assumptions and must fail.

- Deploy in this order, all from `main`.
  First the NATS permissions, from `packages/envoy/infra` or, on a hub whose auth service admits the clients, from the secrets broker's own build: the nine ordinary permissions of the `envoy_merge_state` bucket, which Dispatch's grant takes from the listener's, and `$JS.API.STREAM.PURGE.KV_envoy_merge_state` for each listener with a NATS user of its own, except an edge one.
  Update the listeners' grants, not only Dispatch's user.
  Then the listener, and then Dispatch, since a Dispatch that runs before any upgraded listener finds no bucket and logs that at every pass.
  A listener whose new permissions lag keeps its webhook routes open, accepts the webhooks that ask for a merge-state read and retries its store in the background; once the store opens, it owes a fresh read of every retained record whose live subscriber its interest cache then holds.
  A grant that lacks only the purge delays the retirement of closed records and loses no sent identity.
  Notices need both the listener's store and this reader.

- A listener can be rolled back, but keep the bucket and its permissions while any upgraded listener remains, and never delete the bucket: a new one forgets every sent identity, and a later upgrade would tell each session again of a head it was told of.
