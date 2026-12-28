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
  A record an earlier release kept under another letter case does not move: the listener's start and scans owe and scan the pull request's canonical record in its place, so the earlier record is owed no new read and its interest lease lapses once no earlier listener renews it, though it stays in the bucket.
  While an earlier listener or reader still runs, or while the earlier record still holds a read or a copy an earlier release gave it, a pull request can be read once more and a session told of one conflict twice.
  A session that subscribes in another letter case is matched from the listener's next scan, and at the latest 60 seconds after its row reaches the listener's registry cache, whenever the registry can list.
  Dispatch caches a repository's installation under its name in lower case (`githubapp.repositoryKey`), so a read in any spelling uses one cached installation.

- A read is owed only for a pull request with a live subscriber: after a push to its head or to its base, after a session's first subscription to a pull request with no record, after a new subscriber joins a pull request whose last reading was clean, and, when the listener's store becomes ready at its start or recovery, for every retained record with a live subscriber.
  The reader adds the second read that confirms a conflict, and the retries below.
  No pass reads a pull request no read is owed for, and no periodic read repairs a lost webhook.

- Every 5 seconds (`mergestate.PassInterval`) each Dispatch process whose roles include `worker`, with no lease, lists the records and claims each due one, a pull request or a topic, for 30 seconds (`mergestate.ClaimWait`) with a fresh clock for each record, so two processes never read one pull request or list for one topic at once.
  It reads up to five pull requests of one repository in one GraphQL query (`mergestate.QueryChunk`), as that repository's installation, each query within a 25-second deadline inside its 30-second claims.
  Only canonical positive GraphQL `Int` numbers, 1 through 2,147,483,647, join a query (`mergestate.CheckNumbers`), so a record with another number cannot fail a valid pull request's query.

- A failed read or an `UNKNOWN` answer is read again 30 seconds later (`mergestate.LadderWait`), with no limit on the number of tries, for as long as the listener's scans renew the record's 90-second interest lease.
  Once the lease lapses, the retries stop.
  A read that fails because the repository's installation is suspended or GitHub has no installation for it (`mergestate.ErrNoInstalledRepository`) waits for one of the events below that end an installation wait, and at most a day (`Record.AwaitsEvent`, `mergestate.waitBound`).
  The App client keeps a repository's installation and token for a while, so a token mint GitHub refuses with 401, 403 or 404, or a query it answers 403, 404 or `NOT_FOUND` for the repository, makes the repository's next try one uncached lookup of its installation, sent in place of that try's query, and a suspended or absent installation there counts as the same answer.
  A lookup that finds the installation live, or cannot tell, quiets the lookups of that repository in that Dispatch process for 10 minutes: inside that window the process reads the next four refusals again on the ladder with no lookup, and the fifth makes the try after it look the installation up again (`recheckAfter` in `cmd/dispatch/merge_state.go`).
  A query that answers 401, or answers `NOT_FOUND` for a repository whose lookup then finds it installed, makes the repository's next try mint a new installation token (`githubapp.FreshToken`) in place of its query, so a token GitHub revoked, or one minted before the repository was added to the installation, costs a few tries, not an hour of tries until it expires.
  Each lookup and each mint is the one request of its try, so a refusal that lasts costs one request a try, as on the release before this one: a 403 one lookup for each six tries, and a 401 to every token one mint for each two.
  Each Dispatch process counts its own refusals of a repository since its last answer and its last lookup, so when one process takes the tries, an installation suspended, or a repository removed from it, after a lookup found it live makes the record wait for an installation event within six consecutive refused tries, not after the 20 tries of the rest of the window; with several processes taking turns, each counts only the tries it took.
  A 5xx, a network failure or a rate limit makes no lookup and no mint and is read again 30 seconds later.
  A pull request GitHub answers `NOT_FOUND` for, on the query's alias of that number, is a number the repository does not have (`mergestate.ErrNoPullRequest`) and waits the same way: for a webhook that owes it a read, such as a pull request opened with that number, for a new session, for a listener's first scan, or for an installation event that covers it, and at most a day; a push to the repository owes it no read, since a push opens no pull request.
  Each of those wakes grants it four more reads on the 30-second ladder (`mergestate.eventRetries`) before it waits again, since GitHub can still answer `NOT_FOUND` just after the event.
  A pull request left out of an answer for any other cause is read again 30 seconds later.
  Two `CONFLICTING` reads of one head and base a minute apart (`mergestate.ConfirmWait`) decide its notice, and an answer read for an older trigger cannot discharge a newer one: a read that fails after a newer trigger owed the record a read leaves that read due at the next pass.

