# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener.
pi-envoy, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or registration lane.
The `dispatch` command bundle is in `@legion/dispatch-client`; the source modules are here until a later map moves them.
This package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

- Inbound delivery: the envelope renderer, divided into named steps (the envelope read, the Dispatch frame, the event card, its record and the bounded encoding), the session end of the listener's consumer relay ("Session consumers" in `packages/envoy/docs/architecture.md`), the delivery ledger, durable host records and the topic policy the hosts share.
  A host keeps only how it shows a card, warns and persists.
  No plugin keeps durable host records (`src/host/`) yet: each still answers a repeat from the delivery ledger.
  With records, a host adapter stores them and finds or confirms exact conversation rows, shared policy decides whether a delivery is handled, and the ledger's saved file or entries are read only to take them over.

- Role mail (`src/native/`): the session's side of the role service, by which a session holds a role, reads its mailbox and confirms what its host has handled.
  "Role mail" below says how it is divided.
  Nothing uses it yet, so `//packages/envoy-client:srcs`, which every plugin's build reads, leaves it out.

- Dispatch access: the HTTP client, the `dispatch` command and its settings, bundled by `@legion/dispatch-client`.
  The source modules are here; this package holds the credentials, error types and the config file reader they use.

- Credentials: `@legion/cipher-client` exchanges a machine's identity or presents a token written by the session runtime.
  In token-file mode, each HTTP request and each new NATS connection takes its own snapshot of the file; no client-side renewal runs on a live connection.
  Every Dispatch and listener HTTP attempt, including the local proxy's upstream request, disables connection reuse: Bun can replay an idempotent request after a kept connection breaks, but its one-use proof is already spent.
  Only an explicit retry in the client or proxy can send another attempt, with a fresh proof and the original idempotency key where the write has one.

- The Envoy tools' descriptions, one wording for every host; the Envoy skill (`skills/envoy/` at the repository root) supplies the working guidance they leave out.

It depends on `@legion/contracts` and `@legion/cipher-client`, and on no host package.

## Invariants

- Every inbound envelope renders through `renderInbound`, which never throws on a frame: a throw would fail every delivery of it.

- A host answers the relay `done` only once it wrote, skipped or refused a frame, or told someone it failed; otherwise it answers `nak` and the frame stays on the stream.
  The consumer redelivers what is not acknowledged, so the delivery ledger records what the host wrote and keeps a frame from showing twice.

- A frame that tells of a gap or a replaced stream moves the session's saved place at once only where the host answers that it stored the notice.
  A place saved before the notice would lose it at a kill, so a host that only holds the notice in memory, or cannot tell, answers nothing, and the place moves with the next message that it writes.

- A host with durable records makes the effect durable, commits its completion record, then answers the relay `done`.
  A conversation effect names its original session, journal incarnation and exact saved entry or byte range.
  A side question or command names the confirmed Dispatch answer instead.
  Admission releases the next harness handoff without settling the earlier frame.
  A copy that waits for the outcome of an earlier message, such as a Retry of a question whose answer is still open, is admitted as soon as that message is, so it holds up no later one.
  A storage outage keeps the frame pending with progress and never enters delivery failure give-up.
  While the records do not answer, one hold (`createStoreHold`) stops the whole session: no other message shows, no command or side question starts, and nothing is answered `done`, since what the session handles then could not be recorded and would come again.
  One caller asks the store for all of them, so the store is not asked once per message.
  A call that the store leaves open for more than a few seconds counts as no answer too, so a lock that another process keeps, or a sync that hangs, holds the session and is told like a refusal.
  A row that changed or is gone is an answer of the store, so it holds only its own message.

- One function, `sendDispatchAnswer` (`src/host/dispatch-answer.ts`), sends the answer to a side question and the outcome of a command on every host with records.
  While Dispatch does not answer, or does not accept the session's sign-in, it sends the same text again until the session ends, and the message's frame stays open.
  Each try is one request: the function gives `post` the options of a client that sends no second one, since the client's own tries would come on top of the waits.
  Two second requests are left to the client: one with a renewed sign-in, and one while Dispatch still works on a request with the same key.
  Dispatch's `reply` routes answer a repeat for the same attempt with the first reply that they stored, so sending again posts nothing twice there.
  Where Dispatch refuses the answer for good, the agent gets a notice with the text, and the host records the outcome only once a kill cannot lose that notice.
  If an earlier try may have stored the answer, the notice says so and tells the agent to read the conversation first.
  A notice names the attempt that it is about and its recipient, so a restart finds its row and shows it no second time.
  The notice that an answer waits for the sign-in goes out beside the tries, since a session can take it only after a long turn, or not at all, and the answer must still go.
  A host needs no retry and no notice of its own for these answers: once the outcome is on record, a repeat of the frame sends nothing.

- Handled identities stay for the conversation's lifetime without count eviction.
  One function, `repeats` (`src/host/identity.ts`), decides whether a copy is a message that a host with records already holds: against the records, a delivery in work, a line whose record a crash lost, and a line of an earlier release.
  It compares the names of the two copies (`namesOf`), and an index only finds candidates for it.
  Event ids and eligible dedupe keys are source-bound; session mail also binds the sender and exact words.
  The names of a session's message leave its source out, since its card does not print one.
  A session can have the name of a source, so a card that prints such a name and wants no reply fits both, and it is read as the session's: that identity also holds the words, and so hides no event of the source.
  An attempt is named as Dispatch's own key names it, by the message, its recipient and the number, so a copy in another mode is the same attempt.
  The mode counts in one case: an attempt that was passed over, such as a late side question, hides only copies in its own mode, since nobody saw it and it started nothing.
  A corrected text of an attempt is a message of its own, and what a host keeps of the words, such as their row and input, stands under that text (`wordsKey`).
  A different attempt repeats only within 72 hours of the time when the agent saw the first one, which is the line's own time and not the time of its record.
  A copy that only the 72 hours hide gets a record of its own, so that it stays hidden after them.
  A copy that shows to nobody by rule hides only copies that show to nobody too, since the same event can also come by a route that shows it.
  A card carries one mark for each name, a short hash under the store's secret, so a line alone answers as its record would, and a pasted or forged card answers nothing.
  The names are therefore a stored form: once a build has shipped, a changed name shows each message again that only its card remembers.
  A host that waits for a message's own line asks `findRow`, and only the delivery of a new copy asks `findRepeat`: the line of a Retry hides a third copy, but it does not show that the first attempt was seen.
  A Stop's not-known outcome replaces a withdrawal saved for the same attempt, since a withdrawal that the Stop could not save in time can still reach the records first.
  A started or answered command never launches again, and no other text of its attempt launches either.

