# Envoy client architecture

`@legion/envoy-client` is the TypeScript layer through which every agent host reaches the Envoy listener and Dispatch.
pi-envoy, pi-dispatch, pi-legion, pi-shared and claude-envoy (the Claude Code and Codex hosts) build on it, so no host keeps its own envelope parser, delivery protocol or Dispatch client.
`README.md` says how each part behaves; this package has no `AGENTS.md`.

## Parts

- Listener access: the client of the listener's `/v1` contracts, the role reads, and the NATS connection options every session plugin dials with.

- Inbound delivery: the envelope renderer, divided into named steps (the envelope read, the Dispatch frame, the event card, its record and the bounded encoding), the session end of the listener's consumer relay ("Session consumers" in `packages/envoy/docs/architecture.md`), the delivery ledger, durable host records and the topic policy the hosts share.
  A host keeps only how it shows a card, warns and persists.
  No plugin keeps durable host records (`src/host/`) yet: each still answers a repeat from the delivery ledger.
  With records, a host adapter stores them and finds or confirms exact conversation rows, shared policy decides whether a delivery is handled, and the ledger's saved file or entries are read only to take them over.

- Role mail (`src/native/`): the session's side of the role service, by which a session holds a role, reads its mailbox and confirms what its host has handled.
  "Role mail" below says how it is divided.
  Nothing uses it yet, so `//packages/envoy-client:srcs`, which every plugin's build reads, leaves it out.

- Dispatch access: the HTTP client, the `dispatch` command, and what a host adds to a session's context.

- Credentials: `@legion/cipher-client` exchanges a machine's identity or presents a token written by the session runtime.
  In token-file mode, each HTTP request and each new NATS connection takes its own snapshot of the file; no client-side renewal runs on a live connection.

- The Envoy tools' descriptions, one wording for every host; the Envoy skill (`skills/envoy/` at the repository root) supplies the working guidance they leave out.

It depends on `@legion/contracts` and `@legion/cipher-client`, and on no host package.

## Invariants

- Every inbound envelope renders through `renderInbound`, which never throws on a frame: a throw would fail every delivery of it.

- A host answers the relay `done` only once it wrote, skipped or refused a frame, or told someone it failed; otherwise it answers `nak` and the frame stays on the stream.
  The consumer redelivers what is not acknowledged, so the delivery ledger records what the host wrote and keeps a frame from showing twice.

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
`native-role-orders.test.ts` plays every order of two events after each of 28 starts on a real `RoleActor`, against a small role service (`test/native/role-orders/`).
Its judge sees the calls, the answers, the host's words, the clock and that service, and nothing of the state of the library, so it does not follow a change of the lease.
It ends the program with the same `endTimes` and `hasEnded` as `RoleMail`.
`LEGION_TEST_ROLE_DEPTH=3` plays the orders of three events, which take minutes.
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
| The host's last word, with a number | A new word. The answer to a claim that went out for that number ends it, and so does `not_allowed`, whichever call brings it |
| Each claim that is out, from the moment it is sent | Its own definite answer, or a `read` that settles it. `unavailable` is no answer: the service can have stored the claim all the same |
| Each release that is out, and that one went out for this epoch | An answer that ends the epoch, or a later claim that is answered `held` |
| Who has the role, as the service said last | An answer that counts. One with an epoch counts if none before had a higher one. One without counts only if its call went out after the library first heard of the newest epoch, and after each call that has said something of the holder since |
| The highest epoch that is over | It only rises, and no answer makes a hold of it again |
| The rights refuse the role | New rights alone. The mode of a release is a fact of its own: a refusal makes it `release`, and a hand-back after that counts again |
| Why a `read` is due: a loss, a refusal, a heartbeat, a question of the host | For each reason, a definite answer to a `read` that went out later. The answer to a claim that counts ends the loss and the heartbeat too |
| How long each kind of call pauses, and since when it has had no answer | Its own kind of call alone |
| What the host heard last, and after which of its words | A word to the host |
| The program's end, with its bounds | `close`. A second one can only shorten it. `RoleMail` keeps it, and every role reads it there: a role goes into its ending with the first event after it, whichever that is, and has not ended before |