- A subscription topic does not name a repository exactly: `site.io` and `site_io` are both `site_io` in a NATS subject.
  For each topic that owes a discovery, the reader lists the App's installations and each matching installation's repositories from GitHub (`githubapp.Client.ReadInstallations`, `githubapp.Client.ReadInstallationRepositoriesByID`), once for all of a pass's discoveries, past the client's ten-minute caches and leaving them as they were.
  It records every installed repository whose owner and name, spelled as a subject spells them, match the topic's without regard to letter case, and owes each of them a read unless its record already holds a confirmed conflict.
  A failed list records nothing and is tried again 30 seconds later (`mergestate.LadderWait`).
  A topic no installed repository matches, or whose installation is suspended, records nothing and waits for an installation event in the same way, and at most a day.

- The listener ends such an installation wait, and the next pass lists the installations or reads the pull request, when it observes an installation's `created` or `unsuspend`, repositories `added` to an installation, or a repository's `created`, `renamed` or `transferred`, each for the record's owner without regard to letter case and, where the event names repositories, for the record's repository; when a webhook owes the record a read; when a new session subscribes to the topic; and at a listener process's first scan of the record, whether or not it holds a standing conflict, and when its store becomes ready.
  A `renamed` event also covers the records stored under the repository's former name (`changes.repository.name.from`), and a `transferred` event those under its former owner (`changes.owner.from.user.login` or `changes.owner.from.organization.login`), since a record keeps the name it was written under.
  A subscription topic such an event covers by the former name alone resolves under the repository's current name from then on (`Record.ResolveAs`), also when it was already resolved, so its listing finds the repository with no retry spent on the former name, and the listener's scans keep the record it resolved to read for the topic's sessions.
  A scan matches a subscription topic and a record without regard to letter case, and the listener counts a session subscribed to a pull request's topic in any letter case, directly or through a former name, as a session of that pull request (`mergeStateSubscribers.Sessions` in `cmd/listener/merge_state.go`), so a session subscribed to `cybermonklabs/legion` keeps the one record of the pull request that a resolution of GitHub's `CyberMonkLabs/Legion` wrote: scans renew its interest, a webhook in either spelling keeps it, and its new session and the listener's first scan end its wait.
  With the merge window's App set (`ENVOY_MERGE_WINDOW_APP_ID`, Dispatch's App), only that App's `installation` and `installation_repositories` deliveries end a wait; another App's webhook that reaches the listener ends none.
  A redelivered event ends the wait again and grants its retries again: a topic it finds unresolved is listed once more, and a topic already resolved under the name the event gives it, or a record already read, is not.
  An installation event owes one more read to each covered record whose read is still owed or in flight, or whose first `CONFLICTING` read waits for the read that confirms it (`Record.First`), which a refusal can park for a day; a first scan that ends the wait of a record whose read is in flight owes one too, so a call that started before the wake cannot put the record back to waiting.
  GitHub answers an event's delivery once, and it has answered App server-to-server tokens with false 404s during replication lag ([incident of 2026-10-27](https://www.githubstatus.com/incidents/dnslv7xdl4fj)), so each path that ends a record's wait grants it four more reads on the 30-second ladder (`mergestate.eventRetries`) of the answer it waited for before it waits again: `ErrNoInstalledRepository` after an installation wait, `NOT_FOUND` after a pull request wait, and both after a stored day of an earlier release.
  An installation event also grants the installation retries to each covered record it owes a read, waiting or not, and a webhook that owes a read grants the pull request retries; a resolution or a read ends those retries.