- Record projection validates an append batch before exposing any of it.
  Adapters commit the bytes before publishing the prepared projection.
  Optional unknown records remain byte-for-byte intact, and unsupported required records or unreadable initialized storage stop handling rather than become an empty history.
  A new value in a kind that an older build knows stops that build, also with `required: false`, so a session would take no mail after a rollback.
  So a build that adds an outcome, a mode or a follow operation gives that record the next `format`, and `required: false` where an older build may go on without it.
  The older build then keeps the record's bytes and knows nothing of it: it can show that message again.
  `computeLegacyTakeover` makes the records of completed legacy effects and replaces the follows at each detected older-writer takeover, and its records have new ids each time.
  Every other save of the follows holds one process's own changes, since the server and a hook of one session each know only their own.
  A relay position holds only the follow times that its own process knows, so a topic that is still followed keeps its earlier time where a later position does not name it, and a topic that was left keeps its time until the next position, since a start finds by it a topic whose end was never saved.

- A follow that was ended, as a host ends the topics of a role that it no longer holds, keeps its relay filter open until a frame stored past its saved end time arrives and every owed older frame completes.
  `adoptFollows` restores listener-only topics with follow time 0 so backlog before the start is not hidden, and `setFollowed` never cancels an end or drops an undrained topic; only an actual follow calls `resumeFollows`.
  Same-stream `consumer_start` clears only refused debts below that start, never frames still in the host; stream recreation clears old debts and requires new-stream time evidence.
  The consumer asks only through `isForMainConversation` (`src/host/follows.ts`) whether mail is for the main conversation: one that asked only for today's follows would answer `done` to what an ended topic is still owed, and never show it.

- A refusal's class (`refused:<class>`) goes just before the `nak` it explains, and a refusal episode's summary goes on a frame's reply subject while the relay still awaits that frame: at the frame's placement, or before the first `nak` of the close, since the listener forgets a reply subject once its frame is answered.
  Neither is an answer: the client's answers, their order and its give-up after a frame's third failure are the same without them.
  The class goes with each `nak` because an episode the client closes with no frame held reaches the listener as no summary, and the listener still records each refusal of a stored message.
  The episode ends at the placement rather than at a later `done` because a host that writes a frame long after it placed it was able to take frames all that while.
  The client measures the episode because only it knows why the host refused, and only it sees past that give-up, which ends what the listener can time of one frame.

- `roleHeldBy` and `mayActOnRoleRecord` are the one role rule of every client on the listener's path: a lookup confirms a hold only for this session and for this process, or for a claim that names no process, and a record another process wrote is acted on only while this process holds no role.
  The listener frees on a release only the claims of the process that sent it, so a second client on a live session's id can neither renew nor release the first one's claim.

- A session process registers only through its one `registrationLane` (`src/registration-lane.ts`): one registration at a time, in the order asked for, and a session's DELETE after that session's registration in flight.
  So the outcome the lane reads last is always that of the newest registration, and the retry it keeps never has to work out which of several overlapping registrations an outcome belongs to.
  The retry it owes is one registration, never a heartbeat tick, so it does not depend on a tick having started or on the steps a tick takes before it registers.
  A visit is distinct from its session id: leaving and returning to an id cannot revive an old registration, caller or acceptance.
  A DELETE ends the current visit before the host changes its id, and a new registration of that id waits for every earlier DELETE.
  Once a session's DELETE begins, its registration on the wire sends no further attempt and no resend.
  A heartbeat's settlement drops only the extra-tick debt it began with, not a debt created later by a send already in flight.
  A host that waits before sending checks the lane's visit, DELETE fence and remaining send demand again after that wait.
  Revoking a retry stops a retry-only send, not an independent caller or state rider that still needs it.

## Role mail