Four functions work out the rest: `nextCall` which call goes and when to look again, `canStillWin` whether a claim can still make the session a holder, `isGivenBack` whether the role is surely gone, and `concluded` what the host hears.
The lease also answers whether a holder call can still go before a deadline, from the same scheduling rules as `nextCall`.
The program's end uses that answer, not another approximation of its calls and pauses.
The hand-over follows the epoch of the lease: a new one means that the mailbox is read from the start.
`LeaseChange.mail` says how a hold ends: at `lose` the host gets nothing more, and at `drop` what is owed is forgotten too, since another session has the role.

- One call about the holder is open at a time, for 5 seconds at most.
  A `read` goes beside it after a `superseded`, and a `read` or a release does while the program ends.
  A claim that waits behind a call has not gone out, so it cannot win and nothing waits for it.

- A claim that went out can win until it is settled: by its own answer, by a `read` that went out at least 5 seconds later (10 at the end of the program), or, where it is the only one, by a `read` that names a new epoch of this session.
  `release` answers `taken` only then.
  When another claim goes out, requests older than 12 minutes leave the wire, but the newest unsettled one stays as the doubt for them all.
  That entry settles by a later look alone, never by the rule for a single claim's newly named epoch.

- An epoch of this session that is not over is a whole hold, however the library heard of it.
  Where the host wants the role, it hears `held`, its mail is read, and a soft claim follows, so that the service knows where to push.
  No mail goes to the host before it has heard `held` since it last let the role go, lost it or was refused.

- A role that is let go and wanted again before a release has gone out is held all the while, so the host hears `held` at once.
  After a release has gone out, only an answer to a claim says that it is still held.

- While a release has no answer no claim goes, since a claim would renew the epoch, and the late release would then free the role.
  Where every try was told to wait, nothing can come late, so the claim goes at once and the role stays held.

- A claim by force that named no epoch does not go twice.
  A `read` goes in its place, and that one ends the wish too where it names a holder.

- After a `superseded` the host hears within 5 seconds that the role is lost, with the holder if a `read` has named one by then.

- The library's own waits end at 24 to 30 seconds, and a wait that the service named holds back its own kind of call alone.
  A new word of the host ends a wait of the library for the claim, and never one that the service named.

- A claim names the session before until the role is held for the first time, whatever the host has said or heard since, and never after that.
  Else the direct mail of that session would never come to this one.

- A role that the host was told is lost counts as one that it does not want, until it asks again.
  Else a claim from before the loss, a new connection or new rights would give the session a role that its host knows as lost.

- A wait cannot be made without the time that ends it.
  A pause that the service named is never shortened, since it speaks of the service and not of the connection, the rights or the hold.
  One of more than a day counts as a day, so that no single answer can stop a role for good.

- Each call to the service counts its own time without an answer.
  An answer to another call is no progress for it: the heartbeat's `read` is answered every 90 seconds also while no mail comes and no receipt is taken.
  A `held` is no progress for the mail either, so a role that is won again and again without a page stands still.
  Calls that have had no answer for two minutes after a named pause are an error of their own.
  A role that loses its connection or its rights waits from that moment, also with no call open: the next connection has to claim it again, and until then another session can take it.

- The host's calls outlive a hold of the role, since a host can take minutes for one.
  They count among the 16 of the next hold, and a receipt for one names the epoch that is held when it goes.
  One that is open for two minutes is a line in the log also after its hold.

- After a lost connection, a change of rights or a new hold, no message is given from memory: another session can have handled it meanwhile, so only a new read says what is unread.
  A copy that the host had put off leaves its place in the row, so that nothing stored after it is given before the read has reached it.
  A gap stays, since it speaks of the mailbox and names no message.
  It too waits for that read, since another session can have the role by then and saves it itself.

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

- What the host has handled is owed until its receipt is answered or an answer names another holder.
  The word that an epoch is over says nothing about a message, so its receipt goes again under the next epoch of this session.
  Once the program ends, no claim goes out any more.
  Where something is owed, or the host has let the role go, a `read` goes at once and again each second, as long as the library does not know who has the role or a claim can still win.
  A receipt that has had no answer more than once goes again at once too, since its next try could come after the end.
  If the whole connection is gone, unsent work stays until the final bound in case it returns.
  If only role rights are down while the heartbeat still stands, the roles leave the presence its reserved share.