- A resolution or read after an installation event, or after a path that ended the record's wait, uses a token minted after it (`githubapp.FreshToken`), since a token minted before repositories were added to the installation may not see them.
  A webhook, a new session or a scan of a record that does not wait forces no fresh mint, so a head push of a pull request that is read as usual mints only when the process's cached token has lapsed or, as below, when the process first sees the record's count.
  The record counts the installation events that covered it while its read was pending, the paths that ended its wait, and the resolutions of a topic that wrote it (`Record.InstallSeq`), and the last of them for which a call held such a token (`Record.TokenSeq`).
  A call raises that second count only to the count it claimed the record at, and only once it minted or dropped the cached token, so an event that lands during a call keeps its own fresh read, and a call that fails before the mint, such as an installations listing that GitHub answers 502, leaves the next try to mint.
  In one pass every claim whose event the pass saw when it listed the records shares the first token minted for that installation in the pass, and the pass lists the App's installations and each installation's repositories once; a claim whose event came later mints for itself, and lists the installations and that installation's repositories again for itself, even where a call of another process already raised `Record.TokenSeq` to it.
  Each Dispatch process holds its own installation token, so a call also mints when its process has not minted that installation's token since the process first saw the record's `Record.InstallSeq`, even where a call of another process already raised `Record.TokenSeq`.
  A resolution is such an event of each pull request record it writes: the record counts its own events, so a topic's count says nothing about it, and a token another process cached before the repository was added may not see the repository, so the resolution sets the record's count one past both counts, as an installation event does.
  The resolution credits its listing's token to the record only when the record's count is still the one its pass listed, or when calls with tokens minted after every earlier event, this process's among them, already read the record: an installation event that lands while the listing is in flight may come after the listing's mint, so the record still owes a token minted after that event, also when the same pass reads it.
  A resolution writes nothing into a pull request record whose count changed after its pass listed the records, other than by a resolution of the same pass: the installation event or wake that changed it owes the record its read and the topic its listing again, so a listing GitHub answered before the event cannot end a wait that a read after the event stored.
  So a retry that another process takes after this process's call failed past the mint, and a pull request record that another process's resolution wrote, each read with a token minted after the event in the process that reads them; in the process that minted, a read that fails after the mint retries with that token, and a pull request record its resolution writes reads with the resolution's token.
  A process also lists a topic it sees for the first time with a token it minted after that, since a listing that finds no repository makes the topic wait, and a repository added before a session subscribed woke no record: the `added` event found nothing to wake, and a token the process cached before the addition does not see the repository.

- GitHub sends the installation events to the App's webhook, a delivery whose handling failed is redelivered by Dispatch's webhook redelivery sweep until GitHub records one answered or 72 hours pass, and a listener that answered an event before its store was ready ends the wait of every record it scans once the store is.
  One path still loses a wake with no redelivery: GitHub's answers can lag an installation event past its four retries.
  So a waiting record stores its next read time a day after the read that made it wait (`mergestate.waitBound`) and is read again at the first 5-second pass after that time, or later when passes run behind, about 0.04 reads an hour for each waiting record; that bound is the backstop for a lost event and for a rollback, since a release that knows no such wait follows the same stored time.
  A listener's restart (its first scan and its store becoming ready) and a new session end a wait as well, so each can cost a record whose installation is still missing five more reads before the day is up; a Dispatch restart alone leaves the stored time as it is, and a reader that dies after its call and before it stores the answer leaves the record due again when its 30-second claim ends.
  A listener of the release before this one rewrites a waiting record without its wait's marker; a record whose next read is more than 30 seconds off counts as waiting all the same, so a webhook, a base push, a new session or a first scan still ends that wait at once and grants both retries.

- A session subscribes to the logical topic `notifications.github.<owner>.<repo>.pr.<n>.merge_state`, which `pr.<n>.>` covers, but the listener publishes nothing on it.
  It puts one `merge_state` envelope in each subscribed session's existing inbox (`notifications.agent.<session>`), once for each head and session.

- The queries spend the installation's GraphQL points under the rate limits every process shares (`github_rate_limits`).
  The reader's App client counts its calls on the process's one counter for the rate reading, under the caller kind `merge_state`.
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
  The listener goes first for the installation wait too: a listener older than the reader ends no wait at an installation event, so a record the reader set waiting can wait up to a day.
  A listener or Dispatch of a release before the installation counts rewrites a record without `install_seq`, `token_seq` and its claim's `install_seq`: a read in flight still applies, since a claim is the same by its deadline and its owed read, and the record's next read uses the reading process's cached token, as that release does, so the installation retries and the day bound cover a token that cannot yet see the repository.
  A release before `Record.ResolveAs` rewrites a topic without it, so a topic that a rename moved resolves under its former name again and waits for an installation event, as on that release.

- Dispatch can be rolled back alone: an older Dispatch runs no reader, so the owed reads and the notices they decide wait in the bucket until a reader runs again.
  A Dispatch of the release before the installation wait reads a record that waits for an installation within a day.
  A listener can be rolled back too, and reads a waiting record within a day; keep the bucket and its permissions while any upgraded listener remains, and never delete the bucket: a new one forgets every sent identity, and a later upgrade would tell each session again of a head it was told of.