`RoleMail` holds one `RoleActor` for each role of the session, and the session's heartbeat.
An actor carries out what `step` (`role.ts`) says, and `step` joins two parts: the lease (who holds the role) and the hand-over (what the host has of its mail).
Three parts know nothing of a role, so that session mail can use them as they are.
The row (`row.ts`) alone decides which item the host gets next and when: 16 open at most, in the order that its caller names, and again 5 seconds after a "not now".
The loop (`actor.ts`) decides nothing: it takes one event at a time, carries out the acts in order, holds one timer and drops the requests that nobody waits for any more.
The watch (`standstill.ts`) alone decides when a wait counts as a standstill, when the host hears of it and when the log gets its line.
What ends a message is not shared: the hand-over keeps the pages, the order by stored number and a receipt or a refusal for each copy.
The lease imports nothing of the hand-over: `step` tells it in `Beside` whether the host is done, whether something is owed, and by when a release has to go.
An event only changes what is known, and calls go out at the next `time` event, so a second word that the host says inside a callback counts before anything is sent.
`step` and what it joins get the time and the random numbers as arguments and reach nothing outside, so a test can play any order of events.
The target `native_lint` refuses them the usual globals and imports that would, by a rule in `biome.json`; its list is not complete, and it cannot name `Math.random`.
`native-role-orders.test.ts` and `native-role-orders-later-starts.test.ts` play every order of two events after each of 62 starts on a real `RoleActor`, against a small role service (`test/native/role-orders/`).
The first file has the 18 early starts, and the second has the 14 later ones, the 17 with a late answer or an old lease and the 12 after the 12 minutes of looks.
Their judge goes by the calls, the answers, the host's words, the clock and that service.
Of the state of the library it sees one thing: whether the mail of the role goes on (`mail.held` and `isStaying`), which has to be so where the host last heard `held`.
Clients that break one rule each (`broken-clients.ts` beside it) show that the judge finds what it is for.
They end the program with the same `endTimes` and `hasEnded` as `RoleMail`.
`LEGION_TEST_ROLE_DEPTH=3` plays the orders of three events, which take minutes.
After each event the judge asks what the host has been promised (`checks.ts` beside it): a claim for each role that it wants, a `read` after each loss, the name of a new holder, and one word where a role stands still.
At the end of each order it compares the role service with the host: a session holds a role only where its host last heard `held`, and where another session keeps the role or another process of this session has it, a host that asked for it last heard `lost` or `pending`.
`native-role-steady.test.ts` counts calls instead (`steady.ts` beside the judge): it holds one kind of answer to each call for ten minutes, or two kinds of one call in turn, and no kind of call may go on faster than its longest pause.
A role that none of these answers brings has to be told once, and only once, as standing still.
Where the host has given the role up, the play goes on for 33 minutes, and the slow looks are checked too: one with each heartbeat that owes it, none before, and no word to the host.
It plays a fixed draw, and `LEGION_TEST_ROLE_STEADY_SHARE=0/40` plays the first of 40 shares of all of them.
`native-role-mail-runs.test.ts` plays the scripts and faults of `packages/contracts/fixtures/envoy-native/role-mail-runs.json`, which the Go library plays too, on a model of the role service (`test/native/role-mail-runs/`).
It judges a run by what the host is called with, what goes out and what is left in the mailbox.
Clients that break one rule each at the edge of the library (`broken-clients.ts`) show that the judge finds what it is for.
It also plays the host's words for one role in every order, as the block `words` of that file says.
`LEGION_TEST_EVERY_CALL=1 bun test --timeout 600000 src/__tests__/native-role-mail-runs.test.ts` plays each fault at every call that goes out, and not only at those that the file names, and adds the longer orders of the words.
The Bazel targets do not pass that variable on, since the full set takes longer than a small test may.
The host in these runs makes one claim by force of two calls, `holder` and then `take`, so it takes nothing where the holder is its own session and process.
The case tests (`native-role-cases*.test.ts`) use `RoleMail` and `RoleWire` alone, on the same driven clock.
Their mailbox service extends the lease model of the orders tests, adding pages, liveness and scheduled faults rather than another set of lease rules.
`RoleWire` is the one way out to the services.
`RoleLinks` keeps the active NATS connection and replaces it when its sign-in changes.
The replacement listens on its context's live and reply subjects before the first heartbeat and role claims.
It reports the initial disconnected state before it dials, bounds a sign-in attempt to 20 seconds, and varies repeated pauses up to 30 seconds.
The old connection keeps the session's heartbeat while a replacement sign-in waits, but sends no role call under ended rights.
A connection whose sign-in states no rights stays open without a role call, since the renewal of its token runs on it and nobody else renews one; the first token that states rights replaces it.
A token from a file states none and is not renewed, so its connection closes.
`brokerSignIn` gives each connection a broker credential of its own, whose tokens all state the rights that the connection's context names, so what it presents, renews and drops is one token.
It discards a dial that completes after those rights changed, and an old connection redials only with a token of its own rights until the replacement stands.
A hub that refuses every dial has one token dropped until a connection stands, however many credentials the dials take.
A sign-in becomes the current one only after its last callback has returned; until then whoever holds the connection closes it.
Role calls carry the shared authority header and a context-bound role reply address.
Heartbeats have no NATS reply subject: the service answers their request id on the context's catchup inbox.
Replies enter the library asynchronously, never from inside a send.
The wire reports a lost connection only after a running `send` returns, never from inside that call.
The wire records the capabilities of each presence it writes, not those of a later callback value.
Presence text is made well-formed, stripped of control characters and cut at whole UTF-8 characters to fit the shared bounds.
Only an invalid session or process identity prevents presence; logs name a changed field and its byte length, never its text.
The hub tests use a driven clock and an in-memory NATS hub.
`bun_test_native_roles_hub` exercises the native session grant against three pinned NATS servers, including a server loss and a change of rights.

### The lease

The lease keeps what happened, and works out the rest in one place.
A conclusion such as "lost" or "a `read` is due" is right only until the next event, and an answer to one call must not wipe out what is known of another.