- Nothing goes out under an epoch that is over, neither a receipt nor a release.

- Before a role goes, each message that the host is done with has had its receipt or refusal under the epoch that goes, also where a late claim has just brought that epoch.
  Else the service gives the message to the next holder again.
  It waits 10 seconds for them at most, less where the program ends sooner, and not at all where the rights refuse the role.
  Behind a `read` or a claim without an answer it waits 5 seconds at most, and behind a pause that was named for another call not at all.
  On a new connection the release waits up to 5 seconds for their answers, since one that overtakes them has the same effect.

- A role that the host wants again before a release can have reached the service stays held, with no release at all.
  Else it would be free for a moment, and its messages would come again.

- A claim that follows a lost lease keeps a growing distance to the last one, so that nothing goes round without a pause.
  It counts there also where a new connection or new rights make it due at once.
  The waits for a role that another process of the session still holds have a count of their own, which goes on only while the host's last word is `pending`.

- No role call waits for the heartbeat, and a heartbeat that fails ends no role.
  While none is taken, two of them are 40 seconds apart at most: 10 for an answer and 30 of pause, also where the service names a longer one.
  A wait that the service names holds back the regular heartbeat too, up to those 30 seconds.
  The read service relies on that when it judges after an absence of its own which sessions are gone.

- The host's `log`, `tell` and `tellSession` can throw, and no role stops for that.

- A session whose sign-in states no rights makes no call for a role, and its mail stays with the listener.

- The end of a program releases no role, so that mail that waits wakes the next start.
  The end of its presence goes last, and after it nothing.
  A presence that had no answer when the end began can still be written after that end, so the end goes once more when it is answered or its time for an answer is over.

- A message reaches the host with the envelope that the library has read, so that no host takes for mail what the library refuses.
  A host's `never` supplies no arbitrary reason: it becomes `host_refused`, or `agent_input_refused` with the instruction's refusal case.
  A message that cannot be read is refused as `unreadable`, and the host hears its id once during a hold, with no content.
  Each time a message is due for the host, also after it was put off, the library checks its payload's delivery mode against the capabilities of the last presence written.
  The wire supplies those capabilities through the required `RoleMailOptions.capabilities` callback.
  A missing capability or an unreadable delivery request ends that copy as `host_refused` and holds up no later copy.

## Session-mail checks