| Fact | What alone changes it |
| --- | --- |
| The host's last word, with a number | A new word. The answer to a claim that went out for that number ends it once the library knows who has the role, and where nobody has it, or a soft claim can win from the holder, the wish goes on as a soft one. A `read` that went out after the word can end it too, as described below. `not_allowed` ends it, whichever call brings it |
| Each claim that is out, from the moment it is sent | Its own definite answer, or a `read` that settles it. `unavailable` is no answer: the service can have stored the claim all the same |
| The claims of which one has won an epoch that a `read` has named | The definite answer of one of them, which takes that claim out. If that answer names the same epoch, nobody can say any more who won it, and the fact goes |
| Each release that is out, and that one went out for this epoch | An answer that ends the epoch, or a later claim that is answered `held` |
| What the library knew when a claim or a `read` went out: the holder and the newest epoch | Nothing. It goes with the call |
| Who has the role, as the service said last | An answer that counts, as `judged` decides. The end of an epoch, which leaves nobody or an unknown holder |
| The newest epoch that the library has heard of | It only rises. Each epoch up to it is over, except the one that the session holds, and no answer makes a hold of it again |
| An epoch of this session that is over, while the service still names it | An answer to a claim or a `read` that went out when it was over already. The answer to its release, a newer epoch of this session or a later `read` that no longer names it ends the fact |
| New rights that no answer has proved yet, after a `not_allowed` | The answer to a claim, or a `read` that does not name this session's own lease |
| Since when a wanted role is not held and the host has heard nothing of it | A hold, a word to the host, a new word of the host, or an answer that still names the holder for whom the role is pending |
| The rights refuse the role | New rights alone. The mode of a release is a fact of its own: a refusal makes it `release`, and a hand-back after that counts again |
| Why a `read` is due: a loss, a refusal, a heartbeat, a question of the host | For each reason, a definite answer to a `read` that went out later. The answer to a claim that counts ends the loss and the heartbeat too |
| At which heartbeat a slow look at a role that the host has given up was due last | A `read` that goes out after it. A later heartbeat takes its place |
| How long each kind of call pauses, and since when it has had no answer | Its own kind of call alone |
| What the host heard last, and after which of its words | A word to the host |
| The program's end, with its bounds | `close`. A second one can only shorten it. `RoleMail` keeps it, and every role reads it there: a role goes into its ending with the first event after it, whichever that is, and has not ended before |

One function, `judged`, says what an answer to a claim or a `read` means.
Four functions work out the rest: `nextCall` which call goes and when to look again, `canStillWin` whether a claim can still make the session a holder, `isGivenBack` whether the role is surely gone, and `concluded` what the host hears.
The lease also answers whether a holder call can still go before a deadline, from the same scheduling rules as `nextCall`.
The program's end uses that answer, not another approximation of its calls and pauses.
The hand-over follows the epoch of the lease: a new one means that the mailbox is read from the start.
`LeaseChange.mail` says how a hold ends: at `lose` the host gets nothing more, and at `drop` what is owed is forgotten too, since another session has the role.

- One call about the holder is open at a time, for 5 seconds at most.
  A `read` goes beside it after a `superseded`, and a `read` or a release does while the program ends.
  A claim that waits behind a call has not gone out, so it cannot win and nothing waits for it.

- A claim that went out can win until it is settled: by its own answer, by a `read` that went out at least 5 seconds later (10 at the end of the program), or by a `read` that names a new epoch of this session which only this claim can have won.
  `release` answers `taken` only then.
  Only this claim can have won it where no claim went out between that `read` and its answer, and where each other claim that could still win when the `read` went out has an answer of its own that names another epoch or none.
  That answer can come before the answer to the `read` or after it.
  For this count a claim can still win until a `read` from at least 10 seconds after it has been answered, also before the program ends.
  A `read` that is answered later takes no claim out of the count: that a claim is too old to win does not say that it has not won this epoch.
  When another claim goes out, requests older than 12 minutes leave the wire, but the newest unsettled one stays as the doubt for them all.
  That entry settles by a later look alone, never by the rule for a single claim's newly named epoch.

- An answer is judged by what the library knew when its call went out.
  One with a higher epoch than any before counts, however old its call is.
  One with the newest epoch counts only if its call went out after each call that has said something of the holder since.
  One without an epoch speaks of the newest epoch that was known when its call went out.
  The refusal of the last claim can name another holder than the one that was known then.
  That holder took the role while the claim was under way, so the refusal counts, also where a later `read` was answered first, unless a newer epoch has come since.
  Where it names the holder that was known then, and a `read` has said since that nobody has the role under that holder's epoch, the holder has let it go after the refusal was written.
  So that refusal changes nothing, and one soft claim follows.

- A `read` that went out after the newest epoch was known can name an older one: then the service itself goes by an older lease.
  What that `read` says of the holder counts, but not against a refusal that came after it went out.
  The newest epoch stays, and what is over stays over.
  Where the session holds the role, such a `read` does not end the hold, whoever it names.
  One soft claim goes for each such `read` if the host wants the role, and its answer decides, since a claim takes nothing from a hold that stands.
  These claims have the growing pauses of those after a lost lease, since such a `read` can come each second for as long as the host asks.
  Beside a claim by force that has an epoch to name no soft claim goes: the answer to that claim decides on the hold too.

- An answer can name this session and process with an epoch that is over.
  Where that epoch ended while the call was under way, the answer is only late and changes nothing.
  Where it was over before the call went out, the service still has that lease, for example because a restore has brought it back.
  Then the library releases that epoch, once for each such answer, and only after that claims the role if the host wants it.
  The service can tell that release to wait for long, or carry it out and still say so.
  So a `read` that went out after such an answer ends the release with all its tries, if it no longer names this session and process with that epoch.
  A second restore can bring the lease back again, so an answer to a release that went out before such an answer ends only that one try.
  Until then a claim could only bring the same epoch again, so none goes.
  While the host wants the role, a `read` goes at each heartbeat for that long, also after the 12 minutes, and also where a claim would go after a change of rights.
  Where the session holds an epoch that it did not know of yet when the claim behind such an answer went out, the answer is only late.
  Its release goes too, but holds back no claim, no mail and no release of the hold.

- A `held_by_other` for a claim that a later claim has followed does not say who has the role, since it names no epoch and the later claim can still win.
  So it ends no wish of the host and brings no `lost`.
  But where the session held its epoch when the refused claim went out, another one had the role after that, and no epoch comes back.
  So that epoch is over, and the library asks `read` at once, as after a `superseded`.
  Else the host would believe in its hold until the next heartbeat.
  A refusal that names no holder does the same, but one in the name of this session and process leaves the hold as it is.

- An epoch of this session that is not over is a whole hold, however the library heard of it.
  Where the host wants the role, it hears `held`, its mail is read, and a soft claim follows, so that the service knows where to push.
  No mail goes to the host before it has heard `held` since it last let the role go, lost it or was refused.

- A role that is let go and wanted again before a release has gone out is held all the while, so the host hears `held` at once.
  After a release has gone out, only an answer to a claim says that it is still held.

- While a release has no answer no claim goes, since a claim would renew the epoch, and the late release would then free the role.
  Where every try was told to wait, nothing can come late, so the claim goes at once and the role stays held.
  Only a release that still goes again holds the claims back: that of the hold, or that of an epoch that the service still names.
  An earlier one that never gets its answer would hold them back for good.
  A `done` leaves the session no lease, so no release of another epoch has to go after it, neither of an older one nor of a newer one.

- A claim by force for which the host names no epoch takes the role only where nobody has it.
  A `read` goes first, and the claim goes directly after the answer that nobody has the role, with no other call or word between.
  The claim names the epoch of that `read`, also an older one than the newest, and also where the `read` shows the session's own lease as handed back.
  So a claim that arrives late takes the role from nobody who came after that `read`.
  Only after `no_lease`, which gives no epoch, does the claim name none.
  Where the claim has to wait at that moment, a new `read` goes once the wait is over.
  Where that `read` names another session that keeps the role, the wish is over and the host hears `lost`.
  A `read` that went out before the host's word ends no wish.
  Where it names this session and process, the host hears `held`, and the claim that follows is a soft one.
  Where it names another process of this session, the host hears `pending`, and the claims go on softly.
  Such a claim that has no answer does not go again by force: a `read` goes, and where it finds nobody the claim after it is a soft one.
  So is the claim after a `read` that names somebody with an older epoch while the session holds the role.
  A host that wants to take the role from its holder names the epoch that `holder` gave it.

- Another session keeps the role where it is `live`, has not handed the role back and is not the program's last session.
  From any other holder a soft claim wins, at the latest five minutes after a hand-back, so a `read` that names one ends no wish.
  The refusal of a soft claim ends the wish, also where it names no holder, except where the holder is `live` and has handed the role back.
  Then the host hears `pending` with that session, and the claims go on with the pauses of a pending role.
  A host that has the role hears `lost` with that session first, and `pending` in the next step, unless it has said a word in between.
  The service refuses a claim by force with an epoch that is over whatever its holder is, so one soft claim goes in its place unless another session keeps the role.
  After a refusal in the name of this session and process that claim goes too, with the pause of a claim after such a refusal.

- A `read` that went out after the host's word and names an epoch of this session that is not over ends the wish for a soft claim too.
  The claim that follows is the library's own, so it does not go again once the host has heard `lost`.
  Such a `read` ends no wish where it shows the lease as handed back, or while a release of that epoch has no answer.

- While a claim waits for a time that the service named, a `read` goes at each heartbeat for as long as that wait lasts, also after the 12 minutes.
  Where it names another session that keeps the role, the wish is over and the host hears `lost`, except for a claim by force whose epoch is still the newest.
  Such a `read` ends no wish where it went out before the last refusal came, or where a claim without an answer went out less than 5 seconds before the newest `read` that is answered.
  A claim that was answered `unavailable` counts as one without an answer for each `read` that went out before that answer came, since the service can have stored it.
  The time of that answer does not count, since a slow one says nothing of a claim that came to the service after the `read`.
  Where it says that nobody has the role any more under a newer epoch, the host hears `lost` without a name for the hold that it had, and the claim goes after its wait.
  Where the claim waits for no such time, its answer tells the host, which hears nothing of that loss before.

- Of the host's open wish, `lost` is the end only where another session keeps the role: its lease is `live`, not handed back and not that of the program's last session, or it has refused a soft claim and has not handed the role back.
  It is also the end where nobody has said who has the role for 5 seconds after a `superseded`.
  `pending` ends no wish, also not for another process of this session.

- The refusal of the last claim can come after an answer to a later `read` or to an older claim, and nobody can say which of them the service gave last.
  The wish then stays open and goes on as a soft one, also where the library believes that it holds the role itself.
  A soft claim goes at once, or with the pause of a pending role, and its answer decides, since it takes the role from nobody who keeps it.
  Only where the refusal and what the library knows both name another session that keeps the role is the wish over.

- After a `not_allowed` the host hears neither `held` nor `pending` and gets no mail until an answer under new rights shows that they reach the role.
  A `read` that names a lease of this session does not show it, also not one of another process or one that is handed back, since the service names such a lease under any rights.
  The next claim shows it, so it goes without the pauses of a pending role, which begin with the `pending` that the host hears.

- A refusal in the name of this session and process says nothing of another holder, so it ends no wish.
  The next claim goes after a growing pause, as after a lost lease, but the first one for a new word of the host goes at once.
  Beside a hold with no open wish no claim follows it at all.

- After a `superseded` a `read` goes at once, and again until it is answered, also beside a release or a hand-back without an answer and where the host has let the role go.
  A host that has the role hears within 5 seconds that it is lost, with the holder if a `read` has named one by then.
  A `read` that names this session with an older epoch ends those 5 seconds too: the library gives that epoch back and claims the role, and the host hears of no loss.
  A name that comes later is told only where it ends a wish that the host has said since.

- The library's own waits end at 24 to 30 seconds, and a wait that the service named holds back its own kind of call alone.
  A new word of the host ends a wait of the library for the claim, and never one that the service named.
  A `read` for a claim by force also waits after an answer that says nothing new.
  It goes at once where the library has learned since the last one that an epoch is over, of a newer epoch or of another holder.

- A claim names the session before until the role is held for the first time, whatever the host has said or heard since, and never after that.
  Else the direct mail of that session would never come to this one.

- A role that the host was told is lost counts as one that it does not want, until it asks again.
  Else a claim from before the loss, a new connection or new rights would give the session a role that its host knows as lost.