The session-mail judge in `test/native/session-judge/` is shared test support, independent of the library and its search.
It reads contract-shaped calls and answers, host words and saves, mailbox observations, and the clock.
Its immutable facts include each open call's identity, connection, deadline, and the observations that its answer may change.
An answer ends its own call even when its mailbox was left.
For lists only, the first definite answer to any try ends all outstanding tries; a refusal that permits retry ends its own try and preserves a newer named wait.
A wait that the service has named closes its kind of call until the latest end of all such waits: no answer, no new connection and no shorter wait behind it opens the kind earlier.
The page of a read that named no number sets the number of its mailbox anew, also below a live copy that came while it was out, and a page of a read from a number never lowers it.
A page of a read from before a whole-list recovery moves neither the reading nor the place, and no receipt names it; an ordinary changed list alone does not invalidate a page.
A page from the start that shows a lower place takes the answered place of its mailbox back, a dropped page too, and it limits what the answer to a receipt that is out can confirm.
A page that names a saved gap leaves the gap owed, a dropped page too, and also where a receipt of the gap has crossed the page.
A saved gap that is owed goes out at once, and the host never hears of it again while the program runs.
A receipt names only a place that a copy has or that a page has ended with, so never the entry of a gap inside a page.
A page that says `more` and comes no further for any mailbox is no answer, nor is a page that says nothing of the own mailbox and names neither `more` nor a wait: the read waits on as one without an answer.
A message that shows up under a number above the one that a receipt has confirmed is owed a receipt again.
A sign-in takes the place of each list that went out before it was owed, so an answer to such a list counts for nothing.
A topic that the service takes off is due from the answer that names it until a save tells the host, and each saved list lacks the topics whose removal the host has heard.
A refusal of a topic is due from its answer until one save tells it to the host.
A topic that the service cannot judge yet waits for the time that the service has named, a newer follow of it too, and an end of it goes at once.
From the second list in a row that another program has overtaken, the next one waits 5, 10, 20 and then 30 seconds; a new connection lets it go at once, and a stored list or a moment without anything to send ends the row.
A list call that was refused as too long never goes again with all that it had: each of its follows goes alone, and only a follow that was refused alone is told to the host.
A late list ends a removal only where it is newer than the newest list that has named it.
An answer to a list call ends the word `saved` of a removal only where the host had saved the notice before that call went out.
A save can join several lists, and a topic that one of them lacked is then told as taken on again, unless the host has a word of its own on it.
The host never hears that one of the session's own names is taken on or off.
A receipt whose place no receipt has named goes at once, and a place that an answer showed lower goes again only after its pause.
A message that only a dropped page or a dropped live copy has shown holds the place until a page that counts shows it, or until a page has gone over its number whose read went out after that word.
Each of its numbers holds by itself, and all of them hold on while the host has the message open, whatever a page goes over.
Where a number is at or below that of the reading, a read from the start is owed, but for a message that the host has open or has refused; above it, the ordinary read serves.
A copy of another mailbox than the present one adds nothing to `reach`: where the page that leads to its mailbox ends below its number, one read goes after the word, and the page of that read ends it, wherever it ends.
A word on a number at or below the answered place holds nothing.
After the host has ended the session no list goes out but its end, which names the newest list that an answer has named and waits only for a sign-in that is out, for open host calls and for receipts.
That end has to wait for a receipt or a refusal that is out, and for a receipt that this connection can still take; the answer to a newer receipt settles the older ones.
A heartbeat that comes after the host has ended the session makes no sign-in owed.
A receipt goes at once also while a sign-in is owed, since only the first page of the connection holds it, and the end waits for none where no such page can come.
While the host's mark of a lost list stands, each new gap of the session on a page after the recovery's sign-in says that they slept, and a gap that no such page has brought does not.
The page of an older read counts as long as no newer one has brought a page.
A page counts for nothing where it answers a read from before the mailbox moved, and the page of a first read's second try may count or not.
An answer that names another mailbox leads there, one to an older try too; to a mailbox that was left only a page leads back, so a read asks which one stands, and the next receipt may wait for that page.
Such a page still says which numbers its messages have and names its wait, and of two waits the longer one counts.
A live copy says something about the log only against a list stored under the present rights, and the first number of a new mailbox says nothing.
A save is judged by what the host had asked for when the library handed it over, and a notice of a topic that comes or goes by the changes that waited when its list was taken in.
A follow that waits explains only that a topic is on the list, and an end that waits only that it is not.
A topic that the list lacks is told as taken on only where the library adds it back, and a topic that has to wait is told as neither.
The pause of a put-off copy belongs to its mailbox, so the first read of another mailbox goes at once, and so does the read that asks which mailbox is the present one, once no wait runs that a page has named.
The read after a recovery's sign-in waits neither for that pause nor for a full row.
An answered receipt moves the receipts alone: the host hears of a standstill only where something has stood still for two minutes, and it hears of reads that bring nothing whatever else has an answer.
A message that the host puts off stands still from its first call on.
The five seconds of a "not now" are the message's own, and no answer about another message moves them.
A connection owes a read, and without a connection none can go, so the reads stand still from the end of the connection before.
The standstill of the reads ends with a page that shows a copy, that takes the reading forward or after which nothing is owed to them, and neither with a refusal nor with a page that brings nothing.
A lost list owes a read until the page after its sign-in, so an empty page before that ends no standstill, and a new connection begins none anew.
The state key includes those facts and the call associated with each queued service request.
The key retains mailbox identities, each heartbeat query's target list number, and equality between a call's owed obligations and the current obligations.
Heartbeat-confirmed list losses remain recorded across program restarts.
The search keeps fan-out's row and unread log entries separate; a renewed list's own log position differs from its unchanged list number.
The host's `wasFollowed` proof stays with each pending topic change and in the state key; a successful taken-on notice save consumes it.
Restoration gates use the host evidence captured when the answer arrives, and end only at that notice's successful save.
An unanswered host whole-list question delays the sign-in demand, including while a failed callback waits for retry.
The judge keeps each known id's highest observed mailbox number even when its live copy cannot be handed on.
The page of a read that went out two minutes ago is not heard, and the page of another try, or of a read from before the reading began anew, says only its numbers and its wait.
A "not now" to a copy from before the connection begins the reading anew, also while the first page is still on its way.
A "not now" holds back what it was said of and what stands behind that; what stands before goes to the host at once, and a gap that a page names stands before each copy that the host has not open.
A live copy of another log begins a sign-in, also while the host is asked for its topics, and a heartbeat does not in that time.
A heartbeat that names another log begins none either while a sign-in without a base is out.
Reset reads must cover received unsettled copies; conflicting initial page and live mailbox identities require a fresh unnumbered read.
The read-service stand-in answers requests and keeps no separate verdict about the library.
The search also lets another program store the existing or saved list, or follow and end a topic of it, without changing this host's wishes.
The service can take a topic off, refuse the first topic of a list or a whole list call as too long, and answer a receipt with a lower place than the one it names.
The host can follow the name of its own subagent, which no list shows.
In three starts the mailbox from before a restore is in force again.
Named judge regressions, independently broken library builds, and comparisons of equal-key states check these boundaries.
`bun test/native/session-orders/run-controls.ts <numbers|all> [order]` plants each broken build and has to find it by its own statement; `control-results.json` holds the start, order and statement of each.
A broken build that takes more than three events, or that only one statement may find, is played in its one order.
`LEGION_TEST_SESSION_DEPTH=2 bun test --timeout 600000 src/__tests__/native-session-orders.test.ts` runs the local search.
The three-event search runs on the build cluster.
The way out checks obligations without a new outside word before heartbeat recovery, and checks a new connection after recovery.
`bun test/native/session-orders/walk.ts <first seed> <milliseconds> <steps> <finds per kind>` plays and reduces longer seeded walks; wide walks run on the build cluster.
`LEGION_TEST_SESSION_RANDOM=high` uses a fixed jitter value near one instead of zero for either search.
Parser/address tables and the one-day wait boundary remain finite probes, not extra event starts.
Cases outside the search's event vocabulary have step regressions in `src/__tests__/native-session-search-limits.test.ts`.