- A wait cannot be made without the time that ends it.
  A pause that the service named is never shortened, since it speaks of the service and not of the connection, the rights or the hold.
  So one that is named for a page counts also where the hold has ended before that answer comes.
  The whole wait is at most a day, including its random part, so that no single answer can stop a role for good.

- Each call to the service counts its own time without an answer.
  An answer to another call is no progress for it: the heartbeat's `read` is answered every 90 seconds also while no mail comes and no receipt is taken.
  A `held` is no progress for the mail either, so a role that is won again and again without a page stands still.
  Its line in the log names a page as what is missing, and not an answer, since answers do come.
  Calls that have had no answer for two minutes after a named pause are an error of their own.
  Answers that bring no hold are no progress for a role that the host wants.
  After two minutes of them the host hears once that the role stands still, and the line in the log is a warning that names the claim, the page or the pause.
  A host that has heard `pending` knows it already, as long as the answers still name that holder.
  A `lost`, a `not_allowed` and the host's own release end a standstill in the same moment, so the host never hears later that such a role moves again.
  Where it asks for the role again, the two minutes begin anew.
  A role that loses its connection or its rights waits from that moment, also with no call open: the next connection has to claim it again, and until then another session can take it.

- The host's calls outlive a hold of the role, since a host can take minutes for one.
  They count among the 16 of the next hold, and a receipt for one names the epoch that is held when it goes.
  One that is open for two minutes is a line in the log also after its hold.

- After a lost connection, a change of rights or a new hold, no message is given from memory: another session can have handled it meanwhile, so only a new read says what is unread.
  A copy that the host had put off leaves its place in the row, so that nothing stored after it is given before the read has reached it.
  A gap stays, since it speaks of the mailbox and names no message.
  It too waits for that read, since another session can have the role by then and saves it itself.

- Where a page that was not read from the start shows a `gap_at` that no page has shown before, the library gives nothing of that page to the host and reads from the start.
  The mailbox was lost or restored in between, so new messages can have numbers below the place that the reading had reached.
  A value has been shown once a page with it has come, whether the host has saved the gap or not: else a slow host would bring one such read after another.
  What the library holds goes to the host first, in its order, then the gap, then what that read brings, since numbers give no order across a loss.
  A copy that comes in both ways is given once, by its id.
  Where another page is dropped within a minute after that read, the next one waits 5 seconds, then twice as long each time, at most 60 seconds, and longer by a random part.

- An event of the connection, the heartbeat or the end reaches every role before any role acts on it.
  So where a callback of one role brings a newer event, all roles still hear both, in the same order, and none acts on the older one alone.

- Only the step for the time gives the host an item, one at most, and the actor asks for that step once it has taken in every event that has come.
  The item is alone in its step: where a step calls the service, tells the host a word or writes a line to the log, the item waits for the next one.
  So a release, a close or a lost connection that comes from inside one of these counts before the item goes.
  Calls wait in the same way for a word that follows from the lease.
  Else an item could start behind one that the host has just put off, also where it answers several from inside one call.
  A promise that `give` returns can have failed already and says so only later, so the next item waits for a timer of 0 ms.

- The host's calls and its answers are plain function calls, and an answer is taken in before `answer` returns.
  So whatever the host is given after its "not now" was started with that answer known.
  The Go library, whose host answers from another thread, gives a number for this; here a host has nothing to compare.

- A claim can reach the service a little more than 10 minutes after it was sent, since a connection of the service lives that long at most.
  Heartbeats are 90 seconds apart, so the session looks for 12 minutes, at each heartbeat, for a lease that it does not know of, and keeps or releases it.
  It looks on each new connection too, where no claim goes, since one that breaks every 80 seconds never comes to a regular heartbeat.
  After a change of rights it claims again at each heartbeat for those 12 minutes, since a late claim of the old rights would send the pushes to a name on which nobody listens.

- After those 12 minutes the session looks slowly at each role that it has ever claimed and that the host has let go, has lost and not asked for again, or is denied.
  A restore of the service can bring such a lease back at any time, and a claim can have won one that the session never heard of.
  One `read` goes with the first heartbeat that comes 5 minutes or more after the last answered `read` went out, for as long as the program runs.
  A new connection and new rights count as a heartbeat here, since each sends one.
  Where the answer names this process, and not as one that has handed the role back, the role is released.
  Any other answer, or none, changes nothing: the host has given the role up, so it hears of no new holder and no `silent`.
  Without an answer the `read` goes again with the next heartbeat and not sooner, and it waits for a time that the service named.

- What the host has handled is owed until its receipt is answered or an answer that counts names another holder.
  The word that an epoch is over says nothing about a message, so its receipt goes again under the next epoch of this session.
  Once the program ends, no claim goes out any more.
  Where something is owed, or the host has let the role go, a `read` goes at once and again each second, as long as the library does not know who has the role or a claim can still win.
  A receipt that has had no answer more than once goes again at once too, since its next try could come after the end.
  If the whole connection is gone, unsent work stays until the final bound in case it returns.
  If only role rights are down while the heartbeat still stands, the roles leave the presence its reserved share.

- No receipt goes out under an epoch that is over, and a release only where the service still names that epoch as this session's.

- Before a role goes, each message that the host is done with has had its receipt or refusal under the epoch that goes, also where a late claim has just brought that epoch.
  Else the service gives the message to the next holder again.
  It waits 10 seconds for them at most, less where the program ends sooner, and not at all where the rights refuse the role.
  Behind a `read` or a claim without an answer it waits 5 seconds at most, and behind a pause that was named for another call not at all.
  On a new connection the release waits up to 5 seconds for their answers, since one that overtakes them has the same effect.

- A role that the host wants again before a release can have reached the service stays held, with no release at all.
  Else it would be free for a moment, and its messages would come again.

- A claim that follows a lost lease keeps a growing distance to the last one, so that nothing goes round without a pause.
  It counts there also where a new connection or new rights make it due at once.
  Only a minute without such a claim starts the distance again, counted from its last repeat: a minute in which it was repeated is no quiet one.
  A `lost` that leaves a wish of the host open leaves the claim's pause as it is.
  The waits for a role that another process of the session still holds have a count of their own.
  It goes on while the host's last word is `pending`, whatever a `read` says of the holder, and also where a `held` came in between, until a minute has passed without such a wait.

- No role call waits for the heartbeat, and a heartbeat that fails ends no role.
  While none is taken, two of them are 40 seconds apart at most: 10 for an answer and 30 of pause, also where the service names a longer one.
  A wait that the service names holds back the regular heartbeat too, up to those 30 seconds.
  The read service relies on that when it judges after an absence of its own which sessions are gone.

- The service pushes a message only to a session that it counts as `live`.
  So once the host has heard that no heartbeat stands, the library reads the mail of each role that it holds as after a push, every 90 seconds, until one stands.
  A heartbeat stands once the service has taken it: one that is refused, or that is not sent since the presence does not fit, does not.
  A wait that the service named for this read holds here too.

- The host's `log`, `tell` and `tellSession` can throw, and no role stops for that.

- A session whose sign-in states no rights makes no call for a role, and its mail stays with the listener.

- The end of a program releases no role, so that mail that waits wakes the next start.
  The end of its presence goes last, and after it nothing.
  A presence that had no answer when the end began can still be written after that end, so the end goes once more when it is answered or its time for an answer is over.

- A message reaches the host with the envelope that the library has read, so that no host takes for mail what the library refuses.
  A host's `never` supplies no arbitrary reason: it becomes `host_refused`, or `agent_input_refused` with the instruction's refusal case.
  A message that cannot be read comes through `give` as well, with its id and no content, and is refused as `unreadable` once the host has saved its word.
  Else a program that ends in between would leave nobody who has heard of it.
  Each time a message is due for the host, also after it was put off, the library checks its payload's delivery mode against the capabilities of the last presence written.
  The wire supplies those capabilities through the required `RoleMailOptions.capabilities` callback.
  A missing capability or an unreadable delivery request ends that copy as `host_refused` and holds up no later copy.
  A copy with the mark of a possible repeat goes to the host whatever its mode: the host may have handled it already, and only its record can say so.

## Session mail

A session's mail is decided in three parts that reach nothing outside, and each of them can be read and tested alone.

The mailbox (`mailbox.ts`) alone decides what a copy's number means: which live copy is the next one, when a page is due, and up to which place everything is handled.
Five facts carry it, and none stands in for another, since another program or a restore can move what the service says at any time:

| Fact | What it is for | When it goes |
| --- | --- | --- |
| How far the present reading has come | The next page, and whether a live copy follows on it | At a new reading |
| The library's own place, the end of the finished prefix | What a receipt names | With the mailbox, or by a page from the start that ends below it. An unfinished copy that comes to light at or below it moves it back to the end of what is finished before that copy |
| The place that the service has answered | Whether a receipt is owed, and half of forgetting a message | At the next answer, or by a page from the start that shows a copy at or below it |
| The highest place that a receipt has named | Whether an owed place goes at once, as one that was never sent, or again with pauses | With the mailbox |
| The highest number of each message, live or in a page, given or not, also in a page that comes too late to count | Whether a copy is known | Once the message is finished, both places have passed that number and no read is open |

A copy is passed over because its message is known, and never because of its number.
A number belongs to a log, so at the same number the page's word on the log replaces the library's own, or a receipt would name a place that no longer exists.
The pages of one read that named no mailbox can name two or three, and one more read settles which is the present one, since their order proves nothing.
A late copy of another mailbox can take the reading away and a page can bring it back, so a mailbox that was left keeps the numbers of what is unfinished there.
The host can still have such a message, and the present mailbox can show it again under any number, so it stays known until no mailbox that was left holds it.
After a recovery one read is owed until its page has come, also where nothing is unread: that page alone can show that no gap is left, and a quiet session gets no other occasion for it.

The list of topics (`follows.ts`, with `list-answer.ts` for what an answer changes, and `list-save.ts` for what a `save` does) keeps the agent's changes until the service has answered them and the host has saved that answer.
Each change that the host has to keep goes out in one `save`, in order (`session-news.ts`).
What the library owes is kept as separate debts.
Each has one beginning and one end, and none is worked out from another: one recovery state would make the answer to one debt end another.

| Debt | Begins | Ends |
| --- | --- | --- |
| A sign-in as at a start | A start, `replaces_wanted`, each `no_list`, and another log, whether the heartbeat, a live copy or a `changed` names it | `stored` to a call with `start` |
| A list under new rights | New rights | `stored` to a sign-in under them |
| The whole list: the remembered one, the host's, or an empty one | `no_list` | The next list that is taken in |
| One question about another list number that a heartbeat names | The first such number, also with `replaces_wanted`, whose sign-in asks it; a later one begins no second question | The answer to a call that went out after that heartbeat, or a list that has reached the newest number or belongs to another log |
| The question to the host for its topics, with the list that waits for its answer | `no_list` without a `base`, or a `changed` that may lack a topic which only the host knows, unless the host gave the list that was just sent | The host's answer, or the end of the mark where only the mark asked for it |
| A `save` that holds the next list back | The mark, the empty list or the notice of a restored topic is queued | That `save` has succeeded |
| The mark of a recovery (`listWasAsked`) | Its `save` has succeeded | The `save` of its end has succeeded |