## Decisions

- The `dispatch` command derives its commands and flags from the Dispatch tool specs in `@legion/contracts`.
  A new field or one-word command is a contracts change, not an edit here; multiword names come from `MULTI_WORD_COMMANDS` in `src/dispatch-command.ts`.
  `src/dispatch-execute.ts` carries the command table, so code bundled by either Oh My Pi plugin imports a Dispatch helper from its defining module to avoid pulling that table into the extension.

- A client never leaves a topic out of a registration for being outside the stream subjects it was built with; the listener judges each topic against the deployed stream.
  During a roll that stream can capture subjects a newer build added, and a topic left out would drop out of the session's consumer filter.

- NATS connections use nats.js v3: `@nats-io/transport-node` and `@nats-io/nats-core`.
  `@nats-io/jetstream` and `@nats-io/kv` are test-only dependencies, since a session reads its frames from the listener's relay and opens no stream or bucket itself.

## Build and deploy

It has no release of its own: the plugins inline it in their bundles (`README.md`).
`scripts/build-dispatch-cli.sh` bundles the `dispatch` command for pi-envoy, for pi-dispatch and for Envoy's Dispatch builds (`packages/envoy/scripts/build-dispatch-build.sh`); claude-envoy bundles it in its own build.
The one Bazel label for the `dispatch` command is pi-dispatch's bundle (`//plugins/pi-dispatch:dispatch_cli_bundle`), so the Dispatch merge bot's targets and the tests under `scripts/` that run the command use the same build.
Run the suite through the package's `test` script, which sets the guard; the package's `bunfig.toml` loads the row-deadline preload for every `bun test` here.

## Where to start

- `src/delivery.ts` and `src/consumer-delivery.ts`: how a frame reaches a session.

- `src/transport.ts`: the listener client and the role reads.

- `src/dispatch-command.ts`: how the `dispatch` command is derived.

## Component notes

- `.dispatch/architecture/envoy-client.md` at the repository root: the Envoy client.