An answer ends only what its own call stood for: rights that change while a list is out stay owed.
A recovery is open from the `no_list` that began it, and its mark stands from the `save`: a gap that comes in between belongs to the recovery already, and a `save` of an older recovery never ends a newer one.
A `changed` that needs the host changes nothing else until the host has answered, so a stop in between loses nothing.
The tries of one `list` are one call: the first definite answer to any of them ends it, and a later one counts as lost, which the library has to bear anyway.
A sign-in that goes while a list is out is no try of that list and takes its place: an answer to the list counts no more, and what it carried goes again.
The host is asked only once it has saved the answers to earlier lists, or its own list would lack what they settled.
The library alone writes and ends the mark: a `save` of its own ends it once a page has passed the gaps of the session's record and the host has saved them.
While a list waits for the host, an end of the mark that is not yet being written goes behind that list's `save`, since the host's answer rests on the mark.
Only a list that the library stored itself becomes the first one from which live copies count, since the list of a `changed` can have been stored under other rights.
That a topic was followed before is known from the saved list, or, where none counts, from the host's mark `wasFollowed` on a waiting change.

A removal by the service is told once (`removals.ts`).
It counts as told from the queued notice on.
That ends with an answer that names it no more, to a call sent after the notice was saved, or with a newer list that has the topic again.
An answer to an earlier call proves nothing, because the service can have written it before the removal.
A stored answer to a try that itself added the topic does end it, whatever the log is called and whatever became of the topic, because such a try can only have gone out after the library had heard of the removal, and the service forgets the removal with it.
The `save` of the notice ends each waiting follow of the topic with the mark `wasFollowed`, also one that the host hands on in the meantime, because the mark repeats what was followed until now.
So a follow that such a `save` will end counts as none from the notice on: for a remembered topic that the service puts off, the library makes one of its own.
A follow without the mark is a new wish, and goes out once that `save` has succeeded.
A heartbeat tells nothing of a topic that an open `list` adds, since only the answer to that `list` says which of the two came last.
Lists are compared with the host's saved list as it stands once every waiting `save` is through (`listOnceSaved` in `session-news.ts`), because a notice can wait for its `save` longer than the next answer takes.
So a refusal that repeats a waiting one is told again where a list in between had the topic.
Each list that the host saves takes the place of the one before, and each notice of a removal by the service takes its topic out, since a host that starts from its saved list hears that a topic is back only where that list lacks it.
So an older list that still has the topic is saved without it, both in its topics and in what they leave out.
The notice that all follows are gone takes every topic out for the same reason, and keeps the list's number.
In the running program it counts as an empty list also where the host had saved none, so a topic that the service has after all is told.
A topic that another program ended stays with that program's list, which already lacks it.

A stored copy becomes an item for the host, or the reason of its refusal, in `read-session-copy.ts` alone.

The tests of session mail have a stand-in of the read service of their own (`test/native/session-mail/`).
It takes encoded requests, gives encoded answers and imports nothing of `src/native`, so what the library decides is held against the words of the calls and not against itself.
Both sides use the codecs of `packages/contracts`, whose own tests hold the wire.
It says what the service answers and refuses, and never whether a caller did right: a judge reads each call, its arrivals and its answers in `asked`, and what is stored in `moment()`.
Its state is plain data without a function, so a search can copy it at any moment and go on in two ways.
`listInForce` (`view.ts`) alone says which stored list counts for service answers and writes, also before a call has repaired the stores.
Fan-out's own store has its place in the log and the last list it read for each session.
Fan-out copies by that list until the log gives it a later one; it does not infer the list from the service's answer.
Where a later one was not written on the list that fan-out had read, it puts a gap of its own before its first copy, and knows nothing of the service's gap for the same loss.
So one lost list can be told more than once, and fan-out tells it once.
Each stored list has two numbers: the name that callers see, which a renewal keeps, and its own place in the log, by which the stores are compared.
`serviceView` adds what is still owed to a session: the number that a list has to be above, each loss that no gap has named, and each topic in `taken_off`.
Each of these ends only by its own end, so a new store identity or a whole list ends none of the others.
Both views only look.
`Ledger.settle` writes what follows in the session's record at once, or nothing where no gap can be noted; it writes an older list again only after the wait for a whole one.
A `list` is admitted before anything is written: one that is answered `unavailable` for want of a gap, a presence or fan-out's place changes no store.
Fan-out's place in the log is one of the facts below which no list may be written, and no return of another store sets it back.
The service knows that the log lacks the list in force only by the log's new identity, by fan-out's row, which names another list although fan-out has passed this one, or by a write that the log refuses, a renewal included.
Until then every call goes by the copy in the records.
From then on the list goes back in with its gap, and no call is decided by it until it stands again.
A receipt moves the session's place before a loss is noted, so a copy that it confirms owes no gap.

## Decisions

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change; multiword names come from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.
  `src/dispatch-execute.ts` carries the command table, so code bundled by either Oh My Pi plugin imports a Dispatch helper from its defining module to avoid pulling that table into the extension.

- A client never leaves a topic out of a registration for being outside the stream subjects it was built with; the listener judges each topic against the deployed stream.
  During a roll that stream can capture subjects a newer build added, and a topic left out would drop out of the session's consumer filter.

- NATS connections use nats.js v3: `@nats-io/transport-node` and `@nats-io/nats-core`.
  `@nats-io/jetstream` and `@nats-io/kv` are test-only dependencies, since a session reads its frames from the listener's relay and opens no stream or bucket itself.

## Build and deploy

It has no release of its own: the plugins inline it in their bundles.
The `dispatch` command bundle is in `@legion/dispatch-client` (`//packages/dispatch-client:dispatch_cli_bundle`).
Run the suite through the package's `test` script, which sets the guard; the package's `bunfig.toml` loads the row-deadline preload for every `bun test` here.

## Where to start

- `src/delivery.ts` and `src/consumer-delivery.ts`: how a frame reaches a session.

- `src/transport.ts`: the listener client and the role reads.

- `src/dispatch-command.ts`: how the `dispatch` command is derived (moves to `dispatch-client` with map 2).

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.
